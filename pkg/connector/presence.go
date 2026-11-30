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
	"time"

	"github.com/rs/zerolog"
	"maunium.net/go/mautrix"
	"maunium.net/go/mautrix/bridgev2/database"
	"maunium.net/go/mautrix/bridgev2/matrix"
	"maunium.net/go/mautrix/bridgev2/networkid"
	"maunium.net/go/mautrix/event"

	"github.com/312-dev/matrix-xbox-bridge/pkg/xbl"
)

const (
	// Xbox is asked no more often than this.
	minPresenceInterval = time.Minute
	// Synapse marks a user offline 30 seconds (sync_online_timeout) after
	// their last sync or presence update, and ghosts never sync, so online
	// and away ghosts are refreshed more often than that.
	presenceRefresh = 20 * time.Second
	// Polls that may fail in a row before the last known states are dropped.
	maxPresenceFailures = 3
)

// presenceTracker mirrors Xbox presence onto ghosts.
type presenceTracker struct {
	contacts func(ctx context.Context) ([]string, error)
	fetch    func(ctx context.Context, xuids []string) (map[string]xbl.Presence, error)
	set      func(ctx context.Context, xuid string, presence mautrix.ReqPresence) error

	// What was last reported for each contact.
	states   map[string]mautrix.ReqPresence
	failures int
}

// matrixPresence carries the title a player is in as the status message.
func matrixPresence(p xbl.Presence) mautrix.ReqPresence {
	switch p.State {
	case xbl.PresenceOnline:
		return mautrix.ReqPresence{Presence: event.PresenceOnline, StatusMsg: p.Title}
	case xbl.PresenceAway:
		return mautrix.ReqPresence{Presence: event.PresenceUnavailable}
	default:
		return mautrix.ReqPresence{Presence: event.PresenceOffline}
	}
}

// apply takes the outcome of a poll and sends what changed. A contact Xbox
// did not answer for has no presence: they are set offline if an earlier
// poll said otherwise and left alone if not.
func (pt *presenceTracker) apply(ctx context.Context, next map[string]mautrix.ReqPresence, err error) {
	if err != nil {
		pt.failures++
		if pt.failures < maxPresenceFailures {
			return
		}
		next = map[string]mautrix.ReqPresence{}
	} else {
		pt.failures = 0
	}
	for xuid, old := range pt.states {
		if _, known := next[xuid]; !known && old.Presence != event.PresenceOffline {
			pt.send(ctx, xuid, mautrix.ReqPresence{Presence: event.PresenceOffline})
		}
	}
	for xuid, state := range next {
		if pt.states[xuid] != state {
			pt.send(ctx, xuid, state)
		}
	}
	pt.states = next
}

func (pt *presenceTracker) fetchStates(ctx context.Context) (map[string]mautrix.ReqPresence, error) {
	xuids, err := pt.contacts(ctx)
	if err != nil {
		return nil, err
	}
	states := make(map[string]mautrix.ReqPresence, len(xuids))
	if len(xuids) == 0 {
		return states, nil
	}
	fetched, err := pt.fetch(ctx, xuids)
	if err != nil {
		return nil, err
	}
	for xuid, state := range fetched {
		states[xuid] = matrixPresence(state)
	}
	return states, nil
}

// refresh repeats the state of everyone who is not offline, with the status
// message: an update without one clears it.
func (pt *presenceTracker) refresh(ctx context.Context) {
	for xuid, state := range pt.states {
		if state.Presence != event.PresenceOffline {
			pt.send(ctx, xuid, state)
		}
	}
}

func (pt *presenceTracker) send(ctx context.Context, xuid string, state mautrix.ReqPresence) {
	if err := pt.set(ctx, xuid, state); err != nil {
		zerolog.Ctx(ctx).Warn().Err(err).Msg("Failed to set ghost presence")
	}
}

func (xc *XboxClient) runPresence(ctx context.Context) {
	interval := time.Duration(xc.Main.Config.PresenceIntervalSeconds) * time.Second
	if interval <= 0 {
		return
	}
	interval = max(interval, minPresenceInterval)
	log := zerolog.Ctx(ctx).With().Str("component", "presence").Logger()
	ctx = log.WithContext(ctx)
	pt := &presenceTracker{
		contacts: xc.presenceContacts,
		fetch:    xc.Client.GetPresence,
		set:      xc.setGhostPresence,
	}
	type result struct {
		states map[string]mautrix.ReqPresence
		err    error
	}
	// Xbox is asked on its own goroutine: a slow answer must not hold up the
	// refreshes, or Synapse would mark everyone offline meanwhile.
	results := make(chan result)
	go func() {
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			states, err := pt.fetchStates(ctx)
			select {
			case <-ctx.Done():
				return
			case results <- result{states, err}:
			}
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
		}
	}()
	refresh := time.NewTicker(presenceRefresh)
	defer refresh.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-refresh.C:
			pt.refresh(ctx)
		case res := <-results:
			pt.apply(ctx, res.states, res.err)
			if res.err != nil {
				log.Warn().Err(res.err).Msg("Failed to fetch presence")
				continue
			}
			counts := map[event.Presence]int{}
			for _, state := range res.states {
				counts[state.Presence]++
			}
			log.Debug().
				Int("online", counts[event.PresenceOnline]).
				Int("away", counts[event.PresenceUnavailable]).
				Int("offline", counts[event.PresenceOffline]).
				Msg("Polled presence")
		}
	}
}

// presenceContacts lists the other players in every room of this login.
func (xc *XboxClient) presenceContacts(ctx context.Context) ([]string, error) {
	portals, err := xc.Main.Bridge.DB.Portal.GetAllWithMXID(ctx)
	if err != nil {
		return nil, err
	}
	return playersIn(portals, xc.UserLogin.ID, xc.XUID), nil
}

func playersIn(portals []*database.Portal, login networkid.UserLoginID, self string) []string {
	var xuids []string
	seen := map[string]bool{self: true, xbl.SystemXUID: true, "": true}
	add := func(xuid string) {
		if !seen[xuid] {
			seen[xuid] = true
			xuids = append(xuids, xuid)
		}
	}
	for _, portal := range portals {
		if portal.Receiver != login {
			continue
		}
		add(string(portal.OtherUserID))
		if meta, ok := portal.Metadata.(*PortalMetadata); ok {
			for _, xuid := range meta.Participants {
				add(xuid)
			}
		}
	}
	return xuids
}

func (xc *XboxClient) setGhostPresence(ctx context.Context, xuid string, presence mautrix.ReqPresence) error {
	ghost, err := xc.Main.Bridge.GetExistingGhostByID(ctx, makeUserID(xuid))
	if err != nil || ghost == nil {
		return err
	}
	intent, ok := ghost.Intent.(*matrix.ASIntent)
	if !ok {
		return fmt.Errorf("unexpected intent type %T", ghost.Intent)
	}
	return intent.Matrix.SetPresence(ctx, presence)
}
