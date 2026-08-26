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
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	_ "image/gif"
	_ "image/jpeg"
	_ "image/png"
	"time"

	"maunium.net/go/mautrix/bridgev2"
	"maunium.net/go/mautrix/bridgev2/database"
	"maunium.net/go/mautrix/event"

	"github.com/312-dev/matrix-xbox-bridge/pkg/xbl"
)

var errMessageTooLong = bridgev2.WrapErrorInStatus(fmt.Errorf("Xbox messages are limited to %d characters", xbl.MaxTextLength)).
	WithIsCertain(true).WithSendNotice(true).WithErrorAsMessage().WithErrorReason(event.MessageStatusUnsupported)

// Every outbound message is a human-typed Matrix event relayed once; the
// bridge never originates messages on its own, and the per-login limiter in
// xbl.Client caps the rate regardless of what the Matrix side does.

func (xc *XboxClient) HandleMatrixMessage(ctx context.Context, msg *bridgev2.MatrixMessage) (*bridgev2.MatrixMessageResponse, error) {
	meta := msg.Portal.Metadata.(*PortalMetadata)
	var parts []xbl.ContentPart
	switch msg.Content.MsgType {
	case event.MsgText, event.MsgNotice:
		if len(msg.Content.Body) > xbl.MaxTextLength {
			return nil, errMessageTooLong
		}
		parts = xbl.TextParts(msg.Content.Body)
	case event.MsgEmote:
		parts = xbl.TextParts("* " + msg.Content.Body)
	case event.MsgImage:
		data, err := xc.Main.Bridge.Bot.DownloadMedia(ctx, msg.Content.URL, msg.Content.File)
		if err != nil {
			return nil, fmt.Errorf("%w: %w", bridgev2.ErrMediaDownloadFailed, err)
		}
		if len(data) > attachmentMaxSize {
			return nil, bridgev2.ErrMediaTooLarge
		}
		fileType, err := xboxFileType(msg.Content.Info)
		if err != nil {
			return nil, err
		}
		width, height := 0, 0
		if cfg, _, err := image.DecodeConfig(bytes.NewReader(data)); err == nil {
			width, height = cfg.Width, cfg.Height
		}
		part, err := xc.Client.UploadAttachment(ctx, fileType, data, width, height)
		if err != nil {
			return nil, wrapSendError(err)
		}
		parts = []xbl.ContentPart{*part}
	default:
		return nil, fmt.Errorf("%w %s", bridgev2.ErrUnsupportedMessageType, msg.Content.MsgType)
	}
	if len(parts) == 0 {
		return nil, fmt.Errorf("%w: empty message", bridgev2.ErrUnsupportedMessageType)
	}

	var resp *xbl.SendResponse
	var err error
	switch meta.Type {
	case xbl.ConversationGroup:
		if meta.GroupID == "" {
			return nil, errors.New("group portal has no group id, run sync first")
		}
		resp, err = xc.Client.SendToGroup(ctx, meta.GroupID, meta.ChannelID, parts)
	default:
		if meta.OtherXUID == "" {
			return nil, errors.New("portal has no counterpart xuid, run sync first")
		}
		resp, err = xc.Client.SendToUser(ctx, meta.OtherXUID, parts)
	}
	if err != nil {
		return nil, wrapSendError(err)
	}
	if resp.MessageID == "" {
		return nil, errors.New("Xbox accepted the message but returned no id")
	}
	convID := resp.ConversationID
	if convID == "" {
		convID = string(msg.Portal.ID)
	}
	return &bridgev2.MatrixMessageResponse{
		DB: &database.Message{
			ID:        makeMessageID(convID, resp.MessageID),
			SenderID:  makeUserID(xc.XUID),
			Timestamp: time.Now(),
		},
	}, nil
}

// wrapSendError turns service responses into statuses the bridge can show.
// 4xx means the message definitely did not go out (blocked, privacy
// settings, throttled); the room gets a notice instead of a silent retry.
func wrapSendError(err error) error {
	var re *xbl.ResponseError
	if errors.As(err, &re) {
		certain := re.Status >= 400 && re.Status < 500
		msg := err
		switch re.Status {
		case 403:
			msg = errors.New("Xbox refused the message: the recipient's privacy settings or a block prevent it")
		case 429:
			msg = errors.New("Xbox is rate limiting this account, try again in a minute")
		}
		return bridgev2.WrapErrorInStatus(msg).WithIsCertain(certain).WithSendNotice(true).WithErrorAsMessage()
	}
	return err
}

func xboxFileType(info *event.FileInfo) (string, error) {
	mime := ""
	if info != nil {
		mime = info.MimeType
	}
	switch mime {
	case "image/png":
		return "png", nil
	case "image/jpeg":
		return "jpg", nil
	case "image/gif":
		return "gif", nil
	default:
		return "", fmt.Errorf("%w: %s", bridgev2.ErrUnsupportedMediaType, mime)
	}
}

func (xc *XboxClient) HandleMatrixReadReceipt(ctx context.Context, msg *bridgev2.MatrixReadReceipt) error {
	meta := msg.Portal.Metadata.(*PortalMetadata)
	var target *database.Message
	if msg.ExactMessage != nil {
		target = msg.ExactMessage
	} else {
		var err error
		target, err = xc.Main.Bridge.DB.Message.GetLastPartAtOrBeforeTime(ctx, msg.Portal.PortalKey, msg.ReadUpTo)
		if err != nil {
			return err
		}
	}
	if target == nil {
		return nil
	}
	_, messageID := splitMessageID(target.ID)
	if messageID == "" || messageID == meta.ReadHorizon {
		return nil
	}
	convType := meta.Type
	if convType == "" {
		convType = xbl.ConversationOneToOne
	}
	if err := xc.Client.MarkRead(ctx, convType, string(msg.Portal.ID), messageID, meta.horizonChannel()); err != nil {
		return err
	}
	meta.ReadHorizon = messageID
	return msg.Portal.Save(ctx)
}

func (xc *XboxClient) HandleMatrixMessageRemove(ctx context.Context, msg *bridgev2.MatrixMessageRemove) error {
	convID, messageID := splitMessageID(msg.TargetMessage.ID)
	if messageID == "" {
		return errors.New("message has no Xbox id")
	}
	return xc.Client.DeleteMessage(ctx, convID, messageID)
}

// HandleMatrixDeleteChat hides the conversation up to its newest message,
// which is what "delete conversation" does in the official app.
func (xc *XboxClient) HandleMatrixDeleteChat(ctx context.Context, msg *bridgev2.MatrixDeleteChat) error {
	meta := msg.Portal.Metadata.(*PortalMetadata)
	convType := meta.Type
	if convType == "" {
		convType = xbl.ConversationOneToOne
	}
	conv, err := xc.Client.GetConversation(ctx, convType, string(msg.Portal.ID), 1)
	if err != nil {
		return err
	}
	horizon := ""
	if len(conv.Messages) > 0 {
		horizon = conv.Messages[len(conv.Messages)-1].MessageID
	} else if conv.LastMessage != nil {
		horizon = conv.LastMessage.MessageID
	}
	if horizon == "" {
		return nil
	}
	return xc.Client.DeleteConversation(ctx, convType, string(msg.Portal.ID), horizon, meta.horizonChannel())
}
