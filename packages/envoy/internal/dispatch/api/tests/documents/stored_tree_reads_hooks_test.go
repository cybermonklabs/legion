//go:build testhooks

package documents_test

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
)

//nolint:paralleltest // it moves the process's display parser version (pmdoc.SetDisplayTreeVersionForTest) and counts pmdoc.DisplayTreeBuilds, the whole process's count of display trees built.
func TestAReadOfATreeStoredAtAnotherVersionBuildsItsOwn(t *testing.T) {
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	commentBody := apitest.UnshownText("A body whose stored tree another **parser** version read.")
	key := apitest.CommentingIssue(t, handler, "OLDVR", commentBody)
	if _, held := storedBodyTreeOf(t, database, commentBody); !held {
		t.Fatalf("the write stored no display tree of %q", commentBody)
	}

	restore := pmdoc.SetDisplayTreeVersionForTest(pmdoc.DisplayTreeVersion + 1)
	defer restore()
	builds := pmdoc.DisplayTreeBuilds()
	response := apitest.TreesRequest(t, handler, "/api/v1/issues/"+key+"/comments", true)
	if built := pmdoc.DisplayTreeBuilds() - builds; built != 1 {
		t.Errorf("the comment list built %d display trees at a version the table does not hold, want 1", built)
	}
	testserver.AwaitBackgroundWrites(t, served)
	if _, held := storedBodyTreeOf(t, database, commentBody); !held {
		t.Errorf("the read at version %d stored no tree of its own", pmdoc.DisplayTreeVersionNow())
	}
	apitest.RequireAnsweredTree(t, response, "0.body_tree", commentBody)
}
