// Package rolestore holds the records of the role service on NATS. It has the stores that
// internal/roleservice asks for, over one connection to each set of NATS servers.
package rolestore

import (
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/roleservice"
	"github.com/sjawhar/envoy/rolelease"
)

// KeptValues is how many values of each key the leases, the links and the groups keep, so that a good one
// is left when others are spoiled.
const KeptValues = 3

const (
	unreadableWriter = "role_service"
	wakeKey          = "wake-key"
	wakeKeyBytes     = 32
)

// Bucket is a roleservice.Bucket on a KV bucket.
type Bucket struct {
	conn    *nats.Conn
	kv      bus.KeyValue
	signals *roleservice.Signals
	logger  *slog.Logger
	memory  memory
}

type memory interface {
	ask(key string) (judge func(revision uint64, value []byte) error)
	lostAt(key string) time.Time
}

type noMemory struct{}

func (noMemory) ask(string) func(uint64, []byte) error {
	return func(uint64, []byte) error { return nil }
}

func (noMemory) lostAt(string) time.Time { return time.Time{} }

func openBucket(ctx context.Context, conn *nats.Conn, bucket string, signals *roleservice.Signals, logger *slog.Logger) (*Bucket, error) {
	kv, err := atLeader(ctx, func(ctx context.Context) (bus.KeyValue, error) {
		js, err := bus.JetStreamOn(conn)
		if err != nil {
			return bus.KeyValue{}, err
		}
		return bus.AskTwice(func() (bus.KeyValue, error) {
			kv, err := bus.OpenKeyValue(ctx, conn, js, bucket)
			if err != nil {
				return bus.KeyValue{}, err
			}
			return kv, bus.RefuseCrossed(bucket, kv.Bucket(), kv.WatchHandle().Bucket())
		})
	})
	if err != nil {
		return nil, fmt.Errorf("open bucket %s: %w", bucket, err)
	}
	return &Bucket{conn: conn, kv: kv, signals: signals, logger: logger, memory: noMemory{}}, nil
}

func (b *Bucket) stream() string { return "KV_" + b.kv.Bucket() }

func (b *Bucket) info(ctx context.Context) (jetstream.StreamInfo, error) {
	return streamInfo(ctx, b.conn, b.stream())
}

func (b *Bucket) cutoff(ctx context.Context, group contracts.CutoffGroup) (rolelease.Cutoff, error) {
	key := contracts.CutoffKey(group)
	last, err := atLeader(ctx, func(ctx context.Context) (bus.LeaderEntry, error) {
		last, _, err := b.kv.LastGood(ctx, key, func(e bus.LeaderEntry) bool { return contracts.ReadCutoff(e.Value).Ours })
		return last, err
	})
	if err != nil {
		return rolelease.Cutoff{}, fmt.Errorf("read %s of %s: %w", key, b.stream(), err)
	}
	return rolelease.Cutoff{Known: true, Number: contracts.ReadCutoff(last.Value).Number}, nil
}

func (b *Bucket) time(ctx context.Context) (time.Time, error) {
	info, err := b.info(ctx)
	if err != nil {
		return time.Time{}, fmt.Errorf("read the clock of %s: %w", b.stream(), err)
	}
	return info.TimeStamp, nil
}

// Read puts the last good value of a spoiled key back before it answers, or leaves the key empty if it had
// none. That write expects the spoiled revision, so a read that asks again after a lost answer does nothing
// twice. It puts back nothing that is older than this process has seen, and does not answer with it.
//
// What was seen is asked for first, and anew before each try and before the write: a write that came in between
// would make a right answer look old, and what another call has learned since makes an old one look right.
func (b *Bucket) Read(ctx context.Context, key string) (roleservice.Record, error) {
	record, err := atLeader(ctx, func(ctx context.Context) (roleservice.Record, error) {
		for {
			judge := b.memory.ask(key)
			last, newest, err := b.kv.LastGood(ctx, key, func(e bus.LeaderEntry) bool { return b.ours(key, e.Value) })
			if err == nil {
				err = judge(last.Revision, last.Value)
			}
			if err != nil {
				return roleservice.Record{}, err
			}
			if last.Revision == newest {
				return roleservice.Record{Found: last.Kind == bus.LeaderPut, Value: last.Value, Revision: newest, LostAt: b.memory.lostAt(key)}, nil
			}
			if err := b.memory.ask(key)(last.Revision, last.Value); err != nil {
				return roleservice.Record{}, err
			}
			var landed bool
			if last.Kind == bus.LeaderPut {
				landed, err = b.Write(ctx, key, last.Value, newest)
			} else {
				landed, err = b.Delete(ctx, key, newest)
			}
			if err != nil {
				return roleservice.Record{}, err
			}
			if landed {
				b.logger.ErrorContext(ctx, "a stored value was spoiled, and the key is as it was before", "bucket", b.kv.Bucket(), "key", key)
				b.signals.Foreign()
			}
		}
	})
	if nobodyKnows(err) {
		b.logger.ErrorContext(ctx, "a stored record cannot be read", "bucket", b.kv.Bucket(), "key", key, "error", err)
		b.signals.UnreadableRecord()
	}
	if errors.Is(err, bus.ErrNoGoodValue) || errors.Is(err, bus.ErrUnreadableSubject) {
		err = fmt.Errorf("%w: %w", rolelease.ErrUnreadable, err)
	}
	return record, err
}

func nobodyKnows(err error) bool {
	return errors.Is(err, bus.ErrNoGoodValue) || errors.Is(err, bus.ErrUnreadableSubject) || errors.Is(err, errOlder)
}

func (b *Bucket) ours(key string, value []byte) bool {
	if key == wakeKey && b.kv.Bucket() == bus.RoleSuccessionBucket {
		return len(value) == wakeKeyBytes
	}
	var record struct {
		V *int64 `json:"v"`
	}
	return json.Unmarshal(value, &record) == nil && record.V != nil
}

func (b *Bucket) listed(ctx context.Context, key string) (bus.SubjectRead, error) {
	return bus.ReadSubject(ctx, bus.JetStreamAPI{Requests: onConn{b.conn}},
		b.stream(), "$KV."+b.kv.Bucket()+"."+key, unreadableWriter)
}

func (b *Bucket) Keys(ctx context.Context, filter string) ([]string, error) {
	return atLeader(ctx, func(ctx context.Context) ([]string, error) {
		if filter == ">" {
			return b.kv.AllStoredKeys(ctx)
		}
		return b.kv.StoredKeys(ctx, filter, 0)
	})
}

func (b *Bucket) Write(ctx context.Context, key string, value []byte, read uint64) (bool, error) {
	ctx, cancel := context.WithTimeout(ctx, storeLimit)
	defer cancel()
	judge := b.memory.ask(key)
	revision, err := b.kv.UpdateWithin(ctx, key, value, read)
	if err == nil {
		err = judge(revision, value)
	}
	return landed(err)
}

func (b *Bucket) Delete(ctx context.Context, key string, read uint64) (bool, error) {
	ctx, cancel := context.WithTimeout(ctx, storeLimit)
	defer cancel()
	return b.kv.DeleteThrough(ctx, key, read)
}

func landed(err error) (bool, error) {
	if bus.IsCASConflict(err) {
		return false, nil
	}
	return err == nil, err
}
