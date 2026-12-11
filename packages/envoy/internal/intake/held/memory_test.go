package held

import (
	"crypto/sha256"
	"encoding/hex"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/intake/delivery"
)

func TestCompactMemoryDerivationIncludesEachAllocationOnce(t *testing.T) {
	t.Parallel()
	t.Run("running pools are not charged twice during refresh", func(t *testing.T) {
		without := DeriveIndexMemory(nil, [2]int{}, false)
		with := DeriveIndexMemory(nil, [2]int{}, true)
		if got, want := with.RefreshBound(0, 0, 0)-without.RefreshBound(0, 0, 0), with.Retained()-without.Retained(); got != want {
			t.Fatalf("refresh adds %d bytes for the timer and pools, want their single retained term of %d", got, want)
		}
	})
	t.Run("the pinned allocator's final classes and large boundary", func(t *testing.T) {
		for _, row := range []struct {
			bytes    uint64
			pointers bool
			want     uint64
		}{
			{512, true, 512},
			{513, true, 576},
			{18433, false, 19072},
			{19072, true, 20480},
			{32760, true, 32768},
			{32761, true, 32768},
			{32768, true, 32768},
			{32769, false, 40960},
		} {
			if got := allocationRound(row.bytes, row.pointers); got != row.want {
				t.Errorf("round %d bytes (pointers %t) = %d, want %d", row.bytes, row.pointers, got, row.want)
			}
		}
	})
	t.Run("required fields bound inline and bodyless object records", func(t *testing.T) {
		inline, object := MinimumEncodedRecordBytes()
		for _, row := range []struct {
			route  delivery.Route
			sender string
		}{
			{delivery.GitHub, "a"},
			{delivery.Slack, "a"},
			{delivery.Slack, ""},
		} {
			for _, objectBacked := range []bool{false, true} {
				var body []byte
				if objectBacked {
					body = make([]byte, delivery.InlineLimit+1)
				}
				sum := sha256.Sum256(body)
				d := delivery.Delivery{Route: row.route, Attempt: "a", SenderID: row.sender,
					Received: time.Date(1, 1, 1, 0, 0, 0, 1, time.UTC),
					Digest:   hex.EncodeToString(sum[:]), Size: int64(len(body)), Body: body}
				receipt, err := delivery.NewIdentity(d.Route, d.SenderID, d.Digest)
				if err != nil {
					t.Fatalf("shortest receipt identity is invalid: %v", err)
				}
				floor := inline
				if objectBacked {
					floor = object
					d.Object = delivery.ObjectName(receipt, d.Attempt)
				}
				if _, err := d.Message(); err != nil {
					t.Fatalf("shortest receipt is invalid: %v", err)
				}
				if objectBacked {
					d.Body = nil
				} // Hold stores metadata, not the object body.
				data, err := encode(Record{Delivery: d})
				if err != nil {
					t.Fatal(err)
				}
				if floor == 0 || floor > uint64(len(data)) {
					t.Errorf("%s sender=%q object=%t: required-field floor %d exceeds encoded record of %d bytes", row.route, row.sender, objectBacked, floor, len(data))
				}
			}
		}
		const bucketBytes = 2500 << 20
		if want := uint64(bucketBytes) / min(inline, object); MaximumHeldPopulation(bucketBytes) != want {
			t.Fatal("the population bound does not use the smaller required-field floor")
		}
	})
}
