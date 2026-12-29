//envoyboundary:allow import github.com/sjawhar/envoy/internal/bus dispatch://INFRA-7179
//envoyboundary:allow import github.com/sjawhar/envoy/internal/kvwatch dispatch://INFRA-7179
package redeliver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/kvwatch"
)

type record struct {
	Attempts         int                `json:"attempts"`
	Refusals         int                `json:"refusals"`
	LastAttemptAt    time.Time          `json:"last_attempt_at,omitzero"`
	NextAttemptAt    time.Time          `json:"next_attempt_at,omitzero"`
	FirstDeliveredAt time.Time          `json:"first_delivered_at,omitzero"`
	Delivered        bool               `json:"delivered,omitempty"`
	Expired          bool               `json:"expired,omitempty"`
	ExpiredReason    string             `json:"expired_reason,omitempty"`
	Delivery         githubapp.Delivery `json:"delivery"`
	Seen             int64              `json:"seen,omitempty"`
	Awaiting         time.Time          `json:"awaiting,omitzero"`
	Unanswered       time.Time          `json:"unanswered,omitzero"`
	InFlight         bool               `json:"in_flight,omitempty"`
	ClaimedAt        time.Time          `json:"claimed_at,omitzero"`
	Pending          string             `json:"pending,omitempty"`
	SettledBy        string             `json:"settled_by,omitempty"`
}

// settledByEvent is the settled_by of a record the listener closed as it accepted the redelivered
// event itself (Settle), where a sweep that read GitHub's OK attempt leaves settled_by out.
const settledByEvent = "event"

func claimDeadline() time.Duration { return 3 * githubapp.RequestTimeout }

func claimEndsAt(claimedAt time.Time) time.Time { return claimedAt.Add(claimDeadline()) }

func (r record) claimEndsAt() time.Time { return claimEndsAt(r.ClaimedAt) }

func (r record) closed() bool { return r.Delivered || r.Expired }

func (r record) decidedFrom(attempt int64) bool { return r.closed() || attempt <= r.Seen }

func (r record) open() bool { return !r.closed() && r.Delivery.GUID != "" }

func (r record) awaitingSince(now time.Time) time.Time {
	switch {
	case !r.open():
		return time.Time{}
	case r.InFlight:
		if now.Before(r.claimEndsAt()) {
			return time.Time{}
		}
		return later(r.Awaiting, r.ClaimedAt)
	case !r.Awaiting.IsZero():
		return r.Awaiting
	case r.Seen == 0 && r.Attempts+r.Refusals > 0:
		return r.LastAttemptAt
	}
	return time.Time{}
}

func (r record) unanswered() bool { return !r.Unanswered.IsZero() }

type cursorRecord struct {
	At           time.Time      `json:"at"`
	Indexed      bool           `json:"indexed"`
	Judged       *judgedAttempt `json:"judged,omitempty"`
	Measured     bool           `json:"measured,omitempty"`
	WidenedUntil time.Time      `json:"widened_until,omitzero"`
}

type judgedAttempt struct {
	ID          int64     `json:"id"`
	DeliveredAt time.Time `json:"delivered_at"`
}

func (s *Sweeper) key(base string) string {
	if s.Hook == "" {
		return base
	}
	return s.Hook + "." + base
}

func ValidHook(name string) error {
	if len(name) == 0 || len(name) > 64 || strings.IndexFunc(name, func(r rune) bool {
		return !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '_')
	}) >= 0 {
		return fmt.Errorf("a webhook redelivery hook is 1 to 64 letters, digits, '-' and '_'; got %q", githubapp.ShownBody(name))
	}
	if slices.Contains(appHookTokens, name) {
		return fmt.Errorf("a webhook redelivery hook cannot be %q, a first token of the App hook's own keys (%s)", name, strings.Join(appHookTokens, ", "))
	}
	return nil
}

var appHookTokens = []string{strings.TrimSuffix(recordPrefix, "."), strings.TrimSuffix(pendingPrefix, "."), cursorKey, indexKey, progressKey, "since", holdKey, answersKey, gateKey, leaseKey, callsKey}

type openRecord struct {
	guid     string
	record   record
	revision uint64
	at       time.Time
}

func (s *Sweeper) scanOpenRecords() ([]openRecord, error) {
	var open []openRecord
	var stops kvwatch.ScanStops
	prefix := s.key(recordPrefix)
	_, err := kvwatch.ScanExistingKeys(stops.Context(context.Background()), s.state, prefix+"*", "webhook redelivery records", kvwatch.ScanIdleTimeout, s.Logger, func(entry kvwatch.Entry) error {
		guid := strings.TrimPrefix(entry.Key, prefix)
		var current record
		if err := json.Unmarshal(entry.Value, &current); err != nil {
			return fmt.Errorf("decode the redelivery record of %s: %w", githubapp.ShownBody(guid), err)
		}
		if !current.open() {
			return nil
		}
		if current.Delivery.GUID != guid {
			return fmt.Errorf("the redelivery record of %s names delivery %q", githubapp.ShownBody(guid), githubapp.ShownBody(current.Delivery.GUID))
		}
		open = append(open, openRecord{guid: guid, record: current, revision: entry.Revision})
		return nil
	})
	stops.Wait()
	if err != nil {
		return nil, fmt.Errorf("list the redelivery records: %w", err)
	}
	return open, nil
}

func readState[T any](kv bus.KeyValue, key, what string) (T, uint64, error) {
	var value T
	entry, err := kv.Get(key)
	if errors.Is(err, nats.ErrKeyNotFound) {
		return value, 0, nil
	}
	if err != nil {
		return value, 0, fmt.Errorf("read the redelivery %s: %w", what, bucketErr(err))
	}
	if err := json.Unmarshal(entry.Value(), &value); err != nil {
		return value, 0, fmt.Errorf("decode the redelivery %s: %w", what, err)
	}
	return value, entry.Revision(), nil
}

func writeState(kv bus.KeyValue, key string, value any, revision uint64) (uint64, error) {
	data, err := json.Marshal(value)
	if err != nil {
		return 0, err
	}
	if revision == 0 {
		return kv.Create(key, data)
	}
	return kv.Update(key, data, revision)
}

func (s *Sweeper) openState(ctx context.Context) error {
	state, err := s.Open(ctx)
	if err != nil {
		return err
	}
	s.state = state
	return nil
}

func (s *Sweeper) readCursor() (cursorRecord, uint64, error) {
	return readState[cursorRecord](s.state, s.key(cursorKey), "cursor")
}

// keptState is what this Sweeper's sweeps wrote to the bucket and the bucket refused, as while NATS
// reconnects: the cursor, and the listing progress with the start of the sweep that wrote it. The
// next sweep of this Sweeper lists from each, whether or not the bucket takes it then, so a refused
// write never makes a sweep list again what an earlier one listed; it writes the cursor again before
// it lists, and the progress as it lists. A kept value is dropped once the bucket holds a later one,
// or a later cursor: a later sweep, of this process or another, has listed past it. It lives as long
// as the Sweeper, so another process, or this one after a restart, lists from what the bucket holds.
type keptState struct {
	mu       sync.Mutex
	cursor   *cursorRecord
	progress *keptProgress
}

type keptProgress struct {
	progress listingProgress
	at       time.Time
}

func (k *keptState) setCursor(cursor *cursorRecord) {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.cursor = cursor
}

func (k *keptState) setProgress(progress *keptProgress) {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.progress = progress
}

func (k *keptState) held() (*cursorRecord, *keptProgress) {
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.cursor, k.progress
}

// cursor reads the sweep's cursor, as readCursor does, and takes up a cursor this Sweeper kept when
// the bucket refused it (keptState) unless the bucket holds one as late: it merges the kept cursor
// with the bucket's (cursorRecord.merged), writes that again, and answers it whether or not the
// bucket takes it this time. durable is the cursor the bucket holds after that write, and revision
// its revision.
func (s *Sweeper) cursor() (use, durable cursorRecord, revision uint64, err error) {
	durable, revision, err = s.readCursor()
	if err != nil {
		return durable, durable, revision, err
	}
	kept, _ := s.kept.held()
	switch {
	case kept == nil:
		return durable, durable, revision, nil
	case revision != 0 && !kept.At.After(durable.At):
		s.kept.setCursor(nil)
		return durable, durable, revision, nil
	}
	use = kept.merged(durable)
	if written, ok := s.putCursor(use, revision); ok {
		return use, use, written, nil
	}
	return use, durable, revision, nil
}

// merged is the cursor c, which this Sweeper kept, written over durable, the cursor the bucket
// holds: each member the later of the two, so what another sweeper wrote meanwhile stands, as a
// widening a sweep cut short writes without moving at (widenCursor).
func (c cursorRecord) merged(durable cursorRecord) cursorRecord {
	c.At = later(c.At, durable.At)
	c.WidenedUntil = later(c.WidenedUntil, durable.WidenedUntil)
	if durable.Judged != nil && (c.Judged == nil || durable.Judged.ID > c.Judged.ID) {
		c.Judged = durable.Judged
	}
	c.Indexed = c.Indexed || durable.Indexed
	c.Measured = c.Measured || durable.Measured
	return c
}

func (s *Sweeper) writeCursor(at time.Time, judged *judgedAttempt, widenedUntil time.Time, revision uint64) {
	s.putCursor(cursorRecord{At: at, Indexed: true, Judged: judged, Measured: true, WidenedUntil: widenedUntil}, revision)
}

// putCursor writes cursor at revision and answers the new revision. A write the bucket refuses is
// kept for the next sweep (Sweeper.cursor); one that another sweeper's write overtook is dropped.
func (s *Sweeper) putCursor(cursor cursorRecord, revision uint64) (uint64, bool) {
	written, err := writeState(s.state, s.key(cursorKey), cursor, revision)
	switch {
	case err == nil:
		s.kept.setCursor(nil)
		return written, true
	case bus.IsCASConflict(err):
		s.kept.setCursor(nil)
	default:
		s.kept.setCursor(&cursor)
		s.Logger.Warn("webhook redelivery cursor not written; this process lists from it and writes it again at its next sweep", "error", bucketErr(err))
	}
	return 0, false
}

func (s *Sweeper) readRecord(guid string) (record, uint64, error) {
	return readState[record](s.state, s.recordKey(guid), "record of "+githubapp.ShownBody(guid))
}

func (s *Sweeper) recordKey(guid string) string { return s.key(recordPrefix + guid) }

func (s *Sweeper) putRecord(guid string, next record, revision uint64) (uint64, bool, error) {
	written, err := writeState(s.state, s.recordKey(guid), next, revision)
	switch {
	case err == nil:
		return written, true, nil
	case bus.IsCASConflict(err):
		return 0, false, nil
	default:
		return 0, false, bucketErr(err)
	}
}

func bucketErr(err error) error {
	return githubapp.ShownErr(err)
}
