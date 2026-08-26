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
	"github.com/312-dev/matrix-xbox-bridge/pkg/xbl"
)

// horizonChannel is the group/channel pair the horizon endpoint needs for
// group conversations, or nil for 1:1.
func (m *PortalMetadata) horizonChannel() *xbl.HorizonChannel {
	if m.Type != xbl.ConversationGroup || m.GroupID == "" {
		return nil
	}
	ch := m.ChannelID
	if ch == "" {
		ch = "0"
	}
	return &xbl.HorizonChannel{GroupID: m.GroupID, ChannelID: ch}
}

// UserLoginMetadata holds the whole token chain. It is the only place
// credentials live; the bridge database must be treated accordingly.
type UserLoginMetadata struct {
	Tokens xbl.Tokens `json:"tokens"`
}

type GhostMetadata struct {
	Gamertag string `json:"gamertag,omitempty"`
}

type PortalMetadata struct {
	// OneToOne or Group.
	Type string `json:"type"`
	// Group sends go to groups/{GroupID}/channels/{ChannelID}/messages while
	// reads use the channel's own id, which is the portal ID.
	GroupID   string `json:"group_id,omitempty"`
	ChannelID string `json:"channel_id,omitempty"`
	// Counterpart xuid for 1:1 conversations.
	OtherXUID    string   `json:"other_xuid,omitempty"`
	Participants []string `json:"participants,omitempty"`
	// Newest message id we have marked read on the Xbox side.
	ReadHorizon string `json:"read_horizon,omitempty"`
}
