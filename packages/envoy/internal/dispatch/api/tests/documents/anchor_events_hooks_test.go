//go:build testhooks

package documents_test

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

type anchoredEventRow struct {
	writer  string
	event   string
	options testserver.TestServerOptions
	run     func(t *testing.T, rig *testserver.AnchorRig, world *testserver.AsOfThreadWorld) anchoredEventWrite
}

func (row anchoredEventRow) check(t *testing.T) {
	t.Run(row.writer+" ("+row.event+")", func(t *testing.T) {
		rig, world := newAnchorEventRig(t, row.options, apitest.AnchorEventSpec)
		write := row.run(t, rig, world)
		requireEventCarriesTheRowsAnchor(t, rig.Database, row.event, write)
	})
}

func anchoredEventRows(t *testing.T) []anchoredEventRow {
	peerOptions := testserver.TestServerOptions{Settle: time.Hour, DocumentSocket: true}
	settling := testserver.TestServerOptions{Settle: 20 * time.Millisecond, DocumentSocket: true}
	return []anchoredEventRow{
		{
			writer: "the comment create", event: "comment.created", options: peerOptions,
			run: func(t *testing.T, rig *testserver.AnchorRig, _ *testserver.AsOfThreadWorld) anchoredEventWrite {
				comment := rig.Comment(t, "On beta.", "beta", nil)
				return anchoredEventWrite{table: "comments", id: comment.ID}
			},
		},
		{
			writer: "a reply that reopens", event: "comment.reopened", options: peerOptions,
			run: func(t *testing.T, rig *testserver.AnchorRig, _ *testserver.AsOfThreadWorld) anchoredEventWrite {
				comment := rig.Comment(t, "On beta.", "beta", nil)
				rig.Post(t, "resolve the comment", "/api/v1/comments/"+comment.ID+"/resolve", map[string]any{})
				testserver.PeerDeletesTheAnchoredBlock(t, rig)
				rig.Post(t, "reply to the resolved comment", "/api/v1/issues/"+rig.Key+"/comments",
					map[string]any{"body": "Not settled yet.", "reply_to": comment.ID})
				return anchoredEventWrite{table: "comments", id: comment.ID}
			},
		},
		{
			writer: "the delivery reply", event: "comment.answered",
			options: testserver.TestServerOptions{Settle: time.Hour, DocumentSocket: true, EnvoyURL: apitest.FailingSendListener(t, "anchor-answerer")},
			run: func(t *testing.T, rig *testserver.AnchorRig, _ *testserver.AsOfThreadWorld) anchoredEventWrite {
				created := apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/v1/issues/"+rig.Key+"/comments", map[string]any{
					"body":     "Look at beta when you can.",
					"anchor":   map[string]any{"artifact": "spec", "quote": "beta"},
					"mentions": []map[string]string{{"target": "session:anchor-answerer"}},
				}, "alice")
				if created.Code != http.StatusCreated {
					t.Fatalf("create the mentioned comment: status=%d body=%s", created.Code, created.Body.String())
				}
				comment := apitest.DecodeBody[model.Comment](t, created)
				testserver.PeerDeletesTheAnchoredBlock(t, rig)
				answered := apitest.BearerRequest(t, rig.Handler, http.MethodPost, "/api/v1/comments/"+comment.ID+"/reply", map[string]any{
					"actor": map[string]any{"kind": "session", "id": "anchor-answerer"}, "attempt": 1, "body": "Looked, and it holds.",
				})
				if answered.Code != http.StatusCreated {
					t.Fatalf("the session's answer to its mention: status=%d body=%s", answered.Code, answered.Body.String())
				}
				return anchoredEventWrite{table: "comments", id: apitest.DecodeBody[model.Comment](t, answered).ID}
			},
		},
		{
			writer: "the body edit", event: "comment.edited", options: peerOptions,
			run: func(t *testing.T, rig *testserver.AnchorRig, _ *testserver.AsOfThreadWorld) anchoredEventWrite {
				comment := rig.Comment(t, "On beta.", "beta", nil)
				testserver.PeerDeletesTheAnchoredBlock(t, rig)
				edited := apitest.DispatchRequest(t, rig.Handler, http.MethodPatch, "/api/v1/comments/"+comment.ID,
					map[string]any{"body": "On beta, rewritten."}, "alice")
				if edited.Code != http.StatusOK {
					t.Fatalf("edit the comment's body: status=%d body=%s", edited.Code, edited.Body.String())
				}
				requireAnswerCarriesTheRowsAnchor(t, rig.Database, "the PATCH answer", "comments", comment.ID,
					apitest.DecodeBody[model.Comment](t, edited).Anchor)
				return anchoredEventWrite{table: "comments", id: comment.ID}
			},
		},
		{
			writer: "the reopen", event: "comment.reopened", options: peerOptions,
			run: func(t *testing.T, rig *testserver.AnchorRig, _ *testserver.AsOfThreadWorld) anchoredEventWrite {
				comment := rig.Comment(t, "On beta.", "beta", nil)
				rig.Post(t, "resolve the comment", "/api/v1/comments/"+comment.ID+"/resolve", map[string]any{})
				testserver.PeerDeletesTheAnchoredBlock(t, rig)
				rig.Post(t, "reopen the comment", "/api/v1/comments/"+comment.ID+"/reopen", map[string]any{})
				return anchoredEventWrite{table: "comments", id: comment.ID}
			},
		},
		{
			writer: "the resolve", event: "comment.resolved", options: peerOptions,
			run: func(t *testing.T, rig *testserver.AnchorRig, _ *testserver.AsOfThreadWorld) anchoredEventWrite {
				comment := rig.Comment(t, "On beta.", "beta", nil)
				testserver.PeerDeletesTheAnchoredBlock(t, rig)
				rig.Post(t, "resolve the comment", "/api/v1/comments/"+comment.ID+"/resolve", map[string]any{})
				return anchoredEventWrite{table: "comments", id: comment.ID}
			},
		},
		{
			writer: "the accept", event: "suggestion.accepted", options: testserver.TestServerOptions{Settle: time.Hour},
			run: func(t *testing.T, rig *testserver.AnchorRig, _ *testserver.AsOfThreadWorld) anchoredEventWrite {
				suggestion := rig.Suggestion(t, "Alpha beta.", apitest.CalloutHolding("written-callout", "Replaced."), nil)
				rig.Post(t, "accept the suggestion over the whole block",
					"/api/v1/comments/"+suggestion.ID+"/accept", map[string]any{})
				return anchoredEventWrite{table: "comments", id: suggestion.ID}
			},
		},
		{
			writer: "the reject", event: "suggestion.rejected", options: testserver.TestServerOptions{Settle: time.Hour},
			run: func(t *testing.T, rig *testserver.AnchorRig, _ *testserver.AsOfThreadWorld) anchoredEventWrite {
				suggestion := rig.Suggestion(t, "beta", "beta and more", nil)
				rig.Post(t, "reject the suggestion",
					"/api/v1/comments/"+suggestion.ID+"/reject", map[string]any{})
				return anchoredEventWrite{table: "comments", id: suggestion.ID}
			},
		},
		{
			writer: "the delete", event: "comment.deleted", options: peerOptions,
			run: func(t *testing.T, rig *testserver.AnchorRig, _ *testserver.AsOfThreadWorld) anchoredEventWrite {
				comment := rig.Comment(t, "On beta.", "beta", nil)
				testserver.PeerDeletesTheAnchoredBlock(t, rig)
				answered := apitest.DeleteThreadComment(t, rig.Handler, comment.ID, "alice")
				requireAnswerCarriesTheRowsAnchor(t, rig.Database, "the DELETE answer", "comments", comment.ID, answered.Anchor)
				return anchoredEventWrite{table: "comments", id: comment.ID}
			},
		},
		{
			writer: "the route's refresh event", event: "comment.anchor_refreshed", options: peerOptions,
			run: func(t *testing.T, rig *testserver.AnchorRig, _ *testserver.AsOfThreadWorld) anchoredEventWrite {
				comment := rig.Comment(t, "On beta.", "beta", nil)
				testserver.PeerDeletesTheAnchoredBlock(t, rig)
				rig.PostPatch(t, "edit the comment's body", "/api/v1/comments/"+comment.ID,
					map[string]any{"body": "On beta, rewritten."})
				return anchoredEventWrite{table: "comments", id: comment.ID}
			},
		},
		{
			writer: "the refresh's own", event: "comment.anchor_refreshed", options: peerOptions,
			run: func(t *testing.T, rig *testserver.AnchorRig, _ *testserver.AsOfThreadWorld) anchoredEventWrite {
				comment := rig.Comment(t, "On beta.", "beta", nil)
				testserver.PeerDeletesTheAnchoredBlock(t, rig)
				rig.SettlePeerUpdates(t)
				return anchoredEventWrite{table: "comments", id: comment.ID}
			},
		},
		{
			writer: "the ask create", event: "ask.opened", options: peerOptions,
			run: func(t *testing.T, rig *testserver.AnchorRig, _ *testserver.AsOfThreadWorld) anchoredEventWrite {
				ask := rig.Ask(t, "Is beta right?", "beta")
				return anchoredEventWrite{table: "asks", id: ask.ID}
			},
		},
		{
			writer: "the ask edit", event: "ask.edited", options: peerOptions,
			run: func(t *testing.T, rig *testserver.AnchorRig, _ *testserver.AsOfThreadWorld) anchoredEventWrite {
				ask := rig.Ask(t, "Is beta right?", "beta")
				testserver.PeerDeletesTheAnchoredBlock(t, rig)
				edited := apitest.DispatchRequest(t, rig.Handler, http.MethodPatch, "/api/v1/asks/"+ask.ID, map[string]any{
					"question": "Is beta still right?",
				}, "alice")
				if edited.Code != http.StatusOK {
					t.Fatalf("edit the ask: status=%d body=%s", edited.Code, edited.Body.String())
				}
				return anchoredEventWrite{table: "asks", id: ask.ID}
			},
		},
		{
			writer: "the answer", event: "ask.answered", options: peerOptions,
			run: func(t *testing.T, rig *testserver.AnchorRig, _ *testserver.AsOfThreadWorld) anchoredEventWrite {
				ask := rig.Ask(t, "Is beta right?", "beta")
				testserver.PeerDeletesTheAnchoredBlock(t, rig)
				rig.Post(t, "answer the ask", "/api/v1/asks/"+ask.ID+"/answer", map[string]any{
					"text": "It is right.", "expected_edited_at": rig.ReadAsk(t, ask.ID).EditedAt,
				})
				return anchoredEventWrite{table: "asks", id: ask.ID}
			},
		},
		{
			writer: "the resolve of an ask", event: "ask.resolved", options: peerOptions,
			run: func(t *testing.T, rig *testserver.AnchorRig, _ *testserver.AsOfThreadWorld) anchoredEventWrite {
				ask := rig.Ask(t, "Is beta right?", "beta")
				testserver.PeerDeletesTheAnchoredBlock(t, rig)
				apitest.ResolveAskAs("resolved")(t, rig.Handler, rig.Key, ask.ID)
				return anchoredEventWrite{table: "asks", id: ask.ID}
			},
		},
		{
			writer: "the decline of an ask", event: "ask.resolved", options: peerOptions,
			run: func(t *testing.T, rig *testserver.AnchorRig, _ *testserver.AsOfThreadWorld) anchoredEventWrite {
				ask := rig.Ask(t, "Is beta right?", "beta")
				testserver.PeerDeletesTheAnchoredBlock(t, rig)
				declined := apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/v1/asks/"+ask.ID+"/decline", map[string]any{
					"reason": "Not mine to answer.",
				}, "alice")
				if declined.Code != http.StatusOK {
					t.Fatalf("decline the ask: status=%d body=%s", declined.Code, declined.Body.String())
				}
				return anchoredEventWrite{table: "asks", id: ask.ID}
			},
		},
		{
			writer: "asked-of", event: "ask.asked_of", options: peerOptions,
			run: func(t *testing.T, rig *testserver.AnchorRig, _ *testserver.AsOfThreadWorld) anchoredEventWrite {
				ask := rig.Ask(t, "Is beta right?", "beta")
				testserver.PeerDeletesTheAnchoredBlock(t, rig)
				handed := apitest.DispatchRequest(t, rig.Handler, http.MethodPut, "/api/v1/asks/"+ask.ID+"/asked-of", map[string]any{
					"asked_of": "bob",
				}, "alice")
				if handed.Code != http.StatusOK {
					t.Fatalf("hand the ask to a person: status=%d body=%s", handed.Code, handed.Body.String())
				}
				return anchoredEventWrite{table: "asks", id: ask.ID}
			},
		},
		{
			writer: "the issue's close", event: "ask.resolved", options: peerOptions,
			run: func(t *testing.T, rig *testserver.AnchorRig, _ *testserver.AsOfThreadWorld) anchoredEventWrite {
				ask := rig.Ask(t, "Is beta right?", "beta")
				testserver.PeerDeletesTheAnchoredBlock(t, rig)
				rig.PostPatch(t, "close the issue", "/api/v1/issues/"+rig.Key, map[string]any{"status": "done"})
				return anchoredEventWrite{table: "asks", id: ask.ID}
			},
		},
		{
			writer: "the issue's reopen", event: "ask.opened", options: peerOptions,
			run: func(t *testing.T, rig *testserver.AnchorRig, _ *testserver.AsOfThreadWorld) anchoredEventWrite {
				ask := rig.Ask(t, "Is beta right?", "beta")
				held := *ask.Anchor.BlockID
				testserver.PeerDeletesTheAnchoredBlock(t, rig)
				rig.PostPatch(t, "close the issue", "/api/v1/issues/"+rig.Key, map[string]any{"status": "done"})
				closed, _ := rowAnchor(t, rig.Database, "asks", ask.ID)
				if !closed.Orphaned || closed.BlockID != nil {
					t.Errorf("after the close the ask's row reads %s, want it orphaned and naming no block", closed)
				}
				rig.RequireCleared(t, "after the close", "asks", ask.ID, held)
				after := apitest.LastEventID(t, rig.Database)
				rig.PostPatch(t, "reopen the issue", "/api/v1/issues/"+rig.Key, map[string]any{"status": "todo"})
				return anchoredEventWrite{table: "asks", id: ask.ID, after: after}
			},
		},
		{
			writer: "the issue's close, after a peer's edit its settlement missed", event: "ask.resolved", options: peerOptions,
			run: func(t *testing.T, rig *testserver.AnchorRig, world *testserver.AsOfThreadWorld) anchoredEventWrite {
				ask := rig.Ask(t, "Is beta right?", "beta")
				rig.Edit(t, "write an ask block the close withdraws", map[string]any{"op": "insert", "after": "end", "markdown": closingDecisionBlock})
				peer := rig.Peer(t)
				gate := &settleGate{API: api.ServerDepsForTest(world.Served).Docs, settled: make(chan struct{}), release: make(chan struct{})}
				release := sync.OnceFunc(func() { close(gate.release) })
				testcleanup.Add(t, release)
				api.ServerDepsForTest(world.Served).Docs = gate

				closed := apitest.StartJSONRequest(t, testwait.Context(t), rig.Handler, http.MethodPatch,
					"/api/v1/issues/"+rig.Key, map[string]any{"status": "done"})
				testwait.Receive(t, "the close to settle the issue's documents", gate.settled)
				peer.Edit(t, func(tree *pmdoc.Node) error { return apitest.DropPeerBlock(tree, "Alpha ") })
				peer.Barrier(t)
				release()
				if answer := testwait.Receive(t, "the close to answer once the peer's deletion reached the room", closed); answer.Code != http.StatusOK {
					t.Fatalf("close the issue: status=%d body=%s", answer.Code, answer.Body.String())
				}
				return anchoredEventWrite{table: "asks", id: ask.ID}
			},
		},
		{
			writer: "the issue's reopen, after a peer's edit while it was closed", event: "ask.opened", options: peerOptions,
			run: func(t *testing.T, rig *testserver.AnchorRig, _ *testserver.AsOfThreadWorld) anchoredEventWrite {
				ask := rig.Ask(t, "Is beta right?", "beta")
				rig.Edit(t, "write an ask block the close withdraws and the reopen restores",
					map[string]any{"op": "insert", "after": "end", "markdown": closingDecisionBlock})
				peer := rig.Peer(t)
				rig.PostPatch(t, "close the issue", "/api/v1/issues/"+rig.Key, map[string]any{"status": "done"})
				peer.Edit(t, func(tree *pmdoc.Node) error { return apitest.DropPeerBlock(tree, "Alpha ") })
				peer.Barrier(t)
				after := apitest.LastEventID(t, rig.Database)
				rig.PostPatch(t, "reopen the issue", "/api/v1/issues/"+rig.Key, map[string]any{"status": "todo"})
				return anchoredEventWrite{table: "asks", id: ask.ID, after: after}
			},
		},
		{
			writer: "the ask refresh's own", event: "ask.anchor_refreshed", options: peerOptions,
			run: func(t *testing.T, rig *testserver.AnchorRig, _ *testserver.AsOfThreadWorld) anchoredEventWrite {
				ask := rig.Ask(t, "Is beta right?", "beta")
				testserver.PeerDeletesTheAnchoredBlock(t, rig)
				rig.SettlePeerUpdates(t)
				return anchoredEventWrite{table: "asks", id: ask.ID}
			},
		},
		{
			writer: "the approval request", event: "ask.opened", options: settling,
			run: func(t *testing.T, rig *testserver.AnchorRig, _ *testserver.AsOfThreadWorld) anchoredEventWrite {
				request := apitest.RequestApproval(t, rig.Handler, rig.Spec)
				return anchoredEventWrite{table: "asks", id: request.ID}
			},
		},
		{
			writer: "the approval request's hand-back", event: "ask.handed_back", options: settling,
			run: func(t *testing.T, rig *testserver.AnchorRig, _ *testserver.AsOfThreadWorld) anchoredEventWrite {
				request := apitest.RequestApproval(t, rig.Handler, rig.Spec)
				apitest.ReviseDocument(t, rig.Handler, rig.Spec, "Outro.", "Outro, revised.", 2)
				handed := apitest.SessionRequest(t, rig.Handler, http.MethodPost,
					"/api/v2/artifacts/"+rig.Spec+"/approval-requests", map[string]any{"actor": apitest.SessionActor()})
				if handed.Code != http.StatusCreated && handed.Code != http.StatusOK {
					t.Fatalf("hand the approval request back: status=%d body=%s", handed.Code, handed.Body.String())
				}
				return anchoredEventWrite{table: "asks", id: request.ID}
			},
		},
		{
			writer: "the approval ask's edit", event: "ask.edited", options: settling,
			run: func(t *testing.T, rig *testserver.AnchorRig, _ *testserver.AsOfThreadWorld) anchoredEventWrite {
				request := apitest.RequestApproval(t, rig.Handler, rig.Spec)
				apitest.ReviseDocument(t, rig.Handler, rig.Spec, "Outro.", "Outro, revised.", 2)
				return anchoredEventWrite{table: "asks", id: request.ID}
			},
		},
		{
			writer: "the carry's answer", event: "ask.answered", options: settling,
			run: func(t *testing.T, rig *testserver.AnchorRig, _ *testserver.AsOfThreadWorld) anchoredEventWrite {
				apitest.ReviewDocument(t, rig.Handler, rig.Spec, "alice", "approved", "")
				apitest.ReviseDocument(t, rig.Handler, rig.Spec, "Outro.", "Outro, revised.", 2)
				request := apitest.RequestApproval(t, rig.Handler, rig.Spec)
				apitest.ReviseDocument(t, rig.Handler, rig.Spec, "Outro, revised.", "Outro.", 3)
				return anchoredEventWrite{table: "asks", id: request.ID}
			},
		},
		{
			writer: "the ask block's settlement", event: "ask.opened", options: settling,
			run: func(t *testing.T, rig *testserver.AnchorRig, _ *testserver.AsOfThreadWorld) anchoredEventWrite {
				_, askID := apitest.SeedBlockAsk(t, rig.Handler, "A settled ask block", "decision", apitest.TransportAsk, "Which transport?")
				return anchoredEventWrite{table: "asks", id: askID}
			},
		},
		{
			writer: "the ask block's restoration", event: "ask.opened", options: settling,
			run: func(t *testing.T, rig *testserver.AnchorRig, _ *testserver.AsOfThreadWorld) anchoredEventWrite {
				issue, askID := apitest.SeedBlockAsk(t, rig.Handler, "A retracted ask block", "decision", apitest.TransportAsk, "Which transport?")
				apitest.RemoveBlockAsABrowserDoes(t, rig.Documents, issue.PrimaryArtifactID, "decision")
				apitest.SettleDocument(t, rig.Handler, issue.PrimaryArtifactID, issue.Key, "after-delete")
				after := apitest.LastEventID(t, rig.Database)
				restoreAskBlock(t, rig.Handler, issue.PrimaryArtifactID)
				apitest.SettleDocument(t, rig.Handler, issue.PrimaryArtifactID, issue.Key, "after-restore")
				return anchoredEventWrite{table: "asks", id: askID, after: after}
			},
		},
		{
			writer: "the ask block's edit", event: "ask.edited", options: settling,
			run: func(t *testing.T, rig *testserver.AnchorRig, _ *testserver.AsOfThreadWorld) anchoredEventWrite {
				issue, askID := apitest.SeedBlockAsk(t, rig.Handler, "An edited ask block", "decision", apitest.TransportAsk, "Which transport?")
				edited := apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/v2/artifacts/"+issue.PrimaryArtifactID+"/edits", map[string]any{
					"ops": []map[string]string{{"op": "replace", "find": "Which transport?", "with": "Which transport ships first?"}},
				}, "alice")
				if edited.Code != http.StatusOK {
					t.Fatalf("edit the ask block's question: status=%d body=%s", edited.Code, edited.Body.String())
				}
				apitest.SettleDocument(t, rig.Handler, issue.PrimaryArtifactID, issue.Key, "after-edit")
				return anchoredEventWrite{table: "asks", id: askID}
			},
		},
		{
			writer: "the ask block's retraction", event: "ask.resolved", options: settling,
			run: func(t *testing.T, rig *testserver.AnchorRig, _ *testserver.AsOfThreadWorld) anchoredEventWrite {
				issue, askID := apitest.SeedBlockAsk(t, rig.Handler, "A deleted ask block", "decision", apitest.TransportAsk, "Which transport?")
				apitest.RemoveBlockAsABrowserDoes(t, rig.Documents, issue.PrimaryArtifactID, "decision")
				apitest.SettleDocument(t, rig.Handler, issue.PrimaryArtifactID, issue.Key, "after-delete")
				return anchoredEventWrite{table: "asks", id: askID}
			},
		},
		{
			writer: "the ask block's restored answer", event: "ask.answered", options: settling,
			run: func(t *testing.T, rig *testserver.AnchorRig, _ *testserver.AsOfThreadWorld) anchoredEventWrite {
				issue, askID := apitest.SeedBlockAsk(t, rig.Handler, "A restored answer", "decision", apitest.TransportAsk, "Which transport?")
				before := testserver.ReadBlockAsk(t, rig.Handler, askID)
				rig.Post(t, "answer the block ask", "/api/v1/asks/"+askID+"/answer", map[string]any{
					"selected": []string{"REST"}, "expected_edited_at": before.EditedAt,
				})
				deleted := apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/v2/artifacts/"+issue.PrimaryArtifactID+"/edits", map[string]any{
					"ops":          []map[string]string{{"op": "delete", "block": "decision"}},
					"precondition": apitest.UploadBase(t, rig.Handler, issue.PrimaryArtifactID),
				}, "bob")
				if deleted.Code != http.StatusOK {
					t.Fatalf("delete the answered block: status=%d body=%s", deleted.Code, deleted.Body.String())
				}
				apitest.SettleDocument(t, rig.Handler, issue.PrimaryArtifactID, issue.Key, "after-delete")
				if _, err := rig.Database.Pool.Exec(context.Background(), `
					update asks
					set state = 'resolved', answer = null,
						resolution = jsonb_build_object('kind', 'retracted',
							'reason', 'removed from the document in version 3',
							'actor', jsonb_build_object('kind', 'system', 'id', 'document-settlement'), 'at', now())
					where id = $1
				`, askID); err != nil {
					t.Fatalf("seed the legacy settlement retraction: %v", err)
				}
				after := apitest.LastEventID(t, rig.Database)
				restoreAskBlock(t, rig.Handler, issue.PrimaryArtifactID)
				apitest.SettleDocument(t, rig.Handler, issue.PrimaryArtifactID, issue.Key, "after-restore")
				return anchoredEventWrite{table: "asks", id: askID, after: after}
			},
		},
	}
}

func restoreAskBlock(t *testing.T, handler http.Handler, artifactID string) {
	t.Helper()
	restored := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/artifacts/"+artifactID+"/edits", map[string]any{
		"ops": []map[string]string{{"op": "insert", "after": "end", "markdown": apitest.TransportAsk}},
	}, "alice")
	if restored.Code != http.StatusOK {
		t.Fatalf("restore the ask block: status=%d body=%s", restored.Code, restored.Body.String())
	}
}

func TestEveryWriterOfAnAnchoredStateEventCarriesTheAnchorTheWriteLeft(t *testing.T) {
	t.Parallel()
	rows := anchoredEventRows(t)

	named := map[string]bool{}
	for _, row := range rows {
		named[row.event] = true
	}
	commentKinds := []string{
		"comment.created", "comment.answered", "comment.edited", "comment.deleted",
		"comment.resolved", "comment.reopened", "comment.anchor_refreshed",
		"suggestion.accepted", "suggestion.rejected",
	}
	for _, kind := range slices.Concat(commentKinds, asof.AskStateTypes()) {
		if !named[kind] {
			t.Errorf("no row names a writer of %s, which the as-of read takes a row's state from", kind)
		}
	}

	for _, row := range rows {
		if strings.HasPrefix(row.event, "ask.") {
			row.check(t)
		}
	}

	t.Run("the issue's reopen that leaves a request resolved (ask.resolved)", func(t *testing.T) {
		fault := testserver.FormFaults[0]
		tree := testserver.NewSpecFormTree(t, testserver.TestServerOptions{SpecRoots: "ACME-1", DocumentSocket: true, Settle: 20 * time.Millisecond})
		documents, ok := tree.Deps.Docs.(*docs.Service)
		if !ok {
			t.Fatalf("the server's document service is %T, want *docs.Service", tree.Deps.Docs)
		}
		issue := apitest.CreateFormIssue(t, tree.Handler, tree.Root, "A request the reopen leaves resolved", fault.Document(fault.Clean))
		request := testserver.RequireFormRequestOpened(t, apitest.RequestFormApproval(t, tree.Handler, issue.PrimaryArtifactID, nil)).Ask.ID
		peer := apitest.ConnectBrowserPeer(t, documents, issue.PrimaryArtifactID)
		testcleanup.Add(t, peer.Close)
		apitest.CloseIssueThroughPatch(t, tree.Handler, tree.Database, issue.Key)
		closed := apitest.ClosedEditFixture{
			Handler: tree.Handler, Database: tree.Database, Documents: documents,
			Spec: issue.PrimaryArtifactID, Peer: peer,
		}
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
		after := apitest.LastEventID(t, tree.Database)

		if reopened := apitest.DispatchRequest(t, tree.Handler, http.MethodPatch, "/api/v1/issues/"+issue.Key,
			map[string]any{"status": "todo"}, "alice"); reopened.Code != http.StatusOK {
			t.Fatalf("reopen the issue: status=%d body=%s", reopened.Code, reopened.Body.String())
		}

		requireEventCarriesTheRowsAnchor(t, tree.Database, "ask.resolved",
			anchoredEventWrite{table: "asks", id: request, after: after})
	})
}

func TestEveryWriterOfAnAnchoredCommentEventCarriesTheAnchorTheWriteLeft(t *testing.T) {
	t.Parallel()
	for _, row := range anchoredEventRows(t) {
		if !strings.HasPrefix(row.event, "ask.") {
			row.check(t)
		}
	}

	for _, refusal := range []struct{ name, route string }{
		{name: "the accept's orphaning", route: "accept"},
		{name: "the reject's orphaning", route: "reject"},
	} {
		t.Run(refusal.name+" (comment.anchor_refreshed)", func(t *testing.T) {
			rig, world := newAnchorEventRig(t, testserver.TestServerOptions{Settle: time.Hour, DocumentSocket: true}, apitest.AnchorEventSpec)
			apitest.WriteBrowserMark(t, rig.Database, rig.Documents, rig.Spec, docs.MarkSpec{
				Kind: docs.MarkSuggestion, ID: "m-orphaned",
				Attrs: apitest.BrowserSuggestionAttrs("m-orphaned", "user:alice", "replace"),
			}, "beta")
			created := apitest.SessionRequest(t, rig.Handler, http.MethodPost, "/api/v1/issues/"+rig.Key+"/comments", map[string]any{
				"body": "Suggested.", "anchor": map[string]any{"artifact": "spec", "mark_id": "m-orphaned"},
				"actor": apitest.SessionActor(), "suggestion": map[string]string{"replace_with": "gamma"},
			})
			if created.Code != http.StatusCreated {
				t.Fatalf("record the browser's suggestion mark: status=%d body=%s", created.Code, created.Body.String())
			}
			suggestion := apitest.DecodeBody[model.Comment](t, created)
			peer := rig.Peer(t)
			peer.Edit(t, func(tree *pmdoc.Node) error { return dropMarkedRuns(tree) })
			peer.Barrier(t)
			world.Settle(t)
			before := apitest.DatabaseCut(t, rig.Database)

			refused := apitest.DispatchRequest(t, rig.Handler, http.MethodPost,
				"/api/v1/comments/"+suggestion.ID+"/"+refusal.route, map[string]any{}, "alice")
			if refused.Code != http.StatusConflict || !strings.Contains(refused.Body.String(), `"code":"ANCHOR_ORPHANED"`) {
				t.Fatalf("%s a suggestion whose mark is gone: status=%d body=%s, want 409 ANCHOR_ORPHANED",
					refusal.route, refused.Code, refused.Body.String())
			}

			requireEventCarriesTheRowsAnchor(t, rig.Database, "comment.anchor_refreshed",
				anchoredEventWrite{table: "comments", id: suggestion.ID})
			requireOrphanedBefore(t, rig.Database, "after the 409 that orphaned the suggestion",
				"comment.anchor_refreshed", suggestion.ID, 0, false)
			world.Settle(t)
			doc, absent := world.ReadAt(t, "/api/v1/comments/"+suggestion.ID, before)
			flag, ok := apitest.MemberOf(doc, "comment", "anchor", "orphaned")
			if !ok || flag != false || apitest.NamedAbsent(absent, "/comment/anchor/orphaned") {
				t.Errorf("at a cut before the 409 the anchor reads orphaned %v (held=%t), with %v absent; want false, and given",
					flag, ok, absent)
			}
		})
	}
}

const closingDecisionBlock = ":::ask{#closing-decision urgency=\"high\" multiple=\"false\"}\nShip it now?\n:::\n"

type settleGate struct {
	docs.API
	settled chan struct{}
	release chan struct{}
	once    sync.Once
}

func (g *settleGate) SettleIssueDocuments(ctx context.Context, issueKey string) error {
	err := g.API.SettleIssueDocuments(ctx, issueKey)
	g.once.Do(func() {
		close(g.settled)
		select {
		case <-g.release:
		case <-ctx.Done():
		}
	})
	return err
}
