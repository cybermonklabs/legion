//go:build testhooks

package issues_test

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/cirecord"
	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

const (
	formRepo     = "acme/widgets"
	probedPull   = 21
	personPull   = 41
	personBranch = "feature/x"
	formCheck    = "counts"
)

var formDay = time.Date(2026, 11, 16, 0, 0, 0, 0, time.UTC)

type runForm int

const (
	olderForm runForm = iota
	newForm
	bothForms
)

type formRun struct {
	id, kind, role, roleType, task, agent string
	sessions                              []string
	start                                 time.Time
	end                                   *time.Time
	result, commit, report                string
	model, startCommit                    string
	pull                                  int
	generation                            int64
}

func (r formRun) session() string { return r.sessions[len(r.sessions)-1] }

func (r formRun) revision() string {
	return strings.ReplaceAll(r.id, "-", "") + "00000000"
}

func (r formRun) placeKey() string { return "place-" + r.id }

type runsOfBothForms struct {
	testserver.TaskWorkflowRig
	team              testserver.TaskWorkflowRig
	shown, hidden     map[string]formRun
	silent            formRun
	insider, outsider testserver.TourCaller

	silentLaunch map[string]any
}

type formCase struct {
	name      string
	form      runForm
	private   bool
	key       string
	run       formRun
	roleType  string
	firstType string
	running   bool
	waiting   bool
	failed    bool
	passed    bool
	restarted bool
}

func newRunsOfBothForms(t *testing.T) *runsOfBothForms {
	t.Helper()
	ci := &apitest.ListenerBridgeFixture{}
	whole := cirecord.State{Owner: "acme", Repo: "widgets", Number: strconv.Itoa(probedPull), SHA: apitest.HeadCommit, RunsWhole: true}
	whole.SettledHash = whole.Hash()
	ci.SetNumber(whole.Number, whole)
	tour := testserver.NewRouteTourServing(t, func(mux api.RouteMux, lifetime context.Context, deps core.Deps) *api.ServerForTest {
		deps.StagedCI, deps.CIRecords = true, ci
		return api.RegisterForTest(mux, lifetime, deps)
	})
	issue := tour.Issue(t)
	rig := testserver.TaskWorkflowRig{RouteTour: tour, Issue: issue,
		Daemon: testserver.OutageByItsDaemon(t, tour, core.LegionProjectOfForTest(issue.Key), nil).As}
	f := &runsOfBothForms{
		TaskWorkflowRig: rig,
		team:            testserver.TaskWorkflowRig{RouteTour: rig.RouteTour, Issue: rig.RouteTour.Issue(t)},
		shown:           map[string]formRun{}, hidden: map[string]formRun{},
		insider: testserver.TourPerson("alice"), outsider: testserver.TourPerson("bob"),
	}
	rig.ServeRepositoryRead(formRepo)
	testserver.SetDefaultRepository(t, rig.Handler, f.project(), formRepo)
	apitest.SeedExec(t, rig.Database, "the restricted project", `update projects set visibility = 'private' where key = $1`, f.teamProject())

	f.takeSilent(t)
	for hour, one := range f.cases() {
		f.seed(t, one, formDay.Add(time.Duration(hour+1)*time.Hour))
	}
	f.recordResult(t)
	apitest.SeedExec(t, rig.Database, "the project's approval of the spec", `update projects set gated_steps = '{spec}' where key = $1`, f.project())
	return f
}

func (f *runsOfBothForms) project() string     { return core.LegionProjectOfForTest(f.Issue.Key) }
func (f *runsOfBothForms) teamProject() string { return core.LegionProjectOfForTest(f.team.Issue.Key) }

func (f *runsOfBothForms) cases() []formCase {
	step := func(task, role string) formRun {
		return formRun{kind: "step", role: role, task: task, generation: 1}
	}
	merge := func(task string, pull int) formRun {
		return formRun{kind: "merge", role: "merger", task: task, pull: pull, generation: 1}
	}
	probe := step("ended", "prober")
	probe.pull = probedPull
	planning := formRun{kind: "step", role: "planner", task: "@plan"}
	return []formCase{
		{name: "older step", form: olderForm, run: step("older", "drafter"), roleType: "implementation"},
		{name: "older merge", form: olderForm, run: merge("older", 11)},
		{name: "imported step", form: bothForms, key: "default/imported", run: step("imported", "porter"), roleType: "implementation", firstType: "testing", restarted: true},
		{name: "imported merge", form: bothForms, key: "generated/merger/1/default/imported", run: merge("imported", 12), passed: true},
		{name: "imported step of two results", form: bothForms, key: "default/disputed", run: step("disputed", "arbiter"), roleType: "review", failed: true, passed: true},
		{name: "ended step", form: newForm, key: "default/ended", run: probe, roleType: "testing"},
		{name: "ended merge", form: newForm, key: "generated/merger/1/default/ended", run: merge("ended", 13)},
		{name: "step", form: newForm, private: true, key: "default/lent", run: step("lent", "mason"), roleType: "implementation", failed: true},
		{name: "merge", form: newForm, private: true, key: "generated/merger/1/default/lent", run: merge("lent", 14)},
		{name: "older step", form: olderForm, private: true, run: step("lent-older", "scribe"), roleType: "implementation"},
		{name: "acceptance", form: newForm, key: "default/accept", run: step("accept", "acceptance")},
		{name: "acceptance", form: newForm, private: true, key: "default/accept", run: step("accept", "acceptance")},
		{name: "planning", form: newForm, key: "@plan", run: planning},
		{name: "running merge", form: newForm, key: "generated/merger/1/default/running", run: merge("running", 15), running: true},
		{name: "running step", form: newForm, key: "default/running", run: step("running", "builder"), roleType: "implementation", running: true, restarted: true},
		{name: "step whose next start has no session yet", form: newForm, key: "default/waiting", run: step("waiting", "fitter"), roleType: "implementation", waiting: true},
	}
}

func (f *runsOfBothForms) takeSilent(t *testing.T) {
	t.Helper()
	authored := func(id, role, roleType string) map[string]any {
		return map[string]any{"id": id, "role": role, "type": roleType, "needs": []string{}, "merges": false}
	}
	audit := authored("audit", "auditor", "review")
	audit["repository"], audit["pull_request"] = formRepo, personPull
	f.silent = formRun{kind: "step", role: "auditor", roleType: "review", task: "audit", pull: personPull, generation: 1,
		sessions: []string{"session-silent"}, startCommit: apitest.NewHeadCommit}
	apitest.WriteHead(t, f.Database, formRepo, personPull, apitest.NewHeadCommit, "open", f.Issue.Key)
	apitest.SeedExec(t, f.Database, "the branch a person opened the pull request on", `
		with named as (
			update pull_request_heads set head_ref = $3 where repo = $1 and number = $2
			returning repo, number, head_sha, event_at, pull_repository_id, pull_request_id
		)
		insert into merge_bot_pull_request_claims (repo, number, head_sha, updated_at, body_issue_key, head_in_repo,
			verified_pull_repository_id, verified_pull_request_id)
		select repo, number, head_sha, event_at, $4, true, pull_repository_id, pull_request_id from named`, formRepo, personPull, personBranch, f.Issue.Key)
	f.SetPlan(t, authored("older", "drafter", "implementation"), authored("imported", "porter", "implementation"),
		authored("ended", "prober", "testing"), authored("lent", "mason", "implementation"),
		authored("lent-older", "scribe", "implementation"), authored("running", "builder", "implementation"), authored("waiting", "fitter", "implementation"), authored("disputed", "arbiter", "review"), audit)
	team := uuid.NewString()
	f.silent.id = f.Take(t, "audit", team)
	f.silentLaunch = map[string]any{
		"team_run": team, "session": "", "binding_id": uuid.NewString(), "readiness_revision": f.LaunchRevision(t, f.silent.id),
	}
	f.putSilentLaunch(t)
	if err := f.Database.Pool.QueryRow(t.Context(), `select started_at from workflow_task_attempts where issue_key = $1 and id = $2::uuid`,
		f.Issue.Key, f.silent.id).Scan(&f.silent.start); err != nil {
		t.Fatalf("read the start of the attempt without a session: %v", err)
	}
}

func (f *runsOfBothForms) putSilentLaunch(t *testing.T) {
	t.Helper()
	apitest.WantStatus(t, "put the start of the attempt without a session", f.Call(t, http.MethodPut,
		"/runs/"+f.silent.id+"/launches/1"+apitest.DurableReportBind, f.Daemon, f.silentLaunch), http.StatusOK)
}

func (f *runsOfBothForms) seed(t *testing.T, one formCase, hour time.Time) {
	t.Helper()
	run, project, runs := one.run, f.project(), f.shown
	if one.private {
		project, runs = f.teamProject(), f.hidden
	}
	run.id = uuid.NewString()
	run.agent = strings.ToLower("legion-" + project + "-" + f.Issue.Key + "-" + run.role)
	label := strings.ReplaceAll(one.name, " ", "-")
	if one.private {
		label = "private-" + label
	}
	run.sessions = []string{"session-" + label}
	run.start, run.roleType = hour.Add(10*time.Minute), one.roleType
	ended := hour.Add(40 * time.Minute)
	switch {
	case one.running:
	case one.waiting:
		run.end, run.result = &ended, "stopped"
	case one.failed:
		run.end, run.result = &ended, "failed"
	default:
		run.end, run.result = &ended, "passed"
	}
	if one.form != olderForm && !one.running && !one.waiting {
		run.commit, run.report = run.revision(), uuid.NewString()
	}
	apitest.SeedSession(t, f.Database, run.session(), project)
	if one.form != newForm {
		f.seedNode(t, one, run)
	}
	if one.form != olderForm {
		run.model, run.startCommit = "model-of-the-"+run.role, run.revision()
		if one.restarted {
			run.agent += "-2"
			run.sessions = append(run.sessions, run.session()+"-2")
			apitest.SeedSession(t, f.Database, run.session(), project)
		}
		f.seedAttempt(t, one, run, project)
	}
	if one.passed {
		ended := run.end.Add(-15 * time.Minute)
		f.endNode(t, run.id, ended)
		run.end, run.result, run.commit, run.report = &ended, "passed", "", ""
		run.model, run.startCommit = "", ""
	}
	runs[one.name] = run
}

func (f *runsOfBothForms) seedNode(t *testing.T, one formCase, run formRun) {
	t.Helper()
	place := 1
	if run.kind == "merge" {
		place = 0
	}
	body := map[string]any{"task": run.task, "step": place, "kind": run.kind, "role": run.role, "generation": run.generation,
		"agent": run.agent, "session": run.session(), "started_at": run.start}
	if roleType := cmp.Or(one.firstType, one.roleType); roleType != "" {
		body["type"] = roleType
	}
	if one.form == olderForm {
		body["ended_at"], body["result"] = run.end, run.result
	}
	if run.pull != 0 {
		body["repo"], body["pull_request"] = formRepo, run.pull
	}
	apitest.WantStatus(t, "write the "+one.name, f.Call(t, http.MethodPut, "/steps/"+run.id, f.Daemon, body), http.StatusOK)
	if one.private {
		apitest.SeedExec(t, f.Database, "the record of the restricted project's daemon",
			`update workflow_nodes set made_by = jsonb_build_object('kind', 'session', 'id', 'legion-daemon:' || $2::text) where kind = 'step' and id = $1`,
			run.id, f.teamProject())
	}
}

func (f *runsOfBothForms) endNode(t *testing.T, id string, ended time.Time) {
	t.Helper()
	apitest.WantStatus(t, "end the node of an imported run", f.Call(t, http.MethodPut, "/steps/"+id, f.Daemon,
		map[string]any{"ended_at": ended, "result": "passed"}), http.StatusOK)
}

func (f *runsOfBothForms) seedAttempt(t *testing.T, one formCase, run formRun, project string) {
	t.Helper()
	task := run.task
	if run.kind == "merge" {
		task = one.key
	}
	definition := map[string]any{"id": task, "role": run.role, "type": one.roleType, "needs": []string{}}
	if one.firstType != "" {
		definition["launch_role_types"] = map[string]any{"1": one.firstType, "2": one.roleType}
	}
	if one.private {
		definition["team_issue"] = f.team.Issue.Key
	}
	plan := ""
	if run.generation != 0 {
		if err := f.Database.Pool.QueryRow(t.Context(), `select plan_id from workflow_task_attempts where issue_key = $1 and id = $2::uuid`,
			f.Issue.Key, f.silent.id).Scan(&plan); err != nil {
			t.Fatalf("read the issue's plan: %v", err)
		}
	}
	apitest.SeedExec(t, f.Database, "the attempt of the "+one.name, `
		with slot as (
			insert into workflow_task_slots (issue_key, task_key, task_id, attempt) values ($1, $3, $4, $2::uuid)
			on conflict (issue_key, task_key) do update set attempt = excluded.attempt
		)
		insert into workflow_task_attempts
			(issue_key, id, task_key, task_id, team_run, team_project, plan_id, plan_version, task, started_at)
		select $1, $2::uuid, $3, $4, gen_random_uuid(), $5, $6, a.plan_version, $7, $8
		from workflow_task_attempts a where a.issue_key = $1 and a.id = $9::uuid`,
		f.Issue.Key, run.id, one.key, task, project, plan, definition, run.start, f.silent.id)
	placement := report.Placement{Workspace: "issue", PlaceKey: run.placeKey(), Repository: formRepo,
		Revision: run.revision(), PullRequest: run.pull}
	launch := func(number int, session string, ended *time.Time, retired bool) {
		t.Helper()
		apitest.SeedExec(t, f.Database, fmt.Sprintf("start %d of the %s", number, one.name), `
			insert into workflow_run_launches
				(issue_key, run_id, launch, task, kind, place, start_no, session, binding_id, agent_key, placement, ended_at, retired, execution_model)
			values ($1, $2::uuid, $3, $2, 'task', 0, $3, $4, gen_random_uuid(), $5, $6, $7, $8, $9)`,
			f.Issue.Key, run.id, number, session, run.agent, placement, ended, retired, run.model)
	}
	for i, session := range run.sessions {
		launch(i+1, session, run.end, one.waiting || i+1 < len(run.sessions))
	}
	if one.waiting {
		launch(2, "", nil, false)
	}
	if run.report == "" {
		return
	}
	receipt, decision := uuid.NewString(), report.TaskPass
	if one.failed {
		decision = report.TaskFail
	}
	apitest.SeedExec(t, f.Database, "the report of the "+one.name, `
		with handoff as (
			insert into handoffs (id, issue_key, phase, version, body, author)
			select $6::uuid, $2, 'implement', count(*) + 1, '{}', '{"kind":"session","id":"session-of-the-run"}' from handoffs where issue_key = $2
			returning id
		)
		insert into workflow_run_reports (id, issue_key, run_id, launch, summary, verdict, commit_id, failed_tasks, task_decision, handoff_id)
		select $1::uuid, $2, $3::uuid, $7, 'The work.', $5, $4, '{}', $5, id from handoff`, receipt, f.Issue.Key, run.id, run.revision(), string(decision), run.report, len(run.sessions))
	f.seedEvent(t, report.Event, fmt.Sprintf(`{"kind":"session","id":"legion-daemon:%s"}`, f.project()),
		map[string]any{"receipt": receipt, "run": run.id}, *run.end)
}

func (f *runsOfBothForms) seedEvent(t *testing.T, eventType, actor string, payload map[string]any, at time.Time) {
	t.Helper()
	apitest.SeedExec(t, f.Database, "an event "+eventType, `
		with bumped as (
			update issues set last_seq = last_seq + 1 where key = $1 returning key, last_seq
		)
		insert into events (issue_key, seq, type, actor, payload, notify, created_at)
		select key, last_seq, $2, $3::jsonb, $4::jsonb, false, $5 from bumped`, f.Issue.Key, eventType, actor, payload, at)
}

func (f *runsOfBothForms) recordResult(t *testing.T) {
	t.Helper()
	prober := f.shown["ended step"]
	apitest.WriteHead(t, f.Database, formRepo, prober.pull, apitest.HeadCommit, "open", f.Issue.Key)
	apitest.UploadDocument(t, f.Handler, "/api/v1/issues/"+f.Issue.Key, "verification.md",
		apitest.CiCheckBlock(formCheck, `when="before_merge" negative_control="Make the fixture fail." ci_check="runme"`))
	var artifact, text string
	var version int
	if err := f.Database.Pool.QueryRow(t.Context(), `
		select b.artifact_id::text, b.version, b.text from document_block_texts b join artifacts a on a.id = b.artifact_id
		where a.issue_key = $1 and b.block_id = $2 order by b.version desc limit 1`, f.Issue.Key, formCheck).Scan(&artifact, &version, &text); err != nil {
		t.Fatalf("read the words of the check: %v", err)
	}
	apitest.SeedExec(t, f.Database, "the passed result of the ended step", `
		insert into check_results (issue_key, check_issue_key, check_artifact_id, check_block_id, check_version, check_sha256,
			role, session, actor, commit_sha, commit_repo, verdict, negative_control, ci_absent)
		values ($1, $1, $2::uuid, $3, $4, $5, $6, $7, jsonb_build_object('kind', 'session', 'id', $7::text), $8, $9, 'pass', 'It failed.', true)`,
		f.Issue.Key, artifact, formCheck, version, refs.BlockTextSum(text), prober.role, prober.session(), apitest.HeadCommit, formRepo)
}

func (f *runsOfBothForms) endRunning(t *testing.T, name string) {
	t.Helper()
	run := f.shown[name]
	var number int
	var team, binding string
	if err := f.Database.Pool.QueryRow(t.Context(), `
		select l.launch, a.team_run::text, l.binding_id::text
		from workflow_run_launches l join workflow_task_attempts a on a.issue_key = l.issue_key and a.id = l.run_id
		where l.issue_key = $1 and l.run_id = $2::uuid order by l.launch desc limit 1`, f.Issue.Key, run.id).Scan(&number, &team, &binding); err != nil {
		t.Fatalf("read the newest start of the %s: %v", name, err)
	}
	ended := apitest.DatabaseClock(t, f.Database).UTC().Truncate(time.Microsecond)
	apitest.WantStatus(t, "end the "+name, f.Call(t, http.MethodPut, fmt.Sprintf("/runs/%s/launches/%d/execution", run.id, number),
		f.Daemon, map[string]any{"team_run": team, "binding_id": binding, "ended_at": ended}), http.StatusOK)
	run.end = &ended
	f.shown[name] = run
}

func (f *runsOfBothForms) closeDone(t *testing.T) {
	t.Helper()
	apitest.SetIssueStatus(t, f.Handler, f.Issue.Key, "done")
}

func (f *runsOfBothForms) reopen(t *testing.T) {
	t.Helper()
	apitest.SetIssueStatus(t, f.Handler, f.Issue.Key, "todo")
}

func (f *runsOfBothForms) bindSilent(t *testing.T) {
	t.Helper()
	f.silentLaunch["session"] = f.silent.session()
	f.putSilentLaunch(t)
}

func (f *runsOfBothForms) seenBy(reader testserver.TourCaller) map[string]formRun {
	seen := maps.Clone(f.shown)
	if reader == f.insider {
		for name, run := range f.hidden {
			seen["restricted "+name] = run
		}
	}
	return seen
}

func (f *runsOfBothForms) every() map[string]formRun {
	every := f.seenBy(f.insider)
	every["silent"] = f.silent
	return every
}
