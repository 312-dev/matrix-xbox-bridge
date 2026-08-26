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
	"encoding/json"
	"strings"
	"time"
)

// Wire types for xblmessaging.xboxlive.com. Field names follow the service.

const (
	ConversationOneToOne = "OneToOne"
	ConversationGroup    = "Group"

	// Sender xuid of Xbox system notices (Game Pass announcements etc).
	SystemXUID = "0"
)

// XboxTime handles the 7-fractional-digit ISO timestamps the service emits,
// including the "0001-01-01T00:00:00" it uses for "never".
type XboxTime struct{ time.Time }

func (t *XboxTime) UnmarshalJSON(b []byte) error {
	var s string
	if err := json.Unmarshal(b, &s); err != nil {
		return err
	}
	if s == "" {
		t.Time = time.Time{}
		return nil
	}
	parsed := parseXboxTime(s)
	if parsed.IsZero() {
		if p, err := time.Parse("2006-01-02T15:04:05", s); err == nil {
			parsed = p
		}
	}
	t.Time = parsed
	return nil
}

func (t XboxTime) MarshalJSON() ([]byte, error) {
	return json.Marshal(t.Time.UTC().Format("2006-01-02T15:04:05.0000000Z"))
}

// LooseString accepts a JSON string or number; the metadata services are
// inconsistent about which they emit for enum-like fields.
type LooseString string

func (x *LooseString) UnmarshalJSON(b []byte) error {
	s := strings.Trim(string(b), `"`)
	if s == "null" {
		s = ""
	}
	*x = LooseString(s)
	return nil
}

// XUIDNumber decodes fields the service sends as a JSON number even though
// every other xuid is a string (owner, directMentionPayload.users).
type XUIDNumber string

func (x *XUIDNumber) UnmarshalJSON(b []byte) error {
	s := strings.Trim(string(b), `"`)
	if s == "null" {
		s = ""
	}
	*x = XUIDNumber(s)
	return nil
}

type ContentPart struct {
	ContentType   string   `json:"contentType"`
	Version       int      `json:"version"`
	Text          string   `json:"text,omitempty"`
	UnsuitableFor []string `json:"unsuitableFor,omitempty"`

	// weblinkMedia
	MediaType string `json:"mediaType,omitempty"`
	MediaURI  string `json:"mediaUri,omitempty"`

	// image
	AttachmentID string `json:"attachmentId,omitempty"`
	FileType     string `json:"filetype,omitempty"`
	SizeInBytes  int64  `json:"sizeInBytes,omitempty"`
	Hash         string `json:"hash,omitempty"`
	Height       int    `json:"height,omitempty"`
	Width        int    `json:"width,omitempty"`
	DownloadURI  string `json:"downloadUri,omitempty"`

	// feedItem
	Locator string `json:"locator,omitempty"`

	// voice
	Duration          float64 `json:"duration,omitempty"`
	VoiceAttachmentID string  `json:"voiceAttachmentId,omitempty"`

	// directMention
	XUID string `json:"xuid,omitempty"`

	// title (a shared game); the service's field names for this part are
	// not documented, so the common candidates are mapped and the raw part
	// is logged when none fit.
	TitleID   string `json:"titleId,omitempty"`
	TitleName string `json:"titleName,omitempty"`
	Name      string `json:"name,omitempty"`
	ImageURI  string `json:"imageUri,omitempty"`
}

const (
	PartText          = "text"
	PartWeblink       = "weblink"
	PartWeblinkMedia  = "weblinkMedia"
	PartImage         = "image"
	PartFeedItem      = "feedItem"
	PartVoice         = "voice"
	PartDirectMention = "directMention"
	PartTitle         = "title"
)

type ContentPayload struct {
	Content struct {
		Parts []ContentPart `json:"parts"`
	} `json:"content"`
}

type Message struct {
	ContentPayload      *ContentPayload `json:"contentPayload,omitempty"`
	Timestamp           XboxTime        `json:"timestamp"`
	LastUpdateTimestamp XboxTime        `json:"lastUpdateTimestamp"`
	Type                string          `json:"type"`
	NetworkID           string          `json:"networkId"`
	ConversationType    string          `json:"conversationType"`
	ConversationID      string          `json:"conversationId"`
	Sender              string          `json:"sender"`
	Owner               XUIDNumber      `json:"owner"`
	MessageID           string          `json:"messageId"`
	Clock               string          `json:"clock"`
	IsDeleted           bool            `json:"isDeleted"`
	IsServerUpdated     bool            `json:"isServerUpdated"`
}

func (m *Message) Parts() []ContentPart {
	if m.ContentPayload == nil {
		return nil
	}
	return m.ContentPayload.Content.Parts
}

const (
	MessageTypeContent    = "ContentMessage"
	MessageTypeSetHorizon = "SetHorizon"
	MessageTypeJoinChat   = "JoinChatChannel"
)

type Conversation struct {
	Timestamp           XboxTime  `json:"timestamp"`
	NetworkID           string    `json:"networkId"`
	Type                string    `json:"type"`
	ConversationID      string    `json:"conversationId"`
	VoiceID             string    `json:"voiceId"`
	Participants        []string  `json:"participants"`
	Folder              string    `json:"folder"`
	ReadHorizon         string    `json:"readHorizon"`
	DeleteHorizon       string    `json:"deleteHorizon"`
	IsRead              bool      `json:"isRead"`
	Muted               bool      `json:"muted"`
	NotificationOptions string    `json:"notificationOptions"`
	LastMessage         *Message  `json:"lastMessage,omitempty"`
	Messages            []Message `json:"messages,omitempty"`
	ContinuationToken   *string   `json:"continuationToken"`

	// Group only
	GroupType       string `json:"groupType,omitempty"`
	Owner           string `json:"owner,omitempty"`
	Name            string `json:"name,omitempty"`
	DisplayImageURL string `json:"displayImageUrl,omitempty"`
}

// OtherParticipant returns the counterpart xuid of a 1:1 conversation.
func (c *Conversation) OtherParticipant(self string) string {
	for _, p := range c.Participants {
		if p != self {
			return p
		}
	}
	return ""
}

type Inbox struct {
	Folder        string         `json:"folder"`
	TotalCount    int            `json:"totalCount"`
	UnreadCount   int            `json:"unreadCount"`
	Conversations []Conversation `json:"conversations"`
}

type Group struct {
	Timestamp       XboxTime  `json:"timestamp"`
	GroupID         string    `json:"groupId"`
	GroupName       string    `json:"groupName"`
	GroupType       string    `json:"groupType"`
	DisplayImageURL string    `json:"displayImageUrl"`
	CanInvite       bool      `json:"canInvite"`
	Owner           string    `json:"owner"`
	Participants    []string  `json:"participants"`
	Channels        []Channel `json:"channels"`
}

type Channel struct {
	Timestamp          XboxTime `json:"timestamp"`
	ID                 string   `json:"id"`
	VoiceID            string   `json:"voiceId"`
	ChannelID          string   `json:"channelId"`
	ChannelName        string   `json:"channelName"`
	ConsumptionHorizon string   `json:"consumptionHorizon"`
	IsRead             bool     `json:"isRead"`
}

type SendResponse struct {
	MessageID      string `json:"messageId"`
	ConversationID string `json:"conversationId"`
}

type UploadSlot struct {
	UploadURI    string `json:"uploadUri"`
	AttachmentID string `json:"attachmentId"`
}

type HorizonUpdate struct {
	ConversationID   string `json:"conversationId"`
	ConversationType string `json:"conversationType"`
	HorizonType      string `json:"horizonType"` // Read or Delete
	Horizon          string `json:"horizon"`
	// Required for Group conversations; the service answers 500 without it.
	Channel *HorizonChannel `json:"channel,omitempty"`
}

type HorizonChannel struct {
	GroupID   string `json:"groupId"`
	ChannelID string `json:"channelId"`
}

// Profile is the subset of profile.xboxlive.com settings the bridge renders.
type Profile struct {
	XUID           string
	Gamertag       string
	ModernGamertag string
	Suffix         string
	DisplayPicRaw  string
}

// DisplayName prefers the modern "name#1234" form when the suffix exists.
func (p *Profile) DisplayName() string {
	if p.ModernGamertag != "" {
		if p.Suffix != "" {
			return p.ModernGamertag + "#" + p.Suffix
		}
		return p.ModernGamertag
	}
	return p.Gamertag
}

// ---- chat.xboxlive.com websocket frames ----

type ChatChannel struct {
	Type string `json:"type"`
	ID   string `json:"id,omitempty"`
}

type ChatFrame struct {
	MessageType          string          `json:"messageType"`
	ClientSeqNum         int64           `json:"clientSeqNum"`
	MessageTime          string          `json:"messageTime,omitempty"`
	SenderXUID           string          `json:"senderXuid,omitempty"`
	SenderGamertag       string          `json:"senderGamertag,omitempty"`
	Channel              ChatChannel     `json:"channel"`
	MessageID            string          `json:"messageId,omitempty"`
	FlagServerOriginated bool            `json:"flagServerOriginated,omitempty"`
	FlagLurk             bool            `json:"flagLurk,omitempty"`
	ConnectionID         string          `json:"connectionId,omitempty"`
	Payload              json.RawMessage `json:"payload,omitempty"`
}

const (
	ChatFrameWhoAmI      = "WhoAmI"
	ChatFrameJoinChannel = "JoinChannel"
	ChatFrameNoOp        = "NoOp"
	ChatFrameXboxMessage = "XboxMessage"
)

// ChatPayload is the XboxMessage payload: a Message plus notification extras.
type ChatPayload struct {
	Message
	SetHorizonPayload *struct {
		Conversations []HorizonUpdate `json:"conversations"`
	} `json:"setHorizonPayload,omitempty"`
	JoinChatChannelPayload *struct {
		GroupID   string `json:"groupId"`
		ChannelID string `json:"channelId"`
	} `json:"joinChatChannelPayload,omitempty"`
}
