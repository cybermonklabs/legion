// Package rolestore holds the records of the role service on NATS. It has the stores that
// internal/roleservice asks for, all over one connection.
package rolestore

import (
	"context"
	"fmt"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/roleservice"
)

// unreadableWriter names this service in the count of records that a leader lists and cannot read.
const unreadableWriter = "role_service"

// Bucket is a roleservice.Bucket on a KV bucket.
type Bucket struct {
	conn *nats.Conn
	kv   bus.KeyValue
}

// OpenBucket opens a bucket that exists, over the connection that client has now. It makes none.
func OpenBucket(ctx context.Context, client *bus.Client, bucket string) (*Bucket, error) {
	return openBucket(ctx, client.Connection(), bucket)
}

func openBucket(ctx context.Context, conn *nats.Conn, bucket string) (*Bucket, error) {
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
	return &Bucket{conn: conn, kv: kv}, nil
}

func (b *Bucket) stream() string { return "KV_" + b.kv.Bucket() }

func (b *Bucket) info(ctx context.Context) (jetstream.StreamInfo, error) {
	return streamInfo(ctx, b.conn, b.stream())
}

func (b *Bucket) Read(ctx context.Context, key string) (roleservice.Record, error) {
	return atLeader(ctx, func(ctx context.Context) (roleservice.Record, error) {
		for {
			entry, err := b.kv.ReadFromLeader(ctx, key)
			switch {
			case err != nil:
				return roleservice.Record{}, err
			case entry.Kind == bus.LeaderPut:
				return roleservice.Record{Found: true, Value: entry.Value, Revision: entry.Revision}, nil
			case entry.Kind != bus.LeaderAbsent:
				return roleservice.Record{Revision: entry.Revision}, nil
			}
			listed, err := b.listed(ctx, key)
			if err != nil || !listed.Listed || listed.Marker {
				return roleservice.Record{Revision: listed.Seq}, err
			}
		}
	})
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
	return landed(b.kv.DeleteWithin(ctx, key, jetstream.LastRevision(read)))
}

func landed(err error) (bool, error) {
	if bus.IsCASConflict(err) {
		return false, nil
	}
	return err == nil, err
}
