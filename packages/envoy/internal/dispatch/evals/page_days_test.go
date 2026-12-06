package evals

import (
	"context"
	"maps"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/delivery/deliveryseed"
	"github.com/sjawhar/envoy/internal/dispatch/delivery/deliverytest"
	"github.com/sjawhar/envoy/internal/dispatch/delivery/measures"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// The cost of a page's delivery days: a page reads the deploy runs of its days a handful of times
// whatever their number, writes them in one transaction, and logs one change of each eval.

// pageNamingRounds is how many rounds of naming a page of delivery changes makes at most, each of
// which reads its days at once (refresh.readDeliveries): the three of applyDelivery's items, their
// links and the runs that shipped those, the days owed, and nameLeft's owedRounds.
const pageNamingRounds = 3 + 1 + owedRounds

// pageTrace is a tracer (storetest.TracedStore) that counts, on the pool it traces, the reads of
// deploy runs by their creation from a moment on (applyReads: the apply runs of a day, of a list of
// days' windows, and of the days before a day its deploys can ship), and the commits of the
// transactions that wrote day rows (dayCommits): that inserted, updated or deleted one.
type pageTrace struct {
	mu         sync.Mutex
	applyReads int
	dayCommits int
	writing    map[*pgx.Conn]bool
}

func (p *pageTrace) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	statement := strings.TrimSpace(data.SQL)
	p.mu.Lock()
	defer p.mu.Unlock()
	switch {
	case strings.Contains(statement, "delivery_runs r") && strings.Contains(statement, "coalesce(r.created_at, r.started_at) >="):
		p.applyReads++
	case strings.Contains(statement, "insert into eval_days (project_key"), strings.Contains(statement, "update eval_days "),
		strings.Contains(statement, "delete from eval_days "):
		p.writing[conn] = true
	case strings.EqualFold(statement, "commit"):
		if p.writing[conn] {
			p.dayCommits++
		}
		delete(p.writing, conn)
	case strings.EqualFold(statement, "rollback"), strings.HasPrefix(strings.ToLower(statement), "begin"):
		delete(p.writing, conn)
	}
	return ctx
}

func (p *pageTrace) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

// deliveryDaysOf is the UTC days report wrote delivery rows of, whatever the project, in order.
func deliveryDaysOf(report refreshed) []time.Time {
	days := map[time.Time]bool{}
	for day := range report.days {
		if day.family == walkDelivery {
			days[day.day] = true
		}
	}
	return slices.SortedFunc(maps.Keys(days), time.Time.Compare)
}

// oneApplyADay is, of each UTC day deliveries' deploy runs started on, the first of its runs that
// reached production, by run id.
func oneApplyADay(deliveries deliveryseed.Fixture) []int64 {
	starts := map[int64]time.Time{}
	for _, run := range deliveries.Runs {
		starts[run.RunID] = measures.Midnight(run.StartedAt)
	}
	byDay := map[time.Time]int64{}
	for _, apply := range deliveries.Applies {
		if day := starts[apply.RunID]; byDay[day] == 0 || apply.RunID < byDay[day] {
			byDay[day] = apply.RunID
		}
	}
	return slices.Sorted(maps.Values(byDay))
}

// TestAPageOfManyDaysReadsItsDeployRunsAHandfulOfTimesInOneCommit: over thirty days of the delivery
// history, once every day is walked, the production job of one deploy run of each day completes a
// minute later, and one pass writes the days the change names, at least twenty. The pass reads
// deploy runs by their creation at least once and at most twice for each round of naming
// (pageNamingRounds): once for the windows of the round's days, however many, and once for the days
// before them their deploys can ship; where it read every deploy run created from each day it named
// on, one read of each day. It commits the days' rows in one transaction, and so logs one eval_days
// change of each eval it moved.
func TestAPageOfManyDaysReadsItsDeployRunsAHandfulOfTimesInOneCommit(t *testing.T) {
	t.Parallel()
	r := newRefresherRig(t)
	deliveries := deliverytest.Seed(t, r.database.Pool, deliveryseed.Spec{Days: 30})
	r.settle(t)
	runs := oneApplyADay(deliveries)
	if len(runs) < 20 {
		t.Fatalf("the history holds a deploy that reached production on %d days, and the check needs at least twenty", len(runs))
	}
	trace := &pageTrace{writing: map[*pgx.Conn]bool{}}
	r.registry = New(storetest.TracedStore(t, r.database, trace), r.documents, r.registry.events, r.registry.attributor)
	seq := r.latestSeq(t)
	r.exec(t, "complete the production job of one deploy run of each day a minute later", `
		update delivery_run_jobs set completed_at = completed_at + interval '1 minute'
		where repo = $1 and run_id = any($2) and name = any($3) and completed_at is not null
	`, deliveries.DeployRepo, runs, deliveries.Settings.ProductionJobNames)
	report, _ := r.pass(t)
	days := deliveryDaysOf(report)
	if len(days) < 20 {
		t.Fatalf("the pass wrote the delivery rows of %d days, and the check needs at least twenty: %v", len(days), report.sorted())
	}
	if most := 2 * pageNamingRounds; trace.applyReads > most {
		t.Errorf("the pass read deploy runs by their creation %d times for the %d days it wrote, where %d rounds of naming read them at most %d times",
			trace.applyReads, len(days), pageNamingRounds, most)
	}
	if trace.applyReads == 0 {
		t.Errorf("the pass read deploy runs by their creation no time for the %d days it wrote, so the count of those reads judges nothing", len(days))
	}
	if trace.dayCommits != 1 {
		t.Errorf("the pass committed day rows in %d transactions, want the page's days in one", trace.dayCommits)
	}
	changes := r.evalDayChanges(t, seq)
	logged := map[string]int{}
	for _, change := range changes {
		logged[strings.Fields(change)[0]]++
	}
	for eval, count := range logged {
		if count > 1 {
			t.Errorf("the pass logged %d eval_days changes of %s, want one: %v", count, eval, changes)
		}
	}
	if len(logged) == 0 {
		t.Errorf("the pass logged no eval_days change, so the change moved no row and the check judges nothing")
	}
	t.Logf("%d deploy runs changed; the pass wrote %d delivery days (%d project days), read deploy runs by their creation %d times, "+
		"committed day rows in %d transactions, and logged %d eval_days changes of %d evals",
		len(runs), len(days), len(report.days), trace.applyReads, trace.dayCommits, len(changes), len(logged))
}

// statementTimes is a tracer (storetest.TracedStore) that sums, while on, the time of each
// statement on the pool it traces by the statement's first 90 characters, its whitespace folded.
type statementTimes struct {
	mu    sync.Mutex
	on    bool
	total map[string]time.Duration
	count map[string]int
}

type statementStartedAt struct{}

func (s *statementTimes) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	shape := strings.Join(strings.Fields(data.SQL), " ")
	if len(shape) > 90 {
		shape = shape[:90]
	}
	return context.WithValue(ctx, statementStartedAt{}, statementStart{shape: shape, at: time.Now()})
}

func (s *statementTimes) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryEndData) {
	started, ok := ctx.Value(statementStartedAt{}).(statementStart)
	if !ok {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.on {
		s.total[started.shape] += time.Since(started.at)
		s.count[started.shape]++
	}
}

type statementStart struct {
	shape string
	at    time.Time
}

// statements is how many statements s has counted while on.
func (s *statementTimes) statements() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	total := 0
	for _, count := range s.count {
		total += count
	}
	return total
}
