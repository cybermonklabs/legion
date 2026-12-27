package rolelease

import (
	"fmt"
	"slices"
	"time"
)

// IndexEntry is the value of an expiry index key, seq.<generation>.<role key>.<project>.<sequence>:
// the key of its message's admission record, which names the same generation, so the expiry pass
// finds each record by role, project and stream sequence. Disposed marks the copy at that sequence as
// taken for deletion by a move's disposal (DecideDisposal): no import binds that copy any more,
// whoever deletes it and however late.
type IndexEntry struct {
	Admission string
	Disposed  bool
}

type indexEntryWire struct {
	Admission *string `json:"admission,omitzero"`
	Disposed  *bool   `json:"disposed,omitzero"`
}

// EncodeIndexEntry encodes the value of the index key key. It refuses an entry whose admission key
// is malformed or names another generation than key.
func EncodeIndexEntry(key string, entry IndexEntry) ([]byte, error) {
	if err := checkIndexEntry(key, entry); err != nil {
		return nil, err
	}
	wire := indexEntryWire{Admission: &entry.Admission}
	if entry.Disposed {
		wire.Disposed = new(true)
	}
	return encodeCanonical(wire)
}

// DecodeIndexEntry strictly decodes the value stored at the index key key.
func DecodeIndexEntry(key string, data []byte) (IndexEntry, error) {
	if _, err := keyOf(KindIndex, key); err != nil {
		return IndexEntry{}, err
	}
	var wire indexEntryWire
	if err := decodeStrict(KindIndex, key, data, &wire); err != nil {
		return IndexEntry{}, err
	}
	c := recordCheck{kind: KindIndex, key: key}
	entry := IndexEntry{Admission: c.text("admission", wire.Admission), Disposed: c.flag("disposed", wire.Disposed)}
	if c.err != nil {
		return IndexEntry{}, c.err
	}
	if err := checkIndexEntry(key, entry); err != nil {
		return IndexEntry{}, err
	}
	return entry, nil
}

func checkIndexEntry(key string, entry IndexEntry) error {
	index, err := keyOf(KindIndex, key)
	if err != nil {
		return err
	}
	admission, err := keyOf(KindAdmission, entry.Admission)
	if err != nil {
		return malformed(KindIndex, key, "member \"admission\" is no admission key: %w", err)
	}
	if admission.Generation != index.Generation {
		return malformed(KindIndex, key, "member \"admission\" names generation %d, and the key generation %d", admission.Generation, index.Generation)
	}
	return nil
}

// CopyRecordToGeneration is a generation copy, into generation to, of one key of the admission,
// index, import, copy-record, ctl, fwd, dropped.rebuilt and collection-checkpoint kinds, and its value. It
// decodes the value strictly first. An admission record, an import group, a coverage record and a copy's
// record keep their bytes, so a SEND record keeps its creation time, wake-pending mark and wake id; an index
// entry names the admission key of the new generation. carried is false for the ctl keys, fwd,
// dropped.rebuilt and the collection checkpoint, which no generation copy carries: the new
// generation starts each of them absent, or rebuilds it.
func CopyRecordToGeneration(key string, value []byte, to uint64) (copied string, copiedValue []byte, carried bool, err error) {
	if to == 0 || to > MaxGeneration {
		return "", nil, false, fmt.Errorf("rolelease: generation %d is outside 1 to 2^26-1", to)
	}
	info, err := ParseKey(key)
	if err != nil {
		return "", nil, false, err
	}
	switch info.Kind {
	case KindAdmission, KindImportGroup, KindImportCoverage, KindMoveDecision, KindCopyRecord:
		if _, err := valueDecoders[info.Kind](key, value); err != nil {
			return "", nil, false, err
		}
		info.Generation = to
		copied, err = FormatKey(info)
		return copied, slices.Clone(value), err == nil, err
	case KindIndex:
		entry, err := DecodeIndexEntry(key, value)
		if err != nil {
			return "", nil, false, err
		}
		admission, _ := keyOf(KindAdmission, entry.Admission)
		admission.Generation, info.Generation = to, to
		if entry.Admission, err = FormatKey(admission); err != nil {
			return "", nil, false, err
		}
		if copied, err = FormatKey(info); err != nil {
			return "", nil, false, err
		}
		copiedValue, err = EncodeIndexEntry(copied, entry)
		return copied, copiedValue, err == nil, err
	case KindControlHead, KindControlOperation, KindForward, KindRebuilt, KindMarkerCheckpoint:
		return "", nil, false, nil
	}
	return "", nil, false, fmt.Errorf("rolelease: %q is no key that a generation copy decides", key)
}

func keyOf(kind Kind, key string) (KeyInfo, error) {
	info, err := ParseKey(key)
	if err != nil {
		return KeyInfo{}, err
	}
	if info.Kind != kind {
		return KeyInfo{}, malformed(kind, key, "the key is a %s key, not a %s key", info.Kind, kind)
	}
	return info, nil
}

func formatFixedTime(t time.Time) string {
	text, err := RecordTime(t).MarshalText()
	if err != nil {
		return ""
	}
	return string(text)
}

type recordCheck struct {
	kind Kind
	key  string
	err  error
}

func (c *recordCheck) fail(format string, args ...any) {
	if c.err == nil {
		c.err = malformed(c.kind, c.key, format, args...)
	}
}

func (c *recordCheck) present(member string, ok bool) bool {
	if !ok {
		c.fail("member %q is missing", member)
	}
	return ok
}

func (c *recordCheck) text(member string, value *string) string {
	if !c.present(member, value != nil) {
		return ""
	}
	if !isRecordText(*value) {
		c.fail("member %q is not a non-empty text with no control character", member)
	}
	return *value
}

func (c *recordCheck) counter(member string, value *uint64, least uint64) uint64 {
	if !c.present(member, value != nil) {
		return 0
	}
	if *value < least || *value > MaxCounter {
		c.fail("member %q is %d, outside %d to 2^53-1", member, *value, least)
	}
	return *value
}

func (c *recordCheck) generation(member string, value *uint64) uint64 {
	if !c.present(member, value != nil) {
		return 0
	}
	if *value == 0 || *value > MaxGeneration {
		c.fail("member %q is %d, outside 1 to 2^26-1", member, *value)
	}
	return *value
}

func (c *recordCheck) pair(member string, generation, count *uint64) Pair {
	if !c.present(member+".holder_generation", generation != nil) || !c.present(member+".holder_epoch", count != nil) {
		return Pair{}
	}
	pair := Pair{Generation: *generation, Count: *count}
	if err := CheckPair(pair); err != nil {
		c.fail("member %q: %w", member, err)
	}
	return pair
}

func (c *recordCheck) stream(member string, value *string) string {
	if !c.present(member, value != nil) {
		return ""
	}
	if !isStreamID(*value) {
		c.fail("member %q is not 32 lowercase hex characters", member)
	}
	return *value
}

func (c *recordCheck) hex(member string, value *string, length int) string {
	if !c.present(member, value != nil) {
		return ""
	}
	if !isLowerHex(*value, length) {
		c.fail("member %q is not %d lowercase hex characters", member, length)
	}
	return *value
}

func (c *recordCheck) flag(member string, value *bool) bool {
	if value == nil {
		return false
	}
	if !*value {
		c.fail("member %q is false; a record omits a mark it does not set", member)
	}
	return *value
}

func (c *recordCheck) time(member string, value *string) time.Time {
	if !c.present(member, value != nil) {
		return time.Time{}
	}
	var t RecordTime
	if err := t.UnmarshalText([]byte(*value)); err != nil {
		c.fail("member %q is %q, not an RFC 3339 UTC time from 1970 to 9999 with nine fraction digits", member, *value)
		return time.Time{}
	}
	return time.Time(t)
}
