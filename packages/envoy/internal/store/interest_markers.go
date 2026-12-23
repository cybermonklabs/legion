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

const interestMarkerPurgeAge = 10 * bus.RequestTimeout

type interestMarkerCollector struct {
	registry     *Registry
	interval     time.Duration
	log          *slog.Logger
	purgeAge     time.Duration
	purgeRefused bool
}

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
		(&interestMarkerCollector{registry: r, interval: interval, log: r.logger(), purgeAge: interestMarkerPurgeAge}).run(ctx, js)
	}()
	return done
}

func (c *interestMarkerCollector) run(ctx context.Context, js func() nats.JetStreamContext) {
	ticks := clock.NewTicker(c.registry.timerClock(), c.interval, true)
	defer ticks.Stop()
	<-ticks.C()
	for {
		ticks.Took()
		_, _ = c.pass(js(), nil)
		ticks.Next()
		select {
		case <-ctx.Done():
			return
		case <-ticks.C():
		}
		if ctx.Err() != nil {
			return
		}
	}
}

func (c *interestMarkerCollector) pass(js nats.JetStreamContext, afterScan func(*interestPass)) (uint64, error) {
	kv := c.registry.interests()
	var pass interestPass
	read1, err := kv.ReadStreamState(context.Background())
	if err != nil {
		c.refuse(slog.LevelWarn, "its first read of the bucket's stream failed", &pass, slog.String("error", err.Error()))
		return 0, fmt.Errorf("interest markers: read the bucket's stream: %w", err)
	}
	pass.read1 = &read1
	var stops kvwatch.ScanStops
	scan, err := kvwatch.ScanExistingKeysOn(stops.Context(context.Background()), kv, jetstream.AllKeys, "interest markers", kvwatch.ScanIdleTimeout, c.registry.timerClock(), c.log, func(entry kvwatch.Entry) error {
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
	switch {
	case pass.scan.Puts == 0:
		c.refuse(slog.LevelDebug, "the bucket holds no live key", &pass)
		return 0, nil
	case !pass.read2.Created.Equal(pass.read1.Created):
		c.refuse(slog.LevelWarn, "the bucket's stream was replaced between the two reads", &pass)
		return 0, nil
	case pass.read2.LastSeq < pass.read1.LastSeq || pass.read2.FirstSeq < pass.read1.FirstSeq:
		c.refuse(slog.LevelWarn, "the bucket's sequence space moved backward between the two reads", &pass)
		return 0, nil
	case pass.floor > pass.read2.LastSeq:
		c.refuse(slog.LevelWarn, "the floor is above the stream's last sequence", &pass)
		return 0, nil
	case pass.floor <= pass.read2.FirstSeq:
		c.refuse(slog.LevelDebug, "the bucket holds nothing below the floor", &pass)
		return 0, nil
	case pass.newest.Sub(pass.floorWritten) < c.purgeAge:
		c.refuse(slog.LevelDebug, "the oldest live key was written less than the purge age before the newest", &pass)
		return 0, nil
	}
	if err := js.PurgeStream(pass.read2.Name, &nats.StreamPurgeRequest{Sequence: pass.floor}); err != nil {
		if !c.purgeRefused {
			c.purgeRefused = true
			c.logPass(slog.LevelWarn, "interest marker collection could not purge the bucket", &pass,
				slog.String("error", err.Error()))
		}
		return 0, fmt.Errorf("interest markers: purge %s below %d: %w", pass.read2.Name, pass.floor, err)
	}
	c.purgeRefused = false
	purgedStream, err := kv.ReadStreamState(context.Background())
	if err != nil {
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

func (c *interestMarkerCollector) refuse(level slog.Level, reason string, pass *interestPass, extra ...slog.Attr) {
	c.logPass(level, "interest marker collection refused", pass, append([]slog.Attr{slog.String("reason", reason)}, extra...)...)
}

func (c *interestMarkerCollector) logPass(level slog.Level, msg string, pass *interestPass, extra ...slog.Attr) {
	attrs := []slog.Attr{slog.String("bucket", c.registry.interests().Bucket())}
	if pass.read1 != nil {
		attrs = append(attrs,
			slog.Uint64("read1_first_seq", pass.read1.FirstSeq),
			slog.Uint64("read1_last_seq", pass.read1.LastSeq),
			slog.Time("read1_created", pass.read1.Created),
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
		)
	}
	c.log.LogAttrs(context.Background(), level, msg, append(attrs, extra...)...)
}
