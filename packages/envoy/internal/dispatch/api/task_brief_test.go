package api

import (
	"fmt"
	"net/http"
	"net/url"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestTaskBriefFollowsSelectedDocumentVersion(t *testing.T) {
	rig := newTaskWorkflowRig(t)
	const role, agent, modelName = "prober", "probe-team", "fixture-unavailable"
	document := createIssueDocument(t, rig.handler, rig.issue.Key, "plan.md", fmt.Sprintf(`:::plan_role{#observer type="testing"}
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
`, rig.issue.Key))
	planID := uuid.NewString()
	selectVersion := func(version int, prompt string, status int) {
		t.Helper()
		wantStatus(t, fmt.Sprintf("select plan version %d", version), rig.call(t, http.MethodPut, "/plans/"+planID, rig.daemon, map[string]any{
			"source": "owner", "generation": 1, "artifact_id": document.ID, "version": version,
			"tasks": []map[string]any{{"id": "audit", "role": role, "type": "testing", "agent": agent, "model": modelName, "role_prompt": prompt}},
		}), status)
	}
	writeVersion := func(version int, edits [][2]string) {
		t.Helper()
		var ops []map[string]any
		for _, edit := range edits {
			ops = append(ops, map[string]any{"op": "replace", "find": edit[0], "with": edit[1]})
		}
		wantStatus(t, fmt.Sprintf("write draft version %d", version), dispatchRequest(t, rig.handler, http.MethodPost,
			"/api/v1/artifacts/"+document.ID+"/edits", map[string]any{"ops": ops}, "alice"), http.StatusOK)
		wantStatus(t, fmt.Sprintf("read stored version %d", version), dispatchRequest(t, rig.handler, http.MethodGet,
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
		return decodeBody[taskBriefSnapshot](t, wantStatus(t, "read workflow brief",
			rig.call(t, http.MethodGet, "/workflow", tourPerson("alice"), nil), http.StatusOK))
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

	selectVersion(1, "Check the response code.", http.StatusOK)
	first := readBrief()
	if len(first.Attempts) != 0 {
		t.Fatalf("selection started attempts: %+v", first.Attempts)
	}
	assertBrief(first, 1, "Probe the first revision.", "Include the request trace.", "using-dispatch", "docs/first.md", "Check the response code.")
	team := uuid.NewString()
	takePath := "/tasks/" + url.PathEscape(first.Plan.Tasks[0].BlockID) + "/take"
	grant := decodeBody[taskTakeResult](t, wantStatus(t, "take the authored audit", rig.call(t, http.MethodPost, takePath,
		rig.daemon, takeTaskBody(team, uuid.NewString(), rig.revision(t, "audit"))), http.StatusOK))
	if grant.Attempt == "" || grant.TeamRun != team {
		t.Fatalf("take granted %+v, want an attempt for %s", grant, team)
	}
	attempt := grant.Attempt
	worker := rig.worker(t, "session-0123456789abcdef")
	rig.confirm(t, attempt, team, worker)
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

	selectVersion(2, "Check the response headers.", http.StatusOK)
	after := readBrief()
	assertBrief(after, 2, "Probe the second revision.", "Include the response trace.", "test-driven-development", "docs/second.md", "Check the response headers.")
	if after.Tasks[0].Attempt != attempt || !after.Tasks[0].LaunchReady || !reflect.DeepEqual(after.Attempts, before.Attempts) {
		t.Fatalf("selection changed the running attempt: before %+v, after %+v, tasks %+v", before.Attempts, after.Attempts, after.Tasks)
	}
	selectVersion(4, "Check the draft payload.", http.StatusBadRequest)
	if refused := readBrief(); !reflect.DeepEqual(refused, after) {
		t.Fatalf("refused selection changed the workflow brief or attempt: before %+v, after %+v", after, refused)
	}
}

func TestTaskPlanWriteRefusesATaskThatDiffersFromItsDocumentBlock(t *testing.T) {
	t.Parallel()
	rig := newTaskWorkflowRig(t)
	ref := func(block string) string { return "dispatch://" + rig.issue.Key + "/artifact/plan-md#b-" + block }
	written := fmt.Sprintf(`:::plan_role{#prober type="testing" model="fixture-unavailable"}
Check the response code.
:::

:::plan_task{#spec role="implementer" agent="spec-team" model="fixture-model" merges="true"}
Write the spec.
:::

:::plan_task{#trace parent="%s"}
Include the request trace.
:::

:::plan_task{#probe role="prober" needs="%s %s"}
Probe the spec.
:::

:::plan_task{#review role="reviewer" attests="%s"}
Review the spec.
:::
`, ref("spec"), ref("spec"), ref("trace"), ref("spec"))
	document := createIssueDocument(t, rig.handler, rig.issue.Key, "plan.md", written)
	storeLatestVersionMarkdown(t, rig.database, document.ID, strings.Replace(written, `{#spec role="implementer"`,
		`{#spec role="implementer" workspace="worktree" pull_request="https://github.com/acme/widgets/pull/12"`, 1))
	now := time.Now().UTC()
	pull := delivery.PullRequestHead{
		Repo: "acme/widgets", Number: 12, HeadSHA: strings.Repeat("a", 40),
		HeadRef: "legion/work", BaseRef: "main", State: "open", IssueKey: &rig.issue.Key,
		AttributionComplete: true, AttributionSource: "title", VerifiedHeadRepository: "acme/widgets",
		EventAt: &now, CheckedAt: &now,
	}
	if err := delivery.UpsertPullRequestHead(t.Context(), rig.database.Pool, nil, pull); err != nil {
		t.Fatal(err)
	}
	const prompt = "Check the response code."
	matching := func() map[string]map[string]any {
		return map[string]map[string]any{
			"spec": {"id": "spec", "role": "implementer", "agent": "spec-team", "model": "fixture-model", "needs": []string{},
				"workspace": "worktree", "merges": true, "repository": "Acme/Widgets", "pull_request": 12},
			"probe":  {"id": "probe", "role": "prober", "type": "testing", "model": "fixture-unavailable", "needs": []string{"spec"}, "role_prompt": prompt},
			"review": {"id": "review", "role": "reviewer", "needs": []string{}, "attests": []string{"spec"}},
		}
	}
	planOf := func(tasks map[string]map[string]any) map[string]any {
		var ordered []map[string]any
		for _, id := range []string{"spec", "probe", "review"} {
			if task, kept := tasks[id]; kept {
				ordered = append(ordered, task)
			}
		}
		return map[string]any{"source": "owner", "generation": 1, "artifact_id": document.ID, "version": 1, "tasks": ordered}
	}
	controlID := uuid.NewString()
	selected := decodeBody[model.PlanRecord](t, wantStatus(t, "select the task form its document holds",
		rig.call(t, http.MethodPut, "/plans/"+controlID, rig.daemon, planOf(matching())), http.StatusOK))
	if len(selected.Tasks) != 3 || selected.Tasks[0].Workspace == nil || *selected.Tasks[0].Workspace != "worktree" ||
		selected.Tasks[1].RolePrompt == nil || *selected.Tasks[1].RolePrompt != prompt || selected.Tasks[2].RolePrompt != nil {
		t.Fatalf("selected plan = %+v, want spec in its worktree and probe alone carrying its role's prompt", selected)
	}

	for _, row := range []struct {
		name string
		edit func(map[string]map[string]any)
		want string
	}{
		{"another role", func(tasks map[string]map[string]any) { tasks["probe"]["role"] = "reviewer" },
			`task probe's role differs from its block in version 1 of the plan document: the block holds "prober", the plan holds "reviewer"`},
		{"another agent", func(tasks map[string]map[string]any) { tasks["spec"]["agent"] = "other-team" },
			`task spec's agent differs from its block in version 1 of the plan document: the block holds "spec-team", the plan holds "other-team"`},
		{"an agent the block does not name", func(tasks map[string]map[string]any) { tasks["review"]["agent"] = "review-team" },
			`task review's agent differs from its block in version 1 of the plan document: the block holds "", the plan holds "review-team"`},
		{"another model than the block's", func(tasks map[string]map[string]any) { tasks["spec"]["model"] = "other-model" },
			`task spec's model differs from its block in version 1 of the plan document: the block holds "fixture-model", the plan holds "other-model"`},
		{"another model than the plan role's", func(tasks map[string]map[string]any) { tasks["probe"]["model"] = "other-model" },
			`task probe's model differs from its block in version 1 of the plan document: the block holds "fixture-unavailable", the plan holds "other-model"`},
		{"another type than the plan role's", func(tasks map[string]map[string]any) { tasks["probe"]["type"] = "implementation" },
			`task probe's type differs from its block in version 1 of the plan document: the block holds "testing", the plan holds "implementation"`},
		{"another role prompt", func(tasks map[string]map[string]any) { tasks["probe"]["role_prompt"] = "Check the headers." },
			`task probe's role_prompt differs from its block in version 1 of the plan document: the block holds "Check the response code.", the plan holds "Check the headers."`},
		{"no role prompt for a plan role", func(tasks map[string]map[string]any) { delete(tasks["probe"], "role_prompt") },
			`task probe's role_prompt differs from its block in version 1 of the plan document: the block holds "Check the response code.", the plan holds none`},
		{"a role prompt for a role no block defines", func(tasks map[string]map[string]any) { tasks["review"]["role_prompt"] = "Review it." },
			`task review's role_prompt differs from its block in version 1 of the plan document: the block holds none, the plan holds "Review it."`},
		{"a need left out", func(tasks map[string]map[string]any) { tasks["probe"]["needs"] = []string{} },
			`task probe's needs differ from its block in version 1 of the plan document: the block holds [spec], the plan holds []`},
		{"a need the block does not name", func(tasks map[string]map[string]any) { tasks["review"]["needs"] = []string{"spec"} },
			`task review's needs differ from its block in version 1 of the plan document: the block holds [], the plan holds [spec]`},
		{"an attested task left out", func(tasks map[string]map[string]any) { tasks["review"]["attests"] = []string{} },
			`task review's attests differ from its block in version 1 of the plan document: the block holds [spec], the plan holds []`},
		{"another workspace", func(tasks map[string]map[string]any) { tasks["spec"]["workspace"] = "pod" },
			`task spec's workspace differs from its block in version 1 of the plan document: the block holds "worktree", the plan holds "pod"`},
		{"no workspace where the block names one", func(tasks map[string]map[string]any) { delete(tasks["spec"], "workspace") },
			`task spec's workspace differs from its block in version 1 of the plan document: the block holds "worktree", the plan holds none`},
		{"a workspace the block does not name", func(tasks map[string]map[string]any) { tasks["review"]["workspace"] = "issue" },
			`task review's workspace differs from its block in version 1 of the plan document: the block holds none, the plan holds "issue"`},
		{"another merges", func(tasks map[string]map[string]any) { tasks["spec"]["merges"] = false },
			`task spec's merges differs from its block in version 1 of the plan document: the block holds true, the plan holds false`},
		{"no merges where the block names it", func(tasks map[string]map[string]any) { delete(tasks["spec"], "merges") },
			`task spec's merges differs from its block in version 1 of the plan document: the block holds true, the plan holds none`},
		{"merges the block does not name", func(tasks map[string]map[string]any) { tasks["review"]["merges"] = true },
			`task review's merges differs from its block in version 1 of the plan document: the block holds none, the plan holds true`},
		{"another pull request number", func(tasks map[string]map[string]any) { tasks["spec"]["pull_request"] = 13 },
			`task spec's pull_request differs from its block in version 1 of the plan document: the block holds "https://github.com/acme/widgets/pull/12", the plan holds "https://github.com/Acme/Widgets/pull/13"`},
		{"another pull request repository", func(tasks map[string]map[string]any) { tasks["spec"]["repository"] = "acme/gadgets" },
			`task spec's pull_request differs from its block in version 1 of the plan document: the block holds "https://github.com/acme/widgets/pull/12", the plan holds "https://github.com/acme/gadgets/pull/12"`},
		{"no pull request where the block names one", func(tasks map[string]map[string]any) {
			delete(tasks["spec"], "repository")
			delete(tasks["spec"], "pull_request")
		}, `task spec's pull_request differs from its block in version 1 of the plan document: the block holds "https://github.com/acme/widgets/pull/12", the plan holds none`},
		{"a pull request the block does not name", func(tasks map[string]map[string]any) {
			tasks["review"]["repository"], tasks["review"]["pull_request"] = "acme/widgets", 14
		}, `task review's pull_request differs from its block in version 1 of the plan document: the block holds none, the plan holds "https://github.com/acme/widgets/pull/14"`},
		{"a task of the document left out", func(tasks map[string]map[string]any) { delete(tasks, "review") },
			`task review's block in version 1 of the plan document holds the role "reviewer", and the plan holds no task review`},
	} {
		tasks := matching()
		row.edit(tasks)
		refused := rig.call(t, http.MethodPut, "/plans/"+uuid.NewString(), rig.daemon, planOf(tasks))
		if code, text := refusalOf(t, refused); refused.Code != http.StatusBadRequest || code != apicode.PlanInput.Name() || text != row.want {
			t.Errorf("%s: status=%d body=%s, want 400 %s %q", row.name, refused.Code, refused.Body.String(), apicode.PlanInput.Name(), row.want)
		}
	}
	held := decodeBody[struct {
		Plan model.PlanRecord `json:"plan"`
	}](t, wantStatus(t, "read the selected plan", rig.call(t, http.MethodGet, "/workflow", tourPerson("alice"), nil), http.StatusOK)).Plan
	if held.ID != controlID || held.Version == nil || *held.Version != 1 {
		t.Fatalf("the refused writes left plan %s at version %v selected, want %s at version 1", held.ID, held.Version, controlID)
	}
}
