package session

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/kvchunk/kvchunktest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

const replacingSession = "ses_replacing"

func requireReplaced(t *testing.T, known *KnownSessions, after string, want ...string) {
	t.Helper()
	record, found, err := known.Read(testwait.Context(t), replacingSession)
	if err != nil || !found {
		t.Fatalf("after %s the record of %s: found %t, %v", after, replacingSession, found, err)
	}
	if !slices.Equal(record.Replaced, want) {
		t.Errorf("after %s the bucket names replaced %v, want %v", after, record.Replaced, want)
	}
	if cached, ok := known.Get(replacingSession); !ok || !slices.Equal(cached.Replaced, want) {
		t.Errorf("after %s the copy names replaced %v (held %t), want %v", after, cached.Replaced, ok, want)
	}
}

func TestTheReplacedSessionsStandThroughEveryOtherWriteOfTheRecord(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		topics []string
	}{
		{"a small record", []string{"notifications.team.deploy-squad"}},
		{"a record in chunks", kvchunktest.Topics("replaced", 400)},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			clock := &knownClock{at: time.Now()}
			known := openKnown(t, clock.Now)
			ctx := testwait.Context(t)
			record := KnownSession{SessionID: replacingSession, Topics: row.topics, Principal: "person:ada@example.com"}
			if err := register(t, known, record); err != nil {
				t.Fatalf("register: %v", err)
			}
			for _, step := range []struct {
				replaced string
				want     []string
			}{
				{"ses_first", []string{"ses_first"}},
				{"ses_second", []string{"ses_first", "ses_second"}},
				{"ses_first", []string{"ses_first", "ses_second"}},
			} {
				got, err := known.RecordReplacedWithin(ctx, replacingSession, step.replaced, nil)
				if err != nil || !slices.Equal(got, step.want) {
					t.Fatalf("record %s as replaced = %v, %v; want %v", step.replaced, got, err, step.want)
				}
			}
			requireReplaced(t, known, "the lists' own writes", "ses_first", "ses_second")

			step := func(what string, write func() error) {
				t.Helper()
				clock.set(clock.Now().Add(KnownSessionRefreshAge + time.Minute))
				if err := write(); err != nil {
					t.Fatalf("%s: %v", what, err)
				}
				requireReplaced(t, known, what, "ses_first", "ses_second")
			}
			step("another registration", func() error {
				again := record
				again.Title = "registered again"
				return register(t, known, again)
			})
			step("an interest change", func() error { return known.RecordWithin(ctx, record, nil) })
			step("a heartbeat", func() error { return known.TouchWithin(ctx, replacingSession, nil) })
			step("a claim's scope", func() error {
				live := func(context.Context) (SessionEntry, bool, error) {
					return SessionEntry{AdmissionToken: "token-1", UpdatedAt: 7}, true, nil
				}
				return known.RecordClaimScopeWithin(ctx, replacingSession, []string{"ACME"}, ClaimRegistration{AdmissionToken: "token-1", UpdatedAt: 7}, live, nil)
			})
			step("a registration as another principal", func() error {
				other := record
				other.Principal = "service:example-fleet"
				return register(t, known, other)
			})
			if got := known.ReplacedBy("ses_first"); !slices.Equal(got, []string{replacingSession}) {
				t.Errorf("the sessions that name ses_first are %v, want [%s]", got, replacingSession)
			}
			if got := known.ReplacedBy("ses_never"); len(got) != 0 {
				t.Errorf("the sessions that name ses_never are %v, want none", got)
			}
		})
	}
}

func TestARegistrationKeepsAListThatItsCopyDoesNotHoldYet(t *testing.T) {
	t.Parallel()
	known, cache := observedKnown(t, time.Now)
	delivered := cache.holdApply(t, replacingSession)
	delivered.open()
	record := KnownSession{SessionID: replacingSession, Topics: []string{"notifications.team.deploy-squad"}, Principal: "person:ada@example.com"}
	if err := register(t, known, record); err != nil {
		t.Fatalf("register: %v", err)
	}
	testwait.Receive(t, "the copy to be told of the first registration", delivered.done)

	behind := cache.holdApply(t, replacingSession)
	defer behind.open()
	stored, found, err := known.Read(testwait.Context(t), replacingSession)
	if err != nil || !found {
		t.Fatalf("read the record: found %t, %v", found, err)
	}
	stored.Replaced = []string{"ses_first"}
	raw, err := json.Marshal(stored)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := watchHandle(known).Put(replacingSession, raw); err != nil {
		t.Fatalf("write the list as another listener does: %v", err)
	}
	if held, _ := known.Get(replacingSession); len(held.Replaced) != 0 {
		t.Fatalf("the copy already holds %v; the case needs it behind", held.Replaced)
	}

	record.Title = "registered through the listener whose copy is behind"
	if err := register(t, known, record); err != nil {
		t.Fatalf("register again: %v", err)
	}
	after, _, err := known.Read(testwait.Context(t), replacingSession)
	if err != nil || after.Title != record.Title || !slices.Equal(after.Replaced, []string{"ses_first"}) {
		t.Errorf("the record is titled %q and names replaced %v (%v), want the registration's title and [ses_first]", after.Title, after.Replaced, err)
	}
}

func TestAReplacedSessionThatCannotBeRecordedIsAnError(t *testing.T) {
	t.Parallel()
	known := openKnown(t, time.Now)
	ctx := testwait.Context(t)
	if _, err := watchHandle(known).Put(replacingSession, []byte(`{"session_id":17}`)); err != nil {
		t.Fatalf("store a record that no build decodes: %v", err)
	}
	var none *KnownSessions
	for _, row := range []struct {
		name      string
		known     *KnownSessions
		sessionID string
		is        error
	}{
		{"no store", none, replacingSession, ErrKnownSessionsUnavailable},
		{"a bucket that is not open", &KnownSessions{}, replacingSession, ErrKnownSessionsUnavailable},
		{"a session with no record", known, "ses_never", ErrNoKnownRecord},
		{"a record that cannot be decoded", known, replacingSession, nil},
	} {
		got, err := row.known.RecordReplacedWithin(ctx, row.sessionID, "ses_first", nil)
		if err == nil || (row.is != nil && !errors.Is(err, row.is)) || len(got) != 0 {
			t.Errorf("%s: RecordReplacedWithin = %v, %v; want an error (%v) and no list", row.name, got, err, row.is)
		}
	}
	stored, err := watchHandle(known).Get(replacingSession)
	if err != nil || string(stored.Value()) != `{"session_id":17}` {
		t.Errorf("the undecodable record is now %s (%v), want it as it was", stored.Value(), err)
	}

	conn := setupHeldNATS(t).Conn
	gone := openKnownOn(t, conn, time.Now)
	if err := register(t, gone, KnownSession{SessionID: replacingSession}); err != nil {
		t.Fatalf("register: %v", err)
	}
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("jetstream: %v", err)
	}
	if err := js.DeleteKeyValue(bus.KnownSessionBucket); err != nil {
		t.Fatalf("delete the bucket: %v", err)
	}
	if got, err := gone.RecordReplacedWithin(ctx, replacingSession, "ses_first", nil); !errors.Is(err, ErrKnownSessionsUnavailable) || len(got) != 0 {
		t.Errorf("over a deleted bucket RecordReplacedWithin = %v, %v; want %v", got, err, ErrKnownSessionsUnavailable)
	}
}
