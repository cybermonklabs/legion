// Package storetest has the stores of the role service in memory, and the cases that a store has to pass
// in memory and on NATS alike.
package storetest

import (
	"bytes"
	"context"
	"sync"

	"github.com/sjawhar/envoy/internal/roleservice"
)

// Bucket is a roleservice.Bucket in memory.
type Bucket struct {
	mu      sync.Mutex
	last    uint64
	records map[string]roleservice.Record
}

// Lose empties the bucket and starts its revisions again, as a bucket that was made again does.
func (b *Bucket) Lose() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.last, b.records = 0, nil
}

func (b *Bucket) Read(_ context.Context, key string) (roleservice.Record, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	record := b.records[key]
	record.Value = bytes.Clone(record.Value)
	return record, nil
}

func (b *Bucket) Write(_ context.Context, key string, value []byte, read uint64) (bool, error) {
	return b.put(key, roleservice.Record{Found: true, Value: bytes.Clone(value)}, read), nil
}

func (b *Bucket) Delete(_ context.Context, key string, read uint64) (bool, error) {
	return b.put(key, roleservice.Record{}, read), nil
}

func (b *Bucket) put(key string, record roleservice.Record, read uint64) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.records[key].Revision != read {
		return false
	}
	if b.records == nil {
		b.records = map[string]roleservice.Record{}
	}
	b.last++
	record.Revision = b.last
	b.records[key] = record
	return true
}
