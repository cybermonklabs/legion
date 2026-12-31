package store

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus/bustest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/kvchunk"
	"github.com/cybermonklabs/legion/packages/envoy/internal/kvchunk/kvchunktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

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
