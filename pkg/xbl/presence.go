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
	"context"
	"net/http"
	"slices"
	"strings"
)

const (
	presenceBase = "https://userpresence.xboxlive.com/users"
	// The most xuids the batch endpoint takes in one request.
	presenceBatchSize = 1100
)

// PresenceState is a player's state as Xbox reports it, in lower case.
type PresenceState string

const (
	PresenceOnline  PresenceState = "online"
	PresenceAway    PresenceState = "away"
	PresenceOffline PresenceState = "offline"
)

// Presence is what Xbox says a player is doing.
type Presence struct {
	State PresenceState
	// Title is the name of the title in the foreground of an online player,
	// empty on the dashboard.
	Title string
}

type presenceRecord struct {
	XUID    string           `json:"xuid"`
	State   string           `json:"state"`
	Devices []presenceDevice `json:"devices"`
}

type presenceDevice struct {
	Titles []presenceTitle `json:"titles"`
}

type presenceTitle struct {
	Name      string `json:"name"`
	State     string `json:"state"`
	Placement string `json:"placement"`
}

// shellTitles are the names Xbox reports for its own dashboard and apps
// rather than something being played.
var shellTitles = map[string]bool{"": true, "home": true, "online": true, "xbox": true, "xbox app": true, "xbox guide": true}

// title is the name of the first active title in the foreground.
func (r *presenceRecord) title() string {
	for _, device := range r.Devices {
		for _, t := range device.Titles {
			name := strings.Join(strings.Fields(t.Name), " ")
			if strings.EqualFold(t.State, "active") &&
				!strings.EqualFold(t.Placement, "background") &&
				!strings.EqualFold(t.Placement, "snapped") &&
				!shellTitles[strings.ToLower(name)] {
				return name
			}
		}
	}
	return ""
}

// GetPresence returns the presence of each player. A player Xbox does not
// answer for, or answers for with an unknown state, is left out. A player
// who appears offline is reported as offline.
func (c *Client) GetPresence(ctx context.Context, xuids []string) (map[string]Presence, error) {
	out := make(map[string]Presence, len(xuids))
	for chunk := range slices.Chunk(xuids, presenceBatchSize) {
		var records []presenceRecord
		err := c.request(ctx, http.MethodPost, presenceBase+"/batch", "3", map[string]any{
			"users": chunk,
			"level": "title",
		}, &records)
		if err != nil {
			return nil, err
		}
		for _, r := range records {
			switch state := PresenceState(strings.ToLower(r.State)); state {
			case PresenceOnline:
				out[r.XUID] = Presence{State: state, Title: r.title()}
			case PresenceAway, PresenceOffline:
				out[r.XUID] = Presence{State: state}
			}
		}
	}
	return out, nil
}
