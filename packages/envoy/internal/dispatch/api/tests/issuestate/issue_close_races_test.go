//go:build testhooks

package issuestate_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs/docstest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestClosingAnIssueAgainstAConcurrentResolveLeavesOneRecord(t *testing.T) {
	t.Parallel()
	resolver := model.Actor{Kind: "session", ID: apitest.SessionActor()["id"].(string)}
	for _, block := range []bool{false, true} {
		name := "a plain ask"
		if block {
			name = "an ask block's ask"
		}
		t.Run(name, func(t *testing.T) {
			f := newCloseAsksFixture(t)
			ask := f.PersonAsk
			if block {
				ask = f.BlockAsk
			}
			closer := closers[0]

			start := make(chan struct{})
			var resolved, closed *httptest.ResponseRecorder
			var requests sync.WaitGroup
			requests.Add(2)
			go func() {
				defer requests.Done()
				<-start
				resolved = resolveAsSession(t, f.Handler, ask)
			}()
			go func() {
				defer requests.Done()
				<-start
				closed = closer.send(t, f.Handler, f.Issue, map[string]any{"status": "done"})
			}()
			awaitRequests(t, &requests, start, "the resolve and the close")

			if closed.Code != http.StatusOK {
				t.Fatalf("close: status=%d body=%s", closed.Code, closed.Body.String())
			}
			closedBy := apitest.LatestEventActor(t, f.Database, f.Issue, "issue.closed")
			recorded := testserver.ReadBlockAsk(t, f.Handler, ask)
			switch {
			case resolved.Code == http.StatusOK:
				t.Log("the resolve committed first")
				if recorded.State != "resolved" || recorded.Resolution == nil || recorded.Resolution.Kind != "resolved" ||
					recorded.Resolution.Reason != sessionResolution ||
					recorded.Resolution.Actor.Kind != resolver.Kind || recorded.Resolution.Actor.ID != resolver.ID {
					t.Fatalf("ask %s after its resolve answered 200 = %s %#v, want the resolver's record", ask, recorded.State, recorded.Resolution)
				}
				if actor := apitest.LatestAskEventActor(t, f.Database, ask, "ask.resolved"); actor.Kind != resolver.Kind || actor.ID != resolver.ID {
					t.Fatalf("ask %s ask.resolved actor = %#v, want the resolver", ask, actor)
				}
			case resolved.Code == http.StatusConflict && strings.Contains(resolved.Body.String(), `"code":"ISSUE_CLOSED"`):
				t.Log("the close committed first")
				testserver.RequireWithdrawn(t, f.Handler, f.Issue, ask, closedBy)
				if actor := apitest.LatestAskEventActor(t, f.Database, ask, "ask.resolved"); actor.Kind != closedBy.Kind || actor.ID != closedBy.ID {
					t.Fatalf("ask %s ask.resolved actor = %#v, want the closer", ask, actor)
				}
			default:
				t.Fatalf("resolve: status=%d body=%s, want 200 or 409 ISSUE_CLOSED", resolved.Code, resolved.Body.String())
			}
			if count := apitest.AskEventCount(t, f.Database, ask, "ask.resolved"); count != 1 {
				t.Fatalf("ask %s has %d ask.resolved events, want 1", ask, count)
			}
			if detail := apitest.ReadIssueDetail(t, f.Handler, f.Issue); len(detail.OpenAsks) != 0 {
				t.Fatalf("open asks after the close = %v, want none", apitest.OpenAskIDs(detail))
			}
			if block {
				apitest.RequireLiveText(t, f.Handler, f.Spec, `#close-decision state="resolved"`+"\n")
				apitest.RequireLiveText(t, f.Handler, f.Copy, `#close-decision state="resolved" copied_from="`+f.BlockAsk+`"`)
			}
		})
	}
}

type afterCloseSettlementDocs struct {
	docs.API
	after func()
	once  sync.Once
}

func (d *afterCloseSettlementDocs) SettleIssueDocuments(ctx context.Context, issueKey string) error {
	err := d.API.SettleIssueDocuments(ctx, issueKey)
	if d.after != nil {
		d.once.Do(d.after)
	}
	return err
}

func TestADecisionResolvedJustBeforeTheCloseTakesTheIssueLeavesItsCopyResolved(t *testing.T) {
	t.Parallel()
	var documents *docs.Service
	wrapper := &afterCloseSettlementDocs{}
	handler, database := testserver.NewInteractionHandler(t, func(database *store.Store) docs.API {
		documents = docs.New(docs.Deps{Store: database, Settle: time.Hour})
		testcleanup.Add(t, func() { _ = docstest.Shutdown(t, context.Background(), documents) })
		wrapper.API = documents
		return wrapper
	})
	issue, decision, copied := decisionWithCopy(t, handler, documents)

	wrapper.after = func() {
		if resolved := resolveAsSession(t, handler, decision); resolved.Code != http.StatusOK {
			t.Errorf("resolve between the close's settlement and its transaction: status=%d body=%s", resolved.Code, resolved.Body.String())
		}
	}
	closed := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+issue.Key, map[string]string{"status": "done"}, "alice")
	if closed.Code != http.StatusOK {
		t.Fatalf("close: status=%d body=%s", closed.Code, closed.Body.String())
	}
	if err := documents.SettleIssueDocuments(context.Background(), issue.Key); err != nil {
		t.Fatalf("settle the closed issue's documents: %v", err)
	}
	requireResolvedDecisionAndCopy(t, handler, database, issue.PrimaryArtifactID, decision, copied)
}

func TestADecisionAnsweredJustBeforeTheCloseTakesTheIssueLeavesItsCopyAnswered(t *testing.T) {
	t.Parallel()
	var documents *docs.Service
	wrapper := &afterCloseSettlementDocs{}
	handler, database := testserver.NewInteractionHandler(t, func(database *store.Store) docs.API {
		documents = docs.New(docs.Deps{Store: database, Settle: time.Hour})
		testcleanup.Add(t, func() { _ = docstest.Shutdown(t, context.Background(), documents) })
		wrapper.API = documents
		return wrapper
	})
	issue, decision, copied := decisionWithCopy(t, handler, documents)

	var answered answeredDecision
	wrapper.after = func() {
		answered = answerDecision(t, handler, database, issue.PrimaryArtifactID, decision)
	}
	closed := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+issue.Key, map[string]string{"status": "done"}, "alice")
	if closed.Code != http.StatusOK {
		t.Fatalf("close: status=%d body=%s", closed.Code, closed.Body.String())
	}
	if err := documents.SettleIssueDocuments(context.Background(), issue.Key); err != nil {
		t.Fatalf("settle the closed issue's documents: %v", err)
	}
	requireAnsweredDecisionAndCopy(t, handler, database, documents, issue.PrimaryArtifactID, decision, copied, answered)

	if reopened := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+issue.Key, map[string]string{"status": "todo"}, "alice"); reopened.Code != http.StatusOK {
		t.Fatalf("reopen: status=%d body=%s", reopened.Code, reopened.Body.String())
	}
	if err := documents.SettleIssueDocuments(context.Background(), issue.Key); err != nil {
		t.Fatalf("settle the reopened issue's documents: %v", err)
	}
	requireAnsweredDecisionAndCopy(t, handler, database, documents, issue.PrimaryArtifactID, decision, copied, answered)
}

func TestClosingAnIssueLeavesTheSettledAnswerInADecisionsCopy(t *testing.T) {
	t.Parallel()
	var documents *docs.Service
	handler, database := testserver.NewInteractionHandler(t, func(database *store.Store) docs.API {
		documents = docs.New(docs.Deps{Store: database, Settle: time.Hour})
		testcleanup.Add(t, func() { _ = docstest.Shutdown(t, context.Background(), documents) })
		return documents
	})
	issue, decision, copied := decisionWithCopy(t, handler, documents)
	answerDecision(t, handler, database, issue.PrimaryArtifactID, decision)
	if err := documents.SettleIssueDocuments(context.Background(), issue.Key); err != nil {
		t.Fatalf("settle the answer's copy: %v", err)
	}
	settled := apitest.AgentText(t, handler, copied)
	if !apitest.Contains(`#close-decision state="answered" answered_by="alice"`, `selected=["Yes"] answer="`+decisionAnswer+`"`)(settled) {
		t.Fatalf("copy %s after the answer's settlement:\n%s\nwant it to hold the answer", copied, settled)
	}

	closed := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+issue.Key, map[string]string{"status": "done"}, "alice")
	if closed.Code != http.StatusOK {
		t.Fatalf("close: status=%d body=%s", closed.Code, closed.Body.String())
	}
	if live := apitest.AgentText(t, handler, copied); live != settled {
		t.Fatalf("copy %s after the close:\n%s\nwant it as settled:\n%s", copied, live, settled)
	}
}

const decisionAnswer = "Ship it this week."

type answeredDecision struct {
	row, spec string
}

func answerDecision(t *testing.T, handler http.Handler, database *store.Store, spec, decision string) answeredDecision {
	t.Helper()
	read := testserver.ReadBlockAsk(t, handler, decision)
	answered := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/asks/"+decision+"/answer", map[string]any{
		"selected": []string{"Yes"}, "text": decisionAnswer, "expected_edited_at": read.EditedAt,
	}, "alice")
	if answered.Code != http.StatusOK {
		t.Fatalf("answer the decision: status=%d body=%s", answered.Code, answered.Body.String())
	}
	live, _ := testserver.DocumentTexts(t, handler, spec)
	apitest.RequireLiveText(t, handler, spec, `#close-decision state="answered" answered_by="alice"`, `answer="`+decisionAnswer+`"`)
	return answeredDecision{row: apitest.AskRowTexts(t, database, decision)[0], spec: live}
}

func requireAnsweredDecisionAndCopy(t *testing.T, handler http.Handler, database *store.Store, documents *docs.Service, spec, decision, copied string, answered answeredDecision) {
	t.Helper()
	if row := apitest.AskRowTexts(t, database, decision)[0]; row != answered.row {
		t.Fatalf("decision row = %s, want it as the answer left it: %s", row, answered.row)
	}
	if count := apitest.AskEventCount(t, database, decision, "ask.resolved"); count != 0 {
		t.Fatalf("decision has %d ask.resolved events, want none", count)
	}
	if live, _ := testserver.DocumentTexts(t, handler, spec); live != answered.spec {
		t.Fatalf("spec %s live text:\n%s\nwant it as the answer left it:\n%s", spec, live, answered.spec)
	}
	if line := apitest.AskDirective(t, apitest.LiveTree(t, documents, copied), "close-decision"); !apitest.Contains(`state="answered"`, `answered_by="alice"`, `answered_at="`,
		`copied_from="`+decision+`"`)(line) || strings.Contains(line, "selected=") || strings.Contains(line, "answer=") {
		t.Fatalf("copy %s opens its block %s, want it answered by alice, naming its source, without the selection or the answer", copied, line)
	}
}

const sessionResolution = "Settled in the meeting."

func decisionWithCopy(t *testing.T, handler http.Handler, documents *docs.Service) (issue struct {
	Key               string `json:"key"`
	PrimaryArtifactID string `json:"primary_artifact_id"`
}, decision, copied string) {
	t.Helper()
	issue = apitest.CreateInteractionIssue(t, handler, "TEST", "A decision with a copy", apitest.CloseDecision)
	if err := documents.SettleIssueDocuments(context.Background(), issue.Key); err != nil {
		t.Fatalf("settle the spec: %v", err)
	}
	decision = apitest.RequireBlockAsk(t, handler, issue.Key, issue.PrimaryArtifactID, "close-decision")
	uploaded := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/artifacts", map[string]any{
		"actor": apitest.SessionActor(), "name": "spec-record.md", "content": apitest.CloseDecision,
	})
	if uploaded.Code != http.StatusCreated {
		t.Fatalf("upload the copy: status=%d body=%s", uploaded.Code, uploaded.Body.String())
	}
	copied = apitest.DecodeBody[struct {
		Artifact model.Artifact `json:"artifact"`
	}](t, uploaded).Artifact.ID
	if err := documents.SettleIssueDocuments(context.Background(), issue.Key); err != nil {
		t.Fatalf("settle the copy: %v", err)
	}
	apitest.RequireLiveText(t, handler, copied, `#close-decision state="open" copied_from="`+decision+`"`)
	return issue, decision, copied
}

func resolveAsSession(t *testing.T, handler http.Handler, ask string) *httptest.ResponseRecorder {
	t.Helper()
	return apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/asks/"+ask+"/resolve", map[string]any{
		"kind": "resolved", "reason": sessionResolution, "actor": apitest.SessionActor(),
	})
}

func requireResolvedDecisionAndCopy(t *testing.T, handler http.Handler, database *store.Store, spec, decision, copied string) {
	t.Helper()
	if recorded := testserver.ReadBlockAsk(t, handler, decision); recorded.State != "resolved" || recorded.Resolution == nil ||
		recorded.Resolution.Kind != "resolved" || recorded.Resolution.Reason != sessionResolution {
		t.Fatalf("decision = %s %#v, want the resolver's record", recorded.State, recorded.Resolution)
	}
	if count := apitest.AskEventCount(t, database, decision, "ask.resolved"); count != 1 {
		t.Fatalf("decision has %d ask.resolved events, want 1", count)
	}
	apitest.RequireLiveText(t, handler, spec, `#close-decision state="resolved"`+"\n")
	apitest.RequireLiveText(t, handler, copied, `#close-decision state="resolved" copied_from="`+decision+`"`)
}

func awaitRequests(t *testing.T, requests *sync.WaitGroup, start chan struct{}, what string) {
	t.Helper()
	answered := make(chan struct{})
	go func() {
		requests.Wait()
		close(answered)
	}()
	close(start)
	testwait.Receive(t, what+" both to answer", answered)
}
