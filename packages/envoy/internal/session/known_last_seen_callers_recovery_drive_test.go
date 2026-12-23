package session

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A write of a known-session record's last_seen (rewriteLastSeen's compare-and-swap) whose reply
// the drop of its connection lost answers the loss, and each caller acts again. The store's client
// connects through a hold, which withholds the reply to the record's write and cuts the connection,
// refusing every reconnect until the caller has answered.
//   - The sweep's touches of this machine's due records (touchDue) count the lost touch and log the
//     pass's one WARN, naming the loss, and the sweep's next pass, which its hourly ticker starts
//     whatever the last one answered (sweepUntilStopped), reads each due record from the bucket's
//     leader again and touches it. The store's clocks are moved to the next hourly pass a day on.
//   - The session reaper's write of a gone entry's last heartbeat (recordLastHeartbeat, deleteGone's
//     beforeDelete) keeps the entry, logged at WARN naming the loss, and the reaper's next pass,
//     which its ticker runs whatever the last one answered (StartSessionReaper), judges the entry
//     gone again, reads the record from the leader, finds the heartbeat the lost write landed and
//     deletes the entry.
//
// The touches' control is a touch that failed left out of every later pass of the sweep: the next
// pass touches nothing, and the subtest fails at its read of the record after that pass. The
// reaper's control is a delete made though its known write failed (deleteGone answering
// beforeDelete's error with the delete): the pass sends the delete while the connection is down and
// waits for it, and the subtest gives up waiting for the pass to answer while the hold refuses every
// reconnect.
func TestAKnownRecordLastSeenWriteTheDropLostIsAnsweredAndEachCallerActsAgain(t *testing.T) {
	t.Parallel()
	t.Run("the sweep's next pass touches the record again", func(t *testing.T) {
		t.Parallel()
		r := newSessionLossRig(t)
		const sessionID = "ses_touch_lost"
		clk := &knownClock{at: time.Now().Truncate(time.Millisecond)}
		timers := clocktest.New(clk.Now())
		logs := &logtest.Buffer{}
		touches := KnownSessionTouches{Sessions: func() []ListedSession {
			return []ListedSession{{SessionID: sessionID, UpdatedAt: clk.Now().UnixMilli()}}
		}, Ready: func(ctx context.Context) error { <-ctx.Done(); return ctx.Err() }}
		known := openKnownOn(t, r.client.Connection(), clk.Now, WithKnownSessionTimers(timers), WithKnownSessionTouches(touches), WithKnownSessionLogger(slog.New(slog.NewTextHandler(logs, nil))))
		next := timers.Now().Add(time.Hour)
		timers.AwaitArmedAt(t, "the known store's hourly sweep", next)
		raw := rawKnown(t, r.client.Connection())
		value, err := json.Marshal(KnownSession{SessionID: sessionID, Topics: []string{"notifications.team.touch"}, LastSeen: clk.Now().Add(-25 * time.Hour).UnixMilli()})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := raw.Put(sessionID, value); err != nil {
			t.Fatal(err)
		}
		testwait.Until(t, "the copy to hold "+sessionID, func() (bool, bool) {
			_, ok := known.Get(sessionID)
			return ok, ok
		})

		held := r.hold.Hold("$KV." + bus.KnownSessionBucket + "." + sessionID)
		touched := make(chan struct{})
		go func() {
			defer close(touched)
			known.touchDue(r.ctx)
		}()
		testwait.Receive(t, "the hold to withhold the reply of the touch's write", held.Withheld())
		r.hold.Cut()
		testwait.Receive(t, "the touches to answer while the hold refuses every reconnect", touched)
		r.hold.Restore()
		warning := logs.Lines("the known-session store could not touch the records of some of this machine's sessions; the next pass tries them again")
		if !strings.Contains(warning, "touches_failed=1") || !strings.Contains(warning, bus.ErrRequestLostWithConnection.Error()) {
			t.Fatalf("the touches whose write the drop lost logged %q, want the pass's one WARN counting the failed touch and naming the loss:\n%s", warning, logs.String())
		}
		testwait.Until(t, "the store's client to reconnect", func() (string, bool) {
			return r.client.Connection().Status().String(), r.client.Connection().IsConnected()
		})

		if got, found, err := known.Read(r.ctx, sessionID); err != nil || !found || got.LastSeen != clk.Now().UnixMilli() {
			t.Fatalf("the record the lost touch left: %+v, %t, %v; want the touch landed at %d", got, found, err, clk.Now().UnixMilli())
		}
		clk.set(clk.Now().Add(25 * time.Hour))
		timers.Set(next)
		timers.AwaitArmedAt(t, "the next hourly pass to finish", next.Add(time.Hour))
		if got, found, err := known.Read(r.ctx, sessionID); err != nil || !found || got.LastSeen != clk.Now().UnixMilli() {
			t.Fatalf("the record after the next pass: %+v, %t, %v; want it touched at %d", got, found, err, clk.Now().UnixMilli())
		}
		if warnings := strings.Count(logs.String(), "could not touch the records"); warnings != 1 {
			t.Fatalf("the store logged %d touch failures, want the lost pass's one alone:\n%s", warnings, logs.String())
		}
	})
	t.Run("the reaper keeps the entry and its next pass deletes it", func(t *testing.T) {
		t.Parallel()
		r := newSessionLossRig(t)
		const sessionID = "ses_reap_heartbeat_lost"
		stamp := clocktest.New(time.Now().Truncate(time.Millisecond))
		logs := &logtest.Buffer{}
		registry := reapingRegistry(t, r.client, &clock{}, WithSessionClock(stamp.Now), WithSessionLogger(slog.New(slog.NewTextHandler(logs, nil))))
		known := openKnownOn(t, r.client.Connection(), stamp.Now, WithKnownSessionTimers(clocktest.New(stamp.Now())),
			WithKnownSessionTouches(KnownSessionTouches{Sessions: func() []ListedSession { return nil }, Ready: func(ctx context.Context) error { <-ctx.Done(); return ctx.Err() }}))
		if err := known.RecordWithin(r.ctx, KnownSession{SessionID: sessionID, Topics: []string{"notifications.team.reap"}}, nil); err != nil {
			t.Fatal(err)
		}
		stamp.Advance(45 * time.Minute)
		if err := registry.Put(sessionID, SessionEntry{MachineID: "test-machine", Port: 1}); err != nil {
			t.Fatal(err)
		}
		heartbeat := stamp.Now().UnixMilli()
		stamp.Advance(3 * time.Minute)
		reaper := SessionReaper{Known: known}
		entries, err := r.client.JS().KeyValue(bus.SessionBucket)
		if err != nil {
			t.Fatal(err)
		}

		held := r.hold.Hold("$KV." + bus.KnownSessionBucket + "." + sessionID)
		reaped := make(chan int, 1)
		go func() { reaped <- registry.ReapSessions(r.ctx, reaper) }()
		testwait.Receive(t, "the hold to withhold the reply of the reaper's write of the last heartbeat", held.Withheld())
		r.hold.Cut()
		n := testwait.Receive(t, "the reaper's pass to answer while the hold refuses every reconnect", reaped)
		connected := r.client.Connection().IsConnected()
		r.hold.Restore()
		if n != 0 || connected {
			t.Fatalf("the reaper's pass whose write of the last heartbeat the drop lost reaped %d entries, the client connected %t, want none reaped while the client was disconnected", n, connected)
		}
		warning := logs.Lines("session reaper kept a record it could not delete")
		if !strings.Contains(warning, "level=WARN") || !strings.Contains(warning, sessionID) || !strings.Contains(warning, bus.ErrRequestLostWithConnection.Error()) {
			t.Fatalf("the reaper's pass logged %q, want a WARN that it kept %s's entry, naming the loss:\n%s", warning, sessionID, logs.String())
		}
		testwait.Until(t, "the store's client to reconnect", func() (string, bool) {
			return r.client.Connection().Status().String(), r.client.Connection().IsConnected()
		})
		if _, err := entries.Get(sessionID); err != nil {
			t.Fatalf("the entry after the pass whose write of the last heartbeat the drop lost: %v, want it kept for the next pass", err)
		}

		if n := registry.ReapSessions(r.ctx, reaper); n != 1 {
			t.Fatalf("the reaper's next pass reaped %d entries, want %s's", n, sessionID)
		}
		if _, err := entries.Get(sessionID); !errors.Is(err, natsgo.ErrKeyNotFound) {
			t.Fatalf("the entry after the reaper's next pass: %v, want it deleted", err)
		}
		if got, found, err := known.Read(r.ctx, sessionID); err != nil || !found || got.LastSeen != heartbeat {
			t.Fatalf("the known record after the reaper's next pass: %+v, %t, %v; want last_seen the entry's last heartbeat %d", got, found, err, heartbeat)
		}
	})
}
