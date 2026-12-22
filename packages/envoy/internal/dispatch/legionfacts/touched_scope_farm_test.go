//go:build farm

package legionfacts

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"regexp"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/legion/legiontest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/pglisten"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The workload's rig: INFRA's size, 9,192 issues, as legiontest.Seed writes it (six issues a tree),
// and the observations the workload writes, one at a time, ten on each of ten trees in turn, as a
// working tree is observed again and again: the first observation of each tree finds it cold, and
// each later one finds it held by the process that last computed it.
const (
	workloadTrees        = 1532
	workloadIssues       = 9192
	workloadObservations = 100
	workloadTouchedTrees = 10
	// workloadHourly is production's observations in one busy hour (8,865), which the rows an hour
	// below are scaled by: arithmetic, not a reading.
	workloadHourly = 8865
	// workloadEventsChannel is api.EventsChannel, which this package cannot import (api imports it):
	// the channel each committed event notifies, a wake of the server's facts loop.
	workloadEventsChannel = "dispatch_events"
)

// factsRead is one class of statement of the facts loop, by the text pg_stat_statements keeps.
type factsRead struct {
	name    string
	tree    bool
	matches *regexp.Regexp
}

// factsReads is the reads of a pass that grow with the project or with the trees it touches: the
// reads of the project's issues and of its daemon's report whole, the walk of the touched trees
// and the report of the issues it holds that replace them, beside the scope's whole observations
// (Query Insights' full-history statement in production), the projects' standing and every
// statement of the database. tree marks the reads of issues and legion_current, which the bound
// holds to the trees a pass touches.
var factsReads = []factsRead{
	{"the project's issues (readIssues, metrics.ProjectTreeLinks)", true, regexp.MustCompile(`from issues where project_key = \$1`)},
	{"the daemon's report of the whole project (legion.ReadCurrent)", true, regexp.MustCompile(`from legion_current where project = \$1 and \(value`)},
	{"the walk of the touched trees (readScopeIssues, metrics.TreeLinksOf)", true, regexp.MustCompile(`^\s*with recursive climbed`)},
	{"the daemon's report of the held issues (legion.ReadCurrentOf)", true, regexp.MustCompile(`from legion_current where project = \$1 and issue_key = any`)},
	{"the scope's whole observations (the full-history statement)", false, regexp.MustCompile(`from legion_observations where project = \$1 and issue_key = any\(\$2\)`)},
	{"the projects' standing (legionProjects)", false, regexp.MustCompile(`from projects project left join issue_facts_computed`)},
}

// TestTheFactsReadsOfAWorkloadStayTreeSizedOnAnInfraSizedRig: the facts loop as the server runs
// it, on INFRA's size, under a workload of observations, with pg_stat_statements read over the
// workload.
//
// The rig is legiontest.Seed's history of 1,532 trees, 9,192 issues. Two processes of one stamped
// release run the loop (run), each with its own listener hub on the channels the server's loop
// wakes on (dispatch_events, legion.StateChannel, delivery.ChangesChannel), its own safe horizon
// and its own lease connection, as the server's two replicas do. Once the boot passes settle, the
// test resets pg_stat_statements and writes 100 observations, one at a time, each a move of the
// phase of the open issue of one of ten trees, the ten in turn, with the announcement the Legion
// intake sends in its transaction (legion.NotifyRead), and waits for the feeds' cursors to reach
// their heads and stay there before the next. It then logs, for each class of factsReads, the
// calls, rows, shared blocks and execution time over the workload, a row per observation and an
// hour at production's rate of observations, and fails unless the rows the reads of issues and of
// legion_current answered stay within a twentieth of the project's issues for each observation: a
// pass that reads the project's issues reads all 9,192 of them. The calls of the scope's whole
// observations are the cold reads of a tree: ten at least, one for each tree's first observation,
// and one more each time the process that computes a tree no longer holds its inputs.
//
// It then writes five moves of the admission block, each the waiting line of the first 200 open
// issues turned by one more place: a page that reads such a move recomputes the tree of every open
// issue (openRows), so its scope is every tree of the rig, where the walk of the touched trees costs
// more than the whole reads (TestTheScopeWalkCrossesTheWholeReads). The same lines are logged for
// the moves, and the test fails unless their computations sent no walk of the trees: the consumer
// reads such a project whole (projectSize.readsWhole).
//
// Each check fails as UNKNOWN, and not as a pass, where factsReads recognizes neither a walk nor a
// whole-project read for the observations, or fewer whole-project reads than admission moves.
//
// A server that does not preload pg_stat_statements has no cost to read: the test fails saying
// UNKNOWN, and never reads zero.
func TestTheFactsReadsOfAWorkloadStayTreeSizedOnAnInfraSizedRig(t *testing.T) {
	database := storetest.Open(t)
	ctx := t.Context()
	pool := database.Pool
	if _, err := pool.Exec(ctx, `create extension if not exists pg_stat_statements`); err != nil {
		t.Fatalf("UNKNOWN: pg_stat_statements is not available on this server (preload it), so no statement's cost can be read: %v", err)
	}
	now := time.Now().UTC().Add(-time.Minute).Truncate(time.Second)
	fixture := legiontest.Seed(t, pool, legiontest.Spec{Project: "INFRA", Trees: workloadTrees, Now: now, Queued: true})
	var issues int64
	if err := pool.QueryRow(ctx, `select count(*) from issues where project_key = $1`, fixture.Project).Scan(&issues); err != nil {
		t.Fatalf("count the rig's issues: %v", err)
	}
	if issues != workloadIssues || len(fixture.Open) == 0 {
		t.Fatalf("the rig holds %d issues and %d open ones, and the workload is weighed on INFRA's %d", issues, len(fixture.Open), workloadIssues)
	}
	if _, err := pool.Exec(ctx, `analyze`); err != nil {
		t.Fatalf("analyze the rig: %v", err)
	}

	for _, name := range []string{"process one", "process two"} {
		startWorkloadProcess(t, pool, name)
	}
	settleFacts(t, pool, "the boot passes")
	observations := make([]workloadWrite, workloadObservations)
	for index := range observations {
		issue := fixture.Open[((index%workloadTouchedTrees)*97)%len(fixture.Open)]
		phase := []string{legion.PhaseTesting, legion.PhaseReviewing}[(index/workloadTouchedTrees)%2]
		observations[index] = workloadWrite{name: fmt.Sprintf("observation %d of %s", index+1, issue), issue: issue, field: legion.FieldPhase, value: phase}
	}
	costs := runWorkload(t, pool, fixture.Project, "workload", observations)
	treeRows := int64(0)
	for _, read := range factsReads {
		if read.tree {
			treeRows += costs[read.name].rows
		}
	}
	t.Logf("workload | the reads of issues and legion_current | rows=%d rows/observation=%.1f rows/h=%.0f | over %d issues",
		treeRows, float64(treeRows)/workloadObservations, float64(treeRows)/workloadObservations*workloadHourly, issues)
	if bound := issues / 20; treeRows/workloadObservations > bound {
		t.Errorf("the reads of issues and of legion_current answered %d rows an observation, over %d, a twentieth of the project's %d issues: the facts pass reads the project and not the trees it touches",
			treeRows/workloadObservations, bound, issues)
	}
	walk := costs["the walk of the touched trees (readScopeIssues, metrics.TreeLinksOf)"]
	whole := costs["the project's issues (readIssues, metrics.ProjectTreeLinks)"]
	if walk.calls == 0 && whole.calls == 0 {
		t.Errorf("UNKNOWN: the observations sent neither a recognized walk nor a whole-project issues read, so their rows could not be counted")
	}

	waiting := slices.Clone(fixture.Open[:min(200, len(fixture.Open))])
	moves := make([]workloadWrite, 5)
	for index := range moves {
		turned := append(slices.Clone(waiting[index+1:]), waiting[:index+1]...)
		moves[index] = workloadWrite{name: fmt.Sprintf("admission move %d", index+1), issue: legion.AdmissionKey,
			field: legion.FieldAdmission, value: legion.Admission{Waiting: turned}}
	}
	admission := runWorkload(t, pool, fixture.Project, "admission", moves)
	if walked := admission["the walk of the touched trees (readScopeIssues, metrics.TreeLinksOf)"]; walked.calls > 0 {
		t.Errorf("the moves of the admission block sent %d walks of the trees, %.1f ms, where every open row's tree is read cheaper whole",
			walked.calls, walked.ms)
	}
	if whole := admission["the project's issues (readIssues, metrics.ProjectTreeLinks)"]; whole.calls < int64(len(moves)) {
		t.Errorf("UNKNOWN: the %d moves sent %d statements factsReads takes for a whole read of the project's issues, want one for each, so the walk check cannot tell a whole read from an unrecognized one",
			len(moves), whole.calls)
	}
}

// workloadWrite is one observation a workload writes: the issue and field it observes, the value
// it encodes as JSON, and its name in the test's lines.
type workloadWrite struct {
	name, issue, field string
	value              any
}

// runWorkload resets pg_stat_statements, writes each of writes in its own transaction with the
// announcement the Legion intake sends (legion.NotifyRead), and waits for the facts to settle after
// each (settleFacts) and for the lease retry of the process that found the lease held after the
// last. It logs, under label, each class of factsReads and every statement of the database: calls,
// rows, shared blocks and execution time, in all and for each write, with the rows an hour at
// production's rate of observations; and answers each class's cost.
func runWorkload(t *testing.T, pool *store.Pool, project, label string, writes []workloadWrite) map[string]workloadCost {
	t.Helper()
	ctx := t.Context()
	if _, err := pool.Exec(ctx, `select pg_stat_statements_reset()`); err != nil {
		t.Fatalf("UNKNOWN: pg_stat_statements cannot reset on this server (preload it), so no statement's cost can be read: %v", err)
	}
	started := time.Now()
	for _, write := range writes {
		value, err := json.Marshal(write.value)
		if err != nil {
			t.Fatalf("encode %s: %v", write.name, err)
		}
		if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, `
				insert into legion_observations (project, issue_key, field, value, observed_at)
				values ($1, $2, $3, $4::jsonb, clock_timestamp())`, project, write.issue, write.field, string(value)); err != nil {
				return err
			}
			return legion.NotifyRead(ctx, tx, project)
		}); err != nil {
			t.Fatalf("write %s: %v", write.name, err)
		}
		settleFacts(t, pool, write.name)
	}
	took := time.Since(started)
	// The process that found the lease held passes a lease retry later (PassRetry and a tenth of it
	// at most), and that pass is part of what the workload costs.
	testwait.Span(t, PassRetry+2*time.Second, "the lease retry of the process that found the lease held, which no row announces")

	costs, total := workloadCosts(t, pool)
	count := float64(len(writes))
	line := func(name string, cost workloadCost) {
		t.Logf("%s | %s | calls=%d rows=%d buffers=%d exec_ms=%.1f | per write: calls=%.2f rows=%.1f buffers=%.0f exec_ms=%.2f | rows/h at %d writes/h=%.0f",
			label, name, cost.calls, cost.rows, cost.buffers, cost.ms, float64(cost.calls)/count, float64(cost.rows)/count,
			float64(cost.buffers)/count, cost.ms/count, workloadHourly, float64(cost.rows)/count*workloadHourly)
	}
	for _, read := range factsReads {
		line(read.name, costs[read.name])
	}
	line("every statement of the database", total)
	t.Logf("%s | %d writes in %s", label, len(writes), took.Round(time.Millisecond))
	return costs
}

// startWorkloadProcess runs the facts loop as one server process runs it (run): its own listener
// hub, which wakes the loop on the channels the server's loop wakes on, its own safe horizon and
// its own lease connection, under the stamped build every process of the release shares. The test's
// cleanup stops it.
func startWorkloadProcess(t *testing.T, pool *store.Pool, name string) {
	t.Helper()
	hub := &pglisten.Hub{Owner: "legionfacts workload " + name, Dial: storetest.Listener(t, pool)}
	deps := Deps{
		Pool: pool, Build: "3663d3d3d3d3d3d3d3d3d3d3d3d3d3d3d3d3d3d3", Horizon: events.NewHorizon(pool),
		Leases: storetest.Leases(t, pool), Events: hub.Wake(workloadEventsChannel),
		Observations: hub.Wake(legion.StateChannel), Deliveries: hub.Wake(delivery.ChangesChannel),
		Logger: slog.Default().With("process", name),
	}
	ctx, cancel := context.WithCancel(context.Background())
	hubDone, loopDone := make(chan struct{}), make(chan struct{})
	go func() { defer close(hubDone); hub.Run(ctx) }()
	go func() {
		defer close(loopDone)
		run(ctx, deps, schedule{page: feedPage, now: func() time.Time { return time.Now().UTC() }})
	}()
	t.Cleanup(func() {
		cancel()
		<-loopDone
		<-hubDone
	})
}

// settleFacts waits until the facts' cursors stand at the heads of their feeds, the observations
// read with none held and the change log read to its newest change (the change rows each page's
// write appends included), and then for one second more, which the processes' idle passes after
// a page take: what one observation of the workload costs is then all spent before the next.
func settleFacts(t *testing.T, pool *store.Pool, what string) {
	t.Helper()
	testwait.Until(t, "the facts' cursors at their feeds' heads after "+what, func() (struct{}, bool) {
		var settled bool
		if err := pool.QueryRow(context.Background(), `
			select coalesce((select position from issue_facts_cursor where name = $1), -1) = (select coalesce(max(id), 0) from legion_observations)
			   and coalesce((select position from issue_facts_cursor where name = $2), -1) <= (select coalesce(max(id), 0) from legion_observations)
			   and coalesce((select position from issue_facts_cursor where name = $3), -1) = coalesce((select max(seq) from delivery_changes), 0)`,
			observationsCursor, observationsAheadCursor, changesCursor).Scan(&settled); err != nil {
			t.Fatalf("read the facts' cursors: %v", err)
		}
		return struct{}{}, settled
	})
	testwait.Span(t, time.Second, "the passes either process owes after the page that reached the heads, which no row of the database announces")
}

// workloadCost is what pg_stat_statements counted of one class of statement: its calls, the rows
// they answered, the shared blocks they hit and read, and their execution time in milliseconds.
type workloadCost struct {
	calls, rows, buffers int64
	ms                   float64
}

// add is the cost of both.
func (c workloadCost) add(other workloadCost) workloadCost {
	return workloadCost{calls: c.calls + other.calls, rows: c.rows + other.rows, buffers: c.buffers + other.buffers, ms: c.ms + other.ms}
}

// workloadCosts is each class of factsReads' cost, and every statement's sum, over the database
// since pg_stat_statements was reset.
func workloadCosts(t *testing.T, pool *store.Pool) (map[string]workloadCost, workloadCost) {
	t.Helper()
	rows, err := pool.Query(t.Context(), `
		select regexp_replace(query, '\s+', ' ', 'g'), calls, rows, shared_blks_hit + shared_blks_read, total_exec_time
		from pg_stat_statements where dbid = (select oid from pg_database where datname = current_database())`)
	if err != nil {
		t.Fatalf("read pg_stat_statements: %v", err)
	}
	defer rows.Close()
	costs := map[string]workloadCost{}
	var total workloadCost
	read := 0
	for rows.Next() {
		var query string
		var cost workloadCost
		if err := rows.Scan(&query, &cost.calls, &cost.rows, &cost.buffers, &cost.ms); err != nil {
			t.Fatal(err)
		}
		read++
		total = total.add(cost)
		if at := slices.IndexFunc(factsReads, func(one factsRead) bool { return one.matches.MatchString(query) }); at >= 0 {
			costs[factsReads[at].name] = costs[factsReads[at].name].add(cost)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if read == 0 {
		t.Fatal("UNKNOWN: pg_stat_statements holds no statement of this database over the workload, so its cost cannot be read")
	}
	return costs, total
}
