package leasetest

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"

	"github.com/sjawhar/envoy/rolelease"
)

const deleteMarkerHeader = "KV-Operation: DEL"

// MessageBytes is the stored size that a fake bucket counts for a value of key.
func MessageBytes(key string, value []byte) int64 { return int64(len(key) + len(value)) }

// MarkerBytes is the stored size that a fake bucket counts for a delete marker of key.
func MarkerBytes(key string) int64 { return int64(len(key) + len(deleteMarkerHeader)) }

type version struct {
	value    []byte
	revision uint64
	deleted  bool
}

func (v version) bytes(key string) int64 {
	if v.deleted {
		return MarkerBytes(key)
	}
	return MessageBytes(key, v.value)
}

// BucketCut is a copy of a fake bucket at one moment, which Restore and Lag serve.
type BucketCut struct {
	keys    map[string]version
	lastSeq uint64
}

// Bucket is a fake key-value bucket of history 1 over one stream sequence. Every write takes the
// next sequence as its key's revision, and the bucket keeps each key's last version only. A
// positive byte limit refuses any batch whose new versions would take the stored bytes past it,
// counted before the older versions go, as NATS's discard-new limit does.
type Bucket struct {
	mu       sync.Mutex
	name     string
	journal  *Journal
	maxBytes int64
	lastSeq  uint64
	keys     map[string]version
	lag      *BucketCut
	lagReads int
	notFound map[string]int
	unread   map[string]bool
	loseNext int
}

// NewBucket returns an empty bucket named name that records its landed writes in journal, which
// can be nil.
func NewBucket(name string, journal *Journal) *Bucket {
	return &Bucket{name: name, journal: journal, keys: map[string]version{}, notFound: map[string]int{}, unread: map[string]bool{}}
}

// SetMaxBytes sets the byte limit; 0 sets none.
func (b *Bucket) SetMaxBytes(n int64) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.maxBytes = n
}

// StoredBytes returns the bytes that the bucket's last versions hold.
func (b *Bucket) StoredBytes() int64 {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.storedLocked()
}

func (b *Bucket) storedLocked() int64 {
	var n int64
	for key, v := range b.keys {
		n += v.bytes(key)
	}
	return n
}

// LastSequence returns the stream's last sequence.
func (b *Bucket) LastSequence() uint64 {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.lastSeq
}

// Put stores value under key with no condition, no byte limit and no journal entry, as a test's
// setup does, and returns its revision.
func (b *Bucket) Put(key string, value []byte) uint64 {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.lastSeq++
	b.keys[key] = version{value: slices.Clone(value), revision: b.lastSeq}
	return b.lastSeq
}

// Skip raises the stream's last sequence by n with no write, as other subjects' writes would.
func (b *Bucket) Skip(n uint64) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.lastSeq += n
}

// Peek returns key's last version, with no fault applied.
func (b *Bucket) Peek(key string) (rolelease.Entry, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	v, ok := b.keys[key]
	return entryOf(key, v, b.lastSeq), ok
}

// Cut returns a copy of the bucket as it is now.
func (b *Bucket) Cut() BucketCut {
	b.mu.Lock()
	defer b.mu.Unlock()
	return BucketCut{keys: maps.Clone(b.keys), lastSeq: b.lastSeq}
}

// Restore replaces the bucket's contents with cut, as a restore of a backup does: the next write
// takes the sequence after the cut's last.
func (b *Bucket) Restore(cut BucketCut) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.keys, b.lastSeq = maps.Clone(cut.keys), cut.lastSeq
}

// Recreate empties the bucket, and its sequences start again from 1.
func (b *Bucket) Recreate() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.keys, b.lastSeq = map[string]version{}, 0
}

// Lag answers the next reads Get and List calls from cut, as a stale replica would.
func (b *Bucket) Lag(cut BucketCut, reads int) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.lag, b.lagReads = &cut, reads
}

// NotFoundOnce answers the next Get of key with ErrNotFound, live or not.
func (b *Bucket) NotFoundOnce(key string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.notFound[key]++
}

// Unreadable makes the leader list key's subject but fail to read its last message.
func (b *Bucket) Unreadable(key string, unreadable bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.unread[key] = unreadable
}

// LoseNextAnswer lands the next batch or purge and answers it ErrAnswerLost.
func (b *Bucket) LoseNextAnswer() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.loseNext++
}

func entryOf(key string, v version, upTo uint64) rolelease.Entry {
	return rolelease.Entry{Key: key, Value: slices.Clone(v.value), Revision: v.revision, Deleted: v.deleted, UpTo: upTo}
}

func (b *Bucket) readState() (map[string]version, uint64) {
	if b.lag != nil && b.lagReads > 0 {
		b.lagReads--
		cut := b.lag
		if b.lagReads == 0 {
			b.lag = nil
		}
		return cut.keys, cut.lastSeq
	}
	return b.keys, b.lastSeq
}

// Get answers key's last version, or ErrNotFound, or ErrUnreadableSubject.
func (b *Bucket) Get(ctx context.Context, key string) (rolelease.Entry, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.unread[key] {
		return rolelease.Entry{}, rolelease.ErrUnreadableSubject
	}
	if b.notFound[key] > 0 {
		b.notFound[key]--
		return rolelease.Entry{}, rolelease.ErrNotFound
	}
	keys, upTo := b.readState()
	v, ok := keys[key]
	if !ok {
		return rolelease.Entry{}, rolelease.ErrNotFound
	}
	return entryOf(key, v, upTo), nil
}

// Absent is the leader's check of a reading of absence.
func (b *Bucket) Absent(ctx context.Context, key string) (bool, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.unread[key] {
		return false, rolelease.ErrUnreadableSubject
	}
	v, ok := b.keys[key]
	return !ok || v.deleted, nil
}

// List answers the last version of every key that a filter matches, delete markers included,
// ordered by revision. A filter is a key pattern whose token "*" matches one token and whose last
// token ">" matches one or more; no filter matches every key.
func (b *Bucket) List(ctx context.Context, filters ...string) (rolelease.Listing, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	keys, upTo := b.readState()
	listing := rolelease.Listing{Filters: slices.Clone(filters), LastSequence: upTo, Tail: b.lastSeq}
	for key, v := range keys {
		if len(filters) == 0 || slices.ContainsFunc(filters, func(f string) bool { return matchFilter(f, key) }) {
			listing.Entries = append(listing.Entries, entryOf(key, v, upTo))
		}
	}
	slices.SortFunc(listing.Entries, func(x, y rolelease.Entry) int { return cmp.Compare(x.Revision, y.Revision) })
	return listing, nil
}

func matchFilter(filter, key string) bool {
	want, have := strings.Split(filter, "."), strings.Split(key, ".")
	for i, token := range want {
		switch {
		case token == ">" && i == len(want)-1:
			return len(have) > i
		case i >= len(have):
			return false
		case token != "*" && token != have[i]:
			return false
		}
	}
	return len(have) == len(want)
}

// Apply executes batch: every operation lands, each at the next sequence, or none does. A failed
// condition answers ErrConditionFailed and a batch past the byte limit ErrStoreFull.
func (b *Bucket) Apply(ctx context.Context, batch rolelease.Batch) (rolelease.Applied, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if batch.Bucket != b.name {
		return rolelease.Applied{}, fmt.Errorf("leasetest: a batch for bucket %q reached bucket %q", batch.Bucket, b.name)
	}
	if len(batch.Ops) == 0 {
		return rolelease.Applied{}, fmt.Errorf("leasetest: the batch holds no operation")
	}
	if len(batch.Ops) > rolelease.MaxBatchOps {
		return rolelease.Applied{}, fmt.Errorf("leasetest: the batch holds %d operations, and the server takes at most %d", len(batch.Ops), rolelease.MaxBatchOps)
	}
	var added int64
	seen := map[string]bool{}
	for _, op := range batch.Ops {
		if seen[op.Key] {
			return rolelease.Applied{}, fmt.Errorf("leasetest: the batch names key %q twice", op.Key)
		}
		seen[op.Key] = true
		if err := b.holds(op); err != nil {
			return rolelease.Applied{}, err
		}
		if op.Op == rolelease.OpDelete {
			added += MarkerBytes(op.Key)
		} else {
			added += MessageBytes(op.Key, op.Value)
		}
	}
	if b.maxBytes > 0 && b.storedLocked()+added > b.maxBytes {
		return rolelease.Applied{}, fmt.Errorf("%w: %d stored and %d new bytes pass the limit of %d", rolelease.ErrStoreFull, b.storedLocked(), added, b.maxBytes)
	}
	applied := rolelease.Applied{Revisions: make([]uint64, 0, len(batch.Ops))}
	keys := make([]string, 0, len(batch.Ops))
	for _, op := range batch.Ops {
		b.lastSeq++
		b.keys[op.Key] = version{value: slices.Clone(op.Value), revision: b.lastSeq, deleted: op.Op == rolelease.OpDelete}
		applied.Revisions = append(applied.Revisions, b.lastSeq)
		keys = append(keys, op.Key)
	}
	b.journal.land(Landed{Store: b.name, Kinds: slices.Clone(batch.Kinds), Class: batch.Class, Keys: keys, Sequence: b.lastSeq})
	if b.loseNext > 0 {
		b.loseNext--
		return rolelease.Applied{}, rolelease.ErrAnswerLost
	}
	return applied, nil
}

// Purge removes the version of purge's key where its revision is at most purge.Through, and answers alike
// where it removed none. It stores nothing, so no byte limit refuses it.
func (b *Bucket) Purge(ctx context.Context, purge rolelease.Purge) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if purge.Bucket != b.name || purge.Key == "" {
		return fmt.Errorf("leasetest: a purge of %q in bucket %q reached bucket %q", purge.Key, purge.Bucket, b.name)
	}
	if held, ok := b.keys[purge.Key]; ok && held.revision <= purge.Through {
		delete(b.keys, purge.Key)
	}
	class, kinds := purge.Describe()
	b.journal.land(Landed{Store: b.name, Kinds: kinds, Class: class, Keys: []string{purge.Key}, Sequence: b.lastSeq})
	if b.loseNext > 0 {
		b.loseNext--
		return rolelease.ErrAnswerLost
	}
	return nil
}

func (b *Bucket) holds(op rolelease.KeyOp) error {
	current, ok := b.keys[op.Key]
	switch op.Op {
	case rolelease.OpCreate:
		if ok && !current.deleted {
			return fmt.Errorf("%w: %q holds a value at revision %d", rolelease.ErrConditionFailed, op.Key, current.revision)
		}
	case rolelease.OpUpdate, rolelease.OpDelete:
		if current.revision != op.Revision || !ok && op.Op == rolelease.OpUpdate {
			return fmt.Errorf("%w: %q is not at revision %d", rolelease.ErrConditionFailed, op.Key, op.Revision)
		}
	case rolelease.OpPut:
	default:
		return fmt.Errorf("leasetest: %q is no key operation", op.Op)
	}
	return nil
}
