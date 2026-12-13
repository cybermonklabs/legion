package sweep

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/kvwatch"
)

// The key families of envoy_webhook_redelivery the sweep reads and writes, and the layout of an
// index entry's minute, Dispatch's sweep's (internal/dispatch/redeliver, state.go and index.go).
// The stopped marker, stopped, is of none of them.
const (
	recordPrefix      = "guid."
	pendingPrefix     = "pending."
	cursorKey         = "cursor"
	indexKey          = "index"
	pendingLayout     = "20060102.15.04"
	pendingDayLayout  = "20060102"
	pendingHourLayout = "20060102.15"
	// guidLimit bounds the GUID in each record and index key.
	guidLimit = 36
)

// delivery is one attempt GitHub recorded for the App's webhook, as GET /app/hook/deliveries
// lists it and a record keeps it. Action is empty for an event that carries none (GitHub serves
// null).
type delivery struct {
	ID           int64     `json:"id"`
	GUID         string    `json:"guid"`
	DeliveredAt  time.Time `json:"delivered_at"`
	Redelivery   bool      `json:"redelivery"`
	Status       string    `json:"status"`
	StatusCode   int       `json:"status_code"`
	Event        string    `json:"event"`
	Action       string    `json:"action"`
	RepositoryID int64     `json:"repository_id"`
}

// record is a delivery's record, guid.<GUID>, member for member as Dispatch's sweep writes it.
// Attempts and Refusals count the requests GitHub took and refused; NextAttemptAt is when the next
// is due; FirstDeliveredAt is the oldest failed attempt seen, which the keep runs from; Delivered
// and Expired close it; Delivery is the attempt the last request named; InFlight and ClaimedAt are
// a claim of Dispatch's sweep; Pending is the index entry the record's last writer wrote.
type record struct {
	Attempts         int       `json:"attempts"`
	Refusals         int       `json:"refusals"`
	LastAttemptAt    time.Time `json:"last_attempt_at,omitzero"`
	NextAttemptAt    time.Time `json:"next_attempt_at,omitzero"`
	FirstDeliveredAt time.Time `json:"first_delivered_at,omitzero"`
	Delivered        bool      `json:"delivered,omitempty"`
	Expired          bool      `json:"expired,omitempty"`
	ExpiredReason    string    `json:"expired_reason,omitempty"`
	Delivery         delivery  `json:"delivery"`
	InFlight         bool      `json:"in_flight,omitempty"`
	ClaimedAt        time.Time `json:"claimed_at,omitzero"`
	Pending          string    `json:"pending,omitempty"`
}

func (r record) closed() bool { return r.Delivered || r.Expired }

// open is a record still the sweep's to act on: not closed, and naming the delivery a request
// would be made for.
func (r record) open() bool { return !r.closed() && r.Delivery.GUID != "" }

// cursorRecord is the cursor: the start of the last pass that decided every delivery owed, marked
// as a pass that keeps the index (indexed), as Dispatch's sweep marks its own.
type cursorRecord struct {
	At      time.Time `json:"at"`
	Indexed bool      `json:"indexed"`
}

// indexMarker is Dispatch's complete GUID-index recovery marker, not an attempt store.
type indexMarker struct {
	At time.Time `json:"at"`
}

// openRecord is an open record the index or complete recovery brought back.
type openRecord struct {
	guid     string
	record   record
	revision uint64
}

// errUnreadable is a record whose value does not decode as one; errNotWritten a write of a
// delivery's state the bucket refused. Either leaves the pass incomplete, its cursor where it was,
// so the next pass decides the delivery again.
var (
	errUnreadable = errors.New("intake sweep: the record does not read")
	errNotWritten = errors.New("intake sweep: the delivery's state was not written")
)

// RecordKey is the delivery's record in envoy_webhook_redelivery.
func RecordKey(guid string) string { return recordPrefix + guid }

// PendingKey is the index entry for guid at the UTC minute at.
func PendingKey(at time.Time, guid string) string {
	return pendingPrefix + at.UTC().Format(pendingLayout) + "." + guid
}

// parsePendingKey refuses an unreadable index key, naming a GUID outside its byte cap.
// It returns the GUID even on a refusal so the sweep can log it with the skipped key.
func parsePendingKey(key string) (time.Time, string, error) {
	rest, found := strings.CutPrefix(key, pendingPrefix)
	if !found {
		return time.Time{}, "", errors.New("the index key has no pending prefix")
	}
	tokens := strings.SplitN(rest, ".", 4)
	if len(tokens) != 4 || tokens[3] == "" {
		return time.Time{}, "", errors.New("the index key needs a UTC minute and a GUID")
	}
	guid := tokens[3]
	if len(guid) > guidLimit {
		return time.Time{}, guid, fmt.Errorf("the GUID is over %d bytes", guidLimit)
	}
	at, err := time.ParseInLocation(pendingLayout, strings.Join(tokens[:3], "."), time.UTC)
	if err != nil {
		return time.Time{}, guid, fmt.Errorf("the index key has an invalid UTC minute: %w", err)
	}
	return at, guid, nil
}

// pendingFor is the index entry a record written at now must have: none once it is closed, and
// otherwise the minute it next needs a pass, the end of a claim or its next request, never before
// now.
func pendingFor(r record, guid string, now time.Time) string {
	if r.closed() {
		return ""
	}
	at := r.NextAttemptAt
	if r.InFlight {
		at = r.ClaimedAt.Add(claimDeadline)
	}
	if at.Before(now) {
		at = now
	}
	return PendingKey(at, guid)
}

// pendingFilters is the minutes from floor to ceiling, both included, as disjoint filters: whole
// days, whole hours and single minutes, taken from the floor, largest first, since the server
// refuses a watch whose filters overlap. A floor past the ceiling reads as the ceiling's minute.
func pendingFilters(floor, ceiling time.Time) []string {
	from, to := floor.UTC().Truncate(time.Minute), ceiling.UTC().Truncate(time.Minute)
	if from.After(to) {
		from = to
	}
	var filters []string
	end := to.Add(time.Minute)
	for !from.After(to) {
		switch {
		case from.Hour() == 0 && from.Minute() == 0 && !from.Add(24*time.Hour).After(end):
			filters = append(filters, pendingPrefix+from.Format(pendingDayLayout)+".>")
			from = from.Add(24 * time.Hour)
		case from.Minute() == 0 && !from.Add(time.Hour).After(end):
			filters = append(filters, pendingPrefix+from.Format(pendingHourLayout)+".>")
			from = from.Add(time.Hour)
		default:
			filters = append(filters, pendingPrefix+from.Format(pendingLayout)+".>")
			from = from.Add(time.Minute)
		}
	}
	return filters
}

// readCursor reads the cursor and its revision, zero where the bucket holds none.
func (s *Sweeper) readCursor() (cursorRecord, uint64, error) {
	var cursor cursorRecord
	entry, err := s.config.Records.Get(cursorKey)
	if errors.Is(err, nats.ErrKeyNotFound) {
		return cursor, 0, nil
	}
	if err != nil {
		return cursor, 0, fmt.Errorf("intake sweep: read the cursor: %w", err)
	}
	if err := json.Unmarshal(entry.Value(), &cursor); err != nil {
		return cursor, 0, fmt.Errorf("intake sweep: decode the cursor: %w", err)
	}
	return cursor, entry.Revision(), nil
}

// writeCursor publishes only a complete pass's start, under its original cursor revision and
// live lease context. A lost CAS is not evidence this pass committed.
func (s *Sweeper) writeCursor(ctx context.Context, at time.Time, revision uint64) (bool, error) {
	data, err := json.Marshal(cursorRecord{At: at, Indexed: true})
	if err != nil {
		return false, err
	}
	if err := ctx.Err(); err != nil {
		return false, err
	}
	if revision == 0 {
		_, err = s.config.Records.CreateWithin(ctx, cursorKey, data)
	} else {
		_, err = s.config.Records.UpdateWithin(ctx, cursorKey, data, revision)
	}
	if err != nil {
		s.logger.Warn("intake sweep cursor not written; the next pass lists from the cursor before", "error", err.Error())
	}
	return err == nil, err
}

// readRecord reads guid's record and its revision, the zero record at revision zero where there is
// none. A value that does not decode is errUnreadable.
func (s *Sweeper) readRecord(guid string) (record, uint64, error) {
	var current record
	entry, err := s.config.Records.Get(RecordKey(guid))
	if errors.Is(err, nats.ErrKeyNotFound) {
		return current, 0, nil
	}
	if err != nil {
		return current, 0, fmt.Errorf("intake sweep: read the record of %s: %w", guid, err)
	}
	if err := json.Unmarshal(entry.Value(), &current); err != nil {
		return current, 0, fmt.Errorf("%w: %s: %w", errUnreadable, guid, err)
	}
	return current, entry.Revision(), nil
}

// writeRecord writes next as guid's record over revision (a create at zero) and keeps its index
// entry with it, in Dispatch's order: the new entry, the record, then the entry the record named
// before. A refused write or lost CAS leaves the pass incomplete: another writer may not have
// stored this listed outcome. A cancelled context, including a lost lease, starts no write.
func (s *Sweeper) writeRecord(ctx context.Context, guid string, next *record, revision uint64, now time.Time) (uint64, bool, error) {
	if err := ctx.Err(); err != nil {
		return 0, false, err
	}
	previous := next.Pending
	want := pendingFor(*next, guid, now)
	next.Pending = want
	if want != "" && want != previous {
		if err := s.putPending(guid, want); err != nil {
			return 0, false, err
		}
	}
	if err := ctx.Err(); err != nil {
		return 0, false, err
	}
	data, err := json.Marshal(next)
	if err != nil {
		return 0, false, err
	}
	var written uint64
	if revision == 0 {
		written, err = s.config.Records.CreateWithin(ctx, RecordKey(guid), data)
	} else {
		written, err = s.config.Records.UpdateWithin(ctx, RecordKey(guid), data, revision)
	}
	switch {
	case bus.IsCASConflict(err):
		return 0, false, fmt.Errorf("%w: another writer changed the record of %s", errNotWritten, guid)
	case err != nil:
		s.logger.Error("intake sweep record not written; the next pass decides the delivery again", "sender_id", guid, "error", err.Error())
		return 0, false, fmt.Errorf("%w: the record of %s: %w", errNotWritten, guid, err)
	}
	if previous != "" && previous != want {
		s.dropPending(previous)
	}
	return written, true, nil
}

// putPending writes an index entry; one the bucket refuses is errNotWritten.
func (s *Sweeper) putPending(guid, key string) error {
	if _, err := s.config.Records.Put(key, nil); err != nil {
		s.logger.Error("intake sweep index entry not written; the next pass decides the delivery again", "sender_id", guid, "key", key, "error", err.Error())
		return fmt.Errorf("%w: the index entry of %s: %w", errNotWritten, guid, err)
	}
	return nil
}

// dropPending deletes an index entry no record names; one left is read again and dropped by a
// later pass.
func (s *Sweeper) dropPending(key string) {
	if err := s.config.Records.Delete(key); err != nil {
		s.logger.Warn("intake sweep index entry not deleted", "key", key, "error", err.Error())
	}
}

// due is the open records the index says need a pass in the window from floor to now, newest
// first, but those the listing returned, which it decides from their attempts. An entry no open
// record names is a stray, deleted once it is keyed before now less strayMargin; a record that
// names no entry adopts each entry that names it. Only a watch that delivered every entry of the
// window is a reading of it (kvwatch.ScanFilteredKeys), so a cut one fails the pass. A record that
// does not decode is logged and left out, and answers indexed false: the other due records are
// still decided, and the cursor stays where it was.
func (s *Sweeper) due(ctx context.Context, listed map[string][]delivery, floor, now time.Time) (open []openRecord, indexed bool, err error) {
	var keys []string
	if _, err := kvwatch.ScanFilteredKeys(s.config.Records, pendingFilters(floor, now), "intake sweep index", kvwatch.ScanIdleTimeout, s.logger, func(entry kvwatch.Entry) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		keys = append(keys, entry.Key)
		return nil
	}, kvwatch.ScanMetaOnly()); err != nil {
		return nil, false, fmt.Errorf("intake sweep: read the due index entries: %w", err)
	}
	repairable := now.Add(-strayMargin)
	seen := map[string]bool{}
	indexed = true
	if err := ctx.Err(); err != nil {
		return nil, false, err
	}
	for _, key := range keys {
		if err := ctx.Err(); err != nil {
			return nil, false, err
		}
		at, guid, err := parsePendingKey(key)
		if err != nil {
			s.logger.Error("intake sweep skipped an unreadable index key", "key", key, "guid", shown(guid), "error", err.Error())
			continue
		}
		if seen[guid] {
			continue
		}
		current, revision, err := s.readRecord(guid)
		if errors.Is(err, errUnreadable) {
			s.logger.Error("intake sweep left out a delivery whose record does not read; the pass stays incomplete", "guid", guid, "error", err.Error())
			seen[guid], indexed = true, false
			continue
		}
		if err != nil {
			return nil, false, err
		}
		if revision == 0 || !current.open() || current.Delivery.GUID != guid || (current.Pending != "" && current.Pending != key) {
			if at.Before(repairable) {
				s.dropPending(key)
			}
			continue
		}
		seen[guid] = true
		if _, ok := listed[guid]; ok {
			continue
		}
		open = append(open, openRecord{guid: guid, record: current})
	}
	slices.SortFunc(open, func(a, b openRecord) int {
		return b.record.Delivery.DeliveredAt.Compare(a.record.Delivery.DeliveredAt)
	})
	return open, indexed, nil
}
