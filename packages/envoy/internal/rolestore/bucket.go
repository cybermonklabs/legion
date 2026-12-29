// Package rolestore holds the records of the role service on NATS. It has the stores that
// internal/roleservice asks for, all over one connection.
package rolestore

import (
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/roleservice"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/marks"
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
	seen    *Seen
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
	return &Bucket{conn: conn, kv: kv, signals: signals, logger: logger}, nil
}

func (b *Bucket) stream() string { return "KV_" + b.kv.Bucket() }

func (b *Bucket) info(ctx context.Context) (jetstream.StreamInfo, error) {
	return streamInfo(ctx, b.conn, b.stream())
}

// Read puts the last good value of a spoiled key back before it answers, or leaves the key empty if it had
// none. That write expects the spoiled revision, so a read that asks again after a lost answer does nothing
// twice. It puts back nothing that is older than this process has seen, and does not answer with it.
//
// An answer to a suspend mark of which no good value is left has an empty value. The engine then goes by the mark, since
// the owner of the agent would else wait for the end of that answer for good.
//
// What was seen is asked first, and anew before each try: a write that came in between would make a right answer
// look old, and what another call has learned since makes an old one look right.
func (b *Bucket) Read(ctx context.Context, key string) (roleservice.Record, error) {
	record, err := atLeader(ctx, func(ctx context.Context) (roleservice.Record, error) {
		for {
			seen := b.seen.of(key)
			last, newest, err := b.kv.LastGood(ctx, key, func(value []byte) bool { return b.ours(key, value) })
			if errors.Is(err, bus.ErrNoGoodValue) && b.holdsAnswer(key) {
				return roleservice.Record{Found: true, Revision: newest}, nil
			}
			if err != nil {
				return roleservice.Record{Revision: newest}, err
			}
			if b.seen.older(key, seen, last.Revision) {
				return roleservice.Record{}, errOlder
			}
			if last.Revision == newest {
				record := roleservice.Record{Found: newest > 0, Value: last.Value, Revision: newest}
				b.seen.saw(key, seen, record)
				return record, nil
			}
			var landed bool
			if last.Revision > 0 {
				landed, err = b.put(ctx, key, last.Value, newest)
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
	if errors.Is(err, errOlder) {
		b.seen.refuse(key)
	}
	if hidesNoOther(err) {
		b.logger.ErrorContext(ctx, "a stored record cannot be read", "bucket", b.kv.Bucket(), "key", key, "error", err)
		b.signals.UnreadableRecord()
	}
	return record, err
}

func hidesNoOther(err error) bool {
	return errors.Is(err, bus.ErrNoGoodValue) || errors.Is(err, bus.ErrUnreadableSubject) || errors.Is(err, errOlder)
}

func (b *Bucket) holdsAnswer(key string) bool {
	return b.kv.Bucket() == bus.RoleSuccessionBucket && strings.HasPrefix(key, native.MarkKindRoles+".")
}

func (b *Bucket) ours(key string, value []byte) bool {
	switch {
	case b.holdsAnswer(key):
		return marks.AnswerID(value) != ""
	case key == wakeKey && b.kv.Bucket() == bus.RoleSuccessionBucket:
		return len(value) == wakeKeyBytes
	}
	var record struct {
		V *int64 `json:"v"`
	}
	return json.Unmarshal(value, &record) == nil && record.V != nil
}

// Identity is when the stream was made, to the nanosecond. A stream that is made again has another time.
func (b *Bucket) Identity(ctx context.Context) (string, error) {
	info, err := b.info(ctx)
	if err != nil {
		return "", err
	}
	return info.Created.UTC().Format(time.RFC3339Nano), nil
}

func (b *Bucket) listed(ctx context.Context, key string) (bus.SubjectRead, error) {
	return bus.ReadSubject(ctx, bus.JetStreamAPI{Requests: onConn{b.conn}},
		b.stream(), "$KV."+b.kv.Bucket()+"."+key, unreadableWriter)
}

func (b *Bucket) Keys(ctx context.Context, filter string) ([]string, error) {
	return atLeader(ctx, func(ctx context.Context) ([]string, error) { return b.kv.StoredKeys(ctx, filter, 0) })
}

// Write makes room for the value first, since the one that it replaces was read as a good one.
func (b *Bucket) Write(ctx context.Context, key string, value []byte, read uint64) (bool, error) {
	ctx, cancel := context.WithTimeout(ctx, storeLimit)
	defer cancel()
	if b.byNumber() {
		_, err := atLeader(ctx, func(ctx context.Context) (struct{}, error) {
			return struct{}{}, b.kv.MakeRoom(ctx, key, read, KeptValues)
		})
		if err != nil {
			return false, err
		}
	}
	return b.put(ctx, key, value, read)
}

// byNumber says that the values of the bucket are deleted one by one. Its stream has so many keys that one purge
// could stop every other call for seconds.
func (b *Bucket) byNumber() bool {
	return b.kv.Bucket() == bus.RoleLeasesBucket || b.kv.Bucket() == bus.RoleSuccessionBucket
}

func (b *Bucket) put(ctx context.Context, key string, value []byte, read uint64) (bool, error) {
	ctx, cancel := context.WithTimeout(ctx, storeLimit)
	defer cancel()
	seen := b.seen.of(key)
	revision, err := b.kv.UpdateWithin(ctx, key, value, read)
	landed, err := landed(err)
	if landed {
		b.seen.saw(key, seen, roleservice.Record{Found: true, Value: value, Revision: revision})
	}
	return landed, err
}

func (b *Bucket) Delete(ctx context.Context, key string, read uint64) (bool, error) {
	ctx, cancel := context.WithTimeout(ctx, storeLimit)
	defer cancel()
	if b.byNumber() {
		return b.kv.DeleteEach(ctx, key, read)
	}
	return b.kv.DeleteThrough(ctx, key, read)
}

func landed(err error) (bool, error) {
	if bus.IsCASConflict(err) {
		return false, nil
	}
	return err == nil, err
}
