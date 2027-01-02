//go:build testhooks

package asks_test

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/modeltest"
	"github.com/sjawhar/envoy/internal/dispatch/reviewer"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/facts"
)

const (
	scopeShapeBlock      = 'a'
	scopeShapeAnchored   = 'b'
	scopeShapeBoth       = 'c'
	scopeShapeIssueOnly  = 'd'
	scopeShapeProjectDoc = 'e'
)

var scopeShapes = []byte{scopeShapeBlock, scopeShapeAnchored, scopeShapeBoth, scopeShapeIssueOnly, scopeShapeProjectDoc}

type askScopeFixture struct {
	handler          http.Handler
	database         *store.Store
	documents        *docs.Service
	issue            string
	spec             string
	blocks           string
	anchors          string
	approvals        string
	projectDoc       string
	projectApprovals string
	next             int
	byShape          map[byte][]string
	specForm         testserver.SpecFormTree
}

const anchorsText = "# Anchors\n\nThe quiet harbor keeps the boats.\n\nThe first lantern burns. The second lantern burns. The third lantern burns.\n"

func newAskScopeFixture(t *testing.T) *askScopeFixture {
	t.Helper()
	stand := modeltest.New(t, modeltest.Rule{
		Contains: apitest.RewriteMarker, Reply: modeltest.Reply{Text: apitest.RewriteJSON(t, apitest.RewriteBody, false, apitest.Option("Ship it", "Release it today."))},
	})
	handler, database, documents := testserver.BlockAskHandlerWithDocuments(t, func(input *api.DepsInput) {
		input.RewriteDefine = requestkit.NewRewriteDefine(core.RewriteDefineConfig{Model: apitest.StandInModel(stand.URL), Rules: reviewer.DefaultRules})
	})
	issue := apitest.CreateInteractionIssue(t, handler, "SCOPE", "Each ask event names its map", "# Spec\n\nThe spec.\n")
	testserver.AwaitSettled(t, database, issue.PrimaryArtifactID)
	owner := "/api/v1/issues/" + issue.Key
	f := &askScopeFixture{
		handler:   handler,
		database:  database,
		documents: documents,
		issue:     issue.Key,
		spec:      issue.PrimaryArtifactID,
		blocks:    apitest.UploadDocument(t, handler, owner, "blocks.md", "# Blocks\n\nThe blocks.\n").Artifact.ID,
		anchors:   apitest.UploadDocument(t, handler, owner, "anchors.md", anchorsText).Artifact.ID,
		approvals: apitest.UploadDocument(t, handler, owner, "approval.md", "# Approval\n\nOne.\n").Artifact.ID,
		byShape:   map[byte][]string{},
	}
	f.projectDoc = testserver.UploadProjectDocument(t, handler, "SCOPE", "notes.md", "# Notes\n\nThe notes.\n")
	f.projectApprovals = testserver.UploadProjectDocument(t, handler, "SCOPE", "plan.md", "# Plan\n\nOne.\n")
	testserver.AwaitSettled(t, database, f.blocks, f.anchors, f.approvals, f.projectDoc, f.projectApprovals)
	return f
}

func (f *askScopeFixture) nextNumber() int {
	f.next++
	return f.next
}

type scopedAsk struct {
	id, scope string
	database  *store.Store
	after     int64
}

func (f *askScopeFixture) Since(t *testing.T, ask scopedAsk) scopedAsk {
	t.Helper()
	ask.after = apitest.EventHead(t, f.database)
	return ask
}

func (f *askScopeFixture) blockAsk(t *testing.T, doc string) (id, blockID, markdown string) {
	t.Helper()
	n := f.nextNumber()
	blockID = fmt.Sprintf("scope-q%d", n)
	question := fmt.Sprintf("Block question %d?", n)
	markdown = ":::ask{#" + blockID + " urgency=\"med\" multiple=\"false\"}\n" + question + "\n\n- Yes: Go on.\n- No: Stop.\n:::\n"
	written := apitest.SessionRequest(t, f.handler, http.MethodPost, "/api/v1/artifacts/"+doc+"/edits", map[string]any{
		"actor": apitest.SessionActor(),
		"ops":   []map[string]string{{"op": "insert", "after": "end", "markdown": markdown}},
	})
	if written.Code != http.StatusOK {
		t.Fatalf("write question block %s: status=%d body=%s", blockID, written.Code, written.Body.String())
	}
	testserver.AwaitSettled(t, f.database, doc)
	apitest.AwaitIndexedAskBlock(t, f.handler, doc, blockID, question)
	return apitest.BlockAskID(t, f.handler, f.issue, blockID), blockID, markdown
}

func (f *askScopeFixture) shapeBlock(t *testing.T) (scopedAsk, string, string) {
	t.Helper()
	id, blockID, markdown := f.blockAsk(t, f.blocks)
	f.byShape[scopeShapeBlock] = append(f.byShape[scopeShapeBlock], id)
	return scopedAsk{id: id, scope: f.blocks}, blockID, markdown
}

func (f *askScopeFixture) shapeAnchored(t *testing.T, quote string) scopedAsk {
	t.Helper()
	created := apitest.SessionRequest(t, f.handler, http.MethodPost, "/api/v2/issues/"+f.issue+"/asks", map[string]any{
		"question": fmt.Sprintf("Anchored question %d?", f.nextNumber()),
		"options":  []map[string]string{{"label": "Yes"}, {"label": "No"}},
		"anchor":   map[string]string{"artifact": f.anchors, "quote": quote},
		"actor":    apitest.SessionActor(),
	})
	if created.Code != http.StatusCreated {
		t.Fatalf("open an anchored ask: status=%d body=%s", created.Code, created.Body.String())
	}
	id := apitest.DecodeBody[model.Ask](t, created).ID
	f.byShape[scopeShapeAnchored] = append(f.byShape[scopeShapeAnchored], id)
	return scopedAsk{id: id, scope: f.anchors}
}

func (f *askScopeFixture) shapeBoth(t *testing.T) (scopedAsk, string, string) {
	t.Helper()
	id, blockID, markdown := f.blockAsk(t, f.blocks)
	facts.ExecItems(t, f.database.Pool, `
		update asks set anchor = jsonb_build_object(
			'artifact_id', $2::text, 'block_id', null, 'mark_id', $3::text, 'version', 1,
			'quote', 'quiet harbor', 'orphaned', false)
		where id = $1
	`, id, f.anchors, "scope-mark-"+blockID)
	f.byShape[scopeShapeBoth] = append(f.byShape[scopeShapeBoth], id)
	return scopedAsk{id: id, scope: f.blocks}, blockID, markdown
}

func (f *askScopeFixture) shapeIssueOnly(t *testing.T) scopedAsk {
	t.Helper()
	created := apitest.SessionRequest(t, f.handler, http.MethodPost, "/api/v2/issues/"+f.issue+"/asks", map[string]any{
		"question": fmt.Sprintf("Issue question %d?", f.nextNumber()),
		"options":  []map[string]string{{"label": "Yes"}, {"label": "No"}},
		"actor":    apitest.SessionActor(),
	})
	if created.Code != http.StatusCreated {
		t.Fatalf("open an issue's ask: status=%d body=%s", created.Code, created.Body.String())
	}
	id := apitest.DecodeBody[model.Ask](t, created).ID
	f.byShape[scopeShapeIssueOnly] = append(f.byShape[scopeShapeIssueOnly], id)
	return scopedAsk{id: id, scope: f.spec}
}

func (f *askScopeFixture) shapeProjectDoc(t *testing.T) scopedAsk {
	t.Helper()
	created := apitest.SessionRequest(t, f.handler, http.MethodPost, "/api/v2/artifacts/"+f.projectDoc+"/asks", map[string]any{
		"question": fmt.Sprintf("Document question %d?", f.nextNumber()),
		"options":  []map[string]string{{"label": "Yes"}, {"label": "No"}},
		"actor":    apitest.SessionActor(),
	})
	if created.Code != http.StatusCreated {
		t.Fatalf("open a project document's ask: status=%d body=%s", created.Code, created.Body.String())
	}
	id := apitest.DecodeBody[model.Ask](t, created).ID
	f.byShape[scopeShapeProjectDoc] = append(f.byShape[scopeShapeProjectDoc], id)
	return scopedAsk{id: id, scope: f.projectDoc}
}

func (f *askScopeFixture) everyShape(t *testing.T) map[byte]scopedAsk {
	t.Helper()
	block, _, _ := f.shapeBlock(t)
	both, _, _ := f.shapeBoth(t)
	return map[byte]scopedAsk{
		scopeShapeBlock:      block,
		scopeShapeAnchored:   f.shapeAnchored(t, "quiet harbor"),
		scopeShapeBoth:       both,
		scopeShapeIssueOnly:  f.shapeIssueOnly(t),
		scopeShapeProjectDoc: f.shapeProjectDoc(t),
	}
}

func (f *askScopeFixture) Settle(t *testing.T, doc string) {
	t.Helper()
	apitest.SettleDocument(t, f.handler, doc, f.issue, fmt.Sprintf("scope-marker%d", f.nextNumber()))
}

func (f *askScopeFixture) Answer(t *testing.T, id string) {
	t.Helper()
	answered := apitest.DispatchRequest(t, f.handler, http.MethodPut, "/api/v2/asks/"+id+"/state", map[string]any{
		"state": "answered", "selected": []string{"Yes"}, "expected_edited_at": testserver.ReadBlockAsk(t, f.handler, id).EditedAt,
	}, "alice")
	if answered.Code != http.StatusOK {
		t.Fatalf("answer ask %s: status=%d body=%s", id, answered.Code, answered.Body.String())
	}
}

func (f *askScopeFixture) restoreBlock(t *testing.T, markdown string) {
	t.Helper()
	restored := apitest.DispatchRequest(t, f.handler, http.MethodPost, "/api/v1/artifacts/"+f.blocks+"/edits", map[string]any{
		"ops": []map[string]string{{"op": "insert", "after": "end", "markdown": markdown}},
	}, "alice")
	if restored.Code != http.StatusOK {
		t.Fatalf("write the block back: status=%d body=%s", restored.Code, restored.Body.String())
	}
	f.Settle(t, f.blocks)
}

func (f *askScopeFixture) removeBlock(t *testing.T, blockID string) {
	t.Helper()
	apitest.RemoveBlockAsABrowserDoes(t, f.documents, f.blocks, blockID)
	f.Settle(t, f.blocks)
}

type askScopeScenario struct {
	producer string
	key      string
	run      func(t *testing.T, f *askScopeFixture) map[byte]scopedAsk
}

func approvalChain(t *testing.T, f *askScopeFixture, doc string) string {
	t.Helper()
	apitest.ReviewDocument(t, f.handler, doc, "alice", "approved", "")
	apitest.ReviseDocument(t, f.handler, doc, "One.", "One, revised.", 2)
	request := apitest.RequestApproval(t, f.handler, doc).ID
	another := map[string]any{"kind": "session", "id": "session-fedcba9876543210"}
	if renewed := apitest.SessionRequest(t, f.handler, http.MethodPost, "/api/v1/artifacts/"+doc+"/approval-requests",
		map[string]any{"actor": another}); renewed.Code != http.StatusOK {
		t.Fatalf("a second session asks for the approval again: status=%d body=%s", renewed.Code, renewed.Body.String())
	}
	apitest.ReviseDocument(t, f.handler, doc, "One, revised.", "One, twice.", 3)
	if handedBack := apitest.SessionRequest(t, f.handler, http.MethodPost, "/api/v1/artifacts/"+doc+"/approval-requests",
		map[string]any{"actor": apitest.SessionActor()}); handedBack.Code != http.StatusCreated {
		t.Fatalf("hand the moved request back: status=%d body=%s", handedBack.Code, handedBack.Body.String())
	}
	apitest.ReviseDocument(t, f.handler, doc, "One, twice.", "One.", 4)
	if carried := testserver.ReadBlockAsk(t, f.handler, request); carried.State != "answered" {
		t.Fatalf("the request after the revision back to the approved text = %q, want answered by the carried approval", carried.State)
	}
	return request
}

var askScopeScenarios = map[string]askScopeScenario{
	"settlement opens a new block ask": {producer: "docs/ask_blocks.go reconcileAskBlocks", run: func(t *testing.T, f *askScopeFixture) map[byte]scopedAsk {
		block, _, _ := f.shapeBlock(t)
		return map[byte]scopedAsk{scopeShapeBlock: block}
	}},
	"an issue's ask route": {producer: "usecases/asking/open.go Open", run: func(t *testing.T, f *askScopeFixture) map[byte]scopedAsk {
		return map[byte]scopedAsk{scopeShapeAnchored: f.shapeAnchored(t, "quiet harbor"), scopeShapeIssueOnly: f.shapeIssueOnly(t)}
	}},
	"a project document's ask route": {producer: "usecases/asking/open.go Open, by /artifacts/{id}/asks", run: func(t *testing.T, f *askScopeFixture) map[byte]scopedAsk {
		return map[byte]scopedAsk{scopeShapeProjectDoc: f.shapeProjectDoc(t)}
	}},
	"the edit route": {producer: "usecases/asking/reword.go Reword", run: func(t *testing.T, f *askScopeFixture) map[byte]scopedAsk {
		asks := f.everyShape(t)
		for _, shape := range scopeShapes {
			edited := apitest.SessionRequest(t, f.handler, http.MethodPatch, "/api/v2/asks/"+asks[shape].id, map[string]any{
				"question": fmt.Sprintf("Reworded question %d?", f.nextNumber()), "actor": apitest.SessionActor(),
			})
			if edited.Code != http.StatusOK {
				t.Fatalf("edit the ask of shape (%c): status=%d body=%s", shape, edited.Code, edited.Body.String())
			}
		}
		return asks
	}},
	"settlement rewords a block ask": {producer: "docs/ask_blocks.go reconcileAskBlocks", run: func(t *testing.T, f *askScopeFixture) map[byte]scopedAsk {
		block, _, _ := f.shapeBlock(t)
		both, _, _ := f.shapeBoth(t)
		for _, ask := range []scopedAsk{block, both} {
			question := testserver.ReadBlockAsk(t, f.handler, ask.id).Question
			edited := apitest.SessionRequest(t, f.handler, http.MethodPost, "/api/v1/artifacts/"+f.blocks+"/edits", map[string]any{
				"actor": apitest.SessionActor(),
				"ops":   []map[string]string{{"op": "replace", "find": question, "with": strings.TrimSuffix(question, "?") + ", reworded?"}},
			})
			if edited.Code != http.StatusOK {
				t.Fatalf("reword the block of ask %s: status=%d body=%s", ask.id, edited.Code, edited.Body.String())
			}
		}
		f.Settle(t, f.blocks)
		for _, ask := range []scopedAsk{block, both} {
			if got := testserver.ReadBlockAsk(t, f.handler, ask.id).Question; !strings.HasSuffix(got, ", reworded?") {
				t.Fatalf("the block ask %s after its block's rewording reads %q, want the settlement to take the block's wording", ask.id, got)
			}
		}
		return map[byte]scopedAsk{scopeShapeBlock: block, scopeShapeBoth: both}
	}},
	"the answer route": {producer: "usecases/asking/endings.go Answer", run: func(t *testing.T, f *askScopeFixture) map[byte]scopedAsk {
		asks := f.everyShape(t)
		for _, shape := range scopeShapes {
			f.Answer(t, asks[shape].id)
		}
		return asks
	}},
	"the resolve route": {producer: "usecases/asking/endings.go Resolve", run: func(t *testing.T, f *askScopeFixture) map[byte]scopedAsk {
		asks := f.everyShape(t)
		for _, shape := range scopeShapes {
			resolved := apitest.SessionRequest(t, f.handler, http.MethodPut, "/api/v2/asks/"+asks[shape].id+"/state", map[string]any{
				"state": "resolved", "reason": "Settled in the thread.", "actor": apitest.SessionActor(),
			})
			if resolved.Code != http.StatusOK {
				t.Fatalf("resolve the ask of shape (%c): status=%d body=%s", shape, resolved.Code, resolved.Body.String())
			}
		}
		return asks
	}},
	"settlement retracts a block ask whose block left": {producer: "docs/ask_blocks.go settlementReconciliation.nameVersion", run: func(t *testing.T, f *askScopeFixture) map[byte]scopedAsk {
		block, blockID, _ := f.shapeBlock(t)
		both, bothID, _ := f.shapeBoth(t)
		f.removeBlock(t, blockID)
		f.removeBlock(t, bothID)
		for _, ask := range []scopedAsk{block, both} {
			if got := testserver.ReadBlockAsk(t, f.handler, ask.id); got.State != "resolved" || got.Resolution == nil || got.Resolution.Kind != "retracted" {
				t.Fatalf("ask %s whose block left = %s %#v, want retracted by settlement", ask.id, got.State, got.Resolution)
			}
		}
		return map[byte]scopedAsk{scopeShapeBlock: block, scopeShapeBoth: both}
	}},
	"settlement restores a retracted block ask": {producer: "docs/ask_blocks.go reconcileAskBlocks", run: func(t *testing.T, f *askScopeFixture) map[byte]scopedAsk {
		both, blockID, markdown := f.shapeBoth(t)
		f.removeBlock(t, blockID)
		both = f.Since(t, both)
		f.restoreBlock(t, markdown)
		if got := testserver.ReadBlockAsk(t, f.handler, both.id); got.State != "open" {
			t.Fatalf("ask %s whose block came back = %s, want restored open", both.id, got.State)
		}
		return map[byte]scopedAsk{scopeShapeBoth: both}
	}},
	"settlement restores a retracted answered block ask": {producer: "docs/ask_blocks.go reconcileAskBlocks", run: func(t *testing.T, f *askScopeFixture) map[byte]scopedAsk {
		block, blockID, blockMarkdown := f.shapeBlock(t)
		both, bothID, bothMarkdown := f.shapeBoth(t)
		for _, answered := range []struct{ id, blockID string }{{block.id, blockID}, {both.id, bothID}} {
			f.Answer(t, answered.id)
			if deleted := apitest.DispatchRequest(t, f.handler, http.MethodPost, "/api/v1/artifacts/"+f.blocks+"/edits", map[string]any{
				"ops": []map[string]string{{"op": "delete", "block": answered.blockID}},
			}, "bob"); deleted.Code != http.StatusOK {
				t.Fatalf("delete the answered block %s: status=%d body=%s", answered.blockID, deleted.Code, deleted.Body.String())
			}
			f.Settle(t, f.blocks)
			apitest.SeedExec(t, f.database, "an earlier release's retraction of an answered ask", `
				select by_hand.settle($1, 'resolved', null, jsonb_build_object(
				      'kind', 'retracted', 'reason', 'removed from the document in version 3',
				      'actor', jsonb_build_object('kind', 'system', 'id', 'document-settlement'), 'at', now()))
			`, answered.id)
		}
		block, both = f.Since(t, block), f.Since(t, both)
		f.restoreBlock(t, blockMarkdown)
		f.restoreBlock(t, bothMarkdown)
		for _, ask := range []scopedAsk{block, both} {
			if got := testserver.ReadBlockAsk(t, f.handler, ask.id); got.State != "answered" {
				t.Fatalf("answered ask %s whose block came back = %s, want restored answered", ask.id, got.State)
			}
		}
		return map[byte]scopedAsk{scopeShapeBlock: block, scopeShapeBoth: both}
	}},
	"the hand-on route": {producer: "usecases/asking/followers.go HandTo", run: func(t *testing.T, f *askScopeFixture) map[byte]scopedAsk {
		asks := f.everyShape(t)
		for _, shape := range scopeShapes {
			apitest.HandAskOn(t, f.handler, asks[shape].id, "bob", "alice")
		}
		return asks
	}},
	"the follower routes": {producer: "usecases/asking/followers.go Follow", run: func(t *testing.T, f *askScopeFixture) map[byte]scopedAsk {
		asks := f.everyShape(t)
		for _, shape := range scopeShapes {
			target := "/api/v2/asks/" + asks[shape].id + "/followers/session-scope-follower"
			if followed := apitest.DispatchRequest(t, f.handler, http.MethodPut, target, map[string]any{}, "alice"); followed.Code != http.StatusOK {
				t.Fatalf("follow the ask of shape (%c): status=%d body=%s", shape, followed.Code, followed.Body.String())
			}
			if left := apitest.DispatchRequest(t, f.handler, http.MethodDelete, target, map[string]any{}, "alice"); left.Code != http.StatusNoContent {
				t.Fatalf("unfollow the ask of shape (%c): status=%d body=%s", shape, left.Code, left.Body.String())
			}
		}
		return asks
	}},
	"the rewrite route": {producer: "usecases/asking/run.go RequestRun, FailRun", run: func(t *testing.T, f *askScopeFixture) map[byte]scopedAsk {
		asks := f.everyShape(t)
		for _, shape := range scopeShapes {
			pressed := apitest.DispatchRequest(t, f.handler, http.MethodPut, "/api/v2/asks/"+asks[shape].id+"/rewrite", nil, "alice")
			if pressed.Code != http.StatusAccepted {
				t.Fatalf("rewrite the ask of shape (%c): status=%d body=%s", shape, pressed.Code, pressed.Body.String())
			}
		}
		for _, shape := range scopeShapes {
			apitest.WaitAskRewrite(t, f.database, asks[shape].id, model.RewriteFailed)
		}
		return asks
	}},
	"a version of the anchor's document moves its quote": {producer: "asks/anchors.go RefreshAnchors", run: func(t *testing.T, f *askScopeFixture) map[byte]scopedAsk {
		anchored := f.shapeAnchored(t, "first lantern burns")
		both, _, _ := f.shapeBoth(t)
		edited := apitest.SessionRequest(t, f.handler, http.MethodPost, "/api/v1/artifacts/"+f.anchors+"/edits", map[string]any{
			"actor": apitest.SessionActor(),
			"ops":   []map[string]string{{"op": "replace", "find": "The first lantern burns.", "with": "The first lantern is out."}},
		})
		if edited.Code != http.StatusOK {
			t.Fatalf("revise the anchors' document: status=%d body=%s", edited.Code, edited.Body.String())
		}
		return map[byte]scopedAsk{scopeShapeAnchored: anchored, scopeShapeBoth: both}
	}},
	"an approval request on an issue's document": {producer: "usecases/asking/approval.go RequestApproval", key: "the issue's approval request", run: func(t *testing.T, f *askScopeFixture) map[byte]scopedAsk {
		request := approvalChain(t, f, f.approvals)
		f.byShape[scopeShapeIssueOnly] = append(f.byShape[scopeShapeIssueOnly], request)
		return map[byte]scopedAsk{scopeShapeIssueOnly: {id: request, scope: f.spec}}
	}},
	"a renewal that adds a follower to an issue's approval request":         {producer: "usecases/asking/approval.go RequestApproval", key: "the issue's approval request"},
	"a version that moves an issue's approval request":                      {producer: "docs/approval_ask.go moveApprovalAsk", key: "the issue's approval request"},
	"a hand-back of an issue's approval request":                            {producer: "usecases/asking/approval.go RequestApproval", key: "the issue's approval request"},
	"a carried approval that answers an issue's approval request":           {producer: "docs/approval_carry.go carryNewestApproval", key: "the issue's approval request"},
	"an approval request on a project document":                             {producer: "usecases/asking/approval.go RequestApproval", key: "the project document's approval request", run: func(t *testing.T, f *askScopeFixture) map[byte]scopedAsk { return projectApproval(t, f) }},
	"a version that moves a project document's approval request":            {producer: "docs/approval_ask.go moveApprovalAsk", key: "the project document's approval request"},
	"a hand-back of a project document's approval request":                  {producer: "usecases/asking/approval.go RequestApproval", key: "the project document's approval request"},
	"a carried approval that answers a project document's approval request": {producer: "docs/approval_carry.go carryNewestApproval", key: "the project document's approval request"},
	"the issue's close": {producer: "usecases/asking/issue.go Withdrawal.Write", key: "the issue's close and reopen", run: func(t *testing.T, f *askScopeFixture) map[byte]scopedAsk {
		block, _, _ := f.shapeBlock(t)
		both, _, _ := f.shapeBoth(t)
		asks := map[byte]scopedAsk{
			scopeShapeBlock: block, scopeShapeAnchored: f.shapeAnchored(t, "quiet harbor"), scopeShapeBoth: both,
			scopeShapeIssueOnly: f.shapeIssueOnly(t),
		}
		for shape, ask := range asks {
			asks[shape] = f.Since(t, ask)
		}
		apitest.CloseIssue(t, f.handler, f.issue)
		if reopened := apitest.DispatchRequest(t, f.handler, http.MethodPatch, "/api/v1/issues/"+f.issue, map[string]string{"status": "todo"}, "alice"); reopened.Code != http.StatusOK {
			t.Fatalf("reopen %s: status=%d body=%s", f.issue, reopened.Code, reopened.Body.String())
		}
		for shape, ask := range asks {
			if got := testserver.ReadBlockAsk(t, f.handler, ask.id); got.State != "open" {
				t.Fatalf("the ask of shape (%c) after the reopen = %s, want restored open", shape, got.State)
			}
		}
		return asks
	}},
	"the issue's reopen": {producer: "usecases/asking/issue.go RestoreOfIssue", key: "the issue's close and reopen"},
	"a reopen that leaves an approval request resolved": {producer: "usecases/asking/issue.go RestoreOfIssue", run: func(t *testing.T, f *askScopeFixture) map[byte]scopedAsk {
		tree := f.specForm
		fault := testserver.FormFaults[0]
		reopened := apitest.CreateFormIssue(t, tree.Handler, tree.Outside, "Reopened under the root", fault.Document(fault.Broken))
		request := testserver.RequireFormRequestOpened(t, apitest.RequestFormApproval(t, tree.Handler, reopened.PrimaryArtifactID, nil)).Ask.ID
		apitest.ReparentFormIssue(t, tree.Handler, reopened.Key, tree.Root)
		seq := testserver.ReopenFormIssue(t, tree, reopened.Key)
		testserver.RequireLeftResolved(t, tree.Handler, tree.Database, reopened.Key, seq, request, strings.Join(fault.Lines(1), "\n"), model.Actor{Kind: "user", ID: "alice"})
		return map[byte]scopedAsk{scopeShapeIssueOnly: {id: request, scope: reopened.PrimaryArtifactID, database: tree.Database}}
	}},
}

func projectApproval(t *testing.T, f *askScopeFixture) map[byte]scopedAsk {
	t.Helper()
	request := approvalChain(t, f, f.projectApprovals)
	f.byShape[scopeShapeProjectDoc] = append(f.byShape[scopeShapeProjectDoc], request)
	return map[byte]scopedAsk{scopeShapeProjectDoc: {id: request, scope: f.projectApprovals}}
}

var scenarioOrder = []string{
	"settlement opens a new block ask",
	"an issue's ask route",
	"a project document's ask route",
	"the edit route",
	"settlement rewords a block ask",
	"the answer route",
	"the resolve route",
	"settlement retracts a block ask whose block left",
	"settlement restores a retracted block ask",
	"settlement restores a retracted answered block ask",
	"the hand-on route",
	"the follower routes",
	"the rewrite route",
	"a version of the anchor's document moves its quote",
	"an approval request on an issue's document",
	"an approval request on a project document",
	"the issue's close",
	"a reopen that leaves an approval request resolved",
}

type askScopeCell struct {
	yes []string
	no  string
}

func driven(scenarios ...string) askScopeCell { return askScopeCell{yes: scenarios} }
func excluded(line string) askScopeCell       { return askScopeCell{no: line} }

var askScopeTable = map[string][5]askScopeCell{
	"ask.opened": {
		driven("settlement opens a new block ask"),
		driven("an issue's ask route"),
		driven("settlement restores a retracted block ask", "the issue's reopen"),
		driven("an issue's ask route", "an approval request on an issue's document"),
		driven("a project document's ask route", "an approval request on a project document"),
	},
	"ask.edited": {
		driven("the edit route", "settlement rewords a block ask"),
		driven("the edit route"),
		driven("the edit route", "settlement rewords a block ask"),
		driven("the edit route", "a version that moves an issue's approval request"),
		driven("the edit route", "a version that moves a project document's approval request"),
	},
	"ask.answered": {
		driven("the answer route", "settlement restores a retracted answered block ask"),
		driven("the answer route"),
		driven("the answer route", "settlement restores a retracted answered block ask"),
		driven("the answer route", "a carried approval that answers an issue's approval request"),
		driven("the answer route", "a carried approval that answers a project document's approval request"),
	},
	"ask.resolved": {
		driven("the resolve route", "settlement retracts a block ask whose block left", "the issue's close"),
		driven("the resolve route", "the issue's close"),
		driven("the resolve route", "settlement retracts a block ask whose block left"),
		driven("the resolve route", "the issue's close", "a reopen that leaves an approval request resolved"),
		driven("the resolve route"),
	},
	"ask.handed_back": {
		excluded("usecases/asking/approval.go RequestApproval: only an approval request is handed back, and it is inserted with no anchor and no block"),
		excluded("usecases/asking/approval.go RequestApproval: only an approval request is handed back, and it is inserted with no anchor and no block"),
		excluded("usecases/asking/approval.go RequestApproval: only an approval request is handed back, and it is inserted with no anchor and no block"),
		driven("a hand-back of an issue's approval request"),
		driven("a hand-back of a project document's approval request"),
	},
	"ask.asked_of": {
		driven("the hand-on route"), driven("the hand-on route"), driven("the hand-on route"), driven("the hand-on route"), driven("the hand-on route"),
	},
	"ask.anchor_refreshed": {
		excluded("docs/marks.go anchorTarget.anchoredOn: the refresh reads the asks whose anchor names the document, and a block ask with no anchor names none"),
		driven("a version of the anchor's document moves its quote"),
		driven("a version of the anchor's document moves its quote"),
		excluded("docs/marks.go anchorTarget.anchoredOn: the refresh reads the asks whose anchor names the document, and an issue's ask on no document has no anchor"),
		excluded("docs/marks.go anchorTarget.anchoredOn: the refresh reads the asks whose anchor names the document, and a project document's ask with no anchor has none"),
	},
	"ask.follower_added": {
		driven("the follower routes"), driven("the follower routes"), driven("the follower routes"),
		driven("the follower routes", "a renewal that adds a follower to an issue's approval request"),
		driven("the follower routes"),
	},
	"ask.follower_removed": {
		driven("the follower routes"), driven("the follower routes"), driven("the follower routes"), driven("the follower routes"), driven("the follower routes"),
	},
	"ask.rewriting": {
		driven("the rewrite route"), driven("the rewrite route"), driven("the rewrite route"), driven("the rewrite route"), driven("the rewrite route"),
	},
	"ask.rewrite_failed": {
		driven("the rewrite route"), driven("the rewrite route"), driven("the rewrite route"), driven("the rewrite route"), driven("the rewrite route"),
	},
}

type storedAskEvent struct {
	id      int64
	payload map[string]json.RawMessage
}

func storedAskEventsAfter(t *testing.T, database *store.Store, eventType, ask string, after int64) []storedAskEvent {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select id, payload from events
		where type = $1 and coalesce(payload->>'id', payload->>'ask_id') = $2 and id > $3
		order by id
	`, eventType, ask, after)
	if err != nil {
		t.Fatalf("read the %s events of ask %s: %v", eventType, ask, err)
	}
	defer rows.Close()
	var stored []storedAskEvent
	for rows.Next() {
		var event storedAskEvent
		var raw []byte
		if err := rows.Scan(&event.id, &raw); err != nil {
			t.Fatalf("scan a %s event of ask %s: %v", eventType, ask, err)
		}
		if err := json.Unmarshal(raw, &event.payload); err != nil {
			t.Fatalf("decode the %s event %d: %v", eventType, event.id, err)
		}
		stored = append(stored, event)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the %s events of ask %s: %v", eventType, ask, err)
	}
	return stored
}

func scopeOf(t *testing.T, members map[string]json.RawMessage, what string) (string, bool) {
	t.Helper()
	raw, present := members["scope_artifact_id"]
	if !present {
		return "", false
	}
	var scope string
	if err := json.Unmarshal(raw, &scope); err != nil {
		t.Fatalf("%s: scope_artifact_id %s is no string: %v", what, raw, err)
	}
	return scope, true
}

func requireScopeID(t *testing.T, members map[string]json.RawMessage, want, what string) {
	t.Helper()
	got, present := scopeOf(t, members, what)
	if !present {
		t.Errorf("%s carries no scope_artifact_id, want %s", what, want)
		return
	}
	if got != want {
		t.Errorf("%s carries scope_artifact_id %s, want %s", what, got, want)
	}
}

func TestEveryAskEventNamesItsQuestionMapDocument(t *testing.T) {
	t.Parallel()
	f := newAskScopeFixture(t)
	f.specForm = testserver.NewSpecFormTree(t, testserver.TestServerOptions{SpecRoots: "ACME-1"})
	type ran struct {
		after map[*store.Store]int64
		asks  map[byte]scopedAsk
	}
	results := map[string]ran{}
	for _, name := range scenarioOrder {
		scenario := askScopeScenarios[name]
		after := apitest.EventHead(t, f.database)
		var asks map[byte]scopedAsk
		if !t.Run(name, func(t *testing.T) { asks = scenario.run(t, f) }) {
			t.FailNow()
		}
		results[cmp.Or(scenario.key, name)] = ran{after: map[*store.Store]int64{f.database: after}, asks: asks}
	}

	t.Run("a list at a past time takes an unchanged ask from its row", func(t *testing.T) {
		f.changeEachColumnOfTheIssue(t)
		f.handARequestBackAfterAReply(t)
		differ := requireListedAsTheEventsGive(t, f.database)
		for column, times := range requireListedAsTheEventsGive(t, f.specForm.Database) {
			differ[column] += times
		}
		requireEachColumnDiffered(t, differ)
	})

	for _, eventType := range slices.Sorted(maps.Keys(askScopeTable)) {
		cells := askScopeTable[eventType]
		for index, cell := range cells {
			shape := scopeShapes[index]
			t.Run(fmt.Sprintf("%s (%c)", eventType, shape), func(t *testing.T) {
				if cell.no != "" {
					for _, ask := range f.byShape[shape] {
						if written := storedAskEventsAfter(t, f.database, eventType, ask, 0); len(written) != 0 {
							t.Errorf("%s was written for ask %s of shape (%c), which %s excludes: a producer writes it now, so the table needs a row driving it",
								eventType, ask, shape, cell.no)
						}
					}
					return
				}
				for _, name := range cell.yes {
					scenario := askScopeScenarios[name]
					result := results[cmp.Or(scenario.key, name)]
					ask, drove := result.asks[shape]
					if !drove {
						t.Fatalf("the scenario %q (%s) drove no ask of shape (%c)", name, scenario.producer, shape)
					}
					database := cmp.Or(ask.database, f.database)
					written := storedAskEventsAfter(t, database, eventType, ask.id, cmp.Or(ask.after, result.after[database]))
					if len(written) == 0 {
						t.Errorf("%s (%s) wrote no %s for ask %s of shape (%c)", name, scenario.producer, eventType, ask.id, shape)
					}
					for _, event := range written {
						requireScopeID(t, event.payload, ask.scope,
							fmt.Sprintf("%s event %d of ask %s, shape (%c), written by %s (%s)", eventType, event.id, ask.id, shape, name, scenario.producer))
					}
				}
			})
		}
	}

	t.Run("an event keeps the id of its write after the ask moves", func(t *testing.T) {
		moved, _, _ := f.shapeBlock(t)
		opened := storedAskEventsAfter(t, f.database, "ask.opened", moved.id, 0)
		if len(opened) == 0 {
			t.Fatalf("ask %s has no ask.opened", moved.id)
		}
		facts.ExecItems(t, f.database.Pool, `update asks set block_artifact_id = $2 where id = $1`, moved.id, f.spec)
		for _, event := range storedAskEventsAfter(t, f.database, "ask.opened", moved.id, 0) {
			requireScopeID(t, event.payload, f.blocks, fmt.Sprintf("ask.opened %d of ask %s after the ask moved to the spec", event.id, moved.id))
		}
		requireScopeID(t, v2AskRead(t, f.handler, moved.id), f.spec, "GET /api/v2/asks/{id} of the moved ask")
	})

	t.Run("an event keeps the id of its write after its document is removed", func(t *testing.T) {
		removed := apitest.UploadDocument(t, f.handler, "/api/v1/issues/"+f.issue, "removed.md", "# Removed\n\nA quoted passage.\n").Artifact.ID
		testserver.AwaitSettled(t, f.database, removed)
		created := apitest.SessionRequest(t, f.handler, http.MethodPost, "/api/v2/issues/"+f.issue+"/asks", map[string]any{
			"question": "What does this mean?", "anchor": map[string]string{"artifact": removed, "quote": "quoted passage"}, "actor": apitest.SessionActor(),
		})
		if created.Code != http.StatusCreated {
			t.Fatalf("open an ask anchored to the document: status=%d body=%s", created.Code, created.Body.String())
		}
		ask := apitest.DecodeBody[model.Ask](t, created).ID
		testserver.AwaitSettled(t, f.database, removed)
		facts.LetRowsDiffer(t, f.database.Pool)
		for _, table := range []string{"doc_snapshots", "doc_updates", "doc_checkpoints", "artifact_versions", "events"} {
			apitest.SeedExec(t, f.database, "delete the document's "+table, "delete from "+table+" where artifact_id = $1", removed)
		}
		apitest.SeedExec(t, f.database, "delete the document", `delete from artifacts where id = $1`, removed)
		opened := storedAskEventsAfter(t, f.database, "ask.opened", ask, 0)
		if len(opened) == 0 {
			t.Fatalf("ask %s has no ask.opened after its document's removal", ask)
		}
		for _, event := range opened {
			requireScopeID(t, event.payload, removed, fmt.Sprintf("ask.opened %d of ask %s after its anchor's document was removed", event.id, ask))
		}
	})

	t.Run("the /api/v2 reads carry the id", func(t *testing.T) {
		asks := f.everyShape(t)
		onSpec, _, _ := f.blockAsk(t, f.spec)
		for _, shape := range scopeShapes {
			requireScopeID(t, v2AskRead(t, f.handler, asks[shape].id), asks[shape].scope, fmt.Sprintf("GET /api/v2/asks/{id} of shape (%c)", shape))
		}
		requireScopeID(t, v2AskRead(t, f.handler, onSpec), f.spec, "GET /api/v2/asks/{id} of a block ask on the spec")
		lists := []struct {
			what, path, member string
			shapes             []byte
		}{
			{"GET /api/v2/asks?source=", "/api/v2/asks?limit=200&source=" + url.QueryEscape("artifact:"+f.blocks), "items", []byte{scopeShapeBlock, scopeShapeBoth}},
			{"GET /api/v2/issues/{key}/asks", "/api/v2/issues/" + f.issue + "/asks?state=all&limit=200", "items", []byte{scopeShapeBlock, scopeShapeAnchored, scopeShapeBoth, scopeShapeIssueOnly}},
			{"GET /api/v2/issues/{key}/ask-threads", "/api/v2/issues/" + f.issue + "/ask-threads?limit=100", "items", []byte{scopeShapeBlock, scopeShapeAnchored, scopeShapeBoth, scopeShapeIssueOnly}},
			{"GET /api/v2/artifacts/{id}/asks", "/api/v2/artifacts/" + f.projectDoc + "/asks?state=all&limit=200", "items", []byte{scopeShapeProjectDoc}},
			{"GET /api/v2/issues/{key}?include=open_asks", "/api/v2/issues/" + f.issue + "?include=open_asks", "open_asks", []byte{scopeShapeBlock, scopeShapeAnchored, scopeShapeBoth, scopeShapeIssueOnly}},
		}
		for _, list := range lists {
			rows := v2AskRows(t, f.handler, list.path, list.member)
			for _, shape := range list.shapes {
				row, listed := rows[asks[shape].id]
				if !listed {
					t.Errorf("%s lists no ask %s of shape (%c)", list.what, asks[shape].id, shape)
					continue
				}
				requireScopeID(t, row, asks[shape].scope, fmt.Sprintf("%s's row of shape (%c)", list.what, shape))
			}
		}
		questions := v2AskRows(t, f.handler, "/api/v2/issues/"+f.issue+"/decisions?include=open_questions", "open_questions")
		row, listed := questions[onSpec]
		if !listed {
			t.Fatalf("GET /api/v2/issues/{key}/decisions?include=open_questions lists no block ask %s of the spec", onSpec)
		}
		requireScopeID(t, row, f.spec, "GET /api/v2/issues/{key}/decisions?include=open_questions's row")
	})

	t.Run("the /api/v2 writes answer the id", func(t *testing.T) {
		opened := v2Write(t, f.handler, http.MethodPost, "/api/v2/issues/"+f.issue+"/asks", map[string]any{
			"question": "Opened through /api/v2?", "options": []map[string]string{{"label": "Yes"}, {"label": "No"}},
			"anchor": map[string]string{"artifact": f.anchors, "quote": "quiet harbor"},
		}, http.StatusCreated)
		requireScopeID(t, opened, f.anchors, "POST /api/v2/issues/{key}/asks's answer")
		id := v2ID(t, opened)
		edited := v2Write(t, f.handler, http.MethodPatch, "/api/v2/asks/"+id, map[string]any{"question": "Reworded through /api/v2?"}, http.StatusOK)
		requireScopeID(t, edited, f.anchors, "PATCH /api/v2/asks/{id}'s answer")
		answered := v2Write(t, f.handler, http.MethodPut, "/api/v2/asks/"+id+"/state", map[string]any{
			"state": "answered", "selected": []string{"Yes"}, "expected_edited_at": json.RawMessage(edited["edited_at"]),
		}, http.StatusOK)
		requireScopeID(t, answered, f.anchors, "PUT /api/v2/asks/{id}/state answered's answer")
		document := v2Write(t, f.handler, http.MethodPost, "/api/v2/artifacts/"+f.projectDoc+"/asks", map[string]any{
			"question": "A document's question through /api/v2?",
		}, http.StatusCreated)
		requireScopeID(t, document, f.projectDoc, "POST /api/v2/artifacts/{id}/asks's answer")
		resolved := v2Write(t, f.handler, http.MethodPut, "/api/v2/asks/"+v2ID(t, document)+"/state", map[string]any{
			"state": "resolved", "reason": "Settled elsewhere.",
		}, http.StatusOK)
		requireScopeID(t, resolved, f.projectDoc, "PUT /api/v2/asks/{id}/state resolved's answer")
	})

	t.Run("a keyed repeat answers the bytes its key kept", func(t *testing.T) {
		const key = "scope-keyed-open"
		target := "/api/v2/issues/" + f.issue + "/asks"
		body := map[string]any{"question": "Opened under a key?"}
		first := apitest.KeyedRequest(t, f.handler, http.MethodPost, target, body, "alice", key)
		if first.Code != http.StatusCreated {
			t.Fatalf("the keyed open: status=%d body=%s", first.Code, first.Body.String())
		}
		members := apitest.DecodeBody[map[string]json.RawMessage](t, first)
		requireScopeID(t, members, f.spec, "the keyed open's answer")
		var kept []byte
		if err := f.database.Pool.QueryRow(context.Background(), `select response from request_keys where idempotency_key = $1`, key).Scan(&kept); err != nil {
			t.Fatalf("read the kept answer: %v", err)
		}
		field := []byte(`"scope_artifact_id":` + string(members["scope_artifact_id"]))
		if !bytes.Contains(kept, field) {
			t.Fatalf("the kept answer holds no %s:\n%s", field, kept)
		}
		kept = bytes.Replace(bytes.Replace(kept, append([]byte{','}, field...), nil, 1), field, nil, 1)
		apitest.SeedExec(t, f.database, "keep the answer without the field", `update request_keys set response = $2 where idempotency_key = $1`, key, kept)
		events := apitest.EventHead(t, f.database)
		repeated := apitest.KeyedRequest(t, f.handler, http.MethodPost, target, body, "alice", key)
		if repeated.Code != http.StatusCreated {
			t.Fatalf("the keyed repeat: status=%d body=%s", repeated.Code, repeated.Body.String())
		}
		if !bytes.Equal(repeated.Body.Bytes(), kept) {
			t.Fatalf("the keyed repeat answered\n%s\nwant the kept bytes\n%s", repeated.Body.Bytes(), kept)
		}
		if _, present := scopeOf(t, apitest.DecodeBody[map[string]json.RawMessage](t, repeated), "the keyed repeat"); present {
			t.Fatalf("the keyed repeat carries scope_artifact_id, which its kept answer does not")
		}
		if after := apitest.EventHead(t, f.database); after != events {
			t.Fatalf("the keyed repeat appended events %d to %d", events+1, after)
		}
	})
}

func v2AskRead(t *testing.T, handler http.Handler, id string) map[string]json.RawMessage {
	t.Helper()
	read := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/asks/"+id, nil, "alice")
	if read.Code != http.StatusOK {
		t.Fatalf("GET /api/v2/asks/%s: status=%d body=%s", id, read.Code, read.Body.String())
	}
	return apitest.DecodeBody[map[string]json.RawMessage](t, read)
}

func v2AskRows(t *testing.T, handler http.Handler, path, member string) map[string]map[string]json.RawMessage {
	t.Helper()
	read := apitest.DispatchRequest(t, handler, http.MethodGet, path, nil, "alice")
	if read.Code != http.StatusOK {
		t.Fatalf("GET %s: status=%d body=%s", path, read.Code, read.Body.String())
	}
	var listed []map[string]json.RawMessage
	if err := json.Unmarshal(apitest.DecodeBody[map[string]json.RawMessage](t, read)[member], &listed); err != nil {
		t.Fatalf("GET %s: decode %s: %v", path, member, err)
	}
	rows := make(map[string]map[string]json.RawMessage, len(listed))
	for _, row := range listed {
		rows[v2ID(t, row)] = row
	}
	return rows
}

func v2Write(t *testing.T, handler http.Handler, method, path string, body any, want int) map[string]json.RawMessage {
	t.Helper()
	written := apitest.DispatchRequest(t, handler, method, path, body, "alice")
	if written.Code != want {
		t.Fatalf("%s %s: status=%d body=%s, want %d", method, path, written.Code, written.Body.String(), want)
	}
	return apitest.DecodeBody[map[string]json.RawMessage](t, written)
}

func v2ID(t *testing.T, row map[string]json.RawMessage) string {
	t.Helper()
	var id string
	if err := json.Unmarshal(row["id"], &id); err != nil {
		t.Fatalf("the ask row's id %s: %v", row["id"], err)
	}
	return id
}

func TestAnAskOnNoDocumentCarriesNoScope(t *testing.T) {
	t.Parallel()
	t.Run("an issue whose spec raw SQL took away", func(t *testing.T) {
		handler, database := testserver.NewTestHandlerWithStore(t)
		issue := apitest.CreateInteractionIssue(t, handler, "NOSCOPE", "An issue with no spec", "A spec")
		apitest.SeedExec(t, database, "take the issue's spec away", `update artifacts set is_primary = false where id = $1`, issue.PrimaryArtifactID)
		answered := apitest.CreateSessionAsk(t, handler, issue.Key, "Answer me?")
		resolved := apitest.CreateSessionAsk(t, handler, issue.Key, "Resolve me?")
		if response := apitest.DispatchRequest(t, handler, http.MethodPut, "/api/v2/asks/"+answered+"/state", map[string]any{"state": "answered", "expected_edited_at": nil, "text": "Yes."}, "alice"); response.Code != http.StatusOK {
			t.Fatalf("answer: status=%d body=%s", response.Code, response.Body.String())
		}
		if response := apitest.SessionRequest(t, handler, http.MethodPut, "/api/v2/asks/"+resolved+"/state", map[string]any{
			"state": "resolved", "reason": "Settled.", "actor": apitest.SessionActor(),
		}); response.Code != http.StatusOK {
			t.Fatalf("resolve: status=%d body=%s", response.Code, response.Body.String())
		}
		for _, written := range []struct{ ask, eventType string }{
			{answered, "ask.opened"}, {answered, "ask.answered"}, {resolved, "ask.opened"}, {resolved, "ask.resolved"},
		} {
			events := storedAskEventsAfter(t, database, written.eventType, written.ask, 0)
			if len(events) == 0 {
				t.Fatalf("ask %s has no %s", written.ask, written.eventType)
			}
			for _, event := range events {
				if scope, present := scopeOf(t, event.payload, written.eventType); present {
					t.Errorf("%s %d of ask %s on no document carries scope_artifact_id %s, want none", written.eventType, event.id, written.ask, scope)
				}
			}
		}
		rows := v2AskRows(t, handler, "/api/v2/issues/"+issue.Key+"/asks?state=all", "items")
		for _, ask := range []string{answered, resolved} {
			if scope, present := scopeOf(t, v2AskRead(t, handler, ask), "GET /api/v2/asks/{id}"); present {
				t.Errorf("GET /api/v2/asks/%s of an ask on no document carries scope_artifact_id %s", ask, scope)
			}
			row, listed := rows[ask]
			if !listed {
				t.Fatalf("GET /api/v2/issues/{key}/asks lists no ask %s", ask)
			}
			if scope, present := scopeOf(t, row, "GET /api/v2/issues/{key}/asks"); present {
				t.Errorf("GET /api/v2/issues/{key}/asks's row of ask %s on no document carries scope_artifact_id %s", ask, scope)
			}
			questions := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/references/questions?kind=ask&id="+ask, nil, "alice")
			if questions.Code != http.StatusNotFound {
				t.Errorf("the question map of ask %s on no document: status=%d body=%s, want 404", ask, questions.Code, questions.Body.String())
			}
		}
	})
	t.Run("no route leaves an issue with no spec", func(t *testing.T) {
		handler, database := testserver.NewTestHandlerWithStore(t)
		issue := apitest.CreateInteractionIssue(t, handler, "SPECKEPT", "An issue holds its spec", "A spec")
		var primaries int
		var primary string
		if err := database.Pool.QueryRow(context.Background(), `
			select count(*), coalesce(min(id::text), '') from artifacts where issue_key = $1 and is_primary
		`, issue.Key).Scan(&primaries, &primary); err != nil {
			t.Fatalf("read the issue's spec: %v", err)
		}
		if primaries != 1 || primary != issue.PrimaryArtifactID {
			t.Fatalf("the new issue holds %d primary documents (%s), want its spec %s alone", primaries, primary, issue.PrimaryArtifactID)
		}
		removal := apitest.DispatchRequest(t, handler, http.MethodDelete, "/api/v1/artifacts/"+issue.PrimaryArtifactID, nil, "alice")
		if removal.Code < 400 || !strings.Contains(removal.Body.String(), "it is the issue's spec") {
			t.Fatalf("remove the issue's spec: status=%d body=%s, want a refusal naming the spec", removal.Code, removal.Body.String())
		}
		if err := database.Pool.QueryRow(context.Background(), `
			select count(*) from artifacts where issue_key = $1 and is_primary
		`, issue.Key).Scan(&primaries); err != nil || primaries != 1 {
			t.Fatalf("after the refused removal the issue holds %d primary documents (%v), want 1", primaries, err)
		}
	})
}
