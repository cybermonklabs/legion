//go:build testhooks

package documents_test

import (
	"context"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/graphstore"
)

func newRunDocumentRig(t *testing.T, project string) apitest.RunDocumentRig {
	t.Helper()
	handler, database, deps, _ := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	issue := testserver.CreateTestIssue(t, handler, project, "The issue a run makes a document on")
	run, err := api.ServerRecordGoingRequestForTest(testserver.DirectServer(deps), context.Background(), apitest.RunDocumentAuthor, "", "Make a notes document on the issue.")
	if err != nil {
		t.Fatalf("record alice's run: %v", err)
	}
	return apitest.RunDocumentRig{Handler: handler, Database: database, Issue: issue, Run: run.ID}
}

func TestARunListsAndCountsNoDocumentItMadeOnceThatDocumentIsRemoved(t *testing.T) {
	t.Parallel()
	rig := newRunDocumentRig(t, "GONE")
	document := rig.MadeForRun(t)

	apitest.RemovedDocument(t, rig.Handler, document.ID)
	if listed := rig.IntoRun(t, "after the removal"); len(listed) != 0 {
		t.Errorf("after the removal alice's ?to= of her run lists %v, want nothing: the document is gone", listed)
	}
	if state, changed := rig.StoredNode(t, "after the removal", document.RefKey); state != graphstore.StateGone || len(changed) != 0 {
		t.Errorf("after the removal the node of %s is %s and states the changed_by_run %+v, want it gone and stating none",
			document.RefKey, state, changed)
	}
	apitest.RequireTheCensusAgreesOver(t, rig.Database, "after the removal", graphstore.KindInteraction)

	again := apitest.EmptyDocument(t, rig.Handler, rig.Issue, "notes.md")
	if again.RefKey != document.RefKey || again.ID == document.ID {
		t.Fatalf("the document made again is %s at %s, want a new document at the removed one's %s, so it is the same node",
			again.ID, again.RefKey, document.RefKey)
	}
	if listed := rig.IntoRun(t, "after the title was made again"); len(listed) != 0 {
		t.Errorf("after the title was made again alice's ?to= of her run lists %v, want nothing: the run made only the removed document",
			listed)
	}
	if listed := rig.OutOfDocument(t, "after the title was made again", again.ID); len(listed) != 0 {
		t.Errorf("after the title was made again alice's ?from= of the new document lists the run %v, want none", listed)
	}
	if state, changed := rig.StoredNode(t, "after the title was made again", again.RefKey); state != graphstore.StateLive || len(changed) != 0 {
		t.Errorf("after the title was made again the node of %s is %s and states the changed_by_run %+v, want it live and stating none",
			again.RefKey, state, changed)
	}
	apitest.RequireTheCensusAgreesOver(t, rig.Database, "after the title was made again", graphstore.KindInteraction)
}

func TestARunListsAndCountsNoDocumentItMadeOnceThatDocumentIsRetired(t *testing.T) {
	t.Parallel()
	rig := newRunDocumentRig(t, "RETIRED")
	document := rig.MadeForRun(t)

	apitest.RetireTestDocument(t, rig.Database, document.ID)
	state, changed := rig.StoredNode(t, "after the retirement", document.RefKey)
	t.Logf("after the retirement the node of %s is %s and states the changed_by_run %+v", document.RefKey, state, changed)
	if state != graphstore.StateGone {
		t.Fatalf("after the retirement the node of %s is %s, want gone", document.RefKey, state)
	}
	if listed := rig.IntoRun(t, "after the retirement"); len(listed) != 0 {
		t.Errorf("after the retirement alice's ?to= of her run lists %v, want nothing: the document's node is gone", listed)
	}
	if listed := rig.OutOfDocument(t, "after the retirement", document.ID); len(listed) != 0 {
		t.Errorf("after the retirement alice's ?from= of the document lists the run %v, want none: its node is gone", listed)
	}
}
