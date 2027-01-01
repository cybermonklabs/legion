package redeliver

import (
	"context"
	"errors"
	"fmt"
	"sync"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
)

const validatorKey = "validator"

// ListingValidator keeps the answer GitHub gave the first page of the App webhook's delivery
// listing, with its ETag, under hook's validator key in the bucket open opens, for the client's
// conditional reads (githubapp.ConditionalReads.KeepDurably). A listener started later then sends
// that page with the kept ETag, and GitHub answers an unchanged listing with a 304, which does not
// count against the App's rate limit, as it did while main's Dispatch, which ran the sweep, kept
// the answer in memory for its whole process. Each Load is one read of the key and each Save one
// write of it; the handle open answers is kept until a read or write of it fails.
func ListingValidator(open func(context.Context) (bus.KeyValue, error), hook string) githubapp.DurableRead {
	return &listingValidator{open: open, key: (&Sweeper{Hook: hook}).key(validatorKey)}
}

type listingValidator struct {
	open func(context.Context) (bus.KeyValue, error)
	key  string

	mu     sync.Mutex
	kv     bus.KeyValue
	opened bool
}

func (v *listingValidator) bucket(ctx context.Context) (bus.KeyValue, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.opened {
		return v.kv, nil
	}
	kv, err := v.open(ctx)
	if err != nil {
		return bus.KeyValue{}, fmt.Errorf("open the webhook redelivery bucket for the listing's validator: %w", err)
	}
	v.kv, v.opened = kv, true
	return kv, nil
}

func (v *listingValidator) forget() {
	v.mu.Lock()
	v.kv, v.opened = bus.KeyValue{}, false
	v.mu.Unlock()
}

func (v *listingValidator) Load(ctx context.Context) ([]byte, uint64, error) {
	kv, err := v.bucket(ctx)
	if err != nil {
		return nil, 0, err
	}
	entry, err := kv.GetWithin(ctx, v.key)
	if errors.Is(err, nats.ErrKeyNotFound) {
		return nil, 0, nil
	}
	if err != nil {
		v.forget()
		return nil, 0, fmt.Errorf("read the listing's validator: %w", bucketErr(err))
	}
	if entry.Operation() != nats.KeyValuePut {
		return nil, entry.Revision(), nil
	}
	return entry.Value(), entry.Revision(), nil
}

func (v *listingValidator) Save(ctx context.Context, value []byte) (uint64, error) {
	kv, err := v.bucket(ctx)
	if err != nil {
		return 0, err
	}
	revision, err := kv.PutWithin(ctx, v.key, value)
	if err != nil {
		v.forget()
		return 0, fmt.Errorf("write the listing's validator: %w", bucketErr(err))
	}
	return revision, nil
}
