//go:build testhooks

package delivery_test

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/asks"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/graphstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/refs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
)

func storedBlockNodes(t *testing.T, database *store.Store, refKey string) map[string]string {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select id, state from graph_nodes where kind = $1 and starts_with(id, $2)
	`, refs.BlockNodeKind, refKey+"#")
	if err != nil {
		t.Fatalf("read the block nodes of %s: %v", refKey, err)
	}
	nodes := map[string]string{}
	for rows.Next() {
		var address, state string
		if err := rows.Scan(&address, &state); err != nil {
			rows.Close()
			t.Fatalf("read a block node of %s: %v", refKey, err)
		}
		nodes[address] = state
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		t.Fatalf("read the block nodes of %s: %v", refKey, err)
	}
	return nodes
}

// on the request's own context, which carries the run (WithinGoingRun), and that settlement is
func TestACloseMadeForARunSettlesTheIssuesDocumentsForNoRun(t *testing.T) {
	t.Parallel()
	for _, route := range []struct {
		name, method string
		path         func(string) string
		body         map[string]any
		notes        bool
	}{
		{"PATCH", http.MethodPatch, func(key string) string { return "/api/v2/issues/" + key }, map[string]any{"status": "done"}, false},
		{"PUT state", http.MethodPut, apitest.IssueStatePath, map[string]any{"state": "done", "reason": "Closed for the run."}, true},
	} {
		t.Run(route.name, func(t *testing.T) {
			t.Parallel()
			handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{Settle: time.Hour, BrowserPeers: true})
			documentService := deps.Docs.(*docs.Service)
			ctx := context.Background()
			issue := apitest.CreateInteractionIssue(t, handler, "RCL", "A close made for a run", apitest.RunCloseSpec)
			spec := apitest.ReadDecisionDocument(t, database, issue.Key, "spec")
			apitest.SettleIssue(t, documentService, issue.Key)
			testserver.AwaitSettled(t, database, spec.Id)
			ask := apitest.RequireBlockAsk(t, handler, issue.Key, spec.Id, "deleted-decision")

			const reworded, appended = "Context, reworded in the browser", "Added in the browser."
			added, err := pmdoc.Parse(appended + "\n")
			if err != nil {
				t.Fatalf("parse the browser's paragraph: %v", err)
			}
			peer := apitest.ConnectBrowserPeer(t, documentService, spec.Id)
			testcleanup.Add(t, peer.Close)
			stored := apitest.StoredUpdateCount(t, database, spec.Id)
			peer.Edit(t, func(tree *pmdoc.Node) error {
				kept := slices.DeleteFunc(slices.Clone(tree.Children), func(child *pmdoc.Node) bool {
					return child.ID() == "deleted-decision"
				})
				if len(kept) == len(tree.Children) {
					return fmt.Errorf("the document holds no block %q to delete", "deleted-decision")
				}
				tree.Children = append(kept, added.Children...)
				return apitest.ReplaceFirstParagraph("Context", reworded)(tree)
			})
			peer.Barrier(t)
			apitest.AwaitStoredUpdates(t, database, spec.Id, stored+1)
			apitest.AwaitOwedSettlement(t, database, spec.Id)
			if before := testserver.ReadBlockAsk(t, handler, ask); before.State != "open" {
				t.Fatalf("the decision whose block the browser deleted reads %s before the close, want open: no settlement may have run yet", before.State)
			}

			run, err := api.ServerRecordGoingRequestForTest(testserver.DirectServer(deps), ctx, model.Actor{Kind: "user", ID: "alice"}, "", "Close the issue for me.")
			if err != nil {
				t.Fatalf("record alice's run: %v", err)
			}
			apitest.RunWindowAhead(t, database, run.ID)
			closed := apitest.RequestForRun(t, handler, route.method, route.path(issue.Key), route.body, "alice", run.ID)
			t.Logf("alice's close of %s under run %s: status=%d body=%s", issue.Key, run.ID, closed.Code, closed.Body.String())
			if closed.Code != http.StatusOK {
				t.Fatalf("close %s under run %s's header: status=%d body=%s", issue.Key, run.ID, closed.Code, closed.Body.String())
			}
			if status, _ := (testserver.RuleRig{Database: database}).Issue(t, issue.Key); status != "done" {
				t.Fatalf("the close under run %s left %s %s, want done", run.ID, issue.Key, status)
			}

			retracted := testserver.ReadBlockAsk(t, handler, ask)
			if resolution := retracted.Resolution; retracted.State != "resolved" || resolution == nil || resolution.Kind != "retracted" ||
				!resolution.Actor.SameAs(docs.SettlementActor) || !strings.HasPrefix(resolution.Reason, asks.SettlementRetractionReason) {
				t.Fatalf("the decision whose block the browser deleted reads %s with %+v after the close, want retracted by %+v: the close's settlement did not save the update",
					retracted.State, resolution, docs.SettlementActor)
			}
			if _, version := testserver.DocumentTexts(t, handler, spec.Id); !strings.Contains(version, reworded) || !strings.Contains(version, appended) ||
				strings.Contains(version, "#deleted-decision") {
				t.Fatalf("the spec's latest version reads:\n%s\nwant the browser's update saved", version)
			}
			ids := testserver.BlockIDsByText(t, handler, spec.Id)
			if ids[reworded] == "" || ids[appended] == "" {
				t.Fatalf("the spec's blocks by text are %v, want the reworded and the added paragraph", ids)
			}
			blocks := storedBlockNodes(t, database, spec.RefKey)
			t.Logf("the block nodes of %s after the close: %v", spec.RefKey, blocks)
			for _, moved := range []struct{ what, address, state string }{
				{"deleted ask block", spec.Address("deleted-decision"), graphstore.StateGone},
				{"reworded paragraph", spec.Address(ids[reworded]), graphstore.StateLive},
				{"added paragraph", spec.Address(ids[appended]), graphstore.StateLive},
			} {
				if state := blocks[moved.address]; state != moved.state {
					t.Fatalf("the node block/%s of the %s is %q after the close, want %s: the close's settlement did not index it", moved.address, moved.what, state, moved.state)
				}
			}

			if held := apitest.ChangedByRunCount(t, database, graphstore.KindAsk, ask, run.ID); held != 0 {
				t.Errorf("the node ask/%s, which the close's settlement retracted, holds %d changed_by_run tuples to run %s, want none: the settlement is made for no run",
					ask, held, run.ID)
			}
			if read := apitest.ChangedByRunOutOf(t, database, graphstore.KindAsk, ask); len(read) != 0 {
				t.Errorf("alice's ?from= of the node ask/%s, which the close's settlement retracted, lists the changed_by_run edges to %v, want none, to run %s or any other",
					ask, read, run.ID)
			}
			for _, address := range slices.Sorted(maps.Keys(blocks)) {
				if held := apitest.ChangedByRunCount(t, database, refs.BlockNodeKind, address, run.ID); held != 0 {
					t.Errorf("the node block/%s (%s), which the close's settlement indexed, holds %d changed_by_run tuples to run %s, want none: the settlement is made for no run",
						address, blocks[address], held, run.ID)
				}
				if read := apitest.ChangedByRunOutOf(t, database, refs.BlockNodeKind, address); len(read) != 0 {
					t.Errorf("alice's ?from= of the node block/%s (%s), which the close's settlement indexed, lists the changed_by_run edges to %v, want none, to run %s or any other",
						address, blocks[address], read, run.ID)
				}
			}

			if held := apitest.ChangedByRunCount(t, database, graphstore.KindIssue, issue.Key, run.ID); held != 1 {
				t.Errorf("the node issue/%s holds %d changed_by_run tuples to run %s after the close made for it, want the one the close's own write appends",
					issue.Key, held, run.ID)
			}
			if read, want := apitest.ChangedByRunOutOf(t, database, graphstore.KindIssue, issue.Key), []string{graphstore.KindInteraction + "/" + run.ID}; !slices.Equal(read, want) {
				t.Errorf("alice's ?from= of the node issue/%s lists the changed_by_run edges to %v, want %v, the close's own", issue.Key, read, want)
			}
			own := []string{graphstore.KindIssue + "/" + issue.Key}
			if route.notes {
				var note string
				if err := database.Pool.QueryRow(ctx, `select id::text from messages where issue_key = $1`, issue.Key).Scan(&note); err != nil {
					t.Fatalf("read the note of the close's reason: %v", err)
				}
				own = append(own, graphstore.KindMessage+"/"+note)
			}
			if into := apitest.ChangedByRunInto(t, database, run.ID); !slices.Equal(into, own) {
				t.Errorf("the nodes %v hold a changed_by_run tuple to run %s, want only %v, the close's own writes", into, run.ID, own)
			}
			readers := apitest.RunDocumentRig{Handler: handler, Database: database, Issue: issue.Key, Run: run.ID}
			want := make([]string, len(own))
			for index, node := range own {
				want[index] = graphstore.TupleChangedByRun + " " + node
			}
			if read := readers.IntoRun(t, "after the close"); !slices.Equal(read, want) {
				t.Errorf("alice's ?to= of run %s lists %v, want %v, the close's own writes alone", run.ID, read, want)
			}
		})
	}
}
