package kvwatch_test

import (
	"strconv"
	"testing"

	"github.com/sjawhar/envoy/internal/kvwatch"
)

// Expire drops the entry and the fence of a key the copy holds at the expired revision, so a copy
// that expires its records keeps no fence entry for each of them; a key a later write moved past
// that revision stays, entry and fence, and a delayed result older than that write is still
// dropped. Remove, the control, drops the entry and keeps the fence.
func TestExpireDropsTheFenceOfAnExpiredRecordAndKeepsALaterWrite(t *testing.T) {
	rows := kvwatch.Rows[string]{Decode: func(entry kvwatch.Entry) (string, bool, error) {
		return string(entry.Value), true, nil
	}}
	put := func(key string, revision uint64) kvwatch.Entry {
		return kvwatch.Entry{Key: key, Value: []byte(strconv.FormatUint(revision, 10)), Revision: revision, Op: kvwatch.OpPut}
	}

	removed := kvwatch.NewCopy(rows)
	_ = removed.Delivered(put("a", 3))
	removed.Remove("a")
	if removed.Len() != 0 || removed.FenceLen() != 1 {
		t.Fatalf("Remove left %d entries and %d fence entries, want 0 and the key's 1", removed.Len(), removed.FenceLen())
	}

	expired := kvwatch.NewCopy(rows)
	_ = expired.Delivered(put("a", 3))
	_ = expired.Delivered(put("b", 5))
	_ = expired.Delivered(put("b", 7))
	expired.Expire("a", 3)
	expired.Expire("b", 5)
	if expired.Len() != 1 || expired.FenceLen() != 1 {
		t.Fatalf("Expire left %d entries and %d fence entries, want b's 1 and 1", expired.Len(), expired.FenceLen())
	}
	if value, ok := expired.Get("b"); !ok || value != "7" {
		t.Fatalf("b is %q (held %t) after an expiry of its revision 5, want its later write 7", value, ok)
	}
	_ = expired.Delivered(put("b", 6))
	if value, _ := expired.Get("b"); value != "7" {
		t.Fatalf("a delayed revision 6 replaced b's revision 7 after the expiry of revision 5: b is %q", value)
	}
}
