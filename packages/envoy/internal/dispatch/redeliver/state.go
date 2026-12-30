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
	"github.com/sjawhar/envoy/eventline"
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

func (r record) asked() bool { return r.Attempts+r.Refusals > 0 || r.InFlight }

type bucket struct {
	bus.KeyValue
	reconnected func(lost error) bool
}

func (b bucket) Get(key string) (nats.KeyValueEntry, error) {
	return overReconnects(b, connectionLost, func() (nats.KeyValueEntry, error) { return b.KeyValue.Get(key) })
}

func (b bucket) Put(key string, value []byte) (uint64, error) {
	return overReconnects(b, connectionLost, func() (uint64, error) { return b.KeyValue.Put(key, value) })
}

func (b bucket) Create(key string, value []byte) (uint64, error) {
	return overReconnects(b, neverSent, func() (uint64, error) { return b.KeyValue.Create(key, value) })
}

func (b bucket) Update(key string, value []byte, last uint64) (uint64, error) {
	return overReconnects(b, neverSent, func() (uint64, error) { return b.KeyValue.Update(key, value, last) })
}

func (b bucket) Delete(key string) error {
	_, err := overReconnects(b, connectionLost, func() (struct{}, error) { return struct{}{}, b.KeyValue.Delete(key) })
	return err
}

func overReconnects[T any](b bucket, repeatable func(error) bool, call func() (T, error)) (T, error) {
	value, err := call()
	for repeatable(err) && b.reconnected != nil && b.reconnected(err) {
		value, err = call()
	}
	return value, err
}

func neverSent(err error) bool {
	return errors.Is(err, bus.ErrReconnecting) || bus.RequestUnsent(err)
}

func connectionLost(err error) bool {
	return neverSent(err) || errors.Is(err, bus.ErrRequestLostWithConnection) || errors.Is(err, bus.ErrConnectionLost)
}

func (s *Sweeper) reconnects(ctx context.Context) func(lost error) bool {
	left := reconnectWait
	return func(lost error) bool {
		if s.AwaitNATS == nil || left <= 0 {
			return false
		}
		from := s.now()
		if s.clock().Sleep(ctx, reconnectPause) != nil {
			return false
		}
		waitCtx, cancel := s.clock().WithTimeout(ctx, left)
		defer cancel()
		connected := s.AwaitNATS(waitCtx)
		waited := s.now().Sub(from)
		left -= waited
		s.Logger.Info("webhook redelivery sweep waited for its NATS connection",
			append(s.hookAttrs(), "connected", connected, "waited_seconds", waited.Seconds(), "error", lost)...)
		return connected
	}
}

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

func (s *Sweeper) scanOpenRecords() ([]openRecord, error) {
	var open []openRecord
	var stops kvwatch.ScanStops
	prefix := s.key(recordPrefix)
	visit := func(entry kvwatch.Entry) error {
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
	}
	_, err := overReconnects(s.state, connectionLost, func() (kvwatch.KeyScan, error) {
		open = nil
		return kvwatch.ScanExistingKeys(stops.Context(context.Background()), s.state.KeyValue, prefix+"*", "webhook redelivery records", kvwatch.ScanIdleTimeout, s.Logger, visit)
	})
	stops.Wait()
	if err != nil {
		return nil, fmt.Errorf("list the redelivery records: %w", err)
	}
	return open, nil
}

func readState[T any](kv bucket, key, what string) (T, uint64, error) {
	var value T
	entry, err := kv.Get(key)
	eventline.APIError("readState", "DIRECT.GET", err)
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

func writeState(kv bucket, key string, value any, revision uint64) (uint64, error) {
	data, err := json.Marshal(value)
	if err != nil {
		return 0, err
	}
	if revision == 0 {
		created, err := kv.Create(key, data)
		return created, kv.ExpectedEmptyRefusal(key, err)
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
	s.state.KeyValue = state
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
