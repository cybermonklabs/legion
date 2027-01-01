//go:build testhooks

package graph_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/graph/graphkit"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/graph"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/issues"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/graphstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/refs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest/lockstep"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestALensMovedOntoADocumentRecordsThatDocumentsRow(t *testing.T) {
	t.Parallel()
	rig := testserver.NewReasoningRig(t)
	a := apitest.EmptyDocument(t, rig.Handler, rig.Issue, "Notes A.md")
	c := apitest.EmptyDocument(t, rig.Handler, rig.Issue, "Notes C.md")
	aAddress := "dispatch://" + rig.Issue + "/artifact/" + a.Slug
	cAddress := "dispatch://" + rig.Issue + "/artifact/" + c.Slug
	lm := rig.Invoke(aAddress, "trade-off", "alice", nil)
	lx := rig.Invoke(aAddress, "trade-off", "alice", nil)
	onSpec := rig.Invoke(rig.Spec, "trade-off", "alice", map[string]any{"findings": []string{"F, the one finding of the spec's lens."}})
	f := onSpec.Findings[0]
	lf := rig.Invoke(f.Address, "trade-off", "alice", nil)

	for _, invoked := range []struct {
		lens      issues.LensInvokedForTest
		on, wants string
	}{{lm, aAddress, a.ID}, {lx, aAddress, a.ID}, {lf, f.Address, ""}} {
		if got := testserver.RecordedArtifactID(t, rig.Database, invoked.lens); got != apitest.RowWords(invoked.wants) {
			t.Errorf("the lens %s invoked on %s records the row %s, want %s", invoked.lens.Address, invoked.on, got, apitest.RowWords(invoked.wants))
		}
	}

	for _, moved := range []struct {
		lens            issues.LensInvokedForTest
		from, onto      string
		toKind, toID    string
		caused          bool
		wants, wantedOn string
	}{
		{lm, aAddress, cAddress, graphstore.KindArtifact, c.RefKey, false, c.ID, cAddress},
		{lx, aAddress, f.Address, graphstore.KindLensBlock, f.ID, false, "", f.Address},
		{lf, f.Address, cAddress, graphstore.KindArtifact, c.RefKey, true, c.ID, cAddress},
	} {
		apitest.MovePartOf(t, rig.Database, rig.Issue, graphstore.KindLens, moved.lens.ID, moved.toKind, moved.toID, moved.caused)
		if got := testserver.RecordedArtifactID(t, rig.Database, moved.lens); got != apitest.RowWords(moved.wants) {
			t.Errorf("the lens %s moved from %s onto %s records the row %s, want %s", moved.lens.Address, moved.from, moved.onto, got, apitest.RowWords(moved.wants))
		}
		state := testserver.StoredNodeOf(t, rig.Database, moved.lens.Address).State
		read, on := rig.LensesResponse(moved.lens.Address, "alice"), ""
		if read.Code == http.StatusOK {
			on = testserver.LensOn(apitest.DecodeBody[graph.NodeLensesForTest](t, read))
		}
		if state != graphstore.StateLive || on != moved.wantedOn {
			t.Errorf("the lens %s moved from %s onto %s reads %s, and GET /api/v1/lenses?on= it answers %d on %q, want live and 200 on %s",
				moved.lens.Address, moved.from, moved.onto, state, read.Code, on, moved.wantedOn)
		}
	}

	requireAfterRemoval := func(removed, parent, want string, lenses ...issues.LensInvokedForTest) {
		t.Helper()
		for _, lens := range lenses {
			if state := testserver.StoredNodeOf(t, rig.Database, lens.Address).State; state != want {
				t.Errorf("after the removal of %s, the lens %s on %s reads %s, want %s", removed, lens.Address, parent, state, want)
			}
			if want != graphstore.StateGone {
				read, on := rig.LensesResponse(lens.Address, "alice"), ""
				if read.Code == http.StatusOK {
					on = testserver.LensOn(apitest.DecodeBody[graph.NodeLensesForTest](t, read))
				}
				if read.Code != http.StatusOK || on != parent {
					t.Errorf("after the removal of %s, GET /api/v1/lenses?on=%s answers %d on %q, want 200 on %s", removed, lens.Address, read.Code, on, parent)
				}
				continue
			}
			testserver.RequireReadsAsALensNobodyWrote(t, func(read, status, login string) string {
				return fmt.Sprintf("after the removal of %s, %s's %s answers %s, want 404 NOT_FOUND as for a lens nobody wrote", removed, login, read, status)
			}, testserver.LensReader{Login: "alice", As: rig.As(), Lens: lens})
		}
	}
	apitest.RemovedDocument(t, rig.Handler, a.ID)
	requireAfterRemoval(aAddress, cAddress, graphstore.StateLive, lm, lf)
	requireAfterRemoval(aAddress, f.Address, graphstore.StateLive, lx)
	apitest.RemovedDocument(t, rig.Handler, c.ID)
	requireAfterRemoval(cAddress, cAddress, graphstore.StateGone, lm, lf)
	requireAfterRemoval(cAddress, f.Address, graphstore.StateLive, lx)
}

func TestALensOnABlockRecordsTheRowItsAddressNames(t *testing.T) {
	t.Parallel()
	rig := testserver.NewReasoningRig(t)
	x := apitest.UploadDocument(t, rig.Handler, "/api/v1/issues/"+rig.Issue, "x-notes.md", "# X\n\nThe one paragraph of X.\n").Artifact
	y := apitest.EmptyDocument(t, rig.Handler, rig.Issue, "Notes Y.md")
	xAddress := "dispatch://" + rig.Issue + "/artifact/" + x.Slug
	yAddress := "dispatch://" + rig.Issue + "/artifact/" + y.Slug
	block := testserver.FirstBlockOf(t, rig.Handler, x.ID)
	blockNode, blockAddress := x.RefKey+"#"+block, refs.BlockRef(xAddress, block)
	apitest.MovePartOf(t, rig.Database, rig.Issue, refs.BlockNodeKind, blockNode, graphstore.KindArtifact, y.RefKey, false)
	lk := rig.Invoke(blockAddress, "trade-off", "alice", nil)
	if got := testserver.RecordedArtifactID(t, rig.Database, lk); got != x.ID {
		t.Errorf("the lens %s on %s records the row %s, want %s, the row of the document the block's address names, and not of %s, the node the block stands under",
			lk.Address, blockAddress, got, x.ID, yAddress)
	}
	apitest.RemovedDocument(t, rig.Handler, y.ID)
	if state := testserver.StoredNodeOf(t, rig.Database, lk.Address).State; state != graphstore.StateLive {
		t.Errorf("after the removal of %s, the lens %s on %s reads %s, want live", yAddress, lk.Address, blockAddress, state)
	}
	if read := rig.LensesResponse(lk.Address, "alice"); read.Code != http.StatusOK {
		t.Errorf("after the removal of %s, GET /api/v1/lenses?on=%s answers %d %s, want 200 with its on naming %s", yAddress, lk.Address, read.Code, read.Body.String(), blockAddress)
	} else if on := testserver.LensOn(apitest.DecodeBody[graph.NodeLensesForTest](t, read)); on != blockAddress {
		t.Errorf("after the removal of %s, GET /api/v1/lenses?on=%s answers its on naming %s, want %s", yAddress, lk.Address, on, blockAddress)
	}
}

// as refuseGoneNode names a gone document, and the store holds no new lens node and no new part_of
func TestALensWriteThatWaitsBehindARemovalIsRefused(t *testing.T) {
	t.Parallel()
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{})
	ctx := context.Background()
	issue := apitest.CreateInteractionIssue(t, handler, "RSN", "Reasoned work", "An opening paragraph.\n").Key
	d := apitest.EmptyDocument(t, handler, issue, "Notes D.md")
	dAddress := "dispatch://" + issue + "/artifact/" + d.Slug
	placements := func() (lenses, partOfs int) {
		t.Helper()
		if err := database.Pool.QueryRow(ctx, `
			select (select count(*) from graph_nodes where kind = $1),
			       (select count(*) from graph_tuples where from_kind = $1 and kind = $2)
		`, graphstore.KindLens, graphstore.TuplePartOf).Scan(&lenses, &partOfs); err != nil {
			t.Fatalf("count the lens nodes and their part_of tuples: %v", err)
		}
		return lenses, partOfs
	}
	lensesBefore, partOfsBefore := placements()
	writeHandler, writePID := testserver.OneConnectionHandler(t, deps)
	owner := lockstep.HoldOwner(t, database, &lockstep.Hold{
		Name: "issue " + issue + "'s owner lock", Step: lockstep.StepOwner, Taken: true, Statement: lockstep.OwnerLockStatement,
	}, store.IssueOwner(issue))
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		answered <- apitest.DispatchRequest(t, writeHandler, http.MethodPost, "/api/v1/issues/"+issue+"/lenses",
			map[string]any{"on": dAddress, "kind": "trade-off"}, "alice")
	}()
	if early, answeredEarly := storetest.WaitForQueuedBehind(t, owner.Tx, writePID, answered); answeredEarly {
		t.Fatalf("the lens write on %s answered %d %s before the removal, want it waiting for the issue's owner lock", dAddress, early.Code, early.Body.String())
	}
	if err := apitest.DeleteArtifactRows(ctx, owner.Tx, d); err != nil {
		t.Fatalf("delete the row of %s as main's removal does: %v", d.RefKey, err)
	}
	if err := owner.Tx.Commit(ctx); err != nil {
		t.Fatalf("commit the removal of %s: %v", d.RefKey, err)
	}
	response := testwait.Receive(t, "the lens write on "+dAddress+" to answer after the removal", answered)
	want := graphkit.NodeGoneForTest(graphstore.KindArtifact, d.RefKey).(*apicode.Refused)
	refusal := apitest.DecodeBody[apitest.RefusalAnswer](t, response)
	if response.Code != want.Code.V1Status() || refusal.Code != want.Code.V1Name() || refusal.Error != want.Message {
		t.Errorf("the lens write on %s that waited behind its removal answers %d %s, want 409 NODE_GONE naming %s", dAddress, response.Code, response.Body.String(), d.RefKey)
	}
	if lenses, partOfs := placements(); lenses != lensesBefore || partOfs != partOfsBefore {
		t.Errorf("the refused lens write left %d lens node(s) and %d part_of tuple(s), want none", lenses-lensesBefore, partOfs-partOfsBefore)
	}
}
