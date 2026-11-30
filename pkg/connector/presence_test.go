package connector

import (
	"context"
	"errors"
	"maps"
	"testing"

	"maunium.net/go/mautrix"
	"maunium.net/go/mautrix/event"

	"github.com/312-dev/matrix-xbox-bridge/pkg/xbl"
)

type presenceRig struct {
	presenceTracker
	xbox map[string]xbl.Presence
	err  error
	sent map[string]mautrix.ReqPresence
}

func newPresenceRig() *presenceRig {
	r := &presenceRig{sent: map[string]mautrix.ReqPresence{}}
	r.contacts = func(context.Context) ([]string, error) { return []string{"a", "b", "c"}, nil }
	r.fetch = func(context.Context, []string) (map[string]xbl.Presence, error) { return r.xbox, r.err }
	r.set = func(_ context.Context, xuid string, p mautrix.ReqPresence) error {
		r.sent[xuid] = p
		return nil
	}
	return r
}

func (r *presenceRig) poll(ctx context.Context) {
	states, err := r.fetchStates(ctx)
	r.apply(ctx, states, err)
}

func (r *presenceRig) expect(t *testing.T, step string, want map[string]mautrix.ReqPresence) {
	t.Helper()
	if !maps.Equal(r.sent, want) {
		t.Errorf("%s: sent %v, want %v", step, r.sent, want)
	}
	clear(r.sent)
}

func TestPresencePollAndRefresh(t *testing.T) {
	ctx := context.Background()
	r := newPresenceRig()
	r.xbox = map[string]xbl.Presence{"a": {State: xbl.PresenceOnline}, "b": {State: xbl.PresenceAway}, "c": {State: xbl.PresenceOffline}}
	r.poll(ctx)
	r.expect(t, "first poll", map[string]mautrix.ReqPresence{
		"a": {Presence: event.PresenceOnline}, "b": {Presence: event.PresenceUnavailable}, "c": {Presence: event.PresenceOffline}})
	r.poll(ctx)
	r.expect(t, "unchanged poll", nil)
	r.refresh(ctx)
	r.expect(t, "refresh", map[string]mautrix.ReqPresence{"a": {Presence: event.PresenceOnline}, "b": {Presence: event.PresenceUnavailable}})
	r.xbox = map[string]xbl.Presence{"a": {State: xbl.PresenceOffline}, "c": {State: xbl.PresenceOffline}}
	r.poll(ctx)
	r.expect(t, "a offline, b unanswered", map[string]mautrix.ReqPresence{
		"a": {Presence: event.PresenceOffline}, "b": {Presence: event.PresenceOffline}})
	r.refresh(ctx)
	r.expect(t, "refresh with nobody online", nil)
}

func TestPresenceUnansweredContactStaysBlank(t *testing.T) {
	r := newPresenceRig()
	r.xbox = map[string]xbl.Presence{}
	r.poll(context.Background())
	r.expect(t, "unanswered", nil)
}

func TestPresenceFailures(t *testing.T) {
	ctx := context.Background()
	r := newPresenceRig()
	r.xbox = map[string]xbl.Presence{"a": {State: xbl.PresenceOnline}}
	r.poll(ctx)
	clear(r.sent)
	r.err = errors.New("down")
	for range maxPresenceFailures - 1 {
		r.poll(ctx)
		r.expect(t, "brief outage", nil)
	}
	r.refresh(ctx)
	r.expect(t, "refresh in brief outage", map[string]mautrix.ReqPresence{"a": {Presence: event.PresenceOnline}})
	r.poll(ctx)
	r.expect(t, "long outage", map[string]mautrix.ReqPresence{"a": {Presence: event.PresenceOffline}})
	r.err = nil
	r.poll(ctx)
	r.expect(t, "recovery", map[string]mautrix.ReqPresence{"a": {Presence: event.PresenceOnline}})
}

func TestPresenceTitle(t *testing.T) {
	ctx := context.Background()
	r := newPresenceRig()
	halo := map[string]mautrix.ReqPresence{"a": {Presence: event.PresenceOnline, StatusMsg: "Halo"}}
	r.xbox = map[string]xbl.Presence{"a": {State: xbl.PresenceOnline, Title: "Halo"}}
	r.poll(ctx)
	r.expect(t, "in a game", halo)
	r.refresh(ctx)
	r.expect(t, "refresh keeps the game", halo)
	r.xbox = map[string]xbl.Presence{"a": {State: xbl.PresenceOnline}}
	r.poll(ctx)
	r.expect(t, "left the game", map[string]mautrix.ReqPresence{"a": {Presence: event.PresenceOnline}})
}
