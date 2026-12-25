//go:build natslive

package nativeaccounts_test

import (
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/nativeaccounts"
)

// The private native families are ENVOY_NOTIFICATIONS' subjects by provisioning's declaration
// (NotificationsSubjects), never by the listener's (bus.StreamCarriedSubjects), so the listener's
// stream configuration never adds them and no consumer filter over its subjects reaches them.
func TestEveryPrivateNativeSubjectIsANotificationsSubject(t *testing.T) {
	t.Parallel()
	private := bus.PrivateNativeSubjects()
	if len(private) == 0 {
		t.Fatal("bus.PrivateNativeSubjects() names no family")
	}
	declared, carried := nativeaccounts.NotificationsSubjects(), bus.StreamCarriedSubjects()
	for _, family := range private {
		if !slices.Contains(declared, family) {
			t.Errorf("NotificationsSubjects() = %q, want the private native family %s among them", declared, family)
		}
		if slices.Contains(carried, family) {
			t.Errorf("bus.StreamCarriedSubjects() = %q holds the private native family %s, which provisioning alone declares", carried, family)
		}
	}
}
