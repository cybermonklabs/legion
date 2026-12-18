//go:build testhooks

package pmdoc

import (
	"testing"
)

// The version a stored tree is keyed by is the constant until a test moves it, and the move is
// put back by the function the setter answers, so a test that raises the version leaves the ones
// after it reading at DisplayTreeVersion.
func TestSetDisplayTreeVersionForTestMovesTheVersionAndPutsItBack(t *testing.T) {
	if now := DisplayTreeVersionNow(); now != DisplayTreeVersion {
		t.Fatalf("DisplayTreeVersionNow() = %d before any test moved it, want DisplayTreeVersion %d", now, DisplayTreeVersion)
	}
	restore := SetDisplayTreeVersionForTest(DisplayTreeVersion + 7)
	if now := DisplayTreeVersionNow(); now != DisplayTreeVersion+7 {
		t.Errorf("DisplayTreeVersionNow() = %d while the test stands at %d", now, DisplayTreeVersion+7)
	}
	restore()
	if now := DisplayTreeVersionNow(); now != DisplayTreeVersion {
		t.Errorf("DisplayTreeVersionNow() = %d after the restore, want DisplayTreeVersion %d", now, DisplayTreeVersion)
	}
}
