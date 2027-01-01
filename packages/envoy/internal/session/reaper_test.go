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

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/metrics"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	natsgo "github.com/nats-io/nats.go"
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

func reapPass(t *testing.T, r *SessionRegistry, reaper SessionReaper) int {
	t.Helper()
	ctx := t.Context()
	reaper.clock = clocktest.New(time.Now())
	var reaped int
	testwait.Returns(t, "the reaper's pass to end", func() {
		reaped = r.ReapSessions(ctx, reaper)
	})
	return reaped
}

func reapingRegistry(t *testing.T, client *bus.Client, now func() time.Time, options ...SessionRegistryOption) *SessionRegistry {
	t.Helper()
	r := givenUpRegistry(t, client, append([]SessionRegistryOption{
		WithSessionClock(now),
		WithSessionLiveWindow(time.Minute),
		WithSessionGoneHorizon(2 * time.Minute),
	}, options...)...)
	waitFollowing(t, r)
	return r
}

func requireNoReaperWarning(t *testing.T, logs *logtest.Buffer, warning string) {
	t.Helper()
	if warned := logs.Lines(warning); warned != "" {
		t.Fatalf("the pass logged %q, want none: it gave up on a bucket call it waits for until the test's give-up:\n%s", warning, warned)
	}
}

func TestAReaperPassDeletesARecordPastTheHorizonAndKeepsOneRegisteredSince(t *testing.T) {
	t.Parallel()
	client := setupNATS(t)
	clock := clocktest.New(time.Now())
	r := reapingRegistry(t, client, clock.Now)
	for _, id := range []string{"ses_gone", "ses_back"} {
		if err := r.Put(id, SessionEntry{Port: 1, MachineID: "m1"}); err != nil {
			t.Fatalf("register %s: %v", id, err)
		}
	}
	clock.Advance(3 * time.Minute)

	candidates := r.goneCandidates(clock.Now())
	if len(candidates) != 2 {
		t.Fatalf("the pass judged %+v, want both records gone", candidates)
	}
	if err := r.Put("ses_back", SessionEntry{Port: 1, MachineID: "m1"}); err != nil {
		t.Fatalf("re-register ses_back: %v", err)
	}
	ctx := testwait.Context(t)
	for _, candidate := range candidates {
		_, deleted, err := r.deleteGone(ctx, candidate, nil)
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
	clock := clocktest.New(time.Now())
	var logs logtest.Buffer
	r := reapingRegistry(t, client, clock.Now, WithSessionLogger(slog.New(slog.NewTextHandler(&logs, nil))))
	if err := r.Put("ses_gone", SessionEntry{Port: 1, MachineID: "m1"}); err != nil {
		t.Fatalf("register ses_gone: %v", err)
	}
	clock.Advance(time.Minute)
	if err := r.Put("ses_stalled", SessionEntry{Port: 2, MachineID: "m1"}); err != nil {
		t.Fatalf("register ses_stalled: %v", err)
	}
	clock.Advance(time.Minute + time.Millisecond)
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
		now := clocktest.New(time.Now())
		r := reapingRegistry(t, client, now.Now)
		met := metrics.New()
		reaper := SessionReaper{Reaped: met.NewCounter(reapedName, reapedHelp)}
		for pass, sessionID := range []string{"ses_gone_first", "ses_gone_second"} {
			if err := r.Put(sessionID, SessionEntry{Port: 1, MachineID: "m1"}); err != nil {
				t.Fatalf("register %s: %v", sessionID, err)
			}
			now.Advance(3 * time.Minute)
			if reaped := reapPass(t, r, reaper); reaped != 1 {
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
		now := clocktest.New(time.Now())
		r := reapingRegistry(t, client, now.Now, WithSessionTTL(time.Second))
		const sessionID = "ses_expired"
		if err := r.Put(sessionID, SessionEntry{Port: 1, MachineID: "m1"}); err != nil {
			t.Fatalf("register %s: %v", sessionID, err)
		}
		js, err := jetStreamUntilGiveUp(t, client.Conn)
		if err != nil {
			t.Fatalf("jetstream: %v", err)
		}
		bucket, err := js.KeyValue(bus.SessionBucket)
		if err != nil {
			t.Fatalf("open the session bucket: %v", err)
		}
		waitFor(t, "the bucket's maximum age to remove "+sessionID, func() bool {
			_, err := bucket.Get(sessionID)
			return errors.Is(err, natsgo.ErrKeyNotFound)
		})
		now.Advance(3 * time.Minute)
		if candidates := r.goneCandidates(now.Now()); len(candidates) != 1 || candidates[0].sessionID != sessionID || candidates[0].revision == 0 {
			t.Fatalf("the pass judges %+v, want the row of %s at the revision the copy holds: the copy still holds the row the bucket dropped", candidates, sessionID)
		}

		met := metrics.New()
		if reaped := reapPass(t, r, SessionReaper{Reaped: met.NewCounter(reapedName, reapedHelp)}); reaped != 0 {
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
	clock := clocktest.New(time.Now())
	var logs logtest.Buffer
	r := reapingRegistry(t, client, clock.Now, WithSessionLogger(slog.New(slog.NewTextHandler(&logs, nil))))
	for _, id := range []string{"ses_gone", "ses_back"} {
		if err := r.Put(id, SessionEntry{Port: 1, MachineID: "m1"}); err != nil {
			t.Fatalf("register %s: %v", id, err)
		}
	}
	clock.Advance(time.Minute)
	if err := r.Put("ses_stalled", SessionEntry{Port: 2, MachineID: "m1"}); err != nil {
		t.Fatalf("register ses_stalled: %v", err)
	}
	clock.Advance(time.Minute + time.Millisecond)
	if err := r.Put("ses_live", SessionEntry{Port: 3, MachineID: "m1"}); err != nil {
		t.Fatalf("register ses_live: %v", err)
	}
	if _, state := r.Lookup("ses_stalled"); state != Unresponsive {
		t.Fatalf("ses_stalled = %s, want %s", state, Unresponsive)
	}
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
	requireNoReaperWarning(t, &logs, reaperAgeWarning)
	requireNoReaperWarning(t, &logs, reaperDeleteWarning)
}

func TestAReaperPassAsksForTheConsumerOfEveryRecordItReaped(t *testing.T) {
	t.Parallel()
	client := setupNATS(t)
	clock := clocktest.New(time.Now())
	var logs logtest.Buffer
	r := reapingRegistry(t, client, clock.Now, WithSessionLogger(slog.New(slog.NewTextHandler(&logs, nil))))
	for _, id := range []string{"ses_one", "ses_two"} {
		if err := r.Put(id, SessionEntry{Port: 1, MachineID: "m1"}); err != nil {
			t.Fatalf("register %s: %v", id, err)
		}
	}
	clock.Advance(3 * time.Minute)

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

const storedCountGap = 3 * time.Millisecond

var storedCountCases = []struct {
	name         string
	registration func(lastOld, firstCounted time.Time) time.Time
}{
	{"after-last-old", func(lastOld, _ time.Time) time.Time { return time.UnixMilli(lastOld.UnixMilli() + 1) }},
	{"before-first-counted", func(_, firstCounted time.Time) time.Time { return time.UnixMilli(firstCounted.UnixMilli() - 1) }},
}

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

func countsTheMessagesStoredSinceTheRegistration(t *testing.T, before, after int) {
	for _, c := range storedCountCases {
		t.Run(c.name, func(t *testing.T) {
			client := setupNATS(t)
			clock := clocktest.New(time.Now())
			var logs logtest.Buffer
			r := reapingRegistry(t, client, clock.Now, WithSessionLogger(slog.New(slog.NewTextHandler(&logs, nil))))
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
			for i := range before {
				publish(fmt.Sprintf("before-%d", i+1))
			}
			lastOld, firstCounted := stampsAcrossTheCutoff(t, c.name, client, subject, func() { publish("after-1") })
			for i := 1; i < after; i++ {
				publish(fmt.Sprintf("after-%d", i+1))
			}
			clock.Set(c.registration(lastOld, firstCounted))
			if err := r.Put(sessionID, SessionEntry{Port: 1, MachineID: "m1", SelfSubscribed: true}); err != nil {
				t.Fatalf("%s: register %s: %v", c.name, sessionID, err)
			}
			clock.Advance(3 * time.Minute)

			met := metrics.New()
			stored := met.NewCounter("stored", "test")
			if reaped := reapPass(t, r, SessionReaper{Client: client, StoredAfterLastSeen: stored}); reaped != 1 {
				t.Fatalf("%s: the pass reaped %d records, want the one past the horizon", c.name, reaped)
			}
			if got := counterValue(t, met, "stored"); got != int64(after) {
				t.Fatalf("%s: messages stored after the last registration = %d, want the %d published after it", c.name, got, after)
			}
			requireNoReaperWarning(t, &logs, reaperAgeWarning)
		})
	}
}

// If this test fails because it is brittle, delete it.
func TestAReapedSessionsStoredCountStartsAtItsLastRegistration(t *testing.T) {
	t.Parallel()
	countsTheMessagesStoredSinceTheRegistration(t, 2, 3)
	t.Run("one-absolute-budget-across-reads", storedWalkKeepsOneAbsoluteBudgetAcrossReads)
}

func storedWalkKeepsOneAbsoluteBudgetAcrossReads(t *testing.T) {
	t.Parallel()
	const sessionID = "ses_absolute_budget"
	const wantStoredReadBudget = 5 * time.Second
	projectSubject := contracts.AgentSubject("INFRA", sessionID)
	legacySubject := contracts.LegacyAgentSubject(sessionID)

	for _, tc := range []struct {
		name          string
		fromDeadline  time.Duration
		callerCancels bool
		wantStored    int64
		wantBounded   bool
	}{
		{name: "before", fromDeadline: -time.Nanosecond, wantStored: 2, wantBounded: false},
		{name: "at", fromDeadline: 0, wantStored: 1, wantBounded: true},
		{name: "after", fromDeadline: time.Nanosecond, wantStored: 1, wantBounded: true},
		{name: "caller-cancel", fromDeadline: -time.Nanosecond, callerCancels: true, wantStored: 1, wantBounded: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			client := setupNATS(t)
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
			first, err := client.NextStoredMessage(testwait.Context(t), projectSubject, 1)
			if err != nil {
				t.Fatalf("read the first stored message's timestamp: %v", err)
			}
			stateClock := clocktest.New(first.Time.Add(-time.Millisecond))
			var logs logtest.Buffer
			r := reapingRegistry(t, client, stateClock.Now, WithSessionLogger(slog.New(slog.NewTextHandler(&logs, nil))))
			if err := r.Put(sessionID, SessionEntry{Port: 1, MachineID: "m1", SelfSubscribed: true}); err != nil {
				t.Fatalf("register %s: %v", sessionID, err)
			}
			lastSeen := stateClock.Now().UnixMilli()
			stateClock.Advance(3 * time.Minute)

			relay := testnats.StartUnansweredRelayOn(t, testnats.URL(t), "$JS.API.STREAM.MSG.GET."+bus.Stream)
			t.Cleanup(relay.Drop)
			reader, err := bus.Connect([]string{relay.URL()}, givenUpOptions(t)...)
			if err != nil {
				t.Fatalf("connect the stored-message reader through the relay: %v", err)
			}
			t.Cleanup(reader.Close)

			start := time.Now()
			fake := clocktest.New(start)
			met := metrics.New()
			reaper := SessionReaper{
				Client:              reader,
				Reaped:              met.NewCounter("reaped", "test"),
				StoredAfterLastSeen: met.NewCounter("stored", "test"),
				clock:               fake,
			}
			stream, err := reaper.streamState(testwait.Context(t))
			if err != nil || stream.LastSeq != 2 {
				t.Fatalf("stream state = %+v, %v, want LastSeq 2", stream, err)
			}
			deadline := start.Add(wantStoredReadBudget)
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
				reaped <- r.ReapSessions(ctx, reaper)
			}()

			awaitHeld("the relay to hold the read of the legacy subject's newest message")
			releaseSecond := holdNext()
			releaseFirst()

			awaitHeld("the relay to hold the read of the legacy subject from when the session was last seen")
			fake.AwaitArmed(t, "the earlier stored read's budget deadline", 1)
			fake.Advance(wantStoredReadBudget / 2)
			releaseThird := holdNext()
			releaseSecond()

			awaitHeld("the relay to hold the project subject's read after part of the budget elapsed")
			fake.AwaitArmed(t, "the held stored read's budget deadline", 1)

			fake.Set(deadline.Add(tc.fromDeadline))
			if tc.fromDeadline < 0 {
				select {
				case got := <-reaped:
					t.Fatalf("the reaper pass ended before the original budget deadline (reaped %d)", got)
				default:
				}
			}
			if tc.callerCancels {
				cancel()
			} else if len(fake.Armed()) > 0 {
				releaseThird()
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
			line := logs.Lines(reaperDeletedWarning)
			wantCountAttr := fmt.Sprintf("messages_stored_after_last_seen=%d", tc.wantStored)
			wantBoundedAttr := fmt.Sprintf("messages_stored_after_last_seen_bounded=%t", tc.wantBounded)
			if !strings.Contains(line, wantCountAttr) || !strings.Contains(line, wantBoundedAttr) {
				t.Fatalf("reaper log line %q at the %s boundary lacks %q or %q", line, tc.name, wantCountAttr, wantBoundedAttr)
			}
			requireNoReaperWarning(t, &logs, reaperAgeWarning)
			if tc.fromDeadline > 0 {
				relay.Arm(0)
				count, bounded := reaper.storedAfterLastSeen(ctx, sessionID, lastSeen, *stream, deadline)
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

// A pass that cannot read the stream's state knows nothing of the session's messages, so it logs why
// and its line on the session must not call the count of 0 a full one. Over a stream that holds no
// message it is.
func TestAReaperPassSaysWhetherItReadTheStream(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name        string
		unread      bool
		wantBounded bool
	}{
		{name: "empty stream"},
		{name: "unread stream", unread: true, wantBounded: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			clock := clocktest.New(time.Now())
			var logs logtest.Buffer
			r := reapingRegistry(t, setupNATS(t), clock.Now, WithSessionLogger(slog.New(slog.NewTextHandler(&logs, nil))))
			if err := r.Put("ses_gone", SessionEntry{Port: 1, MachineID: "m1"}); err != nil {
				t.Fatalf("register ses_gone: %v", err)
			}
			clock.Advance(3 * time.Minute)

			reader := setupNATS(t)
			if tc.unread {
				reader.Close()
			}
			met := metrics.New()
			reaper := SessionReaper{
				Client:              reader,
				Reaped:              met.NewCounter("reaped", "test"),
				StoredAfterLastSeen: met.NewCounter("stored", "test"),
			}
			if got := r.ReapSessions(testwait.Context(t), reaper); got != 1 {
				t.Fatalf("reaped = %d, want 1", got)
			}
			line := logs.Lines(reaperDeletedWarning)
			want := fmt.Sprintf("messages_stored_after_last_seen=0 messages_stored_after_last_seen_bounded=%t", tc.wantBounded)
			if !strings.Contains(line, want) {
				t.Fatalf("the pass logged %q, want %q", line, want)
			}
			why, wantWhy := logs.Lines(reaperStreamWarning), fmt.Sprintf("error=%q", natsgo.ErrConnectionClosed.Error())
			if tc.unread && !strings.Contains(why, wantWhy) || !tc.unread && why != "" {
				t.Fatalf("the pass logged %q of its read of the stream, want %q only when it could not read it", why, wantWhy)
			}
		})
	}
}

// A candidate the pass can name no revision for - the copy holds none because a watch moved the
// epoch under its read - is judged a second time, against the record the bucket holds, before
// anything is deleted. A session that registered since keeps its record, and a key the bucket no
// longer holds is no delete at all: neither is counted or logged as a session this pass took the
// record of. A delete of whatever that read answered would take away the live registration of a
// session that had just come back.
// If this test fails because it is brittle, delete it.
func TestADeleteWithNoJudgedRevisionJudgesTheRecordAgain(t *testing.T) {
	t.Parallel()
	client := setupNATS(t)
	clock := clocktest.New(time.Now())
	r := reapingRegistry(t, client, clock.Now)
	if err := r.Put("ses_back", SessionEntry{Port: 1, MachineID: "m1"}); err != nil {
		t.Fatalf("register ses_back: %v", err)
	}
	clock.Advance(3 * time.Minute)
	candidates := r.goneCandidates(clock.Now())
	if len(candidates) != 1 {
		t.Fatalf("the pass judged %+v, want the one record gone", candidates)
	}
	if err := r.Put("ses_back", SessionEntry{Port: 1, MachineID: "m1"}); err != nil {
		t.Fatalf("re-register ses_back: %v", err)
	}
	ctx := testwait.Context(t)

	unfenced := goneCandidate{sessionID: "ses_back", lastSeen: candidates[0].lastSeen}
	switch _, deleted, err := r.deleteGone(ctx, unfenced, nil); {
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
	switch _, deleted, err := r.deleteGone(ctx, missing, nil); {
	case err != nil:
		t.Fatalf("delete a key the bucket does not hold: %v", err)
	case deleted:
		t.Fatal("the pass counted a key the bucket did not hold")
	}
}

// The count reaches the messages stored after the last registration however many the stream holds
// on that subject from before it: the walk starts at the time of that registration. A walk that read
// forward from the stream's first sequence would spend
// the whole read cap on messages from before the registration and report nothing stored for a
// session that had messages waiting - the worst case being the busiest session, which is the one
// an operator most wants the number for.
// If this test fails because it is brittle, delete it.
func TestAReapedSessionsStoredCountIsReachedPastMoreOldMessagesThanTheCap(t *testing.T) {
	t.Parallel()
	countsTheMessagesStoredSinceTheRegistration(t, reapStoredMessageCap+100, 2)
}

func TestAPassAdoptsAMaximumAgeAnotherProcessSet(t *testing.T) {
	t.Parallel()
	client := setupNATS(t)
	r := givenUpRegistry(t, client, WithSessionTTL(time.Minute))
	waitFollowing(t, r)
	if got := r.TTL(); got != time.Minute {
		t.Fatalf("the registry opened on a %s maximum age, want the minute the bucket was created with", got)
	}

	js, err := jetStreamUntilGiveUp(t, client.Conn)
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

func TestOpeningWithAMaximumAgeWritesItOnTheBucket(t *testing.T) {
	t.Parallel()
	client := setupNATS(t)
	givenUpRegistry(t, client, WithSessionTTL(time.Minute)).StopWatch()

	raised := givenUpRegistry(t, client, WithSessionTTL(time.Minute), WithSessionMaxAge(90*time.Minute))
	if got := raised.TTL(); got != 90*time.Minute {
		t.Fatalf("the maximum age in use = %s, want the 90m the registry was opened with", got)
	}

	js, err := client.Conn.JetStream(testnats.MaxWait(t))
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

func TestARecordWhoseLookupFailedCostsAReaperPassOnlyThatRecordAndTheNextPassDeletesIt(t *testing.T) {
	t.Parallel()
	const failed, other = "ses_lookup_failed", "ses_lookup_answered"
	lookups := testnats.StartFailedLookups(t, testnats.URL(t), "$KV."+bus.SessionBucket+"."+failed)
	client := setupSessionBus(t, lookups.URL())
	clock := clocktest.New(time.Now())
	var logs logtest.Buffer
	r := reapingRegistry(t, client, clock.Now, WithSessionLogger(slog.New(slog.NewTextHandler(&logs, nil))))
	for _, id := range []string{failed, other} {
		if err := r.Put(id, SessionEntry{Port: 1, MachineID: "m1"}); err != nil {
			t.Fatalf("register %s: %v", id, err)
		}
	}
	clock.Advance(3 * time.Minute)

	lookups.Fail()
	reaped := reapPass(t, r, SessionReaper{})
	lookups.Mend(t)

	if reaped != 1 {
		t.Fatalf("the pass reaped %d records, want %s alone:\n%s", reaped, other, logs.String())
	}
	requireDeleted(t, r, other)
	if warned := logs.Lines(reaperDeleteWarning); !strings.Contains(warned, "level=WARN") || !strings.Contains(warned, failed) || !strings.Contains(warned, testnats.LookupFailed) {
		t.Fatalf("the pass whose delete of %s the store failed logged %q, want a WARN naming the session and %q:\n%s", failed, warned, testnats.LookupFailed, logs.String())
	}
	if _, err := r.Refresh(testwait.Context(t), failed); err != nil {
		t.Fatalf("the bucket's record of %s after the pass: %v, want it kept", failed, err)
	}

	if reaped := reapPass(t, r, SessionReaper{}); reaped != 1 {
		t.Fatalf("the next pass reaped %d records, want %s:\n%s", reaped, failed, logs.String())
	}
	requireDeleted(t, r, failed)
}
