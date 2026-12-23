//go:build testhooks

package api

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// A tree stored at another display parser version is never served: the reading the stored bytes
// hold is not the reading this build makes, so the read builds its own and stores it beside the
// row it would not take (texttrees.Table.ReadKeys keys by pmdoc.DisplayTreeVersionNow).
//
//nolint:paralleltest // it moves the process's display parser version (pmdoc.SetDisplayTreeVersionForTest) and counts pmdoc.DisplayTreeBuilds, the whole process's count of display trees built.
func TestAReadOfATreeStoredAtAnotherVersionBuildsItsOwn(t *testing.T) {
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{})
	commentBody := unshownText("A body whose stored tree another **parser** version read.")
	key := commentingIssue(t, handler, "OLDVR", commentBody)
	if _, held := storedBodyTreeOf(t, database, commentBody); !held {
		t.Fatalf("the write stored no display tree of %q", commentBody)
	}

	restore := pmdoc.SetDisplayTreeVersionForTest(pmdoc.DisplayTreeVersion + 1)
	defer restore()
	builds := pmdoc.DisplayTreeBuilds()
	response := treesRequest(t, handler, "/api/v1/issues/"+key+"/comments", true)
	if built := pmdoc.DisplayTreeBuilds() - builds; built != 1 {
		t.Errorf("the comment list built %d display trees at a version the table does not hold, want 1", built)
	}
	awaitBackgroundWrites(t, served)
	if _, held := storedBodyTreeOf(t, database, commentBody); !held {
		t.Errorf("the read at version %d stored no tree of its own", pmdoc.DisplayTreeVersionNow())
	}
	requireAnsweredTree(t, response, "0.body_tree", commentBody)
}
