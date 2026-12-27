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

// Bucket is a roleservice.Bucket in memory, of a World.
type Bucket struct {
	// MarkerLife is how long the marker of a deletion stays, by the clock of the world.
	MarkerLife time.Duration

	now     func() time.Time
	mu      sync.Mutex
	last    uint64
	records map[string]stored
}

type stored struct {
	roleservice.Record
	markerEnds time.Time
}

func (b *Bucket) at(key string) roleservice.Record {
	record := b.records[key]
	if !record.Found && !b.now().Before(record.markerEnds) {
		return roleservice.Record{}
	}
	return record.Record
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
	record := b.at(key)
	record.Value = bytes.Clone(record.Value)
	return record, nil
}

// Keys matches one trailing ".*" or ">", as the filters of the role service have it.
func (b *Bucket) Keys(_ context.Context, filter string) ([]string, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	var keys []string
	for key, record := range b.records {
		if record.Found && matches(filter, key) {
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
		if record.Found {
			all[key] = bytes.Clone(record.Value)
		}
	}
	return all, nil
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
	if b.at(key).Revision != read {
		return false
	}
	if b.records == nil {
		b.records = map[string]stored{}
	}
	b.last++
	record.Revision = b.last
	b.records[key] = stored{record, b.now().Add(b.MarkerLife)}
	return true
}

// touch writes the record of a key again as it is, as another writer does.
func (b *Bucket) touch(key string) {
	b.mu.Lock()
	record := b.at(key)
	b.mu.Unlock()
	b.put(key, roleservice.Record{Found: record.Found, Value: record.Value}, record.Revision)
}
