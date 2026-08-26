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
	"fmt"

	"maunium.net/go/mautrix/bridgev2"
	"maunium.net/go/mautrix/bridgev2/commands"
	"maunium.net/go/mautrix/event"

	"github.com/312-dev/matrix-xbox-bridge/pkg/xbl"
)

var cmdFixVoice = &commands.FullHandler{
	Func: fnFixVoice,
	Name: "fix-voice",
	Help: commands.HelpMeta{
		Section:     commands.HelpSectionChats,
		Description: "Re-bridge voice messages that were delivered as transcript text, as playable audio. Run in a portal, or pass `all`.",
		Args:        "[all]",
	},
	RequiresLogin: true,
}

func fnFixVoice(ce *commands.Event) {
	login := ce.User.GetDefaultLogin()
	if login == nil {
		ce.Reply("You are not logged in")
		return
	}
	client := login.Client.(*XboxClient)
	var portals []*bridgev2.Portal
	if len(ce.Args) > 0 && ce.Args[0] == "all" {
		all, err := ce.Bridge.GetAllPortalsWithMXID(ce.Ctx)
		if err != nil {
			ce.Reply("Failed to list portals: %v", err)
			return
		}
		for _, p := range all {
			if p.Receiver == login.ID {
				portals = append(portals, p)
			}
		}
	} else if ce.Portal != nil {
		portals = []*bridgev2.Portal{ce.Portal}
	} else {
		ce.Reply("Run this in a portal room, or pass `all`")
		return
	}
	fixed, failed, skipped := 0, 0, 0
	for _, portal := range portals {
		f, fl, s := client.fixVoiceInPortal(ce.Ctx, portal)
		fixed += f
		failed += fl
		skipped += s
	}
	ce.Reply("Re-bridged %d voice message(s) as audio across %d room(s); %d could not be downloaded, %d were not bridged messages", fixed, len(portals), failed, skipped)
}

// fixVoiceInPortal replaces each transcript-only voice message with an audio
// event: send the new event, redact the old one, point the database row at
// the replacement so later receipts and deletes still resolve.
func (xc *XboxClient) fixVoiceInPortal(ctx context.Context, portal *bridgev2.Portal) (fixed, failed, skipped int) {
	meta := portal.Metadata.(*PortalMetadata)
	convType := meta.Type
	if convType == "" {
		convType = xbl.ConversationOneToOne
	}
	conv, err := xc.Client.GetConversation(ctx, convType, string(portal.ID), 100)
	if err != nil {
		portal.Log.Warn().Err(err).Msg("fix-voice: failed to fetch conversation")
		return
	}
	for i := range conv.Messages {
		m := &conv.Messages[i]
		var voice *xbl.ContentPart
		for _, part := range m.Parts() {
			if part.ContentType == xbl.PartVoice {
				voice = &part
				break
			}
		}
		if voice == nil || m.IsDeleted {
			continue
		}
		msgID := makeMessageID(conv.ConversationID, m.MessageID)
		parts, err := xc.Main.Bridge.DB.Message.GetAllPartsByID(ctx, xc.UserLogin.ID, msgID)
		if err != nil || len(parts) == 0 {
			skipped++
			continue
		}
		old := parts[len(parts)-1]
		intent, ok := portal.GetIntentFor(ctx, xc.senderFor(m.Sender), xc.UserLogin, bridgev2.RemoteEventMessage)
		if !ok || intent == nil {
			failed++
			continue
		}
		converted := xc.convertVoice(ctx, portal, intent, voice, 0)
		if converted.Content.MsgType != event.MsgAudio {
			failed++
			continue
		}
		resp, err := intent.SendMessage(ctx, portal.MXID, event.EventMessage, &event.Content{Parsed: converted.Content}, &bridgev2.MatrixSendExtra{
			Timestamp:   m.Timestamp.Time,
			MessageMeta: old,
		})
		if err != nil {
			portal.Log.Warn().Err(err).Str("message_id", m.MessageID).Msg("fix-voice: failed to send audio event")
			failed++
			continue
		}
		if _, err := intent.SendMessage(ctx, portal.MXID, event.EventRedaction, &event.Content{Parsed: &event.RedactionEventContent{
			Redacts: old.MXID,
			Reason:  "replaced by audio",
		}}, nil); err != nil {
			portal.Log.Warn().Err(err).Stringer("old_event", old.MXID).Msg("fix-voice: failed to redact transcript event")
		}
		old.MXID = resp.EventID
		if err := xc.Main.Bridge.DB.Message.Update(ctx, old); err != nil {
			portal.Log.Warn().Err(err).Msg("fix-voice: failed to update message row")
		}
		fixed++
	}
	if fixed > 0 || failed > 0 {
		portal.Log.Info().Int("fixed", fixed).Int("failed", failed).Msg(fmt.Sprintf("fix-voice finished for %s", portal.MXID))
	}
	return
}
