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

type presenceRecord struct {
	XUID  string `json:"xuid"`
	State string `json:"state"`
}

// GetPresence returns the state of each player. A player Xbox does not
// answer for, or answers for with an unknown state, is left out. A player
// who appears offline is reported as offline.
func (c *Client) GetPresence(ctx context.Context, xuids []string) (map[string]PresenceState, error) {
	out := make(map[string]PresenceState, len(xuids))
	for chunk := range slices.Chunk(xuids, presenceBatchSize) {
		var records []presenceRecord
		err := c.request(ctx, http.MethodPost, presenceBase+"/batch", "3", map[string]any{
			"users": chunk,
			"level": "user",
		}, &records)
		if err != nil {
			return nil, err
		}
		for _, r := range records {
			switch state := PresenceState(strings.ToLower(r.State)); state {
			case PresenceOnline, PresenceAway, PresenceOffline:
				out[r.XUID] = state
			}
		}
	}
	return out, nil
}
