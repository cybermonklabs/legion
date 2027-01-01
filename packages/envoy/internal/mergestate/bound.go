package mergestate

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
)

type Connection interface {
	Connection() *nats.Conn
	JS() nats.JetStreamContext
}

type Bound struct {
	Client Connection
	Log    *slog.Logger

	mu   sync.Mutex
	conn *nats.Conn
	kv   KV

	// receipts is KeepsReceipts' last answer, receiptsOn the connection it was read on and
	// receiptsRead when.
	receiptsOn   *nats.Conn
	receiptsRead time.Time
	receipts     bool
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

// receiptsReadEvery is how long Bound keeps its answer of KeepsReceipts on one connection.
const receiptsReadEvery = time.Minute

// KeepsReceipts answers KV.KeepsReceipts, read again on a new connection and at most every
// receiptsReadEvery, so a delivery does not cost a stream info request of its own.
func (b *Bound) KeepsReceipts() (bool, error) {
	kv, err := b.bucket()
	if err != nil {
		return false, err
	}
	b.mu.Lock()
	conn := b.conn
	if b.receiptsOn == conn && time.Since(b.receiptsRead) < receiptsReadEvery {
		keeps := b.receipts
		b.mu.Unlock()
		return keeps, nil
	}
	b.mu.Unlock()
	keeps, err := kv.KeepsReceipts()
	if err != nil {
		return false, err
	}
	b.mu.Lock()
	b.receiptsOn, b.receiptsRead, b.receipts = conn, time.Now(), keeps
	b.mu.Unlock()
	return keeps, nil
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
	}, bus.WithMessageTTLs())
	if err != nil {
		return err
	}
	return bus.ClearKeyValueMaxAge(ctx, client.Connection(), client.JS(), bus.MergeStateBucket, bus.WithMessageTTLs())
}
