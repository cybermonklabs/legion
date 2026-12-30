//go:build testhooks

package issues_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/pmdoctest"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/schemanodes"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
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

//nolint:paralleltest // each process installs its build's process-wide manifest.
func TestStagedTaskAttributesPassFromTheBuildBeforeThisOneToTheNext(t *testing.T) {
	const plain = ":::plan_task{#build}\nBuild the parser.\n:::\n\n:::plan_task{#check}\nCheck the parser.\n:::\n"
	built := pmdoc.BuiltSchemaVersion()
	type attribute struct {
		name, value string
		kind        pmdoc.BlockAttributeKind
	}
	staged := func(document string) []attribute {
		return []attribute{
			{"attests", "dispatch://ACME-1/artifact/" + document + "#b-build", pmdoc.BlockAttributeBlockList},
			{"fixes_defect", "13e783d2-b3d5-43cd-ba1d-a0f2c0fe434c", pmdoc.BlockAttributeString},
			{"role", "tester", pmdoc.BlockAttributeString},
			{"agent", "parser-checks", pmdoc.BlockAttributeString},
			{"model", "sonnet", pmdoc.BlockAttributeString},
		}
	}
	with := func(attributes ...attribute) string {
		var written strings.Builder
		for _, each := range attributes {
			fmt.Fprintf(&written, " %s=%q", each.name, each.value)
		}
		return strings.Replace(plain, "#check", "#check"+written.String(), 1)
	}
	for _, each := range staged("plan-md") {
		if versions := taskAttributeVersions(t, each.name); versions.CreatableSince != built+1 {
			t.Errorf("%s is created from %d, want the version after this build's %d", each.name, versions.CreatableSince, built)
		}
	}

	database := storetest.Open(t)
	apitest.SeedPeople(t, database, "alice")
	serve := func(manifest []byte) (http.Handler, func()) {
		t.Helper()
		restore, err := pmdoc.UseManifestForTest(manifest)
		if err != nil {
			t.Fatal(err)
		}
		testcleanup.Add(t, restore)
		handler, stop := testserver.VersionBlocksProcess(t, database)
		return handler, func() { stop(); restore() }
	}
	holds := func(handler http.Handler, what, artifactID string, version int, attributes []attribute) {
		t.Helper()
		answer := apitest.ReadVersionBlocks(t, handler, fmt.Sprintf("/api/v1/artifacts/%s/versions/%d?blocks=true", artifactID, version))
		for _, each := range attributes {
			apitest.RequireTaskAttribute(t, what, answer, each.name, each.kind, map[string]string{"build": "", "check": each.value})
		}
	}

	before, stop := serve(pmdoctest.BeforeLinkedImagesManifest(t))
	issue := testserver.CreatePlainIssue(t, before, "ACME")
	planned := staged("plan-md")
	plan := testserver.CreateIssueDocument(t, before, issue, "plan.md", with(planned...))
	stop()

	this, stop := serve(apitest.ManifestAsOf(t, built))
	holds(this, "this build reads the plan", plan.ID, 1, planned)
	testserver.UploadIssueDocument(t, this, issue, "plan.md", with(planned...))
	holds(this, "this build's upload of the same text", plan.ID, 2, planned)
	markdown := func(version int) string {
		return apitest.ReadVersionBlocks(t, this, fmt.Sprintf("/api/v1/artifacts/%s/versions/%d?blocks=true", plan.ID, version)).Markdown
	}
	if stored, again := markdown(1), markdown(2); again != stored {
		t.Errorf("this build's upload of the same text stored\n%s\nwant what the build before stored\n%s", again, stored)
	}
	apitest.EditToVersion(t, this, plan.ID, 3, map[string]any{"op": "replace", "find": "Check the parser.", "with": "Check the parser and its tests."})
	holds(this, "this build's edit of the task's text", plan.ID, 3, planned)
	apitest.EditToVersion(t, this, plan.ID, 4, map[string]any{"op": "replace", "find": "Build the parser.", "with": "Build the parser first."})
	holds(this, "this build's edit of another block", plan.ID, 4, planned)
	task := func(own attribute) map[string]any {
		return map[string]any{"op": "insert", "after": "end", "markdown": fmt.Sprintf(":::plan_task{#more %s=%q}\nMeasure the parser.\n:::\n", own.name, own.value)}
	}
	edit := func(handler http.Handler, artifactID string, op map[string]any) *httptest.ResponseRecorder {
		return apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+artifactID+"/edits", map[string]any{"ops": []map[string]any{op}}, "alice")
	}
	notes := map[string]string{}
	for _, each := range staged("") {
		name := strings.ReplaceAll(each.name, "_", "-") + ".md"
		note := testserver.CreateIssueDocument(t, this, issue, name, plain)
		notes[each.name] = note.ID
		for _, own := range staged(note.Slug) {
			if own.name == each.name {
				reads := fmt.Sprintf(`this Dispatch build reads attribute %q of typed block "plan_task" but cannot write it yet`, own.name)
				from := fmt.Sprintf("once Dispatch serves block schema version %d", built+1)
				apitest.ExpectRefusal(t, "this build giving a task "+own.name, apitest.IssueDocumentUpload(t, this, issue, name, with(own)),
					http.StatusBadRequest, "INVALID_MARKDOWN", reads, from)
				apitest.ExpectRefusal(t, "this build inserting a task with "+own.name, edit(this, note.ID, task(own)),
					http.StatusBadRequest, "INVALID_OP", reads, from)
			}
		}
		if version := apitest.DispatchRequest(t, this, http.MethodGet, "/api/v1/artifacts/"+note.ID+"/versions/2", nil, "alice"); version.Code != http.StatusNotFound {
			t.Fatalf("the refused %s left a version: %d %s", each.name, version.Code, version.Body.String())
		}
	}
	stop()

	next, stop := serve(apitest.ManifestAsOf(t, built+1))
	for name, id := range notes {
		file := strings.ReplaceAll(name, "_", "-")
		for _, own := range staged(file + "-md") {
			if own.name == name {
				testserver.UploadIssueDocument(t, next, issue, file+".md", with(own))
				holds(next, "the next build gives a task "+name, id, 2, []attribute{own})
				apitest.EditToVersion(t, next, id, 3, task(own))
				apitest.RequireTaskAttribute(t, "the next build inserts a task with "+name, apitest.ReadVersionBlocks(t, next, "/api/v1/artifacts/"+id+"/versions/3?blocks=true"),
					own.name, own.kind, map[string]string{"build": "", "check": own.value, "more": own.value})
			}
		}
	}
	holds(next, "the next build reads the plan", plan.ID, 4, planned)
	stop()

	before, _ = serve(pmdoctest.BeforeLinkedImagesManifest(t))
	apitest.EditToVersion(t, before, plan.ID, 5, map[string]any{"op": "replace", "find": "Build the parser first.", "with": "Build the parser."})
	holds(before, "the build before this one after both", plan.ID, 5, planned)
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
