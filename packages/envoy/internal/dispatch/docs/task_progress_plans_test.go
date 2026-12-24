package docs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
<<<<<<< ours
||||||| base
	"time"
=======
	"testing/synctest"
	"time"
>>>>>>> theirs

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

type loopMark struct{}

type explainingMark struct{}

type loopStatement struct {
	sql  string
	args []any
}

type explainedStatement struct {
	sql  string
	plan explainedPlan
}

type loopTracer struct {
	control map[string]bool
	armed   atomic.Bool

	mu        sync.Mutex
	sent      []loopStatement
	explained []explainedStatement
	failures  []error
}

func (l *loopTracer) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if ctx.Value(loopMark{}) == nil || ctx.Value(explainingMark{}) != nil {
		return ctx
	}
	statement := loopStatement{sql: data.SQL, args: slices.Clone(data.Args)}
	l.mu.Lock()
	l.sent = append(l.sent, statement)
	l.mu.Unlock()
	if !l.armed.Load() || l.control[data.SQL] {
		return ctx
	}
	plan, err := explainOn(context.WithValue(ctx, explainingMark{}, true), conn, statement)
	l.mu.Lock()
	defer l.mu.Unlock()
	if err != nil {
		l.failures = append(l.failures, fmt.Errorf("explain %q: %w", statement.sql, err))
	} else {
		l.explained = append(l.explained, explainedStatement{sql: statement.sql, plan: plan})
	}
	return ctx
}

func (l *loopTracer) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (l *loopTracer) statements() []loopStatement {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.sent)
}

func (l *loopTracer) since(first int) ([]explainedStatement, []error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.explained[first:]), slices.Clone(l.failures)
}

func (l *loopTracer) count() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.explained)
}

func explainOn(ctx context.Context, conn *pgx.Conn, statement loopStatement) (explainedPlan, error) {
	open, undo := "savepoint loop_explain; set local statement_timeout = 0", "rollback to savepoint loop_explain; release savepoint loop_explain"
	switch conn.PgConn().TxStatus() {
	case 'I':
		open, undo = "begin; set local statement_timeout = 0", "rollback"
	case 'T':
	default:
		return explainedPlan{}, errors.New("the connection's transaction has failed")
	}
	if _, err := conn.Exec(ctx, open, pgx.QueryExecModeSimpleProtocol); err != nil {
		return explainedPlan{}, err
	}
	var plan explainedPlan
	err := conn.QueryRow(ctx, "explain (analyze, buffers, format json) "+statement.sql, statement.args...).Scan(&plan.text)
	if _, undone := conn.Exec(context.WithoutCancel(ctx), undo, pgx.QueryExecModeSimpleProtocol); undone != nil && err == nil {
		err = undone
	}
	if err != nil {
		return explainedPlan{}, err
	}
	var explained []struct {
		Plan planNode `json:"Plan"`
	}
	if err := json.Unmarshal([]byte(plan.text), &explained); err != nil || len(explained) != 1 {
		return explainedPlan{}, fmt.Errorf("read the plan: %v: %s", err, plan.text)
	}
	plan.root = explained[0].Plan
	return plan, nil
}

func (p explainedPlan) rowsRead(table string) (rows float64, scans []string) {
	p.hasNode(func(node planNode) bool {
		if node.RelationName == table && strings.HasSuffix(node.NodeType, "Scan") {
			rows += (node.ActualRows + node.RowsRemovedByFilter + node.RowsRemovedByIndexRecheck) * node.ActualLoops
			scans = append(scans, node.NodeType)
		}
		return false
	})
	return rows, scans
}

func (p explainedPlan) relationsRead() []string {
	var relations []string
	p.hasNode(func(node planNode) bool {
		if node.RelationName != "" && node.ActualLoops > 0 && !slices.Contains(relations, node.RelationName) {
			relations = append(relations, node.RelationName)
		}
		return false
	})
	slices.Sort(relations)
	return relations
}

type planNode struct {
	NodeType                  string     `json:"Node Type"`
	RelationName              string     `json:"Relation Name"`
	IndexName                 string     `json:"Index Name"`
	ActualRows                float64    `json:"Actual Rows"`
	ActualLoops               float64    `json:"Actual Loops"`
	RowsRemovedByFilter       float64    `json:"Rows Removed by Filter"`
	RowsRemovedByIndexRecheck float64    `json:"Rows Removed by Index Recheck"`
	Plans                     []planNode `json:"Plans"`
}

type explainedPlan struct {
	text string
	root planNode
}

func (p explainedPlan) hasNode(holds func(planNode) bool) bool {
	nodes := []planNode{p.root}
	for len(nodes) > 0 {
		node := nodes[len(nodes)-1]
		nodes = append(nodes[:len(nodes)-1], node.Plans...)
		if holds(node) {
			return true
		}
	}
	return false
}

func (p explainedPlan) scansIndex(index string) bool {
	return p.hasNode(func(node planNode) bool {
		switch node.NodeType {
		case "Index Scan", "Index Only Scan", "Bitmap Index Scan":
			return node.IndexName == index
		}
		return false
	})
}

func (p explainedPlan) scansTable(table string) bool {
	return p.hasNode(func(node planNode) bool { return node.NodeType == "Seq Scan" && node.RelationName == table })
}

func explainPage(t *testing.T, database *store.Store, mode string, statement loopStatement, settings ...string) explainedPlan {
	t.Helper()
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	steps := append([]string{"set local plan_cache_mode = " + mode}, settings...)
	for _, step := range append(steps, "prepare owe_page as "+statement.sql) {
		if _, err := tx.Exec(ctx, step, pgx.QueryExecModeSimpleProtocol); err != nil {
			t.Fatalf("%s: %v", step, err)
		}
	}
	values := make([]string, len(statement.args))
	for index, arg := range statement.args {
		if text, ok := arg.(string); ok {
			values[index] = store.QuoteLiteral(text)
		} else {
			values[index] = fmt.Sprint(arg)
		}
	}
	var plan explainedPlan
	explain := "explain (analyze, format json) execute owe_page(" + strings.Join(values, ", ") + ")"
	if err := tx.QueryRow(ctx, explain, pgx.QueryExecModeSimpleProtocol).Scan(&plan.text); err != nil {
		t.Fatalf("%s under %s: %v", explain, mode, err)
	}
	if _, err := tx.Exec(ctx, "deallocate owe_page", pgx.QueryExecModeSimpleProtocol); err != nil {
		t.Fatalf("deallocate the prepared statement: %v", err)
	}
	var explained []struct {
		Plan planNode `json:"Plan"`
	}
	if err := json.Unmarshal([]byte(plan.text), &explained); err != nil || len(explained) != 1 {
		t.Fatalf("read the plan under %s: %v: %s", mode, err, plan.text)
	}
	plan.root = explained[0].Plan
	return plan
}

<<<<<<< ours
||||||| base
// No pass reads every issue, whether the loop rests or is woken.
//
// A thousand issues are counted and stamped before the loop starts. After its boot round, the
// loop makes no statement and ends no round over an hour of its clock and more than a minute of
// the real clock: the loop runs on a fake clock (Deps.Clock), so the hour passes when the test
// moves it, and a timer of the real clock, as the minute's tick of the reconciliation before the
// owed table was, is reached only by holding the real clock past it. Its pool's tracer keeps each
// statement whose context carries the loop's mark, so what it keeps is what the loop sent.
//
// Then three of the issues are owed, by versions written with no count, and the loop is woken.
// Each statement the woken pass sends runs first under `explain (analyze)` on its own connection,
// in a savepoint rolled back before it runs (loopTracer), so each plan reads the state the
// statement runs on, the owed rows its transaction has not yet deleted included. Every scan of
// issues in those plans examines at most the three owed issues' rows. A wake with nothing owed
// then sends one statement, which reads task_progress_owed alone.
//
// Control: a statement in the publish, before its write, that counts every issue while
// task_progress_owed holds a row, fails this test on its scan of issues.
func TestNoPassReadsEveryIssueWhileNothingIsOwed(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	keys := seedCountedIssues(t, database, 1000)
	requireTaskOwed(t, database, "once the counted issues have committed,")

	tracer := &loopTracer{control: map[string]bool{taskProgressLimits.beginQuery(): true, "commit": true, "rollback": true}}
	traced := storetest.Reopened(t, database, func(config *pgxpool.Config) { config.ConnConfig.Tracer = tracer })
	fake := clocktest.New(time.Date(2026, 12, 16, 9, 0, 0, 0, time.UTC))
	_, logger := testLogger(slog.LevelInfo)
	service := New(Deps{
		Store: traced, Events: events.NewBroker(), Settle: time.Hour, Logger: logger, TestHooks: true, Clock: fake,
		NoCompactionQueue: true,
	})
	testcleanup.Add(t, func() { _ = service.Shutdown(context.Background()) })
	waits := make(chan loopWait, 64)
	service.taskProgressTest = &taskProgressTest{waiting: recordWaits(service, waits)}
	started := time.Now()
	loop := runTaskProgressLoopIn(t, context.WithValue(context.Background(), loopMark{}, true), service)
	var booted loopWait
	for booted.rounds < 1 {
		booted = testwait.Receive(t, "the loop's wait after its boot round", waits)
	}
	if got, want := workerShape(readWorker(t, service)), "boot_done=true pause=running rounds=1 last=1:boot:no drift"; got != want {
		t.Fatalf("after its boot round the worker reads %s, want %s", got, want)
	}
	boot := len(tracer.statements())
	if boot == 0 {
		t.Fatal("the tracer kept no statement of the boot round, so it would keep none the hour sent either")
	}

	end := fake.Now().Add(time.Hour)
	fake.Advance(time.Hour)
	if booted.ok && !booted.at.After(end) {
		testwait.Receive(t, "the loop's wait after the pass its timer ran", waits)
	}
	testwait.Span(t, time.Until(started.Add(time.Minute+5*time.Second)),
		"a loop at rest leaves no state to wait on; a timer of the real clock, which neither Deps.Clock "+
			"nor synctest.Wait reaches, the loop talking to Postgres, fires only once its minute has passed; "+
			"and no later action of the test shows a round it was not woken for")
	if sent := tracer.statements()[boot:]; len(sent) != 0 {
		t.Fatalf("an hour of the loop's clock and %s of the real one sent %d statements, want none: %v",
			time.Since(started).Round(time.Second), len(sent), sent)
	}
	if booted.ok {
		t.Fatalf("after its boot round the loop waits for a timer at %s, want a rest with none", booted.at.Format(time.RFC3339))
	}
	if rounds := readWorker(t, service).Rounds; rounds != 1 {
		t.Fatalf("an hour of the loop's clock and %s of the real one ran %d rounds after its boot round, want none",
			time.Since(started).Round(time.Second), rounds-1)
	}

	owed := keys[:3]
	for _, key := range owed {
		appendSpecVersion(t, database, key, 2, twoOfThree)
	}
	requireTaskOwed(t, database, "once three versions with no count have committed,", owed...)
	tracer.armed.Store(true)
	loop.wake()
	if rested := awaitRest(t, waits, "the loop to rest after the round its wake ran"); rested.rounds != 2 {
		t.Fatalf("once woken the loop rested after %d rounds, want its boot round and the woken one", rested.rounds)
	}
	for _, key := range owed {
		requireCounted(t, database, key, 2, 3, 2)
	}
	woken, failures := tracer.since(0)
	if len(failures) > 0 {
		t.Fatalf("explaining the woken pass's statements failed: %v", failures)
	}
	if len(woken) == 0 {
		t.Fatal("the tracer explained no statement of the woken pass")
	}
	for _, statement := range woken {
		if read, scans := statement.plan.rowsRead("issues"); read > float64(len(owed)) {
			t.Errorf("a statement of the woken pass examined %v rows of issues through %v, want at most the %d owed: %s\n%s",
				read, scans, len(owed), statement.sql, statement.plan.text)
		}
	}

	first := tracer.count()
	loop.wake()
	if rested := awaitRest(t, waits, "the loop to rest after the round a wake with nothing owed ran"); rested.rounds != 3 {
		t.Fatalf("woken with nothing owed the loop rested after %d rounds, want 3", rested.rounds)
	}
	idle, failures := tracer.since(first)
	if len(failures) > 0 {
		t.Fatalf("explaining the statements of the wake with nothing owed failed: %v", failures)
	}
	if len(idle) != 1 {
		t.Fatalf("a wake with nothing owed sent %d statements besides its begin and commit, want the owed table's read alone: %v", len(idle), idle)
	}
	if read := idle[0].plan.relationsRead(); !slices.Equal(read, []string{"task_progress_owed"}) {
		t.Errorf("a wake with nothing owed read %v, want task_progress_owed alone: %s\n%s", read, idle[0].sql, idle[0].plan.text)
	}
}

=======
// No pass reads every issue, whether the loop rests or is woken.
//
// A thousand issues are counted and stamped before the loop starts. After its boot round, the
// loop makes no statement and ends no round over an hour on its injected clock and more than
// a minute on Go's synthetic clock. An accidental wall-clock ticker still fires inside the bubble.
// The pool's tracer keeps each statement whose context carries the loop's mark.
//
// Then three of the issues are owed, by versions written with no count, and the loop is woken.
// Each statement the woken pass sends runs first under `explain (analyze)` on its own connection,
// in a savepoint rolled back before it runs (loopTracer), so each plan reads the state the
// statement runs on, the owed rows its transaction has not yet deleted included. Every scan of
// issues in those plans examines at most the three owed issues' rows. A wake with nothing owed
// then sends one statement, which reads task_progress_owed alone.
//
// Control: a statement in the publish, before its write, that counts every issue while
// task_progress_owed holds a row, fails this test on its scan of issues.
func TestNoPassReadsEveryIssueWhileNothingIsOwed(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	keys := seedCountedIssues(t, database, 1000)
	requireTaskOwed(t, database, "once the counted issues have committed,")

	tracer := &loopTracer{control: map[string]bool{taskProgressLimits.beginQuery(): true, "commit": true, "rollback": true}}
	traced := storetest.Reopened(t, database, func(config *pgxpool.Config) { config.ConnConfig.Tracer = tracer })
	// Initialize the pool's connection and cancellation channel outside the bubble.
	conn, err := traced.Pool.Acquire(context.Background())
	if err != nil {
		t.Fatalf("open the traced connection: %v", err)
	}
	conn.Release()

	synctest.Test(t, func(t *testing.T) {
		fake := clocktest.New(time.Date(2026, 12, 16, 9, 0, 0, 0, time.UTC))
		_, logger := testLogger(slog.LevelInfo)
		service := New(Deps{
			Store: traced, Events: events.NewBroker(), Settle: time.Hour, Logger: logger, TestHooks: true, Clock: fake,
			NoCompactionQueue: true,
		})
		testcleanup.Add(t, func() { _ = service.Shutdown(context.Background()) })
		waits := make(chan loopWait, 64)
		service.taskProgressTest = &taskProgressTest{waiting: recordWaits(service, waits)}
		loop := runTaskProgressLoopIn(t, context.WithValue(t.Context(), loopMark{}, true), service)
		lastWait := func() loopWait {
			synctest.Wait()
			var wait loopWait
			for {
				select {
				case wait = <-waits:
				default:
					return wait
				}
			}
		}
		booted := lastWait()
		if booted.rounds != 1 {
			t.Fatalf("the loop reported a wait after %d rounds, want its boot round", booted.rounds)
		}
		if got, want := workerShape(readWorker(t, service)), "boot_done=true pause=running rounds=1 last=1:boot:no drift"; got != want {
			t.Fatalf("after its boot round the worker reads %s, want %s", got, want)
		}
		boot := len(tracer.statements())
		if boot == 0 {
			t.Fatal("the tracer kept no statement of the boot round, so it would keep none the hour sent either")
		}

		fake.Advance(time.Hour)
		// This sleep advances only the bubble's clock. Wait for any work it woke to finish.
		time.Sleep(time.Minute + 5*time.Second)
		synctest.Wait()
		if sent := tracer.statements()[boot:]; len(sent) != 0 {
			t.Fatalf("an hour of the loop's clock and a minute of Go time sent %d statements, want none: %v", len(sent), sent)
		}
		if booted.ok {
			t.Fatalf("after its boot round the loop waits for a timer at %s, want a rest with none", booted.at.Format(time.RFC3339))
		}
		if rounds := readWorker(t, service).Rounds; rounds != 1 {
			t.Fatalf("an hour of the loop's clock and a minute of Go time ran %d rounds after its boot round, want none", rounds-1)
		}

		owed := keys[:3]
		for _, key := range owed {
			appendSpecVersion(t, database, key, 2, twoOfThree)
		}
		requireTaskOwed(t, database, "once three versions with no count have committed,", owed...)
		tracer.armed.Store(true)
		loop.wake()
		if rested := lastWait(); rested.ok || rested.rounds != 2 {
			t.Fatalf("once woken the loop waited after %d rounds, timer=%t; want two rounds and no timer", rested.rounds, rested.ok)
		}
		for _, key := range owed {
			requireCounted(t, database, key, 2, 3, 2)
		}
		woken, failures := tracer.since(0)
		if len(failures) > 0 {
			t.Fatalf("explaining the woken pass's statements failed: %v", failures)
		}
		if len(woken) == 0 {
			t.Fatal("the tracer explained no statement of the woken pass")
		}
		for _, statement := range woken {
			if read, scans := statement.plan.rowsRead("issues"); read > float64(len(owed)) {
				t.Errorf("a statement of the woken pass examined %v rows of issues through %v, want at most the %d owed: %s\n%s",
					read, scans, len(owed), statement.sql, statement.plan.text)
			}
		}

		first := tracer.count()
		loop.wake()
		if rested := lastWait(); rested.ok || rested.rounds != 3 {
			t.Fatalf("woken with nothing owed the loop waited after %d rounds, timer=%t; want three rounds and no timer", rested.rounds, rested.ok)
		}
		idle, failures := tracer.since(first)
		if len(failures) > 0 {
			t.Fatalf("explaining the statements of the wake with nothing owed failed: %v", failures)
		}
		if len(idle) != 1 {
			t.Fatalf("a wake with nothing owed sent %d statements besides its begin and commit, want the owed table's read alone: %v", len(idle), idle)
		}
		if read := idle[0].plan.relationsRead(); !slices.Equal(read, []string{"task_progress_owed"}) {
			t.Errorf("a wake with nothing owed read %v, want task_progress_owed alone: %s\n%s", read, idle[0].sql, idle[0].plan.text)
		}
	})
}

>>>>>>> theirs
// A pass reads the owed rows a page at a time: with a backlog of many pages, each statement of the
// pass examines at most one page of task_progress_owed's rows (taskProgressBatch), on its first
// page and on each later one. Two hundred counted issues are owed three rows each, twelve pages of
// rows, and analyzed. Each statement the pass sends runs first under `explain (analyze)` on its own
// connection (loopTracer), against the state it runs on. The pass deletes every row, since every
// issue is current.
func TestAPassReadsTheOwedRowsAPageAtATime(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	keys := seedCountedIssues(t, database, 200)
	if _, err := database.Pool.Exec(ctx, `insert into task_progress_owed (issue_key) select k from unnest($1::text[]) k, generate_series(1, 3)`, keys); err != nil {
		t.Fatalf("owe each issue three rows: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `analyze task_progress_owed`); err != nil {
		t.Fatalf("read the owed rows' statistics: %v", err)
	}
	tracer := &loopTracer{control: map[string]bool{taskProgressLimits.beginQuery(): true, "commit": true, "rollback": true}}
	service, _ := taskProgressService(t, storetest.Reopened(t, database, func(config *pgxpool.Config) { config.ConnConfig.Tracer = tracer }))
	tracer.armed.Store(true)
	passed := make(chan bool, 1)
	go func() { passed <- service.ReconcileTaskProgress(context.WithValue(ctx, loopMark{}, true)) }()
	if testwait.Receive(t, "the pass to return", passed) {
		t.Fatal("the pass left drift with nothing held")
	}
	requireTaskOwed(t, database, "once the pass has ended,")
	explained, failures := tracer.since(0)
	if len(failures) > 0 {
		t.Fatalf("explaining the pass's statements failed: %v", failures)
	}
	snapshots := 0
	for _, statement := range explained {
		if statement.sql == taskProgressSnapshot {
			snapshots++
		}
		if read, scans := statement.plan.rowsRead("task_progress_owed"); read > taskProgressBatch {
			t.Errorf("a statement of the pass examined %v owed rows through %v, want at most a page of %d: %s\n%s",
				read, scans, taskProgressBatch, statement.sql, statement.plan.text)
		}
	}
	if want := 3 * len(keys) / taskProgressBatch; snapshots < want {
		t.Errorf("the pass read %d pages, want at least the %d its %d owed rows fill", snapshots, want, 3*len(keys))
	}
}

// The step that owes the stamps of another rule reads them a page at a time through the index of
// the stamps by rule and key (issue_task_progress_rules_rule, migration 20261222175305): each page
// reads at most a batch of stamps, whether their issues are owed already or not, and never the
// whole table, in each plan Postgres can run it with: the custom plan, made for the cursor and the
// batch a call binds, and the generic plan, made for no value. Of two thousand counted issues, four
// hundred are stamped by a rule below this build's and two hundred by one above it, and three
// hundred and a hundred and fifty of those are owed already. The step runs with a batch of fifty,
// its pool's tracer keeps each page it sends, and each page is then explained again with every
// issue it could owe owed. The control explains each page with every index scan turned off, which
// leaves it reading the whole table of stamps: the same check finds that read, so it can fail.
func TestTheStepThatOwesTheStampsOfAnotherRuleReadsThemThroughTheirIndex(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	const batch = 50
	seedCountedIssues(t, database, 2000)
	for _, step := range []string{
		`update issue_task_progress_rules set rule = 'an-earlier-rule' where issue_key in (select 'TP-' || g from generate_series(1, 400) g)`,
		`update issue_task_progress_rules set rule = 'zz-a-later-rule' where issue_key in (select 'TP-' || g from generate_series(401, 600) g)`,
		`insert into task_progress_owed (issue_key) select 'TP-' || g from generate_series(1, 300) g`,
		`insert into task_progress_owed (issue_key) select 'TP-' || g from generate_series(401, 550) g`,
		`analyze issue_task_progress_rules, task_progress_owed`,
	} {
		if _, err := database.Pool.Exec(ctx, step); err != nil {
			t.Fatalf("%s: %v", step, err)
		}
	}
	tracer := &loopTracer{}
	service, _ := taskProgressService(t, storetest.Reopened(t, database, func(config *pgxpool.Config) { config.ConnConfig.Tracer = tracer }))
	service.taskProgressTest = &taskProgressTest{oweBatch: batch}
	if !service.oweOtherRules(context.WithValue(ctx, loopMark{}, true)) {
		t.Fatal("the step that owes the stamps of another rule failed")
	}
	var owed int
	if err := database.Pool.QueryRow(ctx, `select count(distinct issue_key) from task_progress_owed`).Scan(&owed); err != nil || owed != 600 {
		t.Fatalf("after the step %d issues are owed (%v), want the 600 a stamp of another rule vouches for", owed, err)
	}
	control := map[string]bool{taskProgressLimits.beginQuery(): true, "commit": true, "rollback": true}
	var pages []loopStatement
	for _, statement := range tracer.statements() {
		if !control[statement.sql] {
			pages = append(pages, statement)
		}
	}
	if len(pages) < 4 {
		t.Fatalf("the step sent %d pages, want several: %v", len(pages), pages)
	}
	noIndex := []string{"set local enable_indexscan = off", "set local enable_indexonlyscan = off", "set local enable_bitmapscan = off"}
	for index, page := range pages {
		for _, mode := range []string{"force_custom_plan", "force_generic_plan"} {
			plan := explainPage(t, database, mode, page)
			if read, scans := plan.rowsRead("issue_task_progress_rules"); read > batch ||
				!plan.scansIndex("issue_task_progress_rules_rule") || plan.scansTable("issue_task_progress_rules") {
				t.Errorf("under %s page %d of %d (%v) read %v stamps through %v, want at most a batch of %d through issue_task_progress_rules_rule alone: %s\n%s",
					mode, index+1, len(pages), page.args, read, scans, batch, page.sql, plan.text)
			}
			if plan := explainPage(t, database, mode, page, noIndex...); plan.scansIndex("issue_task_progress_rules_rule") ||
				!plan.scansTable("issue_task_progress_rules") {
				t.Errorf("under %s with no index scan the control's plan of page %d still reads the stamps through issue_task_progress_rules_rule, or not the whole table, so the check cannot fail: %s",
					mode, index+1, plan.text)
			}
		}
	}
}

// The tracer explains a loop statement inside the loop's own transaction, whose statement_timeout
// is the loop's, taskProgressStatementTimeout. An explain that ran under that bound failed whenever
// the server took longer than it for the explain alone, though the statement the loop sent after it
// ran within it, so a test that read the plans failed on the tracer and not on the loop. Here the
// loop's transaction is one with a 100 ms statement_timeout and the explained statement runs for
// 300 ms: the explain answers its plan, and afterwards the transaction's statement_timeout is its
// own 100 ms again, so the loop's next statement keeps the loop's bound.
//
// Control: with the explain left under the transaction's statement_timeout, it fails with SQLSTATE
// 57014 and the test fails there.
func TestTheTracersExplainIsNotBoundByTheLoopsStatementTimeout(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := testwait.Context(t)
	connection, err := database.Pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire a connection: %v", err)
	}
	defer connection.Release()
	conn := connection.Conn()
	if _, err := conn.Exec(ctx, "begin; set local statement_timeout = 100", pgx.QueryExecModeSimpleProtocol); err != nil {
		t.Fatalf("begin a transaction with a 100 ms statement_timeout: %v", err)
	}
	defer func() { _, _ = conn.Exec(context.WithoutCancel(ctx), "rollback", pgx.QueryExecModeSimpleProtocol) }()
	if _, err := explainOn(ctx, conn, loopStatement{sql: "select pg_sleep(0.3)"}); err != nil {
		t.Fatalf("the explain of a statement that runs for 300 ms, in a transaction whose statement_timeout is 100 ms, failed: %v; want its plan", err)
	}
	var timeout string
	if err := conn.QueryRow(ctx, "show statement_timeout", pgx.QueryExecModeSimpleProtocol).Scan(&timeout); err != nil {
		t.Fatalf("read the transaction's statement_timeout after the explain: %v", err)
	}
	if timeout != "100ms" {
		t.Fatalf("after the explain the transaction's statement_timeout is %s, want its own 100ms", timeout)
	}
}
