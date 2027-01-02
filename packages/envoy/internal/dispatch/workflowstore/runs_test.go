package workflowstore

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

type seededLaunch struct {
	session string
	agent   *string
	pull    int
	ended   *time.Time
	retired bool
}

type seededReport struct {
	launch   int
	decision report.TaskDecision
	pull     int
	commit   *string
	rating   int
	reason   string
	accepted *time.Time
}

type seededAttempt struct {
	id, task, role, team, plan string
	planVersion                int
	started                    time.Time
	launches                   []seededLaunch
	report                     *seededReport
}

func placementOf(pull int) *report.Placement {
	if pull == 0 {
		return nil
	}
	return &report.Placement{Workspace: "issue", PlaceKey: "place", Repository: acceptanceRepo, Revision: commitOf("a"), PullRequest: pull}
}

func handoffOf(run string) string { return uuid.NewSHA1(uuid.Nil, []byte(run)).String() }

func seedAttempt(t *testing.T, pool *store.Pool, issue string, run seededAttempt) string {
	t.Helper()
	id := cmp.Or(run.id, uuid.NewString())
	task := cmp.Or(run.task, "default/work")
	exec := func(what, query string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(t.Context(), query, args...); err != nil {
			t.Fatalf("seed %s of %s on %s: %v", what, task, issue, err)
		}
	}
	slug := strings.TrimPrefix(task, "default/")
	exec("the slot", `insert into workflow_task_slots (issue_key, task_key, task_id) values ($1, $2, $3) on conflict do nothing`, issue, task, slug)
	exec("the attempt", `insert into workflow_task_attempts
		(issue_key, id, task_key, task_id, team_run, team_project, plan_id, plan_version, task, started_at)
		values ($1, $2::uuid, $3, $8, gen_random_uuid(), $4, $5, case when $5 = '' then 0 else $9::int end, $6, $7)`,
		issue, id, task, run.team, run.plan, map[string]string{"id": slug, "role": run.role, "type": "testing"}, run.started, slug, cmp.Or(run.planVersion, 3))
	for i, launch := range run.launches {
		exec("a launch", `insert into workflow_run_launches
			(issue_key, run_id, launch, task, kind, place, start_no, session, binding_id, ended_at, retired, placement, agent_key)
			values ($1, $2::uuid, $3::int, $2, 'task', 0, $3::int, $4, gen_random_uuid(), $5, $6, $7, $8)`,
			issue, id, i+1, launch.session, launch.ended, launch.retired, placementOf(launch.pull), cmp.Or(launch.agent, new("agent of "+launch.session)))
	}
	if run.report == nil {
		return id
	}
	var pull *report.ResultPullRequest
	if run.report.pull != 0 {
		pull = &report.ResultPullRequest{Repository: acceptanceRepo, Number: run.report.pull}
	}
	receipt := uuid.NewString()
	exec("the handoff", `insert into handoffs (id, issue_key, phase, version, body, author)
		select $2::uuid, $1, 'test', count(*) + 1, '{}', '{"kind":"user","id":"alice"}' from handoffs where issue_key = $1`, issue, handoffOf(id))
	exec("the report", `insert into workflow_run_reports
		(id, issue_key, run_id, launch, summary, verdict, commit_id, failed_tasks, task_decision, result_pull_request, rating, rating_reason, handoff_id)
		values ($1::uuid, $2, $3::uuid, $4, 'The work.', $5, $6, '{}', $5, $7, $9, $10, $8::uuid)`,
		receipt, issue, id, run.report.launch, string(run.report.decision), cmp.Or(run.report.commit, new(commitOf("b"))), pull, handoffOf(id),
		cmp.Or(run.report.rating, 4), cmp.Or(run.report.reason, "It held."))
	if run.report.accepted != nil {
		exec("the report's acceptance", `insert into events (issue_key, seq, type, actor, payload, notify, created_at)
			values ($1, (select coalesce(max(seq), 0) + 1 from events where issue_key = $1), $2, '{"kind":"user","id":"alice"}',
				jsonb_build_object('receipt', $3::text, 'run', $4::text), false, $5)`, issue, report.Event, receipt, id, *run.report.accepted)
	}
	return id
}

func runText(run StepRead) string {
	reported := run.Report
	if reported == handoffOf(run.ID) {
		reported = "of its handoff"
	}
	at := func(moment *time.Time) string {
		if moment == nil {
			return "-"
		}
		return fmt.Sprint(moment.Sub(t0).Minutes())
	}
	pulls := []string{}
	for _, pull := range run.PullRequests {
		pulls = append(pulls, fmt.Sprint(pull.Number))
	}
	sessions := []string{}
	for _, start := range run.Starts {
		sessions = append(sessions, start.Session)
	}
	text := fmt.Sprintf("%s %s #%d of %d, %s to %s", run.Kind, run.Role, run.Attempt, run.Generation, at(run.StartedAt), at(run.EndedAt))
	for _, fact := range []struct{ name, value string }{
		{"result", run.Result}, {"session", run.Session}, {"agent", run.Agent}, {"sessions", strings.Join(sessions, ",")},
		{"team", run.TeamProject}, {"pulls", strings.Join(pulls, ",")}, {"report", reported},
	} {
		if fact.value != "" {
			text += ", " + fact.name + " " + fact.value
		}
	}
	if run.PullRequest != nil {
		text += fmt.Sprintf(", pull %d", run.PullRequest.Number)
	}
	if run.StartCommit != "" || run.EndCommit != "" {
		text += fmt.Sprintf(", commits %.1s to %.1s", cmp.Or(run.StartCommit, "-"), cmp.Or(run.EndCommit, "-"))
	}
	if run.Rating != nil {
		text += fmt.Sprintf(", rated %d", run.Rating.Rating)
	}
	if run.Document != nil {
		text += fmt.Sprintf(", plan %.4s %d", run.Document.ArtifactID, run.Document.Version)
	}
	if run.Returned {
		text += ", returned"
	}
	return text
}

func TestIssuesRunsAnswersEachRunOnce(t *testing.T) {
	t.Parallel()
	pool := storetest.Open(t).Pool
	plan := uuid.NewString()
	node := func(role string, start int, end *time.Time, result string, pull int) *StepWrite {
		write := StepWrite{Task: new("work"), Place: new(1), Kind: new(StepKindStep), Role: new(role), Generation: new(int64(2)),
			StartedAt: new(minute(start)), EndedAt: end}
		if result != "" {
			write.Result = new(result)
		}
		if pull != 0 {
			write.PullRequest = &StepPullRequest{Repo: acceptanceRepo, Number: pull}
		}
		return &write
	}
	withoutStart := func(write *StepWrite) *StepWrite {
		write.StartedAt = nil
		return write
	}
	passed := func(launch, pull int) *seededReport {
		return &seededReport{launch: launch, decision: report.TaskPass, pull: pull, accepted: new(minute(9))}
	}
	cases := []struct {
		name     string
		node     *StepWrite
		attempt  *seededAttempt
		imported bool
		want     string
	}{
		{name: "older only", node: node("planner", 1, new(minute(5)), ResultPassed, 7),
			want: "step planner #1 of 2, 1 to 5, result passed, pull 7"},
		{name: "running", attempt: &seededAttempt{launches: []seededLaunch{{session: "one", pull: 7}}},
			want: "step tester #1 of 2, 1 to -, session one, agent agent of one, sessions one, team LEG, pulls 7, pull 7, commits a to -, plan 4f1c 3"},
		{name: "stopped with a next start without a session", attempt: &seededAttempt{launches: []seededLaunch{{session: "one", ended: new(minute(4)), retired: true}, {pull: 8}}},
			want: "step tester #1 of 2, 1 to 4, result stopped, session one, agent agent of one, sessions one, team LEG, plan 4f1c 3"},
		{name: "ended by a report of the first start", attempt: &seededAttempt{report: passed(1, 0),
			launches: []seededLaunch{{session: "one", pull: 7, ended: new(minute(4))}, {session: "two", pull: 8}}},
			want: "step tester #1 of 2, 1 to 9, result passed, session one, agent agent of one, sessions one,two, team LEG, pulls 7,8, report of its handoff, pull 7, commits a to b, rated 4, plan 4f1c 3"},
		{name: "ended by a report with no event", attempt: &seededAttempt{report: &seededReport{launch: 1, decision: report.TaskPass},
			launches: []seededLaunch{{session: "one", ended: new(minute(4))}}},
			want: "step tester #1 of 2, 1 to 4, result passed, session one, agent agent of one, sessions one, team LEG, report of its handoff, commits - to b, rated 4, plan 4f1c 3"},
		{name: "ended by a report of a start without a session", attempt: &seededAttempt{report: &seededReport{launch: 2, decision: report.TaskPass},
			launches: []seededLaunch{{session: "one", ended: new(minute(4))}, {ended: new(minute(6)), agent: new("the next agent")}}},
			want: "step tester #1 of 2, 1 to 6, result passed, agent the next agent, sessions one, team LEG, report of its handoff, commits - to b, rated 4, plan 4f1c 3"},
		{name: "retired without a report", attempt: &seededAttempt{launches: []seededLaunch{{session: "one", ended: new(minute(4)), retired: true}}},
			want: "step tester #1 of 2, 1 to 4, result stopped, session one, agent agent of one, sessions one, team LEG, plan 4f1c 3"},
		{name: "let go with a next start without a session", attempt: &seededAttempt{launches: []seededLaunch{{session: "one", ended: new(minute(4)), retired: true}, {retired: true}}},
			want: "step tester #1 of 2, 1 to 4, result stopped, session one, agent agent of one, sessions one, team LEG, plan 4f1c 3"},
		{name: "never a session", attempt: &seededAttempt{launches: []seededLaunch{{pull: 7}}}},
		{name: "a report that names another pull request", attempt: &seededAttempt{report: passed(1, 9), launches: []seededLaunch{{session: "one", pull: 7}}},
			want: "step tester #1 of 2, 1 to 9, result passed, session one, agent agent of one, sessions one, team LEG, pulls 7,9, report of its handoff, pull 9, commits a to b, rated 4, plan 4f1c 3"},
		{name: "a merge", attempt: &seededAttempt{task: "generated/merger/2/default/work", role: "merger", plan: "gone", launches: []seededLaunch{{session: "one"}}},
			want: "merge merger #1 of 2, 1 to -, session one, agent agent of one, sessions one, team LEG"},
		{name: "a planning run", attempt: &seededAttempt{task: PlanningTaskKey, role: "planner", plan: "-", launches: []seededLaunch{{session: "one"}}},
			want: "step planner #1 of 0, 1 to -, session one, agent agent of one, sessions one, team LEG"},
		{name: "imported with an end", imported: true, node: node("tester", 1, new(minute(5)), ResultPassed, 7),
			attempt: &seededAttempt{report: passed(1, 9), launches: []seededLaunch{{session: "one"}}},
			want:    "step tester #1 of 2, 1 to 5, result passed, sessions one, team LEG, pulls 9, pull 7, plan 4f1c 3"},
		{name: "imported with an end and no pull request", imported: true, node: node("tester", 1, new(minute(5)), ResultPassed, 0),
			attempt: &seededAttempt{launches: []seededLaunch{{session: "one", pull: 7}}},
			want:    "step tester #1 of 2, 1 to 5, result passed, sessions one, team LEG, pulls 7, plan 4f1c 3"},
		{name: "imported with an end and no start", imported: true, node: withoutStart(node("tester", 1, new(minute(5)), ResultPassed, 7)),
			attempt: &seededAttempt{launches: []seededLaunch{{session: "one"}}},
			want:    "step tester #1 of 2, - to 5, result passed, sessions one, team LEG, pull 7, plan 4f1c 3"},
		{name: "imported without a start or an end", imported: true, node: withoutStart(node("tester", 1, nil, "", 7)),
			attempt: &seededAttempt{launches: []seededLaunch{{session: "one"}}},
			want:    "step tester #1 of 2, - to -, sessions one, team LEG, pull 7, plan 4f1c 3"},
		{name: "imported and still running", imported: true, node: node("tester", 1, nil, "", 7),
			attempt: &seededAttempt{launches: []seededLaunch{{session: "one", pull: 8}}},
			want:    "step tester #1 of 2, 1 to -, sessions one, team LEG, pulls 8, pull 7, plan 4f1c 3"},
		{name: "imported without an end", imported: true, node: node("tester", 1, nil, "", 7),
			attempt: &seededAttempt{report: passed(1, 0), launches: []seededLaunch{{session: "one"}}},
			want:    "step tester #1 of 2, 1 to 9, result passed, session one, agent agent of one, sessions one, team LEG, report of its handoff, pull 7, commits - to b, rated 4, plan 4f1c 3"},
		{name: "imported and then failed", imported: true, node: node("tester", 1, nil, "", 7),
			attempt: &seededAttempt{launches: []seededLaunch{{session: "one"}}, report: &seededReport{launch: 1, decision: report.TaskFail, accepted: new(minute(9))}},
			want:    "step tester #1 of 2, 1 to 9, result failed, session one, agent agent of one, sessions one, team LEG, report of its handoff, pull 7, commits - to b, rated 4, plan 4f1c 3, returned"},
		{name: "imported and let go with a next start without a session", imported: true, node: node("tester", 1, nil, "", 7),
			attempt: &seededAttempt{launches: []seededLaunch{{session: "one", ended: new(minute(4)), retired: true}, {retired: true}}},
			want:    "step tester #1 of 2, 1 to 4, result stopped, session one, agent agent of one, sessions one, team LEG, pull 7, plan 4f1c 3"},
		{name: "imported and never a session", imported: true, node: node("tester", 1, nil, "", 7),
			attempt: &seededAttempt{launches: []seededLaunch{{}}},
			want:    "step tester #1 of 2, 1 to -, pull 7"},
	}
	keys := make([]string, len(cases))
	for i := range cases {
		keys[i] = fmt.Sprintf("LEG-%d", i+1)
		seedIssues(t, pool, "LEG", seededIssue{key: keys[i], status: "todo"})
	}
	for version := 3; version <= 4; version++ {
		write := defaultPlan(plan, "LEG-1", 2)
		write.Source, write.Document = new(PlanSourceOwner), PlanDocument{ArtifactID: "4f1c3a52-6d8e-4b07-9a31-2c5e8f0d7b64", Version: version}
		putPlan(t, pool, write, minute(version-4))
	}
	for i, test := range cases {
		id := uuid.NewString()
		if test.node != nil {
			test.node.ID, test.node.Issue = id, keys[i]
			put(t, pool, *test.node, minute(0))
		}
		if test.attempt != nil {
			attempt := *test.attempt
			attempt.started, attempt.team, attempt.role = minute(1), "LEG", cmp.Or(attempt.role, "tester")
			attempt.plan = strings.TrimPrefix(cmp.Or(attempt.plan, plan), "-")
			if test.imported {
				attempt.id = id
			}
			seedAttempt(t, pool, keys[i], attempt)
		}
	}
	runs, err := IssuesRuns(t.Context(), pool, keys, nil)
	if err != nil {
		t.Fatal(err)
	}
	plans, err := PlansOfIssues(t.Context(), pool, keys, nil)
	if err != nil {
		t.Fatal(err)
	}
	factsText := func(facts IssuePlan) string {
		at := func(moment *time.Time) string {
			if moment == nil {
				return "-"
			}
			return fmt.Sprint(moment.Sub(t0).Minutes())
		}
		return fmt.Sprintf("%d runs from %s to %s, %d failed, %d fixes, models %+v", facts.Attempts, at(facts.StartedAt), at(facts.EndedAt),
			facts.Failures, facts.Fixes, facts.SetModelSteps)
	}
	facts := map[string]string{}
	for _, issue := range plans {
		facts[issue.Issue] = factsText(issue)
	}
	for i, test := range cases {
		var got []string
		var want IssuePlan
		for _, run := range runs[keys[i]] {
			got = append(got, runText(run))
			want.addRun(run)
		}
		if text := strings.Join(got, "\n"); text != test.want {
			t.Errorf("%s reads\n%s\nwant\n%s", test.name, text, test.want)
		}
		if want := factsText(want); facts[keys[i]] != want {
			t.Errorf("%s: the facts of the plans hold %q, want those of the run above, %q", test.name, facts[keys[i]], want)
		}
	}
}

func TestAnAttemptChangesOnlyTheRecordOfANodeWithNoEnd(t *testing.T) {
	t.Parallel()
	document := &report.StepPlanDocument{ArtifactID: uuid.NewString(), Version: 1}
	filled := func(mark string, at int) StepRead {
		return StepRead{Document: document, Step: Step{
			ID: "run", Issue: "LEG-1", Project: "LEG", Task: "work", Kind: StepKindRetro, Role: "role " + mark, Type: "type " + mark,
			Agent: "agent " + mark, Session: "session " + mark, Model: "model " + mark, SetModel: "set " + mark, StartedAt: new(minute(at)), EndedAt: new(minute(at + 1)),
			Result: ResultPassed, Generation: int64(at), Report: "report " + mark, StartCommit: commitOf("a"), EndCommit: commitOf("b"), FixCheck: "check " + mark,
			PullRequest: &StepPullRequest{Repo: acceptanceRepo, Number: at}, Rating: &StepRating{Rating: at, Reason: mark},
		}}
	}
	recordText := func(run StepRead) string {
		encoded, err := json.Marshal(run.Record())
		if err != nil {
			t.Fatal(err)
		}
		return string(encoded)
	}
	node, attempt := filled("of the node", 1), filled("of the attempt", 3)
	attempt.Starts = []RunStart{{Session: attempt.Session, EndedAt: attempt.EndedAt}}
	for _, field := range reflect.VisibleFields(reflect.TypeFor[Step]()) {
		open := node
		reflect.ValueOf(&open.Step).Elem().FieldByIndex(field.Index).SetZero()
		if recordText(OverNode(open, attempt)) != recordText(open) {
			t.Errorf("the attempt changes the record of an ended node without its %s", field.Name)
		}
	}
	open := node
	open.EndedAt, open.Result = nil, ""
	if recordText(OverNode(open, attempt)) == recordText(open) {
		t.Error("the attempt changes nothing of a node with no end")
	}
	open.StartedAt = nil
	if started := OverNode(open, attempt).StartedAt; started != nil {
		t.Errorf("the attempt gives a node without a start time the start %s", started)
	}
}

func TestTheNamedPullRequestsOfARun(t *testing.T) {
	t.Parallel()
	pull := func(number int) *StepPullRequest { return &StepPullRequest{Repo: acceptanceRepo, Number: number} }
	imported := StepRead{
		Step:        Step{PullRequest: pull(1), MadeBy: model.Actor{Kind: "session", ID: "legion-daemon:LEG"}},
		TeamProject: "TEAM", Starts: []RunStart{{PullRequest: pull(2)}, {PullRequest: pull(3)}, {PullRequest: pull(2)}, {}}, recorded: pull(1),
	}
	attempt := imported
	attempt.Step, attempt.recorded = Step{PullRequest: pull(2)}, nil
	shared := imported
	shared.Starts, shared.PullRequests = nil, []StepPullRequest{*pull(1), *pull(2)}
	reported := StepRead{Step: Step{PullRequest: pull(9)}, TeamProject: "TEAM", Starts: []RunStart{{PullRequest: pull(9)}}, PullRequests: []StepPullRequest{*pull(7), *pull(9)}}
	for name, test := range map[string]struct {
		run  StepRead
		sees []string
		want string
	}{
		"both forms, to a reader who sees both":                                {imported, []string{"LEG", "TEAM"}, "1 2 3"},
		"both forms, to a reader who does not see the team":                    {imported, []string{"LEG"}, "1 2-hidden 3-hidden"},
		"both forms, to a reader who does not see the writer of the record":    {imported, []string{"TEAM"}, "1-hidden 2 3"},
		"a record and an attempt that name one, to a reader who sees the team": {shared, []string{"TEAM"}, "1 2"},
		"a record and an attempt that name one, to a reader who sees neither":  {shared, nil, "1-hidden 2-hidden"},
		"an attempt alone, to a reader who sees the team":                      {attempt, []string{"TEAM"}, "2 3"},
		"an attempt alone, to a reader who does not see the team":              {attempt, nil, "2-hidden 3-hidden"},
		"a start whose report names another, to a reader who sees the team":    {reported, []string{"TEAM"}, "9 7"},
		"a start whose report names another, to a reader who does not":         {reported, nil, "9-hidden 7-hidden"},
		"a run that names none": {StepRead{}, nil, ""},
	} {
		var got []string
		for _, named := range test.run.NamedPullRequests(func(project string) bool { return slices.Contains(test.sees, project) }) {
			text := strconv.Itoa(named.Number)
			if named.Hidden {
				text += "-hidden"
			}
			got = append(got, text)
		}
		if text := strings.Join(got, " "); text != test.want {
			t.Errorf("%s: the run names the pull requests %q, want %q", name, text, test.want)
		}
	}
}

func TestARunNamesTheDocumentOfThePlanVersionItBeganWith(t *testing.T) {
	t.Parallel()
	pool := storetest.Open(t).Pool
	const issue, other = "LEG-1", "LEG-2"
	seedIssues(t, pool, "LEG", seededIssue{key: issue, status: "todo"}, seededIssue{key: other, status: "todo"})
	first, second := uuid.NewString(), uuid.NewString()
	selections := map[string][]PlanDocument{
		issue: {{ArtifactID: first, Version: 1}, {ArtifactID: second, Version: 2}, {ArtifactID: second, Version: 5}},
		other: {{}, {ArtifactID: first, Version: 2}, {}, {ArtifactID: second, Version: 2}},
	}
	want := map[string]string{}
	for key, documents := range selections {
		plan := uuid.NewString()
		for at, document := range documents {
			write := defaultPlan(plan, key, 1)
			write.PassesOverOwner = document.Version == 0
			if document.Version != 0 {
				write.Source, write.Document = new(PlanSourceOwner), document
			}
			putPlan(t, pool, write, minute(at))
			if key == other && at < len(documents)-1 {
				continue
			}
			run := seedAttempt(t, pool, key, seededAttempt{role: "tester", team: "LEG", plan: plan, planVersion: document.Version,
				started: minute(at), launches: []seededLaunch{{session: "one"}}})
			want[run] = fmt.Sprintf("%s %d", document.ArtifactID, document.Version)
		}
		unrecorded := seedAttempt(t, pool, key, seededAttempt{role: "tester", team: "LEG", plan: plan, planVersion: 4,
			started: minute(9), launches: []seededLaunch{{session: "one"}}})
		want[unrecorded] = "none"
	}

	runs, err := IssuesRuns(t.Context(), pool, []string{issue, other}, nil)
	if err != nil {
		t.Fatal(err)
	}
	plans, err := IssuesPlans(t.Context(), pool, []string{issue, other})
	if err != nil {
		t.Fatal(err)
	}
	reads := map[string][]StepRead{"the runs of many issues": append(runs[issue], runs[other]...)}
	for _, key := range []string{issue, other} {
		native, _, err := IssueNativeRuns(t.Context(), pool, key, nil, plans[key].Versions, func(string) bool { return true })
		if err != nil {
			t.Fatal(err)
		}
		reads["the runs of one issue"] = append(reads["the runs of one issue"], native...)
	}
	for read, answered := range reads {
		if len(answered) != len(want) {
			t.Errorf("%s holds %d runs, want %d", read, len(answered), len(want))
		}
		for _, run := range answered {
			got := "none"
			if run.Document != nil {
				got = fmt.Sprintf("%s %d", run.Document.ArtifactID, run.Document.Version)
			}
			if got != want[run.ID] {
				t.Errorf("%s: the run that began at %s names the plan document %s, want %s", read, run.StartedAt, got, want[run.ID])
			}
		}
	}
}

func TestIssuesRunsShowsARunWhosePlanIsGone(t *testing.T) {
	t.Parallel()
	pool := storetest.Open(t).Pool
	seedIssues(t, pool, "LEG", seededIssue{key: "LEG-1", status: "todo"})
	gone := seedAttempt(t, pool, "LEG-1", seededAttempt{role: "tester", team: "LEG", plan: "gone", started: minute(1), launches: []seededLaunch{{session: "one"}}})
	runs, err := IssuesRuns(t.Context(), pool, []string{"LEG-1"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := runs["LEG-1"]; len(got) != 1 || got[0].ID != gone || got[0].Generation != 0 || got[0].Document != nil {
		t.Errorf("the read answers %+v, want the run %s with no generation and no document", got, gone)
	}
}

func TestAReaderOfOneFormOfAnImportedRunReadsThatFormAlone(t *testing.T) {
	t.Parallel()
	pool := storetest.Open(t).Pool
	seedIssues(t, pool, "LEG", seededIssue{key: "LEG-1", status: "todo"})
	seedIssues(t, pool, "PRIV", seededIssue{key: "PRIV-1", status: "todo"})
	private := model.Actor{Kind: "session", ID: "legion-daemon:PRIV"}
	record := func(write StepWrite, maker model.Actor) {
		t.Helper()
		if _, err := committed(pool, func(ctx context.Context, tx pgx.Tx) (Step, error) {
			step, _, err := PutStep(ctx, tx, write, maker, minute(1))
			return step, err
		}); err != nil {
			t.Fatal(err)
		}
	}
	attempt := func(id, team string, started int) string {
		t.Helper()
		return seedAttempt(t, pool, "LEG-1", seededAttempt{id: id, role: "tester", team: team, started: minute(started),
			launches: []seededLaunch{{session: "one", pull: 7, ended: new(minute(started + 1)), retired: true}}})
	}
	hiddenNode, hiddenAttempt := uuid.NewString(), uuid.NewString()
	ended := endOf(startOf(implementer(hiddenNode), minute(1)), ResultFailed, minute(30))
	ended.Task, ended.Session, ended.Model, ended.FixCheck = new("recorded"), new("private"), new("private-model"), new("b1")
	ended.PullRequest = &StepPullRequest{Repo: acceptanceRepo, Number: 9}
	record(ended, private)
	record(startOf(implementer(hiddenAttempt), minute(2)), daemon)
	attempt(hiddenNode, "LEG", 10)
	attempt(hiddenAttempt, "PRIV", 20)
	team, own := attempt("", "PRIV", 3), attempt("", "LEG", 12)
	elsewhere := startOf(implementer(own), minute(4))
	elsewhere.Issue = "PRIV-1"
	record(elsewhere, private)
	attemptText := func(number, started int) string {
		return fmt.Sprintf("work tester by one on [7], stopped from %d to %d, number %d", started, started+1, number)
	}
	for _, test := range []struct {
		name             string
		sees             func(string) bool
		visible          []string
		want             map[string]string
		first, last      int
		failures, checks int
	}{
		{"everybody", func(string) bool { return true }, nil, map[string]string{
			hiddenNode:    "recorded implementer by private on [9 7], failed from 1 to 30, number 1",
			hiddenAttempt: "default implementer by one on [7], stopped from 2 to 21, number 1",
			team:          attemptText(1, 3), own: attemptText(3, 12)}, 1, 30, 1, 1},
		{"a reader of LEG alone", func(project string) bool { return project == "LEG" }, []string{"LEG"}, map[string]string{
			hiddenNode: attemptText(1, 10), hiddenAttempt: "default implementer by  on [], open from 2, number 1", own: attemptText(2, 12)}, 2, 13, 0, 0},
	} {
		runs, err := IssuesRuns(t.Context(), pool, []string{"LEG-1"}, test.sees)
		if err != nil {
			t.Fatal(err)
		}
		got := map[string]string{}
		minutes := func(at *time.Time) int { return int(at.Sub(minute(0)) / time.Minute) }
		for _, run := range runs["LEG-1"] {
			var pulls []int
			for _, pull := range run.NamedPullRequests(test.sees) {
				pulls = append(pulls, pull.Number)
			}
			end := fmt.Sprintf("open from %d", minutes(run.StartedAt))
			if run.EndedAt != nil {
				end = fmt.Sprintf("%s from %d to %d", run.Result, minutes(run.StartedAt), minutes(run.EndedAt))
			}
			got[run.ID] = fmt.Sprintf("%s %s by %s on %v, %s, number %d", run.Task, run.Role, run.Session, pulls, end, run.Attempt)
		}
		if !maps.Equal(got, test.want) || len(runs["LEG-1"]) != len(test.want) {
			t.Errorf("%s reads\n%v, want\n%v", test.name, got, test.want)
		}
		plans, err := PlansOfIssues(t.Context(), pool, []string{"LEG-1"}, test.visible)
		if err != nil {
			t.Fatal(err)
		}
		if len(plans) != 1 {
			t.Fatalf("%s reads the plans of %d issues, want 1", test.name, len(plans))
		}
		if facts := plans[0]; facts.Attempts != len(test.want) || minutes(facts.StartedAt) != test.first || minutes(facts.EndedAt) != test.last ||
			facts.Failures != test.failures || facts.FailedSteps != test.failures || facts.Fixes != test.checks {
			t.Errorf("the plan facts that %s reads are %+v, want %d runs from %d to %d, %d of them failed and %d that fix a check",
				test.name, facts, len(test.want), test.first, test.last, test.failures, test.checks)
		}
	}
}

func TestIssuesRunsOrdersBothFormsTogetherAndNumbersEach(t *testing.T) {
	t.Parallel()
	pool := storetest.Open(t).Pool
	seedIssues(t, pool, "LEG", seededIssue{key: "LEG-1", status: "todo"})
	plan := uuid.NewString()
	putPlan(t, pool, defaultPlan(plan, "LEG-1", 1), minute(0))
	older := implementer("99999999-0000-4000-8000-000000000000")
	older.Task, older.Place = new("work"), new(1)
	put(t, pool, startOf(older, minute(1)), minute(1))
	begun := []seededLaunch{{session: "one"}}
	for _, run := range []seededAttempt{
		{id: "eeeeeeee-0000-4000-8000-000000000000", plan: plan, started: minute(1)},
		{id: "dddddddd-0000-4000-8000-000000000000", plan: plan, started: minute(2), launches: []seededLaunch{{}}},
		{id: "bbbbbbbb-0000-4000-8000-000000000000", plan: plan, started: minute(3), launches: begun},
		{id: "aaaaaaaa-0000-4000-8000-000000000000", plan: plan, started: minute(3), launches: begun},
		{id: "cccccccc-0000-4000-8000-000000000000", task: PlanningTaskKey, started: minute(4), launches: begun},
	} {
		run.role, run.team = "implementer", "LEG"
		seedAttempt(t, pool, "LEG-1", run)
	}
	runs, err := IssuesRuns(t.Context(), pool, []string{"LEG-1"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, run := range runs["LEG-1"] {
		got = append(got, fmt.Sprintf("%.1s %d", run.ID, run.Attempt))
	}
	if want := []string{"c 1", "9 1", "a 3", "b 4"}; !slices.Equal(got, want) {
		t.Errorf("the read answers %v, want the planning first, then the node, then by id the two attempts after the two that never began: %v", got, want)
	}
}

type statementCounter struct {
	store.Queryer
	statements int
}

func (c *statementCounter) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	c.statements++
	return c.Queryer.Query(ctx, sql, args...)
}

func TestIssuesRunsSendsAFixedNumberOfStatements(t *testing.T) {
	t.Parallel()
	pool := storetest.Open(t).Pool
	keys := []string{"LEG-1", "LEG-2", "LEG-3", "LEG-4"}
	for _, issue := range keys {
		seedIssues(t, pool, "LEG", seededIssue{key: issue, status: "todo"})
		for range 2 {
			seedAttempt(t, pool, issue, seededAttempt{role: "tester", team: "LEG", plan: "the plan of " + issue, started: minute(1), launches: []seededLaunch{{session: "one"}},
				report: &seededReport{launch: 1, decision: report.TaskPass, accepted: new(minute(2))}})
		}
	}
	seedIssues(t, pool, "LEG", seededIssue{key: "LEG-5", status: "todo"})
	node := implementer(uuid.NewString())
	node.Issue = "LEG-5"
	put(t, pool, startOf(node, minute(1)), minute(1))
	for _, test := range []struct {
		keys             []string
		runs, statements int
	}{{keys[:1], 2, 4}, {keys, 2, 4}, {[]string{"LEG-5"}, 1, 1}} {
		counter := &statementCounter{Queryer: pool}
		runs, err := IssuesRuns(t.Context(), counter, test.keys, nil)
		if err != nil {
			t.Fatal(err)
		}
		if len(runs) != len(test.keys) || len(runs[test.keys[0]]) != test.runs || counter.statements != test.statements {
			t.Errorf("the read of %v sends %d statements and answers %v, want %d and %d runs for each", test.keys, counter.statements, runs, test.statements, test.runs)
		}
	}
}
