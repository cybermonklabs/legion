package storetest

import (
	"fmt"
	"maps"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/roleservice"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/rolelease"
)

// HeldRig is an empty bucket of leases with the copy that follows it. Lose makes the bucket again, empty.
type HeldRig struct {
	Leases roleservice.Bucket
	Held   roleservice.HeldLeases
	Lose   func()
}

// TestHeld runs the cases of the copy of the leases. A copy that is behind says so, and one that answers
// has every write that was confirmed before. The leases were released 73 hours ago, so each of them may be gone from the store.
func TestHeld(t *testing.T, open func(t *testing.T) HeldRig) {
	r := open(t)
	want := map[string]string{}
	revisions := map[string]uint64{}
	check := func(after string) {
		t.Helper()
		all := testwait.Until(t, "the copy to be whole", func() (map[string][]byte, bool) {
			all, err := r.Held.All(t.Context())
			return all, err == nil
		})
		got := map[string]string{}
		for key, value := range all {
			got[key] = string(value)
		}
		if !maps.Equal(got, want) {
			t.Errorf("%s the copy is %v, want %v", after, got, want)
		}
	}
	released := time.Now().Add(-73 * time.Hour).UTC().Truncate(time.Millisecond)
	write := func(key string, epoch uint64) {
		t.Helper()
		role, err := rolelease.ParseRole(key)
		if err != nil {
			t.Fatal(err)
		}
		value, err := rolelease.EncodeLease(rolelease.Lease{Role: role, Epoch: epoch, ReleasedAt: released})
		if err != nil {
			t.Fatal(err)
		}
		if landed, err := r.Leases.Write(t.Context(), key, value, revisions[key]); err != nil || !landed {
			t.Fatalf("write %s: %t, %v", key, landed, err)
		}
		record, err := r.Leases.Read(t.Context(), key)
		if err != nil {
			t.Fatal(err)
		}
		want[key], revisions[key] = string(value), record.Revision
	}

	check("before the first lease")
	for i := range 50 {
		write(fmt.Sprintf("ACME.role%d", i), 1)
	}
	check("after many leases")
	write("ACME.role7", 2)
	check("after a change")
	if landed, err := r.Leases.Delete(t.Context(), "ACME.role8", revisions["ACME.role8"]); err != nil || !landed {
		t.Fatalf("delete: %t, %v", landed, err)
	}
	delete(want, "ACME.role8")
	check("after a delete")
	r.Lose()
	clear(want)
	clear(revisions)
	check("after a loss")
	write("ACME.role7", 3)
	check("after the first lease of the new store")
}
