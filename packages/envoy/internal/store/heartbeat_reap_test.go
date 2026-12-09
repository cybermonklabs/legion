package store

import (
	"context"
	"encoding/json"
	"log/slog"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/kvchunk"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// interestLastWrite keeps existing reaper fixtures on their registration's last write.
func interestLastWrite(reg *Registry) func(string) int64 {
	return func(id string) int64 {
		row, _ := reg.Cached(id)
		return row.UpdatedAt
	}
}

func reapWithHeartbeat(t *testing.T, reg *Registry, heartbeat int64, want InterestSweep) {
	t.Helper()
	got, err := reg.Reap(func(string) (bool, error) { return false, nil }, func(string) int64 { return heartbeat }, InterestReapGrace)
	if err != nil || got != want {
		t.Fatalf("Reap at %s = %+v, %v; want %+v", reg.now(), got, err, want)
	}
}

func TestTheReapGraceCountsFromTheSessionsLastHeartbeat(t *testing.T) {
	t.Parallel()
	start := time.Now().Truncate(time.Millisecond)
	clk := &manualClock{at: start.Add(-3 * 24 * time.Hour)}
	reg, _ := clockedRegistry(t, clk)
	upsertOrFail(t, reg, "ses_heartbeat_grace", stoppedTestTopic)
	// The session record disappeared at start; its last heartbeat remains known.
	clk.Set(start.Add(InterestReapAllowance(InterestReapGrace)))
	reapWithHeartbeat(t, reg, start.UnixMilli(), InterestSweep{})
	if row, _ := reg.Cached("ses_heartbeat_grace"); row.Stopped {
		t.Fatal("the row stopped at the exact heartbeat grace boundary")
	}
	clk.Set(clk.Now().Add(time.Millisecond))
	reapWithHeartbeat(t, reg, start.UnixMilli(), InterestSweep{Stopped: 1})
	requireStoppedInterest(t, reg, "ses_heartbeat_grace", start.UnixMilli(), "/work/ses_heartbeat_grace", stoppedTestTopic)
}

func TestARowOfASessionDeadPastThirtyDaysFromItsLastWriteIsStoppedNotDeleted(t *testing.T) {
	t.Parallel()
	start := time.Now().Truncate(time.Millisecond)
	clk := &manualClock{at: start.Add(-31 * 24 * time.Hour)}
	reg, _ := clockedRegistry(t, clk)
	upsertOrFail(t, reg, "ses_old_write", stoppedTestTopic)
	clk.Set(start.Add(InterestReapAllowance(InterestReapGrace) + time.Millisecond))
	reapWithHeartbeat(t, reg, start.UnixMilli(), InterestSweep{Stopped: 1})
	requireStoppedInterest(t, reg, "ses_old_write", start.UnixMilli(), "/work/ses_old_write", stoppedTestTopic)
}

func TestAStopWithNoKnownHeartbeatWritesTheStopsOwnTime(t *testing.T) {
	t.Parallel()
	start := time.Now().Truncate(time.Millisecond)
	clk := &manualClock{at: start}
	reg, _ := clockedRegistry(t, clk)
	upsertOrFail(t, reg, "ses_no_heartbeat", stoppedTestTopic)
	clk.Set(start.Add(InterestReapAllowance(InterestReapGrace)))
	reapWithHeartbeat(t, reg, 0, InterestSweep{})
	if row, _ := reg.Cached("ses_no_heartbeat"); row.Stopped {
		t.Fatal("a row without a known heartbeat stopped at the exact write grace boundary")
	}
	clk.Set(clk.Now().Add(time.Millisecond))
	reapWithHeartbeat(t, reg, 0, InterestSweep{Stopped: 1})
	if clk.Now().UnixMilli() <= 0 {
		t.Fatal("the fixture's stop time must be a valid record timestamp")
	}
	requireStoppedInterest(t, reg, "ses_no_heartbeat", clk.Now().UnixMilli(), "/work/ses_no_heartbeat", stoppedTestTopic)
}

func TestAnOldRowWithNoKnownHeartbeatIsStoppedNotDeleted(t *testing.T) {
	t.Parallel()
	start := time.Now().Truncate(time.Millisecond)
	clk := &manualClock{at: start.Add(-31 * 24 * time.Hour)}
	reg, kv := clockedRegistry(t, clk)
	upsertOrFail(t, reg, "ses_unknown_old", stoppedTestTopic)
	clk.Set(start)
	reapWithHeartbeat(t, reg, 0, InterestSweep{Stopped: 1})
	requireStoppedInterest(t, reg, "ses_unknown_old", start.UnixMilli(), "/work/ses_unknown_old", stoppedTestTopic)
	clk.Set(start.Add(InterestReapAllowance(StoppedInterestRetention)))
	reapWithHeartbeat(t, reg, 0, InterestSweep{})
	requireStoppedInterest(t, reg, "ses_unknown_old", start.UnixMilli(), "/work/ses_unknown_old", stoppedTestTopic)
	clk.Set(clk.Now().Add(time.Millisecond))
	reapWithHeartbeat(t, reg, 0, InterestSweep{Reaped: 1})
	requireNoInterest(t, kv, "ses_unknown_old")
}

func TestNoRowIsStoppedOrDeletedSoonerThanAtMain(t *testing.T) {
	t.Parallel()
	for _, topics := range [][]string{{stoppedTestTopic}, {"notifications.agent.ses_main_guard"}} {
		t.Run(topics[0], func(t *testing.T) {
			start := time.Now().Truncate(time.Millisecond)
			clk := &manualClock{at: start}
			reg, kv := clockedRegistry(t, clk)
			upsertOrFail(t, reg, "ses_main_guard", topics...)
			heartbeat := start.Add(-time.Hour).UnixMilli()
			clk.Set(start.Add(InterestReapAllowance(InterestReapGrace)))
			reapWithHeartbeat(t, reg, heartbeat, InterestSweep{})
			row, err := reg.Get(testwait.Context(t), "ses_main_guard")
			if err != nil || row.Stopped {
				t.Fatalf("row at main's grace = %+v, %v; want its live registration", row, err)
			}
			clk.Set(clk.Now().Add(time.Millisecond))
			if topics[0] != stoppedTestTopic {
				reapWithHeartbeat(t, reg, heartbeat, InterestSweep{Reaped: 1})
				requireNoInterest(t, kv, "ses_main_guard")
				return
			}
			reapWithHeartbeat(t, reg, heartbeat, InterestSweep{Stopped: 1})
			requireStoppedInterest(t, reg, "ses_main_guard", start.UnixMilli(), "/work/ses_main_guard", stoppedTestTopic)
			clk.Set(start.Add(InterestReapAllowance(StoppedInterestRetention)))
			reapWithHeartbeat(t, reg, heartbeat, InterestSweep{})
			clk.Set(clk.Now().Add(time.Millisecond))
			reapWithHeartbeat(t, reg, heartbeat, InterestSweep{Reaped: 1})
			requireNoInterest(t, kv, "ses_main_guard")
		})
	}
}

func TestALiveSessionsUnrefreshedRowIsNeverStopped(t *testing.T) {
	t.Parallel()
	start := time.Now().Truncate(time.Millisecond)
	clk := &manualClock{at: start}
	reg, _ := clockedRegistry(t, clk)
	upsertOrFail(t, reg, "ses_live_unchanged", stoppedTestTopic)
	calls := 0
	for elapsed := 5 * time.Minute; elapsed <= 31*24*time.Hour; elapsed += 5 * time.Minute {
		clk.Set(start.Add(elapsed))
		// The session heartbeats every 90 seconds from its registration at start; the pass reads
		// the latest of those heartbeats, never one later than the pass.
		heartbeat := start.Add(elapsed.Truncate(90 * time.Second)).UnixMilli()
		sweep, err := reg.Reap(func(string) (bool, error) { calls++; return true, nil }, func(string) int64 { return heartbeat }, InterestReapGrace)
		if err != nil || sweep != (InterestSweep{}) {
			t.Fatalf("Reap after %s = %+v, %v; want no change", elapsed, sweep, err)
		}
		if row, ok := reg.Cached("ses_live_unchanged"); !ok || row.Stopped || row.UpdatedAt != start.UnixMilli() {
			t.Fatalf("row after %s = %+v, %t; want unchanged live row", elapsed, row, ok)
		}
	}
	if calls != 0 {
		t.Fatalf("live called %d times for a session whose entry holds its current heartbeat; want 0", calls)
	}
}

func TestTheReaperCycleLineKeepsItsFields(t *testing.T) {
	t.Parallel()
	start := time.Now().Truncate(time.Millisecond)
	clk := &manualClock{at: start}
	timers := clocktest.New(start)
	logs := &logtest.Buffer{}
	conn, cleanup := connectNATS(t)
	t.Cleanup(cleanup)
	reg, err := Open(testwait.Context(t), conn, WithReplicas(1), WithClock(clk.Now), WithTimerClock(timers), WithLogger(slog.New(slog.NewJSONHandler(logs, nil))))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(reg.StopWatch)
	if err := reg.WaitForCacheReady(testwait.Context(t)); err != nil {
		t.Fatal(err)
	}
	upsertOrFail(t, reg, "ses_cycle_stops", stoppedTestTopic)
	upsertOrFail(t, reg, "ses_cycle_deletes", "notifications.agent.ses_cycle_deletes")
	kv := rawInterests(t, conn)
	const orphan = "=chunk.AAAAAAAAAAAAAAAAAAAAAAAAAA.0"
	if _, err := kv.Put(orphan, []byte("abandoned chunk")); err != nil {
		t.Fatal(err)
	}
	testwait.Eventually(t, "the orphan chunk to reach the copy", func() bool {
		reg.mu.RLock()
		defer reg.mu.RUnlock()
		return reg.chunks.Fenced() > 0
	})
	clk.Set(start.Add(InterestReapAllowance(InterestReapGrace) + kvchunk.Grace))
	ctx, cancel := context.WithCancel(testwait.Context(t))
	done := reg.StartReaper(ctx, func(string) (bool, error) { return false, nil }, interestLastWrite(reg), time.Minute, InterestReapGrace)
	t.Cleanup(func() { cancel(); testwait.Receive(t, "the reaper loop to end", done) })
	timers.AwaitArmedAt(t, "the first reaper tick", start.Add(time.Minute))
	timers.Advance(time.Minute)
	line := testwait.Next(t, "the completed reaper cycle", logs.Stream(), func(line string) bool {
		var row map[string]any
		return json.Unmarshal([]byte(line), &row) == nil && row["msg"] == "reaper cycle"
	})
	var fields map[string]any
	if err := json.Unmarshal([]byte(line), &fields); err != nil {
		t.Fatal(err)
	}
	for field, want := range map[string]float64{"reaped": 1, "stopped": 1, "chunks_collected": 1} {
		if fields[field] != want {
			t.Errorf("cycle's %s = %v; want %v: %s", field, fields[field], want, line)
		}
	}
	if elapsed, ok := fields["elapsed_ms"].(float64); !ok || elapsed < 0 {
		t.Errorf("cycle has no nonnegative elapsed_ms: %s", line)
	}
}
