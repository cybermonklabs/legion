//go:build testhooks

package issues_test

import (
	"bytes"
	"cmp"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues"
	"github.com/sjawhar/envoy/internal/dispatch/issuerecords"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

var stateDay = time.Date(2026, 11, 16, 0, 0, 0, 0, time.UTC)

type stateStart struct{ session, ended, retired bool }

func (s stateStart) String() string {
	words := []string{"without a session"}
	if s.session {
		words[0] = "with a session"
	}
	if s.ended {
		words = append(words, "ended")
	}
	if s.retired {
		words = append(words, "retired")
	}
	return strings.Join(words, " ")
}

type stateAttempt struct {
	letGo    bool
	starts   []stateStart
	reported int
	namesPR  bool
}

func stateAttempts() []*stateAttempt {
	attempts := []*stateAttempt{{}, {letGo: true}, {letGo: true, starts: []stateStart{{}}}, {letGo: true, starts: []stateStart{{session: true}}}}
	reports := func(starts ...stateStart) {
		attempts = append(attempts, &stateAttempt{starts: starts},
			&stateAttempt{starts: starts, reported: len(starts)}, &stateAttempt{starts: starts, reported: 1, namesPR: true})
	}
	for _, session := range []bool{true, false} {
		for _, start := range []stateStart{{}, {ended: true}, {retired: true}, {ended: true, retired: true}} {
			start.session = session
			reports(start)
		}
		for _, next := range []stateStart{{}, {ended: true}, {retired: true}, {session: true}, {session: true, ended: true}} {
			reports(stateStart{session: session, retired: true}, next)
		}
	}
	return attempts
}

func (a *stateAttempt) deciding() int {
	if a.reported != 0 {
		return a.reported
	}
	newest := len(a.starts)
	for i, start := range a.starts {
		if start.session {
			newest = i + 1
		}
	}
	return newest
}

type stateRun struct {
	n                         int
	id, issue                 string
	merge                     bool
	record                    string
	attempt                   *stateAttempt
	hidesRecord, hidesAttempt bool
}

func (r stateRun) String() string {
	words := []string{fmt.Sprintf("run %d of %s: no step record", r.n, r.issue)}
	if r.record != "" {
		words[0] = fmt.Sprintf("run %d of %s: step record %s", r.n, r.issue, r.record)
	}
	if r.hidesRecord {
		words = append(words, "of a hidden project")
	}
	switch a := r.attempt; {
	case a == nil:
		words = append(words, "no attempt")
	default:
		words = append(words, fmt.Sprintf("attempt with the starts %v, let go %t, the report names the start %d, a pull request of its own %t", a.starts, a.letGo, a.reported, a.namesPR))
		if r.hidesAttempt {
			words = append(words, "of a hidden project")
		}
	}
	return strings.Join(words, ", ")
}

func (r stateRun) at(day int) time.Time {
	return stateDay.AddDate(0, 0, day).Add(time.Duration(r.n) * time.Second)
}

func (r stateRun) recordTask() string { return fmt.Sprintf("recorded-%d", r.n) }

func (r stateRun) attemptTask() string {
	if r.merge {
		return "generated/merger/1/default/attempted-" + fmt.Sprint(r.n)
	}
	return fmt.Sprintf("attempted-%d", r.n)
}

func (r stateRun) recordPull() int        { return r.n * 10 }
func (r stateRun) startPull(one int) int  { return r.n*10 + one }
func (r stateRun) reportPull() int        { return r.n*10 + 9 }
func (r stateRun) recordSession() string  { return fmt.Sprintf("session-%d", r.n) }
func (r stateRun) agent(start int) string { return fmt.Sprintf("agent-%d-%d", r.n, start) }

func (r stateRun) startSession(one int) string {
	if !r.attempt.starts[one-1].session {
		return ""
	}
	return fmt.Sprintf("session-%d-%d", r.n, one)
}

func (r stateRun) startEnded(one int) time.Time {
	if !r.attempt.starts[one-1].ended {
		return time.Time{}
	}
	return r.at(3).Add(time.Duration(one) * 12 * time.Hour)
}

type toldRun struct {
	task, agent    string
	started, ended time.Time
	result         string
	pull           int
}

func (t toldRun) over() bool { return t.result != "" || !t.ended.IsZero() }

func (t toldRun) String() string {
	moment := func(at time.Time) string {
		if at.IsZero() {
			return "none"
		}
		return at.UTC().Format("02T15:04:05")
	}
	return fmt.Sprintf("%s by %q from %s to %s %q #%d", t.task, t.agent, moment(t.started), moment(t.ended), t.result, t.pull)
}

func (r stateRun) begun() bool {
	return r.attempt != nil && slices.ContainsFunc(r.attempt.starts, func(start stateStart) bool { return start.session })
}

func (r stateRun) ofAttempt() toldRun {
	told := toldRun{task: r.attemptTask(), started: r.at(2)}
	start := r.attempt.deciding()
	if start == 0 {
		if r.attempt.letGo {
			told.result = "stopped"
		}
		return told
	}
	told.agent, told.pull, told.ended = r.agent(start), r.startPull(start), r.startEnded(start)
	switch {
	case r.attempt.reported != 0:
		told.ended, told.result = r.at(5), "passed"
		if r.attempt.namesPR {
			told.pull = r.reportPull()
		}
	case r.attempt.starts[start-1].retired:
		told.result = "stopped"
	}
	return told
}

func (r stateRun) shown(seesRecord, seesAttempt bool) *toldRun {
	record, attempt := r.record != "" && seesRecord, r.attempt != nil && seesAttempt
	if !record {
		if !attempt || !r.begun() {
			return nil
		}
		return new(r.ofAttempt())
	}
	told := toldRun{task: r.recordTask(), agent: r.agent(0), started: r.at(0), pull: r.recordPull()}
	if r.record == "ended" {
		told.ended, told.result = r.at(1), "passed"
		return &told
	}
	if attempt {
		if end := r.ofAttempt(); end.over() {
			told.ended, told.result = end.ended, end.result
			told.agent, told.pull = cmp.Or(end.agent, told.agent), cmp.Or(end.pull, told.pull)
		}
	}
	return &told
}

func (r stateRun) named(seesRecord, seesAttempt bool) []int {
	var pulls []int
	if r.record != "" && seesRecord {
		pulls = append(pulls, r.recordPull())
	}
	if r.attempt == nil || !seesAttempt || !r.begun() && !(r.record != "" && r.ofAttempt().over()) {
		return pulls
	}
	for i, start := range r.attempt.starts {
		if start.session || i+1 == r.attempt.deciding() {
			pulls = append(pulls, r.startPull(i+1))
		}
	}
	if r.attempt.namesPR {
		pulls = append(pulls, r.reportPull())
	}
	return pulls
}

type stateReader struct {
	login  string
	viewer model.Viewer
	all    bool
}

func (reader stateReader) shown(r stateRun) *toldRun {
	return r.shown(reader.all || !r.hidesRecord, reader.all || !r.hidesAttempt)
}

type runStates struct {
	testserver.TaskWorkflowRig
	runs                  []stateRun
	steps, merges, single []string
	both, sameIDs, parent string
	closed                map[string]time.Time
}

const (
	manyRuns  = "MANY"
	singleRun = "ONE"
	hiddenOne = "HIDE"
)

func newRunStates(t *testing.T) *runStates {
	t.Helper()
	f := &runStates{TaskWorkflowRig: testserver.NewTaskWorkflowRig(t), closed: map[string]time.Time{}}
	apitest.CreateTestProject(t, f.Handler, manyRuns, singleRun, hiddenOne)
	apitest.SeedExec(t, f.Database, "the hidden project", `update projects set visibility = 'private' where key = $1`, hiddenOne)
	type issueRow struct {
		Key     string    `json:"key"`
		Project string    `json:"project"`
		Number  int       `json:"number"`
		Closed  time.Time `json:"closed"`
	}
	var rows []issueRow
	issue := func(project string) string {
		number := 1
		for _, row := range rows {
			if row.Project == project {
				number++
			}
		}
		key := fmt.Sprintf("%s-%d", project, number)
		f.closed[key] = stateDay.AddDate(0, 0, 6).Add(time.Duration(len(rows)) * time.Minute)
		rows = append(rows, issueRow{key, project, number, f.closed[key]})
		return key
	}
	add := func(run stateRun) {
		run.n = len(f.runs) + 1
		run.id = cmp.Or(run.id, uuid.NewString())
		f.runs = append(f.runs, run)
	}
	attempts := append([]*stateAttempt{nil}, stateAttempts()...)
	for _, hidesRecord := range []bool{false, true} {
		for _, hidesAttempt := range []bool{false, true} {
			steps, merges := issue(manyRuns), issue(manyRuns)
			f.steps, f.merges = append(f.steps, steps), append(f.merges, merges)
			if !hidesRecord && !hidesAttempt {
				f.both = steps
			}
			for _, record := range []string{"", "open", "ended"} {
				for _, attempt := range attempts {
					run := stateRun{record: record, attempt: attempt, hidesRecord: hidesRecord, hidesAttempt: hidesAttempt}
					if record == "" && (attempt == nil || hidesRecord) || attempt == nil && hidesAttempt {
						continue
					}
					run.issue = steps
					add(run)
					run.issue, run.merge = merges, true
					add(run)
					run.issue, run.merge = issue(singleRun), false
					f.single = append(f.single, run.issue)
					add(run)
				}
			}
		}
	}
	f.sameIDs = issue(manyRuns)
	f.steps = append(f.steps, f.sameIDs)
	for i, run := range slices.Clone(f.runs) {
		if run.issue == f.both {
			add(stateRun{id: run.id, issue: f.sameIDs, attempt: &stateAttempt{starts: []stateStart{{session: true, ended: i%2 == 0}}}})
		}
	}
	f.parent = issue(manyRuns)
	apitest.SeedExec(t, f.Database, "the issues", `
		insert into issues (key, project_key, number, title, status, created_by, created_at, closed_at, rank)
		select r.key, r.project, r.number, 'Runs in each state', 'done', '{"kind":"user","id":"alice"}', $2, r.closed, lpad(r.number::text, 8, '0')
		from jsonb_to_recordset($1::jsonb) r(key text, project text, number int, closed timestamptz)`, rows, stateDay)
	f.seed(t)
	apitest.SeedExec(t, f.Database, "the plans", `
		with r as materialized (select gen_random_uuid()::text as id, key from jsonb_to_recordset($1::jsonb) r(key text)), made as (
			insert into workflow_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
			select 'plan', id, 'plan', 'project', 'live', jsonb_build_object('issue', key, 'generation', 1, 'tasks', $3::jsonb), $2, '{"kind":"user","id":"alice"}', 0
			from r returning id
		)
		insert into workflow_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
		select 'plan', r.id, 'part_of', 'issue', r.key, $2, '{}', 0 from r join made on made.id = r.id`,
		rows, stateDay, []map[string]any{{"id": "planned", "role": "implementer"}})
	return f
}

func (f *runStates) seed(t *testing.T) {
	t.Helper()
	type row map[string]any
	var nodes, ends, attempts, slots, starts, reports, pulls []row
	daemon := func(hidden bool) (string, map[string]any) {
		project := manyRuns
		if hidden {
			project = hiddenOne
		}
		return project, map[string]any{"kind": "session", "id": "legion-daemon:" + project, "proven": true}
	}
	for _, run := range f.runs {
		kind, role, place := "step", "acceptance", 1
		if run.merge {
			kind, role, place = "merge", "merger", 0
		}
		project, _, _ := strings.Cut(run.issue, "-")
		pull := func(number int) int {
			pulls = append(pulls, row{"number": number})
			return number
		}
		if run.record != "" {
			attributes := row{"issue": run.issue, "project": project, "task": run.recordTask(), "kind": kind, "step": place, "role": role,
				"generation": 1, "agent": run.agent(0), "session": run.recordSession(), "started_at": run.at(0), "repo": formRepo, "pull_request": pull(run.recordPull())}
			if run.record == "ended" {
				attributes["ended_at"], attributes["result"] = run.at(1), "passed"
				ends = append(ends, row{"id": run.id, "at": run.at(1)})
			}
			_, writer := daemon(run.hidesRecord)
			nodes = append(nodes, row{"id": run.id, "issue": run.issue, "attributes": attributes, "writer": writer, "at": run.at(0)})
		}
		if run.attempt == nil {
			continue
		}
		key := run.attemptTask()
		if !run.merge {
			key = "default/" + key
		}
		team, _ := daemon(run.hidesAttempt)
		attempts = append(attempts, row{"issue": run.issue, "id": run.id, "key": key, "task": run.attemptTask(), "team": team, "at": run.at(2),
			"definition": row{"id": run.attemptTask(), "role": role, "needs": []string{}}})
		slots = append(slots, row{"issue": run.issue, "key": key, "task": run.attemptTask(), "attempt": run.id, "cancelled": run.attempt.letGo})
		for i, start := range run.attempt.starts {
			one := row{"issue": run.issue, "run": run.id, "launch": i + 1, "session": run.startSession(i + 1), "agent": run.agent(i + 1), "retired": start.retired,
				"place": report.Placement{Workspace: "issue", PlaceKey: "place", Repository: formRepo, Revision: apitest.HeadCommit, PullRequest: pull(run.startPull(i + 1))}}
			if start.ended {
				one["ended"] = run.startEnded(i + 1)
			}
			starts = append(starts, one)
		}
		if run.attempt.reported != 0 {
			one := row{"id": uuid.NewString(), "issue": run.issue, "run": run.id, "launch": run.attempt.reported, "at": run.at(5), "commit": apitest.HeadCommit}
			if run.attempt.namesPR {
				one["pull"] = report.ResultPullRequest{Repository: formRepo, Number: pull(run.reportPull())}
			}
			reports = append(reports, one)
		}
	}
	apitest.SeedExec(t, f.Database, "the step records", `
		with r as materialized (
			select * from jsonb_to_recordset($1::jsonb) r(id text, issue text, attributes jsonb, writer jsonb, at timestamptz)
		), made as (
			insert into workflow_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
			select 'step', id, 'step', 'project', 'live', attributes, at, writer, 0 from r returning id
		)
		insert into workflow_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
		select 'step', r.id, 'part_of', 'issue', r.issue, r.at, r.writer, 0 from r join made on made.id = r.id`, nodes)
	apitest.SeedExec(t, f.Database, "the ends of the step records", `
		insert into workflow_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
		select 'step', r.id, 'result', 'value', 'passed', r.at, n.made_by, 0
		from jsonb_to_recordset($1::jsonb) r(id text, at timestamptz) join workflow_nodes n on n.kind = 'step' and n.id = r.id`, ends)
	apitest.SeedExec(t, f.Database, "the slots", `
		insert into workflow_task_slots (issue_key, task_key, task_id, attempt, cancelled)
		select issue, key, task, attempt, cancelled
		from jsonb_to_recordset($1::jsonb) r(issue text, key text, task text, attempt uuid, cancelled bool)`, slots)
	apitest.SeedExec(t, f.Database, "the attempts", `
		insert into workflow_task_attempts (issue_key, id, task_key, task_id, team_run, team_project, plan_id, plan_version, task, started_at)
		select issue, id, key, task, gen_random_uuid(), team, '', 0, definition, at
		from jsonb_to_recordset($1::jsonb) r(issue text, id uuid, key text, task text, team text, definition jsonb, at timestamptz)`, attempts)
	apitest.SeedExec(t, f.Database, "the starts", `
		insert into workflow_run_launches
			(issue_key, run_id, launch, task, kind, place, start_no, session, binding_id, agent_key, placement, ended_at, retired)
		select issue, run, launch, run::text, 'task', 0, launch, session, gen_random_uuid(), agent, place, ended, retired
		from jsonb_to_recordset($1::jsonb) r(issue text, run uuid, launch bigint, session text, agent text, place jsonb, ended timestamptz, retired bool)`, starts)
	apitest.SeedExec(t, f.Database, "the reports", `
		insert into workflow_run_reports (id, issue_key, run_id, launch, summary, verdict, commit_id, failed_tasks, task_decision, result_pull_request)
		select id, issue, run, launch, 'The work.', 'pass', commit, '{}', 'pass', pull
		from jsonb_to_recordset($1::jsonb) r(id uuid, issue text, run uuid, launch bigint, commit text, pull jsonb)`, reports)
	apitest.SeedExec(t, f.Database, "the events of the reports", `
		with r as materialized (
			select *, row_number() over (partition by issue order by id) as place
			from jsonb_to_recordset($1::jsonb) r(id text, issue text, run text, at timestamptz)
		), counted as (
			update issues i set last_seq = i.last_seq + held.events
			from (select issue, count(*) as events from r group by issue) held where i.key = held.issue
		)
		insert into events (issue_key, seq, type, actor, payload, notify, created_at)
		select r.issue, i.last_seq + r.place, $2, '{"kind":"system","id":"test"}', jsonb_build_object('receipt', r.id, 'run', r.run), false, r.at
		from r join issues i on i.key = r.issue`, reports, report.Event)
	apitest.SeedExec(t, f.Database, "the pull requests", `
		insert into pull_request_heads (repo, number, head_sha, state, title)
		select $2, r.number, $3, 'open', 'The work' from jsonb_to_recordset($1::jsonb) r(number int)`, pulls, formRepo, apitest.HeadCommit)
}

func (f *runStates) of(issue string) []stateRun {
	return slices.DeleteFunc(slices.Clone(f.runs), func(run stateRun) bool { return run.issue != issue })
}

func requireTold(t *testing.T, where string, runs []stateRun, got []toldRun, want func(stateRun) *toldRun) {
	t.Helper()
	told := map[string][]string{}
	for _, run := range got {
		told[run.task] = append(told[run.task], run.String())
	}
	var wrong []string
	for _, run := range runs {
		var shown []string
		if one := want(run); one != nil {
			shown = append(shown, one.String())
		}
		held := slices.Concat(told[run.recordTask()], told[run.attemptTask()])
		if !slices.Equal(held, shown) {
			wrong = append(wrong, fmt.Sprintf("%v\n\t\tshows %q\n\t\twant  %q", run, held, shown))
		}
		delete(told, run.recordTask())
		delete(told, run.attemptTask())
	}
	for task, held := range told {
		wrong = append(wrong, fmt.Sprintf("the task %s has the runs %q, want none", task, held))
	}
	if len(wrong) > 0 {
		t.Errorf("%s differs for %d of %d runs. The first ones:\n\t%s", where, len(wrong), len(runs), strings.Join(wrong[:min(4, len(wrong))], "\n\t"))
	}
}

type stepAnswer struct {
	ID          string     `json:"id"`
	Task        string     `json:"task"`
	Agent       string     `json:"agent"`
	StartedAt   *time.Time `json:"started_at"`
	EndedAt     *time.Time `json:"ended_at"`
	Result      string     `json:"result"`
	PullRequest *int       `json:"pull_request"`
}

func (step stepAnswer) told() toldRun {
	told := toldRun{task: step.Task, agent: step.Agent, result: step.Result}
	if step.StartedAt != nil {
		told.started = *step.StartedAt
	}
	if step.EndedAt != nil {
		told.ended = *step.EndedAt
	}
	if step.PullRequest != nil {
		told.pull = *step.PullRequest
	}
	return told
}

func toldSteps(steps []stepAnswer) []toldRun {
	told := make([]toldRun, 0, len(steps))
	for _, step := range steps {
		told = append(told, step.told())
	}
	return told
}

// TestEachReaderGivesARunInEachStateAlike makes a run in each state that an import or the daemon can
// leave, and compares each reader of runs with stateRun.shown, which says once whether a reader sees the
// run, under which task, and with which start, end and pull request. The step record and the attempt of a
// run name different tasks, agents and pull requests, as a converted plan's do, so an answer that takes a
// fact from the wrong one differs. A second issue holds attempts with the ids of the runs of the first.
//
// Each issue has a plan of tasks, as the import writes one. The table leaves out a report without a start
// and a report whose session is not that of its start, since the import and the report route refuse both.
func TestEachReaderGivesARunInEachStateAlike(t *testing.T) {
	t.Parallel()
	f := newRunStates(t)
	ctx, pool := t.Context(), f.Database.Pool
	readers := []stateReader{
		{login: "alice", viewer: *model.ServerViewer, all: true},
		{login: "bob", viewer: model.Viewer{Sees: []string{manyRuns, singleRun}}},
	}
	read := func(t *testing.T, reader stateReader, path string, into any) {
		t.Helper()
		body := apitest.WantStatus(t, reader.login+" reads "+path, apitest.DispatchRequest(t, f.Handler, http.MethodGet, path, nil, reader.login), http.StatusOK).Body.Bytes()
		if err := json.Unmarshal(body, into); err != nil {
			t.Fatalf("decode %s: %v", path, err)
		}
	}
	each := func(t *testing.T, issues []string, ask func(t *testing.T, where, issue string, reader stateReader)) {
		t.Helper()
		for _, reader := range readers {
			for _, issue := range issues {
				ask(t, issue+" for "+reader.login, issue, reader)
			}
		}
	}
	all := slices.Concat(f.steps, f.merges)

	t.Run("the page", func(t *testing.T) {
		each(t, all, func(t *testing.T, where, issue string, reader stateReader) {
			var page struct {
				Items []stepAnswer `json:"items"`
			}
			read(t, reader, "/api/v2/issues/"+issue+"/steps?limit=200", &page)
			requireTold(t, where, f.of(issue), toldSteps(page.Items), reader.shown)
		})
	})

	t.Run("the runs", func(t *testing.T) {
		each(t, all, func(t *testing.T, where, issue string, reader stateReader) {
			var answer struct {
				Runs []stepAnswer `json:"runs"`
			}
			read(t, reader, "/api/v2/issues/"+issue+"/runs", &answer)
			requireTold(t, where, f.of(issue), toldSteps(answer.Runs), func(run stateRun) *toldRun {
				if shown := reader.shown(run); shown != nil || run.attempt == nil || run.hidesAttempt && !reader.all {
					return shown
				}
				return new(run.ofAttempt())
			})
		})
	})

	t.Run("the workflow", func(t *testing.T) {
		each(t, all, func(t *testing.T, where, issue string, reader stateReader) {
			var answer struct {
				Attempts []struct {
					Step *stepAnswer `json:"step"`
				} `json:"attempts"`
			}
			read(t, reader, "/api/v2/issues/"+issue+"/workflow", &answer)
			var steps []stepAnswer
			for _, attempt := range answer.Attempts {
				if attempt.Step != nil {
					steps = append(steps, *attempt.Step)
				}
			}
			requireTold(t, where, f.of(issue), toldSteps(steps), func(run stateRun) *toldRun {
				if !run.begun() || run.hidesAttempt && !reader.all {
					return nil
				}
				return reader.shown(run)
			})
		})
	})

	t.Run("the lists and the facts of the plans", func(t *testing.T) {
		type listed struct {
			Key   string          `json:"key"`
			Steps []stepAnswer    `json:"steps"`
			Count int             `json:"step_count"`
			Facts model.PlanFacts `json:"plan_facts"`
		}
		for _, reader := range readers {
			var items []listed
			for keys := range slices.Chunk(slices.Concat(all, f.single), 20) {
				var list struct {
					Items []listed `json:"items"`
				}
				read(t, reader, "/api/v2/issues?include=steps,plan_facts&limit=20&"+url.Values{"key": keys}.Encode(), &list)
				if len(list.Items) != len(keys) {
					t.Fatalf("the list holds %d issues, want %d", len(list.Items), len(keys))
				}
				items = append(items, list.Items...)
			}
			for _, item := range items {
				runs := f.of(item.Key)
				requireTold(t, "the list for "+reader.login, runs, toldSteps(item.Steps), reader.shown)
				shown := 0
				var facts model.PlanFacts
				for _, run := range runs {
					one := reader.shown(run)
					if one == nil {
						continue
					}
					shown++
					if facts.StartedAt == nil || one.started.Before(*facts.StartedAt) {
						facts.StartedAt = &one.started
					}
					if !one.ended.IsZero() && (facts.EndedAt == nil || one.ended.After(*facts.EndedAt)) {
						facts.EndedAt = &one.ended
					}
				}
				if item.Count != shown || item.Facts.Attempts != shown {
					t.Errorf("%s has the step_count %d and the plan facts of %d runs for %s, want %d: %v", item.Key, item.Count, item.Facts.Attempts, reader.login, shown, runs[0])
				}
				if !sameMoment(item.Facts.StartedAt, facts.StartedAt) || !sameMoment(item.Facts.EndedAt, facts.EndedAt) {
					t.Errorf("the plan facts of %s run from %v to %v for %s, want %v to %v: %v", item.Key,
						moment(item.Facts.StartedAt), moment(item.Facts.EndedAt), reader.login, moment(facts.StartedAt), moment(facts.EndedAt), runs[0])
				}
			}
		}
	})

	t.Run("the evidence of a blocker", func(t *testing.T) {
		each(t, f.merges, func(t *testing.T, where, issue string, reader stateReader) {
			var answer struct {
				Evidence struct {
					Merges []struct {
						Task      string    `json:"task"`
						Number    int       `json:"number"`
						StartedAt time.Time `json:"started_at"`
					} `json:"merges"`
				} `json:"blocker_evidence"`
			}
			read(t, reader, "/api/v2/issues/"+issue+"?include=blocker_evidence", &answer)
			var merges []toldRun
			for _, merge := range answer.Evidence.Merges {
				merges = append(merges, toldRun{task: merge.Task, started: merge.StartedAt, pull: merge.Number})
			}
			requireTold(t, where, f.of(issue), merges, func(run stateRun) *toldRun {
				shown := reader.shown(run)
				if shown == nil || shown.pull == 0 {
					return nil
				}
				return &toldRun{task: shown.task, started: shown.started, pull: shown.pull}
			})
		})
	})

	t.Run("the changes of a day", func(t *testing.T) {
		for _, reader := range readers {
			for day := range 6 {
				var answer struct {
					Changes []struct {
						Node      string    `json:"node"`
						Issue     string    `json:"issue"`
						ChangedAt time.Time `json:"changed_at"`
					} `json:"changes"`
				}
				date := stateDay.AddDate(0, 0, day)
				read(t, reader, "/api/v2/workflow-changes?day="+date.Format(time.DateOnly), &answer)
				held := map[[2]string][]string{}
				for _, change := range answer.Changes {
					key := [2]string{change.Issue, change.Node}
					held[key] = append(held[key], change.ChangedAt.UTC().Format(time.TimeOnly))
				}
				var wrong []string
				for _, run := range f.runs {
					if run.merge {
						continue
					}
					var want []string
					if shown := reader.shown(run); shown != nil {
						for _, at := range []time.Time{shown.started, shown.ended} {
							if at.UTC().Truncate(24 * time.Hour).Equal(date) {
								want = append(want, at.UTC().Format(time.TimeOnly))
							}
						}
					}
					if got := held[[2]string{run.issue, run.id}]; !slices.Equal(got, want) {
						wrong = append(wrong, fmt.Sprintf("%v: %v, want %v", run, got, want))
					}
				}
				if len(wrong) > 0 {
					t.Errorf("the changes of day %d for %s differ for %d runs. The first ones:\n\t%s", day, reader.login, len(wrong), strings.Join(wrong[:min(4, len(wrong))], "\n\t"))
				}
			}
		}
	})

	t.Run("the finished tasks", func(t *testing.T) {
		each(t, f.steps, func(t *testing.T, where, issue string, reader stateReader) {
			window, err := core.ReadFinishedTaskWindow(ctx, pool, reader.viewer, manyRuns, f.closed[issue])
			if err != nil {
				t.Fatal(err)
			}
			var finished []toldRun
			for _, task := range window {
				if task.IssueKey == issue {
					finished = append(finished, toldRun{task: task.TaskKey})
				}
			}
			requireTold(t, "the finished tasks of "+where, f.of(issue), finished, func(run stateRun) *toldRun {
				shown := reader.shown(run)
				if shown == nil || shown.task == run.attemptTask() && run.attempt.letGo {
					return nil
				}
				return &toldRun{task: shown.task}
			})
		})
	})

	t.Run("the estimates", func(t *testing.T) {
		tasks := map[string][]string{}
		for _, issue := range f.steps {
			for _, run := range f.of(issue) {
				tasks[issue] = append(tasks[issue], run.recordTask(), run.attemptTask())
			}
		}
		for _, reader := range readers {
			clocks, err := issues.EstimateClocksForTest(ctx, pool, manyRuns, reader.viewer, tasks, stateDay.AddDate(0, 0, 30))
			if err != nil {
				t.Fatal(err)
			}
			for _, issue := range f.steps {
				var timed []toldRun
				for task, clock := range clocks[issue] {
					if len(clock.Ended) == 0 {
						timed = append(timed, toldRun{task: task, started: clock.First})
					}
					for _, span := range clock.Ended {
						timed = append(timed, toldRun{task: task, started: span[0], ended: span[1]})
					}
				}
				requireTold(t, issue+" for "+reader.login, f.of(issue), timed, func(run stateRun) *toldRun {
					shown := reader.shown(run)
					if shown == nil {
						return nil
					}
					return &toldRun{task: shown.task, started: shown.started, ended: shown.ended}
				})
			}
		}
	})

	t.Run("the export", func(t *testing.T) {
		var lines bytes.Buffer
		if _, err := issuerecords.Write(ctx, f.Database, issuerecords.Options{Projects: []string{manyRuns}}, &lines); err != nil {
			t.Fatal(err)
		}
		held := map[string][]toldRun{}
		for line := range bytes.Lines(lines.Bytes()) {
			var record struct {
				Record string `json:"record"`
				Issue  string `json:"issue"`
			}
			if err := json.Unmarshal(line, &record); err != nil {
				t.Fatal(err)
			}
			if record.Record != "step" {
				continue
			}
			var step stepAnswer
			if err := json.Unmarshal(line, &step); err != nil {
				t.Fatal(err)
			}
			held[record.Issue] = append(held[record.Issue], step.told())
		}
		for _, issue := range all {
			requireTold(t, issue, f.of(issue), held[issue], func(run stateRun) *toldRun {
				shown := run.shown(true, true)
				if shown != nil && (run.record != "" && run.hidesRecord || run.hidesAttempt && (run.begun() || run.ofAttempt().over())) {
					shown.agent = "dispatch"
				}
				return shown
			})
		}
	})

	t.Run("the merge bot and the rule about results of CI", func(t *testing.T) {
		stored, err := workflowstore.IssuesRuns(ctx, pool, f.single, nil)
		if err != nil {
			t.Fatal(err)
		}
		for _, issue := range f.single {
			run := f.of(issue)[0]
			if run.hidesRecord || run.hidesAttempt {
				continue
			}
			var candidates []int
			sessions := map[string]bool{}
			shown := run.shown(true, true)
			if run.record != "" {
				candidates = append(candidates, run.recordPull())
				sessions[run.recordSession()] = shown.agent == run.agent(0) || run.startSession(run.attempt.deciding()) == ""
			}
			if run.attempt != nil {
				candidates = append(candidates, run.reportPull())
				for i := range run.attempt.starts {
					candidates = append(candidates, run.startPull(i+1))
					if session := run.startSession(i + 1); session != "" {
						sessions[session] = true
					}
				}
			}
			var named []int
			if shown != nil {
				named = run.named(true, true)
			}
			for _, number := range candidates {
				legion, err := workflowstore.IsLegionPR(ctx, pool, issue, formRepo, number, personBranch)
				if err != nil {
					t.Fatal(err)
				}
				if want := slices.Contains(named, number); legion != want {
					t.Errorf("the merge bot takes #%d for Legion's: %t, want %t: %v", number, legion, want, run)
				}
			}
			for session, want := range sessions {
				found := slices.ContainsFunc(stored[issue], func(one workflowstore.StepRead) bool {
					return len(one.StartsAt(session, stateDay.AddDate(0, 0, 30))) > 0
				})
				if found != want {
					t.Errorf("the rule about results finds the run of %s: %t, want %t: %v", session, found, want, run)
				}
			}
		}
	})

	type timelineAnswer struct {
		Timeline struct {
			Tasks []struct {
				Key     string       `json:"key"`
				Runs    []stepAnswer `json:"runs"`
				Outputs []struct {
					Kind   string `json:"kind"`
					Number int    `json:"number"`
				} `json:"outputs"`
			} `json:"tasks"`
			Children []struct {
				Key  string       `json:"key"`
				Runs []stepAnswer `json:"runs"`
			} `json:"child_issues"`
			Incomplete bool `json:"signs_incomplete"`
		} `json:"timeline"`
	}
	withoutPull := func(shown *toldRun) *toldRun {
		if shown != nil {
			shown.pull = 0
		}
		return shown
	}
	t.Run("the timeline", func(t *testing.T) {
		each(t, all, func(t *testing.T, where, issue string, reader stateReader) {
			var answer timelineAnswer
			read(t, reader, "/api/v2/issues/"+issue+"?exclude=artifacts&include=timeline", &answer)
			var told []toldRun
			pulls := map[string][]int{}
			for _, task := range answer.Timeline.Tasks {
				for _, run := range task.Runs {
					run.Task = task.Key
					told = append(told, run.told())
				}
				for _, output := range task.Outputs {
					pulls[task.Key] = append(pulls[task.Key], output.Number)
				}
			}
			requireTold(t, where, f.of(issue), told, func(run stateRun) *toldRun { return withoutPull(reader.shown(run)) })
			var wrong []string
			for _, run := range f.of(issue) {
				want := map[string][]int{}
				if shown := reader.shown(run); shown != nil {
					want[shown.task] = run.named(reader.all || !run.hidesRecord, reader.all || !run.hidesAttempt)
				}
				for _, task := range []string{run.recordTask(), run.attemptTask()} {
					got := slices.Sorted(slices.Values(pulls[task]))
					if wanted := slices.Sorted(slices.Values(want[task])); !slices.Equal(got, wanted) {
						wrong = append(wrong, fmt.Sprintf("%v: the task %s has the pull requests %v, want %v", run, task, got, wanted))
					}
				}
			}
			if len(wrong) > 0 {
				t.Errorf("the pull requests of %s differ for %d tasks. The first ones:\n\t%s", where, len(wrong), strings.Join(wrong[:min(4, len(wrong))], "\n\t"))
			}
		})
	})

	t.Run("the timeline of the issue above", func(t *testing.T) {
		apitest.SeedExec(t, f.Database, "the issues as started children", `
			update issues set parent_key = $2, status = 'in_progress', closed_at = null where key = any($1)`, all, f.parent)
		ask := func(t *testing.T, when string) {
			t.Helper()
			for _, reader := range readers {
				var answer timelineAnswer
				for range 30 {
					answer = timelineAnswer{}
					read(t, reader, "/api/v2/issues/"+f.parent+"?exclude=artifacts&include=timeline", &answer)
					if !answer.Timeline.Incomplete {
						break
					}
				}
				if answer.Timeline.Incomplete {
					t.Fatalf("%s, for %s: none of 30 answers read all the children's runs in the route's budget", when, reader.login)
				}
				if len(answer.Timeline.Children) != len(all) {
					t.Fatalf("the timeline has %d children, want %d", len(answer.Timeline.Children), len(all))
				}
				for _, child := range answer.Timeline.Children {
					tasks := map[time.Time]string{}
					for _, run := range f.of(child.Key) {
						tasks[run.at(0)], tasks[run.at(2)] = run.recordTask(), run.attemptTask()
					}
					var told []toldRun
					for _, run := range child.Runs {
						if run.Agent != "padding" {
							run.Task = tasks[run.StartedAt.UTC()]
							told = append(told, run.told())
						}
					}
					requireTold(t, when+", "+child.Key+" for "+reader.login, f.of(child.Key), told, func(run stateRun) *toldRun { return withoutPull(reader.shown(run)) })
				}
			}
		}
		ask(t, "whole")
		apitest.SeedExec(t, f.Database, "older runs, more than the timeline shows of a child", `
			with r as materialized (
				select gen_random_uuid()::text as id, issue, $2::timestamptz + k * interval '1 minute' as at from unnest($1::text[]) issue, generate_series(1, 200) k
			), made as (
				insert into workflow_nodes (kind, id, supertag, state, visibility, attributes, made_at, made_by, source_event)
				select 'step', id, 'step', 'live', 'project', jsonb_build_object('issue', issue, 'generation', 1, 'task', 'padding', 'kind', 'step', 'step', 1,
					'role', 'implementer', 'agent', 'padding', 'started_at', at, 'ended_at', at + interval '1 minute', 'result', 'passed'),
					at, jsonb_build_object('kind', 'session', 'id', 'legion-daemon:' || $3::text), 0
				from r returning id
			)
			insert into workflow_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
			select 'step', r.id, 'part_of', 'issue', r.issue, r.at, '{}', 0 from r join made on made.id = r.id`, all, stateDay.AddDate(0, 0, -1), manyRuns)
		ask(t, "the newest ones")
	})
}
