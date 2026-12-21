package session

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// counterValue reads name's unlabelled sample from met's own scrape, the only way a counter's
// value is observable, which is also how an operator reads it.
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

// reapPass runs one pass under the test's context with a stationary clock for the pass-wide
// absolute stored-read time budget (reapStoredReadBudget); the registry's own clock still defines
// record ages and the per-subject message-count cap (reapStoredMessageCap) still applies. A real
// reply may take longer than five seconds without spending that fake time budget. The pass's
// return is awaited with the test binary's deadline as its one bound (testwait.Returns), so a
// server that never answers fails the row by name rather than at the binary's alarm.
func reapPass(t *testing.T, r *SessionRegistry, reaper SessionReaper) int {
	t.Helper()
	ctx := t.Context()
	var reaped int
	testwait.Returns(t, "the reaper's pass to end", func() {
		reaped = r.reapSessions(ctx, reaper, clocktest.New(time.Now()))
	})
	return reaped
}

// reapingRegistry opens a registry whose records outlive the horizon in the bucket - the maximum
// age is far longer than the windows - so what the reaper deletes is decided by a record's own age
// and never by the bucket's backstop having dropped it first. That is the deployed shape this
// change exists for: ENVOY_SESSION_MAX_AGE past the gone horizon, so a stalled session's record
// stands long enough to be read as unresponsive.
//
// now is the registry's clock. A row that judges a record's state some steps after writing it
// holds that clock (heldClock), so the state is the age the row set by its advances and not that
// age plus however long the machine took over the steps between.
func reapingRegistry(t *testing.T, client *bus.Client, now func() time.Time, options ...SessionRegistryOption) *SessionRegistry {
	t.Helper()
	r, err := OpenSessionRegistry(t.Context(), client.Conn, append([]SessionRegistryOption{
		WithSessionReplicas(1),
		WithSessionTTL(time.Hour),
		WithSessionClock(now),
		WithSessionLiveWindow(time.Minute),
		WithSessionGoneHorizon(2 * time.Minute),
	}, options...)...)
	if err != nil {
		t.Fatalf("open session registry: %v", err)
	}
	t.Cleanup(r.StopWatch)
	waitFollowing(t, r)
	return r
}

// The pass logs a bucket call it gave up on and goes on (ReapSessions): a maximum age it could not
// settle, and a record it could not delete. Its counts alone can then read as though the call
// answered, so a row whose calls wait until the test's shared give-up (WithSessionRequestWait,
// bus.WithRequestWait) also checks that the pass logged neither.
const (
	reaperAgeWarning    = "session reaper could not settle the session bucket's maximum age"
	reaperDeleteWarning = "session reaper kept a record it could not delete"
)

// requireNoReaperWarning fails t when logs hold warning.
func requireNoReaperWarning(t *testing.T, logs *logtest.Buffer, warning string) {
	t.Helper()
	if warned := logs.Lines(warning); warned != "" {
		t.Fatalf("the pass logged %q, want none: it gave up on a bucket call it waits for until the test's give-up:\n%s", warning, warned)
	}
}

// A pass deletes the record of a session past the gone horizon, and keeps the record of one that
// registered again between the pass's decision and its delete: the delete names the revision the
// pass judged, so a session that came back in that window - the very thing a box under load does -
// is not deleted on the strength of a reading that is no longer true.
//
// The two candidates are judged in one call, as a pass judges them, and only then is the race run,
// so this pins the ordering the pass depends on and not a single conditional delete.
func TestAReaperPassDeletesARecordPastTheHorizonAndKeepsOneRegisteredSince(t *testing.T) {
	t.Parallel()
	// The deletes go through the bucket's jetstream handle, which under a context with no deadline
	// waits the client's request wait (bus.WithRequestWait), and the reads through the registry's
	// legacy handle (WithSessionRequestWait): both wait until the test's shared give-up, not their
	// 10 s defaults.
	client := setupNATS(t, bus.WithRequestWait(untilGiveUp(t)))
	clock := &heldClock{now: time.Now()}
	r := reapingRegistry(t, client, clock.Now, WithSessionRequestWait(untilGiveUp(t)))
	for _, id := range []string{"ses_gone", "ses_back"} {
		if err := r.Put(id, SessionEntry{Port: 1, MachineID: "m1"}); err != nil {
			t.Fatalf("register %s: %v", id, err)
		}
	}
	clock.advance(3 * time.Minute)

	candidates := r.goneCandidates(clock.Now())
	if len(candidates) != 2 {
		t.Fatalf("the pass judged %+v, want both records gone", candidates)
	}
	// The registration that lands between the decision and the delete.
	if err := r.Put("ses_back", SessionEntry{Port: 1, MachineID: "m1"}); err != nil {
		t.Fatalf("re-register ses_back: %v", err)
	}
	ctx := testwait.Context(t)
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

// A pass deletes only the records past the horizon, counts each one it deleted, and leaves an
// unresponsive session's record alone: the session that stopped answering keeps everything that
// depends on its record standing, and nothing but the horizon takes it away.
func TestAReaperPassKeepsAnUnresponsiveRecordAndCountsTheGoneOne(t *testing.T) {
	t.Parallel()
	// The pass's delete goes through the bucket's jetstream handle, which under a context with no
	// deadline waits the client's request wait (bus.WithRequestWait), and its status read and the
	// read after it through the registry's legacy handle (WithSessionRequestWait): both wait until
	// the test's shared give-up, not their 10 s defaults.
	client := setupNATS(t, bus.WithRequestWait(untilGiveUp(t)))
	clock := &heldClock{now: time.Now()}
	var logs logtest.Buffer
	r := reapingRegistry(t, client, clock.Now, WithSessionRequestWait(untilGiveUp(t)), WithSessionLogger(slog.New(slog.NewTextHandler(&logs, nil))))
	if err := r.Put("ses_gone", SessionEntry{Port: 1, MachineID: "m1"}); err != nil {
		t.Fatalf("register ses_gone: %v", err)
	}
	clock.advance(90 * time.Second)
	if err := r.Put("ses_stalled", SessionEntry{Port: 2, MachineID: "m1"}); err != nil {
		t.Fatalf("register ses_stalled: %v", err)
	}
	// ses_gone is now 2m31s old (past the 2m horizon) and ses_stalled 1m1s (past the 1m live
	// window, inside the horizon): an age of exactly the window still reads live (StateOf).
	clock.advance(61 * time.Second)
	if _, state := r.Lookup("ses_stalled"); state != Unresponsive {
		t.Fatalf("ses_stalled = %s, want %s", state, Unresponsive)
	}

	met := metrics.New()
	reaper := SessionReaper{Reaped: met.NewCounter("reaped", "test"), StoredAfterLastSeen: met.NewCounter("stored", "test")}
	ctx := testwait.Context(t)
	if reaped := r.ReapSessions(ctx, reaper); reaped != 1 {
		t.Fatalf("the pass reaped %d records, want only the one past the horizon", reaped)
	}
	if _, err := r.Refresh(ctx, "ses_gone"); !errors.Is(err, natsgo.ErrKeyNotFound) {
		t.Fatalf("the bucket's record of ses_gone after the pass = %v, want it deleted", err)
	}
	if _, state := r.Lookup("ses_stalled"); state != Unresponsive {
		t.Fatalf("ses_stalled after the pass = %s, want its record still standing as %s", state, Unresponsive)
	}
	requireNoReaperWarning(t, &logs, reaperAgeWarning)
}

// A pass deletes the session consumer of every record it really deleted, and of no other
// session's: a consumer that outlives its session makes the stream's consumer count follow the
// churn of sessions rather than the fleet, until the stream's inactive threshold takes it hours
// later. A record the pass kept keeps its consumer and the position that consumer holds - a
// session that registered again between the pass's decision and its delete is receiving through
// it, and so are a live and an unresponsive session, whose records this pass never deletes.
func TestAReaperPassDeletesTheConsumerOfEveryRecordItDeleted(t *testing.T) {
	t.Parallel()
	// The pass's deletes go through the bucket's jetstream handle, which under a context with no
	// deadline waits the client's request wait (bus.WithRequestWait), and its status read through
	// the registry's legacy handle (WithSessionRequestWait): both wait until the test's shared
	// give-up, not their 10 s defaults.
	client := setupNATS(t, bus.WithRequestWait(untilGiveUp(t)))
	clock := &heldClock{now: time.Now()}
	var logs logtest.Buffer
	r := reapingRegistry(t, client, clock.Now, WithSessionRequestWait(untilGiveUp(t)), WithSessionLogger(slog.New(slog.NewTextHandler(&logs, nil))))
	for _, id := range []string{"ses_gone", "ses_back"} {
		if err := r.Put(id, SessionEntry{Port: 1, MachineID: "m1"}); err != nil {
			t.Fatalf("register %s: %v", id, err)
		}
	}
	clock.advance(90 * time.Second)
	if err := r.Put("ses_stalled", SessionEntry{Port: 2, MachineID: "m1"}); err != nil {
		t.Fatalf("register ses_stalled: %v", err)
	}
	clock.advance(61 * time.Second)
	if err := r.Put("ses_live", SessionEntry{Port: 3, MachineID: "m1"}); err != nil {
		t.Fatalf("register ses_live: %v", err)
	}
	// ses_gone and ses_back are 2m31s old (past the 2m horizon), ses_stalled 1m1s (past the 1m
	// live window, inside the horizon: an age of exactly the window still reads live, StateOf) and
	// ses_live has just registered.
	if _, state := r.Lookup("ses_stalled"); state != Unresponsive {
		t.Fatalf("ses_stalled = %s, want %s", state, Unresponsive)
	}
	// The registration of ses_back lands between the pass's decision and its delete. It is
	// written through a second registry while this one's watch is stopped, so the pass judges
	// ses_back on the row and the revision it holds now and the bucket holds neither: its
	// conditional delete is the refused one, in a pass and not in a call a test makes itself.
	r.StopWatch()
	returning := reapingRegistry(t, client, clock.Now)
	if err := returning.Put("ses_back", SessionEntry{Port: 1, MachineID: "m1"}); err != nil {
		t.Fatalf("re-register ses_back: %v", err)
	}

	var consumers []string
	reaper := SessionReaper{DeleteConsumer: func(_ context.Context, sessionID string) {
		consumers = append(consumers, sessionID)
	}}
	ctx := testwait.Context(t)
	if reaped := r.ReapSessions(ctx, reaper); reaped != 1 {
		t.Fatalf("the pass reaped %d records, want only ses_gone's", reaped)
	}
	if want := []string{"ses_gone"}; !slices.Equal(consumers, want) {
		t.Fatalf("the pass deleted the consumers of %v, want %v: every record it kept keeps its consumer", consumers, want)
	}
	// The refused delete of ses_back is kept without a warning; one the pass gave up on is kept
	// with one, and the list above cannot tell the two apart.
	requireNoReaperWarning(t, &logs, reaperAgeWarning)
	requireNoReaperWarning(t, &logs, reaperDeleteWarning)
}

// Every record a pass deleted has its consumer asked for, the one behind the other: a pass that
// stopped at the first consumer would leave every record behind it standing for a session that
// is gone, one more listener restart each cycle away from being judged again. The deleter
// answers nothing, so there is nothing here for the pass to read and nothing for it to decide:
// what became of each consumer is the deleter's own to log
// (cmd/listener sessionDelivery.deleteConsumer).
func TestAReaperPassAsksForTheConsumerOfEveryRecordItReaped(t *testing.T) {
	t.Parallel()
	// The pass's deletes go through the bucket's jetstream handle, which under a context with no
	// deadline waits the client's request wait (bus.WithRequestWait), and its status read and the
	// reads after it through the registry's legacy handle (WithSessionRequestWait): both wait until
	// the test's shared give-up, not their 10 s defaults.
	client := setupNATS(t, bus.WithRequestWait(untilGiveUp(t)))
	clock := &heldClock{now: time.Now()}
	var logs logtest.Buffer
	r := reapingRegistry(t, client, clock.Now, WithSessionRequestWait(untilGiveUp(t)), WithSessionLogger(slog.New(slog.NewTextHandler(&logs, nil))))
	for _, id := range []string{"ses_one", "ses_two"} {
		if err := r.Put(id, SessionEntry{Port: 1, MachineID: "m1"}); err != nil {
			t.Fatalf("register %s: %v", id, err)
		}
	}
	// Both records are past the two-minute horizon, so the pass judges both gone.
	clock.advance(3 * time.Minute)

	var asked []string
	reaper := SessionReaper{DeleteConsumer: func(_ context.Context, sessionID string) {
		asked = append(asked, sessionID)
	}}
	ctx := testwait.Context(t)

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
	requireNoReaperWarning(t, &logs, reaperAgeWarning)
}

// storedCountGap is the least span, in the stream's milliseconds, between the stamps of the last
// message a stored-count row publishes before its registration and the first it publishes after:
// each case of storedCountCases puts the registration a millisecond from one of the two, which
// leaves it two or more from the other.
const storedCountGap = 20 * time.Millisecond

// storedCountCases are the two sides of a stored-message count's cutoff, the registration: the
// count takes a message whose stamp, in the stream's nanoseconds, is later than the start of the
// registration's millisecond (storedWalk.firstAfter). after-last-old registers at the millisecond
// after that of the last message published before the registration, whose stamp is then earlier,
// so a count that took that message in is one too many; before-first-counted registers at the
// millisecond before that of the first message published after it, whose stamp is then later, so a
// count that left that message out is one too few.
var storedCountCases = []struct {
	name         string
	registration func(lastOld, firstCounted time.Time) time.Time
}{
	{"after-last-old", func(lastOld, _ time.Time) time.Time { return time.UnixMilli(lastOld.UnixMilli() + 10) }},
	{"before-first-counted", func(_, firstCounted time.Time) time.Time { return time.UnixMilli(firstCounted.UnixMilli() - 1) }},
}

// stampsAcrossTheCutoff reads the stamp the stream gave the last message it holds on subject,
// waits until the wall clock is storedCountGap past that stamp's millisecond, publishes the first
// message the count must take (publishFirst) and reads its stamp. The in-process server stamps
// each message on this process's wall clock as it stores it, so the wait puts that span between
// the two stamps; the row checks the stamps it read rather than assume it.
func stampsAcrossTheCutoff(t *testing.T, name string, client *bus.Client, subject string, publishFirst func()) (lastOld, firstCounted time.Time) {
	t.Helper()
	old, err := client.LastStoredMessage(testwait.Context(t), subject)
	if err != nil {
		t.Fatalf("%s: read the stamp of the last message stored on %s before the registration: %v", name, subject, err)
	}
	gapEnd := time.UnixMilli(old.Time.UnixMilli()).Add(storedCountGap)
	testwait.Until(t, fmt.Sprintf("the wall clock to pass %s, %s past the stamp of the last message stored on %s", gapEnd, storedCountGap, subject), func() (time.Time, bool) {
		now := time.Now()
		return now, !now.Before(gapEnd)
	})
	publishFirst()
	first, err := client.LastStoredMessage(testwait.Context(t), subject)
	if err != nil {
		t.Fatalf("%s: read the stamp of the first message stored on %s after the registration: %v", name, subject, err)
	}
	if gap := time.Duration(first.Time.UnixMilli()-old.Time.UnixMilli()) * time.Millisecond; gap < storedCountGap {
		t.Fatalf("%s: the stream stamped the first message published after the wait %s after the last one before it, want %s at least", name, gap, storedCountGap)
	}
	return old.Time, first.Time
}

// The count on a reaped session's log line is the messages the stream stored after that session's
// last registration, not every message it ever held for it: a session whose record reached the
// horizon is reported by how much piled up while it was not answering.
func TestAReapedSessionsStoredCountStartsAtItsLastRegistration(t *testing.T) {
	t.Parallel()
	for _, c := range storedCountCases {
		t.Run(c.name, func(t *testing.T) {
			// The stamp reads, the pass's stream state read and its delete take the client's
			// request wait (bus.WithRequestWait): neither testwait.Context under -timeout 0 nor a
			// reapPass context has a deadline, and the delete goes through the bucket's jetstream
			// handle. The pass's status read takes the registry's legacy handle's
			// (WithSessionRequestWait). Both wait until the test's shared give-up, not their 10 s
			// defaults.
			client := setupNATS(t, bus.WithRequestWait(untilGiveUp(t)))
			clock := &heldClock{now: time.Now()}
			var logs logtest.Buffer
			r := reapingRegistry(t, client, clock.Now, WithSessionRequestWait(untilGiveUp(t)), WithSessionLogger(slog.New(slog.NewTextHandler(&logs, nil))))
			const sessionID = "ses_counted"
			subject := contracts.LegacyAgentSubject(sessionID)
			publish := func(eventID string) {
				t.Helper()
				item := contracts.Envelope{
					EventID:        eventID,
					Source:         "agent",
					SourceSession:  "ses_sender",
					Topic:          subject,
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
			lastOld, firstCounted := stampsAcrossTheCutoff(t, c.name, client, subject, func() { publish("after-1") })
			publish("after-2")
			publish("after-3")
			// The registration is the record's UpdatedAt on the registry's held state clock, which
			// the count compares with the stamps, not the moment its write reaches the server; that
			// clock is apart from reapPass's stationary budget clock.
			clock.moveTo(c.registration(lastOld, firstCounted))
			if err := r.Put(sessionID, SessionEntry{Port: 1, MachineID: "m1", SelfSubscribed: true}); err != nil {
				t.Fatalf("%s: register %s: %v", c.name, sessionID, err)
			}
			clock.advance(3 * time.Minute)

			met := metrics.New()
			stored := met.NewCounter("stored", "test")
			if reaped := reapPass(t, r, SessionReaper{Client: client, StoredAfterLastSeen: stored}); reaped != 1 {
				t.Fatalf("%s: the pass reaped %d records, want the one past the horizon", c.name, reaped)
			}
			if got := counterValue(t, met, "stored"); got != 3 {
				t.Fatalf("%s: messages stored after the last registration = %d, want the 3 published after it", c.name, got)
			}
			requireNoReaperWarning(t, &logs, reaperAgeWarning)
		})
	}
}

// Stored counts share one pass-wide absolute budget across reads and subject forms. A read begun
// partway through that budget must stop at the original deadline without renewing five seconds,
// preserving the count already completed and marking the result bounded.
func TestAReaperStoredWalkKeepsOneAbsoluteBudgetAcrossReads(t *testing.T) {
	t.Parallel()
	const sessionID = "ses_absolute_budget"
	projectSubject := contracts.AgentSubject("INFRA", sessionID)
	legacySubject := contracts.LegacyAgentSubject(sessionID)

	for _, tc := range []struct {
		name        string
		wantStored  int64
		wantBounded bool
	}{
		{name: "before", wantStored: 2, wantBounded: false},
		{name: "at", wantStored: 1, wantBounded: true},
		{name: "after", wantStored: 1, wantBounded: true},
		{name: "caller-cancel", wantStored: 1, wantBounded: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			// The setup's read of the first stored message and the pass's delete, which goes through
			// the bucket's jetstream handle, wait until the test's shared give-up (bus.WithRequestWait),
			// not the client's 10 s: under -timeout 0 their contexts have no deadline.
			client := setupNATS(t, bus.WithRequestWait(untilGiveUp(t)))
			// Publish the project-form message first (seq 1) and the legacy-form message second
			// (seq 2). storedAfterLastSeen walks the legacy form first; reading seq 2 finishes
			// that form in two STREAM.MSG.GET requests (seek and count) with count 1, so the
			// third request is the first read of the project form.
			for _, message := range []struct {
				id      string
				subject string
			}{
				{id: "project-form", subject: projectSubject},
				{id: "legacy-form", subject: legacySubject},
			} {
				if err := client.Publish(contracts.Envelope{
					EventID:        message.id,
					Source:         "agent",
					SourceSession:  "ses_sender",
					Topic:          message.subject,
					DedupeKey:      message.id,
					IssuedAt:       time.Now().UnixMilli(),
					PayloadSummary: "stored across the reaper budget boundary",
				}); err != nil {
					t.Fatalf("publish %s on %s: %v", message.id, message.subject, err)
				}
			}
			// Stamp the registration just before the first message's server timestamp so both
			// forms count without sleeping on wall time.
			first, err := client.NextStoredMessage(testwait.Context(t), projectSubject, 1)
			if err != nil {
				t.Fatalf("read the first stored message's timestamp: %v", err)
			}
			stateClock := &heldClock{now: first.Time.Add(-time.Millisecond)}
			var logs logtest.Buffer
			// The pass's status read waits until the test's shared give-up, not the registry's 10 s.
			r := reapingRegistry(t, client, stateClock.Now, WithSessionRequestWait(untilGiveUp(t)), WithSessionLogger(slog.New(slog.NewTextHandler(&logs, nil))))
			if err := r.Put(sessionID, SessionEntry{Port: 1, MachineID: "m1", SelfSubscribed: true}); err != nil {
				t.Fatalf("register %s: %v", sessionID, err)
			}
			lastSeen := stateClock.Now().UnixMilli()
			stateClock.advance(3 * time.Minute)

			relay := testnats.StartUnansweredRelayOn(t, testnats.URL(t), "$JS.API.STREAM.MSG.GET."+bus.Stream)
			t.Cleanup(relay.Drop)
			// The stream state reads, the row's own and the pass's, wait until the test's shared
			// give-up (bus.WithRequestWait), not the reader's 10 s. The stored-message reads the pass
			// makes keep the budget's own deadline, which the fake clock shows them.
			reader, err := bus.Connect([]string{relay.URL()}, bus.WithRequestWait(untilGiveUp(t)))
			if err != nil {
				t.Fatalf("connect the stored-message reader through the relay: %v", err)
			}
			t.Cleanup(reader.Close)

			met := metrics.New()
			reaper := SessionReaper{
				Client:              reader,
				Reaped:              met.NewCounter("reaped", "test"),
				StoredAfterLastSeen: met.NewCounter("stored", "test"),
			}
			stream := reaper.streamState(testwait.Context(t))
			if stream.LastSeq != 2 {
				t.Fatalf("stream state = %+v, want LastSeq 2", stream)
			}
			start := time.Now()
			fake := clocktest.New(start)
			deadline := start.Add(reapStoredReadBudget)
			ctx, cancel := context.WithCancel(t.Context())
			t.Cleanup(cancel)

			holdNext := func() func() {
				ch := make(chan struct{})
				release := sync.OnceFunc(func() { close(ch) })
				t.Cleanup(release)
				relay.HoldNext(ch)
				return release
			}
			reaped := make(chan int, 1)
			// A pass that returned before the relay held one of its reads sends no more, so the
			// wait ends at its return too and fails by name rather than waiting for a read that
			// never comes.
			awaitHeld := func(what string) {
				t.Helper()
				returned := testwait.Until(t, what, func() (int, bool) {
					if relay.Sent() >= 1 {
						return -1, true
					}
					select {
					case got := <-reaped:
						return got, true
					default:
						return -1, false
					}
				})
				if returned >= 0 {
					t.Fatalf("the reaper pass returned before %s: it reaped %d", what, returned)
				}
			}

			releaseFirst := holdNext()
			go func() {
				reaped <- r.reapSessions(ctx, reaper, fake)
			}()

			// Let the legacy form's seek (request 1) complete and hold its count read (request 2).
			awaitHeld("the relay to hold the legacy subject's seek read")
			releaseSecond := holdNext()
			releaseFirst()

			// While the legacy form's count read is held, spend half of the pass-wide budget
			// without expiring it, then hold the project form's first read (request 3).
			awaitHeld("the relay to hold the legacy subject's count read")
			fake.AwaitArmed(t, "the earlier stored read's budget deadline", 1)
			fake.Advance(reapStoredReadBudget / 2)
			releaseThird := holdNext()
			releaseSecond()

			// Request 3 began after half the budget elapsed; wait until the relay holds it and
			// the fake clock has armed its deadline. Wait for any arm rather than a specific
			// timestamp so a renewed-deadline defect fails the count/bounded check below.
			awaitHeld("the relay to hold the project subject's read after part of the budget elapsed")
			fake.AwaitArmed(t, "the held stored read's budget deadline", 1)

			switch tc.name {
			case "before":
				fake.Set(deadline.Add(-time.Nanosecond))
				select {
				case got := <-reaped:
					t.Fatalf("the reaper pass ended before the original budget deadline (reaped %d)", got)
				default:
				}
				releaseThird()
			case "at":
				fake.Set(deadline)
				if len(fake.Armed()) > 0 {
					// A renewed deadline stayed armed past the original budget; release the held
					// request so the pass completes and fails the count/bounded assertions below
					// instead of waiting for testwait's give-up.
					releaseThird()
				}
			case "after":
				fake.Set(deadline.Add(time.Nanosecond))
				if len(fake.Armed()) > 0 {
					releaseThird()
				}
			case "caller-cancel":
				fake.Set(deadline.Add(-time.Nanosecond))
				cancel()
			}

			if got := testwait.Receive(t, "the reaper pass to finish at the "+tc.name+" boundary", reaped); got != 1 {
				t.Fatalf("reaped at the %s boundary = %d, want 1", tc.name, got)
			}
			if got := counterValue(t, met, "reaped"); got != 1 {
				t.Fatalf("reaped metric at the %s boundary = %d, want 1", tc.name, got)
			}
			if got := counterValue(t, met, "stored"); got != tc.wantStored {
				t.Fatalf("messages stored after the last registration at the %s boundary = %d, want %d without renewing the pass-wide budget", tc.name, got, tc.wantStored)
			}
			line := logs.Lines("session reaper deleted the record")
			wantCountAttr := fmt.Sprintf("messages_stored_after_last_seen=%d", tc.wantStored)
			wantBoundedAttr := fmt.Sprintf("messages_stored_after_last_seen_bounded=%t", tc.wantBounded)
			if !strings.Contains(line, wantCountAttr) || !strings.Contains(line, wantBoundedAttr) {
				t.Fatalf("reaper log line %q at the %s boundary lacks %q or %q", line, tc.name, wantCountAttr, wantBoundedAttr)
			}
			requireNoReaperWarning(t, &logs, reaperAgeWarning)
			if tc.name == "after" {
				// Past the original deadline (negative budget left), a new walk stops immediately
				// without sending another stored-message request.
				relay.Arm(0)
				count, bounded := reaper.storedAfterLastSeen(ctx, sessionID, lastSeen, stream, readBudget{clock: fake, deadline: deadline})
				if count != 0 || !bounded {
					t.Fatalf("stored count started after the budget expired = (%d, %t), want (0, true)", count, bounded)
				}
				if sent := relay.Sent(); sent != 0 {
					t.Fatalf("stored reads sent after the budget expired = %d, want 0", sent)
				}
			}
		})
	}
}

// A candidate the pass can name no revision for - the copy holds none because a watch moved the
// epoch under its read - is judged a second time, against the record the bucket holds, before
// anything is deleted. A session that registered since keeps its record, and a key the bucket no
// longer holds is no delete at all: neither is counted or logged as a session this pass took the
// record of. Deleting whatever that read answered took away the live registration of a session
// that had just come back, which is the one thing this whole change exists to stop.
func TestADeleteWithNoJudgedRevisionJudgesTheRecordAgain(t *testing.T) {
	t.Parallel()
	client := setupNATS(t)
	clock := &heldClock{now: time.Now()}
	// The judging reads and the read after them wait until the test's shared give-up, not the
	// registry's 10 s.
	r := reapingRegistry(t, client, clock.Now, WithSessionRequestWait(untilGiveUp(t)))
	if err := r.Put("ses_back", SessionEntry{Port: 1, MachineID: "m1"}); err != nil {
		t.Fatalf("register ses_back: %v", err)
	}
	clock.advance(3 * time.Minute)
	candidates := r.goneCandidates(clock.Now())
	if len(candidates) != 1 {
		t.Fatalf("the pass judged %+v, want the one record gone", candidates)
	}
	// The registration that lands between the pass's decision and its delete.
	if err := r.Put("ses_back", SessionEntry{Port: 1, MachineID: "m1"}); err != nil {
		t.Fatalf("re-register ses_back: %v", err)
	}
	ctx := testwait.Context(t)

	// The same candidate with no revision on it, which is what a copy that cannot fence the key
	// hands the pass (kvwatch.Copy.FenceFor).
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

// The count reaches the messages stored after the last registration however many the stream holds
// on that subject from before it: the walk steps over those in doubling strides rather than
// reading them one by one. Reading forward from the stream's first sequence spent the whole read
// cap on messages from before the registration and reported nothing stored for a session that had
// messages waiting - the worst case being the busiest session, which is the one an operator most
// wants the number for.
func TestAReapedSessionsStoredCountIsReachedPastMoreOldMessagesThanTheCap(t *testing.T) {
	t.Parallel()
	for _, c := range storedCountCases {
		t.Run(c.name, func(t *testing.T) {
			// The client's request wait and the registry's are those of
			// TestAReapedSessionsStoredCountStartsAtItsLastRegistration, for the same reads.
			client := setupNATS(t, bus.WithRequestWait(untilGiveUp(t)))
			clock := &heldClock{now: time.Now()}
			var logs logtest.Buffer
			r := reapingRegistry(t, client, clock.Now, WithSessionRequestWait(untilGiveUp(t)), WithSessionLogger(slog.New(slog.NewTextHandler(&logs, nil))))
			const sessionID = "ses_busy"
			subject := contracts.LegacyAgentSubject(sessionID)
			publish := func(eventID string) {
				t.Helper()
				item := contracts.Envelope{
					EventID:        eventID,
					Source:         "agent",
					SourceSession:  "ses_sender",
					Topic:          subject,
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
			lastOld, firstCounted := stampsAcrossTheCutoff(t, c.name, client, subject, func() { publish("after-1") })
			publish("after-2")
			// The registration is set on the held state clock, as in
			// TestAReapedSessionsStoredCountStartsAtItsLastRegistration.
			clock.moveTo(c.registration(lastOld, firstCounted))
			if err := r.Put(sessionID, SessionEntry{Port: 1, MachineID: "m1", SelfSubscribed: true}); err != nil {
				t.Fatalf("%s: register %s: %v", c.name, sessionID, err)
			}
			clock.advance(3 * time.Minute)

			met := metrics.New()
			stored := met.NewCounter("stored", "test")
			if reaped := reapPass(t, r, SessionReaper{Client: client, StoredAfterLastSeen: stored}); reaped != 1 {
				t.Fatalf("%s: the pass reaped %d records, want the one past the horizon", c.name, reaped)
			}
			if got := counterValue(t, met, "stored"); got != 2 {
				t.Fatalf("%s: messages stored after the last registration = %d, want the 2 published after it", c.name, got)
			}
			requireNoReaperWarning(t, &logs, reaperAgeWarning)
		})
	}
}

// The bucket's maximum age is settled on every pass, so an age another process raised reaches a
// running registry within one pass and with no restart: every row's deadline moves with it, and a
// record then stands long enough for the gone horizon to be reached. Without that, a deployment
// that raises the age has to restart every listener before any of them stops reading a stalled
// session as dead.
func TestAPassAdoptsAMaximumAgeAnotherProcessSet(t *testing.T) {
	t.Parallel()
	client := setupNATS(t)
	// The pass's status read waits until the test's shared give-up, not the registry's 10 s: a
	// status read that ended there leaves the minute in place.
	r, err := OpenSessionRegistry(t.Context(), client.Conn, WithSessionReplicas(1), WithSessionTTL(time.Minute), WithSessionRequestWait(untilGiveUp(t)))
	if err != nil {
		t.Fatalf("open session registry: %v", err)
	}
	t.Cleanup(r.StopWatch)
	waitFollowing(t, r)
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

	r.ReapSessions(t.Context(), SessionReaper{})
	if got := r.TTL(); got != 90*time.Minute {
		t.Fatalf("the maximum age in use after one pass = %s, want the 90m another process set", got)
	}
}

// A registry opened with a maximum age writes it on the bucket, so a bucket an older build created
// at the 5-minute default keeps a stalled session's record past the gone horizon from this
// listener's first pass onwards, and the age it reports is the age the bucket really carries.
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
