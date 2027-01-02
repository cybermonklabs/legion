// Package storetest has the stores of the role service in memory, and the cases that a store has to pass
// in memory and on NATS alike.
package storetest

import (
	"bytes"
	"context"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/roleservice"
)

// Bucket is a roleservice.Bucket in memory.
type Bucket struct {
	mu       sync.Mutex
	last     uint64
	records  map[string]roleservice.Record
	written  map[string]time.Time
	refusing string
	now      func() time.Time
	maxAge   time.Duration
}

// Ages has each record go maxAge after its last write by the clock now, as a bucket with that MaxAge
// does. Then the key has no record, and a write lands only if it expects none.
func (b *Bucket) Ages(now func() time.Time, maxAge time.Duration) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.now, b.maxAge = now, maxAge
}

func (b *Bucket) age() {
	if b.now == nil {
		return
	}
	now := b.now()
	for key, at := range b.written {
		if !now.Before(at.Add(b.maxAge)) {
			delete(b.records, key)
			delete(b.written, key)
		}
	}
}

// Lose empties the bucket and starts its revisions again, as a bucket that was made again does.
func (b *Bucket) Lose() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.last, b.records, b.written = 0, nil, nil
}

func (b *Bucket) Read(_ context.Context, key string) (roleservice.Record, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.age()
	record := b.records[key]
	record.Value = bytes.Clone(record.Value)
	return record, nil
}

// Keys matches one trailing ".*" or ">", as the filters of the role service have it.
func (b *Bucket) Keys(_ context.Context, filter string) ([]string, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.age()
	var keys []string
	for key := range b.records {
		if matches(filter, key) {
			keys = append(keys, key)
		}
	}
	return keys, nil
}

func matches(filter, key string) bool {
	if prefix, ok := strings.CutSuffix(filter, ">"); ok {
		return strings.HasPrefix(key, prefix) && key != prefix
	}
	prefix, wild := strings.CutSuffix(filter, "*")
	rest, ok := strings.CutPrefix(key, prefix)
	return ok && (wild && rest != "" && !strings.Contains(rest, ".") || !wild && rest == "")
}

// All makes the bucket a roleservice.HeldLeases that never lags.
func (b *Bucket) All(context.Context) (map[string][]byte, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.age()
	all := map[string][]byte{}
	for key, record := range b.records {
		all[key] = bytes.Clone(record.Value)
	}
	return all, nil
}

func (b *Bucket) Write(_ context.Context, key string, value []byte, read uint64) (bool, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.age()
	refused := b.refusing == key
	b.refusing = ""
	if refused || b.records[key].Revision != read {
		return false, nil
	}
	b.put(key, bytes.Clone(value))
	return true, nil
}

func (b *Bucket) Delete(_ context.Context, key string, read uint64) (bool, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.age()
	if record, there := b.records[key]; !there || record.Revision > read {
		return false, nil
	}
	delete(b.records, key)
	delete(b.written, key)
	return true, nil
}

// Put writes over whatever is there.
func (b *Bucket) Put(key string, value []byte) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.put(key, bytes.Clone(value))
}

func (b *Bucket) put(key string, value []byte) {
	if b.records == nil {
		b.records, b.written = map[string]roleservice.Record{}, map[string]time.Time{}
	}
	b.last++
	b.records[key] = roleservice.Record{Found: true, Value: value, Revision: b.last}
	if b.now != nil {
		b.written[key] = b.now()
	}
}

func (b *Bucket) touch(key string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.age()
	if record, there := b.records[key]; there {
		b.put(key, record.Value)
	} else {
		b.refusing = key
	}
}
