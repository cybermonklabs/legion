package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock"
)

// roleMarkerCollector consumes the role reaper's completed scan; it adds no read of the bucket.
type roleMarkerCollector struct {
	log *slog.Logger
	// clock bounds each purge request; the reaper context can end it sooner.
	clock    clock.Clock
	purgeAge time.Duration
	// purgeRefused keeps a missing grant from adding a WARN on every later batch.
	purgeRefused bool
	batch        <-chan struct{}
}

// roleMarkerReport counts acknowledged coverage, not additional stream reads: another listener
// may already have removed a marker or a later claim may have replaced it. Neither form
// removes that later claim, and neither changes the cache or its fences.
type roleMarkerReport struct {
	found, floorPurged, subjectPurged, young, live int
	floor                                          uint64
	deciding                                       string
	reason                                         string
}

// startRoleBatch transfers this completed reaper scan to at most one background batch. The
// loop alone owns batch; the batch alone owns purgeRefused. Closing batch publishes its final
// log and cleanup before either a replacement batch or listener shutdown can proceed.
func (c *roleMarkerCollector) startRoleBatch(ctx context.Context, kv bus.KeyValue, read1 bus.StreamState, records roleRecords) {
	if c.batch != nil {
		select {
		case <-c.batch:
		default:
			c.log.Info("role marker collection skipped", slog.String("reason", "the preceding batch is still running"))
			return
		}
	}
	if ctx.Err() != nil {
		return
	}
	done := make(chan struct{})
	c.batch = done
	go func() {
		defer close(done)
		_, _ = c.collectRoleMarkers(ctx, kv, read1, records)
	}()
}

func (c *roleMarkerCollector) waitForBatch() {
	if c.batch != nil {
		<-c.batch
	}
}

type markerStreamChange uint8

const (
	markerStreamSame markerStreamChange = iota
	markerStreamReplaced
	markerStreamBackward
)

func (change markerStreamChange) String() string {
	switch change {
	case markerStreamReplaced:
		return "the stream identity changed"
	case markerStreamBackward:
		return "the stream sequence space moved backward"
	default:
		return ""
	}
}

// markerStreamCheck is shared by both bucket forms. Native identity always refers to read 1;
// sequence monotonicity refers to the immediately preceding read, including a skipped floor.
// A successful check cannot fence the one request sent next: STREAM.PURGE has no expected-stream
// precondition. Repeating it before every request keeps that residual to one request, not a batch.
func markerStreamCheck(read1, previous, current bus.StreamState) markerStreamChange {
	if !current.SameIdentity(read1) {
		return markerStreamReplaced
	}
	if current.FirstSeq < previous.FirstSeq || current.LastSeq < previous.LastSeq {
		return markerStreamBackward
	}
	return markerStreamSame
}

// collectRoleMarkers uses only the reaper's completed scan and fresh stream infos. Each purge is
// the production request on the scan's connection (purgeRoleMarkers).
func (c *roleMarkerCollector) collectRoleMarkers(ctx context.Context, kv bus.KeyValue, read1 bus.StreamState, records roleRecords) (report roleMarkerReport, err error) {
	report = roleMarkerReport{found: len(records.markers), live: len(records.claims), floor: records.prefix + 1, deciding: "scan prefix plus one"}
	for _, claim := range records.claims {
		if claim.Claim.Revision < report.floor {
			report.floor, report.deciding = claim.Claim.Revision, "live claim"
		}
	}
	for _, marker := range records.markers {
		if read1.TimeStamp.IsZero() || marker.created.IsZero() || read1.TimeStamp.Sub(marker.created) < c.purgeAge {
			report.young++
			if marker.revision < report.floor {
				report.floor, report.deciding = marker.revision, "young marker"
			}
		}
	}
	defer func() {
		level := slog.LevelInfo
		if report.reason != "" && err == nil && ctx.Err() == nil {
			level = slog.LevelWarn
		}
		c.log.LogAttrs(context.Background(), level, "role markers collected",
			slog.String("bucket", kv.Bucket()), slog.Int("found", report.found),
			slog.Int("purged_floor", report.floorPurged), slog.Int("purged_subject", report.subjectPurged),
			slog.Int("young_kept", report.young), slog.Int("live", report.live),
			slog.Uint64("floor", report.floor), slog.String("floor_deciding", report.deciding),
			slog.String("reason", report.reason),
			slog.Any("error", err),
			slog.Time("read1_server_time", read1.TimeStamp), slog.Duration("purge_age", c.purgeAge))
	}()
	if read1.TimeStamp.IsZero() {
		report.reason = "the first stream read has no server timestamp"
		return report, nil
	}
	previous := read1
	check := func() (bus.StreamState, bool) {
		if ctx.Err() != nil {
			report.reason = "the reaper context ended"
			return bus.StreamState{}, false
		}
		current, readErr := kv.ReadStreamState(ctx)
		if readErr != nil {
			report.reason = fmt.Sprintf("the stream check failed: %v", readErr)
			return bus.StreamState{}, false
		}
		if change := markerStreamCheck(read1, previous, current); change != markerStreamSame {
			report.reason = change.String()
			return bus.StreamState{}, false
		}
		previous = current
		if ctx.Err() != nil {
			report.reason = "the reaper context ended"
			return bus.StreamState{}, false
		}
		return current, true
	}
	// Only an acknowledged floor supplies coverage. A skipped floor leaves old markers eligible
	// unless the fresh stream read proves their revisions already gone.
	var covered uint64
	if read1.MaxMsgsPerSubject == 1 && report.floor > read1.FirstSeq {
		current, ok := check()
		if !ok {
			return report, nil
		}
		if current.MaxMsgsPerSubject != 1 {
			report.reason = "the per-subject limit changed before the floor purge"
			return report, nil
		}
		if report.floor > current.FirstSeq {
			// Recheck every covered marker on this request's server time, not read 1's.
			// A live claim only caps the floor; its write age is never a purge gate.
			floorMarkers := 0
			floorAgeProved := !current.TimeStamp.IsZero()
			for _, marker := range records.markers {
				if marker.revision >= report.floor {
					continue
				}
				if marker.created.IsZero() || current.TimeStamp.Sub(marker.created) < c.purgeAge {
					floorAgeProved = false
					break
				}
				floorMarkers++
			}
			if !floorAgeProved {
				report.reason = "the fresh server time does not prove the floor markers' purge age"
				return report, nil
			}
			if err = c.purgeRoleMarkers(ctx, kv, &nats.StreamPurgeRequest{Sequence: report.floor}); err != nil {
				report.reason = "the floor purge failed or was not answered"
				return report, err
			}
			covered = report.floor
			report.floorPurged = floorMarkers
		}
	}
	for _, marker := range records.markers {
		if marker.revision < covered || marker.revision < previous.FirstSeq || marker.created.IsZero() || read1.TimeStamp.Sub(marker.created) < c.purgeAge {
			continue
		}
		current, ok := check()
		if !ok {
			return report, nil
		}
		if marker.revision < current.FirstSeq {
			continue
		}
		if current.TimeStamp.IsZero() || current.TimeStamp.Sub(marker.created) < c.purgeAge {
			report.reason = "the fresh server time does not prove the marker's purge age"
			return report, nil
		}
		if err = c.purgeRoleMarkers(ctx, kv, &nats.StreamPurgeRequest{Subject: "$KV." + kv.Bucket() + "." + marker.key, Sequence: marker.revision + 1}); err != nil {
			report.reason = "the subject purge failed or was not answered"
			return report, err
		}
		report.subjectPurged++
	}
	return report, nil
}

// purgeRoleMarkers sends one request on the scan's connection, with no lookup: the caller's
// immediately preceding STREAM.INFO is its only check. The request waits on a child of the
// reaper's context whose bound runs on the collector's clock. Either end cancels an unanswered
// request.
func (c *roleMarkerCollector) purgeRoleMarkers(ctx context.Context, kv bus.KeyValue, request *nats.StreamPurgeRequest) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	bounded, cancel := clock.WithShownTimeout(c.clock, ctx, bus.RequestTimeout)
	defer cancel()
	if err := requestMarkerPurge(bounded, kv, request); err != nil {
		if !c.purgeRefused && ctx.Err() == nil {
			c.purgeRefused = true
			c.log.Warn("role marker collection could not purge the bucket", slog.String("error", err.Error()))
		}
		return fmt.Errorf("role markers: purge %s: %w", kv.Bucket(), err)
	}
	return nil
}

// requestMarkerPurge sends the JetStream purge API request directly because nats.go's
// PurgeStream does not use the context on its JetStream handle. A publish permission violation
// is asynchronous, not an API answer: only a new violation naming this request's subject
// distinguishes a refused publish from a request that drew no answer.
func requestMarkerPurge(ctx context.Context, kv bus.KeyValue, request *nats.StreamPurgeRequest) error {
	body, err := json.Marshal(request)
	if err != nil {
		return err
	}
	conn := kv.Conn()
	subject := "$JS.API.STREAM.PURGE.KV_" + kv.Bucket()
	before := conn.LastError()
	message, err := conn.RequestWithContext(ctx, subject, body)
	if err != nil {
		refusal := conn.LastError()
		if errors.Is(refusal, nats.ErrPermissionViolation) && refusal != before {
			if refused, ok := bus.RefusedPublishSubject(refusal); ok && refused == subject {
				return errors.Join(err, refusal)
			}
		}
		return bus.Reconnecting(err)
	}
	var response struct {
		Error *nats.APIError `json:"error"`
	}
	if err := json.Unmarshal(message.Data, &response); err != nil {
		return fmt.Errorf("decode the purge answer: %w", err)
	}
	if response.Error != nil {
		return response.Error
	}
	return nil
}
