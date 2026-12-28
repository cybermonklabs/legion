package mergestate

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/metrics"
)

type Connection interface {
	Connection() *nats.Conn
	JS() nats.JetStreamContext
}

type Bound struct {
	Client Connection
	Log    *slog.Logger
	// Unreadable is the process's envoy_unreadable_subject_total counter
	// (bus.RegisterUnreadableSubjects), which a record's create counts on (KV.Create), under the
	// writer merge_state. A process that opens the bucket names that series (UnreadableSeries) when
	// it registers the counter, so it reads 0 from the process's start; the bucket's first open
	// exports it at 0 too. Nil counts nothing.
	Unreadable *metrics.Counter

	mu            sync.Mutex
	conn          *nats.Conn
	kv            KV
	guardRequests guardRequests
}

func (b *Bound) bucket() (KV, error) {
	conn, js := b.Client.Connection(), b.Client.JS()
	if conn == nil || js == nil {
		return KV{}, errors.New("mergestate: NATS is not connected")
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.conn != conn {
		bus.JetStreamAPI{Unreadable: b.Unreadable}.RegisterUnreadableSeries(UnreadableSeries()...)
		kv, err := bus.OpenKeyValue(context.Background(), conn, js, bus.MergeStateBucket)
		if err != nil {
			return KV{}, err
		}
		b.conn, b.kv = conn, KV{KV: kv, JS: js, Log: b.log(), unreadable: b.Unreadable, guardRequests: b.guardRequests}
	}
	return b.kv, nil
}

func (b *Bound) log() *slog.Logger {
	if b.Log == nil {
		return slog.Default()
	}
	return b.Log
}

func (b *Bound) Get(key string) ([]byte, uint64, error) {
	kv, err := b.bucket()
	if err != nil {
		return nil, 0, err
	}
	return kv.Get(key)
}

func (b *Bound) Create(key string, value []byte) (uint64, error) {
	kv, err := b.bucket()
	if err != nil {
		return 0, err
	}
	return kv.Create(key, value)
}

func (b *Bound) Update(key string, value []byte, last uint64) (uint64, error) {
	kv, err := b.bucket()
	if err != nil {
		return 0, err
	}
	return kv.Update(key, value, last)
}

func (b *Bound) Delete(key string, revision uint64) error {
	kv, err := b.bucket()
	if err != nil {
		return err
	}
	return kv.Delete(key, revision)
}

func (b *Bound) Scan(ctx context.Context, filter string, visit func(string, []byte) error) error {
	kv, err := b.bucket()
	if err != nil {
		return err
	}
	return kv.Scan(ctx, filter, visit)
}

func Open(ctx context.Context, client Connection, replicas int) error {
	_, err := bus.EnsureKeyValue(ctx, client.Connection(), client.JS(), &nats.KeyValueConfig{
		Bucket: bus.MergeStateBucket, Replicas: replicas, Storage: nats.FileStorage,
	})
	if err != nil {
		return err
	}
	info, err := client.JS().StreamInfo("KV_"+bus.MergeStateBucket, nats.Context(ctx))
	if err != nil {
		return fmt.Errorf("read merge-state retention: %w", err)
	}
	if info.Config.MaxAge != 0 {
		config := info.Config
		config.MaxAge = 0
		_, err = client.JS().UpdateStream(&config, nats.Context(ctx))
	}
	return err
}
