package goingagent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/agentloop"
	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/changeplan"
)

func TestAnEndNamesOnlyACodeTheServerHasWordsFor(t *testing.T) {
	t.Parallel()
	codes := []string{
		"MODEL_CALL_TIME", "MODEL_REFUSED", "MODEL_CONTENT_FILTER", "MODEL_FAILED", "AGENT_KILLED",
		"CALL_FAILED", "CALL_REFUSED", "CALL_BUDGET", "OUTPUT_TOKEN_BUDGET", "GRANT_ENDED", "WRITE_NOT_APPROVED", "TOO_LARGE", "DECISION_TOO_LARGE",
		"SESSION_ENDED", "SIGN_IN_EXPIRED", "TOKEN_REVOKED", "TOKEN_EXPIRED", "MEMBERSHIP_ENDED", "SOURCE_LOST",
		"SCOPE_MISSING", "SCOPE_MISSING:person", "SCOPE_MISSING:approve", "SCOPE_MISSING:p0", "SCOPE_MISSING:settings", "SCOPE_MISSING:issue-create",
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
		{"a source the person lost", refused(apicode.AgentGrantEnded.FrameName(), "SOURCE_LOST"), agentwire.StateStopped, "SOURCE_LOST"},
		{"an ended grant inside another fault", fmt.Errorf("plan the change: %w", refused(apicode.AgentGrantEnded.FrameName(), "SESSION_ENDED")),
			agentwire.StateStopped, "SESSION_ENDED"},
		{"a revoked token", refused(apicode.AgentGrantEnded.FrameName(), "TOKEN_REVOKED"), agentwire.StateStopped, "TOKEN_REVOKED"},
		{"an ended membership", refused(apicode.AgentGrantEnded.FrameName(), "MEMBERSHIP_ENDED"), agentwire.StateStopped, "MEMBERSHIP_ENDED"},
		{"a scope the token does not hold", refused(apicode.AgentGrantEnded.FrameName(), "SCOPE_MISSING:p0"), agentwire.StateStopped, "SCOPE_MISSING:p0"},
		{"a scope the server could not name", refused(apicode.AgentGrantEnded.FrameName(), "SCOPE_MISSING"), agentwire.StateStopped, "SCOPE_MISSING"},
		{"a grant reason the server never named", refused(apicode.AgentGrantEnded.FrameName(), "SOMETHING_NEW"), agentwire.StateFailed, "GRANT_ENDED"},
		{"a grant end with no reason", refused(apicode.AgentGrantEnded.FrameName(), ""), agentwire.StateFailed, "GRANT_ENDED"},
		{"the call budget", refused(apicode.AgentCallBudget.FrameName(), ""), agentwire.StateStopped, "CALL_BUDGET"},
		{"a panic", refused(apicode.AgentCallPanicked.FrameName(), ""), agentwire.StateFailed, "AGENT_KILLED"},
		{"a write no longer approved", refused(apicode.AgentWriteNotApproved.FrameName(), ""), agentwire.StateFailed, "WRITE_NOT_APPROVED"},
		{"a call too large for the wire", refused(apicode.AgentTooLarge.FrameName(), ""), agentwire.StateFailed, "TOO_LARGE"},
		{"a decision whose choices take too many parts", refused(apicode.AgentDecisionTooLarge.FrameName(), ""), agentwire.StateFailed, "DECISION_TOO_LARGE"},
		{"a wrapped refusal", fmt.Errorf("change 2: %w", refused(apicode.AgentCallRefused.FrameName(), "")), agentwire.StateFailed, "CALL_REFUSED"},
		{"an unknown route", refused(apicode.AgentUnknownTool.FrameName(), ""), agentwire.StateFailed, "CALL_FAILED"},
		{"a stale lease", refused(apicode.AgentStaleLease.FrameName(), ""), agentwire.StateFailed, "CALL_FAILED"},
		{"a bad request", refused(apicode.AgentBadRequest.FrameName(), ""), agentwire.StateFailed, "CALL_FAILED"},
		{"a refused block", refused(apicode.AgentBlockRefused.FrameName(), ""), agentwire.StateFailed, "CALL_FAILED"},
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

func TestALogLineNamesARefusalByItsCodeAndNoneOfItsWords(t *testing.T) {
	t.Parallel()
	refusal := &agentwire.Error{Code: apicode.AgentCallRefused.FrameName(),
		Message: `Dispatch cannot say what the answer of "/api/v2/search-results?q=quasar+rainfall+tuesday" is made from, so a run may not read it`}
	for name, err := range map[string]error{
		"a refusal":                      refusal,
		"a refusal inside another error": fmt.Errorf("plan the change: %w", refusal),
	} {
		logged := apirefusal.LogFields(err)
		at := slices.Index(logged, any("refusal_code"))
		if at < 0 || logged[at+1] != refusal.Code {
			t.Errorf("%s: the log says %v, want the refusal's code %s", name, logged, refusal.Code)
		}
		if said := fmt.Sprint(logged...); strings.Contains(said, "quasar") || strings.Contains(said, "Dispatch cannot say") {
			t.Errorf("%s: the log says %s, which holds the words of the refusal", name, said)
		}
	}
}

func TestADecisionPastTheBytesACallMaySendIsNeverSentAndEndsTheRunAsTooLarge(t *testing.T) {
	t.Parallel()
	limit := agentwire.RequestLimit(agentwire.CallCall)
	frameOf := func(t *testing.T, request agentwire.CallRequest) int {
		t.Helper()
		body, err := json.Marshal(request)
		if err != nil {
			t.Fatal(err)
		}
		frame, err := json.Marshal(agentwire.Request{Version: agentwire.Version, Secret: make([]byte, agentwire.SecretSize), Call: agentwire.CallCall, Body: body})
		if err != nil {
			t.Fatal(err)
		}
		return len(frame)
	}
	reads := map[string]string{
		"/api/v2/projects?limit=200&offset=0": `{"items":[{"key":"DEMO","name":"Demo"}],"total":1}`,
		"/api/v2/users?limit=200&offset=0":    `{"items":[],"total":0}`,
		"/api/v2/issues/DEMO-1":               `{"key":"DEMO-1","title":"The export page","status":"todo"}`,
		"/api/v2/projects/DEMO/labels":        `{"labels":["wontfix"]}`,
	}
	wireOf := func() *fakeWire {
		wire := &fakeWire{}
		wire.answer = func(_ context.Context, request agentwire.CallRequest) (agentwire.CallAnswer, error) {
			switch {
			case request.Kind == agentwire.KindDecision:
				return agentwire.CallAnswer{Status: 200, Decision: decided(map[string]bool{"op:label_add": true, "add:DEMO-1:wontfix": true}, nil, request.Decision)}, nil
			case request.Kind == agentwire.KindPlan:
				return agentwire.CallAnswer{Status: 200, Body: []byte(`{"plan":1,"rows":[{"row":0,"tool":"dispatch","arguments":{}}]}`)}, nil
			case reads[readOf(request)] != "":
				return agentwire.CallAnswer{Status: 200, Body: []byte(reads[readOf(request)])}, nil
			}
			return agentwire.CallAnswer{Status: 200}, nil
		}
		return wire
	}
	sent := func(wire *fakeWire) []agentwire.CallRequest {
		var calls []agentwire.CallRequest
		for _, e := range wire.seen() {
			if e.call != nil {
				calls = append(calls, *e.call)
			}
		}
		return calls
	}
	questions := map[string]agentloop.Question{"asks": {Type: "noul", Instructions: "Does it ask?"}}
	decide := func(t *testing.T, fill int) ([]agentwire.CallRequest, error) {
		t.Helper()
		wire := wireOf()
		state := json.RawMessage(`{"notes":"` + strings.Repeat("a", fill) + `"}`)
		_, err := NewWork(&Agent{Wire: wire}, agentwire.ClaimedRun{ID: "run-large", LeaseToken: "lease-large"}).Decide(t.Context(), state, questions)
		return sent(wire), err
	}

	calls, err := decide(t, 1)
	if err != nil || len(calls) != 1 {
		t.Fatalf("a small decision was sent %d times and answered %v, want it sent once and answered", len(calls), err)
	}
	room := limit - frameOf(t, calls[0]) + 1

	calls, err = decide(t, room)
	if err != nil || len(calls) != 1 || frameOf(t, calls[0]) != limit {
		t.Fatalf("a decision whose frame is the %d bytes a call may send was sent %d times and answered %v, want it sent once in a frame of exactly %d bytes and answered",
			limit, len(calls), err, limit)
	}

	calls, err = decide(t, room+1)
	if len(calls) != 0 {
		t.Errorf("a decision one byte past the %d bytes a call may send was handed to the wire %d times, whose client refuses that frame unsent, want it never handed over",
			limit, len(calls))
	}
	if state, reason := ending(err); state != agentwire.StateFailed || reason != apicode.AgentTooLarge.FrameName() {
		t.Errorf("a decision one byte past the limit ended the run as %s, %q (error %v), want %s, %q",
			state, reason, err, agentwire.StateFailed, apicode.AgentTooLarge.FrameName())
	}

	wire := wireOf()
	run := agentwire.ClaimedRun{ID: "run-long-words", LeaseToken: "lease-long-words", Words: "label DEMO-1 wontfix " + strings.Repeat("a", limit),
		Line: agentwire.LineDo, Person: "person@example.com"}
	(&Agent{Wire: wire}).Work(t.Context(), run)
	said := wire.said()
	if len(said) == 0 || said[len(said)-1] != "end "+agentwire.StateFailed+" "+apicode.AgentTooLarge.FrameName() {
		t.Errorf("a run whose words no decision can carry did:\n%s\nwant it to end %s as %s", strings.Join(said, "\n"), agentwire.StateFailed, apicode.AgentTooLarge.FrameName())
	}
	for _, call := range sent(wire) {
		if frame := frameOf(t, call); frame > limit {
			t.Errorf("the run handed the wire a %s call of %d bytes, past the %d bytes a call may send", call.Kind, frame, limit)
		}
	}
}
