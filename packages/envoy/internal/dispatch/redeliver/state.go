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
	InFlight         bool               `json:"in_flight,omitempty"`
	ClaimedAt        time.Time          `json:"claimed_at,omitzero"`
	Pending          string             `json:"pending,omitempty"`
}

func claimDeadline() time.Duration { return 3 * githubapp.RequestTimeout }

func claimEndsAt(claimedAt time.Time) time.Time { return claimedAt.Add(claimDeadline()) }

func (r record) claimEndsAt() time.Time { return claimEndsAt(r.ClaimedAt) }

func (r record) closed() bool { return r.Delivered || r.Expired }

func (r record) open() bool { return !r.closed() && r.Delivery.GUID != "" }

type cursorRecord struct {
	At      time.Time `json:"at"`
	Indexed bool      `json:"indexed"`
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

var appHookTokens = []string{strings.TrimSuffix(recordPrefix, "."), strings.TrimSuffix(pendingPrefix, "."), cursorKey, indexKey, progressKey, sinceProgressKey}

type openRecord struct {
	guid     string
	record   record
	revision uint64
}

// The due index can still find an open record when the listing no longer
// reaches its failed attempts.
// A record in flight is a sweeper's claim, which made no request yet: it comes back too, as
// ClaimedElsewhere while the claim stands (claimDeadline) and asked for again after it. A record
// that names no delivery is a claim undone before its request was sent; no request was made, and
// the listing still brings that delivery back.
//
// A sweep given a window of its own reads this rather than the index, so `envoy-dispatch
// redeliver-webhooks`, dry run or not, reports every open delivery of its hook, due or not,
// whatever the index holds, and pays three days of records for it. The index's back-fill reads it
// too (backfillIndex).
//
// This reads the records through kvwatch.ScanExistingKeys, which is whole only once it has handed
// over every listed record the bucket still holds, and fails otherwise. A scan its idle timer ended
// is an error here and not a bucket with nothing more in it, which would under-report the open
// deliveries and say nothing.
//
// It returns only once the scan's Stop, the delete of the consumer nats.go made for the scan's
// watch, has returned (kvwatch.ScanStops): `envoy-dispatch redeliver-webhooks` closes its NATS
// client as soon as its one sweep has reported, and a delete still in flight would then lose to
// that close. The scan's context never ends, so nats.go cannot unsubscribe the watch before it.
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
	if s.state.Opened() {
		return nil
	}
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

func (s *Sweeper) writeCursor(at time.Time, revision uint64) {
	if _, err := writeState(s.state, s.key(cursorKey), cursorRecord{At: at, Indexed: true}, revision); err != nil && !bus.IsCASConflict(err) {
		s.Logger.Warn("webhook redelivery cursor not written", "error", bucketErr(err))
	}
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
