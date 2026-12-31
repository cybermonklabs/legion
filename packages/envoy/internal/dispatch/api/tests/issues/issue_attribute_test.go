//go:build testhooks

package issues_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc/pmdoctest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc/schemanodes"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
)

//nolint:paralleltest // each process installs its build's process-wide manifest.
func TestAVersionsBlocksCarryTheIssueOfATaskBlock(t *testing.T) {
	versions := taskAttributeVersions(t, "issue")
	database := storetest.Open(t)
	apitest.SeedPeople(t, database, "alice")
	restoreWriter, err := pmdoc.UseManifestForTest(apitest.ManifestAsOf(t, versions.CreatableSince))
	if err != nil {
		t.Fatal(err)
	}
	testcleanup.Add(t, restoreWriter)
	writer, stopWriter := testserver.VersionBlocksProcess(t, database)
	issue := testserver.CreatePlainIssue(t, writer, "ACME")
	if issue != "ACME-1" {
		t.Fatalf("issue = %s", issue)
	}
	child := apitest.DispatchRequest(t, writer, http.MethodPost, "/api/v1/issues", map[string]string{"project": "ACME", "title": "Build the parser"}, "alice")
	if child.Code != http.StatusCreated {
		t.Fatalf("create child: %d %s", child.Code, child.Body.String())
	}
	plan := testserver.CreateIssueDocument(t, writer, issue, "plan.md", apitest.QualifiedIssuePlan)
	stopWriter()
	restoreWriter()

	restoreReader, err := pmdoc.UseManifestForTest(apitest.ManifestAsOf(t, versions.Since))
	if err != nil {
		t.Fatal(err)
	}
	testcleanup.Add(t, restoreReader)
	reader, stopReader := testserver.VersionBlocksProcess(t, database)
	read := apitest.DispatchRequest(t, reader, http.MethodGet, "/api/v1/artifacts/"+plan.ID+"/versions/1?blocks=true", nil, "alice")
	if read.Code != http.StatusOK {
		t.Fatalf("reader: %d %s", read.Code, read.Body.String())
	}
	first := apitest.DecodeBody[apitest.VersionBlocksAnswer](t, read)
	apitest.RequireTaskAttribute(t, "reader's issue", first, "issue", pmdoc.BlockAttributeIssue, map[string]string{"child": "dispatch://ACME-2"})
	apitest.RequireTaskAttribute(t, "reader's retained steps", first, "steps", pmdoc.BlockAttributeString, map[string]string{"child": "implementer"})
	testserver.UploadIssueDocument(t, reader, issue, "plan.md", strings.Replace(apitest.QualifiedIssuePlan, "Build the parser.", "Build and test the parser.", 1))
	second := apitest.ReadVersionBlocks(t, reader, "/api/v1/artifacts/"+plan.ID+"/versions/2?blocks=true")
	apitest.RequireTaskAttribute(t, "edited issue", second, "issue", pmdoc.BlockAttributeIssue, map[string]string{"child": "dispatch://ACME-2"})
	plain := testserver.CreateIssueDocument(t, reader, issue, "notes.md", ":::plan_task{#child}\nBuild.\n:::\n")
	artifacts := "/api/v1/issues/" + issue + "/artifacts"
	refused := apitest.DispatchRequest(t, reader, http.MethodPost, artifacts, map[string]any{"name": "notes.md", "content": apitest.QualifiedIssuePlan, "precondition": apitest.UploadBaseNamed(t, reader, artifacts, "notes.md")}, "alice")
	apitest.ExpectRefusal(t, "reader introducing issue", refused, http.StatusBadRequest, "INVALID_MARKDOWN", `this Dispatch build reads attribute "issue" of typed block "plan_task" but cannot write it yet`)
	if version := apitest.DispatchRequest(t, reader, http.MethodGet, "/api/v1/artifacts/"+plain.ID+"/versions/2", nil, "alice"); version.Code != http.StatusNotFound {
		t.Fatalf("refused write left a version: %d %s", version.Code, version.Body.String())
	}
	stopReader()
	restoreReader()

	restoreOlder, err := pmdoc.UseManifestForTest(apitest.ManifestAsOf(t, versions.Since-1))
	if err != nil {
		t.Fatal(err)
	}
	testcleanup.Add(t, restoreOlder)
	older, _ := testserver.VersionBlocksProcess(t, database)
	newer := apitest.DispatchRequest(t, older, http.MethodGet, "/api/v1/artifacts/"+plan.ID+"/versions/1?blocks=true", nil, "alice")
	apitest.ExpectRefusal(t, "older reader", newer, http.StatusConflict, "DOC_NEWER_CONTENT",
		fmt.Sprintf(`typed block "plan_task" does not declare attribute "issue"; the version declares schema version %d, and this build reads schema version %d and below`, versions.Since, versions.Since-1))
	apitest.RequireCommittedFixture(t, apitest.VersionBlocksFixtures, "plan-with-issue.json", read.Body.Bytes(), apitest.SameVersionRead)
	apitest.RequireCommittedFixture(t, apitest.VersionBlocksFixtures, "older-build-issue-newer-content.json", newer.Body.Bytes(), func(fixture, answer []byte) bool {
		var a, b any
		return json.Unmarshal(fixture, &a) == nil && json.Unmarshal(answer, &b) == nil && reflect.DeepEqual(a, b)
	})
}

//nolint:paralleltest // the writer swaps in the process-wide manifest of a future build.
func TestAVersionsBlocksCarryATasksPullRequest(t *testing.T) {
	const value = "acme/widgets#41"
	const plain = ":::plan_task{#task}\nUpdate the dependency.\n:::\n"
	withPullRequest := strings.Replace(plain, "#task", `#task pull_request="`+value+`"`, 1)
	attribute := taskAttributeVersions(t, "pull_request")

	database := storetest.Open(t)
	apitest.SeedPeople(t, database, "alice")
	restore, err := pmdoc.UseManifestForTest(apitest.ManifestAsOf(t, attribute.CreatableSince))
	if err != nil {
		t.Fatal(err)
	}
	testcleanup.Add(t, restore)
	writer, stopWriter := testserver.VersionBlocksProcess(t, database)
	issue := testserver.CreatePlainIssue(t, writer, "ACME")
	plan := testserver.CreateIssueDocument(t, writer, issue, "plan.md", withPullRequest)
	stopWriter()
	restore()

	reader, stopReader := testserver.VersionBlocksProcess(t, database)
	versions := "/api/v1/artifacts/" + plan.ID + "/versions/"
	want := map[string]string{"task": value}
	apitest.RequireTaskAttribute(t, "writer's version", apitest.ReadVersionBlocks(t, reader, versions+"1?blocks=true"), "pull_request", pmdoc.BlockAttributeString, want)

	testserver.UploadIssueDocument(t, reader, issue, "plan.md", strings.Replace(withPullRequest, "Update the dependency.", "Review the update.", 1))
	apitest.RequireTaskAttribute(t, "reader's prose edit", apitest.ReadVersionBlocks(t, reader, versions+"2?blocks=true"), "pull_request", pmdoc.BlockAttributeString, want)

	notes := testserver.CreateIssueDocument(t, reader, issue, "notes.md", plain)
	refused := apitest.IssueDocumentUpload(t, reader, issue, "notes.md", withPullRequest)
	apitest.ExpectRefusal(t, "reader introducing pull_request", refused, http.StatusBadRequest, "INVALID_MARKDOWN", `this Dispatch build reads attribute "pull_request" of typed block "plan_task" but cannot write it yet`)
	if version := apitest.DispatchRequest(t, reader, http.MethodGet, "/api/v1/artifacts/"+notes.ID+"/versions/2", nil, "alice"); version.Code != http.StatusNotFound {
		t.Fatalf("refused write left a version: %d %s", version.Code, version.Body.String())
	}

	stopReader()
	restoreOlder, err := pmdoc.UseManifestForTest(apitest.ManifestAsOf(t, attribute.Since-1))
	if err != nil {
		t.Fatal(err)
	}
	testcleanup.Add(t, restoreOlder)
	older, _ := testserver.VersionBlocksProcess(t, database)
	apitest.ExpectRefusal(t, "earlier reader", apitest.DispatchRequest(t, older, http.MethodGet, versions+"1?blocks=true", nil, "alice"),
		http.StatusConflict, "DOC_NEWER_CONTENT",
		fmt.Sprintf(`typed block "plan_task" does not declare attribute "pull_request"; the version declares schema version %d, and this build reads schema version %d and below`, attribute.Since, attribute.Since-1))
	apitest.RequireTaskAttribute(t, "earlier reader's existing plan", apitest.ReadVersionBlocks(t, older, "/api/v1/artifacts/"+notes.ID+"/versions/1?blocks=true"),
		"pull_request", pmdoc.BlockAttributeString, map[string]string{"task": ""})
}

//nolint:paralleltest // the writer swaps in the process-wide manifest of a future build.
func TestAVersionsBlocksCarryATasksAttestationTargets(t *testing.T) {
	const task = ":::plan_task{#build}\nBuild the parser.\n:::\n"
	const plain = task + "\n:::requirement{#goal}\nParse the file.\n:::\n\n:::plan_task{#verify steps=\"reviewer\"}\nReview the parser.\n:::\n"
	withTarget := func(ref string) string {
		return strings.Replace(plain, `#verify steps="reviewer"`, `#verify steps="reviewer" attests="`+ref+`"`, 1)
	}
	attribute := taskAttributeVersions(t, "attests")

	database := storetest.Open(t)
	apitest.SeedPeople(t, database, "alice")
	restore, err := pmdoc.UseManifestForTest(apitest.ManifestAsOf(t, attribute.CreatableSince))
	if err != nil {
		t.Fatal(err)
	}
	testcleanup.Add(t, restore)
	writer, stopWriter := testserver.VersionBlocksProcess(t, database)
	issue := testserver.CreatePlainIssue(t, writer, "ACME")
	other := testserver.CreateIssueDocument(t, writer, issue, "other.md", task)
	planRef := "dispatch://" + issue + "/artifact/plan-md"
	theirTask := "dispatch://" + issue + "/artifact/" + other.Slug + "#b-build"
	apitest.ExpectRefusal(t, "attests naming a task in another document", apitest.IssueDocumentUpload(t, writer, issue, "plan.md", withTarget(theirTask)),
		http.StatusBadRequest, "INVALID_MARKDOWN", `"attests"`, theirTask, "its own document")
	wrongKind := planRef + "#b-goal"
	apitest.ExpectRefusal(t, "attests naming a requirement", apitest.IssueDocumentUpload(t, writer, issue, "plan.md", withTarget(wrongKind)),
		http.StatusBadRequest, "INVALID_MARKDOWN", `"attests"`, wrongKind, "plan_task")
	localTask := planRef + "#b-build"
	plan := testserver.CreateIssueDocument(t, writer, issue, "plan.md", withTarget(localTask))
	stopWriter()
	restore()

	// The reader is the build just before attests becomes creatable: it reads attests but cannot
	// write it.
	restoreReader, err := pmdoc.UseManifestForTest(apitest.ManifestAsOf(t, attribute.CreatableSince-1))
	if err != nil {
		t.Fatal(err)
	}
	testcleanup.Add(t, restoreReader)
	reader, stopReader := testserver.VersionBlocksProcess(t, database)
	versions := "/api/v1/artifacts/" + plan.ID + "/versions/"
	want := map[string]string{"build": "", "verify": localTask}
	apitest.RequireTaskAttribute(t, "writer's version", apitest.ReadVersionBlocks(t, reader, versions+"1?blocks=true"), "attests", pmdoc.BlockAttributeBlockList, want)
	testserver.UploadIssueDocument(t, reader, issue, "plan.md", strings.Replace(withTarget(localTask), "Review the parser.", "Review the parser and the tests.", 1))
	apitest.RequireTaskAttribute(t, "reader's prose edit", apitest.ReadVersionBlocks(t, reader, versions+"2?blocks=true"), "attests", pmdoc.BlockAttributeBlockList, want)

	notes := testserver.CreateIssueDocument(t, reader, issue, "notes.md", plain)
	notesVersions := "/api/v1/artifacts/" + notes.ID + "/versions/"
	apitest.RequireTaskAttribute(t, "plain plan", apitest.ReadVersionBlocks(t, reader, notesVersions+"1?blocks=true"), "attests", pmdoc.BlockAttributeBlockList,
		map[string]string{"build": "", "verify": ""})
	refused := apitest.IssueDocumentUpload(t, reader, issue, "notes.md", withTarget("dispatch://"+issue+"/artifact/"+notes.Slug+"#b-build"))
	apitest.ExpectRefusal(t, "reader introducing attests", refused, http.StatusBadRequest, "INVALID_MARKDOWN", `this Dispatch build reads attribute "attests" of typed block "plan_task" but cannot write it yet`)
	if version := apitest.DispatchRequest(t, reader, http.MethodGet, notesVersions+"2", nil, "alice"); version.Code != http.StatusNotFound {
		t.Fatalf("refused write left a version: %d %s", version.Code, version.Body.String())
	}

	stopReader()
	restoreReader()
	restoreOlder, err := pmdoc.UseManifestForTest(apitest.ManifestAsOf(t, attribute.Since-1))
	if err != nil {
		t.Fatal(err)
	}
	testcleanup.Add(t, restoreOlder)
	older, _ := testserver.VersionBlocksProcess(t, database)
	apitest.ExpectRefusal(t, "earlier reader", apitest.DispatchRequest(t, older, http.MethodGet, versions+"1?blocks=true", nil, "alice"),
		http.StatusConflict, "DOC_NEWER_CONTENT",
		fmt.Sprintf(`typed block "plan_task" does not declare attribute "attests"; the version declares schema version %d, and this build reads schema version %d and below`, attribute.Since, attribute.Since-1))
	apitest.RequireTaskAttribute(t, "earlier reader's existing plan", apitest.ReadVersionBlocks(t, older, notesVersions+"1?blocks=true"),
		"attests", pmdoc.BlockAttributeBlockList, map[string]string{"build": "", "verify": ""})
}

//nolint:paralleltest // it installs the schema read from a real store.
func TestAnUnrelatedSchemaRaiseKeepsIssueStaged(t *testing.T) {
	database := storetest.Open(t)
	apitest.SeedPeople(t, database, "alice")
	restore, err := pmdoc.UseManifestForTest(pmdoc.SchemaJSON())
	if err != nil {
		t.Fatal(err)
	}
	testcleanup.Add(t, restore)
	ctx := context.Background()
	raisedVersion := pmdoc.BuiltSchemaVersion() + 1
	deferredVersion := raisedVersion + 1
	created := map[pmdoc.Element]pmdoc.BlockElementVersions{}
	for _, element := range []pmdoc.Element{
		{Kind: pmdoc.AttributeElement, Block: "check", Name: "ci_repo"},
		{Kind: pmdoc.AttributeElement, Block: "check", Name: "branches"},
		{Kind: pmdoc.AttributeElement, Block: "plan_task", Name: "size"},
	} {
		versions, declared := element.Versions()
		if !declared || versions.CreatableSince > pmdoc.BuiltSchemaVersion() {
			t.Fatalf("%s is not created by this build: %+v, %t", element, versions, declared)
		}
		created[element] = versions
	}
	if _, err := database.Pool.Exec(ctx, fmt.Sprintf(`
update graph_nodes set attributes = jsonb_set(attributes, '{version}', '%[1]d') where kind = 'supertag' and attributes->>'block_type' = 'true';
update graph_nodes set attributes = jsonb_set(attributes, '{creatable_since}', '%[2]d') where (kind, id) in (('attribute', 'plan_task/issue'), ('supertag', 'plan_role'));
insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, legacy_source_seq, asserted)
select kind, id, 'version', 'value', '%[1]d', now(), '{"kind":"system","id":"unrelated-schema-test"}'::jsonb, 0, null, true
from graph_nodes where kind = 'supertag' and attributes->>'block_type' = 'true';
insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, legacy_source_seq, asserted)
select kind, id, 'creatable_since', 'value', '%[2]d', now(), '{"kind":"system","id":"unrelated-schema-test"}'::jsonb, 0, null, true
from graph_nodes where (kind, id) in (('attribute', 'plan_task/issue'), ('supertag', 'plan_role'));
`, raisedVersion, deferredVersion)); err != nil {
		t.Fatal(err)
	}
	schema, err := schemanodes.Read(ctx, database.Pool)
	if err != nil {
		t.Fatal(err)
	}
	if schema.Version != raisedVersion {
		t.Fatalf("stored schema version = %d, want the unrelated raise's %d", schema.Version, raisedVersion)
	}
	if err := pmdoc.Install(schema); err != nil {
		t.Fatal(err)
	}
	for _, element := range []pmdoc.Element{
		{Kind: pmdoc.AttributeElement, Block: "plan_task", Name: "issue"},
		{Kind: pmdoc.TypedBlockElement, Name: "plan_role"},
	} {
		if versions, ok := element.Versions(); !ok || versions.CreatableSince != deferredVersion {
			t.Fatalf("store installation activated %s: %+v, %t", element, versions, ok)
		}
	}
	for element, want := range created {
		if versions, ok := element.Versions(); !ok || versions != want {
			t.Fatalf("store installation restaged %s: %+v, %t; want %+v", element, versions, ok, want)
		}
	}
	var own pmdoc.BlockSchema
	if err := json.Unmarshal(pmdoc.SchemaJSON(), &own); err != nil {
		t.Fatal(err)
	}
	schema.Nodes, schema.Marks = own.Nodes, own.Marks
	pmdoctest.UseBlockSchema(t, schema)
	handler, _ := testserver.VersionBlocksProcess(t, database)
	_, body := testserver.ReadBlockSchemaRoute(t, handler)
	var served pmdoc.BlockSchema
	if err := json.Unmarshal(body, &served); err != nil {
		t.Fatal(err)
	}
	if served.Version != raisedVersion {
		t.Fatalf("served version = %d, want the unrelated raise's %d", served.Version, raisedVersion)
	}
	for _, typ := range served.Types {
		if typ.Name != "plan_task" {
			continue
		}
		attribute, ok := typ.Attributes.Lookup("issue")
		if !ok || attribute.Kind != pmdoc.BlockAttributeIssue || attribute.Since != 17 || attribute.CreatableSince != deferredVersion {
			t.Fatalf("unrelated raise lost staging: %+v, %t", attribute, ok)
		}
	}
	issue := testserver.CreatePlainIssue(t, handler, "ACME")
	artifacts := "/api/v1/issues/" + issue + "/artifacts"
	refused := apitest.DispatchRequest(t, handler, http.MethodPost, artifacts, map[string]any{"name": "plan.md", "content": apitest.QualifiedIssuePlan}, "alice")
	apitest.ExpectRefusal(t, "unrelated release introducing issue", refused, http.StatusBadRequest, "INVALID_MARKDOWN", `cannot write it yet`)
	refusedRole := apitest.DispatchRequest(t, handler, http.MethodPost, artifacts, map[string]any{"name": "role.md", "content": ":::plan_role{#prober type=\"testing\" model=\"m\"}\nProbe it.\n:::\n"}, "alice")
	apitest.ExpectRefusal(t, "unrelated release introducing plan_role", refusedRole, http.StatusBadRequest, "INVALID_MARKDOWN", `cannot write it yet`)
	testserver.CreateIssueDocument(t, handler, issue, "legacy.md", ":::plan_task{#build steps=\"implementer\"}\nBuild.\n:::\n")
	testserver.CreateIssueDocument(t, handler, issue, "ci.md", ":::check{#ci ci_repo=\"acme/parser\" branches=\"legion/ACME-1\"}\nCI.\n:::\n")
	testserver.CreateIssueDocument(t, handler, issue, "sized.md", ":::plan_task{#build size=\"90\"}\nBuild it.\n:::\n")
}

func taskAttributeVersions(t *testing.T, name string) pmdoc.BlockElementVersions {
	t.Helper()
	attribute := pmdoc.Element{Kind: pmdoc.AttributeElement, Block: "plan_task", Name: name}
	versions, declared := attribute.Versions()
	if !declared {
		t.Fatalf("the manifest declares no %s", attribute)
	}
	return versions
}
