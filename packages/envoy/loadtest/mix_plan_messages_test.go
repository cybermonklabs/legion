package main

import (
	"testing"
	"time"
)

// TestThePlanCountsNoSessionMessagesUnderMixOnly: a run with -mix-only sends the one route it names
// and no session message (startMessages), so its plan counts none. The control is the same mix
// without -mix-only, whose plan counts the sessions' messages.
func TestThePlanCountsNoSessionMessagesUnderMixOnly(t *testing.T) {
	t.Parallel()
	whole := planMix(mixTestSetup(t, mixReplayOptions{}), time.Minute, requestStream)
	if whole.Messages == 0 {
		t.Fatalf("the plan of the whole mix counts no session message (%d sessions), so the control shows nothing", whole.Sessions)
	}
	only := planMix(mixTestSetup(t, mixReplayOptions{only: "GET /api/v1/issues/{key}/events"}), time.Minute, requestStream)
	if only.Messages != 0 {
		t.Errorf("the plan under -mix-only counts %d session messages, want none: the run sends none", only.Messages)
	}
}
