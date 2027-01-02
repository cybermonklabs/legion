//go:build testhooks

package checks_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotstore"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

// newAcceptanceGateRig is a rig whose issue Legion runs from a plan of one task, a, whose steps are
// implementer and, with acceptance, acceptance:owner. #70 is at p11 on a's branch, legion/<issue>,
// so it is a's own pull request (INFRA-7964).
func newAcceptanceGateRig(t *testing.T, acceptance bool) (gateRig, *mergewindowtest.Harness) {
	t.Helper()
	r, h := newUnplannedAcceptanceGateRig(t)
	steps := []string{"implementer"}
	if acceptance {
		steps = append(steps, "acceptance:owner")
	}
	acceptancePlan(t, r, steps, 1)
	r.Head(t, 70, ownBranch(r), h.Origin.SHA("p11"), nil)
	return r, h
}

// newUnplannedAcceptanceGateRig is a rig whose issue Legion never ran: it has no plan, and #70 is
// at p11 on legion/work.
func newUnplannedAcceptanceGateRig(t *testing.T) (gateRig, *mergewindowtest.Harness) {
	t.Helper()
	handler, database, served := testserver.ResultsGitHubServed(t, map[string]bool{mergewindowtest.Repo: true}, nil, "main",
		func(string, string) (int, string) { return http.StatusOK, "diverged" })
	issue := testserver.IssueInRepository(t, handler, "GATE", mergewindowtest.Repo, "The owner's acceptance at a head")
	apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", "# Verification\n")
	h := mergewindowtest.NewHarness(t, database)
	apitest.WriteHead(t, database, mergewindowtest.Repo, 70, h.Origin.SHA("p11"), "open", issue.Key)
	deps := (*api.ServerDepsForTest(served))
	deps.GitHub = h.GitHubClient()
	return gateRig{handler: handler, served: served, gate: delivery.NewGateReader(deps, h.Evaluator.Worker), issue: issue.Key,
		repo: mergewindowtest.Repo, base: h.Origin.SHA("main")}, h
}

// ownBranch is the Legion branch of the one task of the rig's plan, or of its task default.
func ownBranch(r gateRig) string {
	return "legion/" + r.issue
}

func acceptancePlan(t *testing.T, r gateRig, steps []string, generation int) {
	t.Helper()
	acceptanceTasksPlan(t, r, generation, gatePlanTask{"a", steps})
}

// gatePlanTask is a task of a plan the daemon records on the rig's issue: its id and its steps.
type gatePlanTask struct {
	id    string
	steps []string
}

func acceptanceTasksPlan(t *testing.T, r gateRig, generation int, tasks ...gatePlanTask) {
	t.Helper()
	var body []map[string]any
	for _, task := range tasks {
		body = append(body, map[string]any{"id": task.id, "steps": task.steps, "needs": []string{}})
	}
	apitest.PutPlanRecordOK(t, r.handler, r.issue, uuid.NewString(), map[string]any{
		"actor": apitest.DaemonSessionOf("GATE"), "generation": generation, "source": "default", "tasks": body,
	})
}

func passOwnerAcceptance(t *testing.T, r gateRig, head string) string {
	t.Helper()
	return recordGateDaemonRun(t, r, 70, 2, workflowstore.RoleAcceptance, workflowstore.ResultPassed, head, apitest.At(15))
}

func recordGateDaemonRun(t *testing.T, r gateRig, number, place int, role, result, head string, now time.Time) string {
	t.Helper()
	return recordGateTaskRun(t, r, gateTaskRun{task: "a", number: number, place: place, generation: 1,
		role: role, result: result, head: head, now: now})
}

// gateTaskRun is a run the daemon records on the rig's issue: its task, the pull request it names,
// its place and generation, its role, its result and end commit where it has them, and when it
// started. An unproven run is written by a daemon session without proof.
type gateTaskRun struct {
	task               string
	number, place      int
	generation         int64
	role, result, head string
	now                time.Time
	unproven           bool
}

func recordGateTaskRun(t *testing.T, r gateRig, run gateTaskRun) string {
	t.Helper()
	step := workflowstore.StepWrite{
		ID: uuid.NewString(), Issue: r.issue, Task: new(run.task), Place: new(run.place),
		Kind: new(workflowstore.StepKindStep), Role: new(run.role), Generation: new(run.generation),
		StartedAt: new(run.now), PullRequest: &workflowstore.StepPullRequest{Repo: r.repo, Number: run.number},
	}
	if run.result != "" {
		step.Result, step.EndedAt = new(run.result), new(run.now)
	}
	if run.head != "" {
		step.EndCommit = new(run.head)
	}
	ctx := t.Context()
	if err := pgx.BeginFunc(ctx, api.ServerDepsForTest(r.served).Store.Pool, func(tx pgx.Tx) error {
		_, _, err := workflowstore.PutStep(ctx, tx, step, model.Actor{
			Kind: "session", ID: "legion-daemon:GATE", Proven: !run.unproven,
		}, run.now)
		return err
	}); err != nil {
		t.Fatalf("record daemon run of task %s on %s: %v", run.task, r.issue, err)
	}
	return step.ID
}

func requireAcceptanceReadiness(t *testing.T, r gateRig, head string, ready bool) {
	t.Helper()
	results, got := r.readinessAt(t, head, 70)
	if got.Ready != ready || !ready && string(got.Reason) != "issue_acceptance_not_passed" {
		t.Fatalf("owner acceptance at %s: results=%+v readiness=%+v; want ready=%v and an acceptance-specific refusal when held", head, results, got, ready)
	}
}

// testAssigneeAcceptanceAtAHead holds the assignee's acceptance rule of an issue Legion never ran,
// which has no plan: the assignee's acceptance of the pull request at its head, or across a merge
// of the base, passes, and no acceptance passes a pull request on the issue's Legion branch or one
// a daemon's run names. The last row holds the rule of an issue Legion runs: only the planned step
// of the pull request's own task counts, not the daemon's run of acceptance at another place.
func testAssigneeAcceptanceAtAHead(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name         string
		number       int
		movement     string
		branch       string
		legion, pass bool
	}{
		{name: "at the head of a non-Legion pull request", number: 70, pass: true},
		{name: "across a merge of the base", number: 70, movement: "base merge", pass: true},
		{name: "before an ordinary commit", number: 70, movement: "ordinary commit"},
		{name: "of another pull request at the same head", number: 71},
		{name: "on a Legion pull request without daemon acceptance", number: 70, legion: true},
		{name: "on the issue's Legion branch before any daemon step", number: 70, branch: "legion/GATE-1"},
		{name: "on a suffixed Legion branch before any daemon step", number: 70, branch: "legion/GATE-1.fix"},
		{name: "on another issue's Legion branch", number: 70, branch: "legion/GATE-10", pass: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r, h := newUnplannedAcceptanceGateRig(t)
			accepted := h.Origin.SHA("p11")
			head := accepted
			switch row.movement {
			case "base merge":
				head = h.Origin.SHA("m_apart")
				accepted = h.Origin.Git(t, h.Origin.Clone(t), "rev-parse", head+"^2")
			case "ordinary commit":
				head = h.Origin.Commit(t, h.Origin.Clone(t), accepted, "change after acceptance", map[string]string{"own.txt": "an own change\n"})
			}
			if branch := row.branch; branch != "" {
				r.Head(t, 70, branch, head, nil)
			} else if head != h.Origin.SHA("p11") {
				r.Head(t, 70, "b70", head, nil)
			}
			if row.number != 70 {
				r.Head(t, row.number, "b71", accepted, nil)
			}
			if row.legion {
				recordGateDaemonRun(t, r, 70, 1, "implementer", "", "", h.Clock.Now())
			}
			if _, err := api.ServerDepsForTest(r.served).Store.Pool.Exec(t.Context(), `update issues set assignee = 'alice' where key = $1`, r.issue); err != nil {
				t.Fatalf("make alice the assignee of %s: %v", r.issue, err)
			}
			id := workflowstore.AcceptanceStepID(r.issue, r.repo, row.number, accepted)
			written := apitest.DispatchRequest(t, r.handler, http.MethodPut, "/api/v2/issues/"+r.issue+"/steps/"+id, map[string]any{
				"task": "assignee-acceptance", "step": 1, "kind": "step", "role": "acceptance", "generation": 1,
				"result": "passed", "ended_at": apitest.At(20), "repo": r.repo, "pull_request": row.number, "end_commit": accepted,
			}, "alice")
			if written.Code != http.StatusOK {
				t.Fatalf("record assignee acceptance: status=%d body=%s", written.Code, written.Body.String())
			}
			results, readiness := r.readinessAt(t, head, 70)
			if !results.AcceptanceRequired || results.AcceptancePassed != row.pass || readiness.Ready != row.pass ||
				!row.pass && readiness.Reason != mergebot.LeftOutIssueAcceptanceNotPassed {
				t.Fatalf("gate=%+v readiness=%+v; want required acceptance, pass=%t, and an acceptance-specific refusal when held",
					results, readiness, row.pass)
			}
		})
	}
	t.Run("a daemon run outside the planned acceptance", func(t *testing.T) {
		t.Parallel()
		r, h := newAcceptanceGateRig(t, true)
		head := h.Origin.SHA("p11")
		recordGateDaemonRun(t, r, 70, 3, workflowstore.RoleAcceptance, workflowstore.ResultPassed, head, h.Clock.Now())
		run, found, err := workflowstore.AcceptanceForPR(t.Context(), api.ServerDepsForTest(r.served).Store.Pool, r.issue, r.repo, 70, "b70")
		if commit, accepted := workflowstore.AcceptedCommit(run); err != nil || !found || !accepted || commit != head {
			t.Fatalf("per-PR acceptance = %+v, found=%v, err=%v; want a pass at %s before testing the missing plan step", run, found, err, head)
		}

		results, readiness := r.readinessAt(t, head, 70)
		if !results.AcceptanceRequired || results.AcceptancePassed || readiness.Ready ||
			readiness.Reason != mergebot.LeftOutIssueAcceptanceNotPassed {
			t.Fatalf("gate=%+v readiness=%+v; want required acceptance, pass=false, and an acceptance-specific refusal when held",
				results, readiness)
		}

		passOwnerAcceptance(t, r, head)
		requireAcceptanceReadiness(t, r, head, true)
	})
}

func testOtherProjectsDaemonAcceptanceAtAHead(t *testing.T) {
	t.Parallel()
	rig := testserver.NewBrokerTokenRig(t)
	apitest.CreateAdviceProject(t, rig.Handler, "INFRA")
	apitest.CreateAdviceProject(t, rig.Handler, "LEG")
	issue := testserver.CreateAdviceIssue(t, rig.Handler, "LEG", "Acceptance recorded by the INFRA daemon", nil).Key
	caller := testserver.NewBrokerCaller(t)
	const token, repo, number = "infra-daemon-token", "acme/widgets", 70
	rig.Broker.Says(token, testserver.LiveDaemonTokenOf(caller.Jkt, "INFRA"))
	write := func(path string, body map[string]any) {
		t.Helper()
		body["actor"] = apitest.DaemonSessionOf("INFRA")
		resp := rig.Serve(caller.Presenting(t, http.MethodPut, "/api/v2/issues/"+issue+path, token, body))
		if resp.Code != http.StatusOK {
			t.Fatalf("INFRA daemon writes %s on %s: HTTP %d, %s", path, issue, resp.Code, resp.Body.String())
		}
	}
	write("/plans/"+uuid.NewString(), map[string]any{
		"generation": 1, "source": "default",
		"tasks": []map[string]any{{"id": "a", "steps": []string{"implementer", "acceptance:owner"}, "needs": []string{}}},
	})
	id := uuid.NewString()
	write("/steps/"+id, map[string]any{
		"task": "a", "step": 2, "kind": "step", "role": "acceptance", "generation": 1,
		"started_at": apitest.At(10), "result": "passed", "ended_at": apitest.At(15), "repo": repo, "pull_request": number,
	})
	write("/steps/"+id+"/commit-set", map[string]any{"end_commit": apitest.HeadCommit})

	step, found, err := workflowstore.AcceptanceForPR(t.Context(), rig.Database.Pool, issue, repo, number, "")
	commit, accepted := workflowstore.AcceptedCommit(step)
	if err != nil || !found || step.ID != id || !accepted || commit != apitest.HeadCommit {
		t.Fatalf("per-pull-request acceptance: step=%+v, found=%t, err=%v; want run %s to accept %s", step, found, err, id, apitest.HeadCommit)
	}
	passed, err := delivery.GateReaderAcceptanceAtForTest(delivery.NewGateReader(rig.Deps, nil), t.Context(), issue, apitest.HeadCommit, repo, "", number, "legion/"+issue)
	if err != nil || !passed {
		t.Fatalf("gate acceptance: passed=%t, err=%v; want both readers to accept the planned run by the INFRA daemon", passed, err)
	}
}

// TestTheMergeBotRequiresAcceptanceAndAnOpenDesignGateOnALegionBranch: the pull request on a
// task's branch, the task's own, needs that task's acceptance and the open design gate: the
// issue's branch for the one task a, and legion/<issue>.compiler for the task compiler of two.
func TestTheMergeBotRequiresAcceptanceAndAnOpenDesignGateOnALegionBranch(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ suffix, task string }{{"", "a"}, {".compiler", "compiler"}} {
		t.Run("legion/KEY"+row.suffix, func(t *testing.T) {
			t.Parallel()
			r, h := newUnplannedAcceptanceGateRig(t)
			tasks := []gatePlanTask{{"a", []string{"implementer", "acceptance:owner"}}}
			if row.task != "a" {
				tasks = append(tasks, gatePlanTask{row.task, []string{"implementer", "acceptance:owner"}})
			}
			acceptanceTasksPlan(t, r, 1, tasks...)
			head := h.Origin.SHA("p11")
			branch := "legion/" + r.issue + row.suffix
			r.Head(t, 70, branch, head, nil)
			pr := gatePullRequest(r.issue, head, 70)
			pr.HeadRef = branch
			mergewindowtest.SetGitHubInputs(&pr, r.base)
			snapshot := mergewindow.Snapshot{Repo: r.repo, DefaultBranch: "main", BaseSHA: r.base, PullRequests: []mergewindow.PullRequest{pr}}
			pool := api.ServerDepsForTest(r.served).Store.Pool
			view := mergebot.View{Bot: &mergebot.Bot{
				Modes: mergebot.Modes{r.repo: mergebot.ModeStage}, Stagings: mergebotstore.New(pool), Results: r.gate.ResultsAt,
			}}
			setGate := func(open bool) {
				t.Helper()
				_, err := pool.Exec(t.Context(), `insert into design_gate_publications(issue,published_at,open,open_present)
					values($1,now(),$2,true) on conflict(issue) do update set open=excluded.open`, r.issue, open)
				if err != nil {
					t.Fatal(err)
				}
			}
			check := func(state string, want bool) {
				t.Helper()
				got := view.WouldTake(t.Context(), snapshot, pr, r.base)
				if got.Take != want || got.Unread != "" {
					t.Errorf("%s: would take = %+v; want %t and fully read", state, got, want)
				}
			}

			check("neither gate nor acceptance", false)
			setGate(true)
			check("open gate without acceptance", false)
			setGate(false)
			recordGateTaskRun(t, r, gateTaskRun{task: row.task, number: 70, place: 2, generation: 1,
				role: workflowstore.RoleAcceptance, result: workflowstore.ResultPassed, head: head, now: apitest.At(15)})
			check("acceptance without open gate", false)
			setGate(true)
			check("both acceptance and open gate", true)
		})
	}
}

// TestTheMergeBotAsksNoAcceptanceOfAPullRequestWhoseTaskHasNoAcceptanceStep: on an issue Legion
// runs, the own pull request of a task without an acceptance:owner step needs its approval and its
// checks only, with neither the daemon's acceptance nor the assignee's (INFRA-7964). The control,
// an issue Legion never ran, still needs the assignee's acceptance of the pull request, and a
// person who is not the assignee cannot record it.
func TestTheMergeBotAsksNoAcceptanceOfAPullRequestWhoseTaskHasNoAcceptanceStep(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		legion bool
	}{{"Legion", true}, {"off Legion", false}} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			var r gateRig
			var h *mergewindowtest.Harness
			if row.legion {
				r, h = newAcceptanceGateRig(t, false)
			} else {
				r, h = newUnplannedAcceptanceGateRig(t)
			}
			head := h.Origin.SHA("p11")
			if _, err := api.ServerDepsForTest(r.served).Store.Pool.Exec(t.Context(), `update issues set assignee = 'alice' where key = $1`, r.issue); err != nil {
				t.Fatal(err)
			}
			if row.legion {
				requireAcceptanceReadiness(t, r, head, true)
				return
			}
			writePerson := func(name string) int {
				id := workflowstore.AcceptanceStepID(r.issue, r.repo, 70, head)
				return apitest.DispatchRequest(t, r.handler, http.MethodPut, "/api/v2/issues/"+r.issue+"/steps/"+id, map[string]any{
					"task": "assignee-acceptance", "step": 1, "kind": "step", "role": "acceptance", "generation": 1,
					"result": "passed", "ended_at": apitest.At(20), "repo": r.repo, "pull_request": 70, "end_commit": head,
				}, name).Code
			}
			requireAcceptanceReadiness(t, r, head, false)
			if code := writePerson("bob"); code != http.StatusForbidden {
				t.Fatalf("write an acceptance as a person who is not the assignee: HTTP %d, want 403", code)
			}
			requireAcceptanceReadiness(t, r, head, false)
			if code := writePerson("alice"); code != http.StatusOK {
				t.Fatalf("record the assignee's acceptance: HTTP %d", code)
			}
			requireAcceptanceReadiness(t, r, head, true)
		})
	}
}

func TestTheMergeBotLeavesOutAnIssueWhoseAcceptanceHasNotPassed(t *testing.T) {
	t.Parallel()
	r, h := newAcceptanceGateRig(t, true)
	head := h.Origin.SHA("p11")
	requireAcceptanceReadiness(t, r, head, false)
	id := passOwnerAcceptance(t, r, "")
	requireAcceptanceReadiness(t, r, head, false)
	apitest.PutCommitsOK(t, r.handler, "/api/v2", r.issue, id, map[string]any{"actor": apitest.DaemonSessionOf("GATE"), "end_commit": head})
	requireAcceptanceReadiness(t, r, head, true)
}

// On a Legion issue the gate counts the daemon's run of the owner's acceptance alone: the issue's
// assignee's own acceptance at the plan's acceptance step, passed at the head with a later start
// than any daemon run, does not ready it; the daemon's pass then does, and a later failed
// acceptance of the assignee's does not take that away.
func TestTheMergeBotCountsNoAcceptanceAPersonRecorded(t *testing.T) {
	t.Parallel()
	r, h := newAcceptanceGateRig(t, true)
	head := h.Origin.SHA("p11")
	r.Head(t, 70, "legion/"+r.issue, head, nil)
	if _, err := api.ServerDepsForTest(r.served).Store.Pool.Exec(t.Context(), `update issues set assignee = 'alice' where key = $1`, r.issue); err != nil {
		t.Fatalf("make alice the assignee of %s: %v", r.issue, err)
	}
	hers := func(started time.Time, result string) {
		t.Helper()
		id := uuid.NewString()
		written := apitest.DispatchRequest(t, r.handler, http.MethodPut, "/api/v2/issues/"+r.issue+"/steps/"+id, map[string]any{
			"task": "a", "step": 2, "kind": "step", "role": "acceptance", "generation": 1,
			"started_at": started, "result": result, "ended_at": started.Add(time.Minute),
		}, "alice")
		if written.Code != http.StatusOK {
			t.Fatalf("alice's acceptance: status=%d body=%s, want 200", written.Code, written.Body.String())
		}
		commits := apitest.DispatchRequest(t, r.handler, http.MethodPut, "/api/v2/issues/"+r.issue+"/steps/"+id+"/commit-set",
			map[string]any{"end_commit": head}, "alice")
		if commits.Code != http.StatusOK {
			t.Fatalf("alice's accepted head: status=%d body=%s, want 200", commits.Code, commits.Body.String())
		}
	}
	hers(apitest.At(20), "passed")
	requireAcceptanceReadiness(t, r, head, false)
	passOwnerAcceptance(t, r, head)
	requireAcceptanceReadiness(t, r, head, true)
	hers(apitest.At(30), "failed")
	requireAcceptanceReadiness(t, r, head, true)
}

// An acceptance carries neither to an ordinary commit on the accepted head nor to a merge of
// another task's branch into it. The merge is there for the base that the gate sends the worker:
// an ordinary commit is refused whatever base it sends.
func TestTheMergeBotDoesNotCarryAcceptanceAcrossAnOwnCommit(t *testing.T) {
	t.Parallel()
	r, h := newAcceptanceGateRig(t, true)
	accepted := h.Origin.SHA("p11")
	passOwnerAcceptance(t, r, accepted)
	requireAcceptanceReadiness(t, r, accepted, true)
	work := h.Origin.Clone(t)
	own := h.Origin.Commit(t, work, accepted, "change after acceptance", map[string]string{"own.txt": "an own change\n"})
	apitest.WriteHead(t, api.ServerDepsForTest(r.served).Store, mergewindowtest.Repo, 70, own, "open", r.issue)
	requireAcceptanceReadiness(t, r, own, false)

	h.Origin.Git(t, work, "checkout", "--quiet", "--detach", accepted)
	h.Origin.Git(t, work, "merge", "--quiet", "--no-ff", "--no-edit", h.Origin.SHA("p14"))
	merged := h.Origin.Git(t, work, "rev-parse", "HEAD")
	h.Origin.Push(t, work, merged)
	apitest.WriteHead(t, api.ServerDepsForTest(r.served).Store, mergewindowtest.Repo, 70, merged, "open", r.issue)
	requireAcceptanceReadiness(t, r, merged, false)
}

// TestTheMergeBotCarriesAcceptanceAcrossAMergeOfTheBaseWhateverItRecords carries the owner's
// acceptance at the accepted head, p11, to a two-parent merge of the base into it whose tree no
// clean re-merge of its parents writes: one that resolves a conflict at s5, which p11 and the base
// both edit, one that adds a file neither parent has, and one that drops a non-conflicting
// addition from the base. The worker lists each as a conflict merge, not forward-merge-only.
func TestTheMergeBotCarriesAcceptanceAcrossAMergeOfTheBaseWhateverItRecords(t *testing.T) {
	t.Parallel()
	s5 := func(line string) string { return "s1\ns2\ns3\ns4\n" + line + "\ns6\ns7\ns8\ns9\n" }
	for _, row := range []struct {
		name         string
		base, merged map[string]string
		overClean    bool
		drop         string
	}{
		{"a merge that resolves a conflict", map[string]string{"s.txt": s5("s5 base")}, map[string]string{"s.txt": s5("s5 base and priority")}, false, ""},
		{"a merge that adds a file neither parent has", map[string]string{"base.txt": "a base change\n"}, map[string]string{"edit.txt": "an edit the merge adds\n"}, true, ""},
		{"a merge that drops a non-conflicting base edit", map[string]string{"base.txt": "keep this base change\n", "drop.txt": "omit this base change\n"}, nil, true, "drop.txt"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r, h := newAcceptanceGateRig(t, true)
			accepted := h.Origin.SHA("p11")
			passOwnerAcceptance(t, r, accepted)
			work := h.Origin.Clone(t)
			base := h.Origin.Commit(t, work, h.Origin.SHA("main"), "advance the base", row.base)
			h.Origin.Git(t, work, "checkout", "--quiet", "--detach", accepted)
			if row.overClean {
				h.Origin.Git(t, work, "merge", "--quiet", "--no-ff", "--no-edit", base)
			}
			if row.drop != "" {
				h.Origin.Git(t, work, "rm", "--quiet", "--", row.drop)
			}
			for name, content := range row.merged {
				if err := os.WriteFile(filepath.Join(work, name), []byte(content), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			h.Origin.Git(t, work, "add", "-A")
			head := h.Origin.Git(t, work, "commit-tree", "-m", "merge the base", "-p", accepted, "-p", base, h.Origin.Git(t, work, "write-tree"))
			h.Origin.Push(t, work, head)
			proof, err := h.Evaluator.Worker.ForwardMerges(t.Context(), conflicts.ForwardMergeRequest{Repo: r.repo, Base: base,
				Pairs: []conflicts.ForwardMergePair{{From: accepted, To: head}}})
			if err != nil || len(proof.Answers) != 1 || proof.Answers[0].ForwardMergeOnly || !slices.Equal(proof.Answers[0].ConflictMerges, []string{head}) {
				t.Fatalf("the worker's answer for %s..%s: %+v, error %v; want %s listed as a conflict merge, not forward-merge-only", accepted, head, proof, err, head)
			}
			apitest.WriteHead(t, api.ServerDepsForTest(r.served).Store, mergewindowtest.Repo, 70, head, "open", r.issue)
			h.Exec(`update merge_window_repositories set base_sha = $1 where repo = $2`, base, mergewindowtest.Repo)
			r.base = base
			requireAcceptanceReadiness(t, r, head, true)
		})
	}
}

// TestTheMergeBotCarriesAcceptanceAcrossACleanMergeFromAnOlderWorker carries the owner's
// acceptance at p11 to a clean merge of the base into it through a worker built before
// base_merges_only was added: the worker in front of the real one keeps the real answer but drops
// that key, so only forward_merge_only can carry it.
func TestTheMergeBotCarriesAcceptanceAcrossACleanMergeFromAnOlderWorker(t *testing.T) {
	t.Parallel()
	r, h := newAcceptanceGateRig(t, true)
	accepted := h.Origin.SHA("p11")
	passOwnerAcceptance(t, r, accepted)
	work := h.Origin.Clone(t)
	base := h.Origin.Commit(t, work, h.Origin.SHA("main"), "advance the base", map[string]string{"base.txt": "a base change\n"})
	h.Origin.Git(t, work, "checkout", "--quiet", "--detach", accepted)
	h.Origin.Git(t, work, "merge", "--quiet", "--no-ff", "--no-edit", base)
	head := h.Origin.Git(t, work, "rev-parse", "HEAD")
	h.Origin.Push(t, work, head)
	var calls atomic.Int64
	worker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
		var input conflicts.ForwardMergeRequest
		if err := json.NewDecoder(request.Body).Decode(&input); err != nil {
			t.Error(err)
			http.Error(w, "invalid worker request", http.StatusBadRequest)
			return
		}
		answer, err := h.Evaluator.Worker.ForwardMerges(request.Context(), input)
		if err != nil {
			t.Error(err)
			http.Error(w, "forward-merge read failed", http.StatusBadGateway)
			return
		}
		calls.Add(1)
		type oldAnswer struct {
			Pair             conflicts.ForwardMergePair `json:"pair"`
			ForwardMergeOnly bool                       `json:"forward_merge_only"`
			ConflictMerges   []string                   `json:"conflict_merges"`
			Error            string                     `json:"error,omitempty"`
		}
		out := struct {
			Answers []oldAnswer `json:"answers"`
		}{}
		for _, a := range answer.Answers {
			out.Answers = append(out.Answers, oldAnswer{a.Pair, a.ForwardMergeOnly, a.ConflictMerges, a.Error})
		}
		if err := json.NewEncoder(w).Encode(out); err != nil {
			t.Error(err)
		}
	}))
	testcleanup.Add(t, worker.Close)
	(*delivery.GateReaderWorkerForTest(r.gate)) = conflicts.NewClient(worker.URL, worker.Client())
	apitest.WriteHead(t, api.ServerDepsForTest(r.served).Store, mergewindowtest.Repo, 70, head, "open", r.issue)
	h.Exec(`update merge_window_repositories set base_sha = $1 where repo = $2`, base, mergewindowtest.Repo)
	r.base = base
	requireAcceptanceReadiness(t, r, head, true)
	if got := calls.Load(); got != 1 {
		t.Fatalf("the older worker answered %d carry reads, want one", got)
	}
}

// TestTheMergeBotRequiresAnAcceptanceWithoutAPlanAndAfterAPlanChanges: an issue Legion never ran
// needs an acceptance, and on an issue Legion runs the newest plan's own task decides. Task a of
// the first plan has no acceptance:owner step, so #70 needs none; the second plan gives a that step,
// which a pass in the first plan's generation does not fill, and a pass in the second plan's does.
func TestTheMergeBotRequiresAnAcceptanceWithoutAPlanAndAfterAPlanChanges(t *testing.T) {
	t.Parallel()
	t.Run("no plan", func(t *testing.T) {
		r := newGateRig(t, "# Verification\n")
		plan, err := workflowstore.NewestPlan(t.Context(), api.ServerDepsForTest(r.served).Store.Pool, r.issue)
		if err != nil || plan != nil {
			t.Fatalf("no-plan fixture has plan=%+v, error=%v; want no plan", plan, err)
		}
		requireAcceptanceReadiness(t, r, apitest.HeadCommit, false)
	})
	t.Run("default plan without acceptance, then with it", func(t *testing.T) {
		r, h := newAcceptanceGateRig(t, false)
		head := h.Origin.SHA("p11")
		requireAcceptanceReadiness(t, r, head, true)
		acceptancePlan(t, r, []string{"implementer", "acceptance:owner"}, 2)
		requireAcceptanceReadiness(t, r, head, false)
		passOwnerAcceptance(t, r, head)
		requireAcceptanceReadiness(t, r, head, false)
		recordGateTaskRun(t, r, gateTaskRun{task: "a", number: 70, place: 2, generation: 2,
			role: workflowstore.RoleAcceptance, result: workflowstore.ResultPassed, head: head, now: apitest.At(16)})
		requireAcceptanceReadiness(t, r, head, true)
	})
}

func TestTheMergeBotLeavesOutAHeadWhenItsAcceptanceReadFails(t *testing.T) {
	t.Parallel()
	r, h := newAcceptanceGateRig(t, true)
	head := h.Origin.SHA("p11")
	id := passOwnerAcceptance(t, r, head)
	requireAcceptanceReadiness(t, r, head, true)

	pool := api.ServerDepsForTest(r.served).Store.Pool
	tag, err := pool.Exec(t.Context(), `
		update workflow_nodes set attributes = jsonb_set(attributes, '{role}', '17'::jsonb)
		where kind = 'step' and id = $1`, id)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("make acceptance step %s unreadable: rows=%d error=%v", id, tag.RowsAffected(), err)
	}
	results, readErr := r.gate.ResultsAt(t.Context(), r.issue, head, r.repo, r.base, 70)

	pr := gatePullRequest(r.issue, head, 70)
	mergewindowtest.SetGitHubInputs(&pr, r.base)
	var passAt time.Time
	if err := pool.QueryRow(t.Context(), `select clock_timestamp()`).Scan(&passAt); err != nil {
		t.Fatal(err)
	}
	records := mergebotstore.New(pool)
	var logged logtest.Buffer
	bot := &mergebot.Bot{Modes: mergebot.Modes{r.repo: mergebot.ModePrint}, GroupSizes: mergebot.GroupSizes{r.repo: 4},
		Store: records, Results: r.gate.ResultsAt, Now: func() time.Time { return passAt },
		Log: slog.New(slog.NewJSONHandler(&logged, nil))}
	bot.OnEvaluation(t.Context(), r.repo, mergewindow.Snapshot{Repo: r.repo, DefaultBranch: "main", BaseSHA: r.base, GitHubReadinessCompleteAt: &passAt,
		PullRequests: []mergewindow.PullRequest{pr}}, mergewindow.Evaluation{PassAt: passAt, Judgement: storetest.Judgement(t, pool, passAt),
		Admissions: []mergewindow.Admission{{Number: 70, Head: head, Kind: mergewindow.Free}}})
	bot.Step(t.Context())
	group, held, err := records.LastGroup(t.Context(), r.repo)
	if err != nil || !held || len(group.Members) != 0 || len(group.LeftOut) != 1 ||
		group.LeftOut[0].Number != 70 || group.LeftOut[0].Reason != mergebot.LeftOutFactNotRead ||
		group.LeftOut[0].Fact != mergebot.LeftOutFactIssueResults || results.Read || results.AcceptancePassed || readErr == nil {
		t.Fatalf("failed acceptance read: results=%+v read_error=%v group=%+v held=%v store_error=%v; want no member, no accepted fact and fact_not_read/issue_results",
			results, readErr, group, held, err)
	}
	var decodeErr *json.UnmarshalTypeError
	if !errors.As(readErr, &decodeErr) || decodeErr.Field != "role" || decodeErr.Value != "number" {
		t.Fatalf("acceptance read failed with %v; want the injected step-role decoding error", readErr)
	}
	t.Logf("acceptance read error: %v; recorded reason=%s fact=%s; bot log: %s",
		readErr, group.LeftOut[0].Reason, group.LeftOut[0].Fact, logged.String())
}

type acceptanceMintTransport struct {
	base        http.RoundTripper
	scopedMints atomic.Int64
}

func (m *acceptanceMintTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	scoped := false
	if r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/access_tokens") && r.GetBody != nil {
		body, err := r.GetBody()
		if err != nil {
			return nil, err
		}
		var grant struct {
			RepositoryIDs []int64           `json:"repository_ids"`
			Permissions   map[string]string `json:"permissions"`
		}
		err = json.NewDecoder(body).Decode(&grant)
		_ = body.Close()
		if err != nil {
			return nil, err
		}
		scoped = len(grant.RepositoryIDs) == 1 && len(grant.Permissions) == 1 && grant.Permissions["contents"] == "read"
	}
	response, err := m.base.RoundTrip(r)
	if err != nil || !scoped || response.StatusCode != http.StatusCreated || m.scopedMints.Add(1) != 1 {
		return response, err
	}
	body, err := io.ReadAll(response.Body)
	_ = response.Body.Close()
	if err != nil {
		return nil, err
	}
	var answer map[string]json.RawMessage
	if err := json.Unmarshal(body, &answer); err != nil {
		return nil, err
	}
	answer["expires_at"], err = json.Marshal(time.Now().Add(50 * time.Second))
	if err != nil {
		return nil, err
	}
	body, err = json.Marshal(answer)
	if err != nil {
		return nil, err
	}
	response.Body = io.NopCloser(bytes.NewReader(body))
	response.ContentLength = int64(len(body))
	response.Header.Del("Content-Length")
	return response, nil
}

func TestTheAcceptanceCarryUsesOnlyARepositoryContentsToken(t *testing.T) {
	t.Parallel()
	r, h := newAcceptanceGateRig(t, true)
	head := h.Origin.SHA("m_apart")
	accepted := h.Origin.Git(t, h.Origin.Clone(t), "rev-parse", head+"^2")
	passOwnerAcceptance(t, r, accepted)
	apitest.WriteHead(t, api.ServerDepsForTest(r.served).Store, r.repo, 70, head, "open", r.issue)
	transport := http.DefaultTransport.(*http.Transport).Clone()
	testcleanup.Add(t, transport.CloseIdleConnections)
	mints := &acceptanceMintTransport{base: transport}
	api.ServerDepsForTest(api.GateReaderSForTest(r.gate)).GitHub = h.GitHubClient(githubapp.WithHTTPClient(&http.Client{Transport: mints}))
	var workerCalls atomic.Int64
	worker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
		workerCalls.Add(1)
		var input conflicts.ForwardMergeRequest
		if err := json.NewDecoder(request.Body).Decode(&input); err != nil {
			t.Error(err)
			http.Error(w, "invalid worker request", http.StatusBadRequest)
			return
		}
		if input.FetchToken != "fake merge-window contents token" {
			t.Errorf("acceptance worker received %q; want its repository-scoped contents token", input.FetchToken)
			http.Error(w, "repository-scoped contents token required", http.StatusForbidden)
			return
		}
		answer, err := h.Evaluator.Worker.ForwardMerges(request.Context(), input)
		if err != nil {
			t.Error(err)
			http.Error(w, "forward-merge read failed", http.StatusBadGateway)
			return
		}
		if err := json.NewEncoder(w).Encode(answer); err != nil {
			t.Error(err)
		}
	}))
	testcleanup.Add(t, worker.Close)
	(*delivery.GateReaderWorkerForTest(r.gate)) = conflicts.NewClient(worker.URL, worker.Client())
	for range 3 {
		requireAcceptanceReadiness(t, r, head, true)
	}
	if got := workerCalls.Load(); got != 3 {
		t.Fatalf("the acceptance path made %d worker calls, want three real carry reads", got)
	}
	if got := mints.scopedMints.Load(); got != 2 {
		t.Fatalf("the acceptance path made %d scoped mints, want the near-expiry mint renewed once and then reused", got)
	}
}
