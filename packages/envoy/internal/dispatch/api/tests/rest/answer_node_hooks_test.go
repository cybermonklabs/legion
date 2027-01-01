//go:build testhooks

package rest_test

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/apiform"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
)

func TestEveryWriterOfAnAnswerWritesItOnTheNode(t *testing.T) {
	t.Parallel()
	t.Run("the ask routes and an issue's close and reopen", func(t *testing.T) {
		handler, database := testserver.NewTestHandlerWithStore(t)
		issue := apitest.CreateInteractionIssue(t, handler, "NODE", "Answers on the node", "A spec")

		answered := apitest.CreateChangeableAsk(t, handler, issue.Key)
		first := apitest.AnswerAskForChange(t, handler, answered.ID, "alice", "Ship", nil)
		requireTheAnswerOnTheNode(t, database, "the answer route", answered.ID, "ask.answered")
		firstAt := apiform.Timestamp(first.Answer.At)
		apitest.AnswerAskForChange(t, handler, answered.ID, "alice", "Hold", &firstAt)
		requireTheAnswerOnTheNode(t, database, "a change of the answer", answered.ID, "ask.answered")

		resolved := apitest.CreateChangeableAsk(t, handler, issue.Key)
		if response := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/asks/"+resolved.ID+"/resolve", map[string]any{
			"kind": "resolved", "reason": "Settled in the thread.", "actor": apitest.SessionActor(),
		}); response.Code != http.StatusOK {
			t.Fatalf("resolve the ask: status=%d body=%s", response.Code, response.Body.String())
		}
		requireTheAnswerOnTheNode(t, database, "the resolve route", resolved.ID, "ask.resolved")

		declined := apitest.CreateChangeableAsk(t, handler, issue.Key)
		if response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/asks/"+declined.ID+"/decline",
			map[string]any{"note": "Not mine to answer."}, "alice"); response.Code != http.StatusOK {
			t.Fatalf("decline the ask: status=%d body=%s", response.Code, response.Body.String())
		}
		requireTheAnswerOnTheNode(t, database, "the decline route", declined.ID, "ask.resolved")

		state := func(what, askID string, body map[string]any) model.Ask {
			t.Helper()
			response := apitest.DispatchRequest(t, handler, http.MethodPut, "/api/v2/asks/"+askID+"/state", body, "alice")
			if response.Code != http.StatusOK {
				t.Fatalf("%s: status=%d body=%s", what, response.Code, response.Body.String())
			}
			return apitest.DecodeBody[model.Ask](t, response)
		}
		answeredV2 := apitest.CreateChangeableAsk(t, handler, issue.Key)
		firstV2 := state("PUT /api/v2/asks/{id}/state answered", answeredV2.ID,
			map[string]any{"state": "answered", "selected": []string{"Ship"}, "expected_edited_at": nil})
		requireTheAnswerOnTheNode(t, database, "PUT /api/v2/asks/{id}/state answered", answeredV2.ID, "ask.answered")
		if firstV2.Answer == nil {
			t.Fatalf("PUT /api/v2/asks/{id}/state answered answers no answer")
		}
		state("PUT /api/v2/asks/{id}/state answered, a change", answeredV2.ID, map[string]any{
			"state": "answered", "selected": []string{"Hold"}, "expected_edited_at": nil,
			"expected_answer_at": apiform.Timestamp(firstV2.Answer.At),
		})
		requireTheAnswerOnTheNode(t, database, "PUT /api/v2/asks/{id}/state answered, a change", answeredV2.ID, "ask.answered")
		resolvedV2 := apitest.CreateChangeableAsk(t, handler, issue.Key)
		state("PUT /api/v2/asks/{id}/state resolved", resolvedV2.ID, map[string]any{"state": "resolved", "reason": "Settled in the thread."})
		requireTheAnswerOnTheNode(t, database, "PUT /api/v2/asks/{id}/state resolved", resolvedV2.ID, "ask.resolved")
		declinedV2 := apitest.CreateChangeableAsk(t, handler, issue.Key)
		state("PUT /api/v2/asks/{id}/state declined", declinedV2.ID, map[string]any{"state": "declined", "reason": "Not mine to answer."})
		requireTheAnswerOnTheNode(t, database, "PUT /api/v2/asks/{id}/state declined", declinedV2.ID, "ask.resolved")

		withdrawn := apitest.CreateChangeableAsk(t, handler, issue.Key)
		apitest.CloseIssue(t, handler, issue.Key)
		requireTheAnswerOnTheNode(t, database, "an issue's close", withdrawn.ID, "ask.resolved")
		if response := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+issue.Key,
			map[string]any{"status": "todo"}, "alice"); response.Code != http.StatusOK {
			t.Fatalf("reopen the issue: status=%d body=%s", response.Code, response.Body.String())
		}
		requireTheAnswerOnTheNode(t, database, "an issue's reopen", withdrawn.ID, "ask.opened")
		requireTheAnswerOnTheNode(t, database, "the answered ask beside the reopen", answered.ID, "ask.answered")
	})

	t.Run("a reopen that leaves an approval request resolved for the form of The Spec", func(t *testing.T) {
		fault := testserver.FormFaults[0]
		tree := testserver.NewSpecFormTree(t, testserver.TestServerOptions{SpecRoots: "ACME-1", DocumentSocket: true, Settle: 20 * time.Millisecond})
		documents := testserver.DocumentServiceIn(t, tree.Deps.Docs)
		issue := apitest.CreateFormIssue(t, tree.Handler, tree.Root, "A request the reopen leaves resolved", fault.Document(fault.Clean))
		request := testserver.RequireFormRequestOpened(t, apitest.RequestFormApproval(t, tree.Handler, issue.PrimaryArtifactID, nil)).Ask.ID
		peer := apitest.ConnectBrowserPeer(t, documents, issue.PrimaryArtifactID)
		apitest.CloseIssueThroughPatch(t, tree.Handler, tree.Database, issue.Key)
		closed := apitest.ClosedEditFixture{Handler: tree.Handler, Database: tree.Database, Documents: documents, Spec: issue.PrimaryArtifactID, Peer: peer}
		if version := apitest.SettleClosedEdit(t, closed, func(document *pmdoc.Node) error {
			pmdoc.Walk(document, func(node *pmdoc.Node) bool {
				if node.Type != "requirement" {
					return true
				}
				node.Children[0].Children[0].Text = fault.Broken
				return false
			})
			return nil
		}); version != 2 {
			t.Fatalf("the closed issue's settlement wrote version %d, want version 2", version)
		}
		seq := apitest.LastIssueSeq(t, tree.Database, issue.Key)
		if response := apitest.DispatchRequest(t, tree.Handler, http.MethodPatch, "/api/v1/issues/"+issue.Key,
			map[string]any{"status": "todo"}, "alice"); response.Code != http.StatusOK {
			t.Fatalf("reopen the issue: status=%d body=%s", response.Code, response.Body.String())
		}
		testserver.RequireLeftResolved(t, tree.Handler, tree.Database, issue.Key, seq, request, strings.Join(fault.Lines(2), "\n"), model.Actor{Kind: "user", ID: "alice"})
		requireTheAnswerOnTheNode(t, tree.Database, "a reopen's resolution of an approval request for the form", request, "ask.resolved")
	})

	t.Run("the approval carry", func(t *testing.T) {
		handler, database, _ := testserver.SettlingCarryDocuments(t, 20*time.Millisecond)
		issue := apitest.CreateInteractionIssue(t, handler, "TEST", "The carry's answer on the node", "A spec\n")
		apitest.ReviewDocument(t, handler, issue.PrimaryArtifactID, "alice", "approved", "")
		apitest.ReviseDocument(t, handler, issue.PrimaryArtifactID, "A spec", "A revised spec", 2)
		request := apitest.RequestApproval(t, handler, issue.PrimaryArtifactID)
		apitest.ReviseDocument(t, handler, issue.PrimaryArtifactID, "A revised spec", "A spec", 3)
		apitest.RequireReviewCarriedWith(t, handler, issue.PrimaryArtifactID, 3, 1, apitest.RestoreSentence(1), &request.ID)
		requireTheAnswerOnTheNode(t, database, "the approval carry's answer", request.ID, "ask.answered")
	})

	t.Run("settlement's retraction and restoration", func(t *testing.T) {
		handler, database, documentService := testserver.BlockAskHandlerWithDocuments(t)
		issue, askID := apitest.SeedBlockAsk(t, handler, "A block ask retracted and restored", "decision", apitest.TransportAsk, "Which transport?")
		apitest.RemoveBlockAsABrowserDoes(t, documentService, issue.PrimaryArtifactID, "decision")
		apitest.SettleDocument(t, handler, issue.PrimaryArtifactID, issue.Key, "after-delete")
		requireTheAnswerOnTheNode(t, database, "settlement's retraction", askID, "ask.resolved")
		if restored := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+issue.PrimaryArtifactID+"/edits", map[string]any{
			"ops": []map[string]string{{"op": "insert", "after": "end", "markdown": apitest.TransportAsk}},
		}, "alice"); restored.Code != http.StatusOK {
			t.Fatalf("restore the ask block: status=%d body=%s", restored.Code, restored.Body.String())
		}
		apitest.SettleDocument(t, handler, issue.PrimaryArtifactID, issue.Key, "after-restore")
		requireTheAnswerOnTheNode(t, database, "settlement's restoration", askID, "ask.opened")
	})
}
