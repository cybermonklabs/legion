package redeliver

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"sync"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
)

const validatorKey = "validator"

const (
	// validatorSlots bounds the listing pages whose answers the bucket keeps. A sweep reads the
	// listing from its newest page down to its cursor, a page or two a sweep while GitHub's log
	// grows, so the pages one sweep reads fit many times over; past the bound the page used least
	// recently gives up its slot.
	validatorSlots = 32
	// validatorPartBytes bounds the share of a kept answer one key holds, well within the NATS
	// server's max payload, 1 MiB by default; the bucket sets no max value size of its own.
	validatorPartBytes = 256 << 10
	// validatorParts bounds the keys one kept answer takes: 2 MiB in all, past any answer the
	// client's conditional reads keep (a body of at most 1 MiB, with its headers), packed.
	validatorParts = 8
)

var errValidatorTooLarge = errors.New("the listing page's answer is larger than the bucket keeps")

// ListingValidator keeps the answer GitHub gave each page of the App webhook's delivery listing
// that a sweep reads, with its ETag, in the bucket open opens, for the client's conditional reads
// (githubapp.ConditionalReads.KeepDurably). A listener started later then sends each such page with
// the kept ETag, and GitHub answers an unchanged page with a 304, which does not count against the
// App's rate limit, as main's Dispatch, which ran the sweep, kept every page's answer in memory for
// its whole process.
//
// It keeps at most validatorSlots answers, one to a slot, under hook's keys validator.<slot> and,
// for an answer past validatorPartBytes, validator.<slot>.<part>, up to validatorParts keys an
// answer; the index under hook's key validator names which page each slot keeps, most recently used
// first. A page the index names no slot for takes a free slot, or the slot of the page used least
// recently. So the bucket holds at most 1 + validatorSlots*validatorParts of these keys.
//
// Each Load reads the index and the page's slot, one read for each part: at most 1+validatorParts
// reads, 2 for an answer of one part. Each Save reads the index, writes it where it changed, and
// writes the page's parts: at most 1 read and 1+validatorParts writes, 1 read and 2 writes for an
// answer of one part. A sweep that reads P pages therefore makes at most P*(2+2*validatorParts)
// reads and P*(1+validatorParts) writes of these keys, and for pages of one part at most 3*P reads
// and 2*P writes, where the listener's sweep before made 1 and 1. It keeps in memory the index's
// names of the pages loaded since its last Save, at most validatorSlots of them. The handle open
// answers is kept until a read or write of it fails.
func ListingValidator(open func(context.Context) (bus.KeyValue, error), hook string) githubapp.DurableRead {
	return &listingValidator{open: open, key: (&Sweeper{Hook: hook}).key(validatorKey)}
}

type listingValidator struct {
	open func(context.Context) (bus.KeyValue, error)
	key  string

	mu     sync.Mutex
	kv     bus.KeyValue
	opened bool
	// used names the pages loaded since the last Save, oldest first (use), which that Save moves to
	// the front of the index so that a page read unchanged keeps its slot.
	used []string
}

// validatorIndex names the slot that keeps each page's answer, most recently used first.
type validatorIndex struct {
	Slots []validatorSlot `json:"slots"`
}

// validatorSlot is a page's slot: Page is readID of the page's conditional read key.
type validatorSlot struct {
	Page string `json:"page"`
	Slot int    `json:"slot"`
}

// readID names a page in the index: the hex of the first 16 bytes of its read key's SHA-256. The
// slot keeps the whole key, which a Load compares, so two keys of one ID never share an answer.
func readID(read string) string {
	sum := sha256.Sum256([]byte(read))
	return hex.EncodeToString(sum[:16])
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

func (v *listingValidator) use(id string) {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.used = slices.DeleteFunc(v.used, func(page string) bool { return page == id })
	if len(v.used) >= validatorSlots {
		v.used = slices.Delete(v.used, 0, len(v.used)-validatorSlots+1)
	}
	v.used = append(v.used, id)
}

func (v *listingValidator) takeUsed() []string {
	v.mu.Lock()
	defer v.mu.Unlock()
	used := v.used
	v.used = nil
	return used
}

func (v *listingValidator) partKey(slot, part int) string {
	key := v.key + "." + strconv.Itoa(slot)
	if part > 0 {
		key += "." + strconv.Itoa(part)
	}
	return key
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

// readIndex reads the index, answering an empty one where the bucket holds none or one it cannot
// decode, which the next Save replaces, and the bytes it read.
func (v *listingValidator) readIndex(ctx context.Context, kv bus.KeyValue) (validatorIndex, []byte, error) {
	raw, _, err := v.get(ctx, kv, v.key)
	if err != nil || raw == nil {
		return validatorIndex{}, nil, err
	}
	var stored validatorIndex
	if json.Unmarshal(raw, &stored) != nil {
		return validatorIndex{}, raw, nil
	}
	return stored.sane(), raw, nil
}

// sane drops from the index each entry whose slot is out of range or whose page or slot an
// earlier entry names, and every entry past validatorSlots.
func (x validatorIndex) sane() validatorIndex {
	var kept validatorIndex
	for _, entry := range x.Slots {
		if len(kept.Slots) == validatorSlots {
			break
		}
		if entry.Page == "" || entry.Slot < 0 || entry.Slot >= validatorSlots ||
			slices.ContainsFunc(kept.Slots, func(other validatorSlot) bool { return other.Page == entry.Page || other.Slot == entry.Slot }) {
			continue
		}
		kept.Slots = append(kept.Slots, entry)
	}
	return kept
}

func (x validatorIndex) slotOf(id string) (int, bool) {
	at := slices.IndexFunc(x.Slots, func(entry validatorSlot) bool { return entry.Page == id })
	if at < 0 {
		return 0, false
	}
	return x.Slots[at].Slot, true
}

// place answers the slot that keeps page id's answer and the index to write with it: id's own slot
// where the index names one, else the lowest free slot, else the slot of the page used least
// recently. The index written names id first, then the pages used (loaded) since the last Save,
// the most recent first, then the rest in their order.
func (x validatorIndex) place(id string, used []string) (int, validatorIndex) {
	entries := slices.Clone(x.Slots)
	for _, page := range used {
		entries = toFront(entries, page)
	}
	if _, held := x.slotOf(id); held {
		entries = toFront(entries, id)
		return entries[0].Slot, validatorIndex{Slots: entries}
	}
	slot := freeSlot(entries)
	if slot < 0 {
		slot, entries = entries[len(entries)-1].Slot, entries[:len(entries)-1]
	}
	return slot, validatorIndex{Slots: append([]validatorSlot{{Page: id, Slot: slot}}, entries...)}
}

func toFront(entries []validatorSlot, id string) []validatorSlot {
	at := slices.IndexFunc(entries, func(entry validatorSlot) bool { return entry.Page == id })
	if at <= 0 {
		return entries
	}
	moved := entries[at]
	return slices.Insert(slices.Delete(entries, at, at+1), 0, moved)
}

func freeSlot(entries []validatorSlot) int {
	for slot := range validatorSlots {
		if !slices.ContainsFunc(entries, func(entry validatorSlot) bool { return entry.Slot == slot }) {
			return slot
		}
	}
	return -1
}

// validatorPartsOf splits the kept value of the page read into the values of its keys: the first,
// validator.<slot>, holds read, the count of parts and the SHA-256 of value, then value's first
// validatorPartBytes; each later part holds value's next validatorPartBytes.
func validatorPartsOf(read string, value []byte) ([][]byte, error) {
	count := max(1, (len(value)+validatorPartBytes-1)/validatorPartBytes)
	if count > validatorParts {
		return nil, fmt.Errorf("%w: %d bytes, past %d parts of %d", errValidatorTooLarge, len(value), validatorParts, validatorPartBytes)
	}
	digest := sha256.Sum256(value)
	head := binary.AppendUvarint(nil, uint64(len(read)))
	head = append(head, read...)
	head = binary.AppendUvarint(head, uint64(count))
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

// cutValidatorHead reads the first part's value: the read it keeps, its count of parts, the
// SHA-256 of the whole value and the first part's share of it.
func cutValidatorHead(head []byte) (read string, count int, digest [sha256.Size]byte, data []byte, ok bool) {
	length, n := binary.Uvarint(head)
	if n <= 0 || length > uint64(len(head)-n) {
		return "", 0, digest, nil, false
	}
	read, head = string(head[n:n+int(length)]), head[n+int(length):]
	parts, n := binary.Uvarint(head)
	if n <= 0 || parts < 1 || parts > validatorParts || len(head)-n < sha256.Size {
		return "", 0, digest, nil, false
	}
	head = head[n:]
	copy(digest[:], head[:sha256.Size])
	return read, int(parts), digest, slices.Clone(head[sha256.Size:]), true
}

func (v *listingValidator) Load(ctx context.Context, read string) ([]byte, uint64, error) {
	kv, err := v.bucket(ctx)
	if err != nil {
		return nil, 0, err
	}
	index, _, err := v.readIndex(ctx, kv)
	if err != nil {
		return nil, 0, err
	}
	id := readID(read)
	slot, held := index.slotOf(id)
	if !held {
		return nil, 0, nil
	}
	v.use(id)
	head, revision, err := v.get(ctx, kv, v.partKey(slot, 0))
	if err != nil || head == nil {
		return nil, 0, err
	}
	kept, count, digest, value, ok := cutValidatorHead(head)
	if !ok || kept != read {
		return nil, 0, nil
	}
	for part := 1; part < count; part++ {
		data, _, err := v.get(ctx, kv, v.partKey(slot, part))
		if err != nil {
			return nil, 0, err
		}
		value = append(value, data...)
	}
	if sha256.Sum256(value) != digest {
		return nil, 0, nil
	}
	return value, revision, nil
}

func (v *listingValidator) Save(ctx context.Context, read string, value []byte) (uint64, error) {
	parts, err := validatorPartsOf(read, value)
	if err != nil {
		return 0, err
	}
	kv, err := v.bucket(ctx)
	if err != nil {
		return 0, err
	}
	index, raw, err := v.readIndex(ctx, kv)
	if err != nil {
		return 0, err
	}
	slot, next := index.place(readID(read), v.takeUsed())
	data, err := json.Marshal(next)
	if err != nil {
		return 0, err
	}
	// The index names the slot before the slot holds the answer: a Load between the two finds
	// the slot's earlier answer, of another read or none, and takes nothing; a Load while the parts
	// change reads parts of two answers, whose digest does not match, and takes nothing.
	if !bytes.Equal(data, raw) {
		if _, err := v.put(ctx, kv, v.key, data); err != nil {
			return 0, err
		}
	}
	for part := len(parts) - 1; part > 0; part-- {
		if _, err := v.put(ctx, kv, v.partKey(slot, part), parts[part]); err != nil {
			return 0, err
		}
	}
	return v.put(ctx, kv, v.partKey(slot, 0), parts[0])
}
