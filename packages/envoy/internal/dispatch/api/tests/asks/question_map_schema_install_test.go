//go:build testhooks

package asks_test

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc/pmdoctest"
)

// A question map's ETag names the block schema the map was drawn under, so a poll with a tag from
// before an install answers the map again, not 304.
//
//nolint:paralleltest // it swaps pmdoc's block schema for the whole process and sets an environment variable to claim it (pmdoctest.UseBlockSchema, t.Setenv).
func TestAQuestionMapTagFromBeforeAnInstallIsNotAnswered304(t *testing.T) {
	pmdoctest.UseBlockSchema(t, pmdoctest.CalloutKindCreatableSince(t, pmdoc.BuiltSchemaVersion()+1))
	srv := testserver.NewConditionalQuestionMapServer(t, testserver.TestServerOptions{BuildCommit: "build-v1"})
	issue := testserver.QmCreateIssue(t, srv.Handler, srv.Database, "QMS", "A question map across an install", "# Spec\n\n"+apitest.QuestionBlockText("q1", "First question?"))
	apitest.AwaitIndexedAskBlock(t, srv.Handler, issue.PrimaryArtifactID, "q1", "First question?")
	ask := apitest.BlockAskID(t, srv.Handler, issue.Key, "q1")
	tag, _ := requireFreshTag(t, srv, "alice", "ask", ask, "the question map before the install")
	if res, _ := srv.Poll(t, "alice", "ask", ask, tag); res.Code != http.StatusNotModified {
		t.Fatalf("the question map polled again before the install: status=%d body=%s, want 304", res.Code, res.Body.String())
	}
	if err := pmdoc.Install(pmdoctest.CalloutKindCreatableSince(t, 1)); err != nil {
		t.Fatalf("install the schema that makes a callout's kind creatable: %v", err)
	}
	if res, _ := srv.Poll(t, "alice", "ask", ask, tag); res.Code != http.StatusOK {
		t.Errorf("the question map polled with its tag from before the install answered %d, want 200", res.Code)
	}
}

// A question map that an install overtakes while it is read carries no ETag, because no tag can
// say which of the two schemas drew it. The next read carries one.
//
//nolint:paralleltest // it swaps pmdoc's block schema for the whole process and sets an environment variable to claim it (pmdoctest.UseBlockSchema, t.Setenv).
func TestAQuestionMapReadAcrossAnInstallCarriesNoTag(t *testing.T) {
	pmdoctest.UseBlockSchema(t, pmdoctest.CalloutKindCreatableSince(t, pmdoc.BuiltSchemaVersion()+1))
	harness := newQuestionMapSnapshotHarness(t)
	srv := harness.srv
	issue := testserver.QmCreateIssue(t, srv.Handler, srv.Database, "QMR", "A question map read across an install", "# Spec\n\n"+apitest.QuestionBlockText("q1", "First question?"))
	apitest.AwaitIndexedAskBlock(t, srv.Handler, issue.PrimaryArtifactID, "q1", "First question?")
	message := seedMapMessage(t, srv.Database, issue.Key)
	want := qmIssueMap(issue.PrimaryArtifactID, issue.Key, "q1", apitest.BlockAskID(t, srv.Handler, issue.Key, "q1"))
	overtaken := harness.pause(t, &harness.hooks.AfterScope, func() *httptest.ResponseRecorder {
		res, _ := srv.Poll(t, "alice", "message", message)
		return res
	}, func() {
		if err := pmdoc.Install(pmdoctest.CalloutKindCreatableSince(t, 1)); err != nil {
			t.Errorf("install the schema that makes a callout's kind creatable: %v", err)
		}
	})
	if overtaken.Code != http.StatusOK {
		t.Fatalf("the question map read across an install answered %d %s, want 200", overtaken.Code, overtaken.Body.String())
	}
	requireQuestionMap(t, apitest.DecodeBody[questionMapAnswer](t, overtaken), want, "the map read across an install")
	if tag := overtaken.Header().Get("ETag"); tag != "" {
		t.Errorf("the question map read across an install carries the tag %q, want none", tag)
	}
	tag, _ := requireFreshTag(t, srv, "alice", "message", message, "the question map after the install")
	if res, _ := srv.Poll(t, "alice", "message", message, tag); res.Code != http.StatusNotModified {
		t.Errorf("the question map polled again after the install answered %d, want 304", res.Code)
	}
}
