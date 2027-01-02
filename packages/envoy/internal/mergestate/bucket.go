package mergestate

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/eventline"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/kvwatch"
	"github.com/sjawhar/envoy/internal/metrics"
)

// Bucket stores the merge-state records. Get may answer from a replica that has not got the last
// write yet, and GetFromLeader asks the leader of the bucket's stream.
type Bucket interface {
	Get(key string) (value []byte, revision uint64, err error)
	GetFromLeader(key string) (value []byte, revision uint64, err error)
	Create(key string, value []byte) (uint64, error)
	Update(key string, value []byte, last uint64) (uint64, error)
	Delete(key string, revision uint64) error
	Scan(ctx context.Context, filter string, visit func(key string, value []byte) error) error
}

const updateAttempts = 8

var ErrUnchanged = errors.New("mergestate: unchanged")

func update(b Bucket, p PullRequest, create bool, change func(*Record) error) (Record, bool, error) {
	key := Key(p)
	var refused error
	read := b.Get
	for range updateAttempts {
		value, revision, err := read(key)
		read = b.GetFromLeader
		var r Record
		switch {
		case errors.Is(err, nats.ErrKeyNotFound):
			if !create {
				return Record{}, false, nil
			}
			r = Record{PullRequest: p}
			revision = 0
		case err != nil:
			return Record{}, false, fmt.Errorf("read the merge-state record %s: %w", key, err)
		default:
			if r, err = decode(key, value); err != nil {
				return Record{}, false, err
			}
		}
		if err := change(&r); errors.Is(err, ErrUnchanged) {
			return r, false, nil
		} else if err != nil {
			return Record{}, false, err
		}
		encoded, err := encode(r)
		if err != nil {
			return Record{}, false, err
		}
		if revision == 0 {
			_, err = b.Create(key, encoded)
		} else {
			_, err = b.Update(key, encoded, revision)
		}
		if err == nil {
			return r, true, nil
		}
		if !bus.IsCASConflict(err) && !errors.Is(err, nats.ErrKeyExists) && !errors.Is(err, bus.ErrWriteUnknown) {
			return Record{}, false, fmt.Errorf("write the merge-state record %s: %w", key, err)
		}
		refused = err
	}
	return Record{}, false, fmt.Errorf("write the merge-state record %s: no write landed in %d attempts: %w", key, updateAttempts, refused)
}

func records(ctx context.Context, b Bucket, filter string, log *slog.Logger) ([]Record, error) {
	recs, _, err := stored(ctx, b, filter, log)
	return recs, err
}

func stored(ctx context.Context, b Bucket, filter string, log *slog.Logger) (recs []Record, notes []pushNote, err error) {
	err = b.Scan(ctx, filter, func(key string, value []byte) error {
		if isPushKey(key) {
			kept, err := decodePushes(key, value)
			if err != nil {
				log.Warn("merge state left out push notes it cannot read", slog.String("key", key), slog.String("error", err.Error()))
			}
			notes = append(notes, kept...)
			return nil
		}
		if !IsKey(key) {
			return nil
		}
		r, err := decode(key, value)
		if err != nil {
			log.Warn("merge state left out a record it cannot read", slog.String("key", key), slog.String("error", err.Error()))
			return nil
		}
		recs = append(recs, r)
		return nil
	})
	return recs, notes, err
}

type KV struct {
	KV  bus.KeyValue
	JS  nats.JetStreamContext
	Log *slog.Logger

	unreadable    *metrics.Counter
	guardRequests guardRequests
}

const scanIdle = 5 * time.Second

func (k KV) Get(key string) ([]byte, uint64, error) {
	entry, err := k.KV.Get(key)
	eventline.APIError("KV.Get", "DIRECT.GET", err)
	return valueOf(entry, err)
}

func (k KV) GetFromLeader(key string) ([]byte, uint64, error) {
	return valueOf(k.KV.GetFromLeader(context.Background(), key))
}

func valueOf(entry nats.KeyValueEntry, err error) ([]byte, uint64, error) {
	if err != nil {
		return nil, 0, err
	}
	return entry.Value(), entry.Revision(), nil
}

// Create writes a record's first value through the guard of a write that expects its key empty
// (bus.CreateIfAbsent): a value the stream's leader holds answers an error matching
// nats.ErrKeyExists, as a create over a live key does, a create the stream refused over a key that
// then holds no value answers bus.ErrWriteUnknown, and a key the leader lists but cannot read
// answers bus.ErrUnreadableSubject and writes nothing.
func (k KV) Create(key string, value []byte) (uint64, error) {
	revision, err := bus.CreateIfAbsent(context.Background(), k.subjectGuard(), "KV_"+k.KV.Bucket(), "$KV."+k.KV.Bucket()+"."+key, mergeStateWriter, func(_ context.Context, expected uint64) (uint64, error) {
		return k.KV.Update(key, value, expected)
	})
	if errors.Is(err, bus.ErrSubjectExists) {
		return 0, fmt.Errorf("%w: %w", err, nats.ErrKeyExists)
	}
	return revision, err
}

const (
	mergeStateStream = "KV_" + bus.MergeStateBucket
	mergeStateWriter = "merge_state"
)

// UnreadableSeries names the envoy_unreadable_subject_total series of a record's create
// (Bound.Unreadable), which a Bound also exports at 0 when it first opens the bucket.
func UnreadableSeries() []bus.UnreadableSeries {
	return []bus.UnreadableSeries{{Stream: mergeStateStream, Writer: mergeStateWriter}}
}

type guardRequests interface {
	RequestWithContext(ctx context.Context, subject string, data []byte) (*nats.Msg, error)
}

func (k KV) subjectGuard() bus.JetStreamAPI {
	if k.guardRequests != nil {
		return bus.JetStreamAPI{Requests: k.guardRequests, Unreadable: k.unreadable}
	}
	return bus.JetStreamAPI{Requests: bus.ConnRequester{Conn: k.KV.Conn()}, Unreadable: k.unreadable}
}

func (k KV) Update(key string, value []byte, last uint64) (uint64, error) {
	return k.KV.Update(key, value, last)
}

func (k KV) Delete(key string, revision uint64) error {
	err := k.JS.PurgeStream("KV_"+k.KV.Bucket(), &nats.StreamPurgeRequest{
		Subject: "$KV." + k.KV.Bucket() + "." + key, Sequence: revision + 1,
	})
	eventline.APIError("KV.Delete", "STREAM.PURGE", err)
	return err
}

func (k KV) Scan(ctx context.Context, filter string, visit func(string, []byte) error) error {
	_, err := kvwatch.ScanExistingKeys(ctx, k.KV, filter, "merge-state records", scanIdle, k.Log, func(entry kvwatch.Entry) error {
		return visit(entry.Key, entry.Value)
	})
	return err
}
