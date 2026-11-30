package connector

import (
	"context"
	"errors"
	"maps"
	"testing"

	"maunium.net/go/mautrix/event"

	"github.com/312-dev/matrix-xbox-bridge/pkg/xbl"
)

type presenceRig struct {
	presenceTracker
	xbox map[string]xbl.PresenceState
	err  error
	sent map[string]event.Presence
}

func newPresenceRig() *presenceRig {
	r := &presenceRig{sent: map[string]event.Presence{}}
	r.contacts = func(context.Context) ([]string, error) { return []string{"a", "b", "c"}, nil }
	r.fetch = func(context.Context, []string) (map[string]xbl.PresenceState, error) { return r.xbox, r.err }
	r.set = func(_ context.Context, xuid string, p event.Presence) error {
		r.sent[xuid] = p
		return nil
	}
	return r
}

func (r *presenceRig) poll(ctx context.Context) {
	states, err := r.fetchStates(ctx)
	r.apply(ctx, states, err)
}

func (r *presenceRig) expect(t *testing.T, step string, want map[string]event.Presence) {
	t.Helper()
	if !maps.Equal(r.sent, want) {
		t.Errorf("%s: sent %v, want %v", step, r.sent, want)
	}
	clear(r.sent)
}

func TestPresencePollAndRefresh(t *testing.T) {
	ctx := context.Background()
	r := newPresenceRig()
	r.xbox = map[string]xbl.PresenceState{"a": xbl.PresenceOnline, "b": xbl.PresenceAway, "c": xbl.PresenceOffline}
	r.poll(ctx)
	r.expect(t, "first poll", map[string]event.Presence{
		"a": event.PresenceOnline, "b": event.PresenceUnavailable, "c": event.PresenceOffline})
	r.poll(ctx)
	r.expect(t, "unchanged poll", nil)
	r.refresh(ctx)
	r.expect(t, "refresh", map[string]event.Presence{"a": event.PresenceOnline, "b": event.PresenceUnavailable})
	r.xbox = map[string]xbl.PresenceState{"a": xbl.PresenceOffline, "c": xbl.PresenceOffline}
	r.poll(ctx)
	r.expect(t, "a offline, b unanswered", map[string]event.Presence{
		"a": event.PresenceOffline, "b": event.PresenceOffline})
	r.refresh(ctx)
	r.expect(t, "refresh with nobody online", nil)
}

func TestPresenceUnansweredContactStaysBlank(t *testing.T) {
	r := newPresenceRig()
	r.xbox = map[string]xbl.PresenceState{}
	r.poll(context.Background())
	r.expect(t, "unanswered", nil)
}

func TestPresenceFailures(t *testing.T) {
	ctx := context.Background()
	r := newPresenceRig()
	r.xbox = map[string]xbl.PresenceState{"a": xbl.PresenceOnline}
	r.poll(ctx)
	clear(r.sent)
	r.err = errors.New("down")
	for range maxPresenceFailures - 1 {
		r.poll(ctx)
		r.expect(t, "brief outage", nil)
	}
	r.refresh(ctx)
	r.expect(t, "refresh in brief outage", map[string]event.Presence{"a": event.PresenceOnline})
	r.poll(ctx)
	r.expect(t, "long outage", map[string]event.Presence{"a": event.PresenceOffline})
	r.err = nil
	r.poll(ctx)
	r.expect(t, "recovery", map[string]event.Presence{"a": event.PresenceOnline})
}
