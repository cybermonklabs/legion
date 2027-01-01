//go:build testhooks

package documents_test

import (
	"context"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/refs"
)

// If this test fails because it is brittle, delete it.
func TestAnApprovalRequestLeavesItsAskToTheWindowArm(t *testing.T) {
	t.Parallel()
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{Settle: time.Hour})
	issue := apitest.CreateInteractionIssue(t, handler, "APPRW", "Window the request's ask", "A spec")

	requested := apitest.SessionRequest(t, handler, http.MethodPost,
		"/api/v2/artifacts/"+issue.PrimaryArtifactID+"/approval-requests",
		map[string]any{"actor": apitest.SessionActor(), "summary": "Caps retries at three attempts."})
	if requested.Code != http.StatusCreated {
		t.Fatalf("request approval: status=%d body=%s", requested.Code, requested.Body.String())
	}
	opened := apitest.DecodeBody[struct {
		Ask *model.Ask `json:"ask"`
	}](t, requested)
	if opened.Ask == nil {
		t.Fatalf("the request opened no ask: %s", requested.Body.String())
	}
	askID := opened.Ask.ID

	approval := apitest.ReadApproval(t, handler, issue.PrimaryArtifactID)
	if approval.Approval == nil || approval.Approval.State != "awaiting" ||
		approval.Approval.AskID == nil || *approval.Approval.AskID != askID {
		t.Fatalf("the document's approval = %#v, want awaiting ask %s", approval.Approval, askID)
	}

	ctx := context.Background()
	ownerKey := refs.ItemAsk.WindowOwnerKey(askID)
	if windows := apitest.ItemWindowIDs(t, database, refs.ItemAsk, askID); len(windows) != 0 {
		t.Fatalf("the request left the windows %v of ask %s, want none: the window arm writes an item's windows",
			windows, askID)
	}
	owed, err := refs.ItemsOwedWindows(ctx, database.Pool, refs.ItemAsk, "", 50)
	if err != nil {
		t.Fatalf("list the asks owed their windows: %v", err)
	}
	if !slices.Contains(owed, askID) {
		t.Fatalf("the window arm is not owed ask %s, which the request has just written and nobody has windowed: %v",
			askID, owed)
	}

	parts := apitest.AskPartBlockIDs(t, database, askID)
	if len(parts) == 0 {
		t.Fatalf("the ask %s the request opened holds no indexed part", askID)
	}

	if _, err := deps.Docs.(*docs.Service).ReconcileBlockIndex(ctx, docs.BlockIndexCursors{}, nil); err != nil {
		t.Fatalf("one pass of the block-index reconciliation: %v", err)
	}
	if owed, err := refs.ItemsOwedWindows(ctx, database.Pool, refs.ItemAsk, "", 50); err != nil {
		t.Fatalf("list the asks owed their windows: %v", err)
	} else if slices.Contains(owed, askID) {
		t.Fatalf("the window arm is still owed ask %s after one pass of the reconciliation: %v", askID, owed)
	}
	apitest.ProcessAllPending(t, database, &apitest.FakeEmbedder{})

	var windows, current int
	if err := database.Pool.QueryRow(ctx, `
		select count(*), count(*) filter (where embedding is not null and embedded_hash = content_hash)
		from embeddings where kind = $1 and split_part(id, '#', 1) = $2
	`, refs.ItemAsk.WindowKind(), ownerKey).Scan(&windows, &current); err != nil {
		t.Fatalf("read the windows of ask %s: %v", askID, err)
	}
	if windows == 0 || current != windows {
		t.Fatalf("ask %s holds %d windows, %d of them carrying a vector of their current text; want every one of at least one",
			askID, windows, current)
	}

	states, err := refs.BlockEmbeddingStates(ctx, database.Pool, refs.ItemAsk.WindowKind(), ownerKey)
	if err != nil {
		t.Fatalf("read where meaning search stands on the parts of ask %s: %v", askID, err)
	}
	for _, part := range parts {
		if states[part] != model.BlockEmbedded {
			t.Fatalf("part %s of ask %s is %q, want %q", part, askID, states[part], model.BlockEmbedded)
		}
	}
}
