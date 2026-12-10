package store

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/kvwatch"
)

// interestMarkerPurgeAge is the youngest a delete marker may be when a pass purges it
// (markerCollector). A marker is what refuses a late interest write: every interest write
// is one Update at the revision its plan read (putInterestAt), and one planned over a key that
// held no entry at all writes at revision 0, which the bucket refuses while the key's newest
// message is a marker and takes once that marker is purged, storing again a row a delete after the
// plan removed. Its caller waits for that Update within its request's store budget, 3.5 s
// (sendRequestBudget, cmd/listener/api.go: the registration's plan and write, the role claim's
// and the unsubscribe's), and nats.go waits for it no longer than the MaxWait of the handle it
// goes out on, whatever the caller's context: 10 s (bus.RequestTimeout; the watcher's handle,
// kvwatch.go). That is the longest any interest write runs, and the only bound of one whose
// caller's context never ends (Upsert, SetRole). The purge age is ten times it, so a write sent
// late is refused by the marker for the whole time it can still land. The floor alone would
// purge a marker at the first pass after every live key had been written past it, however young
// the marker: a pass runs as each listener starts and every five minutes after.
const interestMarkerPurgeAge = 10 * bus.RequestTimeout

// markerCollector collects markers from one bucket with its own age and allowed purge forms. An
// interest pass scans the bucket's metadata and ages markers against the newest live write; every
// paragraph below is about the interest bucket and its pass (pass). A role pass consumes the
// reaper's completed scan, ages markers on fresh server time and may also purge by subject; it is
// described where it is implemented (collectRoleMarkers).
//
// Every delete path leaves a marker: a reaper delete, an unsubscribe-all, the admin delete. A stop
// leaves none. The bucket has no MaxAge and keeps one message per subject, so a marker stays until
// something removes it, and every listener restart streams all of them before its cache is ready,
// delivering nothing meanwhile.
//
// The floor is the lowest revision the pass's own MetaOnly scan of the bucket delivered as a PUT,
// and the purge removes every message below it. That floor is safe because it comes from the stream
// rather than from the cache:
//
//   - it is a sequence that scan saw in that stream, and every live key's latest message is either
//     that PUT or a later write with a higher sequence, so nothing below the floor belongs to a live
//     key (the bucket keeps one message per subject);
//   - no value is decoded and no key is parsed on the way, so a live key this build cannot decode --
//     which the cache evicts (interestCache.Apply) while its message stays in the stream -- is
//     protected exactly like any other, and a cache short of the bucket cannot raise the floor;
//   - a put or a delete after the scan is given a higher sequence than anything the scan saw, so it
//     lands above the floor and survives;
//   - every message below the floor was stored before the floor's own write, so a pass that purges
//     only once that write is interestMarkerPurgeAge older than the newest write its scan saw, on
//     the server's clock, which stamped both, purges no marker younger than that age.
//
// A pass reads the stream (read 1), scans the bucket, reads the stream again (read 2), and purges
// only when the scan reached the end of the bucket, it saw at least one live key, read 2 is the
// stream read 1 read, that stream's sequence space only moved forward between the two reads, the
// floor sits inside it (FirstSeq < floor <= LastSeq), and the floor's write is at least the purge
// age older than the newest live write. The newest live write stands for the server's clock now
// and is never later than it, so a bucket written seldom keeps its markers longer, never shorter.
//
// The creation time bounds the stream's identity and the sequences bound its space, and neither
// alone bounds both. A bucket deleted and created again is a new stream with a new creation time,
// and it does not always lower a sequence: when the original's first sequence was still 1 (a young
// bucket), a replacement written as far as the original moves neither. A JetStream restore keeps
// the snapshot's creation time, so only a sequence space that moved backward shows it. A creation
// time can also move with no replacement -- nats-server 2.10 re-stamps it after an in-place config
// update and a restart -- which refuses that one pass; a refusal costs
// only the next five minutes, so the gate errs that way. A floor above LastSeq is the one value
// that makes the server's unfiltered purge compact the whole stream.
//
// One window cannot be guarded: STREAM.PURGE at 2.10 takes no expected-stream precondition (its
// request carries a subject, a sequence and a keep count, and nothing else), so a bucket deleted and
// created again between read 2 and the purge cannot be refused. That window is one round trip,
// which is why read 2 is taken immediately before the purge and every value the decision used is
// logged.
//
// The purge is idempotent -- a repeat purges 0 -- so every listener runs this on its own cadence
// with no lock and no leader.
type markerCollector struct {
	bucket   func() bus.KeyValue
	name     string
	forms    markerPurgeForms
	interval time.Duration
	log      *slog.Logger
	// clock is the registry's timer clock (Registry.timerClock): the interest pass's ticks and its
	// scan's idle bound, and the bound of each role purge request, run on it.
	clock clock.Clock
	// purgeAge is the bucket's youngest permitted marker age. Interest passes use their
	// newest-live-write proxy; role passes use STREAM.INFO's fresh server timestamp.
	purgeAge time.Duration
	// purgeRefused reports a failed or unanswered purge once while the collector serves.
	// The interest pass retains its existing reset after a successful purge.
	purgeRefused bool
	// batch is owned by the reaper loop. It closes after the asynchronous role batch's final
	// report and cleanup, so the next pass never overlaps it and shutdown waits before NATS drains.
	batch <-chan struct{}
}

// interestPass is what one pass has read so far: read 1 and read 2 (bus.KeyValue.ReadStreamState,
// the STREAM.INFO the listener already sends on this bucket before every watcher and on every
// health check, so a pass adds no new capability by reading it), the floor its scan computed with
// the time the server stored the floor's write and the newest live write it saw, and what that
// scan saw once it completed. A read or scan the pass has not taken is nil. Only the package's own
// tests reach it, through pass's hook, to stand in for what a concurrent writer or a replaced
// stream does at exactly that moment.
type interestPass struct {
	read1        *bus.StreamState
	floor        uint64
	floorWritten time.Time
	newest       time.Time
	scan         *kvwatch.KeyScan
	read2        *bus.StreamState
}

// StartInterestMarkerCollector runs a collection pass now and then every interval, on the JetStream
// context js answers at each pass: a replaced NATS connection reassigns it, so a cached one would
// send the purge on a connection the scan did not read. The listener starts it after the interest
// cache's first warm-up, so the first pass -- the one that streams every marker in the bucket -- is
// off the readiness path. It runs until ctx ends, and the channel it returns is closed once it has
// returned: a pass in flight when ctx ends finishes first, and a pass goes on past its scan only
// once that scan's Stop has returned (kvwatch.ScanStops), since its scan's watcher is a consumer
// nats.go creates and deletes, and the listener's shutdown waits for it before it drains NATS. Its
// ticks and its scan's idle bound run on the registry's timer clock (WithTimerClock): clock.Real()
// unless a test hands it a clocktest fake.
func (r *Registry) StartInterestMarkerCollector(ctx context.Context, js func() nats.JetStreamContext, interval time.Duration) <-chan struct{} {
	done := make(chan struct{})
	go func() {
		defer close(done)
		(&markerCollector{bucket: r.interests, name: "interest", forms: markerPurgeForms{floor: true},
			interval: interval, log: r.logger(), clock: r.timerClock(), purgeAge: interestMarkerPurgeAge}).run(ctx, js)
	}()
	return done
}

// run runs the passes, the first at once and each after it at the next tick of the interval. The
// tick after a pass is armed only once that pass has returned (clock.Ticker), so a test that sees it
// armed on its fake knows the pass is done.
func (c *markerCollector) run(ctx context.Context, js func() nats.JetStreamContext) {
	ticks := clock.NewTicker(c.clock, c.interval, true)
	defer ticks.Stop()
	// The first tick is the start's, on C at once, so the first pass runs whether or not ctx has
	// already ended.
	<-ticks.C()
	for {
		ticks.Took()
		// Every pass logs how it ended, with every stream value it read, except a purge the server
		// keeps refusing, which says so once per process. A failed pass changes nothing, and the
		// next tick reads the bucket again.
		_, _ = c.pass(js(), nil)
		ticks.Next()
		select {
		case <-ctx.Done():
			return
		case <-ticks.C():
		}
		// A tick and the end can both be ready, and select picks either.
		if ctx.Err() != nil {
			return
		}
	}
}

// pass runs one collection pass and returns how many messages its purge removed. afterScan is a
// hook the package's own tests set, which runs between the scan and read 2. The pass owns its
// scan's Stop, the delete of the consumer nats.go made for the scan's watch, and waits for it right
// after the scan, before it reads the scan's error or read 2 (kvwatch.ScanStops). The scan's
// context never ends, so nats.go cannot unsubscribe the watch before that Stop.
func (c *markerCollector) pass(js nats.JetStreamContext, afterScan func(*interestPass)) (uint64, error) {
	kv := c.bucket()
	var pass interestPass
	read1, err := kv.ReadStreamState(context.Background())
	if err != nil {
		c.refuse(slog.LevelWarn, "its first read of the bucket's stream failed", &pass, slog.String("error", err.Error()))
		return 0, fmt.Errorf("interest markers: read the bucket's stream: %w", err)
	}
	pass.read1 = &read1
	var stops kvwatch.ScanStops
	scan, err := kvwatch.ScanExistingKeysOn(stops.Context(context.Background()), kv, jetstream.AllKeys, "interest markers", kvwatch.ScanIdleTimeout, c.clock, c.log, func(entry kvwatch.Entry) error {
		if pass.floor == 0 || entry.Revision < pass.floor {
			pass.floor, pass.floorWritten = entry.Revision, entry.Created
		}
		if entry.Created.After(pass.newest) {
			pass.newest = entry.Created
		}
		return nil
	}, kvwatch.ScanMetaOnly())
	stops.Wait()
	if err != nil {
		// A scan short of the bucket is not a reading of it: the keys it never delivered are still
		// there, and the lowest revision among those it did is no floor.
		c.refuse(slog.LevelWarn, "its scan of the bucket did not complete", &pass, slog.String("error", err.Error()))
		return 0, nil
	}
	pass.scan = &scan
	if afterScan != nil {
		afterScan(&pass)
	}
	read2, err := kv.ReadStreamState(context.Background())
	if err != nil {
		c.refuse(slog.LevelWarn, "its second read of the bucket's stream failed", &pass, slog.String("error", err.Error()))
		return 0, fmt.Errorf("interest markers: read the bucket's stream again: %w", err)
	}
	pass.read2 = &read2
	streamChange := markerStreamCheck(*pass.read1, *pass.read1, read2)
	switch {
	case pass.scan.Puts == 0:
		// A bucket with no live key is never collected, on purpose: a fleet-wide outage leaves
		// every marker where it is, which is safe, and a later reader must not "fix" it.
		c.refuse(slog.LevelDebug, "the bucket holds no live key", &pass)
		return 0, nil
	case streamChange == markerStreamReplaced:
		c.refuse(slog.LevelWarn, "the bucket's stream was replaced between the two reads", &pass)
		return 0, nil
	case streamChange == markerStreamBackward:
		c.refuse(slog.LevelWarn, "the bucket's sequence space moved backward between the two reads", &pass)
		return 0, nil
	case pass.floor > pass.read2.LastSeq:
		c.refuse(slog.LevelWarn, "the floor is above the stream's last sequence", &pass)
		return 0, nil
	case pass.floor <= pass.read2.FirstSeq:
		c.refuse(slog.LevelDebug, "the bucket holds nothing below the floor", &pass)
		return 0, nil
	case pass.newest.Sub(pass.floorWritten) < c.purgeAge:
		// Every marker below the floor may be as young as the floor's own write, and one younger
		// than the purge age may still be what refuses a late write (interestMarkerPurgeAge).
		c.refuse(slog.LevelDebug, "the oldest live key was written less than the purge age before the newest", &pass)
		return 0, nil
	}
	if err := js.PurgeStream(pass.read2.Name, &nats.StreamPurgeRequest{Sequence: pass.floor}); err != nil {
		// A purge the server refuses -- a NATS user without STREAM.PURGE on this stream -- leaves
		// every marker where it was and the listener serving. It says so once rather than every
		// five minutes, since the grant does not change on its own. js is the client's own
		// context (bus.Client.JS), so a purge sent while nats.go reconnects is already named
		// bus.ErrReconnecting.
		if !c.purgeRefused {
			c.purgeRefused = true
			c.logPass(slog.LevelWarn, "interest marker collection could not purge the bucket", &pass,
				slog.String("error", err.Error()))
		}
		return 0, fmt.Errorf("interest markers: purge %s below %d: %w", pass.read2.Name, pass.floor, err)
	}
	c.purgeRefused = false
	// nats.go's PurgeStream discards the count the server answers with, so purged is the drop in
	// the stream's message count between read 2 and a read after the purge. It is approximate both
	// ways: a put landing in between under-reports it, and a peer listener's purge landing in
	// between is counted as this pass's too, so a sum of purged across the fleet overstates what
	// was removed.
	purgedStream, err := kv.ReadStreamState(context.Background())
	if err != nil {
		// The purge is done; only its count is unknown.
		c.logPass(slog.LevelWarn, "interest markers collected", &pass,
			slog.String("error", fmt.Sprintf("read the purged stream: %v", err)))
		return 0, fmt.Errorf("interest markers: read the purged stream: %w", err)
	}
	var purged uint64
	if pass.read2.Msgs > purgedStream.Msgs {
		purged = pass.read2.Msgs - purgedStream.Msgs
	}
	c.logPass(slog.LevelInfo, "interest markers collected", &pass,
		slog.Uint64("purged", purged),
		slog.Uint64("purged_first_seq", purgedStream.FirstSeq),
		slog.Uint64("purged_msgs", purgedStream.Msgs),
	)
	return purged, nil
}

// refuse logs one pass that purged nothing, and why. A normal refusal (no live key, nothing below
// the floor, a floor written less than the purge age before the newest live write) is DEBUG.
// Everything else is WARN: a read of the stream that failed, a scan that did not complete, a
// replaced stream, a sequence space that moved backward, and a floor above the stream's last
// sequence.
func (c *markerCollector) refuse(level slog.Level, reason string, pass *interestPass, extra ...slog.Attr) {
	c.logPass(level, "interest marker collection refused", pass, append([]slog.Attr{slog.String("reason", reason)}, extra...)...)
}

// logPass writes one line about a pass with every stream value it had read by then, so an
// unexpected purge or refusal is diagnosable from the line alone. A read or scan the pass never
// took is absent from the line rather than zero.
func (c *markerCollector) logPass(level slog.Level, msg string, pass *interestPass, extra ...slog.Attr) {
	attrs := []slog.Attr{slog.String("bucket", c.bucket().Bucket())}
	if pass.read1 != nil {
		attrs = append(attrs,
			slog.Uint64("read1_first_seq", pass.read1.FirstSeq),
			slog.Uint64("read1_last_seq", pass.read1.LastSeq),
			slog.Time("read1_created", pass.read1.Created),
			slog.String("read1_raft_group", pass.read1.RaftGroup),
		)
	}
	if pass.scan != nil {
		attrs = append(attrs,
			slog.Uint64("floor", pass.floor),
			slog.Time("floor_written", pass.floorWritten),
			slog.Time("newest_written", pass.newest),
			slog.Duration("purge_age", c.purgeAge),
			slog.Int("live", pass.scan.Puts),
			slog.Int("delete_markers", pass.scan.Markers),
		)
	}
	if pass.read2 != nil {
		attrs = append(attrs,
			slog.Uint64("read2_first_seq", pass.read2.FirstSeq),
			slog.Uint64("read2_last_seq", pass.read2.LastSeq),
			slog.Time("read2_created", pass.read2.Created),
			slog.String("read2_raft_group", pass.read2.RaftGroup),
		)
	}
	c.log.LogAttrs(context.Background(), level, msg, append(attrs, extra...)...)
}
