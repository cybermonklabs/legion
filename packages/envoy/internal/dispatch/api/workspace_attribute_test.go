package api

import (
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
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
	seedPeople(t, database, "alice")
	restoreWriter, err := pmdoc.UseManifestForTest(manifestAsOf(t, versions.CreatableSince))
	if err != nil {
		t.Fatal(err)
	}
	testcleanup.Add(t, restoreWriter)
	writer, stopWriter := versionBlocksProcess(t, database)
	issue := createPlainIssue(t, writer, "ACME")
	plan := createIssueDocument(t, writer, issue, "plan.md", placed)
	stopWriter()
	restoreWriter()

	reader, stopReader := versionBlocksProcess(t, database)
	planVersions := "/api/v1/artifacts/" + plan.ID + "/versions/"
	want := map[string]string{"build": "worktree", "review": "issue"}
	requireTaskAttribute(t, "the writer's version", readVersionBlocks(t, reader, planVersions+"1?blocks=true"), "workspace", pmdoc.BlockAttributeEnum, want)
	uploadIssueDocument(t, reader, issue, "plan.md", strings.Replace(placed, "Review the parser.", "Review the parser and its tests.", 1))
	requireTaskAttribute(t, "this build's prose edit", readVersionBlocks(t, reader, planVersions+"2?blocks=true"), "workspace", pmdoc.BlockAttributeEnum, want)

	notes := createIssueDocument(t, reader, issue, "notes.md", plain)
	refused := issueDocumentUpload(t, reader, issue, "notes.md", placed)
	expectRefusal(t, "this build introducing workspace", refused, http.StatusBadRequest, "INVALID_MARKDOWN",
		`this Dispatch build reads attribute "workspace" of typed block "plan_task" but cannot write it yet`)
	if version := dispatchRequest(t, reader, http.MethodGet, "/api/v1/artifacts/"+notes.ID+"/versions/2", nil, "alice"); version.Code != http.StatusNotFound {
		t.Fatalf("the refused write left a version: %d %s", version.Code, version.Body.String())
	}
	stopReader()

	restoreOlder, err := pmdoc.UseManifestForTest(manifestAsOf(t, versions.Since-1))
	if err != nil {
		t.Fatal(err)
	}
	testcleanup.Add(t, restoreOlder)
	older, _ := versionBlocksProcess(t, database)
	expectRefusal(t, "the release before", dispatchRequest(t, older, http.MethodGet, planVersions+"1?blocks=true", nil, "alice"),
		http.StatusConflict, "DOC_NEWER_CONTENT", fmt.Sprintf(`typed block "plan_task" does not declare attribute "workspace"; the version declares schema version %d`, versions.Since))
}
