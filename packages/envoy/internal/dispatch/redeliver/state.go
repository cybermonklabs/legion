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
	return neverSent(err) || errors.Is(err, bus.ErrRequestLostWithConnection)
}

// notWritten reports a first write that the connection's loss kept from the stream: never sent, or
// ended at one of the guard's own reads.
func notWritten(err error) bool {
	var notApplied *bus.GuardedWriteNotAppliedError
	return neverSent(err) || errors.As(err, &notApplied) && connectionLost(err)
}

func (s *Sweeper) reconnects(ctx context.Context) func(lost error) bool {
	left := reconnectWait
	return func(lost error) bool {
		if s.AwaitNATS == nil || left <= 0 {
			return false
		}
		from := s.now()
		waitCtx, cancel := s.clock().WithTimeout(ctx, left)
		defer cancel()
		if s.clock().Sleep(waitCtx, reconnectPause) != nil {
			return false
		}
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

var appHookTokens = []string{strings.TrimSuffix(recordPrefix, "."), strings.TrimSuffix(pendingPrefix, "."), cursorKey, indexKey, progressKey, sinceProgressKey, finishedKey}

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

func readConfirmed[T any](s *Sweeper, key, what string) (T, uint64, error) {
	value, revision, err := readState[T](s.state, key, what)
	if err != nil || revision != 0 {
		return value, revision, err
	}
	stream, subject := s.guarded(key)
	read, err := overReconnects(s.state, connectionLost, func() (bus.SubjectRead, error) {
		return bus.ReadSubject(context.Background(), s.subjectGuard(), stream, subject, stateWriter)
	})
	switch {
	case err != nil:
		return value, 0, fmt.Errorf("read the redelivery %s: %w", what, bucketErr(err))
	case read.Listed && !read.Marker:
		value, revision, err = readState[T](s.state, key, what)
		if err == nil && revision == 0 {
			err = fmt.Errorf("read the redelivery %s: the stream's leader holds it at sequence %d, which the read found absent", what, read.Seq)
		}
		return value, revision, err
	}
	return value, 0, nil
}

func (s *Sweeper) writeState(key string, value any, revision uint64) (uint64, error) {
	data, err := json.Marshal(value)
	if err != nil {
		return 0, err
	}
	if revision != 0 {
		return s.state.Update(key, data, revision)
	}
	stream, subject := s.guarded(key)
	created, err := overReconnects(s.state, notWritten, func() (uint64, error) {
		return bus.CreateIfAbsent(context.Background(), s.subjectGuard(), stream, subject, stateWriter, func(_ context.Context, expected uint64) (uint64, error) {
			return s.state.KeyValue.Update(key, data, expected)
		})
	})
	if errors.Is(err, bus.ErrSubjectExists) {
		return 0, fmt.Errorf("%w: %w", err, nats.ErrKeyExists)
	}
	return created, err
}

const (
	stateStream = "KV_" + bus.WebhookRedeliveryBucket
	stateWriter = "webhook_redelivery"
)

// UnreadableSeries names the envoy_unreadable_subject_total series of the sweep's guarded writes
// and reads (Sweeper.Unreadable), which the sweep also exports at 0 when it opens its bucket.
func UnreadableSeries() []bus.UnreadableSeries {
	return []bus.UnreadableSeries{{Stream: stateStream, Writer: stateWriter}}
}

func (s *Sweeper) guarded(key string) (stream, subject string) {
	bucket := s.state.Bucket()
	return "KV_" + bucket, "$KV." + bucket + "." + key
}

type guardRequests interface {
	RequestWithContext(ctx context.Context, subject string, data []byte) (*nats.Msg, error)
}

func (s *Sweeper) subjectGuard() bus.JetStreamAPI {
	if s.guardRequests != nil {
		return bus.JetStreamAPI{Requests: s.guardRequests, Unreadable: s.Unreadable}
	}
	return bus.JetStreamAPI{Requests: bus.ConnRequester{Conn: s.state.Conn()}, Unreadable: s.Unreadable}
}

func (s *Sweeper) openState(ctx context.Context) error {
	if s.state.Opened() {
		return nil
	}
	bus.JetStreamAPI{Unreadable: s.Unreadable}.RegisterUnreadableSeries(UnreadableSeries()...)
	state, err := s.Open(ctx)
	if err != nil {
		return err
	}
	s.state.KeyValue = state
	return nil
}

func (s *Sweeper) readCursor() (cursorRecord, uint64, error) {
	return readConfirmed[cursorRecord](s, s.key(cursorKey), "cursor")
}

func (s *Sweeper) writeCursor(at time.Time, revision uint64) {
	if _, err := s.writeState(s.key(cursorKey), cursorRecord{At: at, Indexed: true}, revision); err != nil && !bus.IsCASConflict(err) {
		s.Logger.Warn("webhook redelivery cursor not written", "error", bucketErr(err))
	}
}

func recordUnread(err error) bool { return errors.Is(err, bus.ErrUnreadableSubject) }

func (s *Sweeper) readRecord(guid string) (record, uint64, error) {
	current, revision, err := readConfirmed[record](s, s.recordKey(guid), "record of "+githubapp.ShownBody(guid))
	if recordUnread(err) {
		s.Logger.Warn("webhook redelivery record not read; the delivery is decided again by a later sweep",
			"guid", githubapp.ShownBody(guid), "error", err)
	}
	return current, revision, err
}

func (s *Sweeper) recordKey(guid string) string { return s.key(recordPrefix + guid) }

func (s *Sweeper) putRecord(guid string, next record, revision uint64) (uint64, bool, error) {
	written, err := s.writeState(s.recordKey(guid), next, revision)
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
