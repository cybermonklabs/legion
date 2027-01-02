package daemon

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestSelectedPlansResolveRepositoryRolesAtLaunch(t *testing.T) {
	t.Parallel()
	const listed, unlisted = "test-provider/listed", "test-provider/unlisted"
	const checkerFile = ".legion/roles/checker.md"
	const checkerPrompt = "Inspect the repository's build output.\nCompare it with the committed manifest."
	const checkText = "Check the output of this issue's implementation."
	const roleDirPath = "/repos/" + liveRepo + "/contents/.legion/roles"
	const checkerPath = "/repos/" + liveRepo + "/contents/" + checkerFile

	type repositoryRig struct {
		r      *tasksRig
		client *dispatch.HTTPClient
		base   string
	}
	start := func(model string, includeProber bool) repositoryRig {
		t.Helper()
		var reads sync.Map
		_, natsURL := testnats.StartInProcess(t)
		r, client := newAttestationRigOn(t, natsURL, func(r *tasksRig) {
			r.cfg.Models = []string{listed}
			r.cfg.LaunchFailureLimit = 1
			if model != "" {
				r.repo.Commit(t, "main", map[string]string{
					checkerFile: "---\ntype: testing\nmodel: " + model + "\n---\n" + checkerPrompt,
				}, "Define checker on the repository's main branch")
			}
			if includeProber {
				addSelectedRepositoryRoleIssue(r)
			}
		}, func(req *http.Request) {
			if req.Method == http.MethodGet && (req.URL.Path == roleDirPath || req.URL.Path == checkerPath) {
				reads.Store(req.URL.Path+"@"+req.URL.Query().Get("ref"), true)
			}
		})
		base := r.repo.Head(t, "main")
		if model == "" {
			if got := r.git.Run(r.repo.Dir(), "git", "ls-tree", "--name-only", base, "--", ".legion/roles"); got != "" {
				t.Fatalf("%s has a .legion/roles directory at %s: %q", r.key, base, got)
			}
		}
		if _, ok := reads.Load(roleDirPath + "@" + base); !ok {
			t.Fatalf("the normal role reader did not request .legion/roles at main's commit %s for %s", base, r.key)
		}
		if _, ok := reads.Load(checkerPath + "@" + base); ok != (model != "") {
			t.Fatalf("checker.md was requested at %s for %s: %t, with checker model %q", base, r.key, ok, model)
		}
		t.Logf("%s repository directory requested at main commit %s (checker model %q)", r.key, base, model)
		return repositoryRig{r: r, client: client, base: base}
	}

	first := start(listed, true)
	absent := start("", false)
	unavailable := start(unlisted, false)
	cases := []struct {
		repositoryRig
		issue    string
		role     claim.Role
		refusal  string
		artifact string
	}{
		{repositoryRig: first, issue: first.r.issues[0].key, role: "checker"},
		{repositoryRig: absent, issue: absent.r.key, role: "checker", refusal: fmt.Sprintf(`task role "checker" is undefined for %s`, absent.r.key)},
		{repositoryRig: unavailable, issue: unavailable.r.key, role: "checker", refusal: fmt.Sprintf(`task role "checker" uses unavailable model %q`, unlisted)},
		{repositoryRig: first, issue: first.r.issues[1].key, role: "prober", refusal: fmt.Sprintf(`task role "prober" is undefined for %s`, first.r.issues[1].key)},
	}
	for i := range cases {
		c := &cases[i]
		r := c.r
		r.on(c.issue)
		input := "dispatch://" + c.issue + "/artifact/plan-md#b-build"
		c.artifact = r.document("plan.md", fmt.Sprintf(`:::plan_task{#build role="implementer" merges="false" workspace="worktree"}
Build the change.
:::

:::plan_task{#check role=%[1]q needs=%[2]q attests=%[2]q}
%[3]s
:::
`, c.role, input, checkText))
		if status, body := r.registerPlan(c.artifact, 1); status != http.StatusOK {
			t.Fatalf("select %s's plan for %s: HTTP %d %s, want 200", c.issue, c.role, status, body)
		}
	}
	for _, c := range cases {
		r := c.r
		r.on(c.issue)
		view := readTypedPlan(t, c.client, c.issue)
		plan := view.Plan
		if plan == nil || plan.ID == "" || plan.ArtifactID == nil || *plan.ArtifactID != c.artifact ||
			plan.Version == nil || *plan.Version != 1 || len(plan.Tasks) != 2 {
			t.Fatalf("%s did not select its exact two-task plan: %+v", c.issue, plan)
		}
		build := slices.ContainsFunc(plan.Tasks, func(task dispatch.WorkflowTask) bool {
			return task.ID == "build" && task.Role == "implementer"
		})
		check := slices.ContainsFunc(plan.Tasks, func(task dispatch.WorkflowTask) bool {
			return task.ID == "check" && task.Role == string(c.role) && task.Type == "" && task.Model == "" && task.RolePrompt == nil &&
				slices.Equal(task.Needs, []string{"build"}) && slices.Equal(task.Attests, []string{"build"})
		})
		if !build || !check {
			t.Fatalf("%s's selected plan lacks the implementer and unresolved %s with needs and attests on build: %+v", c.issue, c.role, plan.Tasks)
		}
		requireTaskNotStarted(r, view, "check")
		t.Logf("%s selected plan %s version 1 with unresolved %s", c.issue, plan.ID, c.role)
	}
	for _, c := range cases {
		r := c.r
		r.on(c.issue)
		if impl, checks := taskRoleRuntimeStarts(r, claim.RoleImplementer), taskRoleRuntimeStarts(r, c.role); impl != 0 || checks != 0 {
			t.Fatalf("%s started %d implementation and %d checking processes before approval", c.issue, impl, checks)
		}
	}

	for _, i := range []int{3, 1, 2, 0} {
		c := cases[i]
		r, client := c.r, c.client
		r.on(c.issue)
		architect := r.worker(claim.RoleArchitect)
		if c.refusal != "" {
			testwait.Eventually(t, "Dispatch to name the architect holding "+c.issue, func() bool {
				return slices.ContainsFunc(scratchRoleHolders(t, r.dispatch.base, r.dispatch.token, c.issue), func(h dispatch.RoleHolder) bool {
					return h.Role == "architect" && h.Session == architect.session
				})
			})
			r.notices.refuseUnheldRoles()
			r.notices.holds(string(architect.token), architect.session)
		}
		approveTypedPlan(r)
		work := takeAttestationTask(r, client, "build", claim.RoleImplementer, c.base, 0)
		requireTaskNotStarted(r, readTypedPlan(t, client, c.issue), "check")
		if got := taskRoleRuntimeStarts(r, c.role); got != 0 {
			t.Fatalf("%s started %d %s processes before its implementation reported", c.issue, got, c.role)
		}
		head := r.repo.Commit(t, claim.IssueBranch(c.issue)+".work", map[string]string{
			"work.txt": "build output for " + c.issue + "\n",
		}, "Build the change for "+c.issue)
		built := work.submit(t, client, report.Facts{Summary: "Built the output for " + c.issue + ".", Commit: head, Body: "{}"})
		work.worker.endTurn()
		inputs := []dispatch.WorkflowInput{{Attempt: built.Run, Attests: true}}
		if c.refusal != "" {
			requireSelectedRepositoryRoleRefusal(r, client, architect, c.role, c.refusal, inputs)
		} else {
			checked := takeAttestationTask(r, client, "check", c.role, head, 0)
			view := readTypedPlan(t, client, c.issue)
			requireAttestationInputs(t, view, checked.start.Run, inputs)
			attempt := attestationAttempt(t, view, checked.start.Run)
			if attempt.RoleType != "testing" || len(attempt.Launches) != 1 || attempt.Launches[0].RoleType != "testing" {
				t.Fatalf("%s's checker attempt did not record testing on both the attempt and its launch: %+v", c.issue, attempt)
			}
			launch := lastLaunch(t, r.rt, checked.worker.token)
			if starts := taskRoleRuntimeStarts(r, c.role); starts != 1 || launch.Model != listed || launch.RoleType != "testing" {
				t.Fatalf("%s's checker started %d processes on model %q as type %q, want one on %q as testing", c.issue, starts, launch.Model, launch.RoleType, listed)
			}
			prompt, err := runtime.ComposePrompt(launch.Prompt)
			_, authored, began := strings.Cut(prompt, "Legion's instructions hold.\n\n")
			got, _, ended := strings.Cut(authored, "\n\nEnd of the role prompt the issue's owner wrote (")
			if err != nil || !began || !ended || got != checkerPrompt {
				t.Fatalf("%s's checker prompt body is %q (%v), want exactly %q", c.issue, got, err, checkerPrompt)
			}
			if !strings.Contains(checked.message, checkText) || !strings.Contains(checked.message, built.Summary) {
				t.Fatalf("%s's checker task brief lacks the task text or its own implementer's report: %q", c.issue, checked.message)
			}
			t.Logf("%s's checker %s launched once on %s as testing after build %s reported %s", c.issue, checked.start.Run, listed, built.Run, head)
		}
		if status, body := r.d.request(http.MethodGet, "/healthz", nil, false); status != http.StatusOK {
			t.Fatalf("the daemon stopped answering after %s's %s launch decision: HTTP %d %s", c.issue, c.role, status, body)
		}
	}
	for _, c := range cases {
		if c.refusal != "" {
			c.r.on(c.issue)
			if got := taskRoleRuntimeStarts(c.r, c.role); got != 0 {
				t.Fatalf("%s's refused %s started %d processes before the end of the treatment", c.issue, c.role, got)
			}
		}
	}
}

func addSelectedRepositoryRoleIssue(r *tasksRig) {
	t := r.t
	t.Helper()
	original := r.issues[0]
	const title = "Use the same repository with an undefined prober"
	var issue struct {
		createdIssue
		PrimaryArtifactID string `json:"primary_artifact_id"`
	}
	r.person(http.MethodPost, "/api/v1/issues", map[string]string{
		"project": r.cfg.Project, "title": title, "spec": "Build and check the issue's change.\n",
	}, http.StatusCreated, &issue)
	if issue.PrimaryArtifactID == "" {
		t.Fatalf("Dispatch created %s without a primary document", issue.Key)
	}
	created := issue.createdIssue
	r.person(http.MethodPatch, "/api/v1/issues/"+created.Key, map[string]any{
		"status": "in_progress", "labels": []string{"legion"},
	}, http.StatusOK, &created)
	r.issues = append(r.issues, walkIssue{key: created.Key, title: title, number: original.number + 1})
	r.specs[created.Key] = issue.PrimaryArtifactID
	r.on(created.Key)
	r.seedAdmitted(created.Rank, created.LastSeq)
	r.on(original.key)
}

func requireSelectedRepositoryRoleRefusal(r *tasksRig, client *dispatch.HTTPClient, architect *stepClaimant, role claim.Role, want string, inputs []dispatch.WorkflowInput) {
	t := r.t
	t.Helper()
	topic := notify.RoleTopicPrefix + string(architect.token)
	testwait.WithinPolling(t, stepRecordsWait, testwait.Poll, r.key+"'s architect to be told: "+want, func() bool {
		if got := taskRoleRuntimeStarts(r, role); got != 0 {
			t.Fatalf("%s's refused %s started %d processes, want none", r.key, role, got)
		}
		for _, message := range r.notices.acceptedOn(topic) {
			if message.Message != "worker-died on "+r.key {
				continue
			}
			var notice record.Notice
			if err := json.Unmarshal([]byte(message.Payload), &notice); err != nil {
				t.Fatal(err)
			}
			view := readTypedPlan(t, client, r.key)
			slot := typedPlanSlot(t, view, "check")
			if notice.Kind != "worker-died" || notice.Role != role || notice.Failure == nil ||
				notice.Failure.Cause != string(supervise.CauseLaunchRefused) || !strings.Contains(notice.Failure.Detail, want) ||
				slot.Attempt == "" || notice.Reason != fmt.Sprintf("Task %s, attempt %s, launch 1.", slot.Key, slot.Attempt) {
				t.Fatalf("%s's architect %s received %+v with failure %+v for task %+v, want the refusal %q", r.key, architect.session, notice, notice.Failure, slot, want)
			}
			requireAttestationInputs(t, view, slot.Attempt, inputs)
			attempt := attestationAttempt(t, view, slot.Attempt)
			if attempt.Report != nil || slices.ContainsFunc(attempt.Launches, func(launch dispatch.WorkflowLaunch) bool { return launch.Session != "" }) {
				t.Fatalf("%s's refused %s acquired a session or report: %+v", r.key, role, attempt)
			}
			t.Logf("%s's listener accepted the R42 notice for architect %s: %s", r.key, architect.session, notice.Failure.Detail)
			return true
		}
		return false
	})
}
