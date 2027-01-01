//go:build testhooks

package documents_test

import (
	"encoding/json"
	"fmt"
	"html"
	"maps"
	"net/http"
	"net/url"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/documentkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/documents"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/graph"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/blockwire"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/displaymodel"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
)

// A version written by a build that creates merges lists the attribute when this build reads it.
//
//nolint:paralleltest // the writer installs a process-wide manifest at the version that creates merges.
func TestAVersionReadListsATaskThatMerges(t *testing.T) {
	merges, declared := pmdoc.Element{Kind: pmdoc.AttributeElement, Block: "plan_task", Name: "merges"}.Versions()
	if !declared {
		t.Fatal("this build's manifest does not declare plan_task's merges")
	}
	database := storetest.Open(t)
	apitest.SeedPeople(t, database, "alice")
	next, err := pmdoc.ManifestAsOfForTest(merges.CreatableSince)
	if err != nil {
		t.Fatalf("build the manifest at version %d: %v", merges.CreatableSince, err)
	}
	restore, err := pmdoc.UseManifestForTest(next)
	if err != nil {
		t.Fatalf("install the manifest at version %d: %v", merges.CreatableSince, err)
	}
	testcleanup.Add(t, restore)
	writer, stopWriter := testserver.VersionBlocksProcess(t, database)
	issue := apitest.CreateArtifactIssue(t, writer)
	plan := testserver.CreateIssueDocument(t, writer, issue.Key, "plan.md", ":::plan_task{#b merges=\"true\" steps=\"implementer reviewer\"}\nDo the change.\n:::\n")
	stopWriter()
	restore()

	reader, _ := testserver.VersionBlocksProcess(t, database)
	version := apitest.ReadVersionBlocks(t, reader, "/api/v2/artifacts/"+plan.ID+"/versions/1?include=blocks")
	block := apitest.OnlyBlock(t, version, "plan_task")
	if block.ID != "b" {
		t.Fatalf("version 1 lists task %q, want b", block.ID)
	}
	if !slices.ContainsFunc(block.Attributes, func(attribute blockwire.BlockAttributeValue) bool {
		return attribute.Name == "merges" && attribute.Value == "true"
	}) {
		t.Fatalf("version 1 lists task b with attributes %+v, want merges=\"true\"", block.Attributes)
	}
}

// A plan document can define a role with a plan_role block, and a version read lists it beside the
// plan's tasks: the role's name as the block's id, its type and model as its attributes, and a
// byte range whose markdown holds its body, the role's prompt, headings and lists included. This
// build reads plan_role from version 13 and creates it (pmdoc/schema/blocks.json), so it takes the
// upload and the read is proved on the version it wrote. The build before the one that creates it
// reads the same block and refuses that upload: 400 INVALID_MARKDOWN, saying it cannot write it
// yet.
//
//nolint:paralleltest // the build before the raise installs a process-wide manifest.
func TestAVersionReadListsAPlanRoleWithItsAttributes(t *testing.T) {
	const role = ":::plan_role{#prober type=\"testing\" model=\"listed-model\"}\n# Prober\n\nProbe the change.\n\n- one\n- two\n:::\n"
	const planText = role + "\n:::plan_task{#a steps=\"implementer prober\"}\nDo it.\n:::\n"
	database := storetest.Open(t)
	apitest.SeedPeople(t, database, "alice")
	handler, stop := testserver.VersionBlocksProcess(t, database)
	issue := apitest.CreateArtifactIssue(t, handler)
	plan := testserver.CreateIssueDocument(t, handler, issue.Key, "plan.md", planText)
	answer := apitest.ReadVersionBlocks(t, handler, "/api/v2/artifacts/"+plan.ID+"/versions/1?include=blocks")
	assertPlanTask(t, answer, "a", "implementer prober", "Do it.")
	listed := apitest.OnlyBlock(t, answer, "plan_role")
	if listed.ID != "prober" {
		t.Fatalf("version 1 lists the plan_role %q, want prober (markdown %q)", listed.ID, answer.Markdown)
	}
	if attributes := blockAttributes(listed); attributes["type"] != "testing" || attributes["model"] != "listed-model" {
		t.Fatalf("the plan_role prober carries attributes %+v, want type testing and model listed-model", listed.Attributes)
	}
	if listed.From < 0 || listed.To > len(answer.Markdown) || listed.To < listed.From {
		t.Fatalf("the plan_role %+v does not index the markdown it came with (%q)", listed, answer.Markdown)
	}
	rendering := answer.Markdown[listed.From:listed.To]
	if !strings.HasPrefix(rendering, ":::plan_role{") || !strings.Contains(rendering, "# Prober") || !strings.Contains(rendering, "- two") || !strings.HasSuffix(rendering, ":::") {
		t.Fatalf("the plan_role prober spans %q, want its opening line, its prompt with its heading and its list, and its closing fence", rendering)
	}
	stop()

	before := theBuildBefore(t, database, pmdoc.Element{Kind: pmdoc.TypedBlockElement, Name: "plan_role"})
	refused := apitest.PostUpload(t, before, issue.Key, map[string]any{"name": "role.md", "content": planText})
	apitest.ExpectRefusal(t, "the upload of a plan that defines a role, at the build before the one that creates it", refused,
		http.StatusBadRequest, "INVALID_MARKDOWN", `this Dispatch build reads typed block "plan_role" but cannot write it yet`)
}

func theBuildBefore(t *testing.T, database *store.Store, element pmdoc.Element) http.Handler {
	t.Helper()
	versions, declared := element.Versions()
	if !declared {
		t.Fatalf("this build's manifest does not declare %s", element)
	}
	restore, err := pmdoc.UseManifestForTest(apitest.ManifestAsOf(t, versions.CreatableSince-1))
	if err != nil {
		t.Fatalf("install the manifest of the build at version %d: %v", versions.CreatableSince-1, err)
	}
	testcleanup.Add(t, restore)
	handler, _ := testserver.VersionBlocksProcess(t, database)
	return handler
}

// A plan's task blocks stand under their task by parent, which one release reads and the next one
// creates. N is the version that first reads parent, read off the manifest, and each build here is
// the embedded manifest as of its version (pmdoc.ManifestAsOfForTest), so the test holds whether
// this build is N or later. Three Dispatch processes share one database, one after another, each
// with a document service of its own, so no service runs while another manifest is installed:
// pmdoc's readers do not lock the manifest. The build at N+1 writes plan.md of ACME-1, default and
// t1, t2 and t3 under it. The build at N reads that version and lists each task block with its
// parent. It writes a later version of the plan, a fourth block under default included, since the
// plan holds parent already. It refuses a version that puts parent into a plan that holds none,
// and writes no version of that plan. The build at N-1, whose manifest declares no parent, answers
// the plan's version 409 DOC_NEWER_CONTENT: the version declares schema version N, the one that
// reads parent, and that build refuses the declaration before it parses the version
// (pmdoc.AdmitDeclared), naming parent, the attribute it does not know, and then the declaration
// and the version it reads. The test changes the manifest, a package variable, so it stays serial.
//
//nolint:paralleltest // it changes pmdoc's schema manifest, a package variable, for the whole process.
func TestAVersionsBlocksCarryTheParentOfATaskBlock(t *testing.T) {
	database := storetest.Open(t)
	apitest.SeedPeople(t, database, "alice")
	const parent = "dispatch://ACME-1/artifact/plan-md#b-default"
	under := func(id, text string) string {
		return ":::plan_task{#" + id + " parent=\"" + parent + "\"}\n" + text + "\n:::\n"
	}
	planText := ":::plan_task{#default}\nShip the parser.\n:::\n\n" + under("t1", "Read the grammar.") + "\n" +
		under("t2", "Write the parser.") + "\n" + under("t3", "Test the parser.")
	placed := map[string]string{"default": "", "t1": parent, "t2": parent, "t3": parent}
	versions, declared := pmdoc.Element{Kind: pmdoc.AttributeElement, Block: "plan_task", Name: "parent"}.Versions()
	if !declared || versions.CreatableSince != versions.Since+1 {
		t.Fatalf("plan_task.parent = %+v, %t; want it declared, created one version after it is read", versions, declared)
	}
	n := versions.Since

	restoreNewer, err := pmdoc.UseManifestForTest(apitest.ManifestAsOf(t, n+1))
	if err != nil {
		t.Fatalf("install the manifest of the build at version %d: %v", n+1, err)
	}
	testcleanup.Add(t, restoreNewer)
	newer, stopNewer := testserver.VersionBlocksProcess(t, database)
	if created := apitest.DispatchRequest(t, newer, http.MethodPost, "/api/v1/projects", map[string]string{"key": "ACME", "name": "Acme"}, "alice"); created.Code != http.StatusCreated {
		t.Fatalf("create project ACME: status=%d body=%s", created.Code, created.Body.String())
	}
	filed := apitest.DispatchRequest(t, newer, http.MethodPost, "/api/v1/issues", map[string]string{"project": "ACME", "title": "A plan under its task"}, "alice")
	if filed.Code != http.StatusCreated {
		t.Fatalf("create the issue: status=%d body=%s", filed.Code, filed.Body.String())
	}
	issue := apitest.DecodeBody[model.Issue](t, filed)
	if issue.Key != "ACME-1" {
		t.Fatalf("the issue is %s, want ACME-1, which the plan's parents name", issue.Key)
	}
	plan := testserver.CreateIssueDocument(t, newer, issue.Key, "plan.md", planText)
	stopNewer()
	restoreNewer()

	restoreCurrent, err := pmdoc.UseManifestForTest(apitest.ManifestAsOf(t, n))
	if err != nil {
		t.Fatalf("install the manifest of the build at version %d: %v", n, err)
	}
	testcleanup.Add(t, restoreCurrent)
	current, stopCurrent := testserver.VersionBlocksProcess(t, database)
	read := apitest.DispatchRequest(t, current, http.MethodGet, "/api/v2/artifacts/"+plan.ID+"/versions/1?include=blocks", nil, "alice")
	if read.Code != http.StatusOK {
		t.Fatalf("this build reading version 1 of the plan the newer build wrote: status=%d body=%s", read.Code, read.Body.String())
	}
	apitest.RequireTaskAttribute(t, "version 1, read by this build", apitest.DecodeBody[apitest.VersionBlocksAnswer](t, read), "parent", pmdoc.BlockAttributeBlockList, placed)
	testserver.UploadIssueDocument(t, current, issue.Key, "plan.md", planText+"\n"+under("t4", "Ship it."))
	placed["t4"] = parent
	apitest.RequireTaskAttribute(t, "version 2, which this build wrote beside them", apitest.ReadVersionBlocks(t, current, "/api/v2/artifacts/"+plan.ID+"/versions/2?include=blocks"), "parent", pmdoc.BlockAttributeBlockList, placed)

	const notesText = ":::plan_task{#n1}\nNote it.\n:::\n"
	notes := testserver.CreateIssueDocument(t, current, issue.Key, "notes.md", notesText)
	artifacts := "/api/v1/issues/" + issue.Key + "/artifacts"
	refused := apitest.DispatchRequest(t, current, http.MethodPost, artifacts, map[string]any{
		"name":         "notes.md",
		"content":      notesText + "\n:::plan_task{#n2 parent=\"dispatch://ACME-1/artifact/notes-md#b-n1\"}\nUnder it.\n:::\n",
		"precondition": apitest.UploadBaseNamed(t, current, artifacts, "notes.md"),
	}, "alice")
	apitest.ExpectRefusal(t, "this build putting parent into a plan that holds none", refused, http.StatusBadRequest, "INVALID_MARKDOWN",
		`this Dispatch build reads attribute "parent" of typed block "plan_task" but cannot write it yet`)
	if second := apitest.DispatchRequest(t, current, http.MethodGet, "/api/v2/artifacts/"+notes.ID+"/versions/2", nil, "alice"); second.Code != http.StatusNotFound {
		t.Fatalf("the refused write left version 2 of the plan that holds no parent: status=%d body=%s", second.Code, second.Body.String())
	}
	stopCurrent()
	restoreCurrent()

	restoreOlder, err := pmdoc.UseManifestForTest(apitest.ManifestAsOf(t, n-1))
	if err != nil {
		t.Fatalf("install the manifest of the build at version %d: %v", n-1, err)
	}
	testcleanup.Add(t, restoreOlder)
	older, _ := testserver.VersionBlocksProcess(t, database)
	newerContent := apitest.DispatchRequest(t, older, http.MethodGet, "/api/v1/artifacts/"+plan.ID+"/versions/1?blocks=true", nil, "alice")
	apitest.ExpectRefusal(t, "a build of the release before reading version 1 of the plan", newerContent, http.StatusConflict, "DOC_NEWER_CONTENT",
		fmt.Sprintf(`typed block "plan_task" does not declare attribute "parent"; the version declares schema version %d, and this build reads schema version %d and below`, n, n-1))

	apitest.RequireCommittedFixture(t, apitest.VersionBlocksFixtures, "plan-with-parent.json", read.Body.Bytes(), apitest.SameVersionRead)
	apitest.RequireCommittedFixture(t, apitest.VersionBlocksFixtures, "older-build-newer-content.json", newerContent.Body.Bytes(), func(fixture, answer []byte) bool {
		var held, served any
		return json.Unmarshal(fixture, &held) == nil && json.Unmarshal(answer, &served) == nil && reflect.DeepEqual(held, served)
	})
}

// A task names the role of its sub-owner in owner, which one release reads and the next one
// creates, and each part of that task stands under it by parent. N is the version that first reads
// owner, read off the manifest, and each build here is the embedded manifest as of its version
// (pmdoc.ManifestAsOfForTest), so the test holds whether this build is N or later. Three Dispatch
// processes share one database, one after another, as in
// TestAVersionsBlocksCarryTheParentOfATaskBlock. The build at N+1 writes plan.md of ACME-1: task f,
// whose owner is architect, and f1 and f2 under it. The build at N reads that version and lists f
// with its owner, a string, and f1 and f2 with their parent. It writes a later version of the plan,
// a task g with an owner of its own included, since the plan holds owner already. It refuses a
// version that puts owner into a plan that holds none, and writes no version of that plan. The
// build at N-1, whose manifest declares no owner, answers the plan's version 409
// DOC_NEWER_CONTENT: the version declares schema version N, the one that reads owner, and that
// build refuses the declaration before it parses the version (pmdoc.AdmitDeclared), naming owner,
// the attribute it does not know, and then the declaration and the version it reads. The test
// changes the manifest, a package variable, so it stays serial.
//
//nolint:paralleltest // it changes pmdoc's schema manifest, a package variable, for the whole process.
func TestAVersionsBlocksCarryTheOwnerOfATaskBlock(t *testing.T) {
	database := storetest.Open(t)
	apitest.SeedPeople(t, database, "alice")
	const parent = "dispatch://ACME-1/artifact/plan-md#b-f"
	under := func(id, text string) string {
		return ":::plan_task{#" + id + " parent=\"" + parent + "\"}\n" + text + "\n:::\n"
	}
	planText := ":::plan_task{#f owner=\"architect\"}\nShip the parser.\n:::\n\n" + under("f1", "Read the grammar.") + "\n" +
		under("f2", "Write the parser.")
	owners := map[string]string{"f": "architect", "f1": "", "f2": ""}
	parents := map[string]string{"f": "", "f1": parent, "f2": parent}
	versions, declared := pmdoc.Element{Kind: pmdoc.AttributeElement, Block: "plan_task", Name: "owner"}.Versions()
	if !declared || versions.CreatableSince != versions.Since+1 {
		t.Fatalf("plan_task.owner = %+v, %t; want it declared, created one version after it is read", versions, declared)
	}
	n := versions.Since

	restoreNewer, err := pmdoc.UseManifestForTest(apitest.ManifestAsOf(t, n+1))
	if err != nil {
		t.Fatalf("install the manifest of the build at version %d: %v", n+1, err)
	}
	testcleanup.Add(t, restoreNewer)
	newer, stopNewer := testserver.VersionBlocksProcess(t, database)
	issue := testserver.CreatePlainIssue(t, newer, "ACME")
	if issue != "ACME-1" {
		t.Fatalf("the issue is %s, want ACME-1, which the plan's parents name", issue)
	}
	plan := testserver.CreateIssueDocument(t, newer, issue, "plan.md", planText)
	stopNewer()
	restoreNewer()

	restoreCurrent, err := pmdoc.UseManifestForTest(apitest.ManifestAsOf(t, n))
	if err != nil {
		t.Fatalf("install the manifest of the build at version %d: %v", n, err)
	}
	testcleanup.Add(t, restoreCurrent)
	current, stopCurrent := testserver.VersionBlocksProcess(t, database)
	read := apitest.DispatchRequest(t, current, http.MethodGet, "/api/v2/artifacts/"+plan.ID+"/versions/1?include=blocks", nil, "alice")
	if read.Code != http.StatusOK {
		t.Fatalf("this build reading version 1 of the plan the newer build wrote: status=%d body=%s", read.Code, read.Body.String())
	}
	first := apitest.DecodeBody[apitest.VersionBlocksAnswer](t, read)
	apitest.RequireTaskAttribute(t, "version 1, read by this build", first, "owner", pmdoc.BlockAttributeString, owners)
	apitest.RequireTaskAttribute(t, "version 1, read by this build", first, "parent", pmdoc.BlockAttributeBlockList, parents)
	testserver.UploadIssueDocument(t, current, issue, "plan.md", planText+"\n:::plan_task{#g owner=\"implementer\"}\nShip it.\n:::\n")
	owners["g"], parents["g"] = "implementer", ""
	second := apitest.ReadVersionBlocks(t, current, "/api/v2/artifacts/"+plan.ID+"/versions/2?include=blocks")
	apitest.RequireTaskAttribute(t, "version 2, which this build wrote beside them", second, "owner", pmdoc.BlockAttributeString, owners)
	apitest.RequireTaskAttribute(t, "version 2, which this build wrote beside them", second, "parent", pmdoc.BlockAttributeBlockList, parents)

	const notesText = ":::plan_task{#n1}\nNote it.\n:::\n"
	notes := testserver.CreateIssueDocument(t, current, issue, "notes.md", notesText)
	artifacts := "/api/v1/issues/" + issue + "/artifacts"
	refused := apitest.DispatchRequest(t, current, http.MethodPost, artifacts, map[string]any{
		"name":         "notes.md",
		"content":      ":::plan_task{#n1 owner=\"architect\"}\nNote it.\n:::\n",
		"precondition": apitest.UploadBaseNamed(t, current, artifacts, "notes.md"),
	}, "alice")
	apitest.ExpectRefusal(t, "this build putting owner into a plan that holds none", refused, http.StatusBadRequest, "INVALID_MARKDOWN",
		`this Dispatch build reads attribute "owner" of typed block "plan_task" but cannot write it yet`)
	if again := apitest.DispatchRequest(t, current, http.MethodGet, "/api/v2/artifacts/"+notes.ID+"/versions/2", nil, "alice"); again.Code != http.StatusNotFound {
		t.Fatalf("the refused write left version 2 of the plan that holds no owner: status=%d body=%s", again.Code, again.Body.String())
	}
	stopCurrent()
	restoreCurrent()

	restoreOlder, err := pmdoc.UseManifestForTest(apitest.ManifestAsOf(t, n-1))
	if err != nil {
		t.Fatalf("install the manifest of the build at version %d: %v", n-1, err)
	}
	testcleanup.Add(t, restoreOlder)
	older, _ := testserver.VersionBlocksProcess(t, database)
	newerContent := apitest.DispatchRequest(t, older, http.MethodGet, "/api/v2/artifacts/"+plan.ID+"/versions/1?include=blocks", nil, "alice")
	apitest.ExpectRefusal(t, "a build of the release before reading version 1 of the plan", newerContent, http.StatusConflict, "DOC_NEWER_CONTENT",
		fmt.Sprintf(`typed block "plan_task" does not declare attribute "owner"; the version declares schema version %d, and this build reads schema version %d and below`, n, n-1))

	apitest.RequireCommittedFixture(t, apitest.VersionBlocksFixtures, "plan-with-owner.json", read.Body.Bytes(), apitest.SameVersionRead)
}

func manifestHoldingAnyBlockIn(t *testing.T, types ...string) []byte {
	t.Helper()
	var manifest map[string]any
	if err := json.Unmarshal(apitest.ManifestAsOf(t, paragraphsOnlyManifest), &manifest); err != nil {
		t.Fatalf("decode the manifest at version %d: %v", paragraphsOnlyManifest, err)
	}
	declared, typed := manifest["types"].([]any)
	if !typed {
		t.Fatalf("the manifest at version %d declares no types array", paragraphsOnlyManifest)
	}
	manifest["version"] = paragraphsOnlyManifest + 1
	held := 0
	for _, entry := range declared {
		typ, ok := entry.(map[string]any)
		if name, named := typ["name"].(string); ok && named && slices.Contains(types, name) {
			typ["content"] = string(pmdoc.BlockContentBlocks)
			held++
		}
	}
	if held != len(types) {
		t.Fatalf("the manifest at version %d declares %d of the typed blocks %v", paragraphsOnlyManifest, held, types)
	}
	encoded, err := json.Marshal(manifest)
	if err != nil {
		t.Fatalf("encode the manifest: %v", err)
	}
	return encoded
}

// A requirement and a check that each hold a bullet list are listed by a version read of a build
// whose manifest lets them hold one (manifestHoldingAnyBlockIn): each under the id its opening line
// writes, the check with the requirement it serves, and each block's byte range indexing its list.
// ACME-1's primary document marks, at version 2, p2 and p:4, whose id a reference percent-encodes,
// each holding a list; the verification.md of ACME-2, under ACME-1, holds, at version 1, k1
// serving p2 and k2 serving p:4, each holding a list. The build at paragraphsOnlyManifest, on the
// same database after it, answers the read of ACME-1's version 2 409 DOC_SCHEMA. Both builds are
// fixed versions of the manifest, so the answers hold whether this build embeds that manifest or a
// later one. The Legion daemon's tests read the answers through its own Dispatch client
// (packages/daemon/internal/api/gate_basis_test.go and
// packages/daemon/internal/daemon/hash_gate_seed_test.go): a reader of the version's Markdown with a
// reader of the build at paragraphsOnlyManifest drops each of the four blocks.
func TestAVersionReadListsRequirementsAndChecksThatHoldAList(t *testing.T) {
	// Not parallel: it changes pmdoc's schema manifest, a package variable, for the whole process.
	database := storetest.Open(t)
	apitest.SeedPeople(t, database, "alice")
	restore, err := pmdoc.UseManifestForTest(manifestHoldingAnyBlockIn(t, "requirement", "check"))
	if err != nil {
		t.Fatalf("install the manifest whose requirement and check hold any block: %v", err)
	}
	testcleanup.Add(t, restore)
	handler, stop := testserver.VersionBlocksProcess(t, database)
	if response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{"key": "ACME", "name": "Acme"}, "alice"); response.Code != http.StatusCreated {
		t.Fatalf("create project ACME: status=%d body=%s", response.Code, response.Body.String())
	}
	issue := func(title, spec string, extra map[string]any) model.Issue {
		t.Helper()
		fields := map[string]any{"project": "ACME", "title": title, "spec": spec}
		maps.Copy(fields, extra)
		created := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", fields, "alice")
		if created.Code != http.StatusCreated {
			t.Fatalf("create the issue %q: status=%d body=%s", title, created.Code, created.Body.String())
		}
		return apitest.DecodeBody[model.Issue](t, created)
	}
	billing := issue("Invoices name their customer", "# Billing\n\n:::requirement{#p2}\n**P2.** Each invoice names its customer:\n\n- by the account's legal name;\n- by its billing address.\n:::\n", nil)
	if billing.Key != "ACME-1" || billing.PrimaryArtifactID == "" {
		t.Fatalf("the issue is %s with primary document %q, want ACME-1, which the checks name, with one", billing.Key, billing.PrimaryArtifactID)
	}
	apitest.EditToVersion(t, handler, billing.PrimaryArtifactID, 2, map[string]any{"op": "insert", "after": "end",
		"markdown": ":::requirement{#p:4}\n**P4.** A refund names what it returns:\n\n- the invoice it refunds;\n- the amount.\n:::\n"})
	view := issue("Read invoices back", "# Read invoices back\n", map[string]any{"parent": billing.Key, "force": true})
	verification := testserver.CreateIssueDocument(t, handler, view.Key, "verification.md", "# Verification\n\n"+
		":::check{#k1 serves=\"dispatch://ACME-1/spec#b-p2\" surface=\"api\"}\nRead an invoice back:\n\n- its customer's legal name;\n- its billing address.\n:::\n\n"+
		":::check{#k2 serves=\"dispatch://ACME-1/spec#b-p%3A4\" surface=\"api\"}\nRead a refund back:\n\n- the invoice it refunds;\n- the amount.\n:::\n")

	for _, read := range []struct {
		what, target, fixture string
		want                  map[string]string
	}{
		{what: "version 2 of ACME-1's primary document", target: "/api/v2/artifacts/" + billing.PrimaryArtifactID + "/versions/2?include=blocks",
			fixture: "requirements-holding-lists.json", want: map[string]string{"p2": "requirement", "p:4": "requirement"}},
		{what: "version 1 of ACME-2's verification.md", target: "/api/v2/artifacts/" + verification.ID + "/versions/1?include=blocks",
			fixture: "checks-holding-lists.json", want: map[string]string{"k1": "check dispatch://ACME-1/spec#b-p2", "k2": "check dispatch://ACME-1/spec#b-p%3A4"}},
	} {
		response := apitest.DispatchRequest(t, handler, http.MethodGet, read.target, nil, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("read %s: status=%d body=%s", read.what, response.Code, response.Body.String())
		}
		answer := apitest.DecodeBody[apitest.VersionBlocksAnswer](t, response)
		listed := map[string]string{}
		for _, block := range *answer.Blocks {
			listed[block.ID] = strings.TrimSpace(block.Type + " " + blockAttributes(block)["serves"])
			if rendering := answer.Markdown[block.From:block.To]; !strings.Contains(rendering, "\n\n- ") {
				t.Errorf("%s lists block %s over %q, want the rendering of a block that holds a list", read.what, block.ID, rendering)
			}
		}
		if !maps.Equal(listed, read.want) {
			t.Fatalf("%s lists the blocks %v, want %v (markdown %q)", read.what, listed, read.want, answer.Markdown)
		}
		apitest.RequireCommittedFixture(t, apitest.VersionBlocksFixtures, read.fixture, response.Body.Bytes(), apitest.SameVersionRead)
	}
	stop()
	restore()

	restore, err = pmdoc.UseManifestForTest(apitest.ManifestAsOf(t, paragraphsOnlyManifest))
	if err != nil {
		t.Fatalf("install the manifest of the build at version %d: %v", paragraphsOnlyManifest, err)
	}
	testcleanup.Add(t, restore)
	older, _ := testserver.VersionBlocksProcess(t, database)
	refused := apitest.DispatchRequest(t, older, http.MethodGet, "/api/v1/artifacts/"+billing.PrimaryArtifactID+"/versions/2?blocks=true", nil, "alice")
	apitest.ExpectRefusal(t, "the build at version 19 reading version 2 of ACME-1's primary document", refused, http.StatusConflict, "DOC_SCHEMA", "requirement")
	apitest.RequireCommittedFixture(t, apitest.VersionBlocksFixtures, "older-build-list-refusal.json", refused.Body.Bytes(), func(fixture, answer []byte) bool {
		var held, served any
		return json.Unmarshal(fixture, &held) == nil && json.Unmarshal(answer, &served) == nil && reflect.DeepEqual(held, served)
	})
}

// Each read that lists a typed block's attributes gives a task's size as the JSON number of whole
// minutes the plan document spells (size="90"), and every other attribute as a JSON string: GET
// /api/v1/artifacts/{id}/blocks, GET /api/v1/artifacts/{id}/versions/{n}?blocks=true, and /api/v2's
// version and document reads with include=blocks. This build reads size from version 16 and
// creates it (pmdoc/schema/blocks.json), so it takes the upload of a task sized as a base-10
// integer from 1 to contracts.MinutesAttributeMax, 90 and the most among them, each read as its
// count, and refuses, naming size, every other size: a unit (90m, 1h30m, 2d), a fraction, a sign,
// zero and more than the most. The build before the one that creates size takes an upload of a
// size as the version-16 build of the release before does, 1h30m among them, and writes it as that
// build does (size="90m").
//
//nolint:paralleltest // the build before the raise installs a process-wide manifest.
func TestAVersionReadListsTaskSizeSkillsAndDocs(t *testing.T) {
	database := storetest.Open(t)
	apitest.SeedPeople(t, database, "alice")
	handler, stop := testserver.VersionBlocksProcess(t, database)
	issue := apitest.CreateArtifactIssue(t, handler)
	for _, size := range []string{"90m", "1h30m", "2d", "1.5", "+5", "-5", "0", fmt.Sprint(contracts.MinutesAttributeMax + 1), "30s", "-1", "0m"} {
		refused := apitest.PostUpload(t, handler, issue.Key, map[string]any{"name": "plan.md", "content": sizedPlanText(size)})
		apitest.ExpectRefusal(t, "the upload of a task of size "+size, refused, http.StatusBadRequest, "INVALID_MARKDOWN", fmt.Sprintf(`attribute "size" must be a whole number of minutes from 1 to %d`, contracts.MinutesAttributeMax))
	}
	sized := func(size string) map[string]string {
		return map[string]string{"size": size, "skills": `"[\"developing-ci\"]"`, "docs": `"[\"README.md\"]"`}
	}
	for name, size := range map[string]string{"plan.md": "90", "most.md": fmt.Sprint(contracts.MinutesAttributeMax)} {
		plan := testserver.CreateIssueDocument(t, handler, issue.Key, name, sizedPlanText(size))
		for _, target := range []string{
			"/api/v1/artifacts/" + plan.ID + "/blocks",
			"/api/v1/artifacts/" + plan.ID + "/versions/1?blocks=true",
			"/api/v2/artifacts/" + plan.ID + "/versions/1?include=blocks",
			"/api/v2/artifacts/" + plan.ID + "?include=blocks",
		} {
			if got, want := servedTaskAttributes(t, handler, target), sized(size); !maps.Equal(got, want) {
				t.Errorf("GET %s of the plan written with size=%q lists the task's attributes %v, want %v", target, size, got, want)
			}
		}
	}
	want := sized("90")
	stop()

	before := theBuildBefore(t, database, pmdoc.Element{Kind: pmdoc.AttributeElement, Block: "plan_task", Name: "size"})
	bridged := testserver.CreateIssueDocument(t, before, issue.Key, "plan-before-the-raise.md", sizedPlanText("1h30m"))
	if live, _ := testserver.DocumentTexts(t, before, bridged.ID); !strings.Contains(live, ` size="90m" `) {
		t.Errorf("the text read, at the build before the raise, of the plan uploaded with size=\"1h30m\" answers:\n%s\nwant the size written as size=\"90m\"", live)
	}
	for _, target := range []string{
		"/api/v2/artifacts/" + bridged.ID + "?include=blocks",
		"/api/v2/artifacts/" + bridged.ID + "/versions/1?include=blocks",
	} {
		if got := servedTaskAttributes(t, before, target); !maps.Equal(got, want) {
			t.Errorf("GET %s, at the build before the raise, lists the task's attributes %v, want %v", target, got, want)
		}
	}
}

const paragraphsOnlyManifest = 19

//nolint:paralleltest // the document writer's staged schema setting is process-wide.
func TestSavedPlanVersionPreservesANowPrivateQualifiedNeed(t *testing.T) {
	t.Cleanup(pmdoc.CreateStagedForTest())
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{Settle: time.Hour})
	const privateTask = "later-private-build"
	privateIssue := testserver.PrivatePlanProducer(t, rig, privateTask)
	publicIssue := rig.Issue(t, apitest.BrokerTestProject, "Producer that will stay public", nil)
	consumer := rig.Issue(t, apitest.BrokerTestProject, "Consumer of both tasks", nil)
	testserver.CreateIssueDocument(t, rig.Handler, publicIssue, "plan.md",
		":::plan_task{#public-build role=\"implementer\"}\nBuild the second input.\n:::\n")
	privateRef := "dispatch://" + privateIssue + "/artifact/plan-md#b-" + privateTask
	publicRef := "dispatch://" + publicIssue + "/artifact/plan-md#b-public-build"
	const introduction = "The delivery plan stays public."
	const taskBody = "Assemble both inputs for delivery."
	plan := testserver.CreateIssueDocument(t, rig.Handler, consumer, "plan.md",
		introduction+"\n\n:::plan_task{#assemble role=\"implementer\" needs=\""+privateRef+" "+publicRef+"\" issue=\"dispatch://"+privateIssue+"\"}\n"+taskBody+"\n:::\n")
	apitest.EditToVersion(t, rig.Handler, plan.ID, 2, map[string]any{
		"op": "replace", "find": taskBody, "with": "Deliver the assembled result.",
	})

	producerPath := "/api/v1/issues/" + privateIssue
	apitest.RequireTaken(t, "outsider can read the producer before it becomes private",
		rig.Send(t, apitest.ScopedToken, http.MethodGet, producerPath, nil), http.StatusOK)

	v1 := "/api/v1/artifacts/" + plan.ID + "/versions/1"
	v2 := "/api/v2/artifacts/" + plan.ID + "/versions/1"
	reads := []struct {
		name, target           string
		blocks, tree, download bool
	}{
		{name: "v1-markdown-by-slug", target: "/api/v1/issues/" + consumer + "/artifacts/plan-md/versions/1"},
		{name: "v1-blocks", target: v1 + "?blocks=true", blocks: true},
		{name: "v1-download", target: v1 + "?download=true", download: true},
		{name: "v2-markdown", target: v2},
		{name: "v2-blocks", target: v2 + "?include=blocks", blocks: true},
		{name: "v2-display-tree", target: v2, tree: true},
		{name: "v2-download", target: v2 + "?download=true", download: true},
	}

	readVersions := func(t *testing.T, token string, seesPrivate bool) {
		t.Helper()
		for _, read := range reads {
			t.Run(read.name, func(t *testing.T) {
				request := rig.Caller.Presenting(t, http.MethodGet, read.target, token, nil)
				if read.tree {
					request.Header.Set("Dispatch-Trees", "1")
				}
				response := rig.Serve(request)
				apitest.RequireTaken(t, "read the saved plan version", response, http.StatusOK)
				testserver.AssertPrivatePlanDetailsHidden(t, response.Body.String(), seesPrivate)
				checkText := func(part, text string) {
					t.Helper()
					for _, kept := range []string{introduction, taskBody, publicRef, privateRef, "dispatch://" + privateIssue + `"`} {
						if !strings.Contains(text, kept) {
							t.Errorf("%s lost %q: %s", part, kept, text)
						}
					}
				}
				if read.download {
					if got := response.Header().Get("Content-Type"); got != "text/markdown; charset=utf-8" {
						t.Fatalf("download content type = %q, want Markdown", got)
					}
					checkText("download", response.Body.String())
					return
				}
				answer := apitest.DecodeBody[struct {
					apitest.VersionBlocksAnswer
					Tree json.RawMessage `json:"markdown_tree"`
				}](t, response)
				if answer.Number != 1 {
					t.Fatalf("read version %d, want the originally saved version 1", answer.Number)
				}
				checkText("markdown", answer.Markdown)
				if read.tree {
					checkText("display tree", string(answer.Tree))
				}
				if read.blocks {
					if answer.Blocks == nil {
						t.Fatal("the saved version has no blocks")
					}
					block := apitest.OnlyBlock(t, answer.VersionBlocksAnswer, "plan_task")
					attributes := blockAttributes(block)
					if block.ID != "assemble" || attributes["role"] != "implementer" {
						t.Errorf("consumer task changed: %+v", block)
					}
					wantNeeds := privateRef + " " + publicRef
					if got := attributes["needs"]; got != wantNeeds {
						t.Errorf("consumer task needs = %q, want %q", got, wantNeeds)
					}
					if got, want := attributes["issue"], "dispatch://"+privateIssue; got != want {
						t.Errorf("consumer task issue = %q, want %q", got, want)
					}
					if block.From < 0 || block.To > len(answer.Markdown) || block.From >= block.To ||
						!strings.Contains(answer.Markdown[block.From:block.To], taskBody) {
						t.Errorf("consumer task byte range [%d,%d) does not span its body in %q", block.From, block.To, answer.Markdown)
					}
				}
			})
		}
	}
	if !t.Run("before-privacy-change", func(t *testing.T) { readVersions(t, apitest.ScopedToken, true) }) {
		return
	}
	rig.MakePrivate(t)
	apitest.RequireTaken(t, "outsider can no longer read the producer",
		rig.Send(t, apitest.ScopedToken, http.MethodGet, producerPath, nil), http.StatusNotFound)
	apitest.RequireTaken(t, "reader with access can still read the producer",
		rig.Send(t, apitest.NamingToken, http.MethodGet, producerPath, nil), http.StatusOK)

	t.Run("authorized-after-privacy-change", func(t *testing.T) { readVersions(t, apitest.NamingToken, true) })
	t.Run("outsider-after-privacy-change", func(t *testing.T) { readVersions(t, apitest.ScopedToken, false) })
}

//nolint:paralleltest // the document writer's staged schema setting is process-wide.
func TestHistoricalPlanReadsPreserveANowPrivateQualifiedNeed(t *testing.T) {
	t.Cleanup(pmdoc.CreateStagedForTest())
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{Settle: time.Hour})
	producer := testserver.PrivatePlanProducer(t, rig, "private-build")
	public := rig.Issue(t, apitest.BrokerTestProject, "Still-visible producer", nil)
	consumer := rig.Issue(t, apitest.BrokerTestProject, "Historical consumer", nil)
	testserver.CreateIssueDocument(t, rig.Handler, public, "plan.md",
		":::plan_task{#public-build role=\"implementer\"}\nBuild the second input.\n:::\n")
	privateRef := "dispatch://" + producer + "/artifact/plan-md#b-private-build"
	publicRef := "dispatch://" + public + "/artifact/plan-md#b-public-build"
	producerPath := "/api/v1/issues/" + producer
	apitest.RequireTaken(t, "outsider can initially read the producer",
		rig.Send(t, apitest.ScopedToken, http.MethodGet, producerPath, nil), http.StatusOK)

	const introduction = "The delivery plan is public."
	const oldBody = "Combine the original inputs."
	const newBody = "Use the remaining input."
	const task = ":::plan_task{#assemble role=\"implementer\" needs=\"%s\" issue=\"dispatch://%s\"}\n%s\n:::\n"
	owner := "/api/v1/issues/" + consumer
	plan := testserver.CreateIssueDocument(t, rig.Handler, consumer, "plan.md",
		introduction+"\n\n"+fmt.Sprintf(task, privateRef+" "+publicRef, producer, oldBody))
	apitest.RequireIndexedAt(t, rig.Database, plan.ID, 1)
	testserver.SettleServed(t, rig.Served)
	cut := apitest.DatabaseCut(t, rig.Database)
	apitest.AwaitDatabasePast(t, rig.Database, cut.Time())
	updated := apitest.UploadDocument(t, rig.Handler, owner, "plan.md",
		introduction+"\n\n"+fmt.Sprintf(task, publicRef, producer, newBody))
	if updated.Artifact.ID != plan.ID || updated.Version.Number != 2 {
		t.Fatalf("the second upload answered artifact %s version %d, want %s version 2",
			updated.Artifact.ID, updated.Version.Number, plan.ID)
	}
	apitest.RequireIndexedAt(t, rig.Database, plan.ID, 2)
	testserver.SettleServed(t, rig.Served)

	pinnedRef := "dispatch://" + consumer + "/artifact/plan-md#b-assemble@v1"
	textPath := "/api/v1/artifacts/" + plan.ID + "/text"
	reads := []struct{ name, path string }{
		{"text-at-cut", testserver.WithAsOf(t, textPath, cut)},
		{"text-with-blocks-at-cut", testserver.WithAsOf(t, textPath+"?blocks=true", cut)},
		{"blocks-at-cut", testserver.WithAsOf(t, owner+"/artifacts/plan-md/blocks", cut)},
		{"pinned-block", "/api/v1/references?view=node&to=" + url.QueryEscape(pinnedRef)},
		{"pinned-reference-target", apitest.ReferenceTargetsOf(pinnedRef, privateRef, "dispatch://"+producer)},
	}
	var savedToken string
	checkReads := func(t *testing.T, token string, seesPrivate bool) {
		t.Helper()
		for _, read := range reads {
			t.Run(read.name, func(t *testing.T) {
				response := rig.Send(t, token, http.MethodGet, read.path, nil)
				apitest.RequireTaken(t, "read saved plan content", response, http.StatusOK)
				checkText := func(text string) {
					t.Helper()
					if !strings.Contains(text, oldBody) || !strings.Contains(text, publicRef) || strings.Contains(text, newBody) {
						t.Errorf("the historical text lost the old body or visible dependency: %q", text)
					}
					if !strings.Contains(text, privateRef) {
						t.Errorf("the historical text lost the typed pointer %q: %q", privateRef, text)
					}
					if !strings.Contains(text, `issue="dispatch://`+producer+`"`) {
						t.Errorf("the historical text lost the typed issue attribute: %q", text)
					}
				}
				checkBlocks := func(blocks []model.ArtifactBlock) {
					t.Helper()
					block := apitest.OnlyBlock(t, apitest.VersionBlocksAnswer{Blocks: &blocks}, "plan_task")
					attrs := blockAttributes(block)
					wantNeeds := privateRef + " " + publicRef
					if block.ID != "assemble" || attrs["role"] != "implementer" || attrs["needs"] != wantNeeds ||
						attrs["issue"] != "dispatch://"+producer {
						t.Errorf("historical task block = %+v, want assemble with role implementer and needs %q", block, wantNeeds)
					}
				}
				switch read.name {
				case "text-at-cut", "text-with-blocks-at-cut":
					answer := apitest.DecodeBody[documentkit.ArtifactTextForTest](t, response)
					if answer.Version == nil || *answer.Version != 1 || !strings.Contains(answer.Markdown, introduction) {
						t.Errorf("read at the cut lost the original version or introduction: %s", response.Body)
					}
					if savedToken == "" && token == apitest.ScopedToken && seesPrivate {
						savedToken = answer.Token
					}
					if savedToken == "" || answer.Token != savedToken {
						t.Errorf("read at the cut changed the original document token: got %q, want %q", answer.Token, savedToken)
					}
					checkText(answer.Markdown)
					if read.name == "text-with-blocks-at-cut" {
						if answer.Blocks == nil {
							t.Fatal("historical text carries no blocks")
						}
						checkBlocks(*answer.Blocks)
					}
				case "blocks-at-cut":
					checkBlocks(apitest.DecodeBody[[]model.ArtifactBlock](t, response))
				case "pinned-block":
					node := apitest.DecodeBody[model.GraphReferences](t, response).Node
					if node.BlockID != "assemble" || node.Pin == nil || node.Pin.Ref != pinnedRef ||
						node.Pin.Version != 1 || node.Pin.State != "changed" || !strings.Contains(node.Text, newBody) {
						t.Fatalf("read lost the pin or current identity of the same task: %+v", node)
					}
					checkText(node.Pin.Text)
				case "pinned-reference-target":
					targets := apitest.DecodeBody[displaymodel.ReferenceTargets](t, response).Targets
					if len(targets) != 3 || targets[0].Ref != pinnedRef || targets[0].Gone || targets[0].Pin == nil {
						t.Fatalf("read lost the address of the pinned task: %+v", targets)
					}
					checkText(targets[0].Pin.Text)
					for _, target := range targets[1:] {
						if seesPrivate {
							if target.Gone || target.Name == "" {
								t.Errorf("the accessible producer target lost its details: %+v", target)
							}
						} else if !target.Gone || target.Name != "" || target.Status != "" || target.Pin != nil {
							t.Errorf("the inaccessible producer target adds details: %+v", target)
						}
					}
					if seesPrivate && (targets[2].Name != testserver.PrivatePlanTitle || targets[2].Status != testserver.PrivatePlanState) {
						t.Errorf("the accessible producer issue = %+v, want its title and state", targets[2])
					}
				}
				testserver.AssertPrivatePlanDetailsHidden(t, response.Body.String(), seesPrivate)
			})
		}
	}
	if !t.Run("before-privacy-change", func(t *testing.T) { checkReads(t, apitest.ScopedToken, true) }) {
		return
	}
	rig.MakePrivate(t)
	testserver.SettleServed(t, rig.Served)
	apitest.RequireTaken(t, "outsider can no longer read the producer",
		rig.Send(t, apitest.ScopedToken, http.MethodGet, producerPath, nil), http.StatusNotFound)
	apitest.RequireTaken(t, "reader with access can still read the producer",
		rig.Send(t, apitest.NamingToken, http.MethodGet, producerPath, nil), http.StatusOK)
	t.Run("authorized-after-privacy-change", func(t *testing.T) { checkReads(t, apitest.NamingToken, true) })
	t.Run("outsider-after-privacy-change", func(t *testing.T) { checkReads(t, apitest.ScopedToken, false) })
	t.Run("current-block-in-pinned-read", func(t *testing.T) {
		const currentBody = "Recombine both inputs for a later delivery."
		typedIssue := "dispatch://" + producer + `"`
		latest := apitest.UploadDocument(t, rig.Handler, owner, "plan.md",
			introduction+"\n\n"+fmt.Sprintf(task, privateRef+" "+publicRef, producer, currentBody))
		if latest.Artifact.ID != plan.ID || latest.Version.Number != 3 {
			t.Fatalf("the third upload answered artifact %s version %d, want %s version 3",
				latest.Artifact.ID, latest.Version.Number, plan.ID)
		}
		apitest.RequireIndexedAt(t, rig.Database, plan.ID, 3)
		for _, reader := range []struct {
			name, token string
			seesPrivate bool
		}{
			{"authorized", apitest.NamingToken, true},
			{"outsider", apitest.ScopedToken, false},
		} {
			t.Run(reader.name, func(t *testing.T) {
				request := rig.Caller.Presenting(t, http.MethodGet,
					"/api/v1/references?view=node&to="+url.QueryEscape(pinnedRef), reader.token, nil)
				request.Header.Set("Dispatch-Trees", "1")
				response := rig.Serve(request)
				apitest.RequireTaken(t, "read current and saved text beside the pin", response, http.StatusOK)
				node := apitest.DecodeBody[graph.GraphReferencesReadForTest](t, response).Node
				if node.BlockID != "assemble" || node.Pin == nil || node.Pin.Ref != pinnedRef ||
					node.Pin.Version != 1 || node.Pin.State != "changed" {
					t.Fatalf("current read changed the saved pin's identity: %s", response.Body)
				}
				for _, part := range []struct{ name, text, body string }{
					{"current text", node.Text, currentBody},
					{"current tree", string(node.TextTree), currentBody},
					{"pinned text", node.Pin.Text, oldBody},
					{"pinned tree", string(node.Pin.TextTree), oldBody},
				} {
					if !strings.Contains(part.text, part.body) || !strings.Contains(part.text, publicRef) {
						t.Errorf("%s lost the body or visible dependency: %s", part.name, part.text)
					}
					if !strings.Contains(part.text, privateRef) {
						t.Errorf("%s lost the typed pointer %q: %s", part.name, privateRef, part.text)
					}
					if !strings.Contains(part.text, typedIssue) {
						t.Errorf("%s lost the typed issue attribute: %s", part.name, part.text)
					}
					testserver.AssertPrivatePlanDetailsHidden(t, part.text, reader.seesPrivate)
				}
			})
		}
	})
}

//nolint:paralleltest // the document writer's staged schema setting is process-wide.
func TestCurrentBlockAndSearchPreserveANowPrivatePlanBinding(t *testing.T) {
	t.Cleanup(pmdoc.CreateStagedForTest())
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{Settle: time.Hour, SearchAddedIssues: true})
	rig.Database.TextVersionsReachMargin = apitest.AsOfReachMargin
	producer := testserver.PrivatePlanProducer(t, rig, "private-material")
	public := rig.Issue(t, apitest.BrokerTestProject, "Public producer for the search fixture", nil)
	consumer := rig.Issue(t, apitest.BrokerTestProject, "Public document with historical search terms", nil)
	testserver.CreateIssueDocument(t, rig.Handler, public, "plan.md",
		":::plan_task{#public-material role=\"implementer\"}\nPrepare the second input.\n:::\n")
	privateRef := "dispatch://" + producer + "/artifact/plan-md#b-private-material"
	publicRef := "dispatch://" + public + "/artifact/plan-md#b-public-material"
	const oldBody = "Record the orrery ledger before assembly."
	const oldWords = "ledger before assembly."
	const currentBody = "Use the newer checklist before delivery."
	const task = ":::plan_task{#make role=\"implementer\" needs=\"%s %s\" issue=\"dispatch://%s\"}\n%s\n:::\n"
	owner := "/api/v1/issues/" + consumer
	plan := testserver.CreateIssueDocument(t, rig.Handler, consumer, "plan.md", fmt.Sprintf(task, privateRef, publicRef, producer, oldBody))
	testserver.SettleServed(t, rig.Served)
	cut := apitest.DatabaseCut(t, rig.Database)
	apitest.AwaitDatabasePast(t, rig.Database, cut.Time())
	updated := apitest.UploadDocument(t, rig.Handler, owner, "plan.md", fmt.Sprintf(task, privateRef, publicRef, producer, currentBody))
	if updated.Artifact.ID != plan.ID || updated.Version.Number != 2 {
		t.Fatalf("the second upload answered artifact %s version %d, want %s version 2",
			updated.Artifact.ID, updated.Version.Number, plan.ID)
	}
	apitest.RequireIndexedAt(t, rig.Database, plan.ID, 2)
	testserver.SettleServed(t, rig.Served)
	apitest.FillTextVersionsPast(t, rig.Database, cut)

	producerPath := "/api/v1/issues/" + producer
	apitest.RequireTaken(t, "outsider can initially read the producer",
		rig.Send(t, apitest.ScopedToken, http.MethodGet, producerPath, nil), http.StatusOK)
	blockRef := "dispatch://" + consumer + "/artifact/plan-md#b-make"
	blockPath := "/api/v1/references?view=node&to=" + url.QueryEscape(blockRef)
	searchPath := testserver.WithAsOf(t, "/api/v1/search/results?q=orrery&kind=document&keywords_only=true", cut)
	check := func(t *testing.T, token string, seesPrivate bool) {
		t.Helper()
		checkText := func(t *testing.T, name, text, body string) {
			t.Helper()
			if !strings.Contains(text, body) || !strings.Contains(text, publicRef) {
				t.Errorf("%s lost the intended body or visible dependency: %s", name, text)
			}
			if !strings.Contains(text, privateRef) {
				t.Errorf("%s lost the typed pointer %q: %s", name, privateRef, text)
			}
			if !strings.Contains(html.UnescapeString(text), "dispatch://"+producer+`"`) {
				t.Errorf("%s lost the typed issue attribute: %s", name, text)
			}
			testserver.AssertPrivatePlanDetailsHidden(t, text, seesPrivate)
		}
		t.Run("unpinned-current-block", func(t *testing.T) {
			request := rig.Caller.Presenting(t, http.MethodGet, blockPath, token, nil)
			request.Header.Set("Dispatch-Trees", "1")
			response := rig.Serve(request)
			apitest.RequireTaken(t, "read the unpinned current block", response, http.StatusOK)
			node := apitest.DecodeBody[graph.GraphReferencesReadForTest](t, response).Node
			testserver.AssertPrivatePlanDetailsHidden(t, response.Body.String(), seesPrivate)
			if node.Ref != blockRef || node.BlockID != "make" || node.Pin != nil {
				t.Fatalf("read changed the current block's identity: %s", response.Body)
			}
			checkText(t, "current block text", node.Text, currentBody)
			checkText(t, "current block tree", string(node.TextTree), currentBody)
		})
		t.Run("past-search", func(t *testing.T) {
			request := rig.Caller.Presenting(t, http.MethodGet, searchPath, token, nil)
			request.Header.Set("Dispatch-Trees", "1")
			response := rig.Serve(request)
			apitest.RequireTaken(t, "search for the public document at the cut", response, http.StatusOK)
			testserver.AssertPrivatePlanDetailsHidden(t, response.Body.String(), seesPrivate)
			if got := response.Header().Get(contracts.DispatchAsOfHeader); got != cut.String() {
				t.Fatalf("search cut = %q, want %q", got, cut.String())
			}
			answer := apitest.DecodeBody[displaymodel.SearchResponse](t, response)
			if len(answer.Results) != 1 || answer.Results[0].ID != plan.ID || answer.Results[0].Kind != "document" {
				t.Fatalf("the historical search did not find the one published document %s: %s", plan.ID, response.Body)
			}
			hit := answer.Results[0]
			checkText(t, "historical search snippet", hit.Snippet, oldWords)
			checkText(t, "historical search snippet tree", string(hit.SnippetTree), oldWords)
		})
		t.Run("current-search", func(t *testing.T) {
			request := rig.Caller.Presenting(t, http.MethodGet,
				"/api/v1/search/results?q=newer&kind=document&keywords_only=true", token, nil)
			request.Header.Set("Dispatch-Trees", "1")
			response := rig.Serve(request)
			apitest.RequireTaken(t, "search for the current public document", response, http.StatusOK)
			testserver.AssertPrivatePlanDetailsHidden(t, response.Body.String(), seesPrivate)
			if got := response.Header().Get(contracts.DispatchAsOfHeader); got != "" {
				t.Fatalf("current search answered as of %q", got)
			}
			answer := apitest.DecodeBody[displaymodel.SearchResponse](t, response)
			if len(answer.Results) != 1 || answer.Results[0].ID != plan.ID || answer.Results[0].Kind != "document" {
				t.Fatalf("the current search did not find the one published document %s: %s", plan.ID, response.Body)
			}
			hit := answer.Results[0]
			checkText(t, "current search snippet", hit.Snippet, "checklist before delivery.")
			checkText(t, "current search snippet tree", string(hit.SnippetTree), "checklist before delivery.")
		})
		t.Run("current-issue-search", func(t *testing.T) {
			request := rig.Caller.Presenting(t, http.MethodGet,
				"/api/v1/search/results?q=newer&keywords_only=true", token, nil)
			request.Header.Set("Dispatch-Trees", "1")
			response := rig.Serve(request)
			apitest.RequireTaken(t, "search for the issue and its matching plan", response, http.StatusOK)
			testserver.AssertPrivatePlanDetailsHidden(t, response.Body.String(), seesPrivate)
			answer := apitest.DecodeBody[displaymodel.SearchResponse](t, response)
			issueHit := apitest.SearchResultOf(answer, "issue", consumer)
			if issueHit == nil || apitest.SearchResultOf(answer, "document", plan.ID) == nil {
				t.Fatalf("search must return issue %s and matching plan %s on one page: %s", consumer, plan.ID, response.Body)
			}
			checkText(t, "issue's borrowed snippet", issueHit.Snippet, "checklist before delivery.")
			checkText(t, "issue's borrowed snippet tree", string(issueHit.SnippetTree), "checklist before delivery.")
		})
	}
	t.Run("before-privacy-change", func(t *testing.T) { check(t, apitest.ScopedToken, true) })
	rig.MakePrivate(t)
	testserver.SettleServed(t, rig.Served)
	apitest.RequireTaken(t, "outsider can no longer read the producer",
		rig.Send(t, apitest.ScopedToken, http.MethodGet, producerPath, nil), http.StatusNotFound)
	apitest.RequireTaken(t, "reader with access can still read the producer",
		rig.Send(t, apitest.NamingToken, http.MethodGet, producerPath, nil), http.StatusOK)
	t.Run("authorized-after-privacy-change", func(t *testing.T) { check(t, apitest.NamingToken, true) })
	t.Run("outsider-after-privacy-change", func(t *testing.T) { check(t, apitest.ScopedToken, false) })
}

//nolint:paralleltest // the document writer's staged schema setting is process-wide.
func TestSavingAReadPlanKeepsANeedItsReaderMayNotSee(t *testing.T) {
	t.Cleanup(pmdoc.CreateStagedForTest())
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{Settle: time.Hour})
	producer := testserver.PrivatePlanProducer(t, rig, "private-input")
	public := rig.Issue(t, apitest.BrokerTestProject, "Visible producer for the saved plan", nil)
	testserver.CreateIssueDocument(t, rig.Handler, public, "plan.md",
		":::plan_task{#public-input role=\"implementer\"}\nPrepare a public input.\n:::\n")
	needs := "dispatch://" + producer + "/artifact/plan-md#b-private-input dispatch://" + public + "/artifact/plan-md#b-public-input"
	const oldLine = "The delivery starts on Monday."
	const newLine = "The delivery starts on Tuesday."

	callers := []struct{ name, token, project string }{
		{"authorized", apitest.NamingToken, apitest.PrivateTestProject},
		{"outsider", apitest.ScopedToken, apitest.BrokerTestProject},
	}
	consumers := make([]string, len(callers))
	plans := make([]model.Artifact, len(callers))
	for i := range callers {
		consumers[i] = rig.Issue(t, apitest.BrokerTestProject, "Consumer whose plan is saved again", nil)
		plans[i] = testserver.CreateIssueDocument(t, rig.Handler, consumers[i], "plan.md",
			oldLine+"\n\n:::plan_task{#assemble role=\"implementer\" needs=\""+needs+"\" issue=\"dispatch://"+producer+"\"}\nAssemble the inputs.\n:::\n")
	}
	testserver.SettleServed(t, rig.Served)
	rig.MakePrivate(t)
	producerPath := "/api/v1/issues/" + producer
	apitest.RequireTaken(t, "the outsider may not read the producer",
		rig.Send(t, apitest.ScopedToken, http.MethodGet, producerPath, nil), http.StatusNotFound)
	apitest.RequireTaken(t, "the authorized caller reads the producer",
		rig.Send(t, apitest.NamingToken, http.MethodGet, producerPath, nil), http.StatusOK)

	answers := make([]string, len(callers))
	for i, caller := range callers {
		t.Run(caller.name, func(t *testing.T) {
			read := rig.Send(t, caller.token, http.MethodGet, "/api/v2/artifacts/"+plans[i].ID+"?include=text", nil)
			apitest.RequireTaken(t, "read the live plan", read, http.StatusOK)
			live := apitest.DecodeBody[documentkit.ArtifactTextForTest](t, read)
			if strings.Count(live.Markdown, oldLine) != 1 {
				t.Fatalf("the live plan holds %q other than once: %s", oldLine, live.Markdown)
			}
			saved := rig.Send(t, caller.token, http.MethodPost, "/api/v2/issues/"+consumers[i]+"/artifacts", map[string]any{
				"name": "plan.md", "content": strings.Replace(live.Markdown, oldLine, newLine, 1),
				"precondition": map[string]any{"document": live.Token},
			})
			apitest.RequireTaken(t, "save the whole plan", saved, http.StatusCreated)
			answer := apitest.DecodeBody[map[string]json.RawMessage](t, saved)
			uploaded := apitest.DecodeBody[documents.ArtifactUploadResponseForTest](t, saved)
			for j, author := range uploaded.Version.Authors {
				if author.Kind == "session" && author.ID == apitest.BrokerTestSession {
					if author.Project == nil || *author.Project != caller.project {
						t.Errorf("the saved version's author project = %v, want %q", author.Project, caller.project)
					}
					uploaded.Version.Authors[j].Project = nil
				}
			}
			var err error
			if answer["version"], err = json.Marshal(uploaded.Version); err != nil {
				t.Fatal(err)
			}
			body, err := json.Marshal(answer)
			if err != nil {
				t.Fatal(err)
			}
			answers[i] = strings.NewReplacer(consumers[i], "<issue>", plans[i].ID, "<document>").Replace(string(body))
			answers[i] = readerTimePattern.ReplaceAllString(answers[i], "<time>")
			answers[i] = readerEventIDsPattern.ReplaceAllString(answers[i], `"event_ids":["<event>"]`)

			stored := rig.Send(t, apitest.NamingToken, http.MethodGet, "/api/v2/artifacts/"+plans[i].ID+"/versions/2?include=blocks", nil)
			apitest.RequireTaken(t, "read the saved version", stored, http.StatusOK)
			version := apitest.DecodeBody[apitest.VersionBlocksAnswer](t, stored)
			if !strings.Contains(version.Markdown, newLine) || strings.Contains(version.Markdown, oldLine) {
				t.Errorf("the save did not change the line: %s", version.Markdown)
			}
			attributes := blockAttributes(apitest.OnlyBlock(t, version, "plan_task"))
			if attributes["needs"] != needs || attributes["issue"] != "dispatch://"+producer {
				t.Errorf("the saved task needs %q and names issue %q, want %q and the producer %s",
					attributes["needs"], attributes["issue"], needs, producer)
			}
			refused := rig.Send(t, caller.token, http.MethodPost, "/api/v2/issues/"+consumers[i]+"/artifacts", map[string]any{
				"name": "plan.md", "content": strings.Replace(live.Markdown, oldLine, "A stale writer changes the date.", 1),
				"precondition": map[string]any{"document": live.Token},
			})
			if code, _ := testserver.RefusalOf(t, refused); refused.Code != http.StatusConflict || code != "PRECONDITION_FAILED" {
				t.Errorf("save with the old document token = %d %s, want 409 PRECONDITION_FAILED", refused.Code, refused.Body)
			}
			current := rig.Send(t, apitest.NamingToken, http.MethodGet, "/api/v2/artifacts/"+plans[i].ID+"?include=text", nil)
			apitest.RequireTaken(t, "read after the refused save", current, http.StatusOK)
			if text := apitest.DecodeBody[documentkit.ArtifactTextForTest](t, current).Markdown; text != version.Markdown {
				t.Errorf("the refused save changed the document: %s", text)
			}
		})
	}
	if answers[0] != answers[1] {
		t.Errorf("one save is answered in two ways:\n%s: %s\n%s: %s", callers[0].name, answers[0], callers[1].name, answers[1])
	}
}

//nolint:paralleltest // the document writer's staged schema setting is process-wide.
func TestCurrentDocumentReadsPreserveANowPrivatePlanBinding(t *testing.T) {
	t.Cleanup(pmdoc.CreateStagedForTest())
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{Settle: time.Hour})
	const privateTask = "umbraflint-seaquis"
	producer := testserver.PrivatePlanProducer(t, rig, privateTask)
	public := rig.Issue(t, apitest.BrokerTestProject, "Visible producer for the live document", nil)
	consumer := rig.Issue(t, apitest.BrokerTestProject, "Live document and companion", nil)
	testserver.CreateIssueDocument(t, rig.Handler, public, "plan.md",
		":::plan_task{#public-input role=\"implementer\"}\nPrepare a public input.\n:::\n")
	privateRef := "dispatch://" + producer + "/artifact/plan-md#b-" + privateTask
	publicRef := "dispatch://" + public + "/artifact/plan-md#b-public-input"
	const intro = "The current delivery plan is public."
	const body = "Inspect the juniper copper rivets."
	const siblingBody = "The companion document stays visible."
	plan := testserver.CreateIssueDocument(t, rig.Handler, consumer, "plan.md",
		intro+"\n\n:::plan_task{#assemble role=\"implementer\" needs=\""+privateRef+" "+publicRef+"\" issue=\"dispatch://"+producer+"\"}\n"+body+"\n:::\n")
	sibling := testserver.CreateIssueDocument(t, rig.Handler, consumer, "notes.md",
		":::requirement{#companion}\n"+siblingBody+"\n:::\n")
	testserver.SettleServed(t, rig.Served)

	type liveDocument struct {
		ID        string                 `json:"id"`
		Markdown  *string                `json:"markdown"`
		Tree      json.RawMessage        `json:"markdown_tree"`
		Token     string                 `json:"token"`
		Version   *int                   `json:"version"`
		Unsettled *bool                  `json:"unsettled"`
		Blocks    *[]model.ArtifactBlock `json:"blocks"`
	}
	v1 := "/api/v1/artifacts/" + plan.ID
	v2 := "/api/v2/artifacts/" + plan.ID
	bulk := "/api/v2/issues/" + consumer + "/artifacts"
	reads := []struct {
		name, target                                      string
		markdown, blocks, asks, list, standaloneBlockList bool
	}{
		{name: "single-text", target: v1 + "/text", markdown: true},
		{name: "single-text-with-blocks", target: v1 + "/text?blocks=true", markdown: true, blocks: true, asks: true},
		{name: "single-blocks", target: v1 + "/blocks", blocks: true, standaloneBlockList: true},
		{name: "single-v2-text-with-blocks", target: v2 + "?include=text,blocks", markdown: true, blocks: true},
		{name: "bulk-text", target: bulk + "?include=text", markdown: true, list: true},
		{name: "bulk-text-with-blocks", target: bulk + "?include=text,blocks", markdown: true, blocks: true, asks: true, list: true},
		{name: "bulk-blocks", target: bulk + "?include=blocks", blocks: true, list: true},
	}
	var documentToken, taskToken string
	checkReads := func(t *testing.T, token string, seesPrivate bool) {
		t.Helper()
		for _, read := range reads {
			t.Run(read.name, func(t *testing.T) {
				request := rig.Caller.Presenting(t, http.MethodGet, read.target, token, nil)
				if read.asks {
					request.Header.Set(contracts.DispatchAsksHeader, "1")
				}
				if read.markdown {
					request.Header.Set("Dispatch-Trees", "1")
				}
				response := rig.Serve(request)
				apitest.RequireTaken(t, "read the current document", response, http.StatusOK)
				var document liveDocument
				switch {
				case read.list:
					items := apitest.DecodeBody[core.PageForTest[liveDocument]](t, response).Items
					planIndex := slices.IndexFunc(items, func(item liveDocument) bool { return item.ID == plan.ID })
					siblingIndex := slices.IndexFunc(items, func(item liveDocument) bool { return item.ID == sibling.ID })
					if planIndex < 0 || siblingIndex < 0 {
						t.Fatalf("bulk response needs both requested documents: %s", response.Body)
					}
					other := items[siblingIndex]
					if read.markdown && (other.Markdown == nil || !strings.Contains(*other.Markdown, siblingBody)) {
						t.Errorf("the bulk response changed the companion text: %s", response.Body)
					}
					if read.blocks && (other.Blocks == nil || !slices.ContainsFunc(*other.Blocks, func(block model.ArtifactBlock) bool {
						return block.ID == "companion" && block.Type == "requirement"
					})) {
						t.Errorf("the bulk response lost the companion block: %s", response.Body)
					}
					document = items[planIndex]
				case read.standaloneBlockList:
					blocks := apitest.DecodeBody[[]model.ArtifactBlock](t, response)
					document.Blocks = &blocks
				default:
					document = apitest.DecodeBody[liveDocument](t, response)
				}
				checkText := func(part, text string) {
					t.Helper()
					for _, expected := range []string{intro, body, publicRef, privateRef, "dispatch://" + producer + `"`} {
						if !strings.Contains(text, expected) {
							t.Errorf("%s lost %q: %s", part, expected, text)
						}
					}
				}
				if read.markdown {
					if document.Markdown == nil || document.Version == nil || *document.Version != 1 ||
						document.Unsettled == nil || *document.Unsettled {
						t.Fatalf("read lost the current saved document version: %s", response.Body)
					}
					if documentToken == "" && seesPrivate {
						documentToken = document.Token
					}
					if documentToken == "" || document.Token != documentToken {
						t.Errorf("current document token = %q, want %q", document.Token, documentToken)
					}
					checkText("markdown", *document.Markdown)
					checkText("display tree", string(document.Tree))
				} else if document.Markdown != nil {
					t.Error("the blocks-only read unexpectedly carries markdown")
				}
				if read.blocks {
					if document.Blocks == nil {
						t.Fatal("the current read carries no blocks")
					}
					block := apitest.OnlyBlock(t, apitest.VersionBlocksAnswer{Blocks: document.Blocks}, "plan_task")
					attrs := blockAttributes(block)
					wantNeeds := privateRef + " " + publicRef
					if taskToken == "" && seesPrivate {
						taskToken = block.Token
					}
					if block.ID != "assemble" || taskToken == "" || block.Token != taskToken ||
						attrs["role"] != "implementer" || attrs["needs"] != wantNeeds || attrs["issue"] != "dispatch://"+producer {
						t.Errorf("current plan task = %+v, want assemble with its original token, role implementer and needs %q", block, wantNeeds)
					}
					if markdown := document.Markdown; markdown != nil && (block.From < 0 || block.To > len(*markdown) ||
						block.From >= block.To || !strings.Contains((*markdown)[block.From:block.To], body)) {
						t.Errorf("the task range [%d,%d) does not cover its body in the returned Markdown", block.From, block.To)
					}
				}
				testserver.AssertPrivatePlanDetailsHidden(t, response.Body.String(), seesPrivate)
			})
		}
	}
	producerPath := "/api/v1/issues/" + producer
	apitest.RequireTaken(t, "outsider can initially read the producer",
		rig.Send(t, apitest.ScopedToken, http.MethodGet, producerPath, nil), http.StatusOK)
	t.Run("before-privacy-change", func(t *testing.T) { checkReads(t, apitest.ScopedToken, true) })
	rig.MakePrivate(t)
	apitest.RequireTaken(t, "outsider can no longer read the producer",
		rig.Send(t, apitest.ScopedToken, http.MethodGet, producerPath, nil), http.StatusNotFound)
	apitest.RequireTaken(t, "reader with access can still read the producer",
		rig.Send(t, apitest.NamingToken, http.MethodGet, producerPath, nil), http.StatusOK)
	t.Run("authorized-after-privacy-change", func(t *testing.T) { checkReads(t, apitest.NamingToken, true) })
	t.Run("outsider-after-privacy-change", func(t *testing.T) { checkReads(t, apitest.ScopedToken, false) })
}

//nolint:paralleltest // the document writer's staged schema setting is process-wide.
func TestSearchFindsAPlanByItsTypedNeedForEveryReader(t *testing.T) {
	t.Cleanup(pmdoc.CreateStagedForTest())
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{Settle: time.Hour})
	rig.Database.TextVersionsReachMargin = apitest.AsOfReachMargin
	producer := rig.Issue(t, apitest.PrivateTestProject, "Input for the indexed plan", nil)
	consumer := rig.Issue(t, apitest.BrokerTestProject, "Plan and prose searched together", nil)
	const earlier, later = "umbraflint", "seaquist"
	const visible = "Inspect the juniper copper rivets."
	testserver.CreateIssueDocument(t, rig.Handler, producer, "plan.md",
		":::plan_task{#"+earlier+" role=\"implementer\"}\nPrepare the input.\n:::\n\n"+
			":::plan_task{#"+later+" role=\"implementer\"}\nPrepare it again.\n:::\n")
	ref := "dispatch://" + producer + "/artifact/plan-md#b-"
	needing := func(task string) string {
		return ":::plan_task{#assemble role=\"implementer\" needs=\"" + ref + task + "\"}\n" + visible + "\n:::\n"
	}
	plan := testserver.CreateIssueDocument(t, rig.Handler, consumer, "plan.md", needing(earlier))
	prose := testserver.CreateIssueDocument(t, rig.Handler, consumer, "notes.md", "The recorded word is "+earlier+".")
	testserver.SettleServed(t, rig.Served)
	cut := apitest.DatabaseCut(t, rig.Database)
	apitest.AwaitDatabasePast(t, rig.Database, cut.Time())
	apitest.UploadDocument(t, rig.Handler, "/api/v1/issues/"+consumer, "plan.md", needing(later))
	testserver.SettleServed(t, rig.Served)
	apitest.FillTextVersionsPast(t, rig.Database, cut)
	readsPlan := func(t *testing.T, token string) {
		t.Helper()
		for _, probe := range []struct {
			phrase string
			past   bool
			want   []string
		}{
			{phrase: earlier, past: true, want: []string{plan.ID, prose.ID}},
			{phrase: earlier, want: []string{prose.ID}},
			{phrase: later, past: true},
			{phrase: later, want: []string{plan.ID}},
			{phrase: "juniper copper rivets", past: true, want: []string{plan.ID}},
			{phrase: "juniper copper rivets", want: []string{plan.ID}},
		} {
			path := "/api/v1/search/results?" + url.Values{
				"q": {strconv.Quote(probe.phrase)}, "kind": {"document"},
				"project": {apitest.BrokerTestProject}, "keywords_only": {"true"},
			}.Encode()
			if probe.past {
				path = testserver.WithAsOf(t, path, cut)
			}
			response := rig.Send(t, token, http.MethodGet, path, nil)
			apitest.RequireTaken(t, "search the public documents", response, http.StatusOK)
			answer := apitest.DecodeBody[displaymodel.SearchResponse](t, response)
			var found []string
			for _, result := range answer.Results {
				found = append(found, result.ID)
			}
			slices.Sort(found)
			slices.Sort(probe.want)
			if answer.Total != len(probe.want) || answer.Reachable != len(probe.want) || !slices.Equal(found, probe.want) {
				t.Errorf("search for %q (past %t) returned total %d, reachable %d and documents %v, want %v",
					probe.phrase, probe.past, answer.Total, answer.Reachable, found, probe.want)
			}
		}
	}
	t.Run("before-privacy-change", func(t *testing.T) { readsPlan(t, apitest.ScopedToken) })
	rig.MakePrivate(t)
	producerPath := "/api/v1/issues/" + producer
	apitest.RequireTaken(t, "outsider can no longer read the producer",
		rig.Send(t, apitest.ScopedToken, http.MethodGet, producerPath, nil), http.StatusNotFound)
	apitest.RequireTaken(t, "authorized reader can still read the producer",
		rig.Send(t, apitest.NamingToken, http.MethodGet, producerPath, nil), http.StatusOK)
	t.Run("outsider-after-privacy-change", func(t *testing.T) { readsPlan(t, apitest.ScopedToken) })
	t.Run("authorized-after-privacy-change", func(t *testing.T) {
		readsPlan(t, apitest.NamingToken)
		document := rig.Send(t, apitest.NamingToken, http.MethodGet, "/api/v2/artifacts/"+plan.ID+"/versions/1", nil)
		apitest.RequireTaken(t, "read the authorized binding", document, http.StatusOK)
		if markdown := apitest.DecodeBody[apitest.VersionBlocksAnswer](t, document).Markdown; !strings.Contains(markdown, ref+earlier) {
			t.Fatalf("authorized plan read lost the original binding %q", ref+earlier)
		}
	})
}
