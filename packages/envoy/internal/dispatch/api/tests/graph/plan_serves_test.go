//go:build testhooks

package graph_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/documentkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/text"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/workflowstore"
)

// A plan task's serves names a requirement of its own issue's conversation tree, or of an issue
// above it, beside a requirement block, and the document keeps the address as written. This build
// refuses a write that adds such an address; the test switch for staged writes
// (pmdoc.CreateStagedForTest) lets it, as the next release will. The issue above may be another
// project's, as for a requirement block, and then the writer must be able to read it. A requirement
// of an issue that is not above, also of another project, one of an issue under it, one no node
// holds, one that is deleted and one of an issue above that the writer may not read are refused in
// the same words, which name the address and the issue. A task's citations of the spec
// read past the node and keep the block. With the switch off again, a pointer the same task already
// holds stands, also once its requirement is deleted.
//
//nolint:paralleltest // this test toggles the process-wide staged-write setting.
func TestAPlanTaskServesARequirementOfItsOwnIssuesConversationTree(t *testing.T) {
	rig := newNodeOperationsRig(t)
	ours := rig.requirement("alice", rig.source())
	requirementOf := func(issue string) string {
		t.Helper()
		source := "dispatch://" + issue + "/message/" + rig.item("message", "/api/v1/issues/"+issue+"/messages",
			map[string]any{"body": "Every write keeps its order."}, "alice")
		response := rig.sendTo(issue, "alice", map[string]any{"op": "create", "kind": "requirement", "text": "Writes keep their order.", "under": source})
		if response.Code != http.StatusOK {
			t.Fatalf("a requirement of %s: status=%d body=%s", issue, response.Code, response.Body.String())
		}
		return apitest.DecodeBody[nodeOperationsAnswer](t, response).Nodes[0].Address
	}
	newIssue := func(body map[string]string) *httptest.ResponseRecorder {
		t.Helper()
		return apitest.DispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/issues", body, "alice")
	}
	keyOf := func(response *httptest.ResponseRecorder) string {
		t.Helper()
		return apitest.DecodeBody[struct{ Key string }](t, response).Key
	}
	sibling := keyOf(apitest.WantStatus(t, "another issue of the project",
		newIssue(map[string]string{"project": "TREE", "title": "Another tree", "spec": "Another spec.\n"}), http.StatusCreated))
	child := keyOf(apitest.WantStatus(t, "an issue under it",
		newIssue(map[string]string{"project": "TREE", "title": "A tree under it", "spec": "Its spec.\n", "parent": rig.issue}), http.StatusCreated))
	elsewhere := apitest.CreateInteractionIssue(t, rig.handler, "ELSE", "A tree of another project", "Its spec.\n")
	above := requirementOf(elsewhere.Key)
	across := keyOf(apitest.WantStatus(t, "an issue under one of another project",
		newIssue(map[string]string{"project": "TREE", "title": "A tree under another project's", "spec": "Its spec.\n", "parent": elsewhere.Key}), http.StatusCreated))
	deleted := rig.requirement("alice", rig.source())
	rig.write("delete a requirement", "alice", nodeOp("delete", deleted))

	block := "dispatch://" + rig.issue + "/artifact/work-md#b-r1"
	work := func(serves ...string) string {
		return ":::requirement{#r1}\nA requirement of the document.\n:::\n\n" + apitest.PlanTaskServing("t1", strings.Join(serves, " "))
	}
	uploadAs := func(login, issue, markdown string) *httptest.ResponseRecorder {
		t.Helper()
		documents := "/api/v1/issues/" + issue + "/artifacts"
		return apitest.DispatchRequest(t, rig.handler, http.MethodPost, documents, map[string]any{
			"name": "work.md", "content": markdown, "precondition": apitest.UploadBaseNamed(t, rig.handler, documents, "work.md"),
		}, login)
	}
	upload := func(markdown string) *httptest.ResponseRecorder {
		t.Helper()
		return uploadAs("alice", rig.issue, markdown)
	}
	refused := func(name string, response *httptest.ResponseRecorder, words ...string) string {
		t.Helper()
		answer := apitest.DecodeBody[apitest.ApiErrorBody](t, response)
		if response.Code != http.StatusBadRequest || answer.Code != "INVALID_MARKDOWN" {
			t.Fatalf("%s: status=%d code=%s (%s), want 400 INVALID_MARKDOWN", name, response.Code, answer.Code, answer.Error)
		}
		for _, word := range append([]string{`"serves"`}, words...) {
			if !strings.Contains(answer.Error, word) {
				t.Errorf("%s is refused with %q, want it to name %s", name, answer.Error, word)
			}
		}
		return answer.Error
	}

	refused("a write that adds a requirement of the issue's tree while this build only reads one", upload(work(block, ours.Address)),
		ours.Address, "this Dispatch build reads but cannot introduce")

	restore := pmdoc.CreateStagedForTest()
	t.Cleanup(restore)
	words := map[string]string{}
	for name, address := range map[string]string{
		"a requirement of another issue":     requirementOf(sibling),
		"a requirement of an issue under it": requirementOf(child),
		"a requirement of another project":   above,
		"a requirement no node holds":        "dispatch://requirement/" + uuid.NewString(),
		"a deleted requirement":              deleted.Address,
	} {
		said := refused("a plan task serving "+name, upload(work(block, address)), address, rig.issue)
		words[name] = strings.ReplaceAll(said, address, "<address>")
	}
	for name, said := range words {
		if said != words["a requirement no node holds"] {
			t.Errorf("%s is refused with %q, want the words a requirement no node holds is refused with, %q", name, said, words["a requirement no node holds"])
		}
	}

	apitest.WantStatus(t, "a plan task serving a requirement block and a requirement of the issue's tree", upload(work(block, ours.Address)), http.StatusCreated)
	var artifact string
	var version int
	if err := rig.database.Pool.QueryRow(context.Background(), `
		select a.id::text, max(v.number) from artifacts a join artifact_versions v on v.artifact_id = a.id
		where a.issue_key = $1 and a.slug = 'work-md' group by a.id`, rig.issue).Scan(&artifact, &version); err != nil {
		t.Fatalf("read work.md: %v", err)
	}
	read := apitest.DecodeBody[documentkit.ArtifactText](t, apitest.WantStatus(t, "read work.md",
		apitest.DispatchRequest(t, rig.handler, http.MethodGet, "/api/v1/artifacts/"+artifact+"/text", nil, "alice"), http.StatusOK))
	if want := `serves="` + block + " " + ours.Address + `"`; !strings.Contains(read.Markdown, want) {
		t.Errorf("work.md reads %s, want it to hold %s", read.Markdown, want)
	}
	cited, err := core.ReadTaskSpecCitations(context.Background(), rig.database.Pool, workflowstore.PlanDocument{ArtifactID: artifact, Version: version})
	if err != nil {
		t.Fatalf("read the citations of work.md: %v", err)
	}
	if got := cited["t1"]; len(got) != 1 || !slices.ContainsFunc(got, func(ref text.Ref) bool { return ref.Block == "r1" }) {
		t.Errorf("the citations of t1 = %+v, want the requirement block alone", got)
	}

	apitest.WantStatus(t, "a plan of the issue under it serving a requirement of the issue's tree",
		uploadAs("alice", child, apitest.PlanTaskServing("t1", ours.Address)), http.StatusCreated)
	apitest.WantStatus(t, "a new issue two levels under it whose spec serves a requirement of the issue's tree",
		newIssue(map[string]string{"project": "TREE", "title": "A tree two levels under it", "spec": apitest.PlanTaskServing("t1", ours.Address), "parent": child}), http.StatusCreated)
	apitest.WantStatus(t, "a plan serving a requirement of the issue above, which is another project's",
		uploadAs("bob", across, apitest.PlanTaskServing("t1", above)), http.StatusCreated)
	apitest.SeedExec(t, rig.database, "make the other project alice's own", `update projects set owner = 'alice', visibility = 'private' where key = 'ELSE'`)
	apitest.WantStatus(t, "one whose writer reads the private project of the issue above",
		uploadAs("alice", across, apitest.PlanTaskServing("t2", above)), http.StatusCreated)
	hidden := refused("one whose writer may not read it", uploadAs("bob", across, apitest.PlanTaskServing("t3", above)), above, across)
	unknown := "dispatch://requirement/" + uuid.NewString()
	missing := refused("one that no node holds", uploadAs("bob", across, apitest.PlanTaskServing("t3", unknown)), unknown, across)
	if strings.ReplaceAll(hidden, above, "<address>") != strings.ReplaceAll(missing, unknown, "<address>") {
		t.Errorf("a requirement the writer may not read is refused with %q, want the words of one that no node holds, %q", hidden, missing)
	}

	restore()
	apitest.WantStatus(t, "a new version, with the switch off, that keeps the pointer the same task holds", upload(work(block, ours.Address)+"\nMore words.\n"), http.StatusCreated)
	rig.write("delete the requirement the task serves", "alice", nodeOp("delete", ours))
	apitest.WantStatus(t, "a new version that keeps a pointer to a requirement deleted since", upload(work(block, ours.Address)+"\nEven more words.\n"), http.StatusCreated)
}
