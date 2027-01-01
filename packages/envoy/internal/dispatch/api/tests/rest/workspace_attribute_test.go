//go:build testhooks

package rest_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
)

// A plan that the build creating plan_task's workspace wrote is read by this build, which lists
// each task's workspace among its attributes, keeps it on a prose edit and refuses to put one into
// a plan that holds none; the release before this build's answers 409 DOC_NEWER_CONTENT, naming
// the schema version the stored version declares, the since of the newest element it holds.
// Each version is read off the manifest, so the test holds whatever version this build is.
//
//nolint:paralleltest // the writer swaps in the process-wide manifest of a later build.
func TestAVersionsBlocksCarryATasksWorkspace(t *testing.T) {
	const plain = ":::plan_task{#build}\nBuild the parser.\n:::\n\n:::plan_task{#review steps=\"reviewer\"}\nReview the parser.\n:::\n"
	placed := strings.Replace(strings.Replace(plain, "#build", `#build workspace="worktree"`, 1), "#review", `#review workspace="issue"`, 1)
	versions, declared := pmdoc.Element{Kind: pmdoc.AttributeElement, Block: "plan_task", Name: "workspace"}.Versions()
	if !declared {
		t.Fatal("the manifest declares no plan_task.workspace")
	}

	database := storetest.Open(t)
	apitest.SeedPeople(t, database, "alice")
	restoreWriter, err := pmdoc.UseManifestForTest(apitest.ManifestAsOf(t, versions.CreatableSince))
	if err != nil {
		t.Fatal(err)
	}
	testcleanup.Add(t, restoreWriter)
	writer, stopWriter := testserver.VersionBlocksProcess(t, database)
	issue := testserver.CreatePlainIssue(t, writer, "ACME")
	plan := testserver.CreateIssueDocument(t, writer, issue, "plan.md", placed)
	stopWriter()
	restoreWriter()

	reader, stopReader := testserver.VersionBlocksProcess(t, database)
	planVersions := "/api/v1/artifacts/" + plan.ID + "/versions/"
	want := map[string]string{"build": "worktree", "review": "issue"}
	apitest.RequireTaskAttribute(t, "the writer's version", apitest.ReadVersionBlocks(t, reader, planVersions+"1?blocks=true"), "workspace", pmdoc.BlockAttributeEnum, want)
	testserver.UploadIssueDocument(t, reader, issue, "plan.md", strings.Replace(placed, "Review the parser.", "Review the parser and its tests.", 1))
	apitest.RequireTaskAttribute(t, "this build's prose edit", apitest.ReadVersionBlocks(t, reader, planVersions+"2?blocks=true"), "workspace", pmdoc.BlockAttributeEnum, want)

	notes := testserver.CreateIssueDocument(t, reader, issue, "notes.md", plain)
	refused := apitest.IssueDocumentUpload(t, reader, issue, "notes.md", placed)
	apitest.ExpectRefusal(t, "this build introducing workspace", refused, http.StatusBadRequest, "INVALID_MARKDOWN")
	if version := apitest.DispatchRequest(t, reader, http.MethodGet, "/api/v1/artifacts/"+notes.ID+"/versions/2", nil, "alice"); version.Code != http.StatusNotFound {
		t.Fatalf("the refused write left a version: %d %s", version.Code, version.Body.String())
	}
	stopReader()

	restoreOlder, err := pmdoc.UseManifestForTest(apitest.ManifestAsOf(t, versions.Since-1))
	if err != nil {
		t.Fatal(err)
	}
	testcleanup.Add(t, restoreOlder)
	older, _ := testserver.VersionBlocksProcess(t, database)
	apitest.ExpectRefusal(t, "the release before", apitest.DispatchRequest(t, older, http.MethodGet, planVersions+"1?blocks=true", nil, "alice"),
		http.StatusConflict, "DOC_NEWER_CONTENT")
}
