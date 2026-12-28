// Package rolestore holds the records of the role service on NATS. It has the stores that
// internal/roleservice asks for, all over one connection.
package rolestore

import (
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/roleservice"
	"github.com/sjawhar/envoy/listenerwire/native"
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
	MarkerLife time.Duration

	conn    *nats.Conn
	kv      bus.KeyValue
	signals *roleservice.Signals
	logger  *slog.Logger
	seen    *SeenLeases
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
//
// What this process has seen is asked first: a write that came in between would make a right answer look old.
func (b *Bucket) Read(ctx context.Context, key string) (roleservice.Record, error) {
	seen := b.seen.of(key)
	record, err := atLeader(ctx, func(ctx context.Context) (roleservice.Record, error) {
		for {
			last, spoiled, err := b.kv.LastGood(ctx, key, func(value []byte) bool { return b.ours(key, value) })
			if err != nil {
				return roleservice.Record{}, err
			}
			newest := last.Revision
			if n := len(spoiled); n > 0 {
				newest = spoiled[n-1]
			}
			switch {
			case seen.ahead(newest):
				return roleservice.Record{}, errOlder
			case newest == last.Revision:
				b.seen.saw(key, newest, last.Kind != bus.LeaderPut, true)
				return roleservice.Record{Found: last.Kind == bus.LeaderPut, Value: last.Value, Revision: newest}, nil
			case last.Revision >= seen.good || slices.Contains(spoiled, seen.good):
			case seen.goodDeleted:
				last = bus.LeaderEntry{}
			default:
				return roleservice.Record{}, errOlder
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
	if errors.Is(err, errOlder) {
		b.seen.refuse(key)
	}
	if errors.Is(err, bus.ErrNoGoodValue) || errors.Is(err, bus.ErrUnreadableSubject) || errors.Is(err, errOlder) {
		b.logger.ErrorContext(ctx, "a stored record cannot be read", "bucket", b.kv.Bucket(), "key", key, "error", err)
		b.signals.UnreadableRecord()
	}
	return record, err
}

func (b *Bucket) ours(key string, value []byte) bool {
	if b.kv.Bucket() == bus.RoleSuccessionBucket {
		switch {
		case key == wakeKey:
			return len(value) == wakeKeyBytes
		case strings.HasPrefix(key, native.MarkKindRoles+"."):
			var answer struct {
				ID    *string `json:"id"`
				State *string `json:"state"`
			}
			return json.Unmarshal(value, &answer) == nil && answer.ID != nil && answer.State != nil
		}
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
