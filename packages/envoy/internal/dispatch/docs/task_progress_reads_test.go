package docs

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// mainTaskProgressSnapshot and mainTaskProgressRemaining are the snapshot and the remaining read
// main ran before INFRA-8556, copied as literals so no edit of this package's constants moves
// them: the snapshot answers the first $2 drifted issues after the key $1, and the remaining read
// whether any issue is drift. Each tests the drift predicate on every issue it passes, so with no
// drift, as a boot after a complete reconciliation finds, either reads every issue whatever $2
// says: on a production-shaped copy of 24,020 issues, 193,391 buffers at every page from 50 down
// to 6, which met the snapshot's 1 s statement_timeout at boot.
const (
	mainLatestPrimaryVersion = `(
	select coalesce(max(v.number), 0)
	from artifacts a join artifact_versions v on v.artifact_id = a.id
	where a.issue_key = i.key and a.is_primary
)`
	mainTaskProgressDrift = `(i.tasks_version is distinct from ` + mainLatestPrimaryVersion + `
	or not exists (
		select 1 from issue_task_progress_rules r
		where r.issue_key = i.key and r.counted_version = i.tasks_version and r.rule = '` + TaskProgressRule + `'
	))`
	mainTaskProgressSnapshot = `
	select i.key, ` + mainLatestPrimaryVersion + `,
	       coalesce((
	         select v.markdown from artifacts a join artifact_versions v on v.artifact_id = a.id
	         where a.issue_key = i.key and a.is_primary and v.markdown is not null
	         order by v.number desc limit 1
	       ), '')
	from issues i
	where ` + mainTaskProgressDrift + ` and i.key > $1
	order by i.key
	limit $2`
	mainTaskProgressRemaining = `select exists(select 1 from issues i where ` + mainTaskProgressDrift + `)`
)

// seedCountedIssues commits issues TP-1 to TP-<issues>, each with a primary document of versions
// versions, counted and stamped at its latest version by this build's rule, so none is drift, and
// analyzes the tables the reconciliation reads, as autovacuum would have on a database of that
// size.
func seedCountedIssues(t *testing.T, database *store.Store, issues, versions int) {
	t.Helper()
	ctx := context.Background()
	for _, step := range []struct {
		statement string
		arguments []any
	}{
		{`insert into projects (key, name, default_assignee) values ('TP', 'Task progress', 'alice') on conflict (key) do nothing`, nil},
		{`insert into issues (key, project_key, number, title, created_by, rank, tasks_done, tasks_total, tasks_version)
		  select 'TP-' || n, 'TP', n, 'Issue', '{"kind":"user","id":"alice"}', 'U', 1, 2, $2
		  from generate_series(1, $1::int) n`, []any{issues, versions}},
		{`insert into artifacts (issue_key, project_key, slug, name, kind, is_primary, created_by)
		  select 'TP-' || n, 'TP', 'spec', 'spec.md', 'doc', true, '{"kind":"user","id":"alice"}'
		  from generate_series(1, $1::int) n`, []any{issues}},
		{`insert into artifact_versions (artifact_id, number, markdown, authors)
		  select a.id, v, $2, '[]'
		  from artifacts a cross join generate_series(1, $1::int) v
		  where a.project_key = 'TP' and a.is_primary`, []any{versions, oneOfTwo}},
		{`insert into issue_task_progress_rules (issue_key, counted_version, rule)
		  select key, $1, $2 from issues where project_key = 'TP'`, []any{versions, TaskProgressRule}},
		{`analyze issues, artifacts, artifact_versions, issue_task_progress_rules`, nil},
	} {
		if _, err := database.Pool.Exec(ctx, step.statement, step.arguments...); err != nil {
			t.Fatalf("seed %d counted issues of %d versions: %v", issues, versions, err)
		}
	}
}

// statementRecorder records the text and the arguments of every statement started on the pool it
// traces (storetest.Traced), so a test can explain each statement a pass sent.
type statementRecorder struct {
	mu         sync.Mutex
	statements []recordedStatement
}

type recordedStatement struct {
	sql       string
	arguments []any
}

func (r *statementRecorder) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.statements = append(r.statements, recordedStatement{sql: data.SQL, arguments: slices.Clone(data.Args)})
	return ctx
}

func (r *statementRecorder) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

// reads is each distinct statement recorded that reads or writes rows, in the order first sent: a
// transaction's begin (with the bounds it arms), commit and rollback are left out.
func (r *statementRecorder) reads() []recordedStatement {
	r.mu.Lock()
	defer r.mu.Unlock()
	seen := map[string]bool{}
	var reads []recordedStatement
	for _, statement := range r.statements {
		word, _, _ := strings.Cut(strings.TrimSpace(statement.sql), " ")
		switch strings.ToLower(word) {
		case "begin", "commit", "rollback":
			continue
		}
		key := fmt.Sprintf("%s %v", statement.sql, statement.arguments)
		if !seen[key] {
			seen[key] = true
			reads = append(reads, statement)
		}
	}
	return reads
}

// No statement of a reconciliation pass reads more of any table than a batch is for: at most
// taskProgressBatch issues, their stamps, their primary documents and those documents' versions,
// whatever the number of issues. A pass over 2,000 issues of 4 versions each, ten of them drift
// (their stamps gone, as a count an earlier build wrote leaves them), counts the ten, and every
// statement it sent, explained again under the planner's own settings, reads at most 400 rows of
// any one table: two batches' worth of each issue's versions.
//
// Control: main's snapshot (mainTaskProgressSnapshot) at the first key and main's remaining read
// (mainTaskProgressRemaining), over the same rows, each read all 2,000 issues, and the check
// fails on both.
func TestEveryTaskProgressStatementReadsAtMostABatchOfIssues(t *testing.T) {
	t.Parallel()
	const issues, versions = 2000, 4
	const bound = 2 * taskProgressBatch * versions
	database := storetest.Open(t)
	ctx := context.Background()
	seedCountedIssues(t, database, issues, versions)
	var drifted []string
	for number := 200; number <= issues; number += 200 {
		key := fmt.Sprintf("TP-%d", number)
		if _, err := database.Pool.Exec(ctx, `delete from issue_task_progress_rules where issue_key = $1`, key); err != nil {
			t.Fatalf("take %s's stamp away: %v", key, err)
		}
		drifted = append(drifted, key)
	}
	recorder := &statementRecorder{}
	_, logger := testLogger(slog.LevelInfo)
	service := New(Deps{Store: storetest.TracedStore(t, database, recorder), Events: events.NewBroker(), Settle: time.Hour, Logger: logger})
	testcleanup.Add(t, func() { _ = service.Shutdown(context.Background()) })

	if reconcilePass(t, service) {
		t.Fatal("the pass left drift with nothing held")
	}

	for _, key := range drifted {
		requireCounted(t, database, key, 1, 2, versions)
	}
	check := func(tb testing.TB, name string, plan json.RawMessage) {
		read := map[string]float64{}
		for _, scan := range explaintest.ScanReads(t, plan) {
			read[scan.Relation] += scan.RowsRead
		}
		for _, relation := range slices.Sorted(maps.Keys(read)) {
			if read[relation] > bound {
				tb.Errorf("%s read %.0f rows of %s, past the %d a batch's statement may read of %d issues of %d versions:\n%s",
					name, read[relation], relation, bound, issues, versions, explaintest.Outline(t, plan))
			}
		}
	}
	statements := recorder.reads()
	readIssues := false
	for index, statement := range statements {
		name := fmt.Sprintf("the pass's statement %d, %.80q", index+1, strings.Join(strings.Fields(statement.sql), " "))
		plan := explaintest.AnalyzedPlanUnder(t, ctx, database.Pool, statement.sql, nil, statement.arguments...)
		for _, scan := range explaintest.ScanReads(t, plan) {
			readIssues = readIssues || scan.Relation == "issues"
		}
		check(t, name, plan)
	}
	if !readIssues {
		t.Fatalf("none of the pass's %d statements read issues: the recorder saw no snapshot, so the check above judged nothing", len(statements))
	}
	for _, control := range []struct {
		name, statement string
		arguments       []any
	}{
		{"main's snapshot at the first key", mainTaskProgressSnapshot, []any{"", taskProgressBatch}},
		{"main's remaining read", mainTaskProgressRemaining, nil},
	} {
		plan := explaintest.AnalyzedPlanUnder(t, ctx, database.Pool, control.statement, nil, control.arguments...)
		explaintest.RequireControlFails(t, control.name, "the control",
			"a statement that reads a batch of issues from one that tests every issue", plan,
			func(tb testing.TB) { check(tb, control.name, plan) })
	}
}

// A version an earlier build writes behind the pass, while the pass is on later issues, is
// counted before the pass returns. Sixty uncounted issues make a first batch of taskProgressBatch
// and a second of ten; while the second batch is parked in its count phase, a version 2 with no
// count is written to the spec of the first issue, which the first batch counted, as a server of
// an earlier build writes one. The pass returns having counted that issue at version 2, and every
// other issue at version 1.
func TestTaskProgressCountsAVersionWrittenBehindThePass(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	markdowns := make([]string, taskProgressBatch+10)
	for index := range markdowns {
		markdowns[index] = oneOfTwo
	}
	keys := seedUncountedIssues(t, database, markdowns...)
	first := slices.Min(keys)
	service, _ := taskProgressService(t, database)
	second := newParkOnce(t)
	counts := 0
	service.taskProgressTest = &taskProgressTest{inCount: func(context.Context, []string) {
		counts++
		if counts == 2 {
			second.park(0)
		}
	}}

	returned := reconcileInTheBackground(t, service)
	testwait.Receive(t, "the second batch to park in its count phase", second.parked)
	requireCounted(t, database, first, 1, 2, 1)
	appendSpecVersion(t, database, first, 2, threeOfAll)
	second.free()
	if left := testwait.Receive(t, "the pass to return", returned); left {
		t.Fatal("the pass left drift with nothing held")
	}

	requireCounted(t, database, first, 3, 3, 2)
	for _, key := range keys {
		if key != first {
			requireCounted(t, database, key, 1, 2, 1)
		}
	}
}
