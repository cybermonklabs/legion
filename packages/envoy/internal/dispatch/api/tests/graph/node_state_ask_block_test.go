//go:build testhooks

package graph_test

import (
	"context"
	"fmt"
	"net/http"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/documents"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/issues"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/displaymodel"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/graphstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/refs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestTheStateRouteRefusesAnAskBlockAndWritesTheAsk(t *testing.T) {
	t.Parallel()
	apitest.OnEachNodeRoutes(t, theStateRouteRefusesAnAskBlockAndWritesTheAskOn)
}

func theStateRouteRefusesAnAskBlockAndWritesTheAskOn(t *testing.T, routes apitest.NodeRoutes) {
	t.Parallel()
	handler, database := testserver.BlockAskHandler(t)
	ctx := context.Background()
	const question = "Ship the cache this week?"
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "One question holds one state",
		"Context\n\n:::ask{#q1 urgency=\"med\" multiple=\"false\"}\n"+question+"\n\n- Ship: Now.\n- Hold: Later.\n:::\n")
	apitest.AwaitIndexedAskBlock(t, handler, issue.PrimaryArtifactID, "q1", question)
	askID := apitest.BlockAskID(t, handler, issue.Key, "q1")
	var blockNode string
	if err := database.Pool.QueryRow(ctx, `select ref_key || '#q1' from artifacts where id = $1::uuid`,
		issue.PrimaryArtifactID).Scan(&blockNode); err != nil {
		t.Fatalf("read the store id of the block q1: %v", err)
	}
	block := "dispatch://" + issue.Key + "/spec#b-q1"
	ask := "dispatch://" + issue.Key + "/ask/" + askID

	blockBefore := testserver.StoredStateOf(t, database, block)
	askBefore := testserver.StoredStateOf(t, database, ask)
	if askBefore.State == graphstore.StateProposed {
		t.Fatalf("the ask %s is proposed before any write, so a write of proposed on it would move nothing", ask)
	}

	for _, state := range []string{graphstore.StateProposed, graphstore.StateOvertaken, graphstore.StateLive} {
		apitest.RequireRefusedNaming(t, state+" on the ask block by its dispatch address", routes.WriteStateAs(t, handler, issue.Key, block, state, "alice"),
			http.StatusConflict, apicode.AskHoldsState.V1Name(), block, ask)
	}
	apitest.RequireRefusedNaming(t, "proposed on the ask block by its store address", routes.WriteStateAs(t, handler, issue.Key, blockNode, graphstore.StateProposed, "alice"),
		http.StatusConflict, apicode.AskHoldsState.V1Name(), ask)
	apitest.RequireRefusedNaming(t, "the settle of the ask block",
		routes.SettleAs(t, handler, issue.Key, block, "alice"),
		http.StatusConflict, apicode.AskHoldsState.V1Name(), block, ask)
	if after := testserver.StoredStateOf(t, database, block); after != blockBefore {
		t.Fatalf("the refused writes moved the block %s from %+v to %+v", block, blockBefore, after)
	}
	if after := testserver.StoredStateOf(t, database, ask); after != askBefore {
		t.Fatalf("the refused writes on the block moved the ask %s from %+v to %+v", ask, askBefore, after)
	}

	response := routes.WriteStateAs(t, handler, issue.Key, ask, graphstore.StateProposed, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("write proposed on the ask %s: status=%d body=%s", ask, response.Code, response.Body.String())
	}
	if written := apitest.DecodeBody[issues.NodeStateWrittenForTest](t, response); written.Node.State != graphstore.StateProposed ||
		written.Node.Kind != graphstore.KindAsk || written.Previous != askBefore.State {
		t.Fatalf("the write of proposed on the ask answers %+v, want the ask at proposed from %s", written, askBefore.State)
	}
	if after := testserver.StoredNodeOf(t, database, ask); after.State != graphstore.StateProposed {
		t.Fatalf("the ask's row holds %s after the write of proposed, want proposed", after.State)
	}
	if newest := newestStateTuple(t, database, graphstore.KindAsk, askID); newest.ToID != graphstore.StateProposed ||
		newest.Who.Kind != "user" || newest.Who.ID != "alice" {
		t.Fatalf("the ask's newest state tuple is %s written by %+v, want proposed written by alice", newest.ToID, newest.Who)
	}
	if after := testserver.StoredNodeOf(t, database, block); after.State != blockBefore.State {
		t.Fatalf("the write on the ask moved the block %s from %s to %s", block, blockBefore.State, after.State)
	}
}

func TestTheStateRouteRefusesACopiedAskBlockNamingItsSourceAsk(t *testing.T) {
	t.Parallel()
	apitest.OnEachNodeRoutes(t, theStateRouteRefusesACopiedAskBlockNamingItsSourceAskOn)
}

func theStateRouteRefusesACopiedAskBlockNamingItsSourceAskOn(t *testing.T, routes apitest.NodeRoutes) {
	t.Parallel()
	copied := uploadAskBlockCopy(t, "Copy of a question")
	testwait.Eventually(t, fmt.Sprintf("the copy's block %s to hold a current copied_from to ask %s", copied.blockNode, copied.askID), func() bool {
		ties := apitest.CurrentTies(t, copied.database, copied.blockNode, graphstore.TupleCopiedFrom)
		return len(ties) == 1 && ties[0].ToKind == graphstore.KindAsk && ties[0].ToID == copied.askID
	})
	if owned := apitest.CountRows(t, copied.database, `select count(*) from asks where block_artifact_id = $1::uuid`, copied.document.ID); owned != 0 {
		t.Fatalf("the copy opened %d asks of its own, want none", owned)
	}
	copied.requireStateRefused(t, routes, "the copied ask block")
}

func TestTheStateRouteRefusesAnUnclaimedCopyNamingTheAskItsOpeningLineNames(t *testing.T) {
	t.Parallel()
	apitest.OnEachNodeRoutes(t, theStateRouteRefusesAnUnclaimedCopyNamingTheAskItsOpeningLineNamesOn)
}

func theStateRouteRefusesAnUnclaimedCopyNamingTheAskItsOpeningLineNamesOn(t *testing.T, routes apitest.NodeRoutes) {
	t.Parallel()
	copied := uploadAskBlockCopy(t, "An unclaimed copy of a question")
	testserver.AwaitSettledVersionHolding(t, copied.handler, copied.database, copied.document.ID, `copied_from="`+copied.askID+`"`)
	if removed, err := copied.database.Pool.Exec(context.Background(), `delete from graph_tuples where from_kind = $1 and from_id = $2 and kind = $3`,
		refs.BlockNodeKind, copied.blockNode, graphstore.TupleCopiedFrom); err != nil || removed.RowsAffected() == 0 {
		t.Fatalf("take the copied_from tuples off the copy's block %s: %d rows, %v", copied.blockNode, removed.RowsAffected(), err)
	}
	if ties := apitest.CurrentTies(t, copied.database, copied.blockNode, graphstore.TupleCopiedFrom); len(ties) != 0 {
		t.Fatalf("the copy's block %s still holds the copied_from %+v, want none", copied.blockNode, ties)
	}
	if owned := apitest.CountRows(t, copied.database, `select count(*) from asks where block_artifact_id = $1::uuid`, copied.document.ID); owned != 0 {
		t.Fatalf("the copy opened %d asks of its own, want none", owned)
	}
	read := apitest.DispatchRequest(t, copied.handler, http.MethodGet, "/api/v1/references/questions?kind=artifact&id="+copied.document.ID, nil, "alice")
	if read.Code != http.StatusOK {
		t.Fatalf("read the copy's question map: status=%d body=%s", read.Code, read.Body.String())
	}
	if questions := apitest.DecodeBody[displaymodel.ReferenceQuestions](t, read).Questions; len(questions) != 1 || questions[0].BlockID != "q1" ||
		questions[0].Ask != copied.askID || questions[0].Reference != copied.ask {
		t.Fatalf("the copy's question map is %+v, want q1 naming the ask its opening line names, %s at %s", questions, copied.askID, copied.ask)
	}
	copied.requireStateRefused(t, routes, "the unclaimed copy's ask block")
}

type askBlockCopy struct {
	handler           http.Handler
	database          *store.Store
	issue, askID, ask string
	document          model.Artifact
	blockNode         string
}

func uploadAskBlockCopy(t *testing.T, title string) askBlockCopy {
	t.Helper()
	handler, database := testserver.BlockAskHandler(t)
	const question = "Ship the cache this week?"
	issue, askID := apitest.SeedBlockAsk(t, handler, title, "q1",
		":::ask{#q1 urgency=\"med\" multiple=\"false\"}\n"+question+"\n\n- Ship: Now.\n- Hold: Later.\n:::\n", question)
	record, _ := testserver.DocumentTexts(t, handler, issue.PrimaryArtifactID)
	uploaded := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/artifacts", map[string]any{
		"actor": apitest.SessionActor(), "name": "spec-record.md", "content": record,
	})
	if uploaded.Code != http.StatusCreated {
		t.Fatalf("upload the record copy: status=%d body=%s", uploaded.Code, uploaded.Body.String())
	}
	copied := apitest.DecodeBody[documents.ArtifactUploadResponseForTest](t, uploaded).Artifact
	return askBlockCopy{
		handler: handler, database: database,
		issue: issue.Key, askID: askID, ask: "dispatch://" + issue.Key + "/ask/" + askID,
		document: copied, blockNode: refs.BlockAddress(copied.RefKey, "q1"),
	}
}

func (c askBlockCopy) requireStateRefused(t *testing.T, routes apitest.NodeRoutes, name string) {
	t.Helper()
	block := refs.BlockRef("dispatch://"+c.issue+"/artifact/"+c.document.Slug, "q1")
	blockBefore := testserver.StoredStateOf(t, c.database, block)
	askBefore := testserver.StoredStateOf(t, c.database, c.ask)

	apitest.RequireRefusedNaming(t, "proposed on "+name, routes.WriteStateAs(t, c.handler, c.issue, block, graphstore.StateProposed, "alice"),
		http.StatusConflict, apicode.AskHoldsState.V1Name(), block, c.ask)
	apitest.RequireRefusedNaming(t, "the settle of "+name, routes.SettleAs(t, c.handler, c.issue, block, "alice"),
		http.StatusConflict, apicode.AskHoldsState.V1Name(), block, c.ask)
	if after := testserver.StoredStateOf(t, c.database, block); after != blockBefore {
		t.Fatalf("the refused write moved the copied block %s from %+v to %+v", block, blockBefore, after)
	}
	if after := testserver.StoredStateOf(t, c.database, c.ask); after != askBefore {
		t.Fatalf("the refused write moved the source ask %s from %+v to %+v", c.ask, askBefore, after)
	}
}
