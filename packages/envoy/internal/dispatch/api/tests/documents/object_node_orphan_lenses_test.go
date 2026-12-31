//go:build testhooks

package documents_test

import (
	"context"
	"fmt"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/issues"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/graphcensus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/graphstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/refs"
)

type lensedDocument struct {
	settle   testserver.SettleRig
	document model.Artifact
	address  string
	lo, lp   issues.LensInvokedForTest
	fo       issues.LensFindingForTest
}

func newLensedDocument(t *testing.T, name string) lensedDocument {
	t.Helper()
	settle := testserver.NewSettleRig(t)
	document := apitest.EmptyDocument(t, settle.Handler, settle.Issue.Key, name)
	made := lensedDocument{settle: settle, document: document, address: "dispatch://" + settle.Issue.Key + "/artifact/" + document.Slug}
	made.lo = settle.Invoke(t, "alice's trade-off analysis LO on the document", settle.AsAlice, map[string]any{
		"on": made.address, "kind": "trade-off", "findings": []string{"FO, the one finding of LO."},
	})
	made.fo = made.lo.Findings[0]
	made.lp = settle.Invoke(t, "the second agent's lens LP on FO", settle.AsSecond, map[string]any{
		"on": made.fo.Address, "kind": "trade-off", "visibility": graphstore.VisibilityAuthor,
	})
	return made
}

func (d lensedDocument) stood() []string {
	return []string{d.lo.Address, d.fo.Address, d.lp.Address}
}

func (d lensedDocument) readers() []testserver.LensReader {
	return []testserver.LensReader{{Login: "alice", As: d.settle.AsAlice, Lens: d.lo}, {Login: "the second agent", As: d.settle.AsSecond, Lens: d.lp}}
}

func (d lensedDocument) requireStaleBeforeTheSweep(t *testing.T) {
	t.Helper()
	testserver.RequireReadsAsALensNobodyWrote(t, func(read, status, login string) string {
		return fmt.Sprintf("before the orphan sweep of %s, %s answers %s to %s, want 404: the row %s LO recorded no longer stands at %s, so LO, FO and LP are stale",
			d.address, read, status, login, d.document.ID, d.address)
	}, d.readers()...)
}

func (d lensedDocument) requireRemovedBehindNoRow(t *testing.T, state string) {
	t.Helper()
	stands, err := graphcensus.ObjectRowStands(context.Background(), d.settle.Database.Pool, graphstore.KindArtifact, d.document.RefKey)
	if err != nil {
		t.Fatalf("read whether a row stands at %s: %v", d.address, err)
	}
	if held := testserver.StoredNodeOf(t, d.settle.Database, d.address).State; held != state || stands {
		t.Fatalf("the node of %s reads %s and a row stands there: %t; the test's premise is its node %s behind no row", d.address, held, stands, state)
	}
	for _, node := range d.stood() {
		if held := testserver.StoredNodeOf(t, d.settle.Database, node).State; held != graphstore.StateLive {
			t.Fatalf("%s reads %s before the sweep, want live: the test's premise is that the removal took nothing beneath the document gone", node, held)
		}
	}
}

func TestTheOrphanSweepTakesEveryLensOnItsDocumentGone(t *testing.T) {
	t.Parallel()
	removed := newLensedDocument(t, "Notes a release before removes.md")
	settle := removed.settle
	x := apitest.UploadDocument(t, settle.Handler, "/api/v1/issues/"+settle.Issue.Key, "x-notes.md", "# X\n\nThe one paragraph of X.\n").Artifact
	xAddress := "dispatch://" + settle.Issue.Key + "/artifact/" + x.Slug
	block := testserver.FirstBlockOf(t, settle.Handler, x.ID)
	blockNode, xb := x.RefKey+"#"+block, refs.BlockRef(xAddress, block)
	apitest.MovePartOf(t, settle.Database, settle.Issue.Key, refs.BlockNodeKind, blockNode, graphstore.KindArtifact, removed.document.RefKey, false)
	lk := settle.Invoke(t, "alice's trade-off analysis LK on X#b", settle.AsAlice, map[string]any{"on": xb, "kind": "trade-off"})
	if got := testserver.RecordedArtifactID(t, settle.Database, lk); got != x.ID {
		t.Errorf("the lens %s on %s records the row %s, want %s, the row of %s, which the block's address names: a lens that records no row is never stale, so its staying live below would hold nothing",
			lk.Address, xb, got, x.ID, xAddress)
	}

	apitest.RemoveAsTheReleaseBefore(t, settle.Database, removed.document)
	removed.requireRemovedBehindNoRow(t, graphstore.StateLive)
	removed.requireStaleBeforeTheSweep(t)
	ctx := context.Background()
	if err := graphcensus.StateOrphanedGone(ctx, settle.Database, removed.document.RefKey); err != nil {
		t.Fatalf("sweep the orphaned node of %s: %v", removed.address, err)
	}
	for _, node := range []struct{ address, want string }{
		{removed.address, graphstore.StateGone}, {removed.lo.Address, graphstore.StateLive},
		{removed.fo.Address, graphstore.StateLive}, {removed.lp.Address, graphstore.StateLive},
	} {
		if state := testserver.StoredNodeOf(t, settle.Database, node.address).State; state != node.want {
			t.Errorf("after StateOrphanedGone of %s and before StateStaleLensesGone, %s reads %s, want %s: StateOrphanedGone states the document's node gone and nothing beneath it",
				removed.address, node.address, state, node.want)
		}
	}
	apitest.StateStaleLensesGoneAsTheTick(t, settle.Database)
	for _, node := range append([]string{removed.address}, removed.stood()...) {
		if state := testserver.StoredNodeOf(t, settle.Database, node).State; state != graphstore.StateGone {
			t.Errorf("after the orphan sweep of %s, %s reads %s, want gone with the document it stood on", removed.address, node, state)
		}
	}
	testserver.RequireReadsAsALensNobodyWrote(t, func(read, status, login string) string {
		return fmt.Sprintf("after the orphan sweep of %s, %s answers %s to %s, want 404", removed.address, read, status, login)
	}, removed.readers()...)
	place, err := graphstore.CurrentOut(ctx, settle.Database.Pool, refs.BlockNodeKind, blockNode, []string{graphstore.TuplePartOf})
	if err != nil || len(place) != 1 || place[0].ToKind != graphstore.KindArtifact || place[0].ToID != removed.document.RefKey {
		t.Fatalf("X#b %s stands on %v (%v), want the node of %s alone: the test's premise is X#b moved under the removed document's node",
			xb, place, err, removed.address)
	}
	for _, node := range []string{xb, lk.Address} {
		if state := testserver.StoredNodeOf(t, settle.Database, node).State; state != graphstore.StateLive {
			t.Errorf("after the orphan sweep of %s, %s reads %s, want live: the block %s, moved under the removed document's node, and the lens %s on it belong to %s, whose row stands",
				removed.address, node, state, xb, lk.Address, xAddress)
		}
	}
}

func TestTheSweepTakesTheLensesOnADocumentAnotherBuildStatedGone(t *testing.T) {
	t.Parallel()
	removed := newLensedDocument(t, "Notes another build states gone.md")
	apitest.RemoveAsABuildStatingTheNodeGone(t, removed.settle.Database, removed.document)
	removed.requireRemovedBehindNoRow(t, graphstore.StateGone)
	removed.requireStaleBeforeTheSweep(t)
	if owed := apitest.SweepAsTheTick(t, removed.settle.Database); len(owed) != 0 {
		t.Errorf("the orphan sweep read %q as orphaned document nodes, want none: the node of %s reads gone, and the read answers no gone node",
			owed, removed.address)
	}
	for _, node := range removed.stood() {
		if state := testserver.StoredNodeOf(t, removed.settle.Database, node).State; state != graphstore.StateGone {
			t.Errorf("after the orphan sweep, %s reads %s, want gone: its document %s was stated gone with no row and no cascade", node, state, removed.address)
		}
	}
	testserver.RequireReadsAsALensNobodyWrote(t, func(read, status, login string) string {
		return fmt.Sprintf("after the orphan sweep, %s answers %s to %s, want 404", read, status, login)
	}, removed.readers()...)
}
