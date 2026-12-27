// Package rolestore holds the records of the role service on NATS. It has the stores that
// internal/roleservice asks for, all over one connection.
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
	"github.com/sjawhar/envoy/internal/roleservice"
)

// KeptValues is how many values of each key the leases, the links and the groups keep, so that a good one
// is left when others are spoiled.
const KeptValues = 3

const (
	// unreadableWriter names this service in the count of records that a leader lists and cannot read.
	unreadableWriter = "role_service"
	// wakeKey is the one record of the links without a version: a secret of 32 random bytes.
	wakeKey      = "wake-key"
	wakeKeyBytes = 32
)

// Bucket is a roleservice.Bucket on a KV bucket.
type Bucket struct {
	// MarkerLife is how long the marker of a deletion stays. A server takes a second or more.
	MarkerLife time.Duration

	conn    *nats.Conn
	kv      bus.KeyValue
	signals *roleservice.Signals
	logger  *slog.Logger
}

// OpenBucket opens a bucket that exists, over the connection that client has now. It makes none, and
// counts no signal.
func OpenBucket(ctx context.Context, client *bus.Client, bucket string) (*Bucket, error) {
	return openBucket(ctx, client.Connection(), bucket, nil, slog.Default())
}

func openBucket(ctx context.Context, conn *nats.Conn, bucket string, signals *roleservice.Signals, logger *slog.Logger) (*Bucket, error) {
	kv, err := atLeader(ctx, func(ctx context.Context) (bus.KeyValue, error) {
		js, err := bus.JetStreamOn(conn)
		if err != nil {
			return bus.KeyValue{}, err
		}
		return bus.OpenKeyValue(ctx, conn, js, bucket)
	})
	if err != nil {
		return nil, fmt.Errorf("open bucket %s: %w", bucket, err)
	}
	return &Bucket{MarkerLife: time.Hour, conn: conn, kv: kv, signals: signals, logger: logger}, nil
}

func (b *Bucket) stream() string { return "KV_" + b.kv.Bucket() }

func (b *Bucket) info(ctx context.Context) (jetstream.StreamInfo, error) {
	return streamInfo(ctx, b.conn, b.stream())
}

// Read puts the last good value of a spoiled key back before it answers. That write expects the spoiled
// revision, so a read that asks again after a lost answer does nothing twice.
func (b *Bucket) Read(ctx context.Context, key string) (roleservice.Record, error) {
	record, err := atLeader(ctx, func(ctx context.Context) (roleservice.Record, error) {
		for {
			last, newest, err := b.kv.LastGood(ctx, key, func(value []byte) bool { return b.ours(key, value) })
			if err != nil {
				return roleservice.Record{}, err
			}
			if last.Revision == newest {
				return roleservice.Record{Found: last.Kind == bus.LeaderPut, Value: last.Value, Revision: newest}, nil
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
				b.logger.ErrorContext(ctx, "a stored value was spoiled, and the last good one stands again", "bucket", b.kv.Bucket(), "key", key)
				b.signals.Foreign()
			}
		}
	})
	if errors.Is(err, bus.ErrNoGoodValue) || errors.Is(err, bus.ErrUnreadableSubject) {
		b.logger.ErrorContext(ctx, "a stored record cannot be read", "bucket", b.kv.Bucket(), "key", key, "error", err)
		b.signals.UnreadableRecord()
	}
	return record, err
}

// ours says whether a value can be from this service, of whatever release: an older one must not take a
// newer one's record for spoiled.
func (b *Bucket) ours(key string, value []byte) bool {
	if key == wakeKey && b.kv.Bucket() == bus.RoleSuccessionBucket {
		return len(value) == wakeKeyBytes
	}
	var record struct {
		V *int64 `json:"v"`
	}
	return json.Unmarshal(value, &record) == nil && record.V != nil
}

// listed asks the leader's index, since the server says "not found" also for a record in a block that it
// cannot open.
func (b *Bucket) listed(ctx context.Context, key string) (bus.SubjectRead, error) {
	return bus.ReadSubject(ctx, bus.JetStreamAPI{Requests: onConn{b.conn}},
		b.stream(), "$KV."+b.kv.Bucket()+"."+key, unreadableWriter)
}

func (b *Bucket) Keys(ctx context.Context, filter string) ([]string, error) {
	return atLeader(ctx, func(ctx context.Context) ([]string, error) { return b.kv.StoredKeys(ctx, filter, 0) })
}

func (b *Bucket) Write(ctx context.Context, key string, value []byte, read uint64) (bool, error) {
	ctx, cancel := context.WithTimeout(ctx, storeLimit)
	defer cancel()
	_, err := b.kv.UpdateWithin(ctx, key, value, read)
	return landed(err)
}

func (b *Bucket) Delete(ctx context.Context, key string, read uint64) (bool, error) {
	ctx, cancel := context.WithTimeout(ctx, storeLimit)
	defer cancel()
	return landed(b.kv.PurgeWithin(ctx, key, read, b.MarkerLife))
}

func landed(err error) (bool, error) {
	if bus.IsCASConflict(err) {
		return false, nil
	}
	return err == nil, err
}
