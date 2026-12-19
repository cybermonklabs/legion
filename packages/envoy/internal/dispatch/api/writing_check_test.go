package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/writingcheck"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

func TestTheWritingCheckActorRule(t *testing.T) {
	t.Parallel()
	for _, probe := range []struct {
		name      string
		actor     model.Actor
		exemption string
	}{
		{"an agent session", model.Actor{Kind: "session", ID: "s-writer"}, ""},
		{"a project's daemon", model.Actor{Kind: "session", ID: "legion-daemon:WCK"}, writingcheck.ExemptDaemon},
		{"a person for themselves", model.Actor{Kind: "user", ID: "alice"}, writingcheck.ExemptPerson},
		{"a person's token with no session", model.Actor{Kind: "user", ID: "alice", Act: &model.ActorAct{TokenID: "t"}}, writingcheck.ExemptPerson},
		{"a person's token acting for a session", model.Actor{Kind: "user", ID: "alice", Act: &model.ActorAct{Session: "s-writer"}}, ""},
		{"a person's token acting for the daemon", model.Actor{Kind: "user", ID: "alice", Act: &model.ActorAct{Session: "legion-daemon:WCK"}}, writingcheck.ExemptDaemon},
		{"Dispatch itself", model.Actor{Kind: "system", ID: "dispatch"}, writingcheck.ExemptSystem},
	} {
		if exemption := writingCheckExemption(probe.actor); exemption != probe.exemption {
			t.Errorf("%s: exemption %q, want %q", probe.name, exemption, probe.exemption)
		}
	}
}

func TestTheWritingCheckReadsTheBlocksANewVersionAdds(t *testing.T) {
	t.Parallel()
	previous := "# Plan\n\nThe first paragraph.\n\n- one item\n- two item\n\n| a | b |\n| - | - |\n| c | d |\n\n```\ncode; here\n\nstill code\n```\n"
	next := "# Plan\n\nThe first paragraph.\n\nA new paragraph.\n\n- one item\n- three item\n  - nested item\n\n| a | b |\n| - | - |\n| c | e |\n\n```\ncode; here\n\nstill code\n```\n"
	want := "A new paragraph.\n\n- three item\n\n- nested item\n\nc\n\ne"
	if got := addedMarkdownBlocks(previous, next); got != want {
		t.Errorf("added blocks = %q, want %q", got, want)
	}
	if got := addedMarkdownBlocks("", "One.\n\nTwo.\n"); got != "One.\n\nTwo." {
		t.Errorf("a first version = %q, want every block", got)
	}
}

// TestTheWritingCheckLeavesUnavailableDatabaseRefusalsToTheHandler: with no store, or a store with
// no pool, each write the check reads before its transaction - an approval request, a document
// upload and a rebuild from supplied markdown - is answered 503 DATABASE_UNAVAILABLE, as a write
// the check does not read is.
func TestTheWritingCheckLeavesUnavailableDatabaseRefusalsToTheHandler(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name     string
		database *store.Store
	}{
		{"no store", nil},
		{"no pool", &store.Store{}},
	} {
		t.Run(row.name, func(t *testing.T) {
			mux := http.NewServeMux()
			testcleanup.Add(t, Register(mux, t.Context(), Deps{
				Store:       row.database,
				AgentTokens: sharedAgentTokens(t, "agent-token"),
				Identity:    identity.HeaderIdentity{People: unrecordedPeople{}},
			}).Wait)
			for _, version := range []string{"/api/v1", "/api/v2"} {
				path := version + "/artifacts/" + uuid.NewString() + "/approval-requests"
				answer := agentRequest(t, mux, http.MethodPost, path, map[string]any{
					"summary": "The deployment checks passed.",
					"actor":   map[string]any{"kind": "session", "id": "approval-writer"},
				}, "agent-token")
				requireRefused(t, answer, http.StatusServiceUnavailable, "DATABASE_UNAVAILABLE")
			}
			upload := agentRequest(t, mux, http.MethodPost, "/api/v1/projects/WCK/artifacts", map[string]any{
				"name":    "notes",
				"content": "The deployment checks passed.\n",
				"actor":   map[string]any{"kind": "session", "id": "upload-writer"},
			}, "agent-token")
			requireRefused(t, upload, http.StatusServiceUnavailable, "DATABASE_UNAVAILABLE")
			for _, rebuild := range []string{"/api/v1/artifacts/%s/rebuild", "/api/v2/artifacts/%s/rebuilds"} {
				answer := dispatchRequest(t, mux, http.MethodPost, fmt.Sprintf(rebuild, uuid.NewString()),
					map[string]any{"markdown": "The deployment checks passed.\n"}, "alice")
				requireRefused(t, answer, http.StatusServiceUnavailable, "DATABASE_UNAVAILABLE")
			}
		})
	}
}

// TestTheWritingCheckStateSaysItRefusesNothing reads GET /writing-check at both versions: the
// rules the check applies, among them the phrasal-verb rule the write tests break (badRule), the
// rules it leaves out, each with why and none of them applied, why it runs no detector, the
// bundle's model and `refuses`, present and false. The written-rules refusal's setting is on, as a
// deployment sets it, and the state still says the check refuses nothing.
func TestTheWritingCheckStateSaysItRefusesNothing(t *testing.T) {
	t.Parallel()
	handler, _, _ := newTestServer(t, testServerOptions{writingRules: WritingRulesConfig{Refusal: true}})
	for _, target := range []string{"/api/v1/writing-check", "/api/v2/writing-check"} {
		response := dispatchRequest(t, handler, http.MethodGet, target, nil, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("GET %s: %d %s", target, response.Code, response.Body.String())
		}
		var members map[string]json.RawMessage
		if err := json.Unmarshal(response.Body.Bytes(), &members); err != nil {
			t.Fatalf("GET %s: %v", target, err)
		}
		if refuses, present := members["refuses"]; !present || string(refuses) != "false" {
			t.Errorf("GET %s: refuses = %s (present %v), want false", target, refuses, present)
		}
		for _, member := range []string{"rules", "rules_left_out", "detector", "bundle_model_id"} {
			if _, present := members[member]; !present {
				t.Errorf("GET %s answers no %s", target, member)
			}
		}
		state := decodeBody[writingCheckState](t, response)
		if !slices.Contains(state.Rules, badRule) || state.Detector.Reason == "" {
			t.Errorf("GET %s: rules %q, detector %+v, want %s among the rules and a reason for no detector", target, state.Rules, state.Detector, badRule)
		}
		if len(state.RulesLeftOut) == 0 {
			t.Errorf("GET %s leaves out no rule", target)
		}
		for _, left := range state.RulesLeftOut {
			if left.ID == "" || strings.TrimSpace(left.Reason) == "" {
				t.Errorf("GET %s leaves out %+v, want a rule and why", target, left)
			}
			if slices.Contains(state.Rules, left.ID) {
				t.Errorf("GET %s both applies and leaves out %s", target, left.ID)
			}
		}
	}
}

// TestAKeyedWriteBeneathTheWritingChecksWriterKeepsItsCanonicalAnswer: on a route the writing check
// reads, its writer (statusWriter, recordTakenWrites) stands between the recipients layer and the
// keyed layer's writer, and an array answer is still kept in its canonical form with its
// recipients beside it on the keyed writer (keyedBeneath), which a client that prefers recipients
// is answered as a value beside them.
func TestAKeyedWriteBeneathTheWritingChecksWriterKeepsItsCanonicalAnswer(t *testing.T) {
	t.Parallel()
	value := []string{"receiving séance 雪"}
	encoded, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	request := httptest.NewRequest(http.MethodPost, "/api/v1/array-write", nil)
	canonical := &keyedAnswer{w: httptest.NewRecorder(), request: request}
	(&server{}).nameWriteRecipients(func(w http.ResponseWriter, r *http.Request) { WriteJSON(w, http.StatusOK, value) })(
		&statusWriter{ResponseWriter: canonical}, request)
	if canonical.body.String() != string(encoded)+"\n" || canonical.recipients == nil {
		t.Fatalf("the keyed answer beneath the writing check's writer was kept as %s with recipients %v, "+
			"not in its canonical form beside its recipients", canonical.body.String(), canonical.recipients)
	}
	request.Header.Set("Prefer", recipientPreference)
	response := httptest.NewRecorder()
	if err := deliverWriteAnswer(response, request, canonical.finalStatus(), canonical.Header().Clone(), canonical.body.Bytes(), canonical.recipients); err != nil {
		t.Fatal(err)
	}
	var answer struct {
		Value      []string               `json:"value"`
		Recipients *model.WriteRecipients `json:"write_recipients"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &answer); err != nil || !slices.Equal(answer.Value, value) || answer.Recipients == nil {
		t.Fatalf("a client that prefers recipients was answered %s (%v), want the value beside its recipients", response.Body.String(), err)
	}
}

// panickingChecker is a writing check checker that panics on every write it reads.
type panickingChecker struct{ value string }

func (c panickingChecker) Check(context.Context, []writingcheck.Field) writingcheck.Result {
	panic(c.value)
}

// TestAPanicOfTheWritingCheckFailsNoWrite: a write whose checker panics answers 201 and stores its
// text, and its row records check_fault with its reader, the panic in its detail and no rule. One
// error line names the panic, with the stack it was raised on, the route and the write's
// Idempotency-Key. The writes after it record their rows as before: a person's, which the checker
// does not read, and a session's once the server runs the bundle's checker again.
func TestAPanicOfTheWritingCheckFailsNoWrite(t *testing.T) {
	// Not parallel: it swaps the default logger (captureLog, logtest.SetDefault), which the
	// writing check logs through.
	logged := captureLog(t)
	rig := newWritingCheckRig(t)
	const fault = "a rule met text it cannot read"
	rig.served.checker = panickingChecker{value: fault}
	comments := "/api/v1/issues/" + rig.fixture.issue + "/comments"
	key := uuid.NewString()
	id := rig.created("a comment whose check panics",
		rig.asSession(http.MethodPost, comments, map[string]any{"body": badProse}, contracts.IdempotencyKeyHeader, key))
	var body string
	if err := rig.database.Pool.QueryRow(context.Background(), `select body from comments where id = $1`, id).Scan(&body); err != nil ||
		!strings.Contains(body, badProse) {
		t.Fatalf("the comment whose check panicked stored %q (%v), want its text", body, err)
	}
	if event := rig.lastEvent("a comment whose check panics"); event.Outcome != store.WritingCheckFault ||
		!strings.Contains(event.Detail, fault) || len(event.Rules) != 0 || event.Reader != "alice" {
		t.Errorf("a comment whose check panics: event = %+v, want %s naming the panic, with no rule and reader alice", event, store.WritingCheckFault)
	}
	if lines := logged.Lines(fault); strings.Count(lines, "\n") != 1 || !strings.Contains(lines, "level=ERROR") ||
		!strings.Contains(lines, "panickingChecker") || !strings.Contains(lines, "/api/v1/issues/{key}/comments") || !strings.Contains(lines, key) {
		t.Errorf("the panic was logged as %q, want one error line naming it, the stack it was raised on, its route and its key", lines)
	}

	rig.clearEvents()
	if response := dispatchRequest(t, rig.handler, http.MethodPost, comments, map[string]any{"body": badProse}, "alice"); response.Code != http.StatusCreated {
		t.Fatalf("a person's comment beside the panicking checker: %d %s", response.Code, response.Body.String())
	}
	if event := rig.lastEvent("a person's comment beside the panicking checker"); event.Outcome != store.WritingCheckExemptPerson {
		t.Errorf("a person's comment beside the panicking checker: event = %+v, want %s", event, store.WritingCheckExemptPerson)
	}
	rig.served.checker = nil
	rig.clearEvents()
	if response := rig.asSession(http.MethodPost, comments, map[string]any{"body": badProse}); response.Code != http.StatusCreated {
		t.Fatalf("a session's comment once the checker reads again: %d %s", response.Code, response.Body.String())
	}
	if event := rig.lastEvent("a session's comment once the checker reads again"); event.Outcome != store.WritingCheckFindings {
		t.Errorf("a session's comment once the checker reads again: event = %+v, want %s", event, store.WritingCheckFindings)
	}
}
