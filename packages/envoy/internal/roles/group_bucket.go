package roles

import (
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
)

// GroupBucket is a GroupStore on one of the two buckets. It leaves a spoiled value where it lies.
type GroupBucket struct{ KV bus.KeyValue }

func (b GroupBucket) Read(ctx context.Context, key string) ([]byte, uint64, error) {
	last, newest, err := b.KV.LastGood(ctx, key, hasVersion)
	return last.Value, newest, err
}

func (b GroupBucket) Write(ctx context.Context, key string, text []byte, read uint64) (bool, error) {
	_, err := b.KV.UpdateWithin(ctx, key, text, read)
	if bus.IsCASConflict(err) {
		return false, nil
	}
	return err == nil, err
}

func hasVersion(value []byte) bool {
	var record struct {
		V *int64 `json:"v"`
	}
	return json.Unmarshal(value, &record) == nil && record.V != nil
}

// GroupReader is ReadGroup for a program that writes no record, such as a listener. A process makes one and keeps
// it over every change of its connection, since the reader remembers the latest record that it has read.
type GroupReader struct{ stores GroupStores }

// NewGroupReader reads both buckets. open gives a bucket on the connection that the program has at that moment
// (bus.OpenKeyValue). It is called at the first read, and again after the bucket or its connection was lost.
func NewGroupReader(open func(ctx context.Context, bucket string) (bus.KeyValue, error)) *GroupReader {
	store := func(bucket string) GroupStore {
		return &Reopened[GroupBucket]{Open: func(ctx context.Context) (GroupBucket, error) {
			kv, err := open(ctx, bucket)
			return GroupBucket{kv}, err
		}}
	}
	return &GroupReader{GroupStores{
		First: store(bus.RoleGroupsBucket), Copy: store(bus.RoleGroupsCopyBucket), Seen: &GroupMemory{}, Now: time.Now,
	}}
}

// ReadGroup is GroupStores.ReadGroup.
func (r *GroupReader) ReadGroup(ctx context.Context, key string) (GroupRead, error) {
	return r.stores.ReadGroup(ctx, key)
}

// Reopened is a GroupStore that need not be there when a program starts. Open is called at the first use and
// again after the store or its connection was lost, so a store that is made again is used without a new start.
type Reopened[S GroupStore] struct {
	Open func(ctx context.Context) (S, error)

	mu    sync.Mutex
	store *S
}

// On hands the store to do. The error is ErrNoGroupStore if the server knows no such store, before or in do.
func (r *Reopened[S]) On(ctx context.Context, do func(store S) error) error {
	store, err := r.opened(ctx)
	if err == nil {
		err = do(*store)
	}
	gone := isAny(err, nats.ErrBucketNotFound, nats.ErrStreamNotFound, jetstream.ErrStreamNotFound)
	if gone || isAny(err, bus.ErrRequestLostWithConnection, nats.ErrConnectionClosed) {
		r.forget(store)
	}
	if gone {
		return fmt.Errorf("%w: %w", ErrNoGroupStore, err)
	}
	return err
}

func isAny(err error, targets ...error) bool {
	return slices.ContainsFunc(targets, func(target error) bool { return errors.Is(err, target) })
}

func (r *Reopened[S]) forget(lost *S) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.store == lost {
		r.store = nil
	}
}

func (r *Reopened[S]) opened(ctx context.Context) (*S, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.store == nil {
		store, err := r.Open(ctx)
		if err != nil {
			return nil, err
		}
		r.store = &store
	}
	return r.store, nil
}

func (r *Reopened[S]) Read(ctx context.Context, key string) (text []byte, revision uint64, err error) {
	err = r.On(ctx, func(store S) (err error) { text, revision, err = store.Read(ctx, key); return err })
	return text, revision, err
}

func (r *Reopened[S]) Write(ctx context.Context, key string, text []byte, read uint64) (landed bool, err error) {
	err = r.On(ctx, func(store S) (err error) { landed, err = store.Write(ctx, key, text, read); return err })
	return landed, err
}
