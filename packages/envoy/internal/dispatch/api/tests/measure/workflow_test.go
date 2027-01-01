//go:build testhooks

package measure_test

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/holdmeasure"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
	"github.com/sjawhar/envoy/poolguard"
)

const waitingHead = "89abcdef0123456789abcdef0123456789abcdef"

type workflowSize struct {
	name                     string
	pairs, attempts, waiting int
	bodyBytes                int
	ownBodies                bool
}

func (s workflowSize) tasks() int { return 2*s.pairs + s.waiting }

func (s workflowSize) label() string {
	return fmt.Sprintf("%s: %d tasks, %d attempts and reports of %d B, %d waiting", s.name, s.tasks(), 2*s.pairs*s.attempts+s.waiting, s.bodyBytes, s.waiting)
}

type measuredWorkflow struct {
	f         testserver.TaskSettlementFixture
	architect string
	received  time.Time
	size      workflowSize
	first     []delivery.HeadStatesForTest
}

func workTask(n int) string { return fmt.Sprintf("w%04d", n) }
func waitTask(n int) string { return fmt.Sprintf("t%04d", n) }

func headWith(head string, pull int, proof string) delivery.HeadStatesForTest {
	reason := ""
	if proof != "yes" {
		reason = "no_result"
	}
	return *delivery.NewHeadStatesForTest(delivery.HeadStatesFieldsForTest{
		Repo: apitest.SettlementRepo, Head: head, PullRequests: []int{pull}, Checks: []string{"functional-proof", "unit-suite"},
		States: []delivery.CheckStateAtForTest{
			*delivery.NewCheckStateAtForTest(delivery.CheckStateAtFieldsForTest{Check: "functional-proof", State: proof, Reason: reason, Version: 1}),
			*delivery.NewCheckStateAtForTest(delivery.CheckStateAtFieldsForTest{Check: "unit-suite", State: "yes", Version: 1}),
		},
	})
}

func (w *measuredWorkflow) publish(t *testing.T, heads ...delivery.HeadStatesForTest) {
	t.Helper()
	w.first = heads
	if _, err := delivery.CheckStatesSettlerPublishForTest(w.f.Settler, poolguard.WithTransactionTracking(context.Background()), w.f.Issue.Key, nil, 0,
		*delivery.NewCheckStatesComputedForTest(delivery.CheckStatesComputedFieldsForTest{
			Artifact: &w.f.Issue.Document, PullScopeOwed: w.f.ScopeMarks(t), Heads: heads,
		})); err != nil {
		t.Fatalf("publish the first heads: %v", err)
	}
}

type madeAttempt struct{ task, attempt, binding, receipt string }

func (w *measuredWorkflow) make(t *testing.T, task string, pull int, head, body string) madeAttempt {
	t.Helper()
	attempt := w.f.Take(t, task, w.f.Team)
	worker := w.f.Worker(t, "session-"+task)
	binding := uuid.NewString()
	apitest.WantStatus(t, "confirm the launch of "+task, w.f.Call(t, http.MethodPut, "/runs/"+attempt+"/launches/1"+apitest.DurableReportBind, w.f.Daemon, map[string]any{
		"team_run": w.f.Team, "session": worker.Token, "binding_id": binding, "agent_key": worker.Token,
		"repository": apitest.SettlementRepo, "pull_request": pull, "revision": head, "readiness_revision": w.f.LaunchRevision(t, attempt),
	}), http.StatusOK)
	receipt := w.f.ReportFor(t, attempt, binding, worker, report.Facts{Summary: "Done " + task, Commit: head, Body: body})
	return madeAttempt{task, attempt, binding, receipt.ID}
}

func replaced(row string, pairs ...[2]string) string {
	for _, pair := range pairs {
		row = fmt.Sprintf("replace(%s, '%s', %s)", row, pair[0], pair[1])
	}
	return row + "::jsonb"
}

func cloneOf(made madeAttempt, kind, task, at string) [][2]string {
	id := func(part string) string { return fmt.Sprintf("md5('%s/%s/' || %s)::uuid::text", kind, part, at) }
	return [][2]string{{made.task, task}, {made.attempt, id("a")}, {made.binding, id("b")}, {made.receipt, id("r")}}
}

func newMeasuredWorkflow(t *testing.T, size workflowSize) *measuredWorkflow {
	t.Helper()
	var tasks []map[string]any
	for pair := range size.pairs {
		work := map[string]any{"id": workTask(2 * pair), "role": "implementer", "merges": false}
		if pair >= 3 {
			work["needs"] = []string{workTask(2*(pair-3) + 1)}
		} else {
			work["needs"] = []string{}
		}
		tasks = append(tasks, work, map[string]any{"id": workTask(2*pair + 1), "role": "tester", "needs": []string{workTask(2 * pair)}})
	}
	for n := range size.waiting {
		tasks = append(tasks, map[string]any{"id": waitTask(n), "role": "tester", "needs": []string{}})
	}
	w := &measuredWorkflow{f: testserver.NewTaskSettlementFixture(t, tasks...), size: size}
	architect := w.f.Worker(t, "session-tester-wait-architect")
	apitest.WantStatus(t, "record the issue's architect", w.f.Call(t, http.MethodPut, "/role-holder-session-set", w.f.Daemon,
		map[string]any{"holders": []map[string]any{{"role": "architect", "session": architect.Token}}}), http.StatusOK)
	w.architect = architect.Token
	w.f.ServeTaskPullIdentity(apitest.SettlementRepo, apitest.SettlementPull+1)
	apitest.WriteHead(t, w.f.Database, apitest.SettlementRepo, apitest.SettlementPull+1, waitingHead, "open", w.f.Issue.Key)
	apitest.VerifyFixturePullRepository(t, w.f.Database, apitest.SettlementRepo, apitest.SettlementPull+1)
	w.publish(t, headWith(apitest.TaskWorkflowHead, apitest.SettlementPull, "yes"), headWith(waitingHead, apitest.SettlementPull+1, "no"))
	paragraph := strings.Repeat("The report says what was done. ", 100) + `\n\n`
	body := `{"text":"` + strings.Repeat(paragraph, size.bodyBytes/len(paragraph)) + `The report ends here."}`
	work := w.make(t, workTask(0), apitest.SettlementPull, apitest.TaskWorkflowHead, body)
	test := w.make(t, workTask(1), apitest.SettlementPull, apitest.TaskWorkflowHead, body)
	wait := w.make(t, waitTask(0), apitest.SettlementPull+1, waitingHead, body)
	if err := w.f.Database.Pool.QueryRow(t.Context(), `select received_at from workflow_run_reports where id = $1`, wait.receipt).Scan(&w.received); err != nil {
		t.Fatal(err)
	}

	pool, issue := w.f.Database.Pool, w.f.Issue.Key
	at := `g || '/' || k`
	pairs := append(cloneOf(work, "work", `'w' || lpad((2 * g)::text, 4, '0')`, at), cloneOf(test, "test", `'w' || lpad((2 * g + 1)::text, 4, '0')`, at)...)
	waits := cloneOf(wait, "wait", `'t' || lpad(g::text, 4, '0')`, `g::text`)
	series := fmt.Sprintf(`select g, k from generate_series(0, %d) g cross join generate_series(1, %d) k where g > 0 or k < %d`, size.pairs-1, size.attempts, size.attempts)
	newest := fmt.Sprintf(`select g, %d as k from generate_series(1, %d) g`, size.attempts, size.pairs-1)
	others := fmt.Sprintf(`select g, 1 as k from generate_series(1, %d) g`, size.waiting-1)
	made, waited := []string{work.attempt, test.attempt}, []string{wait.attempt}
	previous := func(kind string) string {
		return fmt.Sprintf(`to_jsonb(md5('%s/a/' || g || '/' || (k - 1))::uuid::text)`, kind)
	}
	attemptRow := replaced("src::text", pairs...) + fmt.Sprintf(` || jsonb_build_object('started_at', (src->>'started_at')::timestamptz - make_interval(mins => %d - k),
		'previous_attempt', case when k = 1 then 'null'::jsonb when src->>'id' = '%s' then %s else %s end,
		'task', %s->'task' || jsonb_build_object('text', repeat('Do this step of the plan. ', 150)))`,
		size.attempts, work.attempt, previous("work"), previous("test"), replaced("src::text", pairs...))
	launchRow := replaced("src::text", pairs...) + ` || jsonb_build_object('start_no', 100000 + k)`

	if size.pairs > 1 {
		holdmeasure.Seed(t, pool, `delete from workflow_task_slots where issue_key = $1 and task_id like 'w%' and not task_id = any($2)`, issue, []string{work.task, test.task})
	}
	if size.pairs > 1 || size.attempts > 1 {
		holdmeasure.Copy(t, pool, "workflow_task_attempts", `held.issue_key = $1 and held.id = any($2::uuid[])`, series, attemptRow, issue, made)
		holdmeasure.Copy(t, pool, "workflow_run_launches", `held.issue_key = $1 and held.run_id = any($2::uuid[])`, series, launchRow, issue, made)
		holdmeasure.Copy(t, pool, "workflow_run_reports", `held.issue_key = $1 and held.run_id = any($2::uuid[])`, series, replaced("src::text", pairs...), issue, made)
		holdmeasure.Copy(t, pool, "workflow_task_attempt_inputs", `held.issue_key = $1 and held.attempt = any($2::uuid[])`, series, replaced("src::text", pairs...), issue, made)
	}
	if size.pairs > 1 {
		holdmeasure.Copy(t, pool, "workflow_task_slots", `held.issue_key = $1 and held.attempt = any($2::uuid[])`, newest, replaced("src::text", pairs...), issue, made)
	}
	if size.waiting > 1 {
		holdmeasure.Seed(t, pool, `delete from workflow_task_slots where issue_key = $1 and task_id like 't%' and task_id <> $2`, issue, wait.task)
		for _, table := range []string{"workflow_task_attempts", "workflow_run_launches", "workflow_run_reports", "workflow_task_slots"} {
			column := map[string]string{"workflow_task_attempts": "id", "workflow_task_slots": "attempt"}[table]
			if column == "" {
				column = "run_id"
			}
			holdmeasure.Copy(t, pool, table, `held.issue_key = $1 and held.`+column+` = any($2::uuid[])`, others, replaced("src::text", waits...), issue, waited)
		}
	}
	if size.ownBodies {
		holdmeasure.Seed(t, pool, `
			insert into handoffs (id, issue_key, phase, version, body, author)
			select md5('handoff/' || r.id)::uuid, r.issue_key, 'measure', row_number() over (order by r.id),
				'{"text":"' || (select string_agg(md5(r.id::text || n), ' ') from generate_series(1, $2::integer / 33) n) || '"}',
				(select h.author from handoffs h where h.issue_key = $1 limit 1)
			from workflow_run_reports r where r.issue_key = $1`, issue, size.bodyBytes)
		holdmeasure.Seed(t, pool, `update workflow_run_reports set handoff_id = md5('handoff/' || id)::uuid where issue_key = $1`, issue)
	}
	holdmeasure.Seed(t, pool, `update events set published_at = now() where published_at is null`)
	holdmeasure.Settle(t, pool)
	var joined, distinct, sent, stored int64
	if err := pool.QueryRow(t.Context(), `
		select count(h.id), count(distinct h.id), coalesce(sum(octet_length(h.body)), 0), coalesce(sum(pg_column_size(h.body)), 0)
		from workflow_run_reports r left join handoffs h on h.id = r.handoff_id where r.issue_key = $1`, issue).Scan(&joined, &distinct, &sent, &stored); err != nil {
		t.Fatal(err)
	}
	t.Logf("MEASURE bodies | %s | reports with a body %d | bodies %d | bytes read %d | bytes stored for them %d", size.label(), joined, distinct, sent, stored)
	w.require(t)
	return w
}

func (w *measuredWorkflow) require(t *testing.T) {
	t.Helper()
	began := time.Now()
	workflow, err := workflowstore.ReadTaskWorkflow(context.Background(), w.f.Database.Pool, w.f.Issue.Key)
	took := time.Since(began)
	if err != nil {
		t.Fatalf("read the seeded workflow: %v", err)
	}
	var reports, current, standing, waiting, edges int
	for _, a := range workflow.Attempts {
		if a.Report != nil {
			reports++
		}
		if a.Current {
			current++
		}
		if a.PassStands {
			standing++
		}
		if a.Decision == report.TaskWaiting {
			waiting++
		}
		edges += len(a.Inputs)
	}
	t.Logf("MEASURE workflow | %s | slots %d | attempts %d | reports %d | current %d | pass stands %d | waiting %d | input edges %d | check sets %d | pulls %d | one read outside the lock ms %s", w.size.label(),
		len(workflow.Tasks), len(workflow.Attempts), reports, current, standing, waiting, edges, len(workflow.Checks), len(workflow.PullRequests), holdmeasure.Millis(took))
	if want := 2*w.size.pairs*w.size.attempts + w.size.waiting; len(workflow.Attempts) != want || reports != want || len(workflow.Tasks) != w.size.tasks() {
		t.Errorf("the seeded workflow has %d tasks, %d attempts, %d reports; want %d, %d, %d", len(workflow.Tasks), len(workflow.Attempts), reports, w.size.tasks(), want, want)
	}
}

func (w *measuredWorkflow) traced(t *testing.T) (core.Deps, *holdmeasure.Tracer) {
	t.Helper()
	tracer := &holdmeasure.Tracer{}
	deps := *api.ServerDepsForTest(w.f.Served)
	deps.Store = storetest.TracedStore(t, w.f.Database, tracer)
	return deps, tracer
}

var waitSections = []holdmeasure.Starter{
	{Name: "read architect", Contains: "issue_role_session_holders"},
	{Name: "read workflow", Contains: "i.closed_at is null, i.last_seq"},
	{Name: "write notices", Contains: "select now()"},
	{Name: "commit", Contains: "=commit"},
}

func (w *measuredWorkflow) measureWaitNotices(t *testing.T, label string, list bool) {
	t.Helper()
	deps, tracer := w.traced(t)
	var slowest holdmeasure.Hold
	for round := range measureRounds {
		holdmeasure.Seed(t, w.f.Database.Pool, `delete from delivery_intents where dedupe_id like 'task-tester-wait:%'`)
		tracer.Reset()
		sent, err := api.NoticeTesterWaitsForTest(context.Background(), deps, w.received.Add(10*time.Minute), time.Minute)
		if err != nil {
			t.Fatalf("the notice pass: %v", err)
		}
		holds := tracer.Holds()
		if len(holds) != 1 {
			t.Fatalf("the pass took %d owner locks, want one", len(holds))
		}
		t.Logf("MEASURE wait-notices | %s | round %d | ms %s | trips %d | statements %d | notices %d", label, round+1,
			holdmeasure.Millis(holds[0].Held()), holds[0].Trips(), holds[0].Queued(), sent)
		if sent != w.size.waiting {
			t.Errorf("the pass sent %d notices, want %d", sent, w.size.waiting)
		}
		if holds[0].Held() > slowest.Held() {
			slowest = holds[0]
		}
	}
	slowest.Report(t, "wait-notices, "+label, waitSections)
	if list {
		slowest.List(t, "wait-notices", 60)
	}
}

var (
	workflowToday  = workflowSize{name: "today", pairs: 15, attempts: 7, waiting: 3, bodyBytes: 4096}
	workflowTen    = workflowSize{name: "ten times", pairs: 150, attempts: 7, waiting: 30, bodyBytes: 4096}
	workflowThirty = workflowSize{name: "thirty times", pairs: 450, attempts: 7, waiting: 90, bodyBytes: 4096}
)

func TestMeasurePublishWithATaskWorkflow(t *testing.T) {
	for _, c := range []struct {
		size          workflowSize
		heads, checks int
	}{{workflowToday, 900, 1}, {workflowToday, 900, 10}, {workflowTen, 900, 10}, {workflowTen, 9000, 1}, {workflowTen, 9000, 10}} {
		t.Run(fmt.Sprintf("%s-heads-%d-checks-%d", strings.ReplaceAll(c.size.name, " ", "-"), c.heads, c.checks), func(t *testing.T) {
			w := newMeasuredWorkflow(t, c.size)
			deps, tracer := w.traced(t)
			settler := delivery.NewCheckStatesSettlerForTest(deps, nil, testserver.CheckStatesTestSchedule, core.CheckStatesHooksForTest{})
			m := &measuredHeads{issue: w.f.Issue.Key, artifact: w.f.Issue.Document, repo: apitest.SettlementRepo, heads: c.heads,
				checks: measuredChecks(c.checks), version: 1, results: "seed", first: w.first}
			seedHeads(t, settler, w.f.Database, tracer, m)
			label := fmt.Sprintf("workflow %s, %d heads x %d checks", c.size.name, c.heads, c.checks)
			measureSettles(t, settler, w.f.Database, tracer, label, m, c.checks == 1)
			m.first = []delivery.HeadStatesForTest{m.first[0], headWith(waitingHead, apitest.SettlementPull+1, "yes")}
			m.scope = nil
			hold, events, parts, _ := settleOnce(t, settler, w.f.Database, tracer, m.issue, m.computed())
			var decided, notices int
			if err := w.f.Database.Pool.QueryRow(context.Background(), `
				select (select count(*) from workflow_run_reports where issue_key = $1 and task_decision = 'pass' and run_id in (select attempt from workflow_task_slots where issue_key = $1 and task_id like 't%')),
				       (select count(*) from delivery_intents)`, m.issue).Scan(&decided, &notices); err != nil {
				t.Fatal(err)
			}
			t.Logf("MEASURE decision | %s | the waiting testers' head passes | longest ms %s | trips %d | statements %d | events %d | parts %d | waiting testers now passed %d of %d | delivery intents in all %d",
				label, holdmeasure.Millis(hold.Held()), hold.Trips(), hold.Queued(), events, parts, decided, c.size.waiting, notices)
			hold.Report(t, label+" | the waiting testers' head passes", publishSections)
		})
	}
}

func TestMeasureTesterWaitNotices(t *testing.T) {
	bodies, large := workflowTen, workflowTen
	bodies.name, bodies.bodyBytes = "ten times with bodies of 32 kB", 32_000
	large.name, large.bodyBytes = "ten times with bodies of 250 kB", 250_000
	large.ownBodies = true
	all := workflowSize{name: "300 waiting testers", pairs: 15, attempts: 7, waiting: 300, bodyBytes: 4096}
	hundred := workflowSize{name: "hundred times", pairs: 1500, attempts: 7, waiting: 300, bodyBytes: 4096}
	for _, size := range []workflowSize{workflowToday, workflowTen, workflowThirty, bodies, large, all, hundred} {
		t.Run(strings.ReplaceAll(strings.ReplaceAll(size.name, " ", "-"), ",", ""), func(t *testing.T) {
			newMeasuredWorkflow(t, size).measureWaitNotices(t, size.label(), size.name == "today")
		})
	}
}
