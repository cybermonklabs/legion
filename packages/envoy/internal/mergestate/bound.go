package mergestate

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
)

// Connection is a NATS client whose connection and JetStream context it can replace together on a
// reconnect: *bus.Client.
type Connection interface {
	Connection() *nats.Conn
	JS() nats.JetStreamContext
}

// Bound opens the retained merge-state bucket again when its client's connection changes.
type Bound struct {
	Client Connection
	Log    *slog.Logger

	mu   sync.Mutex
	conn *nats.Conn
	kv   KV
}

func (b *Bound) bucket() (KV, error) {
	conn, js := b.Client.Connection(), b.Client.JS()
	if conn == nil || js == nil {
		return KV{}, errors.New("mergestate: NATS is not connected")
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.conn != conn {
		kv, err := bus.OpenKeyValue(context.Background(), conn, js, bus.MergeStateBucket)
		if err != nil {
			return KV{}, err
		}
		b.conn, b.kv = conn, KV{KV: kv, JS: js, Log: b.log()}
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

func (b *Bound) GetFromLeader(key string) ([]byte, uint64, error) {
	kv, err := b.bucket()
	if err != nil {
		return nil, 0, err
	}
	return kv.GetFromLeader(key)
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

func (b *Bound) PutExpiring(key string, value []byte, ttl time.Duration) error {
	kv, err := b.bucket()
	if err != nil {
		return err
	}
	return kv.PutExpiring(key, value, ttl)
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

// Open creates the merge-state bucket independently of CI observations' seven-day expiry, with
// per-message TTLs, which a delivery's receipt expires by (Bucket.PutExpiring), in its one create
// (bus.WithMessageTTLs). A bucket an earlier build created, without them, takes them in one update
// that writes back the stream's own configuration with only its age and allow_msg_ttl changed, so
// its records stay where they are; a later open finds both set and writes nothing. nats-server
// 2.11 and later take allow_msg_ttl on a stream that exists, and refuse any update that would turn
// it off again ("message TTL status can not be disabled"); an earlier build's updates write back
// the configuration they read, with allow_msg_ttl as they found it.
func Open(ctx context.Context, client Connection, replicas int) error {
	_, err := bus.EnsureKeyValue(ctx, client.Connection(), client.JS(), &nats.KeyValueConfig{
		Bucket: bus.MergeStateBucket, Replicas: replicas, Storage: nats.FileStorage,
	}, bus.WithMessageTTLs())
	if err != nil {
		return err
	}
	info, err := client.JS().StreamInfo("KV_"+bus.MergeStateBucket, nats.Context(ctx))
	if err != nil {
		return fmt.Errorf("read merge-state retention: %w", err)
	}
	if info.Config.MaxAge != 0 || !info.Config.AllowMsgTTL {
		config := info.Config
		config.MaxAge = 0
		config.AllowMsgTTL = true
		if _, err = client.JS().UpdateStream(&config, nats.Context(ctx)); err != nil {
			return fmt.Errorf("give the merge-state bucket no age and per-message TTLs: %w", err)
		}
	}
	return nil
}
