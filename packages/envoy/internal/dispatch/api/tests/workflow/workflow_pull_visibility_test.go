//go:build testhooks

package workflow_test

import (
	"encoding/json"
	"net/http"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/legionkit"
	apidelivery "github.com/sjawhar/envoy/internal/dispatch/api/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

const (
	concealedRepo = "example/concealed"
	concealedPull = 931847
	concealedHead = "abcdef0123456789abcdef0123456789abcdef01"
	concealedURL  = "https://github.com/example/concealed/pull/931847"
)

func concealedIssue(t *testing.T, rig testserver.TaskWorkflowRig) string {
	t.Helper()
	hidden := testserver.DefaultDependencyIssue(t, rig.RouteTour).Issue.Key
	apitest.SeedExec(t, rig.Database, "close the project to everybody but carol",
		`update projects set visibility = 'private', owner = 'carol' where key = $1`, core.LegionProjectOfForTest(hidden))
	return hidden
}

func linkPull(t *testing.T, rig testserver.TaskWorkflowRig, issue, url string) {
	t.Helper()
	apitest.SeedExec(t, rig.Database, "link the pull request to "+issue, `insert into issue_external_links (issue_key, url, kind) values ($1, $2, 'url')`, issue, url)
}

func bindConcealedPull(t *testing.T, rig testserver.TaskWorkflowRig) {
	t.Helper()
	branch := "legion/" + rig.Issue.Key + ".work"
	apitest.WriteHead(t, rig.Database, concealedRepo, concealedPull, concealedHead, "open", rig.Issue.Key)
	apitest.SeedExec(t, rig.Database, "the pull request stands on the task's branch", `update pull_request_heads set head_ref = $3 where repo = $1 and number = $2`,
		concealedRepo, concealedPull, branch)
	apitest.VerifyFixturePullRepository(t, rig.Database, concealedRepo, concealedPull)
	apitest.SeedExec(t, rig.Database, "bind it to the task", `insert into workflow_task_pull_requests
		(repo, number, issue_key, task_key, original_branch, original_author, original_repository_id, original_pull_request_id)
		select repo, number, issue_key, 'default/work', head_ref, 'octocat', pull_repository_id, pull_request_id
		from pull_request_heads where repo = $1 and number = $2`, concealedRepo, concealedPull)
}

func readWorkflowAs(t *testing.T, rig testserver.TaskWorkflowRig, caller testserver.TourCaller) (legionkit.IssueWorkflowSnapshot, string) {
	t.Helper()
	body := apitest.WantStatus(t, "read the workflow", rig.Call(t, http.MethodGet, "/workflow", caller, nil), http.StatusOK).Body.String()
	var answer legionkit.IssueWorkflowSnapshot
	if err := json.Unmarshal([]byte(body), &answer); err != nil {
		t.Fatal(err)
	}
	return answer, body
}

func requireNothingConcealed(t *testing.T, who, body string) {
	t.Helper()
	for _, hidden := range []string{concealedRepo, "931847", concealedHead, "octocat", "hidden_from_project"} {
		if strings.Contains(body, hidden) {
			t.Errorf("%s got %q: %s", who, hidden, body)
		}
	}
}

// TestAWorkflowLeavesOutAPullRequestThatItsReaderMayNotSee: an issue of a project that only carol reads links the
// pull request of the task "work". Everybody reads the task and its state. Only carol reads the pull request whole, and the
// daemon that runs the task reads its address, marked.
func TestAWorkflowLeavesOutAPullRequestThatItsReaderMayNotSee(t *testing.T) {
	t.Parallel()
	rig := testserver.NewTaskWorkflowRig(t)
	rig.SetPlan(t, apitest.GraphTask("work"))
	bindConcealedPull(t, rig)
	alice, carol := testserver.TourPerson("alice"), testserver.TourPerson("carol")
	_, open := readWorkflowAs(t, rig, alice)
	hidden := concealedIssue(t, rig)
	_, before := readWorkflowAs(t, rig, alice)
	if before != open {
		t.Errorf("beside a private project that links nothing, a reader gets\n%s\nwant what they got before there was one\n%s", before, open)
	}
	if !strings.Contains(before, concealedRepo) || !strings.Contains(before, "octocat") || !strings.Contains(before, concealedHead) || strings.Contains(before, "hidden_from_project") {
		t.Fatalf("before anything hides it, a reader does not get the pull request whole: %s", before)
	}
	linkPull(t, rig, hidden, concealedURL)

	if _, whole := readWorkflowAs(t, rig, carol); whole != before {
		t.Errorf("carol reads every project, and gets\n%s\nwant what a reader got before the link\n%s", whole, before)
	}
	for name, caller := range map[string]testserver.TourCaller{
		"a person": alice, "a session of the project": rig.Worker(t, "session-pull-sight"),
		"another project's daemon": testserver.OutageByItsDaemon(t, rig.RouteTour, rig.Project(t), nil).As,
	} {
		answer, body := readWorkflowAs(t, rig, caller)
		requireNothingConcealed(t, name, body)
		if len(answer.Tasks) != 1 || answer.Tasks[0].ID != "work" {
			t.Errorf("%s lost the task too: %s", name, body)
		}
	}
	requireMarked := func(when string) {
		t.Helper()
		answer, body := readWorkflowAs(t, rig, rig.Daemon)
		if len(answer.PullRequests) != 1 {
			t.Fatalf("%s the project's daemon got %d pull requests, want the task's: %s", when, len(answer.PullRequests), body)
		}
		got := answer.PullRequests[0]
		if got.Repository != concealedRepo || got.Number != concealedPull || got.Head != concealedHead || !got.HiddenFromProject ||
			got.OriginalAuthor != "" || got.HeadRepository != "" || got.GitHubReadiness != nil {
			t.Errorf("%s the project's daemon got %+v, want the address, the head and the mark alone", when, got)
		}
	}
	requireMarked("while an issue hides it")

	apitest.SeedExec(t, rig.Database, "the hidden issue names the repository", `update issues set repo = $2 where key = $1`, hidden, concealedRepo)
	_, denied := readWorkflowAs(t, rig, rig.Daemon)
	requireNothingConcealed(t, "the project's daemon, of a repository that only a hidden project names,", denied)
	apitest.SeedExec(t, rig.Database, "the hidden issue names no repository again", `update issues set repo = null where key = $1`, hidden)
	requireMarked("once no hidden project names the repository")

	apitest.SeedExec(t, rig.Database, "the pull request is the task's no more", `delete from workflow_task_pull_requests where repo = $1 and number = $2`, concealedRepo, concealedPull)
	apitest.SeedExec(t, rig.Database, "and stands on a branch of its own", `update pull_request_heads set head_ref = 'unrelated' where repo = $1 and number = $2`, concealedRepo, concealedPull)
	_, linked := readWorkflowAs(t, rig, rig.Daemon)
	requireNothingConcealed(t, "the project's daemon, of a pull request that no task has,", linked)
}

// TestAHiddenPullRequestIsReadOnlyWhileItsTeamHoldsTheTask: the daemon of another project reads the pull request of a task
// that its team took, and reads it no more once the team lost the task or stopped.
func TestAHiddenPullRequestIsReadOnlyWhileItsTeamHoldsTheTask(t *testing.T) {
	t.Parallel()
	source := testserver.NewTaskWorkflowRig(t)
	source.SetPlan(t, apitest.GraphTask("work"), apitest.GraphTask("second"))
	testserver.SetDefaultRepository(t, source.Handler, core.LegionProjectOfForTest(source.Issue.Key), "example/source")
	taker, team := testserver.ActiveTaskTeam(t, source.RouteTour)
	grant := apitest.DecodeBody[apitest.TaskTakeResult](t, apitest.WantStatus(t, "an outside team takes the task", source.Call(t, http.MethodPost,
		"/tasks/work/take", taker.Daemon, apitest.OutsideTaskTakeBody(taker.Issue.Key, team, source.Revision(t, "work"), "example/source", "implementer")), http.StatusOK))
	bindConcealedPull(t, source)
	apitest.SeedExec(t, source.Database, "the plan names the task's pull request", `update workflow_task_attempts
		set task = task || jsonb_build_object('repository', $3::text, 'pull_request', $4::int)
		where issue_key = $1 and id = $2`, source.Issue.Key, grant.Attempt, concealedRepo, concealedPull)
	linkPull(t, source, concealedIssue(t, source), concealedURL)

	requireRead := func(when string, want bool) {
		t.Helper()
		_, body := readWorkflowAs(t, source, taker.Daemon)
		if want && (!strings.Contains(body, `"hidden_from_project":true`) || !strings.Contains(body, concealedRepo)) {
			t.Fatalf("%s the team's daemon lacks the marked pull request: %s", when, body)
		}
		if !want {
			requireNothingConcealed(t, "the team's daemon, "+when+",", body)
		}
	}
	requireRead("while its team holds the task", true)
	_, body := readWorkflowAs(t, source, taker.Worker(t, "session-outside-pull-sight"))
	requireNothingConcealed(t, "a session of the team's project", body)

	const held = `update workflow_task_slots set attempt = $2::uuid, closed_at = null, cancelled = false where issue_key = $1 and task_key = 'default/work'`
	for when, lost := range map[string]string{
		"once the task is closed":    `closed_at = now()`,
		"once the task is cancelled": `cancelled = true`,
		"once the task is released":  `attempt = null`,
	} {
		apitest.SeedExec(t, source.Database, when, `update workflow_task_slots set `+lost+` where issue_key = $1 and task_key = 'default/work'`, source.Issue.Key)
		requireRead(when, false)
		apitest.SeedExec(t, source.Database, "give the team its task back", held, source.Issue.Key, grant.Attempt)
		requireRead("with its task back", true)
	}
	replacement := uuid.NewString()
	apitest.SeedExec(t, source.Database, "record an attempt of another team", `insert into workflow_task_attempts
		(issue_key, id, task_key, task_id, plan_id, plan_version, team_run, team_project, task, fix_check)
		select issue_key, $3::uuid, task_key, task_id, plan_id, plan_version, $4::uuid, $5, task - 'team_issue' - 'team_plan_attempt', fix_check
		from workflow_task_attempts where issue_key = $1 and id = $2::uuid`,
		source.Issue.Key, grant.Attempt, replacement, uuid.NewString(), core.LegionProjectOfForTest(source.Issue.Key))
	apitest.SeedExec(t, source.Database, "the other team takes the task", held, source.Issue.Key, replacement)
	requireRead("once another team took the task", false)
	apitest.SeedExec(t, source.Database, "give the team its task back", held, source.Issue.Key, grant.Attempt)
	apitest.SeedExec(t, source.Database, "stop the team", `insert into events
		(issue_key, seq, type, actor, payload, notify) select $1, coalesce(max(seq), 0) + 1, 'issue.stopped',
		'{"kind":"user","id":"alice"}'::jsonb, '{}'::jsonb, false from events where issue_key = $1`, taker.Issue.Key)
	requireRead("once its team is stopped", false)
}

// TestAHiddenFailureIsReadByTheDaemonsThatRepairIt: the failed job of a hidden pull request, with its log's address, is read by
// the project's daemon and by the daemon whose team holds the repair.
func TestAHiddenFailureIsReadByTheDaemonsThatRepairIt(t *testing.T) {
	t.Parallel()
	const log, job = "https://example.invalid/runs/123/job/456", "Linux / concealed-build"
	f := testserver.NewTaskSettlementFixture(t, apitest.JoinedTask())
	taker, team := testserver.ActiveTaskTeam(t, f.RouteTour)
	grant := apitest.DecodeBody[apitest.TaskTakeResult](t, apitest.WantStatus(t, "an outside team takes the join", f.Call(t, http.MethodPost,
		"/tasks/join/take", taker.Daemon, apitest.OutsideTaskTakeBody(taker.Issue.Key, team, f.Revision(t, "join"), apitest.SettlementRepo, "joiner")), http.StatusOK))
	worker := taker.Worker(t, "session-hidden-failure-joiner")
	binding := uuid.NewString()
	apitest.WantStatus(t, "confirm the join", f.Call(t, http.MethodPut, "/runs/"+grant.Attempt+"/launches/1"+apitest.DurableReportBind, taker.Daemon, map[string]any{
		"team_run": team, "session": worker.Token, "binding_id": binding, "agent_key": worker.Token,
		"repository": apitest.SettlementRepo, "pull_request": apitest.SettlementPull, "revision": apitest.TaskWorkflowHead,
		"readiness_revision": f.LaunchRevision(t, grant.Attempt),
	}), http.StatusOK)
	produced := f.ReportFor(t, grant.Attempt, binding, worker, report.Facts{Summary: "Joined the work", Verdict: "pass", Commit: apitest.TaskWorkflowHead})
	apitest.SeedExec(t, f.Database, "bind the pull request to the join", `insert into workflow_task_pull_requests
		(repo, number, issue_key, task_key, original_branch, original_repository_id, original_pull_request_id)
		select repo, number, issue_key, $3, head_ref, pull_repository_id, pull_request_id
		from pull_request_heads where repo = $1 and number = $2`, apitest.SettlementRepo, apitest.SettlementPull, apitest.TaskSlotIn(t, f.Workflow(t), "join").Key)
	f.PublishAt(t, apitest.TaskWorkflowHead, nil, *apidelivery.NewCheckStateAtForTest(apidelivery.CheckStateAtFieldsForTest{
		Check: "build", State: "no", Reason: "fail", CiCase: "failure", CiLogURL: log, CiJobName: job, Version: 1}))
	f.TaskWorkflowRig.TakeReturnedAs(t, taker.Daemon, "join", "session-architect", produced, nil, "build")
	full := f.Workflow(t)
	fix := apitest.TaskSlotIn(t, full, "join").Attempt
	if len(full.CIFailures) != 1 || full.CIFailures[0].Fix != fix || fix == grant.Attempt || len(full.Checks) != 1 {
		t.Fatalf("the failure opened no repair under the outside team: %+v", full.CIFailures)
	}
	want := full.CIFailures[0]
	if want.JobName == nil || *want.JobName != job || want.LogURL == nil || *want.LogURL != log {
		t.Fatalf("the stored failure lacks its job or its log: %+v", want)
	}
	linkPull(t, f.TaskWorkflowRig, concealedIssue(t, f.TaskWorkflowRig), "https://github.com/"+apitest.SettlementRepo+"/pull/"+strconv.Itoa(apitest.SettlementPull))

	requireNone := func(who string, answer legionkit.IssueWorkflowSnapshot, body string) {
		t.Helper()
		if len(answer.CIFailures)+len(answer.PullRequests)+len(answer.Checks) != 0 || strings.Contains(body, log) || strings.Contains(body, job) {
			t.Errorf("%s got the hidden pull request or its failure: %s", who, body)
		}
	}
	for name, caller := range map[string]testserver.TourCaller{"the project's daemon": f.Daemon, "the daemon that holds the repair": taker.Daemon} {
		answer, body := readWorkflowAs(t, f.TaskWorkflowRig, caller)
		if !reflect.DeepEqual(answer.CIFailures, []report.TaskCIFailure{want}) || !reflect.DeepEqual(answer.Checks, full.Checks) ||
			len(answer.PullRequests) != 1 || !answer.PullRequests[0].HiddenFromProject {
			t.Errorf("%s lacks the failure, the checks or the marked pull request: %s", name, body)
		}
	}
	for name, caller := range map[string]testserver.TourCaller{
		"the repair's worker": worker, "a session of the project": f.Worker(t, "session-hidden-failure-reader"), "a person": testserver.TourPerson("alice"),
		"a daemon with no part in it": testserver.OutageByItsDaemon(t, f.RouteTour, f.Project(t), nil).As,
	} {
		answer, body := readWorkflowAs(t, f.TaskWorkflowRig, caller)
		requireNone(name, answer, body)
	}
	apitest.SeedExec(t, f.Database, "the outside team loses the repair", `update workflow_task_slots set attempt = null
		where issue_key = $1 and attempt = $2::uuid`, f.Issue.Key, fix)
	answer, body := readWorkflowAs(t, f.TaskWorkflowRig, taker.Daemon)
	requireNone("the daemon whose team lost the repair", answer, body)
}

// TestAHiddenOpeningPullRequestIsReadByItsDaemonUntilTheFirstPlan: the daemon plans an imported issue from the pull request
// that opened it. Everybody else, and the daemon once a plan stands, reads only that a pull request opened the issue.
func TestAHiddenOpeningPullRequestIsReadByItsDaemonUntilTheFirstPlan(t *testing.T) {
	t.Parallel()
	const repository, number = "acme/widgets", 73
	rig := testserver.NewTaskWorkflowRig(t)
	rig.ServeRepositoryRead(repository)
	project := core.LegionProjectOfForTest(rig.Issue.Key)
	testserver.SetDefaultRepository(t, rig.Handler, project, repository)
	hidden := concealedIssue(t, rig)
	testserver.ServeOriginalPullWithBody(t, rig, http.StatusOK, repository, "Also fixes "+hidden)
	created := apitest.KeyedRequest(t, rig.Handler, http.MethodPost, "/api/v2/issues", map[string]any{
		"project": project, "title": "Imported work", "external": "https://github.com/acme/widgets/pull/73", "force": true,
	}, "alice", uuid.NewString())
	rig.Issue.Key = apitest.DecodeBody[model.Issue](t, apitest.WantStatus(t, "import the pull request", created, http.StatusCreated)).Key
	apitest.SeedExec(t, rig.Database, "the pull request belongs to the hidden issue", `insert into pull_request_heads
		(repo, number, head_sha, head_ref, base_ref, state, issue_key, attribution_complete, event_at, checked_at)
		values ($1, $2, $4, 'deps/x', 'main', 'open', $3, true, now(), now())
		on conflict (repo, number) do update set issue_key = excluded.issue_key, attribution_complete = true`, repository, number, hidden, apitest.TaskWorkflowHead)

	requireBare := func(who string, caller testserver.TourCaller) {
		t.Helper()
		_, body := readWorkflowAs(t, rig, caller)
		var answer struct {
			OpeningPullRequest json.RawMessage            `json:"opening_pull_request"`
			OpeningReference   map[string]json.RawMessage `json:"opening_github_reference"`
		}
		if err := json.Unmarshal([]byte(body), &answer); err != nil {
			t.Fatal(err)
		}
		if string(answer.OpeningPullRequest) != "null" || string(answer.OpeningReference["kind"]) != `"pull_request"` ||
			string(answer.OpeningReference["repository"]) != `""` || string(answer.OpeningReference["number"]) != `0` {
			t.Errorf("%s got more of the hidden pull request than its kind: %s", who, body)
		}
	}
	requireBare("a session of the project", rig.Worker(t, "session-opening-pull-sight"))
	requireBare("the person who imported it", testserver.TourPerson("alice"))
	requireBare("another project's daemon", testserver.OutageByItsDaemon(t, rig.RouteTour, rig.Project(t), nil).As)
	answer, body := readWorkflowAs(t, rig, rig.Daemon)
	if answer.OpeningPullRequest == nil || answer.OpeningPullRequest.Repository != repository || answer.OpeningPullRequest.Number != number ||
		!slices.ContainsFunc(answer.PullRequests, func(pull report.TaskPull) bool {
			return pull.Number == number && pull.HiddenFromProject && pull.Head == apitest.TaskWorkflowHead
		}) {
		t.Errorf("the project's daemon cannot plan from the pull request that opened the issue: %s", body)
	}
	if strings.Contains(body, hidden) {
		t.Errorf("the project's daemon got the hidden issue: %s", body)
	}
	rig.SetPlan(t, apitest.GraphTask("work"))
	requireBare("the project's daemon, once a plan stands,", rig.Daemon)
}
