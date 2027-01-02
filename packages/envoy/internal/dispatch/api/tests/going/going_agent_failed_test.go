//go:build testhooks

package going_test

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/going"
)

// TestAFailedAgentCallNamesNoTextOfItsFault: a call the server could not answer is refused with
// CALL_FAILED and fixed words that name the call, never the words of the fault, which only the
// server's log describes; a lease the run no longer holds is still STALE_LEASE.
func TestAFailedAgentCallNamesNoTextOfItsFault(t *testing.T) {
	t.Parallel()
	fault := fmt.Errorf("read the lease: %w", errors.New(`password authentication failed for user "dispatch_owner" at 10.0.0.7`))
	for _, call := range []string{agentwire.CallClaim, agentwire.CallCall, agentwire.CallRenew, agentwire.CallEnd} {
		refusal := going.GoingWorkerErrorForTest(call, "run-1", fault)
		if refusal == nil || refusal.Code != apicode.AgentCallFailed.FrameName() {
			t.Fatalf("%s: refusal = %+v, want %s", call, refusal, apicode.AgentCallFailed.FrameName())
		}
		for _, words := range []string{"password", "dispatch_owner", "10.0.0.7", "read the lease"} {
			if strings.Contains(refusal.Message, words) {
				t.Errorf("%s: the refusal %q holds %q of the fault", call, refusal.Message, words)
			}
		}
		if !strings.Contains(refusal.Message, call) {
			t.Errorf("%s: the refusal %q does not name its call", call, refusal.Message)
		}
	}
	if refusal := going.GoingWorkerErrorForTest(agentwire.CallCall, "run-1", pgx.ErrNoRows); refusal == nil || refusal.Code != apicode.AgentStaleLease.FrameName() {
		t.Errorf("a lost lease: refusal = %+v, want %s", refusal, apicode.AgentStaleLease.FrameName())
	}
}
