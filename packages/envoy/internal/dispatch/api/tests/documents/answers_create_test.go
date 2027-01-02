//go:build testhooks

package documents_test

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchops/answers"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const answersRoute = "/api/v2/answers"

type decided struct {
	handler  http.Handler
	database *store.Store
	issue    string
	spec     string
	// ask is the question or the approval request that the decision is on, or "".
	ask string
}

func newDecided(t *testing.T, handler http.Handler, database *store.Store, on string) decided {
	t.Helper()
	issue := apitest.CreateInteractionIssue(t, handler, "BRK", t.Name(), "A spec.\n")
	d := decided{handler: handler, database: database, issue: issue.Key, spec: issue.PrimaryArtifactID}
	switch on {
	case "question":
		d.ask = testserver.OpenAskAs(t, handler, issue.Key, "session-asking", "Which option?")
	case "request":
		d.ask = testserver.OpenApprovalAsk(t, handler, issue.PrimaryArtifactID)
	}
	return d
}

func (d decided) body(t *testing.T, outcome string, more map[string]any) map[string]any {
	t.Helper()
	body := map[string]any{"outcome": outcome}
	if d.ask != "" {
		body["ask"], body["expected_edited_at"] = d.ask, testserver.ReadBlockAsk(t, d.handler, d.ask).EditedAt
	}
	switch outcome {
	case "approved":
		body["artifacts"] = d.read(1)
	case "changes_requested":
		body["artifacts"], body["reason"] = d.read(1), "Name the rollback path."
	case "declined":
		body["reason"] = "Not mine to say."
	case "answered":
		body["selected"] = []string{"Yes"}
	}
	maps.Copy(body, more)
	for name, value := range body {
		if value == left {
			delete(body, name)
		}
	}
	return body
}

// left is the value of a member that a body leaves out.
const left = "left out"

func (d decided) read(version int) []map[string]any {
	return []map[string]any{{"id": d.spec, "version": version}}
}

func (d decided) send(t *testing.T, body map[string]any) *httptest.ResponseRecorder {
	t.Helper()
	return apitest.DispatchRequest(t, d.handler, http.MethodPost, answersRoute, body, apitest.BrokerTestPerson)
}

func requireDecided(t *testing.T, what string, response *httptest.ResponseRecorder, status int) answers.GivenAnswer {
	t.Helper()
	apitest.RequireTaken(t, what, response, status)
	return apitest.DecodeBody[answers.GivenAnswer](t, response)
}

func requireAnswerRefused(t *testing.T, what string, response *httptest.ResponseRecorder, status int, code string) string {
	t.Helper()
	var refusal struct{ Code, Error string }
	err := json.Unmarshal(response.Body.Bytes(), &refusal)
	if err != nil || response.Code != status || refusal.Code != code || refusal.Error == "" ||
		!strings.HasPrefix(response.Header().Get("Content-Type"), "application/problem+json") {
		t.Fatalf("%s = %d %s %s, want the problem %d %s with its error", what, response.Code, response.Header().Get("Content-Type"), response.Body, status, code)
	}
	return refusal.Error
}

// written is every row that a decision writes.
func (d decided) written(t *testing.T) string {
	t.Helper()
	var held string
	if err := d.database.Pool.QueryRow(t.Context(), `
		select (select count(*) from artifact_reviews) || ' reviews, ' ||
		       (select count(*) from events where type in ('ask.answered', 'ask.resolved', 'artifact.approved', 'artifact.changes_requested')) || ' events, ' ||
		       coalesce((select string_agg(id || ' ' || state || ' ' || coalesce(answer::text, 'no answer') || ' ' || coalesce(resolution::text, 'no resolution'), ', ' order by id) from asks), 'no ask')
	`).Scan(&held); err != nil {
		t.Fatalf("read what the decisions wrote: %v", err)
	}
	return held
}

func (d decided) gate(t *testing.T) string {
	t.Helper()
	approval := apitest.ReadApproval(t, d.handler, d.spec).Approval
	if approval == nil {
		return "none"
	}
	return approval.State
}

func TestAPersonRecordsTheirDecisionAndCorrectsIt(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ on, outcome, kind, corrected string }{
		{"question", "answered", "answer", "answered"},
		{"question", "declined", "decline", ""},
		{"request", "approved", "answer", "changes_requested"},
		{"request", "changes_requested", "answer", "approved"},
		{"", "approved", "review", "changes_requested"},
		{"", "changes_requested", "review", "approved"},
	} {
		t.Run(strings.TrimSpace(c.on+" "+c.outcome), func(t *testing.T) {
			t.Parallel()
			handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
			d := newDecided(t, handler, database, c.on)
			body := d.body(t, c.outcome, nil)
			given := requireDecided(t, "the decision", d.send(t, body), http.StatusCreated)
			if given.ID == "" || given.Type != c.kind || given.Outcome != c.outcome || given.Actor.ID != apitest.BrokerTestPerson || (given.AskID != nil) != (d.ask != "") {
				t.Fatalf("the decision = %+v, want %s %s by %s", given, c.kind, c.outcome, apitest.BrokerTestPerson)
			}
			if reviewed := len(given.Artifacts) == 1 && given.Artifacts[0].ID == d.spec && given.Artifacts[0].Version == 1; reviewed != (c.on != "question") {
				t.Fatalf("the decision names the documents %+v, want the spec at version 1 for a review alone", given.Artifacts)
			}
			held := d.written(t)
			if again := requireDecided(t, "the same decision again", d.send(t, body), http.StatusOK); again.ID != given.ID {
				t.Fatalf("the same decision again = %s, want %s", again.ID, given.ID)
			}
			if now := d.written(t); now != held {
				t.Fatalf("the same decision again wrote %s, want %s", now, held)
			}
			if d.ask != "" {
				another, code := d.body(t, c.outcome, nil), "ASK_ANSWERED"
				switch c.outcome {
				case "answered":
					another["text"] = "On second thought."
				case "declined":
					another["reason"], code = "On second thought.", "ASK_RESOLVED"
				default:
					another = d.body(t, c.corrected, nil)
				}
				requireAnswerRefused(t, "another decision that replaces none", d.send(t, another), http.StatusConflict, code)
			}
			if c.corrected == "" {
				return
			}
			correction := d.body(t, c.corrected, map[string]any{"replaces": given.ID, "artifacts": left})
			if c.corrected == "answered" {
				correction["selected"] = []string{"No"}
			}
			corrected := requireDecided(t, "the correction", d.send(t, correction), http.StatusCreated)
			if corrected.ID == given.ID || corrected.Outcome != c.corrected {
				t.Fatalf("the correction = %+v, want another decision, %s", corrected, c.corrected)
			}
			if c.on != "question" && d.gate(t) != c.corrected {
				t.Fatalf("the document is %s after the correction, want %s", d.gate(t), c.corrected)
			}
			stale := d.body(t, c.corrected, map[string]any{"replaces": given.ID, "artifacts": left, "selected": left, "reason": left})
			if c.corrected == "answered" {
				stale["text"] = "Neither of them."
			} else {
				stale["reason"] = "Another reason."
			}
			requireAnswerRefused(t, "a correction of the decision that no longer stands", d.send(t, stale), http.StatusConflict, "ASK_ANSWER_CHANGED")
		})
	}
}

func TestADecisionCountsForWhatThePersonRead(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name, on, outcome string
		more              map[string]any
		status            int
		code, names       string
	}{
		{"edited_at left out", "question", "answered", map[string]any{"expected_edited_at": left}, http.StatusPreconditionRequired, "PRECONDITION_REQUIRED", "expected_edited_at"},
		{"the ask was edited", "question", "answered", map[string]any{"expected_edited_at": "2020-01-01T00:00:00Z"}, http.StatusConflict, "ASK_EDITED", ""},
		{"the ask waits on another", "question", "answered", map[string]any{"expected_waiting_on_person": "bob"}, http.StatusConflict, "ASK_WAITING_PERSON_CHANGED", ""},
		{"a request is open", "request", "approved", map[string]any{"ask": left, "expected_edited_at": left}, http.StatusConflict, "APPROVAL_REQUEST_MOVED", ""},
		{"a request for changes without a reason", "request", "changes_requested", map[string]any{"reason": " "}, http.StatusBadRequest, "INVALID_INPUT", "reason"},
		{"an approval without its documents", "request", "approved", map[string]any{"artifacts": left}, http.StatusBadRequest, "INVALID_INPUT", "artifacts"},
		{"an approval of a question", "question", "approved", nil, http.StatusBadRequest, "INVALID_INPUT", "outcome"},
		{"an answer to a request", "request", "answered", nil, http.StatusBadRequest, "INVALID_INPUT", "outcome"},
		{"a decline of a request", "request", "declined", nil, http.StatusConflict, "ASK_NOT_DECLINABLE", ""},
		{"a decline that corrects", "question", "declined", map[string]any{"replaces": "1"}, http.StatusBadRequest, "INVALID_INPUT", "replaces"},
		{"an empty answer", "question", "answered", map[string]any{"selected": []string{}, "text": " "}, http.StatusBadRequest, "INVALID_INPUT", "text"},
		{"no option of the ask", "question", "answered", map[string]any{"selected": []string{"Perhaps"}}, http.StatusBadRequest, "INVALID_INPUT", "selected"},
		{"an answer with a reason", "question", "answered", map[string]any{"reason": "Because."}, http.StatusBadRequest, "INVALID_INPUT", "reason"},
		{"an answer to nothing", "question", "answered", map[string]any{"ask": left, "expected_edited_at": left}, http.StatusBadRequest, "INVALID_INPUT", "ask"},
		{"an ask that is not there", "question", "answered", map[string]any{"ask": uuid.NewString()}, http.StatusNotFound, "ASK_NOT_FOUND", ""},
		{"a document that is not there", "", "approved", map[string]any{"artifacts": []map[string]any{{"id": uuid.NewString(), "version": 1}}}, http.StatusNotFound, "ARTIFACT_NOT_FOUND", ""},
		{"an outcome that is none", "question", "maybe", nil, http.StatusBadRequest, "INVALID_INPUT", "outcome"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
			d := newDecided(t, handler, database, c.on)
			before := d.written(t)
			if words := requireAnswerRefused(t, c.name, d.send(t, d.body(t, c.outcome, c.more)), c.status, c.code); !strings.Contains(words, c.names) {
				t.Fatalf("the refusal says %q, want it to name %s", words, c.names)
			}
			if after := d.written(t); after != before {
				t.Fatalf("the refusal wrote %s, want %s", after, before)
			}
		})
	}
	for _, on := range []string{"", "request"} {
		t.Run(strings.TrimSpace("the document has a newer version "+on), func(t *testing.T) {
			t.Parallel()
			handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
			d := newDecided(t, handler, database, on)
			body := d.body(t, "approved", nil)
			apitest.ReviseDocument(t, handler, d.spec, "A spec.", "Another spec.", 2)
			before := d.written(t)
			words := requireAnswerRefused(t, "an approval of version 1", d.send(t, body), http.StatusConflict, "REVIEW_VERSION_MOVED")
			if !strings.Contains(words, "version 1") || !strings.Contains(words, "version 2") {
				t.Fatalf("the refusal says %q, want both versions", words)
			}
			if after := d.written(t); after != before {
				t.Fatalf("the refusal wrote %s, want %s", after, before)
			}
			requireDecided(t, "the approval of version 2", d.send(t, d.body(t, "approved", map[string]any{"artifacts": d.read(2)})), http.StatusCreated)
		})
	}
}

func TestADecisionThatNoLongerStandsIsNotAnsweredAsStanding(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name, on, code string
		between        func(t *testing.T, d *decided)
	}{
		{"a newer review without a request", "request", "ASK_ANSWERED", func(t *testing.T, d *decided) {
			alone := *d
			alone.ask = ""
			requireDecided(t, "the request for changes", alone.send(t, alone.body(t, "changes_requested", nil)), http.StatusCreated)
		}},
		{"a newer version under a request", "request", "ASK_ANSWERED", func(t *testing.T, d *decided) {
			apitest.ReviseDocument(t, d.handler, d.spec, "A spec.", "Another spec.", 2)
		}},
		{"a newer version", "", "REVIEW_VERSION_MOVED", func(t *testing.T, d *decided) {
			apitest.ReviseDocument(t, d.handler, d.spec, "A spec.", "Another spec.", 2)
		}},
		{"a request opened since", "", "APPROVAL_REQUEST_MOVED", func(t *testing.T, d *decided) {
			testserver.OpenApprovalAsk(t, d.handler, d.spec)
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
			d := newDecided(t, handler, database, c.on)
			outcome := "approved"
			if c.code == "APPROVAL_REQUEST_MOVED" {
				outcome = "changes_requested"
			}
			body := d.body(t, outcome, nil)
			requireDecided(t, "the decision", d.send(t, body), http.StatusCreated)
			c.between(t, &d)
			before, gate := d.written(t), d.gate(t)
			requireAnswerRefused(t, "the same decision again", d.send(t, body), http.StatusConflict, c.code)
			if after := d.written(t); after != before || d.gate(t) != gate {
				t.Fatalf("the refusal wrote %s and left the document %s, want %s and %s", after, d.gate(t), before, gate)
			}
		})
	}
}

func TestAReviewWithoutARequestIsNotCorrectedWhileARequestIsOpen(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	d := newDecided(t, handler, database, "")
	given := requireDecided(t, "the request for changes", d.send(t, d.body(t, "changes_requested", nil)), http.StatusCreated)
	correction := d.body(t, "approved", map[string]any{"replaces": given.ID, "artifacts": left})
	apitest.ReviseDocument(t, handler, d.spec, "A spec.", "Another spec.", 2)
	d.ask = testserver.OpenApprovalAsk(t, handler, d.spec)
	before := d.written(t)
	requireAnswerRefused(t, "the correction", d.send(t, correction), http.StatusConflict, "APPROVAL_REQUEST_MOVED")
	if after := d.written(t); after != before {
		t.Fatalf("the refusal wrote %s, want %s", after, before)
	}
	requireDecided(t, "the approval that answers the request", d.send(t, d.body(t, "approved", map[string]any{"artifacts": d.read(2)})), http.StatusCreated)
}

func TestOnlyALivingDocumentIsReviewed(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	d := newDecided(t, handler, database, "")
	d.spec = apitest.UploadDocument(t, handler, "/api/v1/issues/"+d.issue, "notes.md", "# Notes\n\nOne.\n").Artifact.ID
	apitest.RetireTestDocument(t, database, d.spec)
	before := d.written(t)
	requireAnswerRefused(t, "an approval of a retired document", d.send(t, d.body(t, "approved", nil)), http.StatusConflict, "DOCUMENT_RETIRED")
	if after := d.written(t); after != before {
		t.Fatalf("the refusal wrote %s, want %s", after, before)
	}
}

func TestACarriedApprovalIsDecidedAnewAndNotCorrected(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.SettlingCarryDocuments(t, 20*time.Millisecond)
	issue := apitest.CreateInteractionIssue(t, handler, "BRK", "A carried approval", apitest.RestoreSpec)
	d := decided{handler: handler, database: database, issue: issue.Key, spec: issue.PrimaryArtifactID}
	given := requireDecided(t, "the approval", d.send(t, d.body(t, "approved", nil)), http.StatusCreated)
	testserver.AgentEdit(t, handler, d.spec, 2, apitest.ReplaceOp("behind a flag.", "behind a flag and a canary."))
	testserver.AgentEdit(t, handler, d.spec, 3, apitest.ReplaceOp("behind a flag and a canary.", "behind a flag."))
	apitest.RequireReviewCarriedWith(t, handler, d.spec, 3, 1, apitest.RestoreSentence(1), nil)
	carried := apitest.ListReviews(t, handler, d.spec)[0].ID
	before := d.written(t)
	for what, id := range map[string]string{"the person's approval": given.ID, "its carry": carried} {
		correction := d.body(t, "changes_requested", map[string]any{"replaces": id, "artifacts": left})
		words := requireAnswerRefused(t, "the correction of "+what, d.send(t, correction), http.StatusConflict, "REVIEW_VERSION_MOVED")
		if !strings.Contains(words, "version 1") || !strings.Contains(words, "version 3") {
			t.Errorf("the refusal to correct %s says %q, want the version approved and the newest one", what, words)
		}
	}
	if after := d.written(t); after != before || d.gate(t) != "approved" {
		t.Fatalf("the refusals wrote %s and left the document %s, want %s and approved", after, d.gate(t), before)
	}
	requireDecided(t, "a new decision on version 3", d.send(t, d.body(t, "changes_requested", map[string]any{"artifacts": d.read(3)})), http.StatusCreated)
	if d.gate(t) != "changes_requested" {
		t.Fatalf("the document is %s after the new decision, want changes_requested", d.gate(t))
	}
}

func TestTheCorrectionOfAnApprovalIsThePersonsOwn(t *testing.T) {
	t.Parallel()
	for _, on := range []string{"request", ""} {
		for first, second := range map[string]string{"approved": "changes_requested", "changes_requested": "approved"} {
			t.Run(strings.TrimSpace(first+" into "+second+" "+on), func(t *testing.T) {
				t.Parallel()
				rig := testserver.NewApproveOnlyRig(t, testserver.TestServerOptions{})
				pod := apitest.SignInApproveAnswer(rig.Caller.Jkt)
				pod.PersonPod = true
				rig.Broker.Says("the-token-of-a-pod", pod)
				rig.Broker.Says("the-token-of-an-agent", apitest.LiveNamedToken(rig.Caller.Jkt))
				d := newDecided(t, rig.Handler, rig.Database, on)
				given := requireDecided(t, "the decision", d.send(t, d.body(t, first, nil)), http.StatusCreated)
				correction := d.body(t, second, map[string]any{"replaces": given.ID, "artifacts": left})
				before, gate := d.written(t), d.gate(t)
				if gate != first {
					t.Fatalf("the document is %s after the decision, want %s", gate, first)
				}
				for _, refused := range []struct{ token, code string }{
					{rig.Person, "OAUTH_SCOPE_REQUIRED"}, {"the-token-of-a-pod", "PERSON_POD_TOKEN"}, {"the-token-of-an-agent", "OAUTH_SCOPE_REQUIRED"},
				} {
					requireAnswerRefused(t, "the correction by "+refused.token, rig.Send(t, refused.token, http.MethodPost, answersRoute, correction), http.StatusForbidden, refused.code)
					if after := d.written(t); after != before || d.gate(t) != gate {
						t.Fatalf("the refusal of %s wrote %s and left the document %s, want %s and %s", refused.token, after, d.gate(t), before, gate)
					}
				}
				requireDecided(t, "the correction by the person's approve-only token", rig.Send(t, rig.ApproveOnly, http.MethodPost, answersRoute, correction), http.StatusCreated)
				if d.gate(t) != second {
					t.Fatalf("the document is %s after the correction, want %s", d.gate(t), second)
				}
			})
		}
	}
}

func TestAnApproveOnlyTokenApprovesAndAnswersNoQuestion(t *testing.T) {
	t.Parallel()
	for _, key := range []string{"", "a-key-of-the-token"} {
		for _, c := range []struct{ on, outcome string }{
			{"question", "answered"}, {"question", "declined"}, {"request", "approved"}, {"", "changes_requested"},
		} {
			t.Run(strings.TrimSpace(c.outcome+" "+key), func(t *testing.T) {
				t.Parallel()
				rig := testserver.NewApproveOnlyRig(t, testserver.TestServerOptions{})
				d := newDecided(t, rig.Handler, rig.Database, c.on)
				request := rig.Caller.Presenting(t, http.MethodPost, answersRoute, rig.ApproveOnly, d.body(t, c.outcome, nil))
				if key != "" {
					request.Header.Set(contracts.IdempotencyKeyHeader, key)
				}
				before := d.written(t)
				response := rig.Serve(request)
				if c.on != "question" {
					requireDecided(t, "the approve-only token's "+c.outcome, response, http.StatusCreated)
					return
				}
				requireAnswerRefused(t, "the approve-only token's "+c.outcome, response, http.StatusForbidden, "APPROVE_ONLY_TOKEN")
				if after := d.written(t); after != before {
					t.Fatalf("the refusal wrote %s, want %s", after, before)
				}
				if kept := apitest.RequestKeysNaming(t, rig.Database, key); len(kept) != 0 {
					t.Fatalf("the refusal is kept under the person's key: %v", kept)
				}
			})
		}
	}
}

func TestAnApproveOnlyTokenReadsNoKeptAnswerToAQuestion(t *testing.T) {
	t.Parallel()
	rig := testserver.NewApproveOnlyRig(t, testserver.TestServerOptions{})
	d := newDecided(t, rig.Handler, rig.Database, "question")
	body := d.body(t, "answered", map[string]any{"text": "The words of the kept answer."})
	send := func(token string) *httptest.ResponseRecorder {
		request := rig.Caller.Presenting(t, http.MethodPost, answersRoute, token, body)
		request.Header.Set(contracts.IdempotencyKeyHeader, "one-key-for-both")
		return rig.Serve(request)
	}
	given := requireDecided(t, "the answer under a key", send(rig.Person), http.StatusCreated)
	kept := send(rig.Person)
	if requireDecided(t, "the answer again under its key", kept, http.StatusCreated).ID != given.ID || kept.Header().Get(contracts.IdempotencyReplayedHeader) == "" {
		t.Fatalf("the answer again under its key = %s with %v, want the kept answer %s", kept.Body, kept.Header(), given.ID)
	}
	refused := send(rig.ApproveOnly)
	requireAnswerRefused(t, "the key from an approve-only token", refused, http.StatusForbidden, "APPROVE_ONLY_TOKEN")
	if strings.Contains(refused.Body.String(), "kept answer") {
		t.Fatalf("the refusal holds the kept answer: %s", refused.Body)
	}
}

func TestARefusedDecisionStaysUnderItsKey(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	d := newDecided(t, handler, database, "question")
	body := d.body(t, "answered", map[string]any{"expected_edited_at": "2020-01-01T00:00:00Z"})
	var first string
	for _, what := range []string{"the refusal", "the kept refusal"} {
		request := apitest.WithPerson(apitest.BrokerRequest(t, http.MethodPost, answersRoute, body, "", ""), apitest.BrokerTestPerson)
		request.Header.Set(contracts.IdempotencyKeyHeader, "a-refused-decision")
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		requireAnswerRefused(t, what, response, http.StatusConflict, "ASK_EDITED")
		if key := response.Header().Get(contracts.IdempotencyKeyHeader); key == "" {
			t.Errorf("%s names no key: %v", what, response.Header())
		}
		if first == "" {
			first = response.Body.String()
		} else if response.Body.String() != first {
			t.Errorf("%s = %s, want %s", what, response.Body, fmt.Sprintf("%q", first))
		}
	}
}
