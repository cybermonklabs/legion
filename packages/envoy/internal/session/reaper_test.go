package session

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/metrics"
)

func counterValue(t *testing.T, met *metrics.Registry, name string) int64 {
	t.Helper()
	recorder := httptest.NewRecorder()
	met.Handler().ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	for _, line := range strings.Split(recorder.Body.String(), "\n") {
		sample, found := strings.CutPrefix(line, name+" ")
		if !found {
			continue
		}
		value, err := strconv.ParseInt(strings.TrimSpace(sample), 10, 64)
		if err != nil {
			t.Fatalf("read the %s sample %q: %v", name, line, err)
		}
		return value
	}
	return 0
}

func reapingRegistry(t *testing.T, client *bus.Client, now *clock, options ...SessionRegistryOption) *SessionRegistry {
	t.Helper()
	r, err := OpenSessionRegistry(t.Context(), client.Conn, append([]SessionRegistryOption{
		WithSessionReplicas(1),
		WithSessionTTL(time.Hour),
		WithSessionClock(now.Now),
		WithSessionLiveWindow(time.Minute),
		WithSessionGoneHorizon(2 * time.Minute),
	}, options...)...)
	if err != nil {
		t.Fatalf("open session registry: %v", err)
	}
	t.Cleanup(r.StopWatch)
	waitFor(t, 5*time.Second, r.watcher.Following)
	return r
}

func TestAReaperPassDeletesARecordPastTheHorizonAndKeepsOneRegisteredSince(t *testing.T) {
	t.Parallel()
	client := setupNATS(t)
	now := &clock{}
	r := reapingRegistry(t, client, now)
	for _, id := range []string{"ses_gone", "ses_back"} {
		if err := r.Put(id, SessionEntry{Port: 1, MachineID: "m1"}); err != nil {
			t.Fatalf("register %s: %v", id, err)
		}
	}
	now.advance(3 * time.Minute)

	candidates := r.goneCandidates(now.Now())
	if len(candidates) != 2 {
		t.Fatalf("the pass judged %+v, want both records gone", candidates)
	}
	if err := r.Put("ses_back", SessionEntry{Port: 1, MachineID: "m1"}); err != nil {
		t.Fatalf("re-register ses_back: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	for _, candidate := range candidates {
		deleted, err := r.deleteGone(ctx, candidate, nil)
		if err != nil {
			t.Fatalf("delete %s: %v", candidate.sessionID, err)
		}
		if want := candidate.sessionID == "ses_gone"; deleted != want {
			t.Fatalf("delete %s = %t, want %t", candidate.sessionID, deleted, want)
		}
	}

	if _, err := r.Refresh(ctx, "ses_gone"); !errors.Is(err, natsgo.ErrKeyNotFound) {
		t.Fatalf("the bucket's record of ses_gone after the pass = %v, want it deleted", err)
	}
	entry, err := r.Refresh(ctx, "ses_back")
	if err != nil {
		t.Fatalf("the bucket's record of ses_back after the pass: %v", err)
	}
	if state := r.EntryState(entry); state != Live {
		t.Fatalf("ses_back after the pass = %s, want it live on the registration that landed", state)
	}
}

func TestAReaperPassKeepsAnUnresponsiveRecordAndCountsTheGoneOne(t *testing.T) {
	t.Parallel()
	client := setupNATS(t)
	now := &clock{}
	r := reapingRegistry(t, client, now)
	if err := r.Put("ses_gone", SessionEntry{Port: 1, MachineID: "m1"}); err != nil {
		t.Fatalf("register ses_gone: %v", err)
	}
	now.advance(90 * time.Second)
	if err := r.Put("ses_stalled", SessionEntry{Port: 2, MachineID: "m1"}); err != nil {
		t.Fatalf("register ses_stalled: %v", err)
	}
	now.advance(60 * time.Second)
	if _, state := r.Lookup("ses_stalled"); state != Unresponsive {
		t.Fatalf("ses_stalled = %s, want %s", state, Unresponsive)
	}

	met := metrics.New()
	reaper := SessionReaper{Reaped: met.NewCounter("reaped", "test"), StoredAfterLastSeen: met.NewCounter("stored", "test")}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if reaped := r.ReapSessions(ctx, reaper); reaped != 1 {
		t.Fatalf("the pass reaped %d records, want only the one past the horizon", reaped)
	}
	if _, err := r.Refresh(ctx, "ses_gone"); !errors.Is(err, natsgo.ErrKeyNotFound) {
		t.Fatalf("the bucket's record of ses_gone after the pass = %v, want it deleted", err)
	}
	if _, state := r.Lookup("ses_stalled"); state != Unresponsive {
		t.Fatalf("ses_stalled after the pass = %s, want its record still standing as %s", state, Unresponsive)
	}
}

// envoy_sessions_reaped_total counts the records a pass deleted at the gone horizon, one for each,
// and nothing else. A record the bucket's own maximum age removed is no session a pass took away:
// the bucket dropped it with no delete marker, so the copy may still hold its row when a pass
// judges it gone, and the pass's delete, conditioned on the revision the copy holds, finds no such
// revision and counts nothing.
func TestAReapedSessionIsCountedAndARecordExpiredAtItsMaxAgeIsNot(t *testing.T) {
	t.Parallel()
	const reapedName, reapedHelp = "envoy_sessions_reaped_total", "Session records deleted at the gone horizon with no clean stop"

	t.Run("each gone session counts one", func(t *testing.T) {
		t.Parallel()
		client := setupNATS(t)
		now := &clock{}
		r := reapingRegistry(t, client, now)
		met := metrics.New()
		reaper := SessionReaper{Reaped: met.NewCounter(reapedName, reapedHelp)}
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		// Each pass finds one more session past the two-minute horizon; the one an earlier pass
		// deleted is not judged, deleted or counted again.
		for pass, sessionID := range []string{"ses_gone_first", "ses_gone_second"} {
			if err := r.Put(sessionID, SessionEntry{Port: 1, MachineID: "m1"}); err != nil {
				t.Fatalf("register %s: %v", sessionID, err)
			}
			now.advance(3 * time.Minute)
			if reaped := r.ReapSessions(ctx, reaper); reaped != 1 {
				t.Fatalf("pass %d reaped %d records, want %s's alone", pass+1, reaped, sessionID)
			}
			if got, want := counterValue(t, met, reapedName), int64(pass+1); got != want {
				t.Fatalf("%s = %d after pass %d, want %d: one for each session a pass deleted", reapedName, got, pass+1, want)
			}
		}
	})

	t.Run("a record the bucket's maximum age removed counts nothing", func(t *testing.T) {
		t.Parallel()
		client := setupNATS(t)
		// The copy judges states and stamps registrations on now, which only the test moves, and
		// arms its expiry timer on a clock nothing moves: the row of the record the bucket drops
		// stays in the copy, so the pass below judges it gone and its own delete is what meets
		// the record's absence.
		now := clocktest.New(time.Now())
		r, err := OpenSessionRegistry(t.Context(), client.Conn,
			WithSessionReplicas(1),
			// The bucket keeps a record one second, far short of the gone horizon, as a bucket
			// an older build created at its 5-minute default keeps it short of the deployed hour.
			WithSessionTTL(time.Second),
			withSessionFakeClock(clocktest.New(time.Now())),
			WithSessionClock(now.Now),
			WithSessionLiveWindow(time.Minute),
			WithSessionGoneHorizon(2*time.Minute),
		)
		if err != nil {
			t.Fatalf("open session registry: %v", err)
		}
		t.Cleanup(r.StopWatch)
		waitFor(t, 5*time.Second, r.watcher.Following)
		const sessionID = "ses_expired"
		if err := r.Put(sessionID, SessionEntry{Port: 1, MachineID: "m1"}); err != nil {
			t.Fatalf("register %s: %v", sessionID, err)
		}
		js, err := client.Conn.JetStream()
		if err != nil {
			t.Fatalf("jetstream: %v", err)
		}
		bucket, err := js.KeyValue(bus.SessionBucket)
		if err != nil {
			t.Fatalf("open the session bucket: %v", err)
		}
		// The server's own expiry: a loaded machine that runs it late is no failure.
		waitUntil(t, func() bool {
			_, err := bucket.Get(sessionID)
			return errors.Is(err, natsgo.ErrKeyNotFound)
		})
		now.Advance(3 * time.Minute)
		if candidates := r.goneCandidates(now.Now()); len(candidates) != 1 || candidates[0].sessionID != sessionID || candidates[0].revision == 0 {
			t.Fatalf("the pass judges %+v, want the row of %s at the revision the copy holds: the copy still holds the row the bucket dropped", candidates, sessionID)
		}

		met := metrics.New()
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if reaped := r.ReapSessions(ctx, SessionReaper{Reaped: met.NewCounter(reapedName, reapedHelp)}); reaped != 0 {
			t.Fatalf("the pass reaped %d records, want none: the bucket's maximum age removed the one record it judged", reaped)
		}
		if got := counterValue(t, met, reapedName); got != 0 {
			t.Fatalf("%s = %d after a pass over a record the bucket's maximum age removed, want 0", reapedName, got)
		}
	})
}

func TestAReaperPassDeletesTheConsumerOfEveryRecordItDeleted(t *testing.T) {
	t.Parallel()
	client := setupNATS(t)
	now := &clock{}
	r := reapingRegistry(t, client, now)
	for _, id := range []string{"ses_gone", "ses_back"} {
		if err := r.Put(id, SessionEntry{Port: 1, MachineID: "m1"}); err != nil {
			t.Fatalf("register %s: %v", id, err)
		}
	}
	now.advance(90 * time.Second)
	if err := r.Put("ses_stalled", SessionEntry{Port: 2, MachineID: "m1"}); err != nil {
		t.Fatalf("register ses_stalled: %v", err)
	}
	now.advance(60 * time.Second)
	if err := r.Put("ses_live", SessionEntry{Port: 3, MachineID: "m1"}); err != nil {
		t.Fatalf("register ses_live: %v", err)
	}
	if _, state := r.Lookup("ses_stalled"); state != Unresponsive {
		t.Fatalf("ses_stalled = %s, want %s", state, Unresponsive)
	}
	r.StopWatch()
	returning := reapingRegistry(t, client, now)
	if err := returning.Put("ses_back", SessionEntry{Port: 1, MachineID: "m1"}); err != nil {
		t.Fatalf("re-register ses_back: %v", err)
	}

	var consumers []string
	reaper := SessionReaper{DeleteConsumer: func(_ context.Context, sessionID string) {
		consumers = append(consumers, sessionID)
	}}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if reaped := r.ReapSessions(ctx, reaper); reaped != 1 {
		t.Fatalf("the pass reaped %d records, want only ses_gone's", reaped)
	}
	if want := []string{"ses_gone"}; !slices.Equal(consumers, want) {
		t.Fatalf("the pass deleted the consumers of %v, want %v: every record it kept keeps its consumer", consumers, want)
	}
}

func TestAReaperPassAsksForTheConsumerOfEveryRecordItReaped(t *testing.T) {
	t.Parallel()
	client := setupNATS(t)
	now := &clock{}
	r := reapingRegistry(t, client, now)
	for _, id := range []string{"ses_one", "ses_two"} {
		if err := r.Put(id, SessionEntry{Port: 1, MachineID: "m1"}); err != nil {
			t.Fatalf("register %s: %v", id, err)
		}
	}
	now.advance(3 * time.Minute)

	var asked []string
	reaper := SessionReaper{DeleteConsumer: func(_ context.Context, sessionID string) {
		asked = append(asked, sessionID)
	}}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	if reaped := r.ReapSessions(ctx, reaper); reaped != 2 {
		t.Fatalf("the pass reaped %d records, want both past the horizon", reaped)
	}
	for _, id := range []string{"ses_one", "ses_two"} {
		if _, err := r.Refresh(ctx, id); !errors.Is(err, natsgo.ErrKeyNotFound) {
			t.Fatalf("the bucket's record of %s after the pass = %v, want it deleted", id, err)
		}
	}
	if want := []string{"ses_one", "ses_two"}; !slices.Equal(slices.Sorted(slices.Values(asked)), want) {
		t.Fatalf("the pass asked for the consumers of %v, want %v: the record behind the first one is asked for too", asked, want)
	}
}

// If this test fails because it is brittle, delete it.
func TestAReapedSessionsStoredCountStartsAtItsLastRegistration(t *testing.T) {
	t.Parallel()
	client := setupNATS(t)
	now := &clock{}
	r := reapingRegistry(t, client, now)
	const sessionID = "ses_counted"
	publish := func(eventID string) {
		t.Helper()
		item := contracts.Envelope{
			EventID:        eventID,
			Source:         "agent",
			SourceSession:  "ses_sender",
			Topic:          contracts.LegacyAgentSubject(sessionID),
			DedupeKey:      eventID,
			IssuedAt:       time.Now().UnixMilli(),
			PayloadSummary: "stored for a session that stopped answering",
		}
		if err := client.Publish(item); err != nil {
			t.Fatalf("publish %s: %v", eventID, err)
		}
	}
	publish("before-1")
	publish("before-2")
	time.Sleep(10 * time.Millisecond)
	if err := r.Put(sessionID, SessionEntry{Port: 1, MachineID: "m1", SelfSubscribed: true}); err != nil {
		t.Fatalf("register %s: %v", sessionID, err)
	}
	time.Sleep(10 * time.Millisecond)
	publish("after-1")
	publish("after-2")
	publish("after-3")
	now.advance(3 * time.Minute)

	met := metrics.New()
	stored := met.NewCounter("stored", "test")
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if reaped := r.ReapSessions(ctx, SessionReaper{Client: client, StoredAfterLastSeen: stored}); reaped != 1 {
		t.Fatalf("the pass reaped %d records, want the one past the horizon", reaped)
	}
	if got := counterValue(t, met, "stored"); got != 3 {
		t.Fatalf("messages stored after the last registration = %d, want the 3 published after it", got)
	}
}

// If this test fails because it is brittle, delete it.
func TestADeleteWithNoJudgedRevisionJudgesTheRecordAgain(t *testing.T) {
	t.Parallel()
	client := setupNATS(t)
	now := &clock{}
	r := reapingRegistry(t, client, now)
	if err := r.Put("ses_back", SessionEntry{Port: 1, MachineID: "m1"}); err != nil {
		t.Fatalf("register ses_back: %v", err)
	}
	now.advance(3 * time.Minute)
	candidates := r.goneCandidates(now.Now())
	if len(candidates) != 1 {
		t.Fatalf("the pass judged %+v, want the one record gone", candidates)
	}
	if err := r.Put("ses_back", SessionEntry{Port: 1, MachineID: "m1"}); err != nil {
		t.Fatalf("re-register ses_back: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	unfenced := goneCandidate{sessionID: "ses_back", lastSeen: candidates[0].lastSeen}
	switch deleted, err := r.deleteGone(ctx, unfenced, nil); {
	case err != nil:
		t.Fatalf("delete ses_back with no judged revision: %v", err)
	case deleted:
		t.Fatal("the pass deleted, counted and logged the record of a session that registered again")
	}
	entry, err := r.Refresh(ctx, "ses_back")
	if err != nil {
		t.Fatalf("the bucket's record of ses_back after the pass: %v", err)
	}
	if state := r.EntryState(entry); state != Live {
		t.Fatalf("ses_back after the pass = %s, want it live on the registration that landed", state)
	}

	missing := goneCandidate{sessionID: "ses_never_stored", lastSeen: candidates[0].lastSeen}
	switch deleted, err := r.deleteGone(ctx, missing, nil); {
	case err != nil:
		t.Fatalf("delete a key the bucket does not hold: %v", err)
	case deleted:
		t.Fatal("the pass counted a key the bucket did not hold")
	}
}

// If this test fails because it is brittle, delete it.
func TestAReapedSessionsStoredCountIsReachedPastMoreOldMessagesThanTheCap(t *testing.T) {
	t.Parallel()
	client := setupNATS(t)
	now := &clock{}
	r := reapingRegistry(t, client, now)
	const sessionID = "ses_busy"
	publish := func(eventID string) {
		t.Helper()
		item := contracts.Envelope{
			EventID:        eventID,
			Source:         "agent",
			SourceSession:  "ses_sender",
			Topic:          contracts.LegacyAgentSubject(sessionID),
			DedupeKey:      eventID,
			IssuedAt:       time.Now().UnixMilli(),
			PayloadSummary: "stored for a session that stopped answering",
		}
		if err := client.Publish(item); err != nil {
			t.Fatalf("publish %s: %v", eventID, err)
		}
	}
	for before := range reapStoredMessageCap + 100 {
		publish(fmt.Sprintf("before-%d", before))
	}
	time.Sleep(10 * time.Millisecond)
	if err := r.Put(sessionID, SessionEntry{Port: 1, MachineID: "m1", SelfSubscribed: true}); err != nil {
		t.Fatalf("register %s: %v", sessionID, err)
	}
	time.Sleep(10 * time.Millisecond)
	publish("after-1")
	publish("after-2")
	now.advance(3 * time.Minute)

	met := metrics.New()
	stored := met.NewCounter("stored", "test")
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if reaped := r.ReapSessions(ctx, SessionReaper{Client: client, StoredAfterLastSeen: stored}); reaped != 1 {
		t.Fatalf("the pass reaped %d records, want the one past the horizon", reaped)
	}
	if got := counterValue(t, met, "stored"); got != 2 {
		t.Fatalf("messages stored after the last registration = %d, want the 2 published after it", got)
	}
}

func TestAPassAdoptsAMaximumAgeAnotherProcessSet(t *testing.T) {
	t.Parallel()
	client := setupNATS(t)
	now := &clock{}
	r, err := OpenSessionRegistry(t.Context(), client.Conn, WithSessionReplicas(1), WithSessionTTL(time.Minute), WithSessionClock(now.Now))
	if err != nil {
		t.Fatalf("open session registry: %v", err)
	}
	t.Cleanup(r.StopWatch)
	waitFor(t, 5*time.Second, r.watcher.Following)
	if got := r.TTL(); got != time.Minute {
		t.Fatalf("the registry opened on a %s maximum age, want the minute the bucket was created with", got)
	}

	js, err := client.Conn.JetStream()
	if err != nil {
		t.Fatalf("jetstream: %v", err)
	}
	if _, err := bus.SetKeyValueMaxAge(t.Context(), client.Conn, js, bus.SessionBucket, 90*time.Minute); err != nil {
		t.Fatalf("another process raising the bucket's maximum age: %v", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	r.ReapSessions(ctx, SessionReaper{})
	if got := r.TTL(); got != 90*time.Minute {
		t.Fatalf("the maximum age in use after one pass = %s, want the 90m another process set", got)
	}
}

func TestOpeningWithAMaximumAgeWritesItOnTheBucket(t *testing.T) {
	t.Parallel()
	client := setupNATS(t)
	first, err := OpenSessionRegistry(t.Context(), client.Conn, WithSessionReplicas(1), WithSessionTTL(time.Minute))
	if err != nil {
		t.Fatalf("open the session registry at a minute: %v", err)
	}
	first.StopWatch()

	raised, err := OpenSessionRegistry(t.Context(), client.Conn, WithSessionReplicas(1), WithSessionTTL(time.Minute), WithSessionMaxAge(90*time.Minute))
	if err != nil {
		t.Fatalf("open the session registry with a maximum age: %v", err)
	}
	t.Cleanup(raised.StopWatch)
	if got := raised.TTL(); got != 90*time.Minute {
		t.Fatalf("the maximum age in use = %s, want the 90m the registry was opened with", got)
	}

	js, err := client.Conn.JetStream()
	if err != nil {
		t.Fatalf("jetstream: %v", err)
	}
	info, err := js.StreamInfo("KV_" + bus.SessionBucket)
	if err != nil {
		t.Fatalf("read the session bucket's stream: %v", err)
	}
	if info.Config.MaxAge != 90*time.Minute {
		t.Fatalf("the bucket's maximum age = %s, want the 90m written on it", info.Config.MaxAge)
	}
}
