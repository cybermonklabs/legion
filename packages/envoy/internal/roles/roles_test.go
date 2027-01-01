package roles_test

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/internal/roles"
	"github.com/cybermonklabs/legion/packages/envoy/internal/session"
	"github.com/cybermonklabs/legion/packages/envoy/internal/store"
)

type claims struct {
	holder  string
	readErr error
	reads   int
}

func (c *claims) RoleClaim(context.Context, string) (store.RoleClaim, error) {
	c.reads++
	if c.readErr != nil {
		return store.RoleClaim{}, c.readErr
	}
	return store.RoleClaim{HolderSessionID: c.holder}, nil
}

type sessions struct {
	roles.Windows
	entries    map[string]session.SessionEntry
	remembered map[string]session.SessionEntry
	readErr    error
}

func (s sessions) Holder(_ context.Context, sessionID string) (session.SessionEntry, error) {
	if s.readErr != nil {
		return session.SessionEntry{}, s.readErr
	}
	entry, ok := s.entries[sessionID]
	if !ok {
		return session.SessionEntry{}, nats.ErrKeyNotFound
	}
	return entry, nil
}

func (s sessions) LastSeenEntry(_ context.Context, sessionID string) session.SessionEntry {
	return s.remembered[sessionID]
}

var judgedMoment = time.Date(2026, 11, 29, 9, 0, 0, 0, time.UTC)

func judgedAt() time.Time { return judgedMoment }

func registered(age time.Duration) session.SessionEntry {
	return session.SessionEntry{Title: "holder", UpdatedAt: judgedMoment.Add(-age).UnixMilli()}
}

func TestResolveHolderReadsEachStateAndTakesNothing(t *testing.T) {
	live := registered(time.Minute)
	stalled := registered(session.LiveWindow + time.Minute)
	dead := registered(session.GoneHorizon + time.Minute)
	departed := session.SessionEntry{Title: "departed", UpdatedAt: 1_700_000_000_000}
	held := sessions{
		Windows:    roles.Windows{Now: judgedAt},
		entries:    map[string]session.SessionEntry{"ses_live": live, "ses_stalled": stalled, "ses_dead": dead},
		remembered: map[string]session.SessionEntry{"ses_departed": departed},
	}
	for _, tc := range []struct {
		name        string
		holder      string
		want        roles.State
		holderState session.State
		seenIn      session.SessionEntry
	}{
		{"a live holder", "ses_live", roles.Live, session.Live, live},
		{"no claim", "", roles.Unclaimed, "", session.SessionEntry{}},
		{"a holder past the live window", "ses_stalled", roles.Lapsed, session.Unresponsive, stalled},
		{"a holder past the gone horizon", "ses_dead", roles.Lapsed, session.Gone, dead},
		{"a holder whose record has gone, still remembered", "ses_departed", roles.Lapsed, session.Gone, departed},
		{"a holder nothing dates", "ses_never", roles.Lapsed, session.Gone, session.SessionEntry{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			claimed := &claims{holder: tc.holder}
			resolution, err := roles.ResolveHolder(context.Background(), claimed, held, "reviewer")
			if err != nil {
				t.Fatalf("resolve: %v", err)
			}
			if resolution.State != tc.want || resolution.Holder != tc.holder ||
				resolution.HolderState != tc.holderState || resolution.LastSeen != tc.seenIn.UpdatedAt ||
				!reflect.DeepEqual(resolution.LastSeenEntry, tc.seenIn) {
				t.Fatalf("resolution %+v, want state %s of holder %q, holder state %q, last seen in the registration %+v",
					resolution, tc.want, tc.holder, tc.holderState, tc.seenIn)
			}
			if tc.want == roles.Live && resolution.Entry.Title != "holder" {
				t.Fatalf("the live holder's entry is %+v, want the record the lookup holds", resolution.Entry)
			}
			if claimed.reads != 1 {
				t.Fatalf("the claim was read %d times, want once: a resolution rereads nothing, having released nothing", claimed.reads)
			}
		})
	}
}

func TestResolveHolderJudgesTheHolderOnTheWindowsItIsGiven(t *testing.T) {
	entry := registered(10 * time.Minute)
	for _, tc := range []struct {
		name    string
		windows roles.Windows
		want    roles.State
	}{
		{"a live window the holder is inside", roles.Windows{Live: time.Hour, Horizon: 2 * time.Hour, Now: judgedAt}, roles.Live},
		{"a live window the holder is past", roles.Windows{Live: time.Minute, Horizon: time.Hour, Now: judgedAt}, roles.Lapsed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			held := sessions{Windows: tc.windows, entries: map[string]session.SessionEntry{"ses_holder": entry}}
			resolution, err := roles.ResolveHolder(context.Background(), &claims{holder: "ses_holder"}, held, "reviewer")
			if err != nil || resolution.State != tc.want {
				t.Fatalf("resolution %+v, %v; want %s", resolution, err, tc.want)
			}
		})
	}
}

// If this test fails because it is brittle, delete it.
func TestResolveHolderNamesTheStepThatFailed(t *testing.T) {
	failure := errors.New("no answer")
	for _, tc := range []struct {
		name     string
		claims   *claims
		sessions sessions
		step     roles.Step
		holder   string
		message  string
	}{
		{"the claim", &claims{readErr: failure}, sessions{}, roles.ClaimRead, "", "no answer"},
		{"the session", &claims{holder: "ses_holder"}, sessions{readErr: failure}, roles.SessionRead, "ses_holder", "read role holder session: no answer"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			resolution, err := roles.ResolveHolder(context.Background(), tc.claims, tc.sessions, "reviewer")
			readErr, ok := errors.AsType[*roles.ReadError](err)
			if !ok || readErr.Step != tc.step || readErr.Holder != tc.holder || !errors.Is(err, failure) || resolution.Holder != tc.holder {
				t.Fatalf("resolve returned %+v, %v; want a read error at step %d about %q wrapping the failure", resolution, err, tc.step, tc.holder)
			}
			if err.Error() != tc.message {
				t.Fatalf("the error reads %q, want %q: a route answers this message", err.Error(), tc.message)
			}
			if resolution.State == roles.Lapsed || resolution.HolderState != "" {
				t.Fatalf("resolution %+v: a read that did not answer says nothing about the holder", resolution)
			}
		})
	}
}

// If this test fails because it is brittle, delete it.
func TestResolveHolderStartsNoReadOnceTheContextEnded(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	claimed := &claims{holder: "ses_holder"}
	resolution, err := roles.ResolveHolder(ctx, claimed, sessions{}, "reviewer")
	readErr, ok := errors.AsType[*roles.ReadError](err)
	if !ok || readErr.Step != roles.ClaimRead || !errors.Is(err, context.Canceled) ||
		err.Error() != "resolve role reviewer's holder: context canceled" {
		t.Fatalf("resolve under a context that ended returned %+v, %v; want the context's error naming the role", resolution, err)
	}
	if claimed.reads != 0 {
		t.Fatalf("the claim was read %d times, want not at all", claimed.reads)
	}
}
