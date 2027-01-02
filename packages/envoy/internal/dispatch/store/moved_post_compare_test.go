//go:build testhooks

package store_test

import (
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/messagedrop"
)

// TestTheComparisonAsksForTheProjectsThatAnAttemptTakesOver holds the two texts together: a comparison that asks for other projects
// of an error than the stamp takes over would keep the message tables for good, or drop them before the comment holds each project.
func TestTheComparisonAsksForTheProjectsThatAnAttemptTakesOver(t *testing.T) {
	t.Parallel()
	if want := store.ErrorProjectsOfForTest("held", "own"); !strings.Contains(messagedrop.CompareSQL, want) {
		t.Errorf("the comparison does not hold %q", want)
	}
}
