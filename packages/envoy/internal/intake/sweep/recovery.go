package sweep

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/kvwatch"
)

// recoverIndex implements the bucket's legacy back-fill protocol without importing its writer.
// A new sweeper scans even a fresh marker: a previous build may have left an incomplete pass.
// Subsequently the existing maximum retry wait plus three intervals bounds recovery of writes
// from an older, unindexed writer. This bounds KV recovery only, never GitHub discovery.
// The scan keeps only open records that name no index entry, the ones it repairs. A record that
// does not decode, or whose delivery names another GUID, is logged and left out: the rest are
// repaired, but recovery answers incomplete, writes no marker, and the cursor stays.
func (s *Sweeper) recoverIndex(ctx context.Context, listed map[string][]delivery, now time.Time, olderBuild bool) (bool, error) {
	if s.recovered && !olderBuild {
		fresh, err := s.indexFresh(now)
		if err != nil {
			return false, err
		}
		if fresh {
			return true, ctx.Err()
		}
	}
	var unindexed []openRecord
	corrupt := false
	var stops kvwatch.ScanStops
	_, err := kvwatch.ScanExistingKeys(stops.Context(ctx), s.config.Records, recordPrefix+"*", "intake sweep recovery", kvwatch.ScanIdleTimeout, s.logger, func(entry kvwatch.Entry) error {
		guid := strings.TrimPrefix(entry.Key, recordPrefix)
		if len(guid) > guidLimit {
			s.logger.Error("intake sweep skipped a recovery key whose GUID exceeds its byte limit", "key", shown(entry.Key), "guid", shown(guid))
			return nil
		}
		if _, seen := listed[guid]; seen {
			return nil
		}
		var current record
		if err := json.Unmarshal(entry.Value, &current); err != nil {
			s.logger.Error("intake sweep left out a delivery whose record does not read; the pass stays incomplete", "guid", shown(guid), "error", err.Error())
			corrupt = true
			return ctx.Err()
		}
		if !current.open() {
			return ctx.Err()
		}
		if current.Delivery.GUID != guid {
			s.logger.Error("intake sweep left out a delivery whose record names another GUID; the pass stays incomplete", "guid", shown(guid), "delivery_guid", shown(current.Delivery.GUID))
			corrupt = true
			return ctx.Err()
		}
		if current.Pending == "" {
			unindexed = append(unindexed, openRecord{guid: guid, record: current, revision: entry.Revision})
		}
		return ctx.Err()
	})
	stops.Wait()
	if err != nil {
		return false, fmt.Errorf("intake sweep: complete GUID-index recovery: %w", err)
	}
	complete := !corrupt
	for _, stored := range unindexed {
		if err := ctx.Err(); err != nil {
			return false, err
		}
		if stored.record.InFlight && now.Before(stored.record.ClaimedAt.Add(claimDeadline)) {
			// Never take the live claimant's revision from its outcome write.
			err = s.putPending(stored.guid, pendingFor(stored.record, stored.guid, now))
		} else {
			next := stored.record
			_, _, err = s.writeRecord(ctx, stored.guid, &next, stored.revision, now)
		}
		if err != nil {
			if !errors.Is(err, errNotWritten) {
				return false, err
			}
			complete = false
		}
	}
	if !complete {
		return false, nil
	}
	if err := ctx.Err(); err != nil {
		return false, err
	}
	marker, err := json.Marshal(indexMarker{At: now})
	if err == nil {
		_, err = s.config.Records.PutWithin(ctx, indexKey, marker)
	}
	if err != nil {
		s.logger.Warn("intake sweep recovery marker not written; the pass stays incomplete", "error", err.Error())
		return false, nil
	}
	s.recovered = true
	return true, ctx.Err()
}

func (s *Sweeper) indexFresh(now time.Time) (bool, error) {
	entry, err := s.config.Records.Get(indexKey)
	if errors.Is(err, nats.ErrKeyNotFound) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("intake sweep: read the index recovery marker: %w", err)
	}
	var marker indexMarker
	if json.Unmarshal(entry.Value(), &marker) != nil {
		return false, nil
	}
	return !marker.At.Before(now.Add(-(maxBackoff + 3*Interval))), nil
}
