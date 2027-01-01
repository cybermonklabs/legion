package redeliver

import (
	"bytes"
	"context"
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
	// validatorPages bounds the pages kept. Each page the sweep reads but the listing's last holds
	// 100 deliveries, over 25 KiB of JSON, which main charged in full, so main's cache held at most
	// validatorBytes/25 KiB, about 42,000, of them.
	validatorPages = 1 << 16
	// validatorPartBytes bounds the share of a value one key holds, well within the NATS server's
	// max payload, 1 MiB by default; the bucket sets no max value size of its own.
	validatorPartBytes = 256 << 10
	// validatorParts bounds the keys one kept answer takes: 2 MiB in all, past any answer the
	// client's conditional reads keep (a body of at most 1 MiB, with its headers), packed.
	validatorParts = 8
	// validatorIndexEntryBytes is the size of a page's entry in the index: its ID, its charge, its
	// count of keys and the minute of its last Save.
	validatorIndexEntryBytes = 8 + 4 + 1 + 4
	// validatorIndexParts bounds the keys of the index, which names at most validatorPages pages.
	validatorIndexParts   = (1 + validatorPages*validatorIndexEntryBytes + validatorPartBytes - 1) / validatorPartBytes
	validatorIndexVersion = 1
	// validatorRefreshAge is how old a kept answer may be at a Load before the Load saves it again,
	// the same answer with fresh keys, so that a page GitHub keeps answering 304, which saves
	// nothing, is not removed by the bucket's TTL, 72 hours (topology/topology.go): a third of it.
	validatorRefreshAge = 24 * time.Hour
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
// validator.<page>.<part>, at most validatorParts keys a page. The first key holds the read key and
// the SHA-256 of the whole answer, so a page another read key shares an ID with, or an answer whose
// keys a Save was changing, loads as no answer. The index, under hook's key validator and, past
// validatorPartBytes, validator.index.<part>, names each page kept with its charge, the length of
// its read key and of its packed answer plus validatorEntryBytes, as main charged an answer it kept;
// the pages are named most recently used first. A Save puts the pages loaded since the last Save
// first, the newest first, and the page it saves before them, then keeps the longest run of pages
// from the front within validatorPages pages and validatorBytes charged, and deletes the keys of
// the rest: so it evicts the pages used least recently, as main's byte LRU did, and evicts a page
// the last sweep read only where the pages used since charge past validatorBytes, past what main's
// cache kept. It drops from the index, with no delete, each page last saved more than 72 hours ago,
// whose keys the bucket's TTL has removed (topology/topology.go).
//
// Bounds: at most validatorPages pages and validatorBytes charged, in at most 1+validatorIndexParts+
// validatorPages+validatorBytes/validatorPartBytes live keys (69,637), each value at most
// validatorPartBytes plus its head. Each Load reads the page's keys: at most validatorParts reads, 1
// for an answer of one key, and no other. Each Save reads the index, at most validatorIndexParts
// reads (1 below 15,420 pages), writes it where it changed, at most validatorIndexParts writes,
// writes the page's keys, at most validatorParts, and deletes the keys the page no longer takes and
// those of each page evicted, at most validatorParts each, each key at most once after its write.
// For pages of one key below 15,420 pages, a Load is 1 read and a Save 1 read and 2 writes, so a
// sweep that reads P pages and saves S of them makes P+S reads and 2*S writes of these keys. It
// keeps in memory the IDs of the pages loaded since its last Save, at most validatorPages.
//
// Refresh: a Load that finds a page's answer saved validatorRefreshAge ago or more saves it again,
// the same answer under fresh keys, before the client sends the page's conditional read, so that
// an answer GitHub keeps confirming with 304s, which save nothing (githubapp.KeepDurably), outlives
// the bucket's TTL as main's memory did. It sends GitHub nothing. A refresh is a Save: typically 1
// read and 2 writes, at most the Save bounds above; it happens at most once per page per
// validatorRefreshAge, so a sweep that reads P pages makes at most P refreshes, and a page read
// every sweep at most one a day. A refresh that fails leaves the answer loaded, and the next Load
// tries again.
//
// Named limits: a page no Load reads in the 48 hours between validatorRefreshAge and the bucket's
// 72-hour TTL after its last save loses its answer to the TTL, and its next read is answered in
// full. After a restart the pages the last
// process loaded since its last Save keep the places its last Save gave them, which matters only
// past the bounds. Two processes that save at once can each write the index; a page one of them
// leaves out keeps its keys until the TTL. The handle open answers is kept until a read or write
// of it fails.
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

// validatorEntry is a page the index names: its ID (readID), its charge, its count of keys and
// the minute of its last Save.
type validatorEntry struct {
	page    uint64
	charge  uint32
	parts   uint8
	savedAt uint32
}

func readID(read string) uint64 {
	sum := sha256.Sum256([]byte(read))
	return binary.BigEndian.Uint64(sum[:8])
}

func minuteOf(at time.Time) uint32 { return uint32(at.Unix() / 60) }

func (v *listingValidator) pageKeys(page uint64) func(int) string {
	base := v.key + "." + hex.EncodeToString(binary.BigEndian.AppendUint64(nil, page))
	return func(part int) string {
		if part == 0 {
			return base
		}
		return base + "." + strconv.Itoa(part)
	}
}

func (v *listingValidator) indexKeys(part int) string {
	if part == 0 {
		return v.key
	}
	return v.key + ".index." + strconv.Itoa(part)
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

func (v *listingValidator) remove(ctx context.Context, kv bus.KeyValue, key string) error {
	if err := kv.DeleteWithin(ctx, key); err != nil && !errors.Is(err, nats.ErrKeyNotFound) {
		v.forget()
		return fmt.Errorf("delete the listing's validator %s: %w", key, bucketErr(err))
	}
	return nil
}

// splitParts splits value into the values of at most limit keys: the first holds read, the count
// of keys, savedAt in Unix milliseconds and the SHA-256 of value, then value's first
// validatorPartBytes; each later key holds value's next validatorPartBytes.
func splitParts(read string, value []byte, limit int, savedAt time.Time) ([][]byte, error) {
	count := max(1, (len(value)+validatorPartBytes-1)/validatorPartBytes)
	if count > limit {
		return nil, fmt.Errorf("%w: %d bytes, past %d keys of %d", errValidatorTooLarge, len(value), limit, validatorPartBytes)
	}
	digest := sha256.Sum256(value)
	head := binary.AppendUvarint(nil, uint64(len(read)))
	head = append(head, read...)
	head = binary.AppendUvarint(head, uint64(count))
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

// cutHead reads a first key's value: the read it keeps, its count of keys, when it was saved, the
// SHA-256 of the whole value and the first key's share of it.
func cutHead(head []byte, limit int) (read string, count int, savedAt time.Time, digest [sha256.Size]byte, data []byte, ok bool) {
	length, n := binary.Uvarint(head)
	if n <= 0 || length > uint64(len(head)-n) {
		return "", 0, savedAt, digest, nil, false
	}
	read, head = string(head[n:n+int(length)]), head[n+int(length):]
	parts, n := binary.Uvarint(head)
	if n <= 0 || parts < 1 || parts > uint64(limit) {
		return "", 0, savedAt, digest, nil, false
	}
	head = head[n:]
	millis, n := binary.Uvarint(head)
	if n <= 0 || millis > 1<<50 || len(head)-n < sha256.Size {
		return "", 0, savedAt, digest, nil, false
	}
	head = head[n:]
	copy(digest[:], head[:sha256.Size])
	return read, int(parts), time.UnixMilli(int64(millis)), digest, slices.Clone(head[sha256.Size:]), true
}

// keptValue is what readParts read: the value, nil where none is kept, the value kept is another
// read's, or its keys do not hold it whole; the first key's revision; the count of keys the first
// key names; and when the value was saved.
type keptValue struct {
	value    []byte
	revision uint64
	count    int
	savedAt  time.Time
}

// readParts reads the value keys keeps for read.
func (v *listingValidator) readParts(ctx context.Context, kv bus.KeyValue, keys func(int) string, read string, limit int) (keptValue, error) {
	head, revision, err := v.get(ctx, kv, keys(0))
	if err != nil || head == nil {
		return keptValue{}, err
	}
	kept, count, savedAt, digest, value, ok := cutHead(head, limit)
	if !ok {
		return keptValue{}, nil
	}
	if kept != read {
		return keptValue{count: count}, nil
	}
	for part := 1; part < count; part++ {
		data, _, err := v.get(ctx, kv, keys(part))
		if err != nil {
			return keptValue{count: count}, err
		}
		value = append(value, data...)
	}
	if sha256.Sum256(value) != digest {
		return keptValue{count: count}, nil
	}
	return keptValue{value: value, revision: revision, count: count, savedAt: savedAt}, nil
}

// writeParts writes parts under keys, the later keys first, then deletes the keys past them up to
// surplus, those an earlier value took, and answers the first key's revision.
func (v *listingValidator) writeParts(ctx context.Context, kv bus.KeyValue, keys func(int) string, parts [][]byte, surplus int) (uint64, error) {
	for part := len(parts) - 1; part > 0; part-- {
		if _, err := v.put(ctx, kv, keys(part), parts[part]); err != nil {
			return 0, err
		}
	}
	revision, err := v.put(ctx, kv, keys(0), parts[0])
	if err != nil {
		return 0, err
	}
	for part := len(parts); part < surplus; part++ {
		if err := v.remove(ctx, kv, keys(part)); err != nil {
			return 0, err
		}
	}
	return revision, nil
}

func encodeIndex(entries []validatorEntry) []byte {
	out := make([]byte, 1, 1+len(entries)*validatorIndexEntryBytes)
	out[0] = validatorIndexVersion
	for _, entry := range entries {
		out = binary.BigEndian.AppendUint64(out, entry.page)
		out = binary.BigEndian.AppendUint32(out, entry.charge)
		out = append(out, entry.parts)
		out = binary.BigEndian.AppendUint32(out, entry.savedAt)
	}
	return out
}

// decodeIndex answers the pages an index names, none for an index it cannot read, which the next
// Save replaces, leaving out an entry whose count of keys is out of range or whose page an earlier
// entry names.
func decodeIndex(data []byte) []validatorEntry {
	if len(data) == 0 || data[0] != validatorIndexVersion || (len(data)-1)%validatorIndexEntryBytes != 0 {
		return nil
	}
	var entries []validatorEntry
	seen := map[uint64]bool{}
	for rest := data[1:]; len(rest) > 0 && len(entries) < validatorPages; rest = rest[validatorIndexEntryBytes:] {
		entry := validatorEntry{page: binary.BigEndian.Uint64(rest), charge: binary.BigEndian.Uint32(rest[8:]), parts: rest[12],
			savedAt: binary.BigEndian.Uint32(rest[13:])}
		if entry.parts < 1 || entry.parts > validatorParts || seen[entry.page] {
			continue
		}
		seen[entry.page] = true
		entries = append(entries, entry)
	}
	return entries
}

// place answers the index to write once saved is saved, and the pages it evicts: saved first, then
// the pages used since the last Save, the most recent first, then the rest in their order, less
// each page saved before cutoff, cut to the longest run from the front within v.maxPages pages and
// v.maxBytes charged.
func (v *listingValidator) place(entries []validatorEntry, saved validatorEntry, used []uint64, cutoff uint32) (kept, evicted []validatorEntry) {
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
		if i > 0 && (i >= v.maxPages || charged > v.maxBytes) {
			return kept[:i], kept[i:]
		}
	}
	return kept, nil
}

func (v *listingValidator) Load(ctx context.Context, read string) ([]byte, uint64, error) {
	kv, err := v.bucket(ctx)
	if err != nil {
		return nil, 0, err
	}
	page := readID(read)
	kept, err := v.readParts(ctx, kv, v.pageKeys(page), read, validatorParts)
	if err != nil || kept.value == nil {
		return nil, 0, err
	}
	v.use(page)
	if v.refreshAge > 0 && v.now().Sub(kept.savedAt) >= v.refreshAge {
		if revision, err := v.Save(ctx, read, kept.value); err == nil {
			return kept.value, revision, nil
		}
	}
	return kept.value, kept.revision, nil
}

func (v *listingValidator) Save(ctx context.Context, read string, value []byte) (uint64, error) {
	now := v.now()
	parts, err := splitParts(read, value, validatorParts, now)
	if err != nil {
		return 0, err
	}
	kv, err := v.bucket(ctx)
	if err != nil {
		return 0, err
	}
	index, err := v.readParts(ctx, kv, v.indexKeys, "", validatorIndexParts)
	if err != nil {
		return 0, err
	}
	raw, indexKeys := index.value, index.count
	entries := decodeIndex(raw)
	page := readID(read)
	surplus := 0
	if at := slices.IndexFunc(entries, func(entry validatorEntry) bool { return entry.page == page }); at >= 0 {
		surplus = int(entries[at].parts)
	}
	saved := validatorEntry{page: page, charge: uint32(len(read) + len(value) + validatorEntryBytes), parts: uint8(len(parts)), savedAt: minuteOf(now)}
	kept, evicted := v.place(entries, saved, v.takeUsed(), minuteOf(now.Add(-retention)))
	// The index names the page before its keys hold the answer, and drops an evicted page before
	// its keys go: a Load between finds the page's earlier answer or none, whose head does not
	// match, and takes nothing.
	if index := encodeIndex(kept); !bytes.Equal(index, raw) {
		indexParts, err := splitParts("", index, validatorIndexParts, now)
		if err != nil {
			return 0, err
		}
		if _, err := v.writeParts(ctx, kv, v.indexKeys, indexParts, indexKeys); err != nil {
			return 0, err
		}
	}
	for _, gone := range evicted {
		keys := v.pageKeys(gone.page)
		for part := range int(gone.parts) {
			if err := v.remove(ctx, kv, keys(part)); err != nil {
				return 0, err
			}
		}
	}
	return v.writeParts(ctx, kv, v.pageKeys(page), parts, surplus)
}
