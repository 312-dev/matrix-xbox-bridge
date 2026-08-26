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

package connector

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/rs/zerolog"
	"go.mau.fi/util/exmime"
	"maunium.net/go/mautrix/bridgev2"
	"maunium.net/go/mautrix/bridgev2/database"
	"maunium.net/go/mautrix/bridgev2/networkid"
	"maunium.net/go/mautrix/bridgev2/simplevent"
	"maunium.net/go/mautrix/event"

	"github.com/312-dev/matrix-xbox-bridge/pkg/xbl"
)

// Inbound path. Both the periodic inbox poll and the realtime socket end up
// queueing ChatResync events; the bridge compares LatestMessageTS with the
// newest bridged message and pulls anything missing through FetchMessages,
// so the two sources share one code path and dedupe by message id.

func (xc *XboxClient) syncInbox(ctx context.Context) {
	xc.syncLock.Lock()
	defer xc.syncLock.Unlock()
	log := zerolog.Ctx(ctx)
	inbox, err := xc.Client.GetInbox(ctx)
	if err != nil {
		log.Err(err).Msg("Failed to fetch inbox")
		xc.reportError(err)
		return
	}
	groups := map[string]*xbl.Group{}
	if groupList, err := xc.Client.GetGroups(ctx); err != nil {
		log.Warn().Err(err).Msg("Failed to fetch groups")
	} else {
		for i := range groupList {
			for _, ch := range groupList[i].Channels {
				groups[strings.ToLower(ch.ID)] = &groupList[i]
			}
		}
	}
	for i := range inbox.Conversations {
		conv := &inbox.Conversations[i]
		if xc.skipConversation(conv) {
			continue
		}
		var lastTS time.Time
		if conv.LastMessage != nil {
			lastTS = conv.LastMessage.Timestamp.Time
		}
		createPortal := true
		if maxAge := xc.Main.Config.MaxChatAgeDays; maxAge > 0 && !lastTS.IsZero() {
			createPortal = time.Since(lastTS) < time.Duration(maxAge)*24*time.Hour
		}
		log.Debug().Str("conversation_id", conv.ConversationID).Int("inbox_total", inbox.TotalCount).Int("inbox_listed", len(inbox.Conversations)).Time("conv_ts", conv.Timestamp.Time).Time("last_ts", lastTS).Bool("create_portal", createPortal).Msg("Inbox conversation")
		xc.UserLogin.QueueRemoteEvent(&simplevent.ChatResync{
			EventMeta: simplevent.EventMeta{
				Type:         bridgev2.RemoteEventChatResync,
				PortalKey:    xc.makePortalKey(conv.ConversationID),
				CreatePortal: createPortal,
				LogContext: func(c zerolog.Context) zerolog.Context {
					return c.Str("conversation_id", conv.ConversationID).Str("conversation_type", conv.Type)
				},
			},
			ChatInfo:        xc.wrapChatInfo(ctx, conv, groups[strings.ToLower(conv.ConversationID)]),
			LatestMessageTS: lastTS,
		})
	}
}

func (xc *XboxClient) skipConversation(conv *xbl.Conversation) bool {
	if conv.Type == xbl.ConversationOneToOne && !xc.Main.Config.BridgeSystemMessages {
		for _, p := range conv.Participants {
			if p == xbl.SystemXUID {
				return true
			}
		}
	}
	return false
}

func (xc *XboxClient) handleRealtime(payload *xbl.ChatPayload) {
	ctx := xc.UserLogin.Log.WithContext(xc.Main.Bridge.BackgroundCtx)
	switch payload.Type {
	case xbl.MessageTypeContent:
		xc.handleRealtimeMessage(ctx, &payload.Message)
	case xbl.MessageTypeSetHorizon:
		if payload.SetHorizonPayload == nil {
			return
		}
		for _, h := range payload.SetHorizonPayload.Conversations {
			if h.HorizonType != "Read" {
				continue
			}
			xc.UserLogin.QueueRemoteEvent(&simplevent.Receipt{
				EventMeta: simplevent.EventMeta{
					Type:      bridgev2.RemoteEventReadReceipt,
					PortalKey: xc.makePortalKey(h.ConversationID),
					Sender:    bridgev2.EventSender{IsFromMe: true, SenderLogin: xc.UserLogin.ID, Sender: makeUserID(xc.XUID)},
				},
				LastTarget: makeMessageID(h.ConversationID, h.Horizon),
			})
		}
	case xbl.MessageTypeJoinChat:
		// Added to a group: the next inbox sync creates the room.
		go xc.syncInbox(ctx)
	}
}

func (xc *XboxClient) handleRealtimeMessage(ctx context.Context, msg *xbl.Message) {
	if msg.Sender == xbl.SystemXUID && !xc.Main.Config.BridgeSystemMessages {
		return
	}
	portalKey := xc.makePortalKey(msg.ConversationID)
	if msg.IsDeleted {
		xc.UserLogin.QueueRemoteEvent(&simplevent.MessageRemove{
			EventMeta: simplevent.EventMeta{
				Type:      bridgev2.RemoteEventMessageRemove,
				PortalKey: portalKey,
				Sender:    xc.senderFor(msg.Sender),
				Timestamp: msg.LastUpdateTimestamp.Time,
			},
			TargetMessage: makeMessageID(msg.ConversationID, msg.MessageID),
		})
		return
	}
	portal, err := xc.Main.Bridge.GetExistingPortalByKey(ctx, portalKey)
	if err != nil {
		zerolog.Ctx(ctx).Err(err).Msg("Failed to look up portal for realtime message")
		return
	}
	if portal == nil || portal.MXID == "" {
		// First message in a new conversation: let the resync path create
		// the room with full member info and backfill this message.
		go xc.syncInbox(ctx)
		return
	}
	xc.UserLogin.QueueRemoteEvent(&simplevent.Message[*xbl.Message]{
		EventMeta: simplevent.EventMeta{
			Type:      bridgev2.RemoteEventMessage,
			PortalKey: portalKey,
			Sender:    xc.senderFor(msg.Sender),
			Timestamp: msg.Timestamp.Time,
			LogContext: func(c zerolog.Context) zerolog.Context {
				return c.Str("message_id", msg.MessageID).Str("conversation_id", msg.ConversationID)
			},
		},
		ID:                 makeMessageID(msg.ConversationID, msg.MessageID),
		Data:               msg,
		ConvertMessageFunc: xc.convertMessage,
	})
}

func (xc *XboxClient) senderFor(xuid string) bridgev2.EventSender {
	if xuid == xc.XUID {
		return bridgev2.EventSender{IsFromMe: true, SenderLogin: xc.UserLogin.ID, Sender: makeUserID(xuid)}
	}
	return bridgev2.EventSender{Sender: makeUserID(xuid)}
}

// ---- backfill ----

func (xc *XboxClient) FetchMessages(ctx context.Context, params bridgev2.FetchMessagesParams) (*bridgev2.FetchMessagesResponse, error) {
	meta := params.Portal.Metadata.(*PortalMetadata)
	convType := meta.Type
	if convType == "" {
		convType = xbl.ConversationOneToOne
	}
	limit := params.Count
	if limit <= 0 {
		limit = xc.Main.Config.BackfillLimit
	}
	if limit <= 0 {
		limit = 50
	}
	conv, err := xc.Client.GetConversation(ctx, convType, string(params.Portal.ID), limit)
	if err != nil {
		return nil, err
	}
	// The bridge wants oldest first. The service's own order is not stable
	// across endpoints, so sort rather than assume a direction.
	sort.SliceStable(conv.Messages, func(i, j int) bool {
		return conv.Messages[i].Timestamp.Time.Before(conv.Messages[j].Timestamp.Time)
	})
	messages := make([]*bridgev2.BackfillMessage, 0, len(conv.Messages))
	for i := range conv.Messages {
		m := &conv.Messages[i]
		if m.Type != xbl.MessageTypeContent {
			continue
		}
		if m.Sender == xbl.SystemXUID && !xc.Main.Config.BridgeSystemMessages {
			continue
		}
		if params.AnchorMessage != nil {
			ts := m.Timestamp.Time
			if params.Forward && !ts.After(params.AnchorMessage.Timestamp) {
				continue
			}
			if !params.Forward && !ts.Before(params.AnchorMessage.Timestamp) {
				continue
			}
		}
		converted, err := xc.convertMessage(ctx, params.Portal, xc.intentFor(ctx, params.Portal, m.Sender), m)
		if err != nil {
			return nil, err
		}
		messages = append(messages, &bridgev2.BackfillMessage{
			ConvertedMessage: converted,
			Sender:           xc.senderFor(m.Sender),
			ID:               makeMessageID(conv.ConversationID, m.MessageID),
			Timestamp:        m.Timestamp.Time,
		})
	}
	return &bridgev2.FetchMessagesResponse{
		Messages: messages,
		HasMore:  false,
		Forward:  params.Forward,
		MarkRead: conv.IsRead,
	}, nil
}

func (xc *XboxClient) intentFor(ctx context.Context, portal *bridgev2.Portal, xuid string) bridgev2.MatrixAPI {
	if xuid == xc.XUID {
		if dp := xc.UserLogin.User.DoublePuppet(ctx); dp != nil {
			return dp
		}
	}
	ghost, err := xc.Main.Bridge.GetGhostByID(ctx, makeUserID(xuid))
	if err != nil || ghost == nil {
		return xc.Main.Bridge.Bot
	}
	return ghost.Intent
}

// ---- conversion ----

func (xc *XboxClient) convertMessage(ctx context.Context, portal *bridgev2.Portal, intent bridgev2.MatrixAPI, msg *xbl.Message) (*bridgev2.ConvertedMessage, error) {
	parts := msg.Parts()
	if msg.IsDeleted {
		return notice("Deleted"), nil
	}
	if len(parts) == 0 {
		return notice(fmt.Sprintf("Unsupported Xbox message (%s)", msg.Type)), nil
	}
	var text strings.Builder
	out := &bridgev2.ConvertedMessage{}
	for _, part := range parts {
		switch part.ContentType {
		case xbl.PartText, xbl.PartWeblink, xbl.PartDirectMention:
			text.WriteString(part.Text)
		case xbl.PartWeblinkMedia:
			if part.Text != "" {
				text.WriteString(part.Text)
			} else {
				text.WriteString(part.MediaURI)
			}
		case xbl.PartImage:
			out.Parts = append(out.Parts, xc.convertImage(ctx, portal, intent, &part, len(out.Parts)))
		case xbl.PartVoice:
			out.Parts = append(out.Parts, xc.convertVoice(ctx, portal, intent, &part, len(out.Parts)))
		case xbl.PartFeedItem:
			out.Parts = append(out.Parts, xc.convertFeedItem(ctx, portal, intent, &part, len(out.Parts)))
		case xbl.PartTitle:
			name := part.TitleName
			if name == "" {
				name = part.Name
			}
			if name == "" {
				name = part.Text
			}
			if name != "" {
				text.WriteString("Shared a game: " + name)
			} else {
				text.WriteString("Shared a game")
				if part.TitleID != "" {
					text.WriteString(" (title " + part.TitleID + ")")
				}
			}
			rawPart, _ := json.Marshal(part)
			zerolog.Ctx(ctx).Debug().RawJSON("title_part", rawPart).Msg("Bridged title part")
		default:
			rawPart, _ := json.Marshal(part)
			zerolog.Ctx(ctx).Warn().Str("content_type", part.ContentType).RawJSON("part", rawPart).Msg("Unsupported content part")
			text.WriteString(fmt.Sprintf("[unsupported %s part]", part.ContentType))
		}
	}
	if body := strings.TrimSpace(text.String()); body != "" {
		content := &event.MessageEventContent{MsgType: event.MsgText, Body: body}
		part := &bridgev2.ConvertedMessagePart{Type: event.EventMessage, Content: content}
		if len(out.Parts) > 0 {
			part.ID = networkid.PartID(fmt.Sprintf("%d", len(out.Parts)))
		}
		out.Parts = append(out.Parts, part)
	}
	if len(out.Parts) == 0 {
		return notice("Empty Xbox message"), nil
	}
	out.MergeCaption()
	return out, nil
}

func notice(body string) *bridgev2.ConvertedMessage {
	return &bridgev2.ConvertedMessage{Parts: []*bridgev2.ConvertedMessagePart{{
		Type:    event.EventMessage,
		Content: &event.MessageEventContent{MsgType: event.MsgNotice, Body: body},
	}}}
}

func (xc *XboxClient) convertImage(ctx context.Context, portal *bridgev2.Portal, intent bridgev2.MatrixAPI, part *xbl.ContentPart, index int) *bridgev2.ConvertedMessagePart {
	content := &event.MessageEventContent{MsgType: event.MsgImage}
	out := &bridgev2.ConvertedMessagePart{Type: event.EventMessage, Content: content}
	if index > 0 {
		out.ID = networkid.PartID(fmt.Sprintf("%d", index))
	}
	if part.DownloadURI == "" {
		content.MsgType = event.MsgNotice
		content.Body = "Image attachment without a download link"
		return out
	}
	data, mime, err := xc.Client.DownloadAttachment(ctx, part.DownloadURI)
	if err != nil {
		zerolog.Ctx(ctx).Warn().Err(err).Msg("Failed to download image attachment")
		content.MsgType = event.MsgNotice
		content.Body = "Failed to download image attachment"
		return out
	}
	if mime == "" || mime == "application/octet-stream" {
		mime = http.DetectContentType(data)
	}
	fileName := "image" + exmime.ExtensionFromMimetype(mime)
	content.URL, content.File, err = intent.UploadMedia(ctx, portal.MXID, data, fileName, mime)
	if err != nil {
		zerolog.Ctx(ctx).Warn().Err(err).Msg("Failed to reupload image attachment")
		content.MsgType = event.MsgNotice
		content.Body = "Failed to reupload image attachment"
		return out
	}
	content.Body = fileName
	content.FileName = fileName
	content.Info = &event.FileInfo{MimeType: mime, Size: len(data), Width: part.Width, Height: part.Height}
	return out
}

// convertVoice delivers the audio as m.audio, or the transcript alone when
// the audio cannot be fetched.
func (xc *XboxClient) convertVoice(ctx context.Context, portal *bridgev2.Portal, intent bridgev2.MatrixAPI, part *xbl.ContentPart, index int) *bridgev2.ConvertedMessagePart {
	log := zerolog.Ctx(ctx)
	// duration is in milliseconds on the wire.
	caption := "Voice message"
	if part.Duration > 0 {
		caption = fmt.Sprintf("Voice message (%.0fs)", part.Duration/1000)
	}
	content := &event.MessageEventContent{MsgType: event.MsgText, Body: caption}
	out := &bridgev2.ConvertedMessagePart{Type: event.EventMessage, Content: content}
	if index > 0 {
		out.ID = networkid.PartID(fmt.Sprintf("%d", index))
	}
	transcriptFallback := func() {
		if transcript, err := xc.Client.TranscribeVoice(ctx, part.VoiceAttachmentID); err == nil && transcript != "" {
			content.Body = caption + ": " + transcript
		}
	}
	data, mime, probes, err := xc.Client.DownloadVoice(ctx, part.VoiceAttachmentID)
	if err != nil {
		rawPart, _ := json.Marshal(part)
		log.Warn().Err(err).
			Str("voice_attachment_id", part.VoiceAttachmentID).
			RawJSON("voice_part", rawPart).
			Interface("probes", probes).
			Msg("Failed to download voice message, sending transcript only")
		transcriptFallback()
		return out
	}
	if mime == "" || mime == "application/octet-stream" {
		mime = http.DetectContentType(data)
	}
	fileName := "voice" + exmime.ExtensionFromMimetype(mime)
	url, file, err := intent.UploadMedia(ctx, portal.MXID, data, fileName, mime)
	if err != nil {
		log.Warn().Err(err).Msg("Failed to reupload voice message, sending transcript only")
		transcriptFallback()
		return out
	}
	log.Debug().Str("mime", mime).Int("size", len(data)).Msg("Bridged voice message audio")
	content.MsgType = event.MsgAudio
	content.URL = url
	content.File = file
	content.FileName = fileName
	content.Info = &event.FileInfo{MimeType: mime, Size: len(data), Duration: int(part.Duration)}
	content.MSC3245Voice = &event.MSC3245Voice{}
	return out
}

// Largest clip the bridge will re-upload; Synapse's max_upload_size is
// 100M and the room should not fill with multi-hundred-MB captures.
const feedMediaMaxSize = 90 * 1024 * 1024

// convertFeedItem renders a shared game clip as m.video (or a screenshot as
// m.image) with its thumbnail, falling back to a caption with the metadata
// link when the media cannot be fetched.
func (xc *XboxClient) convertFeedItem(ctx context.Context, portal *bridgev2.Portal, intent bridgev2.MatrixAPI, part *xbl.ContentPart, index int) *bridgev2.ConvertedMessagePart {
	log := zerolog.Ctx(ctx)
	content := &event.MessageEventContent{MsgType: event.MsgText, Body: "Shared an activity feed item"}
	out := &bridgev2.ConvertedMessagePart{Type: event.EventMessage, Content: content}
	if index > 0 {
		out.ID = networkid.PartID(fmt.Sprintf("%d", index))
	}
	if part.Locator != "" {
		content.Body += " (" + part.Locator + ")"
	}
	item, err := xc.Client.GetFeedItem(ctx, part.Locator)
	if errors.Is(err, xbl.ErrFeedItemGone) {
		log.Info().Err(err).Str("locator", part.Locator).Msg("Feed item not in owner's list")
		kind := "Game clip"
		if strings.Contains(part.Locator, "screenshots") {
			kind = "Screenshot"
		}
		content.Body = kind + " (no longer available on Xbox)"
		return out
	} else if err != nil {
		log.Warn().Err(err).Str("locator", part.Locator).Msg("Failed to resolve feed item")
		return out
	}
	caption := item.TitleName
	if item.Kind == "clip" {
		caption = "Game clip"
		if item.TitleName != "" {
			caption += " from " + item.TitleName
		}
		if item.DurationInSeconds > 0 {
			caption += fmt.Sprintf(" (%.0fs)", item.DurationInSeconds)
		}
	} else if item.TitleName != "" {
		caption = "Screenshot from " + item.TitleName
	} else {
		caption = "Screenshot"
	}
	if item.UserCaption != "" {
		caption += ": " + item.UserCaption
	}
	content.Body = caption
	best := item.Best()
	if best == nil {
		return out
	}
	data, mime, err := xc.Client.DownloadMedia(ctx, best.URI, feedMediaMaxSize)
	if err != nil {
		log.Warn().Err(err).Str("locator", part.Locator).Msg("Failed to download feed item media, sending caption only")
		return out
	}
	if mime == "" || mime == "application/octet-stream" {
		mime = http.DetectContentType(data)
	}
	fileName := item.Kind + exmime.ExtensionFromMimetype(mime)
	mxc, file, err := intent.UploadMedia(ctx, portal.MXID, data, fileName, mime)
	if err != nil {
		log.Warn().Err(err).Msg("Failed to reupload feed item media, sending caption only")
		return out
	}
	if item.Kind == "clip" {
		content.MsgType = event.MsgVideo
	} else {
		content.MsgType = event.MsgImage
	}
	content.URL = mxc
	content.File = file
	content.FileName = fileName
	content.Info = &event.FileInfo{MimeType: mime, Size: len(data), Duration: int(item.DurationInSeconds * 1000)}
	if thumb := item.LargestThumbnail(); thumb != nil && item.Kind == "clip" {
		if tdata, tmime, err := xc.Client.DownloadMedia(ctx, thumb.URI, 5<<20); err == nil {
			if tmime == "" || tmime == "application/octet-stream" {
				tmime = http.DetectContentType(tdata)
			}
			if turl, tfile, err := intent.UploadMedia(ctx, portal.MXID, tdata, "thumbnail"+exmime.ExtensionFromMimetype(tmime), tmime); err == nil {
				content.Info.ThumbnailURL = turl
				content.Info.ThumbnailFile = tfile
				content.Info.ThumbnailInfo = &event.FileInfo{MimeType: tmime, Size: len(tdata)}
			}
		}
	}
	log.Debug().Str("kind", item.Kind).Str("mime", mime).Int("size", len(data)).Msg("Bridged feed item media")
	return out
}

// Compile-time reminder that bridgev2.Message metadata stays nil.
var _ = database.Message{}
