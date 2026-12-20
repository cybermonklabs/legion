package kvwatch

import (
	"iter"
	"maps"
)

// Copy is one cache's in-memory copy of its bucket: its entries, the revision fence that keeps a
// delayed result from undoing a newer one, the marks of the read under way and the epoch whose
// revision space the fence belongs to. It is the whole of the read protocol (Cache) and of the
// write sites, so a cache keeps none of that state itself: the hooks it hands its watcher call
// BeginRead, Delivered, CompleteRead and CleanupFences, and each result of a KV call it makes
// reaches the copy through Put, Apply or Evict, which drop a result of an earlier epoch and mark
// the key of every other before they compare the fence. No write site can take a result without
// marking it, or mark one it drops.
//
// The fence forgets a key the bucket deleted once the copy is complete through the marker that
// deleted it (CleanupFences), so it does not grow with every key a bucket ever deleted. A local
// result for a key the fence holds nothing for, at or below the revision the copy is complete
// through, is one of such a key, older than its marker, and is refused as the fence would have
// refused it (forgotten).
//
// A Copy has no lock of its own: the cache calls every method under the mutex that guards
// whatever else it keeps per key (a session's last heartbeat, its expiry), and its hooks take that
// mutex too. The write sites read the watcher's epoch under it, which the lock order allows: the
// cache's mutex, then the watcher's (Cache).
type Copy[V any] struct {
	rows      Rows[V]
	entries   map[string]V
	revisions map[string]uint64
	marks     marks
	// epoch is the revision space the fence, the fences waiting to be forgotten (pending) and the
	// gap evidence (taken) belong to: the epoch of the latest read begun, or a newer one a write
	// site took a result through before that epoch's read began (enter).
	epoch uint64
	// taken holds, for each key a write site applied after a read of the stream had begun and
	// before that read's BeginRead, while a watch setup was under way, the watcher's stream-read
	// count at the take (Watcher.StreamReads); begun is the latest Read.StreamRead a BeginRead has
	// seen. A take with no read in that gap, and one the fence dropped, records nothing (stamp).
	taken map[string]uint64
	begun uint64
	// pending holds, for each key the copy holds no entry for whose fence it may forget, the
	// fence's revision: a key a record or an Evict removed, and each such key a completed whole
	// read left. CleanupFences forgets one once the copy is complete through that revision, the key
	// is still absent and its fence unchanged; an entry stored for the key, or a new revision
	// space, takes it out.
	pending map[string]uint64
}

// Rows is how one copy turns a record into its entry, and what the cache that keeps it records
// beside its entries when one is stored or removed. The copy calls each under the cache's mutex.
type Rows[V any] struct {
	// Decode turns a put record into the entry the copy keeps for its key. keep false with a nil
	// error removes the key as a delete marker does: the cache keeps no entry for that record. An
	// error, a value it cannot decode, removes the key as well and is returned for the caller to
	// log.
	Decode func(entry Entry) (value V, keep bool, err error)
	// Stored, when not nil, follows every entry the copy stores.
	Stored func(key string, value V)
	// Removed, when not nil, is handed every entry the copy removes for the bucket's sake: by a
	// record or an Evict that passed the fence, and by a completed read that found no evidence of
	// it when Swept is nil. Remove and Forget, the cache's own removals, call neither hook.
	Removed func(key string, value V)
	// Swept, when not nil, is handed in place of Removed each entry a completed read removes for
	// lack of evidence.
	Swept func(key string, value V)
}

// Outcome is what became of a KV call's result handed to a copy (Put, Apply, Evict).
type Outcome uint8

const (
	// Dropped is a result through a handle of an earlier epoch (Watcher.Handle), from a bucket
	// since recreated. It reaches nothing and marks nothing: its revision would fence out the new
	// bucket's, which number from 1 again, and the new bucket's read delivers what it holds for the
	// key.
	Dropped Outcome = iota
	// Fenced is a result of the current epoch, whose key it marked for the read under way, at a
	// revision older than the one the copy holds for that key: the copy is left as it was.
	Fenced
	// Applied is a result of the current epoch that marked its key and that the copy took.
	Applied
)

// NewCopy returns an empty copy that takes its records through rows.
func NewCopy[V any](rows Rows[V]) Copy[V] {
	return Copy[V]{rows: rows, entries: map[string]V{}, revisions: map[string]uint64{}}
}

// Get answers the entry the copy holds for key.
func (c *Copy[V]) Get(key string) (V, bool) {
	value, ok := c.entries[key]
	return value, ok
}

// Len is the number of entries the copy holds.
func (c *Copy[V]) Len() int {
	return len(c.entries)
}

// All yields every entry the copy holds, in no order. The loop may Remove the entry it is handed.
func (c *Copy[V]) All() iter.Seq2[string, V] {
	return maps.All(c.entries)
}

// Remove takes key's entry out of the copy for a reason of the cache's own, such as an expiry the
// bucket never delivers; the cache records beside it what it records for that reason, so Remove
// does not call Rows.Removed. The fence keeps key's revision: no record removed it, so a delayed
// one older than that revision is still fenced out.
func (c *Copy[V]) Remove(key string) {
	delete(c.entries, key)
}

// Forget takes key out of the copy and out of its fence, for a key the cache knows needs no fence
// entry: one whose record the bucket's MaxAge expired, for which the cache drops the entry it
// holds (the server removed that record and every earlier revision of the key with it, so no
// older result is still on its way), and a CI verify request its caller deleted, or found gone, at
// the revision the copy holds (cistore.VerifyWatch). Keeping the entry would hold one for every
// such key until a completed read of the bucket swept them. A key a delete or purge marker removed
// is forgotten instead once the copy is complete through the marker (CleanupFences). Like Remove,
// it does not call Rows.Removed.
func (c *Copy[V]) Forget(key string) {
	delete(c.entries, key)
	delete(c.revisions, key)
	delete(c.pending, key)
}

// FenceLen is how many keys the fence holds a revision for: each key the copy holds, and each key a
// delete removed, until a completed read of the bucket sweeps it, the copy is complete through its
// marker (CleanupFences), or Forget drops it. No production path reads it. It is exported because
// each store's cache adapter hands it to the fence-bound tests in other packages, which prove that
// the fence does not grow with deleted keys.
func (c *Copy[V]) FenceLen() int { return len(c.revisions) }

// BeginRead starts a read of the bucket (Cache.BeginRead) in the read's epoch. The first read of a
// new revision space (Read.Recreated: a recreated bucket, or a stream that went back) takes the copy
// into that space (enter), unless a write site took it there first: no fence, no fence waiting to
// be forgotten and no gap evidence of the old space, so the new space's lower revisions are taken.
// Every entry stays. A whole read starts a fresh set of marks; a resumed read, whose completion
// removes nothing, ends any marks an interrupted whole read left and starts none.
//
// A whole read's marks start with every key a write site applied (Put, Apply, Evict) once the
// read's stream read had begun (Read.StreamRead), at a revision past the last sequence that stream
// read found (Read.LastSeq): a write-through, read-through or delete whose record the bucket stored
// after that read of the stream, and which reached the copy before this call. One the watcher's
// snapshot holds, the scan delivers anyway; one stored after the snapshot, the watcher delivers
// only after its scan's end. Without its mark, the sweep that completes the read would remove a
// row the bucket holds, until that update arrived, or until the next read when the connection
// ended first.
//
// The marks go by when the copy applied a key, not by its revision alone, and a take the fence
// dropped counts for nothing, since the revision the fence holds is not that take's. A key the
// copy took before the stream read at a revision past its last sequence is one the bucket's
// sequence space no longer reaches - a JetStream restore keeps the stream's creation time, so the
// watch sees no recreated bucket - and the read removes it, and its fence, if it does not find it,
// as it removes any key it does not find; the restored bucket's own record then reaches the copy
// when the watcher delivers it. Three gaps are still removed until their record arrives: a take
// through a handle of the old revision space before the new space's first read, whose evidence
// entering the new space dropped (a take through the new space's handle in that gap is the new
// space's own evidence, which entering kept); a record the replaced watcher delivered in the gap
// (Delivered takes no stream-read count); and, of two watches that overlap, every take after the
// earlier watch's stream read that its snapshot lacks, when the earlier one installs last, since
// the later one's BeginRead has already dropped those takes' counts. Both kinds of read retire the
// takes their stream read consumed.
func (c *Copy[V]) BeginRead(read Read) {
	if read.Resumed {
		c.marks.end()
	} else {
		c.marks.begin()
	}
	c.enter(read.Epoch)
	if !read.Resumed {
		for key, at := range c.taken {
			if at >= read.StreamRead && c.revisions[key] > read.LastSeq {
				c.marks.mark(key)
			}
		}
	}
	c.begun = max(c.begun, read.StreamRead)
	maps.DeleteFunc(c.taken, func(_ string, at uint64) bool { return at <= c.begun })
}

// Delivered takes one record the current read delivered (Cache.Apply). Its key is marked before
// the fence is compared, so a delivered value older than a local write still keeps the key
// through the sweep. A delivery is the watch's own, never held to the rule of a forgotten key: the
// watcher delivers what the bucket holds. A marker the fence refuses forgets nothing. The error is
// a value Rows.Decode could not decode, for the caller to log.
func (c *Copy[V]) Delivered(entry Entry) error {
	c.marks.mark(entry.Key)
	_, err := c.apply(entry)
	return err
}

// CompleteRead completes read (Cache.CompleteRead). A whole read removes every entry and fence
// entry it found no evidence of, handing each removed entry to Rows.Swept when set, or Rows.Removed
// otherwise: the bucket no longer holds those keys. Each key it leaves a fence entry for and no
// entry waits to be forgotten (CleanupFences) until the revision the copy is complete through
// reaches its fence. A resumed read marked nothing and removes nothing.
func (c *Copy[V]) CompleteRead(read Read) {
	if read.Resumed {
		return
	}
	removed := c.rows.Swept
	if removed == nil {
		removed = c.rows.Removed
	}
	sweep(&c.marks, c.entries, removed)
	sweep(&c.marks, c.revisions, nil)
	c.marks.end()
	for key, revision := range c.revisions {
		if _, held := c.entries[key]; !held {
			c.queue(key, revision)
		}
	}
}

// CleanupFences forgets the fence of each key waiting for it (pending) that the copy is now
// complete through (Cache.CleanupFences): the key is still absent, its fence holds the revision it
// was queued at, and the watcher's complete-through revision in the copy's revision space has
// reached it. A delayed local result for the key at or below that revision is refused from then on
// as the fence would have refused it (forgotten), and the watch delivers no record of the key at a
// lower revision again. It forgets nothing while a watch setup is under way, whose stream read may
// precede a local delete the read must not lose, nor while a whole read collects marks, whose
// sweep and gap evidence still name the key; with no setup left it drops the gap evidence no read
// can consume any more (taken), even while marks hold the fences back.
//
// The cache calls it under its own mutex, and the watcher calls the cache's hook outside its own
// lock, so it takes the watcher's read lock once for the whole pass and reads the watcher's
// fields directly: an accessor that read-locks again could wait behind a queued writer for good.
// With no fence waiting (pending) and no gap evidence (taken) it returns before that lock, since
// the pass would change nothing.
func (c *Copy[V]) CleanupFences(w *Watcher) {
	if len(c.pending) == 0 && len(c.taken) == 0 {
		return
	}
	w.mu.RLock()
	defer w.mu.RUnlock()
	if w.watching > 0 {
		return
	}
	clear(c.taken)
	if c.marks.active || len(c.pending) == 0 || c.epoch != w.epoch || w.throughEpoch != w.epoch {
		return
	}
	for key, revision := range c.pending {
		if _, held := c.entries[key]; held || c.revisions[key] != revision {
			delete(c.pending, key)
			continue
		}
		if revision <= w.through {
			delete(c.revisions, key)
			delete(c.pending, key)
		}
	}
}

// Put takes value, written for key at revision through a handle of epoch (Watcher.Handle): a
// write-through, or a read-through the cache decoded itself. A result the fence holds an older
// revision of, or none of at or below the revision the copy is complete through (forgotten), is
// Fenced and leaves the copy and its fence as they were.
func (c *Copy[V]) Put(w *Watcher, epoch uint64, key string, value V, revision uint64) Outcome {
	through, ok := c.current(w, epoch, key)
	if !ok {
		return Dropped
	}
	if c.fenced(key, revision) || c.forgotten(key, revision, through) {
		return Fenced
	}
	c.store(key, value, revision)
	c.stamp(w, key)
	return Applied
}

// Apply takes entry, a record of the bucket read through a handle of epoch, as a delivered record
// is taken: a read-through, or a key's latest record read back after a delete. A record of a key
// the fence holds nothing for, at or below the revision the copy is complete through, is Fenced
// (forgotten). The error is a value Rows.Decode could not decode, for the caller to log; a record
// the fence drops is not decoded.
func (c *Copy[V]) Apply(w *Watcher, epoch uint64, entry Entry) (Outcome, error) {
	through, ok := c.current(w, epoch, entry.Key)
	if !ok {
		return Dropped, nil
	}
	if c.forgotten(entry.Key, entry.Revision, through) {
		return Fenced, nil
	}
	outcome, err := c.apply(entry)
	if outcome == Applied {
		c.stamp(w, entry.Key)
	}
	return outcome, err
}

// Evict removes key at revision for a delete made through a handle of epoch whose own record the
// cache could not read back. A delete of a key the fence holds nothing for, at or below the
// revision the copy is complete through, is Fenced and sets no fence (forgotten).
func (c *Copy[V]) Evict(w *Watcher, epoch uint64, key string, revision uint64) Outcome {
	through, ok := c.current(w, epoch, key)
	if !ok {
		return Dropped
	}
	if c.fenced(key, revision) || c.forgotten(key, revision, through) {
		return Fenced
	}
	c.evict(key, revision)
	c.stamp(w, key)
	return Applied
}

// FenceFor is the revision the fence holds for key, for a delete about to be made through a handle
// of epoch, and 0 when the fence belongs to another revision space: between a watch moving the
// epoch and the copy entering it (enter), the fence still holds the old space's revisions, and once
// the copy entered it, a handle of an earlier space reads none of the new one's.
func (c *Copy[V]) FenceFor(epoch uint64, key string) uint64 {
	if c.epoch != epoch {
		return 0
	}
	return c.revisions[key]
}

// current reports whether a result through a handle of epoch may reach the copy, with the revision
// the copy is complete through in that epoch, and marks key for the read under way when it may. A
// result through the epoch a watch has just installed, before that epoch's read began, takes the
// copy into its revision space first (enter), so the old space's fence does not judge it.
func (c *Copy[V]) current(w *Watcher, epoch uint64, key string) (through uint64, ok bool) {
	now, through := w.resultBound()
	if now != epoch {
		return 0, false
	}
	c.enter(epoch)
	c.marks.mark(key)
	return through, true
}

// enter takes the copy into the revision space of epoch when epoch is newer than the fence's. The
// old space's fence, its fences waiting to be forgotten and its gap evidence name revisions the new
// space numbers afresh, so all three go and the new space's lower revisions are taken; every entry
// stays, for the new space's first whole read to sweep. BeginRead enters its read's epoch, and each
// write site the epoch of the handle it took a result through, which can come first: a watch
// installs a new epoch before it hands the cache that epoch's read, and a result through the new
// epoch's handle in between is the new space's own, kept, fenced and stamped as evidence for that
// read (stamp), which entering again does not clear.
func (c *Copy[V]) enter(epoch uint64) {
	if epoch <= c.epoch {
		return
	}
	c.epoch = epoch
	clear(c.revisions)
	clear(c.pending)
	clear(c.taken)
}

// forgotten reports whether a local result for key at revision is one of a key whose fence the copy
// forgot, or never needed: the fence holds nothing for the key, and the copy is complete through
// revision, so it applied that record or a later one of the key, and a later one removed it.
func (c *Copy[V]) forgotten(key string, revision, through uint64) bool {
	_, fenced := c.revisions[key]
	return !fenced && revision <= through
}

// stamp records key, which a write site has just applied, for the read whose stream read has begun
// and which has not begun yet (BeginRead), with the watcher's stream-read count, while a watch setup
// is under way that can still install it. A take with no such read records nothing.
func (c *Copy[V]) stamp(w *Watcher, key string) {
	if at, live := w.setupStamp(); live && at > c.begun {
		if c.taken == nil {
			c.taken = map[string]uint64{}
		}
		c.taken[key] = at
	}
}

// fenced reports whether the fence drops a result for key at revision: the copy already took a
// higher revision of it in the current epoch.
func (c *Copy[V]) fenced(key string, revision uint64) bool {
	return revision < c.revisions[key]
}

// apply takes one record whose key is already marked: one the fence drops leaves the copy as it
// is, undecoded; a put the cache keeps is stored; and a delete or purge marker, a put the cache
// does not keep and one it cannot decode remove the key.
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
	return Applied, nil
}

func (c *Copy[V]) store(key string, value V, revision uint64) {
	if c.entries == nil {
		c.entries = map[string]V{}
	}
	c.entries[key] = value
	c.setRevision(key, revision)
	delete(c.pending, key)
	if c.rows.Stored != nil {
		c.rows.Stored(key, value)
	}
}

// evict removes key's entry at revision and queues its fence to be forgotten once the copy is
// complete through revision (CleanupFences).
func (c *Copy[V]) evict(key string, revision uint64) {
	if value, ok := c.entries[key]; ok {
		delete(c.entries, key)
		if c.rows.Removed != nil {
			c.rows.Removed(key, value)
		}
	}
	c.setRevision(key, revision)
	c.queue(key, revision)
}

// queue has key's fence, at revision, wait to be forgotten (pending).
func (c *Copy[V]) queue(key string, revision uint64) {
	if c.pending == nil {
		c.pending = map[string]uint64{}
	}
	c.pending[key] = revision
}

func (c *Copy[V]) setRevision(key string, revision uint64) {
	if c.revisions == nil {
		c.revisions = map[string]uint64{}
	}
	c.revisions[key] = revision
}
