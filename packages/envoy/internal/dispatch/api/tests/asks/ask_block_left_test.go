//go:build testhooks

package asks_test

import (
	"context"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/refs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

// drainAskBlockChanges runs what the server runs on its own ticks after a block leaves a document
// or comes back: the block index, which writes the document's blocks and owes the ask whose block
// it adds or drops a new index, and then the forms drain, which indexes
// that ask again, until the forms queue owes nothing.
func drainAskBlockChanges(t *testing.T, database *store.Store, service *docs.Service) {
	t.Helper()
	drainBlockIndexes(t, database, service)
	ctx := context.Background()
	testwait.UntilPolling(t, 20*time.Millisecond, "the forms drain to owe nothing", func() (string, bool) {
		if _, err := service.ReconcileRefsForms(ctx, refs.RefsFormsOwed, refs.Owed{}, apitest.ZeroFormsMemo(service.ReconcileRefsForms)); err != nil {
			t.Fatalf("one pass of the forms drain: %v", err)
		}
		var owed int
		if err := database.Pool.QueryRow(ctx, `select count(*)::int from refs_forms_owed`).Scan(&owed); err != nil {
			t.Fatalf("count what the forms queue owes: %v", err)
		}
		return fmt.Sprintf("%d rows owed", owed), owed == 0
	})
}

// askRefsTo is how many rows of refs the ask writes to the issue key: the ask's own edges.
func askRefsTo(t *testing.T, database *store.Store, askID, key string) int {
	t.Helper()
	var edges int
	if err := database.Pool.QueryRow(context.Background(), `
		select count(*)::int from refs
		where from_kind = 'ask' and from_id = $1 and to_kind = 'issue' and to_id = $2
	`, askID, key).Scan(&edges); err != nil {
		t.Fatalf("count the edges of ask %s to %s: %v", askID, key, err)
	}
	return edges
}

// blockIndexHolds reports whether the document's block index (document_blocks) holds the block.
func blockIndexHolds(t *testing.T, database *store.Store, artifactID, blockID string) bool {
	t.Helper()
	var held bool
	if err := database.Pool.QueryRow(context.Background(), `
		select exists (select 1 from document_blocks where artifact_id = $1::uuid and block_id = $2)
	`, artifactID, blockID).Scan(&held); err != nil {
		t.Fatalf("read whether the block index of %s holds %s: %v", artifactID, blockID, err)
	}
	return held
}

// blockIndexRows is every block id and type the document's block index holds, for a failure.
func blockIndexRows(t *testing.T, database *store.Store, artifactID string) string {
	t.Helper()
	var listed string
	if err := database.Pool.QueryRow(context.Background(), `
		select coalesce(string_agg(block_id || ':' || type, ', ' order by block_id), 'none')
		from document_blocks where artifact_id = $1::uuid`, artifactID).Scan(&listed); err != nil {
		t.Fatalf("read the block index of %s: %v", artifactID, err)
	}
	return listed
}

// A mention of an ask block keeps one source when the block leaves its document (refs.AskBlockHeldSQL):
// while the document holds the block its index owns the question, and once the block is gone the
// ask's own question is the source again, so the key keeps one edge and one backlink instead of
// none. The block leaves through a person's editor, the one writer that may take it out, in two
// ways the ask's row records differently: settlement retracts an open ask in its own name, and an
// answered ask keeps its answer, with the person's removal on its node. refs.RebuildAll reads the
// same rule. Putting the block back gives the question back to the document: one edge again, the
// block's.
//
// The control is the rule that read any block id as held: under it the ask writes no edge once
// its block is gone, and the key has no backlink at all (the reviewer's probe of #10408 at
// 4a827aa5).
func TestAnAskWhoseBlockLeftItsDocumentKeepsItsQuestionsOneSource(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name     string
		answered bool
	}{
		{"an open ask, which settlement retracts", false},
		{"an answered ask, which keeps its answer", true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			handler, database, documentService := testserver.BlockAskHandlerWithDocuments(t)
			ctx := context.Background()
			apitest.CreateReferenceAPIProject(t, handler, "AIM")
			question := apitest.MentionTargetIssue(t, handler, "AIM", "The way the removed question names")
			base := apitest.BacklinkBaselines(t, handler, question.Key)
			markdown := citingAskBlockMarkdown(question.Key, "east")
			issue := apitest.CreateInteractionIssue(t, handler, "TEST", "A decision whose block leaves", markdown)
			apitest.AwaitIndexedAskBlock(t, handler, issue.PrimaryArtifactID, "q1", "Which way for "+question.Key+"?")
			ask := apitest.BlockAskID(t, handler, issue.Key, "q1")
			if row.answered {
				apitest.AnswerPartAsk(t, handler, testserver.ReadBlockAsk(t, handler, ask), "alice", nil, "Take the long way.")
				testserver.AwaitSettled(t, database, issue.PrimaryArtifactID)
			}
			requireOneBacklink(t, handler, database, base, "the block in its document", question.Key, "/spec#b-")
			// The rule reads the document's block index: the block index of the version that
			// holds the block must hold it, and the forms drain's index of the ask, which reads it
			// from the database, must leave the ask without an edge of its own.
			drainAskBlockChanges(t, database, documentService)
			if !blockIndexHolds(t, database, issue.PrimaryArtifactID, "q1") {
				t.Fatalf("the spec's block index does not hold the ask block q1: %s", blockIndexRows(t, database, issue.PrimaryArtifactID))
			}
			if _, err := database.Pool.Exec(ctx, `insert into refs_forms_owed (kind, id) values ('ask', $1::uuid) on conflict (kind, id) do update set enqueued_at = now()`, ask); err != nil {
				t.Fatalf("owe the block ask a new index: %v", err)
			}
			drainAskBlockChanges(t, database, documentService)
			requireOneBacklink(t, handler, database, base, "the forms drain's index of the held ask", question.Key, "/spec#b-")
			if edges := askRefsTo(t, database, ask, question.Key); edges != 0 {
				t.Fatalf("the forms drain's index of the ask whose block the spec holds writes %d edges to %s, want none", edges, question.Key)
			}

			apitest.RemoveBlockAsABrowserDoes(t, documentService, issue.PrimaryArtifactID, "q1")
			apitest.SettleDocument(t, handler, issue.PrimaryArtifactID, issue.Key, "after-removal")
			read := testserver.ReadBlockAsk(t, handler, ask)
			switch {
			case row.answered && read.State != "answered":
				t.Fatalf("the answered ask whose block a person removed reads %s, want it answered still", read.State)
			case !row.answered && (read.State != "resolved" || read.Resolution == nil || read.Resolution.Kind != "retracted"):
				t.Fatalf("the open ask whose block a person removed reads %s %+v, want it retracted", read.State, read.Resolution)
			}
			// The question's edge comes back at the forms drain's next pass, within its 30 s
			// interval: the block index's write owes the ask, and that
			// drain indexes it. Giving the ask its edge inside the write that drops the block was
			// tried at c87a88d9 and taken out: it made the version write take the ask's owner lock
			// and its rows, which the store's lock order forbids (docs'
			// TestEveryDocsStoreWriterTakesTheStoreLockOrder and
			// TestAPersonsRemovalOfAnAnsweredAskTakesTheStoreLockOrder both failed on it).
			drainAskBlockChanges(t, database, documentService)
			requireOneBacklink(t, handler, database, base, "the block's removal", question.Key, "/ask/")
			if edges := askRefsTo(t, database, ask, question.Key); edges != 1 {
				t.Fatalf("after the block's removal the ask writes %d edges to %s, want its question's one; the stored edges are %s",
					edges, question.Key, apitest.EdgeRowsTo(t, database, question.Key))
			}

			if _, err := refs.RebuildAll(ctx, database.Pool, apitest.TestOrigins); err != nil {
				t.Fatalf("rebuild every source's references: %v", err)
			}
			requireOneBacklink(t, handler, database, base, "refs.RebuildAll after the block's removal", question.Key, "/ask/")
			drainAskBlockChanges(t, database, documentService)
			requireOneBacklink(t, handler, database, base, "the drain after refs.RebuildAll", question.Key, "/ask/")

			returned := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+issue.PrimaryArtifactID+"/edits", map[string]any{
				"ops": []map[string]string{{"op": "insert", "after": "end", "markdown": ":::ask{#q1}\nWhich way for " + question.Key +
					"?\n\n* Follow east: the way it points\n* Hold: wait here\n:::\n"}},
			}, "alice")
			if returned.Code != http.StatusOK {
				t.Fatalf("put the ask block back: status=%d body=%s", returned.Code, returned.Body.String())
			}
			apitest.SettleDocument(t, handler, issue.PrimaryArtifactID, issue.Key, "after-return")
			if back := testserver.ReadBlockAsk(t, handler, ask); !row.answered && back.State != "open" {
				t.Fatalf("the block's return did not bring the retracted ask back: state=%q", back.State)
			}
			drainAskBlockChanges(t, database, documentService)
			requireOneBacklink(t, handler, database, base, "the block's return", question.Key, "/spec#b-")
			if edges := askRefsTo(t, database, ask, question.Key); edges != 0 {
				t.Fatalf("after the block's return the ask writes %d edges to %s, want none: the document holds its question again",
					edges, question.Key)
			}
		})
	}
}
