package goingagent

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/agentloop"
	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/changeplan"
)

func TestAnEndNamesOnlyACodeTheServerHasWordsFor(t *testing.T) {
	t.Parallel()
	codes := []string{
		"MODEL_CALL_TIME", "MODEL_REFUSED", "MODEL_CONTENT_FILTER", "MODEL_FAILED", "AGENT_KILLED",
		"CALL_FAILED", "CALL_REFUSED", "CALL_BUDGET", "OUTPUT_TOKEN_BUDGET", "GRANT_ENDED", "WRITE_NOT_APPROVED",
		"SESSION_ENDED", "SIGN_IN_EXPIRED", "TOKEN_REVOKED", "TOKEN_EXPIRED", "MEMBERSHIP_ENDED", "SOURCE_LOST",
	}
	if got, want := slices.Sorted(slices.Values(EndCodes)), slices.Sorted(slices.Values(codes)); !slices.Equal(got, want) {
		t.Fatalf("EndCodes = %v, want %v", got, want)
	}
	refused := func(code, reason string) error {
		return &agentwire.Error{Code: code, Message: "the server's words for " + code, Reason: reason}
	}
	for _, tc := range []struct {
		name          string
		err           error
		state, reason string
	}{
		{"a call past its own time", fmt.Errorf("plan: %w", context.DeadlineExceeded), agentwire.StateStopped, "MODEL_CALL_TIME"},
		{"a model past its time", changeplan.ModelFault{Fault: agentloop.FaultTime}, agentwire.StateStopped, "MODEL_CALL_TIME"},
		{"a call cut at its level's output tokens", changeplan.ModelFault{Fault: agentloop.FaultLength}, agentwire.StateStopped, "OUTPUT_TOKEN_BUDGET"},
		{"a refusing model", changeplan.ModelFault{Fault: agentloop.FaultRefusal}, agentwire.StateFailed, "MODEL_REFUSED"},
		{"a filtered model", changeplan.ModelFault{Fault: agentloop.FaultContentFilter}, agentwire.StateFailed, "MODEL_CONTENT_FILTER"},
		{"a malformed answer", changeplan.ModelFault{Fault: agentloop.FaultMalformed}, agentwire.StateFailed, "MODEL_FAILED"},
		{"an error of the agent's own", errors.New("read /api/v2/projects: unexpected end of JSON input"), agentwire.StateFailed, "CALL_FAILED"},
		{"a source the person lost", refused(agentwire.CodeGrantEnded, "SOURCE_LOST"), agentwire.StateStopped, "SOURCE_LOST"},
		{"a revoked token", refused(agentwire.CodeGrantEnded, "TOKEN_REVOKED"), agentwire.StateStopped, "TOKEN_REVOKED"},
		{"an ended membership", refused(agentwire.CodeGrantEnded, "MEMBERSHIP_ENDED"), agentwire.StateStopped, "MEMBERSHIP_ENDED"},
		{"a grant reason the server never named", refused(agentwire.CodeGrantEnded, "SOMETHING_NEW"), agentwire.StateFailed, "GRANT_ENDED"},
		{"a grant end with no reason", refused(agentwire.CodeGrantEnded, ""), agentwire.StateFailed, "GRANT_ENDED"},
		{"the call budget", refused(agentwire.CodeCallBudget, ""), agentwire.StateStopped, "CALL_BUDGET"},
		{"a panic", refused(agentwire.CodeCallPanicked, ""), agentwire.StateFailed, "AGENT_KILLED"},
		{"a write no longer approved", refused(agentwire.CodeWriteNotApproved, ""), agentwire.StateFailed, "WRITE_NOT_APPROVED"},
		{"a wrapped refusal", fmt.Errorf("change 2: %w", refused(agentwire.CodeCallRefused, "")), agentwire.StateFailed, "CALL_REFUSED"},
		{"an unknown route", refused(agentwire.CodeUnknownTool, ""), agentwire.StateFailed, "CALL_FAILED"},
		{"a stale lease", refused(agentwire.CodeStaleLease, ""), agentwire.StateFailed, "CALL_FAILED"},
		{"a bad request", refused(agentwire.CodeBadRequest, ""), agentwire.StateFailed, "CALL_FAILED"},
		{"a refused block", refused(agentwire.CodeBlockRefused, ""), agentwire.StateFailed, "CALL_FAILED"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			state, reason := ending(tc.err)
			if state != tc.state || reason != tc.reason {
				t.Errorf("ending = %s, %q; want %s, %q", state, reason, tc.state, tc.reason)
			}
			if !slices.Contains(EndCodes, reason) {
				t.Errorf("the reason %q is no end code", reason)
			}
		})
	}
}
