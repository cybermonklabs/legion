package markcheck

import (
	"fmt"
	"slices"
	"testing"
	"time"
)

// wakeP99 is the Verification's bound on the 99th percentile of the times from each session-mail
// message's storage to its owner's receipt of the wake.
const wakeP99 = 2 * time.Second

type wakeReceipt struct {
	sid                          string
	source, wake                 uint64
	sourceAt, wakeAt, receivedAt time.Time
}

func receiptWaits(receipts []wakeReceipt, want int, bound time.Duration) ([]time.Duration, time.Duration, error) {
	if len(receipts) != want || want == 0 {
		return nil, 0, fmt.Errorf("timed %d session-mail receipts, want %d", len(receipts), want)
	}
	waits := make([]time.Duration, 0, len(receipts))
	for _, r := range receipts {
		switch {
		case r.wake <= r.source:
			return nil, 0, fmt.Errorf("%s's wake at %d is not stored after its source at %d", r.sid, r.wake, r.source)
		case r.receivedAt.Before(r.sourceAt):
			return nil, 0, fmt.Errorf("%s's owner received its wake at %d at %s, before its source at %d was stored at %s", r.sid, r.wake, r.receivedAt.Format(time.RFC3339Nano), r.source, r.sourceAt.Format(time.RFC3339Nano))
		}
		waits = append(waits, r.receivedAt.Sub(r.sourceAt))
	}
	slices.Sort(waits)
	p99 := waits[(len(waits)*99+99)/100-1]
	if p99 > bound {
		return waits, p99, fmt.Errorf("the 99th percentile of the %d session-mail receipt times is %s, want at most %s; the times sorted: %v", len(waits), p99, bound, waits)
	}
	return waits, p99, nil
}

// Case (6) of marks-v-mail times each session-mail message from its storage to its owner's receipt
// of the wake fan-out stored after it, and judges the 99th percentile of those times against
// wakeP99, not the wake's storage: 67 receipts 150 ms after their sources pass, a wake stored
// promptly but received past the bound fails it, and a missing or misattributed receipt fails before
// any percentile is judged.
func TestCaseSixJudgesTheOwnersReceiptNotTheWakesStorage(t *testing.T) {
	t.Parallel()
	source := time.Date(2026, time.December, 27, 4, 0, 0, 0, time.UTC)
	var healthy []wakeReceipt
	for i := range 67 {
		healthy = append(healthy, wakeReceipt{sid: fmt.Sprintf("ses_wake_%03d", i), source: uint64(2*i + 1), wake: uint64(2*i + 2), sourceAt: source, wakeAt: source.Add(100 * time.Millisecond), receivedAt: source.Add(150 * time.Millisecond)})
	}
	if _, p99, err := receiptWaits(healthy, 67, wakeP99); err != nil || p99 != 150*time.Millisecond {
		t.Fatalf("67 receipts 150 ms after their sources judge %s, %v; want a 150 ms 99th percentile and no error", p99, err)
	}
	late := slices.Clone(healthy)
	late[40].receivedAt = source.Add(wakeP99 + time.Second)
	if _, p99, err := receiptWaits(late, 67, wakeP99); err == nil {
		t.Fatalf("a wake stored 100 ms after its source but received %s after it passed with a %s 99th percentile; want the bound to fail", wakeP99+time.Second, p99)
	}
	if _, _, err := receiptWaits(healthy[:66], 67, wakeP99); err == nil {
		t.Fatal("66 of 67 sessions timed passed; want incomplete coverage to fail")
	}
	before := slices.Clone(healthy)
	before[5].receivedAt = source.Add(-time.Millisecond)
	if _, _, err := receiptWaits(before, 67, wakeP99); err == nil {
		t.Fatal("a receipt before its source's storage passed; want a receipt of another message to fail")
	}
	earlier := slices.Clone(healthy)
	earlier[7].wake = earlier[7].source
	if _, _, err := receiptWaits(earlier, 67, wakeP99); err == nil {
		t.Fatal("a wake stored at or before its source's sequence passed; want a wake of an earlier message to fail")
	}
}
