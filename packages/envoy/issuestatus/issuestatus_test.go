package issuestatus

import "testing"

// Order holds each status once, and its two ends are the ones the lifecycle has: an issue is
// created in triage and ends in done. A status twice would give it two places in the order a
// listing sorts by, and an empty one would be a status no issue can hold.
func TestOrderHoldsEachStatusOnceFromTriageToDone(t *testing.T) {
	seen := make(map[string]bool, len(Order))
	for _, status := range Order {
		if status == "" {
			t.Errorf("Order = %q holds an empty status", Order)
		}
		if seen[status] {
			t.Errorf("Order = %q holds %q twice", Order, status)
		}
		seen[status] = true
	}
	if first := Order[0]; first != "triage" {
		t.Errorf("Order starts with %q, want triage, the status every issue is created in", first)
	}
	if last := Order[len(Order)-1]; last != "done" {
		t.Errorf("Order ends with %q, want done, the status that finishes an issue", last)
	}
}
