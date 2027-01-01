//go:build farm

package legionfacts

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"regexp"
	"slices"
	"sync/atomic"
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

const (
	workloadTrees         = 1532
	workloadIssues        = 9192
	workloadObservations  = 100
	workloadTouchedTrees  = 10
	workloadHourly        = 8865
	workloadEventsChannel = "dispatch_events"
	workloadLeaseRetry    = 100 * time.Millisecond
)

type factsRead struct {
	name    string
	tree    bool
	matches *regexp.Regexp
}

var factsReads = []factsRead{
	{"the project's issues (readIssues, metrics.ProjectTreeLinks)", true, regexp.MustCompile(`from issues where project_key = \$1`)},
	{"the daemon's report of the whole project (legion.ReadCurrent)", true, regexp.MustCompile(`from legion_current where project = \$1 and \(value`)},
	{"the walk of the touched trees (readScopeIssues, metrics.TreeLinksOf)", true, regexp.MustCompile(`^\s*with recursive climbed`)},
	{"the daemon's report of the held issues (legion.ReadCurrentOf)", true, regexp.MustCompile(`from legion_current where project = \$1 and issue_key = any`)},
	{"the scope's whole observations (the full-history statement)", false, regexp.MustCompile(`from legion_observations where project = \$1 and issue_key = any\(\$2\)`)},
	{"the projects' standing (legionProjects)", false, regexp.MustCompile(`from projects project left join issue_facts_computed`)},
}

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

	booted := time.Now()
	rig := workloadRig{pool: pool}
	for _, name := range []string{"process one", "process two"} {
		rig.processes = append(rig.processes, startWorkloadProcess(t, pool, name))
	}
	rig.settle(t, booted, "the boot passes")
	observations := make([]workloadWrite, workloadObservations)
	for index := range observations {
		issue := fixture.Open[((index%workloadTouchedTrees)*97)%len(fixture.Open)]
		phase := []string{legion.PhaseTesting, legion.PhaseReviewing}[(index/workloadTouchedTrees)%2]
		observations[index] = workloadWrite{name: fmt.Sprintf("observation %d of %s", index+1, issue), issue: issue, field: legion.FieldPhase, value: phase}
	}
	costs := rig.run(t, fixture.Project, "workload", observations)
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
	admission := rig.run(t, fixture.Project, "admission", moves)
	if walked := admission["the walk of the touched trees (readScopeIssues, metrics.TreeLinksOf)"]; walked.calls > 0 {
		t.Errorf("the moves of the admission block sent %d walks of the trees, %.1f ms, where every open row's tree is read cheaper whole",
			walked.calls, walked.ms)
	}
	if whole := admission["the project's issues (readIssues, metrics.ProjectTreeLinks)"]; whole.calls < int64(len(moves)) {
		t.Errorf("UNKNOWN: the %d moves sent %d statements factsReads takes for a whole read of the project's issues, want one for each, so the walk check cannot tell a whole read from an unrecognized one",
			len(moves), whole.calls)
	}
}

type workloadWrite struct {
	name, issue, field string
	value              any
}

type workloadRig struct {
	pool      *store.Pool
	processes []*finishedPasses
}

func (r workloadRig) run(t *testing.T, project, label string, writes []workloadWrite) map[string]workloadCost {
	t.Helper()
	ctx, pool := t.Context(), r.pool
	if _, err := pool.Exec(ctx, `select pg_stat_statements_reset()`); err != nil {
		t.Fatalf("UNKNOWN: pg_stat_statements cannot reset on this server (preload it), so no statement's cost can be read: %v", err)
	}
	started := time.Now()
	for _, write := range writes {
		value, err := json.Marshal(write.value)
		if err != nil {
			t.Fatalf("encode %s: %v", write.name, err)
		}
		began := time.Now()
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
		r.settle(t, began, write.name)
	}
	took := time.Since(started)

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

type finishedPasses struct {
	slog.Handler
	name   string
	newest atomic.Pointer[time.Time]
}

func (p *finishedPasses) Handle(ctx context.Context, record slog.Record) error {
	if record.Message == passEndLine {
		if line := lineAttrs(record); !line["failed"].Bool() {
			started := line["started"].Time()
			p.newest.Store(&started)
		}
	}
	return p.Handler.Handle(ctx, record)
}

func (p *finishedPasses) since(at time.Time) bool {
	newest := p.newest.Load()
	return newest != nil && newest.After(at)
}

func startWorkloadProcess(t *testing.T, pool *store.Pool, name string) *finishedPasses {
	t.Helper()
	passes := &finishedPasses{Handler: slog.Default().With("process", name).Handler(), name: name}
	ctx, cancel := context.WithCancel(context.Background())
	hub := &pglisten.Hub{Owner: "legionfacts workload " + name, Dial: pool.Listener}
	deps := Deps{
		Pool: pool, Build: "3663d3d3d3d3d3d3d3d3d3d3d3d3d3d3d3d3d3d3", Horizon: events.NewHorizon(pool),
		Leases: storetest.Leases(t, pool), Events: hub.Wake(workloadEventsChannel),
		Observations: hub.Wake(legion.StateChannel), Deliveries: hub.Wake(delivery.ChangesChannel),
		Changes:    delivery.NewChangeMover(ctx, pool),
		LeaseRetry: workloadLeaseRetry,
		Logger:     slog.New(passes),
	}
	eventWakes, err := pool.EventWakes()
	if err != nil {
		t.Fatalf("open the event wakes' pool of process %s: %v", name, err)
	}
	waker := events.NewLogWaker(eventWakes)
	waker.Readers = func() { hub.Signal(workloadEventsChannel) }
	hub.SignalOnly(workloadEventsChannel)
	wakerDone, hubDone, loopDone := make(chan struct{}), make(chan struct{}), make(chan struct{})
	go func() { defer close(wakerDone); waker.Run(ctx) }()
	go func() { defer close(hubDone); hub.Run(ctx) }()
	go func() {
		defer close(loopDone)
		run(ctx, deps, schedule{page: feedPage, now: func() time.Time { return time.Now().UTC() }})
	}()
	t.Cleanup(func() {
		cancel()
		<-loopDone
		<-hubDone
		<-wakerDone
	})
	return passes
}

func (r workloadRig) settle(t *testing.T, began time.Time, what string) {
	t.Helper()
	testwait.Until(t, "the facts' cursors at their feeds' heads and a finished pass of each process after "+what, func() (string, bool) {
		var settled bool
		if err := r.pool.QueryRow(context.Background(), `
			select coalesce((select position from issue_facts_cursor where name = $1), -1) = (select coalesce(max(id), 0) from legion_observations)
			   and coalesce((select position from issue_facts_cursor where name = $2), -1) <= (select coalesce(max(id), 0) from legion_observations)
			   and coalesce((select position from issue_facts_cursor where name = $3), -1) = coalesce((select max(seq) from delivery_changes), 0)`,
			observationsCursor, observationsAheadCursor, changesCursor).Scan(&settled); err != nil {
			t.Fatalf("read the facts' cursors: %v", err)
		}
		pending, err := readChangesPending(context.Background(), r.pool)
		if err != nil {
			t.Fatal(err)
		}
		waited := slices.DeleteFunc(slices.Clone(r.processes), func(p *finishedPasses) bool { return p.since(began) })
		names := make([]string, len(waited))
		for index, process := range waited {
			names[index] = process.name
		}
		return fmt.Sprintf("cursors at the heads: %t, changes to move: %t, no finished pass yet of %q", settled, pending, names),
			settled && !pending && len(waited) == 0
	})
}

type workloadCost struct {
	calls, rows, buffers int64
	ms                   float64
}

func (c workloadCost) add(other workloadCost) workloadCost {
	return workloadCost{calls: c.calls + other.calls, rows: c.rows + other.rows, buffers: c.buffers + other.buffers, ms: c.ms + other.ms}
}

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
