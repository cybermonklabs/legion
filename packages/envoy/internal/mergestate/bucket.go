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
)

// Bucket stores the merge-state records. Get may answer from a replica that has not got the last
// write yet, and GetFromLeader asks the leader of the bucket's stream.
type Bucket interface {
	Get(key string) (value []byte, revision uint64, err error)
	GetFromLeader(key string) (value []byte, revision uint64, err error)
	Create(key string, value []byte) (uint64, error)
	Update(key string, value []byte, last uint64) (uint64, error)
	PutExpiring(key string, value []byte, ttl time.Duration) error
	Delete(key string, revision uint64) error
	Scan(ctx context.Context, filter string, visit func(key string, value []byte) error) error
}

const updateAttempts = 8

var ErrUnchanged = errors.New("mergestate: unchanged")

func update(b Bucket, p PullRequest, create bool, change func(*Record) error) (Record, bool, error) {
	key := Key(p)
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
		if !bus.IsCASConflict(err) && !errors.Is(err, nats.ErrKeyExists) {
			return Record{}, false, fmt.Errorf("write the merge-state record %s: %w", key, err)
		}
	}
	return Record{}, false, fmt.Errorf("write the merge-state record %s: %d writers moved it first", key, updateAttempts)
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
}

const scanIdle = 5 * time.Second

func (k KV) Get(key string) ([]byte, uint64, error) {
	entry, err := k.KV.Get(key)
	eventline.APIError("KV.Get", "DIRECT.GET", err)
	return valueOf(entry, err)
}

// GetFromLeader reads key with a stream message get, which the stream's leader alone answers
// (bus.KeyValue.GetFromLeader), where Get's direct get, on the AllowDirect stream behind every
// bucket bus opens, may be answered by a copy behind. RequestTimeout bounds it.
func (k KV) GetFromLeader(key string) ([]byte, uint64, error) {
	return valueOf(k.KV.GetFromLeader(context.Background(), key))
}

func valueOf(entry nats.KeyValueEntry, err error) ([]byte, uint64, error) {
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

// KeepsReceipts reads whether the bucket's stream allows per-message TTLs, which PutExpiring
// needs. Open turns them on, but on a connection with bus.StreamsOperatorMadeEnvVar set it writes
// nothing, so a bucket its operator made with the configuration of a build before receipts has
// none, and the server refuses every receipt written there.
func (k KV) KeepsReceipts() (bool, error) {
	info, err := k.JS.StreamInfo("KV_" + k.KV.Bucket())
	if err != nil {
		return false, err
	}
	return info.Config.AllowMsgTTL, nil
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
