package redeliver

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/memorybudget"
)

const validatorKey = "validator"

const (
	// validatorBytes bounds what the kept answers charge: memorybudget.Ceiling, 1 GiB, the most
	// main's Dispatch kept of its conditional reads (main's githubapp.conditionalReadsBound,
	// memorybudget.Share(limit, 64 MiB, Ceiling), 256 MiB for a 4 GiB task), a bound main's listing
	// pages shared with every other conditional read of its process.
	validatorBytes = memorybudget.Ceiling
	// validatorEntryBytes is what each kept answer charges beside its read key and its bytes, as
	// main's conditionalEntrySize charged each answer it kept (main's conditionalEntryBytes).
	validatorEntryBytes = 256
	// validatorPages bounds the pages kept. Main charged each page it kept its whole answer plus
	// its key and conditionalEntryBytes, about 356 bytes (main's conditionalEntrySize), and the
	// index charges each page the same (githubapp.DurableCharge), within validatorBytes, main's
	// largest budget. Where a Save would keep more pages than this, it evicts the page used least
	// recently of those that charge at most validatorBytes/validatorPages, 16 KiB (place): the pages
	// kept charge at most validatorBytes, so more than validatorPages of them cannot all charge more,
	// and such a page is always there. Each page the sweep reads but a listing's last holds 100
	// deliveries, over 25 KiB of JSON, so the count never evicts a full page, whatever pages share
	// the bucket. Named limit: a listing's last page, partly filled, charges less, so the count can
	// evict such a page that main's cache would still have held: past 65,536 kept pages, at most 1
	// charged full GET per evicted partly-filled last page at its next read, on the listing's App
	// JWT (TestAPartlyFilledLastPageEvictedAtThePageCeilingIsReadInFull,
	// TestTheCountEvictsAPartlyFilledPageBeforeAFullOneUsedLessRecently).
	validatorPages = 1 << 16
	// validatorPartBytes bounds the share of a value one key holds, well within the NATS server's
	// max payload, 1 MiB by default; the bucket sets no max value size of its own.
	validatorPartBytes = 256 << 10
	// validatorParts bounds the keys one kept answer takes: 2 MiB in all, past any answer the
	// client's conditional reads keep (a body of at most 1 MiB, with its headers), packed.
	validatorParts = 8
	// validatorIndexEntryBytes is the size of a page's entry in the index: its ID, its charge, the
	// revision of its first key and the minute of its last Save.
	validatorIndexEntryBytes = 8 + 4 + 8 + 4
	// validatorIndexParts bounds the keys of the index, which names at most validatorPages pages.
	validatorIndexParts = (1 + validatorPages*validatorIndexEntryBytes + validatorPartBytes - 1) / validatorPartBytes
	// validatorIndexVersion is 4 since an entry charges its page as main charged it; an index of an
	// earlier version reads as none, which the next Save replaces.
	validatorIndexVersion = 4
	// validatorIndexTries bounds the writes of the index one Save makes: its first and at most 3
	// more, each after another writer's index write won the compare-and-set, over the index read
	// again.
	validatorIndexTries = 1 + 3
	// validatorRefreshAge is how old a kept answer may be at a Load before the Load saves it again,
	// the same answer with fresh keys, so that a page GitHub keeps answering 304, which saves
	// nothing, is not removed by the bucket's TTL, 72 hours (topology/topology.go). Named limit: a
	// page no Load reads in the 71 hours between validatorRefreshAge and that TTL after its last
	// Save loses its answer to the TTL, so the listener sends at most 1 charged full GET per page
	// after 71 h without a read, where main's memory kept the answer for the life of its process.
	validatorRefreshAge = time.Hour
)

var errValidatorTooLarge = errors.New("the value is larger than the bucket keeps")

// ListingValidator keeps the answer GitHub gave each page of the App webhook's delivery listing
// that a sweep reads, with its ETag, in the bucket open opens, for the client's conditional reads
// (githubapp.ConditionalReads.KeepDurably). A listener started later then sends each such page with
// the kept ETag, and GitHub answers an unchanged page with a 304, which does not count against the
// App's rate limit, as main's Dispatch, which ran the sweep, kept every page's answer in memory.
//
// Each page's answer is kept under hook's key validator.<page>, where page is the hex of the first
// 8 bytes of the SHA-256 of the page's read key, and, past validatorPartBytes, under
// validator.<page>.<gen>.<part>, at most validatorParts keys a page, where gen is the hex of the
// answer's generation, 8 random bytes each Save draws. The first key holds the read key, the count
// of keys, the generation, the time of the Save and the SHA-256 of the whole answer, so a page
// another read key shares an ID with, or an answer whose later keys a newer Save deleted between a
// Load's reads, loads as no answer. The index, under hook's key validator and, past
// validatorPartBytes, validator.index.<gen>.<part>, names each page kept with its charge, what
// main charged the answer it kept (githubapp.DurableCharge: the answer unpacked, its key and
// validatorEntryBytes; a value the client did not pack charges its own length in place of the
// answer's), the revision of its first key and the minute of its last Save; the pages are named
// most recently used first. A Save puts the pages loaded since the last Save first, the newest
// first, and the page it saves before them, then keeps the longest run of pages from the front
// within validatorBytes charged, as main's byte LRU kept, and, past validatorPages pages, evicts
// of those the page used least recently that charges at most validatorBytes/validatorPages (place,
// validatorPages), and deletes the keys of the pages it evicts: so it evicts a page the last sweep
// read only where the pages used since charge past validatorBytes, past what main's cache kept, or
// past the count, a partly filled last page alone. It drops from the index, with no delete, each
// page last saved more than 72 hours ago, whose keys the bucket's TTL has removed
// (topology/topology.go).
//
// Compare-and-set: a Save is made over last, the revision of the page's first key its caller last
// loaded or saved, 0 for none (githubapp.DurableRead). It writes the later keys of its own
// generation first, then the first key, created where last is 0 and otherwise updated only at
// revision last; only where that write wins does it delete the later keys of the answer it
// replaced, and only then does it write the index, naming the page at the revision its first
// key's write answered. Where the first key is no longer at last, because another process saved
// the page since, the bucket answers a conflict, and the Save keeps nothing and writes no index: it
// deletes the later keys it wrote and answers an error that wraps githubapp.ErrDurableSaveStale.
// So an answer saved from a read older than another process's Save never replaces any key of the
// newer answer, and, since the client adopts only an answer of a revision newer than the one it
// last loaded or saved, neither the store nor a process's memory goes back to the older answer. A
// later key's write that fails deletes the later keys the Save wrote, which no first key names. A
// first key's write that answers another error, whose outcome is unknown, is read back: where the
// key holds the Save's generation the write landed and the Save goes on; otherwise the Save
// deletes nothing, since the write may yet land and name its later keys, and answers the error. A
// Load takes an answer only where every key it names holds it whole: a later key missing, or one
// short, or a value whose SHA-256 is not the first key's, loads as no answer.
//
// The index is written the same way, over the revision the Save read: where another writer's
// index write wins first, the Save reads the index again and places its page in that one, at most
// validatorIndexTries writes; where that index already names the page at a later revision, a
// later Save's, it keeps that entry. A Save whose index write fails deletes the first key it wrote,
// by compare-and-set over the revision it wrote, and its later keys, so that no page lives that the
// index does not name; where those deletes are made, it then writes the index without the page,
// the same way, where the index names the page at that revision or an earlier one, whose keys are
// gone, the answer the Save replaced among them. An eviction reads the evicted page's first key and
// deletes the page's keys only where that key is still at the revision the index names, by
// compare-and-set over it, so a page another process saved since the index was read keeps its
// keys. So the index names each page's live answer, at the revision it holds, and the pages it
// names are the pages the bucket keeps, but for the keys and entries a failure leaves (the named
// limits).
//
// Bounds: at most validatorPages pages and validatorBytes charged, in at most validatorIndexParts+
// validatorPages+validatorBytes/validatorPartBytes live keys (69,639) between Saves, each value at
// most validatorPartBytes plus its head. Each Load reads the page's keys: at most validatorParts
// reads, 1 for an answer of one key, and no other. Each Save reads the page's first key; writes the
// page's keys, at most validatorParts, and reads the first key back where its write's outcome is
// unknown; deletes the later keys of the answer it replaced, or, where it loses, those it wrote,
// each key at most once after its write; reads the index, at most validatorIndexParts reads (1 for
// at most 10,922 pages), and writes it, at most validatorIndexParts writes, at most
// validatorIndexTries times, or, where that fails, deletes the page's keys and reads and writes
// the index again as many times, without the page; and reads the first key of each page evicted
// and deletes its keys, at most validatorParts each. For pages of one key, at
// most 10,922 of them, with no other writer, a Load is 1 read and a Save 2 reads and 2 writes, so a
// sweep that reads P pages and saves S of them makes P+2*S reads and 2*S writes of these keys. It
// keeps in memory the IDs of the pages loaded since its last Save, at most validatorPages.
//
// Refresh: a Load that finds a page's answer saved validatorRefreshAge ago or more saves it again,
// over the revision it read, the same answer under fresh keys, before the client sends the page's
// conditional read, so that an answer GitHub keeps confirming with 304s, which save nothing
// (githubapp.KeepDurably), outlives the bucket's TTL as main's memory did. It sends GitHub nothing.
// A refresh is a Save of the first key the Load read: typically 1 read and 2 writes, at most the
// Save bounds above; it happens at most once per page per validatorRefreshAge, so a sweep that
// reads P pages makes at most P refreshes, and a page read every sweep at most one an hour. A
// refresh that fails leaves the answer loaded, and the next Load tries again.
//
// Named limits: a page no Load reads in the 71 hours between validatorRefreshAge and the bucket's
// 72-hour TTL after its last Save loses its answer to the TTL, and its next read is answered in
// full: at most 1 charged full GET per page after 71 h without a read. After a restart the pages
// the last process loaded since its last Save keep the places its last Save gave them, which
// matters only past the bounds. A Save whose index write another writer overtakes
// validatorIndexTries times, or fails, keeps nothing; where its index write without the page fails
// too, the index names the page, whose keys are gone, until a Save of the page replaces the entry,
// an eviction drops it or 72 hours pass, holding one place and its charge, so at the bounds a Save
// may evict one page more in its stead. Keys a writer could not delete, because it stopped
// mid-Save or the delete failed, and the later keys of a first key's write whose outcome was
// unknown and that did not land, stay until the TTL. The handle open answers is kept until a read
// or write of it fails.
func ListingValidator(open func(context.Context) (bus.KeyValue, error), hook string) githubapp.DurableRead {
	return &listingValidator{open: open, key: (&Sweeper{Hook: hook}).key(validatorKey), maxPages: validatorPages, maxBytes: validatorBytes,
		refreshAge: validatorRefreshAge, now: time.Now}
}

type listingValidator struct {
	open     func(context.Context) (bus.KeyValue, error)
	key      string
	maxPages int
	maxBytes int64
	// refreshAge is validatorRefreshAge, and now the clock a save's time is read from.
	refreshAge time.Duration
	now        func() time.Time

	mu     sync.Mutex
	kv     bus.KeyValue
	opened bool
	// used names the pages loaded since the last Save, oldest first (use), which that Save moves to
	// the front of the index so that a page read unchanged keeps its place.
	used []uint64
}

// validatorEntry is a page the index names: its ID (readID), its charge, the revision of its first
// key, as the Save that wrote it answered, and the minute of its last Save.
type validatorEntry struct {
	page     uint64
	charge   uint32
	revision uint64
	savedAt  uint32
}

func readID(read string) uint64 {
	sum := sha256.Sum256([]byte(read))
	return binary.BigEndian.Uint64(sum[:8])
}

func minuteOf(at time.Time) uint32 { return uint32(at.Unix() / 60) }

// newGeneration draws the generation of the value a Save writes, which names its later keys, so
// that no two Saves write one later key.
func newGeneration() (uint64, error) {
	var drawn [8]byte
	if _, err := rand.Read(drawn[:]); err != nil {
		return 0, fmt.Errorf("draw the generation of the listing's validator: %w", err)
	}
	return binary.BigEndian.Uint64(drawn[:]), nil
}

// partKeys names the keys of a kept value: its first key at part 0, whatever its generation, and
// each later key under its generation.
type partKeys func(gen uint64, part int) string

func generationText(gen uint64) string {
	return hex.EncodeToString(binary.BigEndian.AppendUint64(nil, gen))
}

func (v *listingValidator) pageKeys(page uint64) partKeys {
	base := v.key + "." + hex.EncodeToString(binary.BigEndian.AppendUint64(nil, page))
	return func(gen uint64, part int) string {
		if part == 0 {
			return base
		}
		return base + "." + generationText(gen) + "." + strconv.Itoa(part)
	}
}

func (v *listingValidator) indexKeys(gen uint64, part int) string {
	if part == 0 {
		return v.key
	}
	return v.key + ".index." + generationText(gen) + "." + strconv.Itoa(part)
}

func (v *listingValidator) bucket(ctx context.Context) (bus.KeyValue, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.opened {
		return v.kv, nil
	}
	kv, err := v.open(ctx)
	if err != nil {
		return bus.KeyValue{}, fmt.Errorf("open the webhook redelivery bucket for the listing's validators: %w", err)
	}
	v.kv, v.opened = kv, true
	return kv, nil
}

func (v *listingValidator) forget() {
	v.mu.Lock()
	v.kv, v.opened = bus.KeyValue{}, false
	v.mu.Unlock()
}

func (v *listingValidator) use(page uint64) {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.used = slices.DeleteFunc(v.used, func(used uint64) bool { return used == page })
	if len(v.used) >= v.maxPages {
		v.used = slices.Delete(v.used, 0, len(v.used)-v.maxPages+1)
	}
	v.used = append(v.used, page)
}

func (v *listingValidator) takeUsed() []uint64 {
	v.mu.Lock()
	defer v.mu.Unlock()
	used := v.used
	v.used = nil
	return used
}

// get reads key, answering a nil value where the bucket holds none.
func (v *listingValidator) get(ctx context.Context, kv bus.KeyValue, key string) ([]byte, uint64, error) {
	entry, err := kv.GetWithin(ctx, key)
	if errors.Is(err, nats.ErrKeyNotFound) {
		return nil, 0, nil
	}
	if err != nil {
		v.forget()
		return nil, 0, fmt.Errorf("read the listing's validator %s: %w", key, bucketErr(err))
	}
	if entry.Operation() != nats.KeyValuePut {
		return nil, entry.Revision(), nil
	}
	return entry.Value(), entry.Revision(), nil
}

func (v *listingValidator) put(ctx context.Context, kv bus.KeyValue, key string, value []byte) (uint64, error) {
	revision, err := kv.PutWithin(ctx, key, value)
	if err != nil {
		v.forget()
		return 0, fmt.Errorf("write the listing's validator %s: %w", key, bucketErr(err))
	}
	return revision, nil
}

// swap writes value under key by compare-and-set over last: it creates key where last is 0 and
// otherwise writes it only while the bucket holds revision last of it. Where the bucket holds
// another revision it answers an error that wraps githubapp.ErrDurableSaveStale.
func (v *listingValidator) swap(ctx context.Context, kv bus.KeyValue, key string, value []byte, last uint64) (uint64, error) {
	var revision uint64
	var err error
	if last == 0 {
		revision, err = kv.CreateWithin(ctx, key, value)
	} else {
		revision, err = kv.UpdateWithin(ctx, key, value, last)
	}
	switch {
	case bus.IsCASConflict(err):
		return 0, fmt.Errorf("%w: the listing's validator %s is no longer at revision %d", githubapp.ErrDurableSaveStale, key, last)
	case err != nil:
		v.forget()
		return 0, fmt.Errorf("write the listing's validator %s: %w", key, bucketErr(err))
	}
	return revision, nil
}

func (v *listingValidator) remove(ctx context.Context, kv bus.KeyValue, key string) error {
	if err := kv.DeleteWithin(ctx, key); err != nil && !errors.Is(err, nats.ErrKeyNotFound) {
		v.forget()
		return fmt.Errorf("delete the listing's validator %s: %w", key, bucketErr(err))
	}
	return nil
}

// removeAt deletes key where the bucket still holds revision of it, and reports whether it did.
func (v *listingValidator) removeAt(ctx context.Context, kv bus.KeyValue, key string, revision uint64) (bool, error) {
	err := kv.DeleteWithin(ctx, key, jetstream.LastRevision(revision))
	switch {
	case err == nil:
		return true, nil
	case bus.IsCASConflict(err), errors.Is(err, nats.ErrKeyNotFound):
		return false, nil
	}
	v.forget()
	return false, fmt.Errorf("delete the listing's validator %s at revision %d: %w", key, revision, bucketErr(err))
}

// splitParts splits value into the values of at most limit keys: the first holds read, the count
// of keys, gen, savedAt in Unix milliseconds and the SHA-256 of value, then value's first
// validatorPartBytes; each later key holds value's next validatorPartBytes.
func splitParts(read string, value []byte, limit int, gen uint64, savedAt time.Time) ([][]byte, error) {
	count := max(1, (len(value)+validatorPartBytes-1)/validatorPartBytes)
	if count > limit {
		return nil, fmt.Errorf("%w: %d bytes, past %d keys of %d", errValidatorTooLarge, len(value), limit, validatorPartBytes)
	}
	digest := sha256.Sum256(value)
	head := binary.AppendUvarint(nil, uint64(len(read)))
	head = append(head, read...)
	head = binary.AppendUvarint(head, uint64(count))
	head = binary.BigEndian.AppendUint64(head, gen)
	head = binary.AppendUvarint(head, uint64(max(savedAt.UnixMilli(), 0)))
	head = append(head, digest[:]...)
	parts := make([][]byte, count)
	for i := range count {
		part := value[min(i*validatorPartBytes, len(value)):min((i+1)*validatorPartBytes, len(value))]
		if i == 0 {
			part = append(head, part...)
		}
		parts[i] = part
	}
	return parts, nil
}

// cutHead reads a first key's value: the read it keeps, its count of keys, the generation of its
// later keys, when it was saved, the SHA-256 of the whole value and the first key's share of it.
func cutHead(head []byte, limit int) (read string, count int, gen uint64, savedAt time.Time, digest [sha256.Size]byte, data []byte, ok bool) {
	length, n := binary.Uvarint(head)
	if n <= 0 || length > uint64(len(head)-n) {
		return "", 0, 0, savedAt, digest, nil, false
	}
	read, head = string(head[n:n+int(length)]), head[n+int(length):]
	parts, n := binary.Uvarint(head)
	if n <= 0 || parts < 1 || parts > uint64(limit) || len(head)-n < 8 {
		return "", 0, 0, savedAt, digest, nil, false
	}
	gen, head = binary.BigEndian.Uint64(head[n:]), head[n+8:]
	millis, n := binary.Uvarint(head)
	if n <= 0 || millis > 1<<50 || len(head)-n < sha256.Size {
		return "", 0, 0, savedAt, digest, nil, false
	}
	head = head[n:]
	copy(digest[:], head[:sha256.Size])
	return read, int(parts), gen, time.UnixMilli(int64(millis)), digest, slices.Clone(head[sha256.Size:]), true
}

// keptValue is what readParts read of a value's keys: the value, nil where the first key holds
// none, holds another read's, or the keys do not hold it whole; the first key's revision, 0 where
// the bucket holds nothing under it; and, where the first key holds a head cutHead reads, the
// count of keys it names, the generation of its later keys and when it was saved.
type keptValue struct {
	value    []byte
	revision uint64
	count    int
	gen      uint64
	savedAt  time.Time
}

// readParts reads the value keys keeps for read; with whole false it reads the first key alone,
// and answers no value.
func (v *listingValidator) readParts(ctx context.Context, kv bus.KeyValue, keys partKeys, read string, limit int, whole bool) (keptValue, error) {
	head, revision, err := v.get(ctx, kv, keys(0, 0))
	if err != nil {
		return keptValue{}, err
	}
	kept := keptValue{revision: revision}
	if head == nil {
		return kept, nil
	}
	owner, count, gen, savedAt, digest, value, ok := cutHead(head, limit)
	if !ok {
		return kept, nil
	}
	kept.count, kept.gen, kept.savedAt = count, gen, savedAt
	if !whole || owner != read {
		return kept, nil
	}
	for part := 1; part < count; part++ {
		data, _, err := v.get(ctx, kv, keys(gen, part))
		if err != nil {
			return kept, err
		}
		// A later key missing, or a key before it short of validatorPartBytes, is no answer.
		if data == nil || len(value) != part*validatorPartBytes {
			return kept, nil
		}
		value = append(value, data...)
	}
	if sha256.Sum256(value) == digest {
		kept.value = value
	}
	return kept, nil
}

// writeValue writes parts, a value of generation gen, under keys: the later keys first, then the
// first key by compare-and-set over last (swap). Where that write wins it deletes the later keys
// of old, the value it replaced, and answers the first key's revision. Where a later key's write
// fails, it deletes the later keys it wrote, which no first key names yet, and answers the error.
// Where the first key's write loses, a conflict the bucket answered, it deletes the later keys it
// wrote and answers swap's error. Where the first key's write answers another error, whose outcome
// is unknown, it reads the first key back (landed): where the key holds gen the write landed, and it
// goes on as for a win; otherwise it deletes none of its keys, since the write may yet land and
// name them, and answers the error. A delete that fails leaves its key, and the later keys after
// it, to the bucket's TTL.
func (v *listingValidator) writeValue(ctx context.Context, kv bus.KeyValue, keys partKeys, gen uint64, parts [][]byte, last uint64, old keptValue) (uint64, error) {
	for part := len(parts) - 1; part > 0; part-- {
		if _, err := v.put(ctx, kv, keys(gen, part), parts[part]); err != nil {
			v.removeParts(ctx, kv, keys, gen, part, len(parts))
			return 0, err
		}
	}
	revision, err := v.swap(ctx, kv, keys(gen, 0), parts[0], last)
	switch {
	case errors.Is(err, githubapp.ErrDurableSaveStale):
		v.removeParts(ctx, kv, keys, gen, 1, len(parts))
		return 0, err
	case err != nil:
		landed, ok := v.landed(ctx, kv, keys, gen, len(parts))
		if !ok {
			return 0, err
		}
		revision = landed
	}
	v.removeParts(ctx, kv, keys, old.gen, 1, old.count)
	return revision, nil
}

// removeParts deletes the later keys from, from+1, … below to of generation gen, and stops at the
// first delete that fails.
func (v *listingValidator) removeParts(ctx context.Context, kv bus.KeyValue, keys partKeys, gen uint64, from, to int) {
	for part := from; part < to; part++ {
		if v.remove(ctx, kv, keys(gen, part)) != nil {
			return
		}
	}
}

// landed reads the first key of keys back after a write of it, a value of count keys of
// generation gen, whose outcome is unknown, and answers its revision and true where it holds that
// value's head.
func (v *listingValidator) landed(ctx context.Context, kv bus.KeyValue, keys partKeys, gen uint64, count int) (uint64, bool) {
	head, err := v.readParts(ctx, kv, keys, "", count, false)
	if err != nil || head.count != count || head.gen != gen {
		return 0, false
	}
	return head.revision, true
}

func encodeIndex(entries []validatorEntry) []byte {
	out := make([]byte, 1, 1+len(entries)*validatorIndexEntryBytes)
	out[0] = validatorIndexVersion
	for _, entry := range entries {
		out = binary.BigEndian.AppendUint64(out, entry.page)
		out = binary.BigEndian.AppendUint32(out, entry.charge)
		out = binary.BigEndian.AppendUint64(out, entry.revision)
		out = binary.BigEndian.AppendUint32(out, entry.savedAt)
	}
	return out
}

// decodeIndex answers the pages an index names, none for an index it cannot read, which the next
// Save replaces, leaving out an entry whose page an earlier entry names.
func decodeIndex(data []byte) []validatorEntry {
	if len(data) == 0 || data[0] != validatorIndexVersion || (len(data)-1)%validatorIndexEntryBytes != 0 {
		return nil
	}
	var entries []validatorEntry
	seen := map[uint64]bool{}
	for rest := data[1:]; len(rest) > 0 && len(entries) < validatorPages; rest = rest[validatorIndexEntryBytes:] {
		entry := validatorEntry{page: binary.BigEndian.Uint64(rest), charge: binary.BigEndian.Uint32(rest[8:]),
			revision: binary.BigEndian.Uint64(rest[12:]), savedAt: binary.BigEndian.Uint32(rest[20:])}
		if seen[entry.page] {
			continue
		}
		seen[entry.page] = true
		entries = append(entries, entry)
	}
	return entries
}

// place answers the index to write once saved is saved, and the pages it evicts: saved first, or
// the entry entries name for saved's page where its revision is later, a later Save's of the page,
// then the pages used since the last Save, the most recent first, then the rest in their order,
// less each page saved before cutoff. It cuts that to the longest run from the front within
// v.maxBytes charged, as main's byte LRU kept. Then, while the run names more than v.maxPages
// pages, it evicts of them the page used least recently that charges at most v.maxBytes/
// v.maxPages, never saved: the run charges at most v.maxBytes, so more than v.maxPages pages of it
// cannot all charge more, and such a page is always there (validatorPages).
func (v *listingValidator) place(entries []validatorEntry, saved validatorEntry, used []uint64, cutoff uint32) (kept, evicted []validatorEntry) {
	if at := slices.IndexFunc(entries, func(entry validatorEntry) bool { return entry.page == saved.page }); at >= 0 && entries[at].revision > saved.revision {
		saved = entries[at]
	}
	fresh := slices.DeleteFunc(slices.Clone(entries), func(entry validatorEntry) bool {
		return entry.page == saved.page || entry.savedAt < cutoff
	})
	for _, page := range used {
		if at := slices.IndexFunc(fresh, func(entry validatorEntry) bool { return entry.page == page }); at > 0 {
			moved := fresh[at]
			fresh = slices.Insert(slices.Delete(fresh, at, at+1), 0, moved)
		}
	}
	kept = append([]validatorEntry{saved}, fresh...)
	var charged int64
	for i, entry := range kept {
		charged += int64(entry.charge)
		if i > 0 && charged > v.maxBytes {
			kept, evicted = kept[:i], slices.Clone(kept[i:])
			break
		}
	}
	pages := max(v.maxPages, 1)
	share := v.maxBytes / int64(pages)
	for len(kept) > pages {
		at := len(kept) - 1
		for i := len(kept) - 1; i > 0; i-- {
			if int64(kept[i].charge) <= share {
				at = i
				break
			}
		}
		evicted = append(evicted, kept[at])
		kept = slices.Delete(kept, at, at+1)
	}
	return kept, evicted
}

// placeIndex writes the index with saved placed in it (place), by compare-and-set over the
// revision it read: where another writer's index write wins first, it reads the index again and
// places saved in that one, at most validatorIndexTries writes in all. It answers the pages the
// index it wrote evicts. racing, where set, runs once, after the first read of the index and
// before its write, as another writer that writes the index between them does (a test's).
func (v *listingValidator) placeIndex(ctx context.Context, kv bus.KeyValue, saved validatorEntry, used []uint64, now time.Time, racing func()) ([]validatorEntry, error) {
	cutoff := minuteOf(now.Add(-retention))
	for try := 1; ; try++ {
		index, err := v.readParts(ctx, kv, v.indexKeys, "", validatorIndexParts, true)
		if err != nil {
			return nil, err
		}
		kept, evicted := v.place(decodeIndex(index.value), saved, used, cutoff)
		gen, err := newGeneration()
		if err != nil {
			return nil, err
		}
		parts, err := splitParts("", encodeIndex(kept), validatorIndexParts, gen, now)
		if err != nil {
			return nil, err
		}
		if racing != nil {
			racing()
			racing = nil
		}
		_, err = v.writeValue(ctx, kv, v.indexKeys, gen, parts, index.revision, index)
		if err == nil {
			return evicted, nil
		}
		if !errors.Is(err, githubapp.ErrDurableSaveStale) || try >= validatorIndexTries {
			return nil, err
		}
	}
}

// evict deletes the keys of gone, a page the index no longer names, where its first key is still
// at the revision the index named: the first key by compare-and-set over that revision, then the
// later keys. A page saved again since keeps its keys.
func (v *listingValidator) evict(ctx context.Context, kv bus.KeyValue, gone validatorEntry) error {
	keys := v.pageKeys(gone.page)
	head, err := v.readParts(ctx, kv, keys, "", validatorParts, false)
	if err != nil || head.count == 0 || head.revision != gone.revision {
		return err
	}
	removed, err := v.removeAt(ctx, kv, keys(0, 0), gone.revision)
	if err != nil || !removed {
		return err
	}
	for part := 1; part < head.count; part++ {
		if err := v.remove(ctx, kv, keys(head.gen, part)); err != nil {
			return err
		}
	}
	return nil
}

func (v *listingValidator) Load(ctx context.Context, read string) ([]byte, uint64, error) {
	kv, err := v.bucket(ctx)
	if err != nil {
		return nil, 0, err
	}
	page := readID(read)
	kept, err := v.readParts(ctx, kv, v.pageKeys(page), read, validatorParts, true)
	if err != nil {
		return nil, 0, err
	}
	if kept.value == nil {
		return nil, kept.revision, nil
	}
	v.use(page)
	if v.refreshAge > 0 && v.now().Sub(kept.savedAt) >= v.refreshAge {
		if revision, err := v.save(ctx, read, kept.value, kept.revision, &kept, nil); err == nil {
			return kept.value, revision, nil
		}
	}
	return kept.value, kept.revision, nil
}

func (v *listingValidator) Save(ctx context.Context, read string, value []byte, last uint64) (uint64, error) {
	return v.save(ctx, read, value, last, nil, nil)
}

// save keeps value for read over revision last of the page's first key (Save). current, where set,
// is what the caller just read of the page's keys, at revision last, in place of save's own read
// of the first key; racing, where set, runs as placeIndex runs it.
func (v *listingValidator) save(ctx context.Context, read string, value []byte, last uint64, current *keptValue, racing func()) (uint64, error) {
	now := v.now()
	gen, err := newGeneration()
	if err != nil {
		return 0, err
	}
	parts, err := splitParts(read, value, validatorParts, gen, now)
	if err != nil {
		return 0, err
	}
	kv, err := v.bucket(ctx)
	if err != nil {
		return 0, err
	}
	page := readID(read)
	keys := v.pageKeys(page)
	if current == nil {
		head, err := v.readParts(ctx, kv, keys, read, validatorParts, false)
		if err != nil {
			return 0, err
		}
		current = &head
	}
	if current.revision != last {
		return 0, fmt.Errorf("%w: the listing's validator %s is at revision %d, not %d", githubapp.ErrDurableSaveStale, keys(0, 0), current.revision, last)
	}
	// The page's keys hold the answer before the index names it, at the revision its first key's
	// write answered, and a Save that loses writes no index; the index drops an evicted page before
	// its keys go. So the index names no answer the bucket does not keep, at the revision it keeps.
	revision, err := v.writeValue(ctx, kv, keys, gen, parts, last, *current)
	if err != nil {
		return 0, err
	}
	charge, packed := githubapp.DurableCharge(read, value)
	if !packed {
		charge = int64(len(read) + len(value) + validatorEntryBytes)
	}
	saved := validatorEntry{page: page, charge: uint32(charge), revision: revision, savedAt: minuteOf(now)}
	evicted, err := v.placeIndex(ctx, kv, saved, v.takeUsed(), now, racing)
	if err != nil {
		if v.withdraw(ctx, kv, keys, revision, gen, len(parts)) {
			_ = v.dropFromIndex(ctx, kv, page, revision, now)
		}
		return 0, err
	}
	// An eviction that fails leaves the evicted page's keys to the bucket's TTL (the named limits);
	// the answer saved is kept and named, so the Save stands.
	for _, gone := range evicted {
		if v.evict(ctx, kv, gone) != nil {
			break
		}
	}
	return revision, nil
}

// withdraw deletes the answer a Save wrote, whose first key it wrote at revision, a value of count
// keys of generation gen, where the Save could not name it in the index: the first key by
// compare-and-set over revision, then, where that delete was made, the later keys. It reports
// whether the first key's delete was made. A page saved again since keeps its keys, and a delete
// that fails leaves them to the bucket's TTL.
func (v *listingValidator) withdraw(ctx context.Context, kv bus.KeyValue, keys partKeys, revision, gen uint64, count int) bool {
	removed, err := v.removeAt(ctx, kv, keys(0, 0), revision)
	if err != nil || !removed {
		return false
	}
	v.removeParts(ctx, kv, keys, gen, 1, count)
	return true
}

// dropFromIndex writes the index without page's entry where that entry names revision or an
// earlier one, once withdraw deleted the page's first key at revision: the page's keys hold none of
// those revisions, neither the answer withdrawn nor the one its Save replaced. It writes by
// compare-and-set over the revision of the index it read, reading it again where another writer's
// index write wins first, at most validatorIndexTries writes; it writes nothing where the index
// names no such entry, as where a later Save of the page placed its own.
func (v *listingValidator) dropFromIndex(ctx context.Context, kv bus.KeyValue, page, revision uint64, now time.Time) error {
	for try := 1; ; try++ {
		index, err := v.readParts(ctx, kv, v.indexKeys, "", validatorIndexParts, true)
		if err != nil {
			return err
		}
		entries := decodeIndex(index.value)
		at := slices.IndexFunc(entries, func(entry validatorEntry) bool { return entry.page == page })
		if at < 0 || entries[at].revision > revision {
			return nil
		}
		gen, err := newGeneration()
		if err != nil {
			return err
		}
		parts, err := splitParts("", encodeIndex(slices.Delete(entries, at, at+1)), validatorIndexParts, gen, now)
		if err != nil {
			return err
		}
		_, err = v.writeValue(ctx, kv, v.indexKeys, gen, parts, index.revision, index)
		if err == nil {
			return nil
		}
		if !errors.Is(err, githubapp.ErrDurableSaveStale) || try >= validatorIndexTries {
			return err
		}
	}
}
