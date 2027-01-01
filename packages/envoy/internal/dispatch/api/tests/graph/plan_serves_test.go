//go:build testhooks

package graph_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/documentkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/graphstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/text"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/workflowstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
)

// requirementIn writes a message in the issue and a requirement of words under it, and answers the
// requirement's address.
func (r nodeOperationsRig) requirementIn(issue, words string) string {
	r.t.Helper()
	source := "dispatch://" + issue + "/message/" + r.item("message", "/api/v1/issues/"+issue+"/messages",
		map[string]any{"body": "Every write keeps its order."}, "alice")
	response := r.sendTo(issue, "alice", map[string]any{"op": "create", "kind": "requirement", "text": words, "under": source})
	if response.Code != http.StatusOK {
		r.t.Fatalf("a requirement of %s: status=%d body=%s", issue, response.Code, response.Body.String())
	}
	return apitest.DecodeBody[nodeOperationsAnswer](r.t, response).Nodes[0].Address
}

// newIssue creates the issue fields describe, as alice, and answers its key.
func (r nodeOperationsRig) newIssue(what string, fields map[string]string) string {
	r.t.Helper()
	created := apitest.DispatchRequest(r.t, r.handler, http.MethodPost, "/api/v1/issues", fields, "alice")
	return apitest.DecodeBody[struct{ Key string }](r.t, apitest.WantStatus(r.t, what, created, http.StatusCreated)).Key
}

// issueWithTwoRequirements makes an issue of the tree's project with two requirements in its
// conversation tree, and answers its key and their addresses.
func (r nodeOperationsRig) issueWithTwoRequirements(title string) (key, first, second string) {
	r.t.Helper()
	key = r.newIssue("the issue "+title, map[string]string{"project": "TREE", "title": title, "spec": "Its spec.\n"})
	return key, r.requirementIn(key, "The log keeps every photo."), r.requirementIn(key, "The log keeps the order of its writes.")
}

// uploadDocument writes markdown as the whole of the issue's document name through api, v1 or v2,
// as login.
func (r nodeOperationsRig) uploadDocument(api, login, issue, name, markdown string) *httptest.ResponseRecorder {
	r.t.Helper()
	return apitest.DispatchRequest(r.t, r.handler, http.MethodPost, "/api/"+api+"/issues/"+issue+"/artifacts", map[string]any{
		"name": name, "content": markdown,
		"precondition": apitest.UploadBaseNamed(r.t, r.handler, "/api/v1/issues/"+issue+"/artifacts", name),
	}, login)
}

func (r nodeOperationsRig) planID(issue string) string {
	r.t.Helper()
	return apitest.ArtifactIDNamed(r.t, r.handler, "/api/v1/issues/"+issue+"/artifacts", "plan.md")
}

// editPlan applies ops to the issue's plan.md through api, v1 or v2, as alice.
func (r nodeOperationsRig) editPlan(api, issue string, ops ...map[string]any) *httptest.ResponseRecorder {
	r.t.Helper()
	plan, body := r.planID(issue), map[string]any{"ops": ops}
	if api == "v2" {
		body["precondition"] = map[string]any{"document": apitest.ReadDocumentPrecondition(r.t, r.handler, plan).Token}
	}
	return apitest.DispatchRequest(r.t, r.handler, http.MethodPost, "/api/"+api+"/artifacts/"+plan+"/edits", body, "alice")
}

// planServes fails the test unless the newest stored version of the issue's plan.md holds exactly
// the tasks of want, each with the serves want gives it.
func (r nodeOperationsRig) planServes(what, issue string, want map[string]string) {
	r.t.Helper()
	artifact := r.planID(issue)
	var version int
	if err := r.database.Pool.QueryRow(context.Background(),
		`select max(number) from artifact_versions where artifact_id = $1::uuid`, artifact).Scan(&version); err != nil {
		r.t.Fatalf("read the newest version of %s's plan.md: %v", issue, err)
	}
	stored := apitest.ReadVersionBlocks(r.t, r.handler, "/api/v1/artifacts/"+artifact+"/versions/"+strconv.Itoa(version)+"?blocks=true")
	apitest.RequireTaskAttribute(r.t, what, stored, "serves", pmdoc.BlockAttributeBlockList, want)
}

func planTask(id, serves string) string {
	if serves == "" {
		return ":::plan_task{#" + id + "}\nDo the work.\n:::\n"
	}
	return apitest.PlanTaskServing(id, serves)
}

func retypeServing(id, serves string) map[string]any {
	attributes := map[string]any{}
	if serves != "" {
		attributes["serves"] = strings.Fields(serves)
	}
	return map[string]any{"op": "retype", "block": id, "type": "plan_task", "attributes": attributes}
}

// refusedServes fails the test unless response is 400 with code and an error that names serves and
// each of words, and answers the error.
func refusedServes(t *testing.T, name string, response *httptest.ResponseRecorder, code string, words ...string) string {
	t.Helper()
	answer := apitest.DecodeBody[apitest.RefusalAnswer](t, response)
	if response.Code != http.StatusBadRequest || answer.Code != code {
		t.Fatalf("%s: status=%d code=%s (%s), want 400 %s", name, response.Code, answer.Code, answer.Error, code)
	}
	for _, word := range append([]string{`"serves"`}, words...) {
		if !strings.Contains(answer.Error, word) {
			t.Errorf("%s is refused with %q, want it to name %s", name, answer.Error, word)
		}
	}
	return answer.Error
}

// A plan task's serves names a requirement of its own issue's conversation tree, or of an issue
// above it, beside a requirement block, and the document keeps the address as written. The issue
// above may be another project's, as for a requirement block, and then the writer must be able to
// read it. A requirement of an issue that is not above, also of another project, one of an issue
// under it, one no node holds, one that is deleted, one a person rejected and one of an issue above
// that the writer may not read are refused in the same words, which name the address and the issue.
// A task's citations of the spec read past the node and keep the block. A pointer the same task
// already holds stands, also once its requirement is deleted.
func TestAPlanTaskServesARequirementOfItsOwnIssuesConversationTree(t *testing.T) {
	t.Parallel()
	rig := newNodeOperationsRig(t)
	ours := rig.requirement("alice", rig.source())
	requirementOf := func(issue string) string {
		t.Helper()
		return rig.requirementIn(issue, "Writes keep their order.")
	}
	sibling := rig.newIssue("another issue of the project", map[string]string{"project": "TREE", "title": "Another tree", "spec": "Another spec.\n"})
	child := rig.newIssue("an issue under it", map[string]string{"project": "TREE", "title": "A tree under it", "spec": "Its spec.\n", "parent": rig.issue})
	elsewhere := apitest.CreateInteractionIssue(t, rig.handler, "ELSE", "A tree of another project", "Its spec.\n")
	above := requirementOf(elsewhere.Key)
	across := rig.newIssue("an issue under one of another project",
		map[string]string{"project": "TREE", "title": "A tree under another project's", "spec": "Its spec.\n", "parent": elsewhere.Key})
	deleted := rig.requirement("alice", rig.source())
	rig.write("delete a requirement", "alice", nodeOp("delete", deleted))
	proposed := rig.requirement(nodeOperationsAgent, rig.source())
	if rejected := rig.write("alice rejects the agent's requirement", "alice", nodeOp("delete", proposed))[0]; rejected.State != graphstore.StateGone {
		t.Fatalf("the rejected requirement is %s, want gone", rejected.State)
	}

	block := "dispatch://" + rig.issue + "/artifact/work-md#b-r1"
	work := func(serves ...string) string {
		return ":::requirement{#r1}\nA requirement of the document.\n:::\n\n" + apitest.PlanTaskServing("t1", strings.Join(serves, " "))
	}
	uploadAs := func(login, issue, markdown string) *httptest.ResponseRecorder {
		t.Helper()
		return rig.uploadDocument("v1", login, issue, "work.md", markdown)
	}
	upload := func(markdown string) *httptest.ResponseRecorder {
		t.Helper()
		return uploadAs("alice", rig.issue, markdown)
	}
	refused := func(name string, response *httptest.ResponseRecorder, words ...string) string {
		t.Helper()
		return refusedServes(t, name, response, "INVALID_MARKDOWN", words...)
	}

	words := map[string]string{}
	for name, address := range map[string]string{
		"a requirement of another issue":     requirementOf(sibling),
		"a requirement of an issue under it": requirementOf(child),
		"a requirement of another project":   above,
		"a requirement no node holds":        "dispatch://requirement/" + uuid.NewString(),
		"a deleted requirement":              deleted.Address,
		"a rejected requirement":             proposed.Address,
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
	rig.newIssue("a new issue two levels under it whose spec serves a requirement of the issue's tree",
		map[string]string{"project": "TREE", "title": "A tree two levels under it", "spec": apitest.PlanTaskServing("t1", ours.Address), "parent": child})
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

	apitest.WantStatus(t, "a new version that keeps the pointer the same task holds", upload(work(block, ours.Address)+"\nMore words.\n"), http.StatusCreated)
	rig.write("delete the requirement the task serves", "alice", nodeOp("delete", ours))
	apitest.WantStatus(t, "a new version that keeps a pointer to a requirement deleted since", upload(work(block, ours.Address)+"\nEven more words.\n"), http.StatusCreated)
}

// Each route that writes a document's text takes a plan task whose serves names a requirement of
// the issue's conversation tree, with no test switch: the upload and the edit of /api/v1 and of
// /api/v2. Through each, a new task and a task the plan already holds get such a serves, it changes
// to the other requirement or to both, and it is removed, and the stored plan reads each serves back
// as written. A requirement no node holds is still refused with 400 through each route but the v1
// upload, whose refusals TestAPlanTaskServesARequirementOfItsOwnIssuesConversationTree holds.
func TestEachRouteThatWritesAPlanSetsChangesAndRemovesARequirementATaskServes(t *testing.T) {
	t.Parallel()
	rig := newNodeOperationsRig(t)
	for _, api := range []string{"v1", "v2"} {
		t.Run("upload through /api/"+api, func(t *testing.T) {
			rig := rig
			rig.t = t
			issue, first, second := rig.issueWithTwoRequirements("Keep the log, uploaded through " + api)
			wrote := func(what, markdown string) {
				t.Helper()
				apitest.WantStatus(t, what, rig.uploadDocument(api, "alice", issue, "plan.md", markdown), http.StatusCreated)
			}
			wrote("a plan whose new task serves a requirement", planTask("t1", first))
			rig.planServes("the first upload", issue, map[string]string{"t1": first})
			wrote("a plan whose task changes the requirement it serves, beside a new task serving two",
				planTask("t1", second)+"\n"+planTask("t2", first+" "+second))
			rig.planServes("the second upload", issue, map[string]string{"t1": second, "t2": first + " " + second})
			wrote("a plan whose task gets a serves it did not hold", planTask("t1", second)+"\n"+planTask("t2", second)+"\n"+planTask("t3", ""))
			rig.planServes("the third upload", issue, map[string]string{"t1": second, "t2": second, "t3": ""})
			wrote("a plan whose held task gets a serves", planTask("t1", second)+"\n"+planTask("t2", second)+"\n"+planTask("t3", first))
			rig.planServes("the fourth upload", issue, map[string]string{"t1": second, "t2": second, "t3": first})
			wrote("a plan whose tasks drop the requirements they serve", planTask("t1", "")+"\n"+planTask("t2", "")+"\n"+planTask("t3", first))
			rig.planServes("the fifth upload", issue, map[string]string{"t1": "", "t2": "", "t3": first})
			if api == "v1" {
				return // TestAPlanTaskServesARequirementOfItsOwnIssuesConversationTree holds the v1 upload's refusals.
			}
			unknown := "dispatch://requirement/" + uuid.NewString()
			refusedServes(t, "an upload whose task serves a requirement no node holds", rig.uploadDocument(api, "alice", issue, "plan.md", planTask("t1", unknown)), "INVALID_MARKDOWN", unknown)
			rig.planServes("the plan after the refused upload", issue, map[string]string{"t1": "", "t2": "", "t3": first})
		})
		t.Run("edit through /api/"+api, func(t *testing.T) {
			rig := rig
			rig.t = t
			issue, first, second := rig.issueWithTwoRequirements("Keep the log, edited through " + api)
			apitest.WantStatus(t, "a plan of one task that serves nothing", rig.uploadDocument(api, "alice", issue, "plan.md", planTask("t1", "")), http.StatusCreated)
			edited := func(what string, ops ...map[string]any) {
				t.Helper()
				apitest.WantStatus(t, what, rig.editPlan(api, issue, ops...), http.StatusOK)
			}
			edited("an insert of a new task serving a requirement",
				map[string]any{"op": "insert", "after": "end", "markdown": planTask("t2", first)})
			rig.planServes("after the insert", issue, map[string]string{"t1": "", "t2": first})
			edited("a retype that gives the held task a serves", retypeServing("t1", second))
			rig.planServes("after the first retype", issue, map[string]string{"t1": second, "t2": first})
			edited("a retype that changes it to both requirements", retypeServing("t1", first+" "+second))
			rig.planServes("after the second retype", issue, map[string]string{"t1": first + " " + second, "t2": first})
			edited("a retype that changes the new task's requirement", retypeServing("t2", second))
			rig.planServes("after the third retype", issue, map[string]string{"t1": first + " " + second, "t2": second})
			edited("a retype that removes the serves of both tasks", retypeServing("t1", ""), retypeServing("t2", ""))
			rig.planServes("after the retypes that remove", issue, map[string]string{"t1": "", "t2": ""})
			unknown := "dispatch://requirement/" + uuid.NewString()
			refusedServes(t, "an edit whose task serves a requirement no node holds", rig.editPlan(api, issue, retypeServing("t1", unknown)), "INVALID_OP", unknown)
			rig.planServes("the plan after the refused edit", issue, map[string]string{"t1": "", "t2": ""})
		})
	}
}

// The dispatch command, run from this tree under bun with an agent's bearer, writes a plan whose
// task serves a requirement of the issue's conversation tree: `dispatch artifact` uploads and
// replaces plan.md, and `dispatch doc-edit` inserts a new task and retypes a held one, setting,
// changing and removing the requirement each serves. A requirement no node holds is refused, and
// the command says so.
func TestTheDispatchCommandWritesAPlanTaskThatServesARequirement(t *testing.T) {
	t.Parallel()
	rig := newNodeOperationsRig(t)
	issue, first, second := rig.issueWithTwoRequirements("Keep the log, through the command")
	served := httptest.NewServer(rig.handler)
	testcleanup.Add(t, served.Close)
	folder := t.TempDir()
	run := func(what string, args ...string) apitest.CliRun {
		t.Helper()
		ran := apitest.RunDispatchCLI(t, served.URL, args...)
		t.Logf("%s: dispatch %s\n%s", what, strings.Join(args, " "), ran)
		return ran
	}
	upload := func(what, markdown string, replace bool) apitest.CliRun {
		t.Helper()
		path := filepath.Join(folder, "plan.md")
		if err := os.WriteFile(path, []byte(markdown), 0o600); err != nil {
			t.Fatalf("write %s: %v", path, err)
		}
		args := []string{"artifact", "--issue", issue, "--name", "plan.md", "--path", path}
		if replace {
			args = append(args, "--force", "--precondition-json", apitest.UploadBaseField(t, rig.handler, rig.planID(issue)))
		}
		return run(what, args...)
	}
	edit := func(what string, ops ...map[string]any) apitest.CliRun {
		t.Helper()
		encoded, err := json.Marshal(ops)
		if err != nil {
			t.Fatalf("encode %s: %v", what, err)
		}
		return run(what, "doc-edit", "--issue", issue, "--artifact", "plan-md", "--ops-json", string(encoded))
	}
	took := func(what string, ran apitest.CliRun) {
		t.Helper()
		if ran.Code != 0 {
			t.Fatalf("%s: %s\nwant exit 0", what, ran)
		}
	}

	took("dispatch artifact of a plan whose new task serves a requirement", upload("first upload", planTask("t1", first), false))
	rig.planServes("the command's first upload", issue, map[string]string{"t1": first})
	took("dispatch artifact --force of a plan whose held task changes its requirement, beside a new task serving two",
		upload("replacement", planTask("t1", second)+"\n"+planTask("t2", first+" "+second), true))
	rig.planServes("the command's replacement", issue, map[string]string{"t1": second, "t2": first + " " + second})
	took("dispatch doc-edit inserting a new task that serves a requirement",
		edit("insert", map[string]any{"op": "insert", "after": "end", "markdown": planTask("t3", first)}))
	rig.planServes("the command's insert", issue, map[string]string{"t1": second, "t2": first + " " + second, "t3": first})
	took("dispatch doc-edit retyping the held task to serve the other requirement", edit("retype", retypeServing("t1", first)))
	rig.planServes("the command's retype", issue, map[string]string{"t1": first, "t2": first + " " + second, "t3": first})
	took("dispatch doc-edit retyping two tasks to serve nothing", edit("retype to nothing", retypeServing("t1", ""), retypeServing("t3", "")))
	rig.planServes("the command's removal by retype", issue, map[string]string{"t1": "", "t2": first + " " + second, "t3": ""})
	took("dispatch artifact --force of a plan whose task drops one requirement and then the other",
		upload("replacement that removes", planTask("t1", "")+"\n"+planTask("t2", "")+"\n"+planTask("t3", ""), true))
	rig.planServes("the command's replacement that removes", issue, map[string]string{"t1": "", "t2": "", "t3": ""})

	unknown := "dispatch://requirement/" + uuid.NewString()
	refused := edit("refused retype", retypeServing("t1", unknown))
	if said := refused.Stdout + refused.Stderr; refused.Code == 0 || !strings.Contains(said, "INVALID_OP") || !strings.Contains(said, unknown) {
		t.Fatalf("dispatch doc-edit retyping a task to serve a requirement no node holds: %s\nwant a refusal naming INVALID_OP and %s", refused, unknown)
	}
	rig.planServes("the plan after the refused command", issue, map[string]string{"t1": "", "t2": "", "t3": ""})
}
