//envoyboundary:allow import github.com/sjawhar/envoy/internal/kvwatch dispatch://INFRA-7179
package redeliver

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/eventline"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/kvwatch"
)

const pendingPrefix = "pending."

const (
	pendingLayout     = "20060102.15.04"
	pendingDayLayout  = "20060102"
	pendingHourLayout = "20060102.15"
)

func pendingKey(prefix string, at time.Time, guid string) string {
	return prefix + at.UTC().Format(pendingLayout) + "." + guid
}

func parsePendingKey(prefix, key string) (at time.Time, guid string, ok bool) {
	rest, found := strings.CutPrefix(key, prefix)
	if !found {
		return time.Time{}, "", false
	}
	tokens := strings.SplitN(rest, ".", 4)
	if len(tokens) != 4 || tokens[3] == "" {
		return time.Time{}, "", false
	}
	at, err := time.ParseInLocation(pendingLayout, strings.Join(tokens[:3], "."), time.UTC)
	if err != nil {
		return time.Time{}, "", false
	}
	return at, tokens[3], true
}

func (s *Sweeper) pendingPrefix() string { return s.key(pendingPrefix) }

// attention is when record r next needs a sweep: its claim's end while it is in flight; while it
// awaits the answer to its last request and no read has marked it unanswered, EventWait after that
// request, by when the listener has closed it on the redelivered event in all but the cases the
// read of GitHub's OK attempts is left for (Sweeper.EventWait), but no later than the deadline of
// the next request's deadline (retryDeadline), so the wait never costs such a
// delivery the last request decide left it room for; and otherwise its next request's time.
func (s *Sweeper) attention(r record) time.Time {
	switch {
	case r.InFlight:
		return r.claimEndsAt()
	case !r.Awaiting.IsZero() && !r.unanswered():
		at := r.Awaiting.Add(s.EventWait)
		if deadline, priority := retryDeadline(r.Delivery, firstDeliveredAt(r, time.Time{})); priority && deadline.Before(at) {
			at = deadline
		}
		return at
	}
	return r.NextAttemptAt
}

func (s *Sweeper) pendingFor(r record, guid string, now time.Time) string {
	if r.closed() {
		return ""
	}
	at := s.attention(r)
	if at.Before(now) {
		at = now
	}
	return pendingKey(s.pendingPrefix(), at, guid)
}

const maxPendingFilters = 60 + 23 + 2 + 1

func pendingFilters(prefix string, floor, ceiling time.Time) []string {
	from, to := minute(floor), minute(ceiling)
	if from.After(to) {
		from = to
	}
	filters := make([]string, 0, maxPendingFilters)
	end := to.Add(time.Minute)
	for !from.After(to) {
		switch {
		case from.Hour() == 0 && from.Minute() == 0 && !from.Add(24*time.Hour).After(end):
			filters = append(filters, prefix+from.Format(pendingDayLayout)+".>")
			from = from.Add(24 * time.Hour)
		case from.Minute() == 0 && !from.Add(time.Hour).After(end):
			filters = append(filters, prefix+from.Format(pendingHourLayout)+".>")
			from = from.Add(time.Hour)
		default:
			filters = append(filters, prefix+from.Format(pendingLayout)+".>")
			from = from.Add(time.Minute)
		}
	}
	return filters
}

func minute(at time.Time) time.Time { return at.UTC().Truncate(time.Minute) }

const strayMargin = cursorOverlap + time.Minute

func (s *Sweeper) scanIndex(filters []string) (keys []string, read int, err error) {
	scan, err := overReconnects(s.state, connectionLost, func() (kvwatch.KeyScan, error) {
		keys = nil
		return kvwatch.ScanFilteredKeys(s.state.KeyValue, filters, "webhook redelivery index", kvwatch.ScanIdleTimeout, s.Logger, func(entry kvwatch.Entry) error {
			keys = append(keys, entry.Key)
			return nil
		}, kvwatch.ScanMetaOnly())
	})
	if err != nil {
		return nil, 0, err
	}
	return keys, scan.Puts, nil
}

func (s *Sweeper) openDue(floor, now time.Time, dryRun bool) ([]openRecord, int, error) {
	prefix := s.pendingPrefix()
	keys, read, err := s.scanIndex(pendingFilters(prefix, floor, now))
	if err != nil {
		return nil, 0, fmt.Errorf("list the due redelivery index entries: %w", err)
	}
	var open []openRecord
	seen := map[string]bool{}
	repairable := now.Add(-strayMargin)
	for _, key := range keys {
		at, guid, ok := parsePendingKey(prefix, key)
		if !ok {
			continue
		}
		current, revision, err := s.readRecord(guid)
		if err != nil {
			return nil, read, err
		}
		if revision == 0 || !current.open() || (current.Pending != "" && current.Pending != key) {
			if !dryRun && at.Before(repairable) {
				s.dropPending(key)
			}
			continue
		}
		if seen[guid] {
			continue
		}
		seen[guid] = true
		open = append(open, openRecord{guid: guid, record: current, revision: revision, at: at})
	}
	return open, read, nil
}

const indexKey = "index"

type indexMarker struct {
	At time.Time `json:"at"`
}

func (s *Sweeper) readableEntries(open []openRecord, floor time.Time) (map[string]bool, error) {
	if !slices.ContainsFunc(open, func(stored openRecord) bool { return stored.record.Pending != "" }) {
		return nil, nil
	}
	prefix := s.pendingPrefix()
	keys, _, err := s.scanIndex([]string{prefix + ">"})
	if err != nil {
		return nil, fmt.Errorf("list the redelivery index entries: %w", err)
	}
	readable := make(map[string]bool, len(keys))
	for _, key := range keys {
		if at, _, ok := parsePendingKey(prefix, key); ok && !at.Before(minute(floor)) {
			readable[key] = true
		}
	}
	return readable, nil
}

func (s *Sweeper) backfillIndex(floor, now time.Time, dryRun, olderBuild bool) (bool, error) {
	if dryRun {
		return true, nil
	}
	if !olderBuild {
		fresh, err := s.indexFresh(now)
		if err != nil {
			return false, err
		}
		if fresh {
			return true, nil
		}
	}
	open, err := s.scanOpenRecords()
	if err != nil {
		return false, err
	}
	readable, err := s.readableEntries(open, floor)
	if err != nil {
		return false, err
	}
	s.unprocessable, s.unprocessableAt = 0, now
	indexed := true
	for _, stored := range open {
		if unprocessable(stored.record.Delivery) {
			s.unprocessable++
		}
		if readable[stored.record.Pending] {
			continue
		}
		stored.record.Pending = ""
		if stored.record.InFlight && now.Before(stored.record.claimEndsAt()) {
			if err := s.indexClaimEnd(stored.guid, stored.record, now); err != nil {
				s.Logger.Warn("webhook redelivery claim not back-filled into the index; the next sweep reads every record again",
					"guid", githubapp.ShownBody(stored.guid), "error", err)
				indexed = false
			}
			continue
		}
		next := stored.record
		if _, written, err := s.writeRecord(stored.guid, &next, stored.revision, now); !written {
			s.Logger.Warn("webhook redelivery record not back-filled into the index; the next sweep reads every record again",
				"guid", githubapp.ShownBody(stored.guid), "error", err)
			indexed = false
		}
	}
	if !indexed {
		return false, nil
	}
	marker, err := json.Marshal(indexMarker{At: now})
	if err == nil {
		_, err = s.state.Put(s.key(indexKey), marker)
	}
	if err != nil {
		s.Logger.Warn("webhook redelivery index not marked back-filled; the next sweep reads every record again", "error", bucketErr(err))
	}
	return true, nil
}

func (s *Sweeper) indexFresh(now time.Time) (bool, error) {
	entry, err := s.state.Get(s.key(indexKey))
	eventline.APIError("Sweeper.indexFresh", "DIRECT.GET", err)
	if errors.Is(err, nats.ErrKeyNotFound) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("read the redelivery index marker: %w", bucketErr(err))
	}
	var marker indexMarker
	if err := json.Unmarshal(entry.Value(), &marker); err != nil {
		return false, nil
	}
	return !marker.At.Before(now.Add(-Lookback)), nil
}

func (s *Sweeper) indexClaimEnd(guid string, current record, now time.Time) error {
	if current.Pending != "" {
		return nil
	}
	return s.putPending(guid, s.pendingFor(current, guid, now))
}

var errNotWritten = errors.New("webhook redelivery state not written")

func (s *Sweeper) writeRecord(guid string, next *record, revision uint64, now time.Time) (uint64, bool, error) {
	previous := next.Pending
	want := s.pendingFor(*next, guid, now)
	next.Pending = want
	if want != "" && want != previous {
		if err := s.putPending(guid, want); err != nil {
			return 0, false, err
		}
	}
	written, ok, err := s.putRecord(guid, *next, revision)
	if err != nil {
		s.Logger.Error("webhook redelivery record not written; the delivery is decided again by the next sweep",
			"guid", githubapp.ShownBody(guid), "error", err)
		return 0, false, fmt.Errorf("%w: record of %s: %w", errNotWritten, githubapp.ShownBody(guid), err)
	}
	if !ok {
		return 0, false, nil
	}
	if previous != "" && previous != want {
		s.dropPending(previous)
	}
	return written, true, nil
}

func (s *Sweeper) putPending(guid, key string) error {
	if _, err := s.state.Put(key, nil); err != nil {
		err = bucketErr(err)
		s.Logger.Error("webhook redelivery index entry not written; the delivery is decided again by the next sweep",
			"guid", githubapp.ShownBody(guid), "key", githubapp.ShownBody(key), "error", err)
		return fmt.Errorf("%w: index entry of %s: %w", errNotWritten, githubapp.ShownBody(guid), err)
	}
	return nil
}

func (s *Sweeper) dropPending(key string) {
	if err := s.state.Delete(key); err != nil {
		s.Logger.Warn("webhook redelivery index entry not deleted", "key", githubapp.ShownBody(key), "error", bucketErr(err))
	}
}
