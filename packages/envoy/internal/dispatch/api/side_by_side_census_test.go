package api

import (
	"bytes"
	"testing"
)

// The content-write census judges a test run. The side-by-side run's record and serve modes are no
// test run, so the census judges nothing there, and a binary of either mode exits on its own test's
// result.
func TestTheContentWriteCensusJudgesNothingInASideBySideMode(t *testing.T) {
	t.Parallel()
	unseen := contentWriteCensus{declared: 3, requested: 5, answered: 5}
	var judged, skipped bytes.Buffer
	if code := contentWriteVerdict(&judged, unseen, false); code != 1 || judged.Len() == 0 {
		t.Errorf("a test run whose recorder saw no document write: exit %d, wrote %q, want 1 and the reason", code, judged.String())
	}
	if code := contentWriteVerdict(&skipped, unseen, true); code != 0 || skipped.Len() != 0 {
		t.Errorf("a side-by-side mode: exit %d, wrote %q, want 0 and nothing", code, skipped.String())
	}
}
