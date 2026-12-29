// Package storetest has the stores of the role service in memory, and the cases that a store has to pass
// in memory and on NATS alike.
package storetest

import (
	"bytes"
	"context"
	"fmt"
	"strings"
	"sync"

	"github.com/sjawhar/envoy/internal/roleservice"
)

// Bucket is a roleservice.Bucket in memory.
type Bucket struct {
	mu       sync.Mutex
	last     uint64
	records  map[string]roleservice.Record
	refusing string
	lost     int
}

// Lose empties the bucket and starts its revisions again, as a bucket that was made again does.
func (b *Bucket) Lose() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.last, b.records, b.lost = 0, nil, b.lost+1
}

func (b *Bucket) Read(_ context.Context, key string) (roleservice.Record, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	record := b.records[key]
	record.Value = bytes.Clone(record.Value)
	return record, nil
}

// Identity changes with each Lose.
func (b *Bucket) Identity(context.Context) (string, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return fmt.Sprintf("store-%d", b.lost), nil
}

// Keys matches one trailing ".*" or ">", as the filters of the role service have it.
func (b *Bucket) Keys(_ context.Context, filter string) ([]string, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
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
	all := map[string][]byte{}
	for key, record := range b.records {
		all[key] = bytes.Clone(record.Value)
	}
	return all, nil
}

func (b *Bucket) Write(_ context.Context, key string, value []byte, read uint64) (bool, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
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
	if record, there := b.records[key]; !there || record.Revision > read {
		return false, nil
	}
	delete(b.records, key)
	return true, nil
}

func (b *Bucket) put(key string, value []byte) {
	if b.records == nil {
		b.records = map[string]roleservice.Record{}
	}
	b.last++
	b.records[key] = roleservice.Record{Found: true, Value: value, Revision: b.last}
}

func (b *Bucket) touch(key string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if record, there := b.records[key]; there {
		b.put(key, record.Value)
	} else {
		b.refusing = key
	}
}
