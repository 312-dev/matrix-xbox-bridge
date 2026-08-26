// matrix-xbox-bridge - A Matrix-Xbox Live messaging puppeting bridge.
// Copyright (C) 2026 Grayson Adams
//
// This program is free software: you can redistribute it and/or modify
// it under the terms of the GNU Affero General Public License as published by
// the Free Software Foundation, either version 3 of the License, or
// (at your option) any later version.
//
// This program is distributed in the hope that it will be useful,
// but WITHOUT ANY WARRANTY; without even the implied warranty of
// MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE.  See the
// GNU Affero General Public License for more details.
//
// You should have received a copy of the GNU Affero General Public License
// along with this program.  If not, see <https://www.gnu.org/licenses/>.

package xbl

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/time/rate"
)

const (
	messagingBase = "https://xblmessaging.xboxlive.com/network/xbox/users/me"
	profileBase   = "https://profile.xboxlive.com/users"
	chatBase      = "https://chat.xboxlive.com/users"

	// Xbox rejects longer texts; xbox-webapi-python enforces the same cap.
	MaxTextLength = 256
)

// ResponseError is any non-2xx from an Xbox service.
type ResponseError struct {
	Status int
	URL    string
	Body   string
}

func (e *ResponseError) Error() string {
	return fmt.Sprintf("xbl: %s: HTTP %d: %s", e.URL, e.Status, e.Body)
}

func IsStatus(err error, status int) bool {
	var re *ResponseError
	return errors.As(err, &re) && re.Status == status
}

// Client talks to the Xbox Live REST services for one account.
type Client struct {
	Auth *Authenticator
	http *http.Client
	// Shared with the chat websocket; the service expects it to increase.
	seq atomic.Int64
	// Outbound sends are throttled so a runaway Matrix room can never turn
	// the bridge into a spam source.
	sendLimiter *rate.Limiter
	// profile.xboxlive.com allows 10 requests per 15 seconds per user, and a
	// first sync of a busy inbox asks about every participant at once, so
	// lookups are cached and paced under that ceiling.
	profileLimiter *rate.Limiter
	profileMu      sync.Mutex
	profileCache   map[string]cachedProfile
	// First voice download variant that worked, see DownloadVoice.
	voiceSpec *voiceProbeSpec
}

type cachedProfile struct {
	profile *Profile
	expires time.Time
}

const (
	profileCacheTTL   = 6 * time.Hour
	profileRateWindow = 15 * time.Second
	profileRateBurst  = 10
)

func NewClient(httpClient *http.Client, auth *Authenticator, sendsPerMinute int) *Client {
	if httpClient == nil {
		httpClient = &http.Client{Timeout: 60 * time.Second}
	}
	if sendsPerMinute <= 0 {
		sendsPerMinute = 30
	}
	return &Client{
		Auth:        auth,
		http:        httpClient,
		sendLimiter: rate.NewLimiter(rate.Every(time.Minute/time.Duration(sendsPerMinute)), 3),
		// Keep one request in hand below the documented ceiling.
		profileLimiter: rate.NewLimiter(rate.Every(profileRateWindow/(profileRateBurst-1)), profileRateBurst-1),
		profileCache:   make(map[string]cachedProfile),
	}
}

func (c *Client) XUID() string { return c.Auth.Tokens().XUID }

func (c *Client) nextSeq() int64 { return c.seq.Add(1) - 1 }

func (c *Client) request(ctx context.Context, method, endpoint, contract string, body any, out any) error {
	var payload []byte
	if body != nil {
		var err error
		payload, err = json.Marshal(body)
		if err != nil {
			return err
		}
	}
	do := func() (int, error) {
		auth, err := c.Auth.Header(ctx)
		if err != nil {
			return 0, err
		}
		var reader io.Reader
		if payload != nil {
			reader = bytes.NewReader(payload)
		}
		req, err := http.NewRequestWithContext(ctx, method, endpoint, reader)
		if err != nil {
			return 0, err
		}
		req.Header.Set("Authorization", auth)
		req.Header.Set("x-xbl-contract-version", contract)
		req.Header.Set("Accept", "application/json")
		req.Header.Set("Accept-Language", "en-US")
		req.Header.Set("x-xbl-clientseqnum", strconv.FormatInt(c.nextSeq(), 10))
		if payload != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		res, err := c.http.Do(req)
		if err != nil {
			return 0, err
		}
		defer res.Body.Close()
		resBody, _ := io.ReadAll(io.LimitReader(res.Body, 8<<20))
		if res.StatusCode/100 != 2 {
			return res.StatusCode, &ResponseError{Status: res.StatusCode, URL: endpoint, Body: truncate(resBody)}
		}
		if out != nil && len(bytes.TrimSpace(resBody)) > 0 {
			if err := json.Unmarshal(resBody, out); err != nil {
				return res.StatusCode, fmt.Errorf("xbl: decode %s: %w", endpoint, err)
			}
		}
		return res.StatusCode, nil
	}
	status, err := do()
	switch status {
	case http.StatusUnauthorized:
		// The XSTS token can be revoked before NotAfter (password change,
		// sign-out everywhere). One re-mint, then give up.
		c.Auth.ForceRefresh()
		_, err = do()
	case http.StatusTooManyRequests:
		// The limiter should make this rare; when it does happen the
		// service wants the whole window to pass before it resets.
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(profileRateWindow):
		}
		_, err = do()
	}
	return err
}

// ---- inbox and conversations ----

func (c *Client) GetInbox(ctx context.Context) (*Inbox, error) {
	var inbox Inbox
	err := c.request(ctx, http.MethodGet, messagingBase+"/inbox/primary", "2", nil, &inbox)
	return &inbox, err
}

func (c *Client) GetConversation(ctx context.Context, convType, convID string, maxItems int) (*Conversation, error) {
	if maxItems <= 0 {
		maxItems = 100
	}
	// Busy conversations answer 500 above roughly 100 items, so a large
	// request steps down rather than failing outright.
	for {
		var conv Conversation
		u := fmt.Sprintf("%s/conversations/%s/%s?maxItems=%d", messagingBase, convType, url.PathEscape(convID), maxItems)
		err := c.request(ctx, http.MethodGet, u, "2", nil, &conv)
		if err != nil && IsStatus(err, http.StatusInternalServerError) && maxItems > 50 {
			maxItems /= 2
			continue
		}
		return &conv, err
	}
}

// GetConversationWithUser returns the 1:1 conversation with a xuid. The id
// is deterministic, so this works even before any message has been sent.
func (c *Client) GetConversationWithUser(ctx context.Context, xuid string, maxItems int) (*Conversation, error) {
	if maxItems <= 0 {
		maxItems = 100
	}
	var conv Conversation
	u := fmt.Sprintf("%s/conversations/users/xuid(%s)?maxItems=%d", messagingBase, xuid, maxItems)
	err := c.request(ctx, http.MethodGet, u, "1", nil, &conv)
	return &conv, err
}

func (c *Client) GetGroups(ctx context.Context) ([]Group, error) {
	var resp struct {
		Groups []Group `json:"groups"`
	}
	err := c.request(ctx, http.MethodGet, messagingBase+"/groups", "1", nil, &resp)
	return resp.Groups, err
}

func (c *Client) GetGroup(ctx context.Context, groupID string) (*Group, error) {
	var resp struct {
		Group Group `json:"group"`
	}
	err := c.request(ctx, http.MethodGet, messagingBase+"/groups/"+url.PathEscape(groupID)+"/summary", "1", nil, &resp)
	return &resp.Group, err
}

// ---- sending ----

var urlRegex = regexp.MustCompile(`(?i)\b(?:https?://|www\.)[^\s<>"']+`)

// TextParts splits a message the way the official client does: URLs become
// weblink parts, everything else stays text.
func TextParts(text string) []ContentPart {
	var parts []ContentPart
	last := 0
	for _, loc := range urlRegex.FindAllStringIndex(text, -1) {
		if loc[0] > last {
			parts = append(parts, ContentPart{ContentType: PartText, Version: 0, Text: text[last:loc[0]]})
		}
		parts = append(parts, ContentPart{ContentType: PartWeblink, Version: 1, Text: text[loc[0]:loc[1]]})
		last = loc[1]
	}
	if last < len(text) {
		parts = append(parts, ContentPart{ContentType: PartText, Version: 0, Text: text[last:]})
	}
	return parts
}

func (c *Client) waitSend(ctx context.Context) error {
	return c.sendLimiter.Wait(ctx)
}

func (c *Client) SendToUser(ctx context.Context, xuid string, parts []ContentPart) (*SendResponse, error) {
	if err := c.waitSend(ctx); err != nil {
		return nil, err
	}
	var resp SendResponse
	u := fmt.Sprintf("%s/conversations/users/xuid(%s)", messagingBase, xuid)
	err := c.request(ctx, http.MethodPost, u, "1", map[string]any{"parts": parts}, &resp)
	return &resp, err
}

func (c *Client) SendToGroup(ctx context.Context, groupID, channelID string, parts []ContentPart) (*SendResponse, error) {
	if err := c.waitSend(ctx); err != nil {
		return nil, err
	}
	if channelID == "" {
		channelID = "0"
	}
	var resp SendResponse
	u := fmt.Sprintf("%s/groups/%s/channels/%s/messages", messagingBase, url.PathEscape(groupID), channelID)
	err := c.request(ctx, http.MethodPost, u, "2", map[string]any{"parts": parts}, &resp)
	return &resp, err
}

// UploadAttachment pushes raw bytes to the attachment store and returns the
// image part to send. fileType is png, jpg or gif.
func (c *Client) UploadAttachment(ctx context.Context, fileType string, data []byte, width, height int) (*ContentPart, error) {
	var slot UploadSlot
	if err := c.request(ctx, http.MethodGet, messagingBase+"/upload/"+fileType, "2", nil, &slot); err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, slot.UploadURI, bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	req.Header.Set("x-ms-blob-type", "BlockBlob")
	req.Header.Set("x-xbl-contract-version", "3")
	req.Header.Set("Content-Type", "application/octet-stream")
	res, err := c.http.Do(req)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	if res.StatusCode/100 != 2 {
		body, _ := io.ReadAll(io.LimitReader(res.Body, 4096))
		return nil, &ResponseError{Status: res.StatusCode, URL: "attachment upload", Body: truncate(body)}
	}
	if width == 0 || height == 0 {
		// The official client sends a fixed size and the service accepts it.
		width, height = 88, 88
	}
	return &ContentPart{
		ContentType:  PartImage,
		Version:      0,
		AttachmentID: slot.AttachmentID,
		FileType:     fileType,
		SizeInBytes:  int64(len(data)),
		Hash:         res.Header.Get("Content-MD5"),
		Width:        width,
		Height:       height,
	}, nil
}

// DownloadAttachment fetches an image part. downloadUri is a signed blob URL
// in every observed payload, but fall back to an authenticated GET if the
// unauthenticated one is refused.
func (c *Client) DownloadAttachment(ctx context.Context, downloadURI string) ([]byte, string, error) {
	get := func(withAuth bool) ([]byte, string, int, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, downloadURI, nil)
		if err != nil {
			return nil, "", 0, err
		}
		if withAuth {
			auth, err := c.Auth.Header(ctx)
			if err != nil {
				return nil, "", 0, err
			}
			req.Header.Set("Authorization", auth)
			req.Header.Set("x-xbl-contract-version", "2")
		}
		res, err := c.http.Do(req)
		if err != nil {
			return nil, "", 0, err
		}
		defer res.Body.Close()
		if res.StatusCode/100 != 2 {
			return nil, "", res.StatusCode, nil
		}
		data, err := io.ReadAll(io.LimitReader(res.Body, 50<<20))
		return data, res.Header.Get("Content-Type"), res.StatusCode, err
	}
	data, mime, status, err := get(false)
	if err != nil {
		return nil, "", err
	}
	if status/100 != 2 {
		data, mime, status, err = get(true)
		if err != nil {
			return nil, "", err
		}
		if status/100 != 2 {
			return nil, "", &ResponseError{Status: status, URL: "attachment download"}
		}
	}
	return data, mime, nil
}

// voiceProbeSpecs are the request variants tried against
// attachments.xboxlive.com/attachments/{id}. The route needs a fileType
// query (the bare path answers 400); the first variant that answers with
// audio is remembered.
type voiceProbeSpec struct {
	Query    string
	Accept   string
	Contract string
}

// fileType is the parameter the route recognises (aac answers a JSON
// errorCode rather than a bare 400); the values are the ones the upload
// endpoint accepts.
// wav is what the service actually serves (audio/wave); the others stay as
// fallbacks in case a future client uploads a different type.
var voiceProbeSpecs = []voiceProbeSpec{
	{"?fileType=wav", "*/*", "2"},
	{"?fileType=aac", "*/*", "2"},
	{"?fileType=silk", "*/*", "2"},
}

// VoiceProbe records one attempt so the caller can log what the service said.
type VoiceProbe struct {
	URL    string
	Accept string
	Status int
	Mime   string
	Body   string
}

// DownloadVoice fetches the audio of a voice part and its content type. A
// JSON answer is treated as metadata: any URL-looking field in it is
// followed once. The probes made are returned alongside any error.
func (c *Client) DownloadVoice(ctx context.Context, voiceAttachmentID string) ([]byte, string, []VoiceProbe, error) {
	base := "https://attachments.xboxlive.com/attachments/" + url.PathEscape(voiceAttachmentID)
	c.profileMu.Lock()
	known := c.voiceSpec
	c.profileMu.Unlock()
	specs := voiceProbeSpecs
	if known != nil {
		specs = []voiceProbeSpec{*known}
	}
	var probes []VoiceProbe
	fetch := func(target, accept, contract string, withAuth bool) ([]byte, string, int, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
		if err != nil {
			return nil, "", 0, err
		}
		if withAuth {
			auth, err := c.Auth.Header(ctx)
			if err != nil {
				return nil, "", 0, err
			}
			req.Header.Set("Authorization", auth)
			req.Header.Set("x-xbl-contract-version", contract)
			req.Header.Set("Accept-Language", "en-US")
		}
		req.Header.Set("Accept", accept)
		res, err := c.http.Do(req)
		if err != nil {
			return nil, "", 0, err
		}
		defer res.Body.Close()
		data, err := io.ReadAll(io.LimitReader(res.Body, 20<<20))
		return data, res.Header.Get("Content-Type"), res.StatusCode, err
	}
	for _, spec := range specs {
		target := base + spec.Query
		data, mime, status, err := fetch(target, spec.Accept, spec.Contract, true)
		if err != nil {
			return nil, "", probes, err
		}
		probes = append(probes, VoiceProbe{URL: target, Accept: spec.Accept + "/v" + spec.Contract, Status: status, Mime: mime, Body: truncate(data)})
		if status/100 != 2 {
			continue
		}
		if strings.HasPrefix(mime, "application/json") {
			var meta map[string]any
			if json.Unmarshal(data, &meta) == nil {
				for _, v := range meta {
					if str, ok := v.(string); ok && strings.HasPrefix(str, "https://") {
						d2, m2, s2, err := fetch(str, "*/*", "", false)
						if err != nil {
							return nil, "", probes, err
						}
						probes = append(probes, VoiceProbe{URL: str, Status: s2, Mime: m2, Body: fmt.Sprintf("%d bytes", len(d2))})
						if s2/100 == 2 && !strings.HasPrefix(m2, "application/json") {
							return d2, m2, probes, nil
						}
					}
				}
			}
			continue
		}
		if known == nil {
			spec := spec
			c.profileMu.Lock()
			c.voiceSpec = &spec
			c.profileMu.Unlock()
		}
		return data, mime, probes, nil
	}
	return nil, "", probes, errors.New("xbl: no voice download variant answered with audio")
}

// ---- activity feed items (game clips, screenshots) ----

// MediaURI is one downloadable rendition of a feed item.
type MediaURI struct {
	URI      string      `json:"uri"`
	FileSize int64       `json:"fileSize"`
	URIType  LooseString `json:"uriType"`
}

type Thumbnail struct {
	URI           string      `json:"uri"`
	FileSize      int64       `json:"fileSize"`
	ThumbnailType LooseString `json:"thumbnailType"`
}

// FeedItem is the subset of a game clip or screenshot record the bridge
// renders. Field names follow gameclipsmetadata / screenshotsmetadata.
type FeedItem struct {
	Kind              string      // "clip" or "screenshot"
	ID                string      // GameClipID or ScreenshotID, whichever is set
	GameClipID        string      `json:"gameClipId"`
	ScreenshotID      string      `json:"screenshotId"`
	UserCaption       string      `json:"userCaption"`
	TitleName         string      `json:"titleName"`
	ClipName          string      `json:"clipName"`
	DurationInSeconds float64     `json:"durationInSeconds"`
	Thumbnails        []Thumbnail `json:"thumbnails"`
	GameClipURIs      []MediaURI  `json:"gameClipUris"`
	ScreenshotURIs    []MediaURI  `json:"screenshotUris"`
}

// Best returns the largest rendition, preferring the Download type.
func (f *FeedItem) Best() *MediaURI {
	uris := f.GameClipURIs
	if len(uris) == 0 {
		uris = f.ScreenshotURIs
	}
	var best *MediaURI
	for i := range uris {
		u := &uris[i]
		if best == nil || (u.URIType == "Download" && best.URIType != "Download") || (u.URIType == best.URIType && u.FileSize > best.FileSize) || (best.URIType != "Download" && u.FileSize > best.FileSize) {
			best = u
		}
	}
	return best
}

func (f *FeedItem) LargestThumbnail() *Thumbnail {
	var best *Thumbnail
	for i := range f.Thumbnails {
		t := &f.Thumbnails[i]
		if best == nil || t.ThumbnailType == "Large" || (best.ThumbnailType != "Large" && t.FileSize > best.FileSize) {
			best = t
		}
	}
	return best
}

var feedLocatorRegex = regexp.MustCompile(`^(?:https?://)?(gameclipsmetadata|screenshotsmetadata)\.xboxlive\.com/users/xuid\((\d+)\)/scids/([0-9a-f-]+)/(clips|screenshots)/([0-9a-f-]+)$`)

// ErrFeedItemGone means the clip or screenshot was not in its owner's list.
// Unsaved captures are removed after a while, but the list may also be
// filtered by the owner's privacy settings, so FeedItemGoneError carries
// what was listed for the caller to log.
var ErrFeedItemGone = errors.New("xbl: feed item is no longer available")

type FeedItemGoneError struct {
	Locator string
	Listed  int
	Sample  []string
}

func (e *FeedItemGoneError) Error() string {
	return fmt.Sprintf("%v (owner list had %d items, e.g. %v)", ErrFeedItemGone, e.Listed, e.Sample)
}

func (e *FeedItemGoneError) Is(target error) bool { return target == ErrFeedItemGone }

type feedListResponse struct {
	GameClips   []FeedItem `json:"gameClips"`
	Screenshots []FeedItem `json:"screenshots"`
	PagingInfo  struct {
		ContinuationToken string `json:"continuationToken"`
	} `json:"pagingInfo"`
}

// GetFeedItem resolves a feedItem locator into its record. The per-item
// endpoint the locator names answers an empty object, so the owner's clip
// or screenshot list is walked instead and matched on id.
func (c *Client) GetFeedItem(ctx context.Context, locator string) (*FeedItem, error) {
	m := feedLocatorRegex.FindStringSubmatch(strings.TrimSpace(locator))
	if m == nil {
		return nil, fmt.Errorf("xbl: unrecognised feed item locator %q", locator)
	}
	host, xuid, kind, itemID := m[1], m[2], m[4], m[5]
	base := fmt.Sprintf("https://%s.xboxlive.com/users/xuid(%s)/%s?maxItems=100", host, xuid, kind)
	token := ""
	listed := 0
	var sample []string
	for page := 0; page < 10; page++ {
		u := base
		if token != "" {
			u += "&continuationToken=" + url.QueryEscape(token)
		}
		var resp feedListResponse
		if err := c.request(ctx, http.MethodGet, u, "1", nil, &resp); err != nil {
			return nil, err
		}
		items := resp.GameClips
		itemKind := "clip"
		if kind == "screenshots" {
			items = resp.Screenshots
			itemKind = "screenshot"
		}
		listed += len(items)
		for i := range items {
			items[i].ID = items[i].GameClipID
			if items[i].ID == "" {
				items[i].ID = items[i].ScreenshotID
			}
			if len(sample) < 3 {
				sample = append(sample, items[i].ID)
			}
			if strings.EqualFold(items[i].ID, itemID) {
				items[i].Kind = itemKind
				return &items[i], nil
			}
		}
		if resp.PagingInfo.ContinuationToken == "" || len(items) == 0 {
			break
		}
		token = resp.PagingInfo.ContinuationToken
	}
	return nil, &FeedItemGoneError{Locator: locator, Listed: listed, Sample: sample}
}

// DownloadMedia fetches a rendition or thumbnail; these are signed CDN URLs
// that need no Xbox authorization.
func (c *Client) DownloadMedia(ctx context.Context, mediaURL string, maxSize int64) ([]byte, string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, mediaURL, nil)
	if err != nil {
		return nil, "", err
	}
	res, err := c.http.Do(req)
	if err != nil {
		return nil, "", err
	}
	defer res.Body.Close()
	if res.StatusCode/100 != 2 {
		return nil, "", &ResponseError{Status: res.StatusCode, URL: "media download"}
	}
	data, err := io.ReadAll(io.LimitReader(res.Body, maxSize+1))
	if err != nil {
		return nil, "", err
	}
	if int64(len(data)) > maxSize {
		return nil, "", fmt.Errorf("xbl: media larger than %d bytes", maxSize)
	}
	return data, res.Header.Get("Content-Type"), nil
}

func (c *Client) TranscribeVoice(ctx context.Context, voiceAttachmentID string) (string, error) {
	var resp struct {
		Transcription string `json:"transcription"`
	}
	u := "https://attachments.xboxlive.com/attachments/" + url.PathEscape(voiceAttachmentID) + "/transcribe"
	err := c.request(ctx, http.MethodGet, u, "2", nil, &resp)
	return resp.Transcription, err
}

// ---- horizons and deletes ----

func (c *Client) SetHorizons(ctx context.Context, updates []HorizonUpdate) error {
	return c.request(ctx, http.MethodPut, messagingBase+"/conversations/horizon", "2",
		map[string]any{"conversations": updates}, nil)
}

// horizonUpdate builds one entry; channel is the group/channel pair for Group
// conversations and nil for 1:1.
func horizonUpdate(convType, convID, horizonType, upToMessageID string, channel *HorizonChannel) HorizonUpdate {
	u := HorizonUpdate{ConversationID: convID, ConversationType: convType, HorizonType: horizonType, Horizon: upToMessageID}
	if convType == ConversationGroup {
		u.Channel = channel
	}
	return u
}

func (c *Client) MarkRead(ctx context.Context, convType, convID, upToMessageID string, channel *HorizonChannel) error {
	return c.SetHorizons(ctx, []HorizonUpdate{horizonUpdate(convType, convID, "Read", upToMessageID, channel)})
}

func (c *Client) DeleteConversation(ctx context.Context, convType, convID, upToMessageID string, channel *HorizonChannel) error {
	return c.SetHorizons(ctx, []HorizonUpdate{horizonUpdate(convType, convID, "Delete", upToMessageID, channel)})
}

func (c *Client) DeleteMessage(ctx context.Context, convID, messageID string) error {
	u := fmt.Sprintf("%s/conversations/%s/messages/%s", messagingBase, url.PathEscape(convID), url.PathEscape(messageID))
	return c.request(ctx, http.MethodDelete, u, "1", nil, nil)
}

// ---- profiles ----

var profileSettings = []string{"Gamertag", "ModernGamertag", "ModernGamertagSuffix", "GameDisplayPicRaw"}

type profileResponse struct {
	ProfileUsers []struct {
		ID       string `json:"id"`
		Settings []struct {
			ID    string `json:"id"`
			Value string `json:"value"`
		} `json:"settings"`
	} `json:"profileUsers"`
}

func (r *profileResponse) profiles() map[string]*Profile {
	out := make(map[string]*Profile, len(r.ProfileUsers))
	for _, u := range r.ProfileUsers {
		p := &Profile{XUID: u.ID}
		for _, s := range u.Settings {
			switch s.ID {
			case "Gamertag":
				p.Gamertag = s.Value
			case "ModernGamertag":
				p.ModernGamertag = s.Value
			case "ModernGamertagSuffix":
				p.Suffix = s.Value
			case "GameDisplayPicRaw":
				p.DisplayPicRaw = s.Value
			}
		}
		out[u.ID] = p
	}
	return out
}

// GetProfiles looks up many xuids at once, serving what it can from the
// cache and fetching the rest in one batch. Missing xuids are simply absent
// from the result (privacy settings or deleted accounts).
func (c *Client) GetProfiles(ctx context.Context, xuids []string) (map[string]*Profile, error) {
	out := make(map[string]*Profile, len(xuids))
	var missing []string
	now := time.Now()
	c.profileMu.Lock()
	for _, x := range xuids {
		if cp, ok := c.profileCache[x]; ok && now.Before(cp.expires) {
			out[x] = cp.profile
		} else {
			missing = append(missing, x)
		}
	}
	c.profileMu.Unlock()
	if len(missing) == 0 {
		return out, nil
	}
	if err := c.profileLimiter.Wait(ctx); err != nil {
		return nil, err
	}
	var resp profileResponse
	err := c.request(ctx, http.MethodPost, profileBase+"/batch/profile/settings", "3", map[string]any{
		"settings": profileSettings,
		"userIds":  missing,
	}, &resp)
	if err != nil {
		return nil, err
	}
	fetched := resp.profiles()
	c.profileMu.Lock()
	for x, p := range fetched {
		c.profileCache[x] = cachedProfile{profile: p, expires: time.Now().Add(profileCacheTTL)}
		out[x] = p
	}
	c.profileMu.Unlock()
	return out, nil
}

func (c *Client) GetProfile(ctx context.Context, xuid string) (*Profile, error) {
	profiles, err := c.GetProfiles(ctx, []string{xuid})
	if err != nil {
		return nil, err
	}
	p, ok := profiles[xuid]
	if !ok {
		return nil, fmt.Errorf("xbl: no profile for xuid %s", xuid)
	}
	return p, nil
}

// LookupGamertag resolves a gamertag (classic or modern "name#1234") to a
// profile. The service matches modern gamertags without the suffix too.
func (c *Client) LookupGamertag(ctx context.Context, gamertag string) (*Profile, error) {
	gamertag = strings.TrimSpace(gamertag)
	if err := c.profileLimiter.Wait(ctx); err != nil {
		return nil, err
	}
	var resp profileResponse
	u := fmt.Sprintf("%s/gt(%s)/profile/settings?settings=%s", profileBase, url.PathEscape(gamertag), strings.Join(profileSettings, ","))
	if err := c.request(ctx, http.MethodGet, u, "3", nil, &resp); err != nil {
		return nil, err
	}
	for _, p := range resp.profiles() {
		c.profileMu.Lock()
		c.profileCache[p.XUID] = cachedProfile{profile: p, expires: time.Now().Add(profileCacheTTL)}
		c.profileMu.Unlock()
		return p, nil
	}
	return nil, fmt.Errorf("xbl: no player named %q", gamertag)
}

// DownloadImage fetches a profile picture or group image (public CDN URLs).
func (c *Client) DownloadImage(ctx context.Context, imageURL string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, imageURL, nil)
	if err != nil {
		return nil, err
	}
	res, err := c.http.Do(req)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	if res.StatusCode/100 != 2 {
		return nil, &ResponseError{Status: res.StatusCode, URL: imageURL}
	}
	return io.ReadAll(io.LimitReader(res.Body, 10<<20))
}

// ---- chat websocket auth ----

func (c *Client) GetChatAuthKey(ctx context.Context) (string, error) {
	var resp struct {
		AuthKey string `json:"AuthKey"`
	}
	u := fmt.Sprintf("%s/xuid(%s)/chat/auth", chatBase, c.XUID())
	if err := c.request(ctx, http.MethodGet, u, "2", nil, &resp); err != nil {
		return "", err
	}
	if resp.AuthKey == "" {
		return "", errors.New("xbl: chat auth returned no AuthKey")
	}
	return resp.AuthKey, nil
}
