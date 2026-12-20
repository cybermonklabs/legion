package cievents_test

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

// The merge window's order run that DispatchChecks leaves out is the one the window posts: a rename
// of either constant fails here, so the window's own run never becomes CI evidence by drift.
func TestTheMergeOrderCheckIsTheWindowsOrderRun(t *testing.T) {
	t.Parallel()
	if cievents.MergeOrderCheck != mergewindow.OrderCheckRunName {
		t.Errorf("cievents.MergeOrderCheck = %q, mergewindow.OrderCheckRunName = %q; want one name", cievents.MergeOrderCheck, mergewindow.OrderCheckRunName)
	}
}
