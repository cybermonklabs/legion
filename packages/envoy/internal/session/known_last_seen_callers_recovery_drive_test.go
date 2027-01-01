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

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus/bustest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestAKnownRecordLastSeenWriteTheDropLostIsAnsweredAndEachCallerActsAgain(t *testing.T) {
	t.Parallel()
	t.Run("the sweep's next pass touches the record again", func(t *testing.T) {
		t.Parallel()
		proxy := testnats.StartProxy(t, testnats.URL(t))
		t.Cleanup(proxy.Restore)
		conn := bustest.Fixture(bustest.HeldClient(t, proxy.URL(), bus.WithReconnectWait(10*time.Millisecond)).Connection())
		ctx := testwait.Context(t)
		const sessionID = "ses_touch_lost"
		clk := &knownClock{at: time.Now().Truncate(time.Millisecond)}
		timers := clocktest.New(clk.Now())
		logs := &logtest.Buffer{}
		touches := KnownSessionTouches{Sessions: func() []ListEntry {
			return []ListEntry{{SessionID: sessionID, SessionEntry: SessionEntry{UpdatedAt: clk.Now().UnixMilli(), CredentialAt: clk.Now().UnixMilli()}}}
		}, Ready: func(ctx context.Context) error { <-ctx.Done(); return ctx.Err() }}
		known := openKnownOn(t, conn, clk.Now, WithKnownSessionTimers(timers), WithKnownSessionTouches(touches), WithKnownSessionLogger(slog.New(slog.NewTextHandler(logs, nil))))
		next := timers.Now().Add(time.Hour)
		timers.AwaitArmedAt(t, "the known store's hourly sweep", next)
		raw := rawKnown(t, conn)
		stored := clk.Now().Add(-25 * time.Hour).UnixMilli()
		value, err := json.Marshal(KnownSession{SessionID: sessionID, Topics: []string{"notifications.team.touch"}, LastSeen: stored})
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

		withheld := proxy.Withhold("$KV."+bus.KnownSessionBucket+"."+sessionID, "")
		t.Cleanup(withheld.Release)
		touched := make(chan struct{})
		go func() {
			defer close(touched)
			known.touchDue(ctx)
		}()
		testwait.Receive(t, "the proxy to keep the touch's write from the server", withheld.Held())
		proxy.Cut()
		testwait.Receive(t, "the touches to answer while the proxy refuses every reconnect", touched)
		withheld.Release()
		proxy.Restore()
		warning := logs.Lines("the known-session store could not touch the records of some of this machine's sessions; the next pass tries them again")
		if !strings.Contains(warning, "touches_failed=1") || !strings.Contains(warning, bus.ErrRequestLostWithConnection.Error()) {
			t.Fatalf("the touches whose write the drop lost logged %q, want the pass's one WARN counting the failed touch and naming the loss:\n%s", warning, logs.String())
		}
		testwait.Until(t, "the store's client to reconnect", func() (string, bool) {
			return conn.Status().String(), conn.IsConnected()
		})

		if got, found, err := known.Read(ctx, sessionID); err != nil || !found || got.LastSeen != stored {
			t.Fatalf("the record after the touch the server never received: %+v, %t, %v; want last_seen still %d", got, found, err, stored)
		}
		timers.Set(next)
		timers.AwaitArmedAt(t, "the next hourly pass to finish", next.Add(time.Hour))
		if got, found, err := known.Read(ctx, sessionID); err != nil || !found || got.LastSeen != clk.Now().UnixMilli() {
			t.Fatalf("the record after the next pass: %+v, %t, %v; want the lost touch made again, at %d", got, found, err, clk.Now().UnixMilli())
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
		registry := reapingRegistry(t, r.client, stamp.Now, WithSessionLogger(slog.New(slog.NewTextHandler(logs, nil))))
		known := openKnownOn(t, r.client.Connection(), stamp.Now, WithKnownSessionTimers(clocktest.New(stamp.Now())),
			WithKnownSessionTouches(KnownSessionTouches{Sessions: func() []ListEntry { return nil }, Ready: func(ctx context.Context) error { <-ctx.Done(); return ctx.Err() }}))
		if err := register(t, known, KnownSession{SessionID: sessionID, Topics: []string{"notifications.team.reap"}}); err != nil {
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
		r.hold.Restore()
		if n != 0 {
			t.Fatalf("the reaper's pass whose write of the last heartbeat the drop lost reaped %d entries, want none", n)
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
