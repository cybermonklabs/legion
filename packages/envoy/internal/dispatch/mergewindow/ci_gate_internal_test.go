package mergewindow

import (
	"testing"
	"time"
)

// TestARefusedLabelWriteWaitsAMinuteDoublingToHalfAnHour: after a write of the held label that was
// certainly not made, the same write at the same head waits a minute; each refusal in a row
// doubles the wait, up to half an hour.
func TestARefusedLabelWriteWaitsAMinuteDoublingToHalfAnHour(t *testing.T) {
	t.Parallel()
	for refusals, want := range map[int]time.Duration{
		1: time.Minute, 2: 2 * time.Minute, 3: 4 * time.Minute, 4: 8 * time.Minute, 5: 16 * time.Minute,
		6: 30 * time.Minute, 7: 30 * time.Minute, 1000: 30 * time.Minute,
	} {
		if got := refusedLabelWait(refusals); got != want {
			t.Errorf("the wait after %d refusals in a row is %s; want %s", refusals, got, want)
		}
	}
}
