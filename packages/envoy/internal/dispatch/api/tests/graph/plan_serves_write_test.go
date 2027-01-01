//go:build testhooks

package graph_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

// planServesRig writes plan.md on issues of one conversation tree and reads back the serves of each
// of its tasks.
type planServesRig struct {
	nodeOperationsRig
}

func newPlanServesRig(t *testing.T) planServesRig {
	t.Helper()
	return planServesRig{newNodeOperationsRig(t)}
}

// issueWithTwoRequirements makes an issue of the tree's project with two requirements in its
// conversation tree, and answers its key and their addresses.
func (r planServesRig) issueWithTwoRequirements(title string) (key, first, second string) {
	r.t.Helper()
	created := apitest.DispatchRequest(r.t, r.handler, http.MethodPost, "/api/v1/issues", map[string]string{
		"project": "TREE", "title": title, "spec": "Its spec.\n",
	}, "alice")
	key = apitest.DecodeBody[struct{ Key string }](r.t, apitest.WantStatus(r.t, "the issue "+title, created, http.StatusCreated)).Key
	requirement := func(words string) string {
		r.t.Helper()
		source := "dispatch://" + key + "/message/" + r.item("message", "/api/v1/issues/"+key+"/messages",
			map[string]any{"body": "Keep every photo, in order."}, "alice")
		written := r.sendTo(key, "alice", map[string]any{"op": "create", "kind": "requirement", "text": words, "under": source})
		if written.Code != http.StatusOK {
			r.t.Fatalf("a requirement of %s: status=%d body=%s", key, written.Code, written.Body.String())
		}
		return apitest.DecodeBody[nodeOperationsAnswer](r.t, written).Nodes[0].Address
	}
	return key, requirement("The log keeps every photo."), requirement("The log keeps the order of its writes.")
}

func (r planServesRig) planID(issue string) string {
	r.t.Helper()
	return apitest.ArtifactIDNamed(r.t, r.handler, "/api/v1/issues/"+issue+"/artifacts", "plan.md")
}

// upload writes markdown as the whole of the issue's plan.md through api, v1 or v2.
func (r planServesRig) upload(api, issue, markdown string) *httptest.ResponseRecorder {
	r.t.Helper()
	return apitest.DispatchRequest(r.t, r.handler, http.MethodPost, "/api/"+api+"/issues/"+issue+"/artifacts", map[string]any{
		"name": "plan.md", "content": markdown,
		"precondition": apitest.UploadBaseNamed(r.t, r.handler, "/api/v1/issues/"+issue+"/artifacts", "plan.md"),
	}, "alice")
}

// edit applies ops to the issue's plan.md through api, v1 or v2.
func (r planServesRig) edit(api, issue string, ops ...map[string]any) *httptest.ResponseRecorder {
	r.t.Helper()
	return apitest.DispatchRequest(r.t, r.handler, http.MethodPost, "/api/"+api+"/artifacts/"+r.planID(issue)+"/edits",
		map[string]any{"ops": ops}, "alice")
}

// serves fails the test unless the newest stored version of the issue's plan.md holds exactly the
// tasks of want, each with the serves want gives it.
func (r planServesRig) serves(what, issue string, want map[string]string) {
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

func refusedServes(t *testing.T, name string, response *httptest.ResponseRecorder, code, address string) {
	t.Helper()
	answer := apitest.DecodeBody[apitest.ApiErrorBody](t, response)
	if response.Code != http.StatusBadRequest || answer.Code != code || !strings.Contains(answer.Error, address) || !strings.Contains(answer.Error, `"serves"`) {
		t.Fatalf("%s: status=%d code=%s (%s), want 400 %s naming serves and %s", name, response.Code, answer.Code, answer.Error, code, address)
	}
}

// Each route that writes a document's text takes a plan task whose serves names a requirement of
// the issue's conversation tree, with no test switch: the upload and the edit of /api/v1 and of
// /api/v2. Through each, a new task and a task the plan already holds get such a serves, it changes
// to the other requirement or to both, and it is removed, and the stored plan reads each serves back
// as written. A requirement no node holds is still refused with 400.
func TestEachRouteThatWritesAPlanSetsChangesAndRemovesARequirementATaskServes(t *testing.T) {
	t.Parallel()
	rig := newPlanServesRig(t)
	for _, api := range []string{"v1", "v2"} {
		t.Run("upload through /api/"+api, func(t *testing.T) {
			rig := planServesRig{rig.nodeOperationsRig}
			rig.t = t
			issue, first, second := rig.issueWithTwoRequirements("Keep the log, uploaded through " + api)
			wrote := func(what, markdown string) {
				t.Helper()
				apitest.WantStatus(t, what, rig.upload(api, issue, markdown), http.StatusCreated)
			}
			wrote("a plan whose new task serves a requirement", planTask("t1", first))
			rig.serves("the first upload", issue, map[string]string{"t1": first})
			wrote("a plan whose task changes the requirement it serves, beside a new task serving two",
				planTask("t1", second)+"\n"+planTask("t2", first+" "+second))
			rig.serves("the second upload", issue, map[string]string{"t1": second, "t2": first + " " + second})
			wrote("a plan whose task gets a serves it did not hold", planTask("t1", second)+"\n"+planTask("t2", second)+"\n"+planTask("t3", ""))
			rig.serves("the third upload", issue, map[string]string{"t1": second, "t2": second, "t3": ""})
			wrote("a plan whose held task gets a serves", planTask("t1", second)+"\n"+planTask("t2", second)+"\n"+planTask("t3", first))
			rig.serves("the fourth upload", issue, map[string]string{"t1": second, "t2": second, "t3": first})
			wrote("a plan whose tasks drop the requirements they serve", planTask("t1", "")+"\n"+planTask("t2", "")+"\n"+planTask("t3", first))
			rig.serves("the fifth upload", issue, map[string]string{"t1": "", "t2": "", "t3": first})
			unknown := "dispatch://requirement/" + uuid.NewString()
			refusedServes(t, "an upload whose task serves a requirement no node holds", rig.upload(api, issue, planTask("t1", unknown)), "INVALID_MARKDOWN", unknown)
			rig.serves("the plan after the refused upload", issue, map[string]string{"t1": "", "t2": "", "t3": first})
		})
		t.Run("edit through /api/"+api, func(t *testing.T) {
			rig := planServesRig{rig.nodeOperationsRig}
			rig.t = t
			issue, first, second := rig.issueWithTwoRequirements("Keep the log, edited through " + api)
			apitest.WantStatus(t, "a plan of one task that serves nothing", rig.upload(api, issue, planTask("t1", "")), http.StatusCreated)
			edited := func(what string, ops ...map[string]any) {
				t.Helper()
				apitest.WantStatus(t, what, rig.edit(api, issue, ops...), http.StatusOK)
			}
			edited("an insert of a new task serving a requirement",
				map[string]any{"op": "insert", "after": "end", "markdown": planTask("t2", first)})
			rig.serves("after the insert", issue, map[string]string{"t1": "", "t2": first})
			edited("a retype that gives the held task a serves", retypeServing("t1", second))
			rig.serves("after the first retype", issue, map[string]string{"t1": second, "t2": first})
			edited("a retype that changes it to both requirements", retypeServing("t1", first+" "+second))
			rig.serves("after the second retype", issue, map[string]string{"t1": first + " " + second, "t2": first})
			edited("a retype that changes the new task's requirement", retypeServing("t2", second))
			rig.serves("after the third retype", issue, map[string]string{"t1": first + " " + second, "t2": second})
			edited("a retype that removes the serves of both tasks", retypeServing("t1", ""), retypeServing("t2", ""))
			rig.serves("after the retypes that remove", issue, map[string]string{"t1": "", "t2": ""})
			unknown := "dispatch://requirement/" + uuid.NewString()
			refusedServes(t, "an edit whose task serves a requirement no node holds", rig.edit(api, issue, retypeServing("t1", unknown)), "INVALID_OP", unknown)
			rig.serves("the plan after the refused edit", issue, map[string]string{"t1": "", "t2": ""})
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
	rig := newPlanServesRig(t)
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
	rig.serves("the command's first upload", issue, map[string]string{"t1": first})
	took("dispatch artifact --force of a plan whose held task changes its requirement, beside a new task serving two",
		upload("replacement", planTask("t1", second)+"\n"+planTask("t2", first+" "+second), true))
	rig.serves("the command's replacement", issue, map[string]string{"t1": second, "t2": first + " " + second})
	took("dispatch doc-edit inserting a new task that serves a requirement",
		edit("insert", map[string]any{"op": "insert", "after": "end", "markdown": planTask("t3", first)}))
	rig.serves("the command's insert", issue, map[string]string{"t1": second, "t2": first + " " + second, "t3": first})
	took("dispatch doc-edit retyping the held task to serve the other requirement", edit("retype", retypeServing("t1", first)))
	rig.serves("the command's retype", issue, map[string]string{"t1": first, "t2": first + " " + second, "t3": first})
	took("dispatch doc-edit retyping two tasks to serve nothing", edit("retype to nothing", retypeServing("t1", ""), retypeServing("t3", "")))
	rig.serves("the command's removal by retype", issue, map[string]string{"t1": "", "t2": first + " " + second, "t3": ""})
	took("dispatch artifact --force of a plan whose task drops one requirement and then the other",
		upload("replacement that removes", planTask("t1", "")+"\n"+planTask("t2", "")+"\n"+planTask("t3", ""), true))
	rig.serves("the command's replacement that removes", issue, map[string]string{"t1": "", "t2": "", "t3": ""})

	unknown := "dispatch://requirement/" + uuid.NewString()
	refused := edit("refused retype", retypeServing("t1", unknown))
	if said := refused.Stdout + refused.Stderr; refused.Code == 0 || !strings.Contains(said, "INVALID_OP") || !strings.Contains(said, unknown) {
		t.Fatalf("dispatch doc-edit retyping a task to serve a requirement no node holds: %s\nwant a refusal naming INVALID_OP and %s", refused, unknown)
	}
	rig.serves("the plan after the refused command", issue, map[string]string{"t1": "", "t2": "", "t3": ""})
}
