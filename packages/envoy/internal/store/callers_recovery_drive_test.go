package store

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/kvchunk"
	"github.com/sjawhar/envoy/internal/kvchunk/kvchunktest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// orphanedInterestChunks writes the chunks of a record past one message under sessionID through
// reg's bucket handle and no manifest naming them, as a write that stopped between its chunks and
// its manifest leaves them, and returns their keys, sorted, once reg's chunk copy has taken each.
func orphanedInterestChunks(t *testing.T, reg *Registry, sessionID string) []string {
	t.Helper()
	record, err := json.Marshal(Interest{SessionID: sessionID, MachineID: "m1", Topics: kvchunktest.Topics("orphaned", 400), UpdatedAt: reg.now().UnixMilli()})
	if err != nil {
		t.Fatal(err)
	}
	written, err := kvchunk.Write(testwait.Context(t), reg.watcher.KV(), sessionID, record, nil, kvchunk.Layout{}, func(context.Context, bus.KeyValue, []byte) (uint64, error) {
		return 0, nil
	}, reg.now, reg.logger(), interestRecord, nil)
	if err != nil || !written.Layout.Chunked() {
		t.Fatalf("write the chunks of a record with no manifest: %+v, %v", written, err)
	}
	keys := slices.Sorted(slices.Values(written.Layout.Keys()))
	testwait.Until(t, "the registry's chunk copy to take every chunk the write left", func() ([]string, bool) {
		reg.mu.RLock()
		defer reg.mu.RUnlock()
		taken := reg.chunks.Unnamed(func(string) bool { return false }, reg.now().Add(time.Second))
		return taken, slices.Equal(taken, keys)
	})
	return keys
}

// A reaper pass whose delete of a chunk no interest record names lost its reply with its connection
// answers the loss in its ERROR line, naming no chunk collected, and returns; the loop's next tick,
// which everyInterval arms once a pass has returned, whatever the pass answered, runs the next
// pass, whose collection deletes every such chunk (StartReaper, collectInterestChunks). The hold
// withholds the reply to the first pass's first chunk delete, then cuts the connection and refuses
// every reconnect until that pass has returned. The registry's clock and its loops' ticks are one
// fake the row moves: past the chunks' grace, then to each tick.
//
// The control is StartReaper with no line for a collection that failed: the row fails at its read
// of that line.
func TestAnInterestChunkCollectionLostWithItsConnectionIsMadeAgainByTheReapersNextPass(t *testing.T) {
	t.Parallel()
	hold := testnats.StartReplyHold(t, kvchunktest.SmallPayloadURL(t))
	t.Cleanup(hold.Restore)
	conn := bustest.Fixture(bustest.HeldClient(t, hold.URL(), bus.WithReconnectWait(10*time.Millisecond)).Connection())
	fake := clocktest.New(registryClockStart)
	logs, logger := ownLogs()
	reg := openRegistry(t, conn, WithClock(fake.Now), WithTimerClock(fake), WithLogger(logger))
	orphans := orphanedInterestChunks(t, reg, "ses_orphaned_chunks")
	fake.Advance(kvchunk.Grace + time.Minute)

	ctx, stop := context.WithCancel(t.Context())
	const interval = time.Minute
	first := fake.Now().Add(interval)
	done := reg.StartReaper(ctx, func(string) (bool, error) { return false, nil }, interestLastWrite(reg), interval, InterestReapGrace)
	t.Cleanup(func() {
		stop()
		testwait.Receive(t, "the reaper loop's end after its context ended", done)
	})
	fake.AwaitArmedAt(t, "the reaper loop's first tick", first)
	held := hold.Hold("$KV." + bus.InterestBucket + "." + kvchunk.Prefix)
	fake.Advance(interval)
	testwait.Receive(t, "the hold to withhold the reply to the pass's first chunk delete", held.Withheld())
	hold.Cut()
	fake.AwaitArmedAt(t, "the reaper loop's tick after the pass whose chunk delete the drop lost, armed once that pass returned", first.Add(interval))
	if line := logLine(t, logs, "reaper could not collect the chunks no interest record names"); !strings.Contains(line, "level=ERROR") ||
		!strings.Contains(line, "chunks_collected=0") || !strings.Contains(line, bus.ErrRequestLostWithConnection.Error()) {
		t.Fatalf("the pass whose chunk delete the drop lost logged %s, want an ERROR naming no chunk collected and %q", line, bus.ErrRequestLostWithConnection)
	}

	hold.Restore()
	testwait.Until(t, "the registry's client to reconnect once the hold was restored", func() (string, bool) {
		return conn.Status().String(), conn.IsConnected()
	})
	waitFor(t, reg.watcher.Following)
	fake.Advance(interval)
	fake.AwaitArmedAt(t, "the reaper loop's tick after the next pass, armed once that pass returned", first.Add(2*interval))
	if left := kvchunktest.LiveChunkKeys(t, rawInterests(t, conn)); len(left) != 0 {
		t.Fatalf("after the next pass the bucket holds the chunks %v of %v, want none: the next pass collects what the lost one did not. The log is:\n%s", left, orphans, logs.String())
	}
}

// The role claim scan Open makes (scanRoleClaims) whose run lost its read of the role claim
// bucket's stream with the connection (kvwatch's drainScan, through roleRevisions) makes the run
// again once the connection is back, and Open restores the bucket's claims from that run: a run
// that ended while the connection was down, or that spanned its reconnect, is made again rather
// than failing the start. The proxy in front of the listener's client withholds the first read
// of the role claim bucket's stream the scan sends, its first run's, from the moment the scan
// takes the bucket's handle, then cuts the connection and refuses every reconnect until the run
// has ended. The scan's timers run on the case's fake (scanCase), moved past each poll of the
// connection the scan waits for.
//
// The control is scanRoleClaims failing the start with a run's own error whatever the connection
// did during it: Open returns the lost read's error after one run, and the row fails at its check
// of what Open returned.
func TestARoleClaimScanWhoseStreamReadLostItsConnectionRunsAgain(t *testing.T) {
	t.Parallel()
	server := startRoleScanServer(t, claimsOnly(8))
	proxy := testnats.StartProxy(t, server.uri)
	t.Cleanup(proxy.Restore)
	conn := connectForScan(t, proxy.URL())
	logs, logger := ownLogs()
	scan := newScanCase()
	scan.log = logger
	gates := make(chan *testnats.Withheld, 1)
	scan.open(t, conn, func(kv bus.KeyValue) bus.KeyValue {
		gates <- proxy.Withhold("$JS.API.STREAM.INFO.KV_"+bus.RoleClaimBucket, "")
		return kv
	})
	gate := testwait.Receive(t, "the scan to take the role claim bucket's handle", gates)
	scan.until(t, "the first run's read of the role claim bucket's stream", func() (string, bool) {
		select {
		case <-gate.Held():
			return "held", true
		default:
			return "not held", false
		}
	})
	before := conn.Stats().Reconnects
	proxy.Cut()
	gate.Release()
	scan.until(t, "the client to leave its connection once the proxy was cut", func() (string, bool) {
		return conn.Status().String(), !conn.IsConnected()
	})
	proxy.Restore()
	scan.awaitReconnected(t, conn, before)
	// The first run made no watch, so the pace never reads the scan as between runs
	// (scanPace.between), and the row moves the clock past each poll of the connection itself.
	deadline := scan.probe.pace.started().Add(roleClaimScanDeadline)
	testwait.Until(t, "Open to return, the clock moved past each poll of the connection the scan waits for", func() (string, bool) {
		if _, returned := scan.returned(); returned {
			return "Open returned", true
		}
		armed, moved := scan.clock.SetWhen(func(now time.Time, armed []time.Time) (time.Time, bool) {
			return scanPollDue(now, armed, deadline, time.Time{})
		})
		return scan.probe.pace.reading(armed, moved), false
	})
	result := scan.result(t)
	if result.err != nil {
		t.Fatalf("Open whose scan's first run lost its read of the stream failed after %d runs: %v", scan.probe.count(), result.err)
	}
	if runs := scan.probe.count(); runs != 2 {
		t.Fatalf("Open returned after %d runs of the scan; want 2: the one whose read was lost and the one after it", runs)
	}
	requireRevisions(t, result.registry.restoredRoleRevisions, server.revisions, "the bucket's")
	if line := logLine(t, logs, "the role claim scan runs again"); !strings.Contains(line, "role claim scan: read the bucket's stream state") ||
		!strings.Contains(line, bus.ErrRequestLostWithConnection.Error()) {
		t.Fatalf("the scan logged %s, want the first run's error naming its read of the stream and %q", line, bus.ErrRequestLostWithConnection)
	}
}
