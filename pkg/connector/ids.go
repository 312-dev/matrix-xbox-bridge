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
	"strings"

	"maunium.net/go/mautrix/bridgev2/networkid"
)

// Identifier mapping. Xuids are decimal strings, which are already MXID
// safe, so they are used as ghost IDs directly. Every portal carries the
// login as Receiver because an Xbox inbox is private to one account.

func makeUserLoginID(xuid string) networkid.UserLoginID {
	return networkid.UserLoginID(xuid)
}

func makeUserID(xuid string) networkid.UserID {
	return networkid.UserID(xuid)
}

func (xc *XboxClient) makePortalKey(conversationID string) networkid.PortalKey {
	return networkid.PortalKey{
		ID:       networkid.PortalID(strings.ToLower(conversationID)),
		Receiver: xc.UserLogin.ID,
	}
}

// Message ids are only unique within a conversation, so the portal id is
// part of the key.
func makeMessageID(conversationID, messageID string) networkid.MessageID {
	return networkid.MessageID(strings.ToLower(conversationID) + ":" + messageID)
}

func splitMessageID(id networkid.MessageID) (conversationID, messageID string) {
	conversationID, messageID, _ = strings.Cut(string(id), ":")
	return
}
