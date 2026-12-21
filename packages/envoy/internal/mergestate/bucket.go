package mergestate

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/kvwatch"
)

// Bucket is the retained merge-state bucket: a read of one key, from any copy or from the
// stream's leader, a create and a compare-and-swap update, a write that expires, and a scan of the
// keys a filter names. bus.KeyValue serves it through KV; a test serves it from memory.
type Bucket interface {
	// Get answers a key's value and revision, and nats.ErrKeyNotFound when it holds none. Any
	// copy of the bucket's stream may answer it, one a write behind included.
	Get(key string) (value []byte, revision uint64, err error)
	// GetFromLeader answers as Get does, from the leader of the bucket's stream, which holds every
	// write the bucket acknowledged: a delivery's receipt (Listener.received), whose absence
	// decides that a record owes the delivery.
	GetFromLeader(key string) (value []byte, revision uint64, err error)
	// Create writes a key that holds no value, and fails when it holds one.
	Create(key string, value []byte) (uint64, error)
	// Update writes a key whose revision is still last, and fails otherwise.
	Update(key string, value []byte, last uint64) (uint64, error)
	// PutExpiring writes key's value whatever it held, for the bucket to remove ttl after this
	// write: a delivery's receipt (Listener.receive).
	PutExpiring(key string, value []byte, ttl time.Duration) error
	// Delete removes generations through revision, retaining any newer generation.
	Delete(key string, revision uint64) error
	// Scan visits each live key the filter names, with its value.
	Scan(ctx context.Context, filter string, visit func(key string, value []byte) error) error
}

// updateAttempts bounds the compare-and-swap retries of one update.
const updateAttempts = 8

// ErrUnchanged is what an update's change answers to write nothing.
var ErrUnchanged = errors.New("mergestate: unchanged")

// update reads key's record, applies change and writes it back under the read's revision, again
// from a fresh read when another writer moved it first. create says a missing key starts as a
// record of p; otherwise a missing key is left missing and update answers false.
func update(b Bucket, p PullRequest, create bool, change func(*Record) error) (Record, bool, error) {
	key := Key(p)
	for range updateAttempts {
		value, revision, err := b.Get(key)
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
		if !bus.IsCASConflict(err) && !errors.Is(err, nats.ErrKeyExists) {
			return Record{}, false, fmt.Errorf("write the merge-state record %s: %w", key, err)
		}
	}
	return Record{}, false, fmt.Errorf("write the merge-state record %s: %d writers moved it first", key, updateAttempts)
}

// records scans every record the filter names; one it cannot decode is logged and left out.
func records(ctx context.Context, b Bucket, filter string, log *slog.Logger) ([]Record, error) {
	var out []Record
	err := b.Scan(ctx, filter, func(key string, value []byte) error {
		if !IsKey(key) {
			return nil
		}
		r, err := decode(key, value)
		if err != nil {
			log.Warn("merge state left out a record it cannot read", slog.String("key", key), slog.String("error", err.Error()))
			return nil
		}
		out = append(out, r)
		return nil
	})
	return out, err
}

// KV serves Bucket over the retained merge-state bucket's handle.
type KV struct {
	KV  bus.KeyValue
	JS  nats.JetStreamContext
	Log *slog.Logger
}

// scanIdle bounds how long a scan waits for the bucket's next key before it ends (kvwatch).
const scanIdle = 5 * time.Second

func (k KV) Get(key string) ([]byte, uint64, error) {
	entry, err := k.KV.Get(key)
	if err != nil {
		return nil, 0, err
	}
	return entry.Value(), entry.Revision(), nil
}

// GetFromLeader reads key with a stream message get, which the stream's leader alone answers
// (bus.KeyValue.GetFromLeader), where Get's direct get, on the AllowDirect stream behind every
// bucket bus opens, may be answered by a copy behind. RequestTimeout bounds it.
func (k KV) GetFromLeader(key string) ([]byte, uint64, error) {
	entry, err := k.KV.GetFromLeader(context.Background(), key)
	if err != nil {
		return nil, 0, err
	}
	return entry.Value(), entry.Revision(), nil
}

func (k KV) Create(key string, value []byte) (uint64, error) { return k.KV.Create(key, value) }

func (k KV) Update(key string, value []byte, last uint64) (uint64, error) {
	return k.KV.Update(key, value, last)
}

// PutExpiring publishes value on key's subject with a Nats-TTL of ttl, which the server honours
// only on a stream that allows per-message TTLs (Open turns that on): on any other it refuses the
// write, so no receipt is ever kept without its lifetime.
func (k KV) PutExpiring(key string, value []byte, ttl time.Duration) error {
	msg := nats.NewMsg("$KV." + k.KV.Bucket() + "." + key)
	msg.Data = value
	_, err := k.JS.PublishMsg(msg, nats.MsgTTL(ttl))
	return err
}

func (k KV) Delete(key string, revision uint64) error {
	// A KV delete would retain a tombstone forever in this non-expiring bucket. Purge only
	// through the observed revision: a concurrent reopened generation has a larger sequence.
	return k.JS.PurgeStream("KV_"+k.KV.Bucket(), &nats.StreamPurgeRequest{
		Subject: "$KV." + k.KV.Bucket() + "." + key, Sequence: revision + 1,
	})
}

func (k KV) Scan(ctx context.Context, filter string, visit func(string, []byte) error) error {
	_, err := kvwatch.ScanExistingKeys(ctx, k.KV, filter, "merge-state records", scanIdle, k.Log, func(entry kvwatch.Entry) error {
		return visit(entry.Key, entry.Value)
	})
	return err
}
