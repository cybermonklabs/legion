package kvwatch

import (
	"iter"
	"maps"
)

type Copy[V any] struct {
	rows      Rows[V]
	entries   map[string]V
	revisions map[string]fence
	marks     marks
	readEpoch uint64
	taken     map[string]uint64
	begun     uint64
}

type fence struct {
	revision       uint64
	decodedCreated int64
}

func decodedFence(entry Entry) fence {
	return fence{revision: entry.Revision, decodedCreated: entry.Created.UnixNano()}
}

type Rows[V any] struct {
	Decode            func(entry Entry) (value V, keep bool, err error)
	DecodesEntryAlone bool
	Stored            func(key string, value, previous V, replaced bool)
	Removed           func(key string, value V)
	Swept             func(key string, value V)
}

type Outcome uint8

const (
	Dropped Outcome = iota
	Fenced
	Applied
)

func NewCopy[V any](rows Rows[V]) Copy[V] {
	return Copy[V]{rows: rows, entries: map[string]V{}, revisions: map[string]fence{}}
}

func (c *Copy[V]) Get(key string) (V, bool) {
	value, ok := c.entries[key]
	return value, ok
}

func (c *Copy[V]) Len() int {
	return len(c.entries)
}

func (c *Copy[V]) All() iter.Seq2[string, V] {
	return maps.All(c.entries)
}

func (c *Copy[V]) Remove(key string) {
	delete(c.entries, key)
}

func (c *Copy[V]) Forget(key string) {
	delete(c.entries, key)
	delete(c.revisions, key)
}

func (c *Copy[V]) FenceLen() int { return len(c.revisions) }

// MaxRevision is the highest revision the copy holds for any key: of the entry it holds, or of the
// removal it keeps, whether the watcher applied it or a writer stored it first.
func (c *Copy[V]) MaxRevision() uint64 {
	var highest uint64
	for _, fence := range c.revisions {
		highest = max(highest, fence.revision)
	}
	return highest
}

func (c *Copy[V]) BeginRead(read Read) {
	c.marks.begin()
	c.readEpoch = read.Epoch
	if read.Recreated {
		clear(c.revisions)
	}
	for key, at := range c.taken {
		if at >= read.StreamRead && c.revisions[key].revision > read.LastSeq {
			c.marks.mark(key)
		}
	}
	c.begun = max(c.begun, read.StreamRead)
	maps.DeleteFunc(c.taken, func(_ string, at uint64) bool { return at <= c.begun })
}

func (c *Copy[V]) Delivered(entry Entry) error {
	c.marks.mark(entry.Key)
	if c.holdsDecoded(entry) {
		return nil
	}
	_, err := c.apply(entry)
	return err
}

func (c *Copy[V]) CompleteRead() {
	removed := c.rows.Swept
	if removed == nil {
		removed = c.rows.Removed
	}
	sweep(&c.marks, c.entries, removed)
	sweep(&c.marks, c.revisions, nil)
	c.marks.end()
}

func (c *Copy[V]) Put(w *Watcher, epoch uint64, key string, value V, revision uint64) Outcome {
	if !c.current(w, epoch, key) {
		return Dropped
	}
	if c.fenced(key, revision) {
		return Fenced
	}
	c.store(key, value, revision)
	c.stamp(w, key)
	return Applied
}

func (c *Copy[V]) Apply(w *Watcher, epoch uint64, entry Entry) (Outcome, error) {
	if !c.current(w, epoch, entry.Key) {
		return Dropped, nil
	}
	outcome, err := c.apply(entry)
	if outcome == Applied {
		c.stamp(w, entry.Key)
	}
	return outcome, err
}

func (c *Copy[V]) Evict(w *Watcher, epoch uint64, key string, revision uint64) Outcome {
	if !c.current(w, epoch, key) {
		return Dropped
	}
	if c.fenced(key, revision) {
		return Fenced
	}
	c.evict(key, revision)
	c.stamp(w, key)
	return Applied
}

func (c *Copy[V]) FenceFor(epoch uint64, key string) uint64 {
	if c.readEpoch != epoch {
		return 0
	}
	return c.revisions[key].revision
}

func (c *Copy[V]) current(w *Watcher, epoch uint64, key string) bool {
	if w.Epoch() != epoch {
		return false
	}
	c.marks.mark(key)
	return true
}

func (c *Copy[V]) stamp(w *Watcher, key string) {
	if at := w.StreamReads(); at > c.begun {
		if c.taken == nil {
			c.taken = map[string]uint64{}
		}
		c.taken[key] = at
	}
}

func (c *Copy[V]) fenced(key string, revision uint64) bool {
	return revision < c.revisions[key].revision
}

func (c *Copy[V]) holdsDecoded(entry Entry) bool {
	fence := c.revisions[entry.Key]
	if entry.Op != OpPut || fence.decodedCreated == 0 || fence != decodedFence(entry) {
		return false
	}
	_, held := c.entries[entry.Key]
	return held
}

func (c *Copy[V]) apply(entry Entry) (Outcome, error) {
	if c.fenced(entry.Key, entry.Revision) {
		return Fenced, nil
	}
	if entry.Op != OpPut {
		c.evict(entry.Key, entry.Revision)
		return Applied, nil
	}
	value, keep, err := c.rows.Decode(entry)
	if err != nil || !keep {
		c.evict(entry.Key, entry.Revision)
		return Applied, err
	}
	c.store(entry.Key, value, entry.Revision)
	if c.rows.DecodesEntryAlone {
		c.revisions[entry.Key] = decodedFence(entry)
	}
	return Applied, nil
}

func (c *Copy[V]) store(key string, value V, revision uint64) {
	if c.entries == nil {
		c.entries = map[string]V{}
	}
	if c.rows.Stored == nil {
		c.entries[key] = value
		c.setRevision(key, revision)
		return
	}
	previous, replaced := c.entries[key]
	c.entries[key] = value
	c.setRevision(key, revision)
	c.rows.Stored(key, value, previous, replaced)
}

func (c *Copy[V]) evict(key string, revision uint64) {
	if value, ok := c.entries[key]; ok {
		delete(c.entries, key)
		if c.rows.Removed != nil {
			c.rows.Removed(key, value)
		}
	}
	c.setRevision(key, revision)
}

func (c *Copy[V]) setRevision(key string, revision uint64) {
	if c.revisions == nil {
		c.revisions = map[string]fence{}
	}
	c.revisions[key] = fence{revision: revision}
}
