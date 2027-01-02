//go:build testhooks

package asks_test

import (
	"context"
	"errors"
	"net/http"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/conversationkit"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/usecases/asking"
)

var approvalReviewer = model.Actor{Kind: "user", ID: "alice", Proven: true}

type approvalTransactionFixture struct {
	handler http.Handler
	db      *store.Store
	uses    *asking.Asks
	issue   string
	spec    string
	sibling string
	askID   string
}

func newApprovalTransactionFixture(t *testing.T, name string) approvalTransactionFixture {
	t.Helper()
	options := testserver.TestServerOptions{}
	if name == "unsettled sibling" {
		options.DocumentClock = clocktest.Held()
		options.BrowserPeers = true
	}
	handler, db, _, served := testserver.NewRegisteredTestServer(t, options)
	issue := apitest.CreateInteractionIssue(t, handler, "REV", t.Name(), "A spec.\n")
	return openApprovalTransaction(t, handler, db, conversationkit.Of(served.Server).AskUses(), issue.Key, issue.PrimaryArtifactID)
}

func openApprovalTransaction(t *testing.T, handler http.Handler, db *store.Store, uses *asking.Asks, issue, spec string) approvalTransactionFixture {
	t.Helper()
	verification := apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue, "verification.md", "# Verification\n\nOne.\n")
	response := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+spec+"/approval-requests",
		map[string]any{"actor": apitest.SessionActor(), "include_verification": true})
	apitest.RequireTaken(t, "open approval request", response, http.StatusCreated)
	opened := apitest.DecodeBody[apitest.ApprovalRequestAsk](t, response).Ask
	if opened == nil || len(opened.Approval.Documents) != 2 {
		t.Fatalf("open approval = %+v, want a request for two documents", opened)
	}
	return approvalTransactionFixture{handler: handler, db: db, uses: uses, issue: issue, spec: spec, sibling: verification.Artifact.ID, askID: opened.ID}
}

func TestGuardedApprovalRequestTransaction(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"success", "waiting on nobody", "waiting on agent", "changed sibling", "unsettled sibling", "missing sibling"} {
		t.Run(name, func(t *testing.T) {
			f := newApprovalTransactionFixture(t, name)
			act := f.approve(nil)
			var want string
			switch name {
			case "waiting on nobody":
				if _, err := f.db.Pool.Exec(t.Context(), `update asks set asked_of = '' where id = $1`, f.askID); err != nil {
					t.Fatal(err)
				}
				f.requireWaiting(t, "human", "")
				want = "ASK_WAITING_PERSON_CHANGED"
			case "waiting on agent":
				apitest.ReviseDocument(t, f.handler, f.sibling, "One.", "Two.", 2)
				f.requireWaiting(t, "agent", "alice")
				act.Versions[f.sibling] = 2
				act.EditedAt = testserver.ReadBlockAsk(t, f.handler, f.askID).EditedAt
				want = "ASK_WAITING_PERSON_CHANGED"
			case "changed sibling":
				apitest.ReviseDocument(t, f.handler, f.sibling, "One.", "Two.", 2)
				want = "REVIEW_VERSION_MOVED"
			case "unsettled sibling":
				f.plantUnsettledSibling(t)
				want = "REVIEW_VERSION_MOVED"
			case "missing sibling":
				delete(act.Versions, f.sibling)
				want = "APPROVAL_REQUEST_MOVED"
			}
			before := f.state(t)
			acted, err := f.act(t.Context(), act)
			if want != "" {
				requireApprovalRefusal(t, err, want)
				f.requireUnchanged(t, before)
				return
			}
			f.requireWritten(t, acted, err, "Approve", "approved", 1)
			standing := f.state(t)
			again, err := f.act(t.Context(), act)
			if err != nil || !again.Repeated || again.ID != acted.ID || len(again.Events) != 0 {
				t.Fatalf("the same act again = %+v, %v, want act %s and nothing written", again, err, acted.ID)
			}
			f.requireUnchanged(t, standing)
		})
	}
	t.Run("stale edited at", func(t *testing.T) {
		f := newApprovalTransactionFixture(t, "")
		f.requireWaiting(t, "human", "alice")
		original := testserver.ReadBlockAsk(t, f.handler, f.askID)
		reply := apitest.DispatchRequest(t, f.handler, http.MethodPost, "/api/v1/issues/"+f.issue+"/comments",
			map[string]any{"body": "Clarify the summary before I approve.", "ask_id": f.askID}, "alice")
		apitest.RequireTaken(t, "reply to the approval request", reply, http.StatusCreated)
		f.requireWaiting(t, "agent", "alice")

		const summary = "The documents cover the staged rollout."
		response := apitest.SessionRequest(t, f.handler, http.MethodPost, "/api/v1/artifacts/"+f.spec+"/approval-requests",
			map[string]any{"actor": apitest.SessionActor(), "include_verification": true, "summary": summary})
		apitest.RequireTaken(t, "renew the approval with an edited summary", response, http.StatusCreated)
		current := testserver.ReadBlockAsk(t, f.handler, f.askID)
		if original.Approval == nil || current.Approval == nil || current.EditedAt == nil || reflect.DeepEqual(current.EditedAt, original.EditedAt) ||
			!strings.Contains(current.Question, summary) || !reflect.DeepEqual(current.Approval.Documents, original.Approval.Documents) {
			t.Fatalf("renewed request = %+v, want a new summary and edit timestamp for the same documents", current)
		}
		f.requireWaiting(t, "human", "alice")

		act := f.approve(original.EditedAt)
		before := f.state(t)
		_, err := f.act(t.Context(), act)
		requireApprovalRefusal(t, err, "ASK_EDITED")
		f.requireUnchanged(t, before)

		act.EditedAt = current.EditedAt
		acted, err := f.act(t.Context(), act)
		f.requireWritten(t, acted, err, "Approve", "approved", 1)
	})
}

func TestApprovalCorrectionTransaction(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"success", "superseded sibling review", "changed sibling", "unsettled sibling", "another act stands", "unknown act", "another person"} {
		t.Run(name, func(t *testing.T) {
			f := newApprovalTransactionFixture(t, name)
			apitest.ReviewDocument(t, f.handler, f.spec, "alice", "changes_requested", "Clarify the condition.")
			answered := testserver.ReadBlockAsk(t, f.handler, f.askID)
			if answered.Answer == nil || !reflect.DeepEqual(answered.Answer.Selected, []string{"Request changes"}) {
				t.Fatalf("original answer = %+v, want a request for changes", answered.Answer)
			}
			act := f.correct(t, answered.EditedAt)
			var want string
			switch name {
			case "superseded sibling review":
				apitest.ReviewDocument(t, f.handler, f.sibling, "alice", "approved", "Another review of the same version.")
				want = "ASK_ANSWER_CHANGED"
			case "changed sibling":
				apitest.ReviseDocument(t, f.handler, f.sibling, "One.", "Two.", 2)
				want = "REVIEW_VERSION_MOVED"
			case "unsettled sibling":
				f.plantUnsettledSibling(t)
				want = "REVIEW_VERSION_MOVED"
			case "another act stands":
				between := act
				between.Outcome, between.Text = asking.ChangesRequested, new("Clarify the second condition.")
				if _, err := f.act(t.Context(), between); err != nil {
					t.Fatal(err)
				}
				want = "ASK_ANSWER_CHANGED"
			case "unknown act":
				act.Replaces = "9000000000000000000"
				want = "ANSWER_NOT_FOUND"
			case "another person":
				act.by = model.Actor{Kind: "user", ID: "bob", Proven: true}
				want = "NOT_ANSWERER"
			}
			before := f.state(t)
			acted, err := f.act(t.Context(), act)
			if want != "" {
				requireApprovalRefusal(t, err, want)
				f.requireUnchanged(t, before)
				return
			}
			f.requireWritten(t, acted, err, "Approve", "approved", 2)
		})
	}
}

func TestAnEditThatWasPutBackRefusesNoApproval(t *testing.T) {
	t.Parallel()
	f := newApprovalTransactionFixture(t, "unsettled sibling")
	documents := testserver.DocumentServiceIn(t, f.uses.Docs)
	stored := apitest.StoredUpdateCount(t, f.db, f.sibling)
	apitest.ReplaceTextAsABrowserDoes(t, documents, f.sibling, "One.", "Two.")
	apitest.ReplaceTextAsABrowserDoes(t, documents, f.sibling, "Two.", "One.")
	apitest.AwaitStoredUpdates(t, f.db, f.sibling, stored+2)
	acted, err := f.act(t.Context(), f.approve(nil))
	f.requireWritten(t, acted, err, "Approve", "approved", 1)
}

func TestADeclineIsFinalAndCorrectsNothing(t *testing.T) {
	t.Parallel()
	f := newApprovalTransactionFixture(t, "")
	refused := func(code string, act asking.Act) {
		t.Helper()
		_, err := f.act(t.Context(), personsAct{by: approvalReviewer, Act: act})
		requireApprovalRefusal(t, err, code)
	}
	decide := func(ask, outcome string) string {
		t.Helper()
		act := asking.Act{Outcome: outcome, AskID: ask, Text: new("Not mine to say.")}
		acted, err := f.act(t.Context(), personsAct{by: approvalReviewer, Act: act})
		if err != nil {
			t.Fatalf("%s: %v", outcome, err)
		}
		return acted.ID
	}
	answered := testserver.OpenAskAs(t, f.handler, f.issue, "session-asking", "Which option?")
	refused("INVALID_INPUT", asking.Act{Outcome: asking.Declined, AskID: answered, Replaces: decide(answered, asking.Answered)})
	declined := testserver.OpenAskAs(t, f.handler, f.issue, "session-asking", "Which other option?")
	refused("ASK_RESOLVED", asking.Act{Outcome: asking.Answered, AskID: declined, Text: new("Yes."), Replaces: decide(declined, asking.Declined)})
}

func TestAReviewWithoutARequestIsOfOneDocument(t *testing.T) {
	t.Parallel()
	f := newApprovalTransactionFixture(t, "")
	before := f.state(t)
	for _, versions := range []map[string]int{nil, {f.spec: 1, f.sibling: 1}} {
		_, err := f.act(t.Context(), personsAct{by: approvalReviewer, Act: asking.Act{Outcome: asking.Approved, Versions: versions}})
		requireApprovalRefusal(t, err, "INVALID_INPUT")
	}
	f.requireUnchanged(t, before)
}

func TestApprovalCorrectionRerunsSpecForm(t *testing.T) {
	t.Parallel()
	handler, db, deps := testserver.NewTestServer(t, testserver.TestServerOptions{})
	tree := testserver.SeedSpecFormTree(t, handler, db, deps)
	fault := testserver.FormFaults[0]
	issue := apitest.CreateFormIssue(t, handler, tree.Root, "The correction must check the form", fault.Document(fault.Broken))
	deps.SpecForm = *testserver.SpecFormOn(t, tree.Root, deps.Origins, deps.Docs)
	uses := conversationkit.Of(testserver.DirectServer(deps).Server).AskUses()
	f := openApprovalTransaction(t, handler, db, uses, issue.Key, issue.PrimaryArtifactID)
	apitest.ReviewDocument(t, handler, f.spec, "alice", "changes_requested", "Use one or two sentences.")
	answered := testserver.ReadBlockAsk(t, handler, f.askID)
	if answered.Answer == nil {
		t.Fatal("the changes request did not answer the ask")
	}
	before := f.state(t)
	ctx := core.WithHeldViewer(t.Context(), model.Viewer{Person: approvalReviewer.ID, Restricted: true, Sees: []string{"ACME"}})
	_, err := f.act(ctx, f.correct(t, answered.EditedAt))
	if err == nil || !strings.Contains(err.Error(), fault.Detail) {
		t.Fatalf("approval correction = %v, want the form refusal %q", err, fault.Detail)
	}
	f.requireUnchanged(t, before)
}

type personsAct struct {
	asking.Act
	by model.Actor
}

func (f approvalTransactionFixture) approve(editedAt *string) personsAct {
	return personsAct{by: approvalReviewer, Act: asking.Act{
		Outcome: asking.Approved, AskID: f.askID, EditedAt: editedAt, WaitingOn: new("alice"), Versions: map[string]int{f.spec: 1, f.sibling: 1},
	}}
}

func (f approvalTransactionFixture) correct(t *testing.T, editedAt *string) personsAct {
	t.Helper()
	decisions, err := asks.DecisionsUnchecked(t.Context(), f.db.Pool, f.askID)
	if err != nil || len(decisions) != 1 {
		t.Fatalf("decisions of %s = %+v, %v, want the one to correct", f.askID, decisions, err)
	}
	return personsAct{by: approvalReviewer, Act: asking.Act{
		Outcome: asking.Approved, AskID: f.askID, EditedAt: editedAt, Replaces: decisions[0].ID(),
	}}
}

func (f approvalTransactionFixture) act(ctx context.Context, act personsAct) (asking.Acted, error) {
	return f.uses.Act(ctx, act.Act, act.by, func(context.Context, store.Tx, asking.Acted) error { return nil })
}

func (f approvalTransactionFixture) plantUnsettledSibling(t *testing.T) {
	t.Helper()
	peer := apitest.ConnectBrowserPeer(t, testserver.DocumentServiceIn(t, f.uses.Docs), f.sibling)
	stored := apitest.StoredUpdateCount(t, f.db, f.sibling)
	peer.AppendParagraph(t, "An edit after the reviewed version.")
	peer.Barrier(t)
	apitest.AwaitStoredUpdates(t, f.db, f.sibling, stored+1)
	if approval := apitest.ReadApproval(t, f.handler, f.sibling).Approval; approval == nil || approval.LatestVersion != 1 {
		t.Fatalf("sibling approval = %+v, want the original settled version", approval)
	}
}

func (f approvalTransactionFixture) requireWaiting(t *testing.T, turn, person string) {
	t.Helper()
	facts, err := asks.FactsUnchecked(t.Context(), f.db.Pool, f.askID)
	if err != nil || facts.Turn != turn {
		t.Fatalf("stored turn = %q, %v, want %q", facts.Turn, err, turn)
	}
	request, err := asks.OpenRequestUnchecked(t.Context(), f.db.Pool, f.spec)
	if err != nil || request == nil || request.ID != f.askID {
		t.Fatalf("read open approval %s: %+v, %v", f.askID, request, err)
	}
	have, err := asks.WaitsOn(t.Context(), f.db.Pool, *request)
	if err != nil || have != person {
		t.Fatalf("stored person = %q, %v, want %q", have, err, person)
	}
}

func requireApprovalRefusal(t *testing.T, err error, want string) {
	t.Helper()
	var refusal *apicode.Refused
	if !errors.As(err, &refusal) || refusal.Code.Name() != want {
		t.Fatalf("refusal = %v, want %s", err, want)
	}
}

type approvalTransactionState struct {
	askState string
	answer   *model.AskAnswer
	reviews  [2][]string
	events   []string
}

func (f approvalTransactionFixture) state(t *testing.T) approvalTransactionState {
	t.Helper()
	ask := testserver.ReadBlockAsk(t, f.handler, f.askID)
	state := approvalTransactionState{askState: ask.State, answer: ask.Answer}
	for i, id := range []string{f.spec, f.sibling} {
		for _, review := range apitest.ListReviews(t, f.handler, id) {
			state.reviews[i] = append(state.reviews[i], review.ID)
		}
	}
	for _, event := range apitest.IssueEvents(t, f.handler, f.issue) {
		switch event.Type {
		case "ask.answered", "artifact.approved", "artifact.changes_requested":
			state.events = append(state.events, string(event.Payload))
		}
	}
	return state
}

func (f approvalTransactionFixture) requireUnchanged(t *testing.T, before approvalTransactionState) {
	t.Helper()
	after := f.state(t)
	if !reflect.DeepEqual(before, after) {
		t.Fatalf("refusal changed answer, reviews or events: before %+v, after %+v", before, after)
	}
}

func (f approvalTransactionFixture) requireWritten(t *testing.T, acted asking.Acted, err error, selected, state string, count int) {
	t.Helper()
	if err != nil || acted.Repeated || len(acted.Events) != 3 || acted.ID != strconv.FormatInt(acted.Events[0].ID, 10) {
		t.Fatalf("act = %+v, %v; want three events, the first of them the act", acted, err)
	}
	stored := testserver.ReadBlockAsk(t, f.handler, f.askID)
	if stored.State != "answered" || stored.Answer == nil || !reflect.DeepEqual(stored.Answer.Selected, []string{selected}) {
		t.Fatalf("stored answer = %+v, want %q", stored.Answer, selected)
	}
	for _, id := range []string{f.spec, f.sibling} {
		reviews := apitest.ListReviews(t, f.handler, id)
		if len(reviews) != count || reviews[0].AskID == nil || *reviews[0].AskID != f.askID ||
			reviews[0].State != state || reviews[0].Version != 1 || reviews[0].Actor.ID != "alice" {
			t.Fatalf("reviews of %s = %+v, want %d reviews and current %s on version 1 by alice", id, reviews, count, state)
		}
	}
}
