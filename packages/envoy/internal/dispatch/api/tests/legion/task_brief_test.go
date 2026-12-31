//go:build testhooks

package legion_test

import (
	"fmt"
	"net/http"
	"net/url"
	"reflect"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

func TestTaskBriefFollowsSelectedDocumentVersion(t *testing.T) {
	t.Cleanup(pmdoc.CreateStagedForTest())
	rig := testserver.NewTaskWorkflowRig(t)
	const role, agent, modelName = "prober", "probe-team", "fixture-unavailable"
	document := testserver.CreateIssueDocument(t, rig.Handler, rig.Issue.Key, "plan.md", fmt.Sprintf(`:::plan_role{#observer type="testing"}
Read the clock.
:::

:::plan_role{#prober type="testing" model="fixture-unavailable"}
Check the response code.
:::

:::plan_task{#audit role="prober" agent="probe-team"}
Probe the first revision.

Skills: using-dispatch
:::

:::plan_task{#detail parent="dispatch://%s/artifact/plan-md#b-audit"}
Include the request trace.

Docs: docs/first.md
:::
`, rig.Issue.Key))
	planID := uuid.NewString()
	selectVersion := func(version int, status int) {
		t.Helper()
		apitest.WantStatus(t, fmt.Sprintf("select plan version %d", version), rig.Call(t, http.MethodPut, "/plans/"+planID, rig.Daemon, map[string]any{
			"source": "owner", "generation": 1, "artifact_id": document.ID, "version": version,
			"tasks": []map[string]any{{"id": "audit", "role": role, "type": "testing", "agent": agent, "model": modelName}},
		}), status)
	}
	writeVersion := func(version int, edits [][2]string) {
		t.Helper()
		var ops []map[string]any
		for _, edit := range edits {
			ops = append(ops, map[string]any{"op": "replace", "find": edit[0], "with": edit[1]})
		}
		apitest.WantStatus(t, fmt.Sprintf("write draft version %d", version), apitest.DispatchRequest(t, rig.Handler, http.MethodPost,
			"/api/v1/artifacts/"+document.ID+"/edits", map[string]any{"ops": ops}, "alice"), http.StatusOK)
		apitest.WantStatus(t, fmt.Sprintf("read stored version %d", version), apitest.DispatchRequest(t, rig.Handler, http.MethodGet,
			fmt.Sprintf("/api/v1/artifacts/%s/versions/%d", document.ID, version), nil, "alice"), http.StatusOK)
	}
	type selectedTaskBrief struct {
		BlockID    string  `json:"block_id"`
		Role       string  `json:"role"`
		Agent      string  `json:"agent"`
		Model      string  `json:"model"`
		Text       string  `json:"text"`
		RolePrompt *string `json:"role_prompt"`
		Guidance   struct {
			Skills string `json:"skills"`
			Docs   string `json:"docs"`
		} `json:"guidance"`
	}
	type taskBriefSnapshot struct {
		Plan struct {
			Version int                 `json:"version"`
			Tasks   []selectedTaskBrief `json:"tasks"`
		} `json:"plan"`
		Tasks []struct {
			ID          string `json:"id"`
			Attempt     string `json:"attempt"`
			LaunchReady bool   `json:"launch_ready"`
		} `json:"tasks"`
		Attempts []struct {
			ID          string            `json:"id"`
			PlanVersion int               `json:"plan_version"`
			Definition  selectedTaskBrief `json:"definition"`
			Current     bool              `json:"current"`
			Launches    []struct {
				Number  int    `json:"number"`
				Session string `json:"session"`
			} `json:"launches"`
		} `json:"attempts"`
	}
	readBrief := func() taskBriefSnapshot {
		t.Helper()
		return apitest.DecodeBody[taskBriefSnapshot](t, apitest.WantStatus(t, "read workflow brief",
			rig.Call(t, http.MethodGet, "/workflow", testserver.TourPerson("alice"), nil), http.StatusOK))
	}
	assertBrief := func(snapshot taskBriefSnapshot, version int, text, detail, skill, doc, prompt string) {
		t.Helper()
		if snapshot.Plan.Version != version || len(snapshot.Plan.Tasks) != 1 || len(snapshot.Tasks) != 1 || snapshot.Tasks[0].ID != "audit" {
			t.Fatalf("workflow = %+v, want version %d with only the audit task", snapshot, version)
		}
		task := snapshot.Plan.Tasks[0]
		if want := text + "\n\nSkills: " + skill + "\n\n" + detail + "\n\nDocs: " + doc; task.Text != want {
			t.Fatalf("selected task version %d has text %q, want %q", version, task.Text, want)
		}
		if task.Guidance.Skills != skill || task.Guidance.Docs != doc || task.RolePrompt == nil || *task.RolePrompt != prompt {
			t.Fatalf("selected task version %d has guidance %+v and prompt %v, want %q, %q and %q", version, task.Guidance, task.RolePrompt, skill, doc, prompt)
		}
		if task.Role != role || task.Agent != agent || task.Model != modelName || task.BlockID != document.RefKey+"#audit@1" {
			t.Fatalf("selected task version %d changed its execution identity: %+v", version, task)
		}
	}

	selectVersion(1, http.StatusOK)
	first := readBrief()
	if len(first.Attempts) != 0 {
		t.Fatalf("selection started attempts: %+v", first.Attempts)
	}
	assertBrief(first, 1, "Probe the first revision.", "Include the request trace.", "using-dispatch", "docs/first.md", "Check the response code.")
	team := uuid.NewString()
	takePath := "/tasks/" + url.PathEscape(first.Plan.Tasks[0].BlockID) + "/take"
	grant := apitest.DecodeBody[apitest.TaskTakeResult](t, apitest.WantStatus(t, "take the authored audit", rig.Call(t, http.MethodPost, takePath,
		rig.Daemon, apitest.TakeTaskBody(team, uuid.NewString(), rig.Revision(t, "audit"))), http.StatusOK))
	if grant.Attempt == "" || grant.TeamRun != team {
		t.Fatalf("take granted %+v, want an attempt for %s", grant, team)
	}
	attempt := grant.Attempt
	worker := rig.Worker(t, "session-0123456789abcdef")
	rig.Confirm(t, attempt, team, worker)
	before := readBrief()
	if len(before.Attempts) != 1 || before.Attempts[0].ID != attempt || before.Attempts[0].PlanVersion != 1 ||
		!before.Attempts[0].Current || len(before.Attempts[0].Launches) != 1 || before.Attempts[0].Launches[0].Session != worker.Token {
		t.Fatalf("workflow attempts = %+v, want the original version 1 launch of %s", before.Attempts, attempt)
	}
	if definition := before.Attempts[0].Definition; !reflect.DeepEqual(definition, first.Plan.Tasks[0]) {
		t.Fatalf("attempt definition = %+v, want the original selected task %+v", definition, first.Plan.Tasks[0])
	}

	writeVersion(2, [][2]string{
		{"Probe the first revision.", "Probe the second revision."},
		{"Include the request trace.", "Include the response trace."},
		{"Skills: using-dispatch", "Skills: test-driven-development"},
		{"Docs: docs/first.md", "Docs: docs/second.md"},
		{"Check the response code.", "Check the response headers."},
	})
	writeVersion(3, [][2]string{
		{"Probe the second revision.", "Probe the draft revision."},
		{"Include the response trace.", "Include the draft trace."},
		{"Skills: test-driven-development", "Skills: verification-before-completion"},
		{"Docs: docs/second.md", "Docs: docs/draft.md"},
		{"Check the response headers.", "Check the draft payload."},
	})
	if draft := readBrief(); !reflect.DeepEqual(draft, before) {
		t.Fatalf("draft changed the selected task or attempt: before %+v, after %+v", before, draft)
	}

	selectVersion(2, http.StatusOK)
	after := readBrief()
	assertBrief(after, 2, "Probe the second revision.", "Include the response trace.", "test-driven-development", "docs/second.md", "Check the response headers.")
	if after.Tasks[0].Attempt != attempt || !after.Tasks[0].LaunchReady || !reflect.DeepEqual(after.Attempts, before.Attempts) {
		t.Fatalf("selection changed the running attempt: before %+v, after %+v, tasks %+v", before.Attempts, after.Attempts, after.Tasks)
	}
	selectVersion(4, http.StatusBadRequest)
	if refused := readBrief(); !reflect.DeepEqual(refused, after) {
		t.Fatalf("refused selection changed the workflow brief or attempt: before %+v, after %+v", after, refused)
	}
}
