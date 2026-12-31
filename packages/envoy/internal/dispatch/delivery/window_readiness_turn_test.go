package delivery

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"math/rand/v2"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/ratelimit"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

type readinessSetIssue struct {
	r      *WindowReconcile
	issue  string
	number int
}

func (i readinessSetIssue) exec(t *testing.T, statement string, args ...any) {
	t.Helper()
	if _, err := i.r.pool.Exec(t.Context(), statement, args...); err != nil {
		t.Fatalf("%s: %v", i.issue, err)
	}
}

func (i readinessSetIssue) place(fields map[string]any) map[string]any {
	placement := map[string]any{"workspace": "pod", "repository": "Acme/Widgets", "revision": fmt.Sprintf("head-%d", i.number)}
	for name, value := range fields {
		placement[name] = value
	}
	return placement
}

func (i readinessSetIssue) onPull() map[string]any {
	return i.place(map[string]any{"pull_request": i.number})
}

func (i readinessSetIssue) launch(t *testing.T, key, role string, placement map[string]any) {
	t.Helper()
	task := key[strings.LastIndex(key, "/")+1:]
	definition, err := json.Marshal(map[string]any{"id": task, "role": role})
	if err != nil {
		t.Fatal(err)
	}
	i.exec(t, `
		with slot as (
			insert into workflow_task_slots (issue_key, task_key, task_id, attempt) values ($1, $2, $3, gen_random_uuid())
			on conflict (issue_key, task_key) do update set attempt = excluded.attempt
			returning issue_key, task_key, task_id, attempt
		), attempt as (
			insert into workflow_task_attempts (issue_key, id, task_key, task_id, team_run, team_project, plan_id, plan_version, task)
			select issue_key, attempt, task_key, task_id, gen_random_uuid(), 'LINK', gen_random_uuid(), 1, $4::jsonb from slot
			returning issue_key, id
		)
		insert into workflow_run_launches (issue_key, run_id, launch, task, kind, place, start_no, session, binding_id, placement)
		select issue_key, id, 1, $3, 'task', 0, 1, $1 || $2, gen_random_uuid(), $5::jsonb from attempt`,
		i.issue, key, task, string(definition), placement)
}

func (i readinessSetIssue) report(t *testing.T, key, verdict, decision string, pull map[string]any) {
	t.Helper()
	i.exec(t, `insert into workflow_run_reports (issue_key, run_id, launch, summary, verdict, commit_id, failed_tasks, task_decision, result_pull_request)
		select issue_key, attempt, 1, 'done', $3, 'head-' || $4::integer, '{}', $5, $6::jsonb
		from workflow_task_slots where issue_key = $1 and task_key = $2`, i.issue, key, verdict, i.number, decision, pull)
}

func (i readinessSetIssue) reviewed(t *testing.T, verdict, decision string) {
	t.Helper()
	i.launch(t, "default/check", "reviewer", i.onPull())
	i.report(t, "default/check", verdict, decision, nil)
}

func (i readinessSetIssue) slot(t *testing.T, key string) {
	t.Helper()
	i.exec(t, `insert into workflow_task_slots (issue_key, task_key, task_id) values ($1, $2, $2)`, i.issue, key)
}

func (i readinessSetIssue) drop(t *testing.T, key string) {
	t.Helper()
	i.exec(t, `update workflow_task_slots set cancelled = true where issue_key = $1 and task_key = $2`, i.issue, key)
}

func (i readinessSetIssue) plan(t *testing.T, tasks ...workflowstore.PlanTask) {
	t.Helper()
	ctx := t.Context()
	tx, err := i.r.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	generation, source := int64(1), workflowstore.PlanSourceDefault
	plan, _, err := workflowstore.PutPlan(ctx, tx, workflowstore.PlanWrite{ID: fmt.Sprintf("f515dcaf-6e70-4b49-91f8-%012d", i.number),
		Issue: i.issue, Generation: &generation, Source: &source, Tasks: tasks}, model.Actor{Kind: "system", ID: "test"}, windowTestStart)
	if err != nil {
		t.Fatal(err)
	}
	if err := workflowstore.SyncTaskPlan(ctx, tx, i.issue, nil, &plan, nil); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
}

func (i readinessSetIssue) planNext(t *testing.T) {
	t.Helper()
	i.plan(t, workflowstore.PlanTask{ID: "check", Role: "reviewer"},
		workflowstore.PlanTask{ID: "next", Role: "implementer", Needs: &[]string{"check"}})
	i.exec(t, `update workflow_task_slots set cancelled = true where issue_key = $1 and task_key like 'generated/%'`, i.issue)
}

// TestTheReadinessSweepFollowsEachWayToNameAPullRequest gives each pull request an issue of its own.
func TestTheReadinessSweepFollowsEachWayToNameAPullRequest(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	const merger, retro = "generated/merger/default/work", "generated/retro/default/work"
	ways := []struct {
		way  string
		read bool
		seed func(t *testing.T, i readinessSetIssue)
	}{
		{"a review that runs on it", true, func(t *testing.T, i readinessSetIssue) {
			i.launch(t, "default/check", "reviewer", i.onPull())
		}},
		{"a review that runs on work that reported it", true, func(t *testing.T, i readinessSetIssue) {
			i.launch(t, "default/work", "implementer", i.place(nil))
			i.report(t, "default/work", "", "pass", map[string]any{"repository": "acme/widgets", "number": i.number})
			i.launch(t, "default/check", "reviewer", i.place(nil))
			i.exec(t, `insert into workflow_task_attempt_inputs (issue_key, attempt, input_attempt, attests)
				select c.issue_key, c.attempt, w.attempt, true from workflow_task_slots c join workflow_task_slots w using (issue_key)
				where c.issue_key = $1 and c.task_key = 'default/check' and w.task_key = 'default/work'`, i.issue)
		}},
		{"a review that runs on its repository's former name", true, func(t *testing.T, i readinessSetIssue) {
			seedReadHead(t, ctx, i.r.pool, "acme/widgets-legacy", i.number, "open", i.issue)
			i.exec(t, `update pull_request_heads set pull_repository_id = 300, pull_request_id = 900 + number where number = $1`, i.number)
			i.launch(t, "default/check", "reviewer", i.place(map[string]any{"repository": "Acme/Widgets-Legacy", "pull_request": i.number}))
		}},
		{"a staging that lands", true, func(t *testing.T, i readinessSetIssue) { stageReadinessMember(t, i.r, i.number) }},
		{"a passed review, for a merger that has not started", true, func(t *testing.T, i readinessSetIssue) {
			i.reviewed(t, "pass", "pass")
			i.slot(t, merger)
		}},
		{"a passed review, for a merger that is launched again", true, func(t *testing.T, i readinessSetIssue) {
			i.reviewed(t, "pass", "pass")
			i.launch(t, merger, "merger", i.onPull())
			i.exec(t, `update workflow_run_launches set retired = true where session = $1`, i.issue+merger)
		}},
		{"a merger that started", true, func(t *testing.T, i readinessSetIssue) {
			i.launch(t, merger, "merger", i.onPull())
		}},
		{"a passed review, for a retro", true, func(t *testing.T, i readinessSetIssue) {
			i.reviewed(t, "pass", "pass")
			i.slot(t, retro)
		}},
		{"a passed review, for the next task", true, func(t *testing.T, i readinessSetIssue) {
			i.planNext(t)
			i.reviewed(t, "pass", "pass")
		}},
		{"a passed review that waits for its checks", true, func(t *testing.T, i readinessSetIssue) {
			i.planNext(t)
			i.reviewed(t, "pass", "waiting")
		}},
		{"a passed review whose team released it, for a started task", true, func(t *testing.T, i readinessSetIssue) {
			i.planNext(t)
			i.reviewed(t, "pass", "pass")
			i.exec(t, `update workflow_task_slots set result_attempt = attempt, attempt = null where issue_key = $1 and task_key = 'default/check'`, i.issue)
			i.launch(t, "default/next", "implementer", i.place(nil))
		}},
		{"a passed review, for a task of another issue", true, func(t *testing.T, i readinessSetIssue) {
			i.reviewed(t, "pass", "pass")
			other := readinessSetIssue{i.r, "LINK-1", 1}
			other.plan(t, workflowstore.PlanTask{ID: "next", Role: "implementer",
				QualifiedNeeds: []workflowstore.TaskNeed{{Reference: i.issue + "/check", Issue: i.issue, TaskKey: "default/check"}}})
		}},
		{"only the work that made it", false, func(t *testing.T, i readinessSetIssue) {
			i.launch(t, "default/work", "implementer", i.onPull())
			i.report(t, "default/work", "", "pass", map[string]any{"repository": "acme/widgets", "number": i.number})
			i.exec(t, `insert into workflow_task_pull_requests (repo, number, issue_key, task_key) values ('acme/widgets', $2, $1, 'default/work')`, i.issue, i.number)
		}},
		{"a failed review", false, func(t *testing.T, i readinessSetIssue) {
			i.planNext(t)
			i.reviewed(t, "fail", "fail")
		}},
		{"a passed review whose next task reported", false, func(t *testing.T, i readinessSetIssue) {
			i.planNext(t)
			i.reviewed(t, "pass", "pass")
			i.launch(t, "default/next", "implementer", i.place(nil))
			i.report(t, "default/next", "", "pass", nil)
		}},
		{"a passed review whose next task the plan dropped", false, func(t *testing.T, i readinessSetIssue) {
			i.planNext(t)
			i.reviewed(t, "pass", "pass")
			i.drop(t, "default/next")
		}},
		{"a review that ended without a report", false, func(t *testing.T, i readinessSetIssue) {
			i.launch(t, "default/check", "reviewer", i.onPull())
			i.exec(t, `update workflow_run_launches set retired = true where issue_key = $1`, i.issue)
		}},
		{"a review that the plan dropped", false, func(t *testing.T, i readinessSetIssue) {
			i.launch(t, "default/check", "reviewer", i.onPull())
			i.drop(t, "default/check")
		}},
		{"a review of a closed issue", false, func(t *testing.T, i readinessSetIssue) {
			i.launch(t, "default/check", "reviewer", i.onPull())
			i.exec(t, `update issues set status = 'done', closed_at = now() where key = $1`, i.issue)
		}},
		{"nothing", false, func(*testing.T, readinessSetIssue) {}},
	}
	const first = 10
	r, fake := newReadinessTestReconcile(t)
	fake.readinessBranchRules, fake.pulls = []any{}, nil
	seedLinkIssues(t, ctx, r.pool, first+len(ways))
	if err := ConfigureTaskReadinessRepositories(ctx, r.pool, []string{readinessReadsRepo}); err != nil {
		t.Fatal(err)
	}
	for n := range ways {
		seedWindowHead(t, ctx, r.pool, readinessReadsRepo, first+n, "main")
		fake.pulls = append(fake.pulls, namedReadinessPull(first+n, "base"))
	}
	if err := r.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	for n, way := range ways {
		way.seed(t, readinessSetIssue{r, fmt.Sprintf("LINK-%d", first+n), first + n})
		fake.takeReadsOf(first + n)
	}
	if err := r.sweepGitHubReadiness(ctx); err != nil {
		t.Fatal(err)
	}
	for n, way := range ways {
		if got := fake.takeReadsOf(first+n) != 0; got != way.read {
			t.Errorf("named by %s: read=%t, want %t", way.way, got, way.read)
		}
	}
}

type sweepClock struct {
	*clocktest.Fake
	waited      func(bySweep bool)
	moved       func()
	setDatabase func(after time.Duration)

	resume    chan struct{}
	waits     chan time.Time
	repairing bool
	repairAt  time.Time
}

func (c *sweepClock) Sleep(ctx context.Context, d time.Duration) error {
	if deadline, ok := ctx.Deadline(); ok {
		d = min(d, deadline.Sub(c.Now()))
	}
	if d > 0 {
		c.pass(d)
	}
	return ctx.Err()
}

func (c *sweepClock) pass(d time.Duration) {
	until := c.Now().Add(d)
	if c.waited != nil {
		c.waited(!c.repairing)
	}
	if c.repairing {
		c.waits <- until
		<-c.resume
		return
	}
	for {
		next := until
		if c.resume != nil && c.repairAt.Before(until) {
			next = c.repairAt
		}
		c.Advance(max(0, next.Sub(c.Now())))
		if c.moved != nil {
			c.moved()
		}
		if next.Equal(until) {
			return
		}
		c.repairing = true
		c.resume <- struct{}{}
		c.repairAt = <-c.waits
		c.repairing = false
	}
}

func (c *sweepClock) repairBeside(t *testing.T, r *WindowReconcile) {
	t.Helper()
	c.resume, c.waits, c.repairAt = make(chan struct{}), make(chan time.Time), c.Now()
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		<-c.resume
		for edge := c.Now(); t.Context().Err() == nil; {
			began, query := c.Now(), windowReadinessWokenDue
			if !began.Before(edge) {
				query, edge = windowReadinessDue, began.Truncate(windowReadinessRepairInterval).Add(windowReadinessRepairInterval)
			}
			if err := r.repairGitHubReadiness(context.WithoutCancel(t.Context()), query); err != nil && !readinessOnlyIncomplete(err) {
				t.Errorf("the repair beside the sweep: %v", err)
			}
			if err := c.Sleep(t.Context(), windowWakeGap-c.Now().Sub(began)); err != nil {
				return
			}
		}
	}()
	t.Cleanup(func() {
		c.repairing = true
		for {
			select {
			case c.resume <- struct{}{}:
			case <-c.waits:
			case <-ended:
				return
			}
		}
	})
}

func (c *sweepClock) giveDatabase(t *testing.T, r *WindowReconcile) {
	t.Helper()
	var schema string
	var start time.Time
	if err := r.pool.QueryRow(t.Context(), `select current_schema(), clock_timestamp()`).Scan(&schema, &start); err != nil {
		t.Fatal(err)
	}
	began, last := c.Now(), time.Time{}
	c.setDatabase = func(after time.Duration) {
		at := start.Add(c.Now().Sub(began) + after)
		if !at.After(last) {
			return
		}
		last = at
		if _, err := r.pool.Exec(context.WithoutCancel(t.Context()), fmt.Sprintf(`create or replace function %s.clock_timestamp() returns timestamptz language sql stable
			as $$ select '%s'::timestamptz $$`, pgx.Identifier{schema}.Sanitize(), at.UTC().Format(time.RFC3339Nano))); err != nil {
			t.Error(err)
		}
	}
	c.setDatabase(0)
	r.pool = storetest.Reopened(t, &store.Store{Pool: r.pool}, func(config *pgxpool.Config) {
		config.ConnConfig.RuntimeParams["search_path"] = schema + ",pg_catalog"
	}).Pool
}

type sweepEvent struct {
	at     time.Duration
	number int
}

type sweepLoad struct {
	pulls, pages, others time.Duration
	spread               float64
	events               []sweepEvent
	lasts                time.Duration
	incomplete           int
	fivePages            bool
	small                bool
}

func partOfTheSweepsLoad(t *testing.T) int {
	t.Helper()
	value := os.Getenv("DISPATCH_READINESS_LOAD_PART")
	if value == "" {
		return 4
	}
	part, err := strconv.Atoi(value)
	if err != nil || part < 1 {
		t.Fatalf("DISPATCH_READINESS_LOAD_PART=%q is not a divisor of the load", value)
	}
	return part
}

func readinessEventsTimesTen(t *testing.T, share float64) []sweepEvent {
	t.Helper()
	file, startsWithin := os.Getenv("DISPATCH_READINESS_EVENTS"), 5*time.Minute
	if file == "" {
		file, startsWithin = "testdata/window-readiness-events.txt", time.Hour
	}
	recorded, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	const lasts, copies = 3 * time.Hour, 10
	shifts, places, part := rand.New(rand.NewPCG(12, 30)), map[int]int{}, partOfTheSweepsLoad(t)
	var events []sweepEvent
	for copied := range copies {
		shift := time.Duration(shifts.IntN(int(startsWithin/time.Second))) * time.Second
		for _, event := range strings.Fields(string(recorded)) {
			var second, pull int
			if _, err := fmt.Sscanf(event, "%d:%d", &second, &pull); err != nil {
				t.Fatalf("event %q: %v", event, err)
			}
			pull = pull*copies + copied
			if float64(pull*7919%1000) >= share*1000 {
				continue
			}
			place, known := places[pull]
			if !known {
				place = len(places)
				places[pull] = place
			}
			if place%part == 0 {
				events = append(events, sweepEvent{(time.Duration(second)*time.Second + shift) % lasts / time.Duration(part), place/part + 1})
			}
		}
	}
	slices.SortStableFunc(events, func(a, b sweepEvent) int { return cmp.Compare(a.at, b.at) })
	return events
}

func measuredSweepLoad(t *testing.T, share float64) sweepLoad {
	t.Helper()
	lasts := 3 * time.Hour
	if partOfTheSweepsLoad(t) != 1 {
		lasts = 2 * time.Hour
	}
	return sweepLoad{pulls: 4 * time.Second, pages: 4 * time.Second, others: 4 * time.Second, spread: 0.4,
		events: readinessEventsTimesTen(t, share), lasts: lasts}
}

// TestASweepTakesEachPullRequestInTurn sweeps the pull requests of the largest load, each asked before
// at a time of its own. A turn is the longest time between two answers about one pull request. No event
// says that the review request of the last one is gone. As many pull requests as one query asks about
// never get a complete answer.
//
// It has the events of three measured hours times ten: each copy has pull requests of its own and starts
// at another second. The repair reads beside the sweep as its loop does under load, after each wake and at
// each minute's edge. Only one of the two runs at a time: the clock goes on while it waits, for GitHub or
// for its pace, and stops where the other one is due. GitHub's time varies around four seconds. With one
// fixed time their pauses would be exact multiples, and both would ask at the same moment for ever.
//
// It takes a quarter of the load: every fourth pull request with its events, a quarter of the time between
// the events and of the run, and at most a quarter of the two hours for a turn (ARCHITECTURE.md). So as many
// events come in an hour as with the whole load, and all that the product fixes stays: the queries of a
// sweep, their pace, the minute. An event may wait five minutes at each size. DISPATCH_READINESS_LOAD_PART=1 gives the
// whole load, which alone proves the two hours. Two other days had fuller hours and judge the whole load, with
// DISPATCH_READINESS_EVENTS=testdata/window-readiness-events-31-december.txt and the file of 29 December beside
// it. The copies of such a file start within five minutes, since starts spread over an hour would make its
// fullest hour flatter.
func TestASweepTakesEachPullRequestInTurn(t *testing.T) {
	t.Parallel()
	load := measuredSweepLoad(t, 1)
	load.incomplete = windowReadinessCheckBatch
	sweepUntilEachHadItsTurn(t, load)
}

// TestASweepWithoutEventsTakesEachPullRequestInTurn has the slowest answer that was measured. No order
// can answer the measured events with it.
func TestASweepWithoutEventsTakesEachPullRequestInTurn(t *testing.T) {
	t.Parallel()
	sweepUntilEachHadItsTurn(t, sweepLoad{pulls: 6700 * time.Millisecond, pages: 2 * time.Second, others: time.Second, lasts: 2 * time.Hour})
}

// TestASweepWithFivePagesOfChecksTakesEachPullRequestInTurn has pull requests with five pages of check
// runs in each sweep. They are among those without an event, since the installation with so many events
// has none. Here only the events of pull requests that can wait for a read are counted, 3500 in the
// fullest hour.
func TestASweepWithFivePagesOfChecksTakesEachPullRequestInTurn(t *testing.T) {
	t.Parallel()
	load := measuredSweepLoad(t, 0.64)
	load.fivePages = true
	sweepUntilEachHadItsTurn(t, load)
}

// TestASweepBesideASmallRepositoryTakesEachPullRequestInTurn has an event in a second repository every
// seven minutes.
func TestASweepBesideASmallRepositoryTakesEachPullRequestInTurn(t *testing.T) {
	t.Parallel()
	load := measuredSweepLoad(t, 1)
	load.small, load.lasts = true, 2*time.Hour
	before := time.Hour / time.Duration(partOfTheSweepsLoad(t))
	load.events = slices.DeleteFunc(load.events, func(event sweepEvent) bool { return event.at < before })
	for i := range load.events {
		load.events[i].at -= before
	}
	sweepUntilEachHadItsTurn(t, load)
}

func (g *windowTestGitHub) pagesOfChecks(number, pages int) map[string]any {
	head := fmt.Sprintf("head-%d", number)
	page := func(place int) map[string]any {
		return map[string]any{"commit": map[string]any{"oid": head}, "contexts": map[string]any{"totalCount": pages,
			"pageInfo": map[string]any{"hasNextPage": place < pages, "endCursor": fmt.Sprint(place)},
			"nodes": []any{map[string]any{"id": fmt.Sprintf("%d:%d", number, place), "__typename": "CheckRun", "databaseId": number*1000 + place,
				"name": fmt.Sprintf("check-%d", place), "status": "COMPLETED", "conclusion": "SUCCESS"}}}}
	}
	for place := 2; place <= pages; place++ {
		g.readinessPages[fmt.Sprintf("%s:%d", head, place-1)] = page(place)
	}
	return page(1)
}

func fullest(times []time.Duration, within time.Duration) (most int, from time.Duration) {
	for first, last := 0, 0; last < len(times); last++ {
		for times[last]-times[first] >= within {
			first++
		}
		if last-first+1 > most {
			most, from = last-first+1, times[first]
		}
	}
	return most, from
}

func sweepUntilEachHadItsTurn(t *testing.T, load sweepLoad) {
	t.Helper()
	part := partOfTheSweepsLoad(t)
	turnWithin, eventWithin := 2*time.Hour/time.Duration(part), 5*time.Minute
	load.lasts /= time.Duration(part)
	const small, inSmall = "acme/gadgets", 17071
	ctx := t.Context()
	clock := &sweepClock{Fake: clocktest.New(windowTestStart)}
	repos := []string{readinessReadsRepo}
	if load.small {
		repos = append(repos, small)
	}
	r, fake := newReadinessTestReconcileWithClock(t, clock, repos...)
	clock.giveDatabase(t, r)
	hot := 0
	for _, event := range load.events {
		hot = max(hot, event.number)
	}
	waiting := max(5190/part, hot+1)
	open := waiting + 100
	if len(load.events) == 0 {
		open = 17070 / part
	}
	var incomplete []int
	for _, event := range load.events {
		if len(incomplete) < load.incomplete && !slices.Contains(incomplete, event.number) {
			incomplete = append(incomplete, event.number)
		}
	}
	seedOpenHeads(t, ctx, r.pool, open)
	fake.readinessBranchRules, fake.readinessRuleTime = []any{}, func(string) {}
	fake.pulls, fake.readinessPages = make([]map[string]any, 0, open), map[string]map[string]any{}
	var long []int
	for n := 1; n <= open; n++ {
		pull := namedReadinessPull(n, "base")
		if n > hot && n < waiting && n%40 == 0 {
			pages := 2
			if load.fivePages {
				pages = windowReadinessCheckPages
			}
			pull["statusCheckRollup"] = fake.pagesOfChecks(n, pages)
			long = append(long, n)
		}
		if slices.Contains(incomplete, n) {
			pull["mergeable"], pull["potentialMergeCommit"] = "UNKNOWN", nil
		}
		fake.pulls = append(fake.pulls, pull)
		fake.direct[n] = pull
	}
	if _, err := r.pool.Exec(ctx, `
		insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
		values ($1, 'main', 'base', '{}', now())`, readinessReadsRepo); err != nil {
		t.Fatal(err)
	}
	seedReviewedReadinessPulls(t, r, reviewedReadinessPull{waiting, "main"})
	if _, err := r.pool.Exec(ctx, `insert into issues (key, project_key, number, title, status, created_by, rank)
		values ('LINK-2', 'LINK', 2, 'the other reviews', 'todo', '{"kind":"system","id":"test"}', 'b')`); err != nil {
		t.Fatal(err)
	}
	reviewed := make([]int, 0, waiting-1)
	for n := 1; n < waiting; n++ {
		reviewed = append(reviewed, n)
	}
	startReadinessReviewsOf(t, r, "LINK-2", reviewed...)
	if _, err := r.pool.Exec(ctx, `alter table pull_request_window_facts disable trigger user`); err != nil {
		t.Fatal(err)
	}
	if _, err := r.pool.Exec(ctx, `
		with slot as (insert into workflow_task_slots (issue_key, task_key, task_id) values ('LINK-2', 'default/work', 'work')),
		bound as (insert into workflow_task_pull_requests (repo, number, issue_key, task_key)
			select $1, n, 'LINK-2', 'default/work' from generate_series($2::integer + 1, $3::integer) n)
		insert into pull_request_window_facts (repo, number, head_sha, github_readiness, github_readiness_fence)
		select $1, n, 'head-' || n, jsonb_build_object('head', 'head-' || n, 'base_ref', 'main', 'base', 'base',
				'conflict', case when n = any($4::integer[]) then 'UNKNOWN' else 'MERGEABLE' end,
				'review', 'NONE', 'conflict_read_at', at, 'read_at', at, 'open_review_requests', 1),
			jsonb_build_object('asked', jsonb_build_object('at', at, 'report', 0))
		from (select n, clock_timestamp() - interval '1 second' * (1 + (n * 7919) % $2::integer) as at from generate_series(1, $2::integer) n) asked
		on conflict (repo, number) do update set github_readiness = excluded.github_readiness, github_readiness_fence = excluded.github_readiness_fence`,
		readinessReadsRepo, waiting, open, append([]int{}, incomplete...)); err != nil {
		t.Fatal(err)
	}
	if load.small {
		r.WithGitHubReadiness(repos)
		fake.readinessRepos[small], fake.direct[inSmall] = true, namedReadinessPull(inSmall, "base")
		seedWindowHead(t, ctx, r.pool, small, inSmall, "main")
		if err := ConfigureTaskReadinessRepositories(ctx, r.pool, repos); err != nil {
			t.Fatal(err)
		}
		if _, err := r.pool.Exec(ctx, `insert into issues (key, project_key, number, title, status, created_by, rank)
			values ('LINK-3', 'LINK', 3, 'the review in the small repository', 'todo', '{"kind":"system","id":"test"}', 'c')`); err != nil {
			t.Fatal(err)
		}
		review := readinessSetIssue{r, "LINK-3", inSmall}
		review.launch(t, "default/check", "reviewer", review.place(map[string]any{"repository": small, "pull_request": inSmall}))
	}
	start, vary := clock.Now(), rand.New(rand.NewPCG(5190, 5440))
	queries, sent, sweeps, events := 0, 0, 0, 0
	askedAt, owedToSweep, unread := map[bool]time.Time{}, map[int]bool{}, map[int][]time.Time{}
	batches, inBatches := 0, time.Duration(0)
	queriesOf := map[bool][]time.Duration{}
	fake.readinessQueryTime = func(_, query string) {
		pulls, took := strings.Contains(query, "pullRequest(number:$n0)"), load.others
		switch {
		case pulls:
			took = load.pulls
		case strings.HasPrefix(query, "query readinessPages("):
			took = load.pages
		}
		took = time.Duration(float64(took) * (1 + load.spread*(2*vary.Float64()-1)))
		if pulls {
			batches, inBatches = batches+1, inBatches+took
		}
		began, bySweep := clock.Now(), !clock.repairing
		queriesOf[bySweep] = append(queriesOf[bySweep], began.Sub(start))
		owed := map[int]bool{}
		if bySweep {
			queries++
			for number, at := range unread {
				owed[number] = len(at) != 0
			}
		}
		clock.pass(took)
		askedAt[bySweep] = began
		if bySweep {
			owedToSweep = owed
		}
	}
	answered, had, askedInSweep := map[int]time.Time{}, map[int]bool{}, map[int]bool{}
	var turn time.Duration
	longest := map[bool]time.Duration{}
	answer := func(number int, at time.Time) {
		before, again := answered[number]
		if !again {
			before = start
		}
		turn, answered[number] = max(turn, at.Sub(before)), at
	}
	clock.waited = func(bySweep bool) {
		fake.mu.Lock()
		numbers := slices.Sorted(maps.Keys(fake.initialReads))
		clear(fake.initialReads)
		fake.mu.Unlock()
		again, now := 0, clock.Now()
		for _, number := range numbers {
			if number > waiting && number != inSmall {
				t.Errorf("sweep %d read #%d, that no review and no staging waits for", sweeps+1, number)
			}
			owed := unread[number]
			if bySweep && askedInSweep[number] && !owedToSweep[number] {
				t.Errorf("sweep %d asked #%d again without a new event", sweeps+1, number)
			}
			if len(owed) != 0 && !owed[0].After(askedAt[bySweep]) {
				longest[number == inSmall] = max(longest[number == inSmall], now.Sub(owed[0]))
				unread[number] = slices.DeleteFunc(owed, func(at time.Time) bool { return !at.After(askedAt[bySweep]) })
			}
			if had[number] {
				again++
			}
			had[number] = true
			if number <= waiting && !slices.Contains(long, number) {
				answer(number, now)
			}
			askedInSweep[number] = askedInSweep[number] || bySweep
		}
		if len(load.events) == 0 && again != 0 && len(had) < waiting {
			t.Errorf("sweep %d read %d pull requests again before each other one had its turn", sweeps+1, again)
		}
	}
	var owing sync.WaitGroup
	owe := func(repo string, number int, at time.Time) {
		unread[number] = append(unread[number], at)
		owing.Go(func() {
			if err := OweGitHubReadiness(ctx, r.pool, repo, number, fmt.Sprintf("head-%d", number)); err != nil {
				t.Errorf("an event of %s#%d: %v", repo, number, err)
			}
		})
	}
	smallAt := start
	clock.moved = func() {
		clock.setDatabase(0)
		if len(load.events) == 0 {
			return
		}
		for ; events < len(load.events) && !start.Add(load.events[events].at).After(clock.Now()); events++ {
			owe(readinessReadsRepo, load.events[events].number, start.Add(load.events[events].at))
		}
		for ; load.small && !smallAt.After(clock.Now()); smallAt = smallAt.Add(7 * time.Minute) {
			owe(small, inSmall, smallAt)
		}
		owing.Wait()
		clock.setDatabase(time.Millisecond)
	}
	if len(load.events) != 0 {
		clock.repairBeside(t, r)
	}
	next := func() bool {
		t.Helper()
		snapshot, err := workflowstore.ReadTaskWorkflow(ctx, r.pool, "LINK-1")
		if err != nil {
			t.Fatal(err)
		}
		return snapshot.Slot(fmt.Sprintf("default/next-%d", waiting)).Ready
	}
	askedOfLong := map[int]time.Time{}
	readLong := func() {
		t.Helper()
		rows, err := r.pool.Query(ctx, `select number, (github_readiness_fence#>>'{asked,at}')::timestamptz from pull_request_window_facts
			where repo = $1 and number = any($2::integer[])`, readinessReadsRepo, long)
		if err != nil {
			t.Fatal(err)
		}
		var number int
		var at time.Time
		if _, err := pgx.ForEachRow(rows, []any{&number, &at}, func() error {
			if before, read := askedOfLong[number]; read && at.After(before) {
				answer(number, clock.Now())
			}
			askedOfLong[number] = at
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	readLong()
	for ; clock.Now().Sub(start) < load.lasts; sweeps++ {
		began := clock.Now()
		queries = 0
		clear(askedInSweep)
		if err := r.sweepGitHubReadiness(ctx); err != nil && !errors.Is(err, errReadinessIncomplete) {
			t.Fatal(err)
		}
		if queries > windowReadinessSweepQueries || windowReadinessSweepQueries != 26 {
			t.Errorf("sweep %d sent %d queries, over 26", sweeps+1, queries)
		}
		sent += queries
		readLong()
		if ready := next(); ready != had[waiting] {
			t.Errorf("after %s the task that waits for #%d is ready=%t, and the sweep has read it=%t", clock.Now().Sub(start), waiting, ready, had[waiting])
		}
		if err := clock.Sleep(ctx, windowReadinessSweepInterval-clock.Now().Sub(began)); err != nil {
			t.Fatal(err)
		}
	}
	end := clock.Now()
	var unanswered []int
	for number := 1; number <= waiting; number++ {
		last, once := answered[number]
		if !once {
			unanswered, last = append(unanswered, number), start
		}
		turn = max(turn, end.Sub(last))
	}
	for number, owed := range unread {
		if len(owed) != 0 {
			longest[number == inSmall] = max(longest[number == inSmall], end.Sub(owed[0]))
		}
	}
	hour, reached, inHour := time.Hour/time.Duration(part), []time.Duration{}, map[bool]int{}
	for _, event := range load.events[:events] {
		reached = append(reached, event.at)
	}
	most, from := fullest(reached, hour)
	for bySweep, times := range queriesOf {
		for _, at := range times {
			if at >= from && at < from+hour {
				inHour[bySweep]++
			}
		}
	}
	t.Logf("1/%d of the load, %d members, %d events reached them in the fullest %s, where the sweep sent %d queries and the repair %d, %.2f s a query: %s at most between two answers about one pull request, and an event waited %s at most (in the small repository %s). The run: %s, %d sweeps with %.1f queries each, %d events",
		part, waiting, most, hour, inHour[true], inHour[false], (inBatches / time.Duration(batches)).Seconds(), turn, longest[false], longest[true], end.Sub(start), sweeps, float64(sent)/float64(sweeps), events)
	if len(unanswered) != 0 {
		t.Errorf("%d pull requests got no answer in the whole run of %s, first of them #%d", len(unanswered), end.Sub(start), unanswered[0])
	}
	if turn > turnWithin {
		t.Errorf("a pull request waited %s for its turn, want %s at most: two hours for 1/%d of the load", turn, turnWithin, part)
	}
	for _, wait := range longest {
		if wait > eventWithin {
			t.Errorf("an event waited %s for its read, want %s at most", wait, eventWithin)
		}
	}
}

// TestAnAnswerIsStoredBeforeThePauseAfterIt has GitHub take so long that the pause after its second
// answer outlasts the pass.
func TestAnAnswerIsStoredBeforeThePauseAfterIt(t *testing.T) {
	t.Parallel()
	const took = 17 * time.Second
	var pulls []reviewedReadinessPull
	ready := map[int]bool{}
	for number := range windowReadinessCheckBatch + 1 {
		pulls, ready[7+number] = append(pulls, reviewedReadinessPull{7 + number, "main"}), true
	}
	clock := &sweepClock{Fake: clocktest.New(windowTestStart)}
	r, fake := newReviewedReadinessWithClock(t, clock, pulls...)
	fake.readinessQueryTime = func(string, string) { clock.pass(took) }
	pauses := 4*took + 9*took
	if 2*took+pauses <= windowPassTimeout {
		t.Fatalf("two queries of %s and their pauses of %s together fit into the pass of %s", took, pauses, windowPassTimeout)
	}
	start := clock.Now()
	if err := r.refreshGitHubReadiness(t.Context()); err != nil {
		t.Errorf("the repair: %v", err)
	}
	requireNextTasks(t, r, "after the repair", ready)
	if got := clock.Now().Sub(start); got != 2*took+pauses {
		t.Errorf("the repair ended after %s, want %s for two queries and all of their pauses", got, 2*took+pauses)
	}
}

type pacedRepair struct {
	r     *WindowReconcile
	fake  *windowTestGitHub
	clock *sweepClock
	pulls []reviewedReadinessPull
}

func newPacedRepair(t *testing.T, waiting int) *pacedRepair {
	t.Helper()
	p := &pacedRepair{clock: &sweepClock{Fake: clocktest.New(windowTestStart)}}
	for number := range waiting {
		p.pulls = append(p.pulls, reviewedReadinessPull{7 + number, "main"})
	}
	p.r, p.fake = newReviewedReadinessWithClock(t, p.clock, p.pulls...)
	return p
}

func (p *pacedRepair) secondsAfterEachQuery(t *testing.T) []float64 {
	t.Helper()
	var ends []time.Time
	var pauses []float64
	paused := func() {
		if len(ends) != 0 {
			pauses = append(pauses, p.clock.Now().Sub(ends[len(ends)-1]).Seconds())
		}
	}
	p.fake.readinessQueryTime = func(string, string) {
		paused()
		p.clock.pass(time.Second)
		ends = append(ends, p.clock.Now())
	}
	if err := p.r.refreshGitHubReadiness(t.Context()); err != nil {
		t.Fatalf("the repair: %v", err)
	}
	paused()
	return pauses
}

func TestTheRepairPausesLessWhileMoreThanAQueryWaits(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		waiting int
		want    []float64
	}{
		{windowReadinessCheckBatch, []float64{9}},
		{windowReadinessCheckBatch + 1, []float64{4, 9}},
		{2*windowReadinessCheckBatch + 1, []float64{4, 4}},
	} {
		t.Run(strconv.Itoa(tc.waiting), func(t *testing.T) {
			t.Parallel()
			if got := newPacedRepair(t, tc.waiting).secondsAfterEachQuery(t); !slices.Equal(got, tc.want) {
				t.Fatalf("with %d pull requests that wait, the repair pauses for %v times GitHub's time after its queries, want %v", tc.waiting, got, tc.want)
			}
		})
	}
}

func TestARefusalGivesTheRepairItsLongPauseForAnHour(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	p := newPacedRepair(t, 2*windowReadinessCheckBatch+1)
	var logged bytes.Buffer
	p.r.logger = slog.New(slog.NewJSONHandler(&logged, nil))
	p.fake.reply = func(w http.ResponseWriter, _, _ string) bool {
		w.Header().Set("Retry-After", "60")
		w.WriteHeader(http.StatusForbidden)
		mustEncode(t, w, map[string]any{"message": "You have exceeded a secondary rate limit. Please wait a few minutes before you try again."})
		return true
	}
	if err := p.r.refreshGitHubReadiness(ctx); err == nil {
		t.Fatal("the repair that GitHub refused reported no failure")
	}
	p.fake.reply = nil

	refusedAgo := func(ago time.Duration) (at time.Time) {
		t.Helper()
		p.clock.Advance(2 * time.Hour)
		if err := p.r.pool.QueryRow(ctx, `
			with ended as (update github_rate_limits set until = clock_timestamp(), shared_until = clock_timestamp(),
				struck_at = case when struck_at is not null then clock_timestamp() - $1::interval end returning struck_at)
			select struck_at from ended where struck_at is not null`, ago).Scan(&at); err != nil {
			t.Fatal(err)
		}
		return at
	}
	requirePauses := func(when string, want ...float64) {
		t.Helper()
		for _, pull := range p.pulls {
			if err := OweGitHubReadiness(ctx, p.r.pool, readinessReadsRepo, pull.number, fmt.Sprintf("head-%d", pull.number)); err != nil {
				t.Fatal(err)
			}
		}
		if got := p.secondsAfterEachQuery(t); !slices.Equal(got, want) {
			t.Errorf("%s the repair pauses for %v times GitHub's time after its queries, want %v", when, got, want)
		}
	}
	requireWarnings := func(when string, want ...time.Time) {
		t.Helper()
		var got []time.Time
		for line := range strings.Lines(logged.String()) {
			var warning struct {
				Level        string
				Installation int64
				RefusedAt    time.Time `json:"refused_at"`
			}
			if err := json.Unmarshal([]byte(line), &warning); err != nil {
				t.Fatal(err)
			}
			if warning.Level == "WARN" && warning.Installation != 0 {
				got = append(got, warning.RefusedAt)
			}
		}
		if !slices.EqualFunc(got, want, time.Time.Equal) {
			t.Errorf("%s the log names the refusals of %v, want %v", when, got, want)
		}
		logged.Reset()
	}

	first := refusedAgo(2 * time.Minute)
	requirePauses("once the hold has ended", 9, 9)
	requireWarnings("once the hold has ended", first)

	restarted := NewWindowReconcile(p.r.pool, p.fake.app.newTestClient(githubapp.WithLimits(ratelimit.New(p.r.pool)), githubapp.WithRateLimitClock(p.clock)),
		p.r.ci, p.r.repos, p.r.logger).WithGitHubReadiness([]string{readinessReadsRepo})
	restarted.clock, p.r = p.clock, restarted
	requirePauses("after a process start in that hour", 9, 9)
	requireWarnings("after a process start in that hour")

	last := refusedAgo(ratelimit.StrikeReset - time.Minute)
	requirePauses("a minute before the hour ends", 9, 9)
	requireWarnings("after another refusal", last)

	refusedAgo(ratelimit.StrikeReset + time.Minute)
	requirePauses("after the hour", 4, 4)
	requireWarnings("after the hour")
}

// TestASweepLeavesALaterRepositoryItsQueries gives the first repository more pull requests than one
// sweep reads, one of which was asked before the only one of the second repository.
func TestASweepLeavesALaterRepositoryItsQueries(t *testing.T) {
	t.Parallel()
	const second, pulls, number = "acme/gadgets", 600, 1001
	ctx := t.Context()
	r, fake := newReadinessTestReconcile(t, readinessReadsRepo, second)
	r.WithGitHubReadiness([]string{readinessReadsRepo, second})
	fake.readinessRepos[second] = true
	fake.readinessBranchRules, fake.readinessRuleTime = []any{}, func(string) {}
	seedOpenHeads(t, ctx, r.pool, pulls)
	seedWindowHead(t, ctx, r.pool, second, number, "main")
	seedLinkIssues(t, ctx, r.pool, 2)
	if err := ConfigureTaskReadinessRepositories(ctx, r.pool, []string{readinessReadsRepo, second}); err != nil {
		t.Fatal(err)
	}
	var reviewed []int
	for n := 1; n <= pulls; n++ {
		reviewed = append(reviewed, n)
		fake.direct[n] = namedReadinessPull(n, "base")
	}
	fake.direct[number] = namedReadinessPull(number, "base")
	startReadinessReviews(t, r, reviewed...)
	other := readinessSetIssue{r, "LINK-2", number}
	other.launch(t, "default/check", "reviewer", other.place(map[string]any{"repository": second, "pull_request": number}))
	other.exec(t, `
		insert into pull_request_window_facts (repo, number, head_sha, github_readiness_fence)
		select repo, n, 'head-' || n, jsonb_build_object('asked', jsonb_build_object('at', clock_timestamp() - interval '1 second' * ago, 'report', 0))
		from (select $1::text as repo, n, 1000 - n as ago from generate_series(1, $2::integer) n union all select $3::text, $4::integer, 998.5) asked
		on conflict (repo, number) do update set github_readiness_fence = excluded.github_readiness_fence`,
		readinessReadsRepo, pulls, second, number)
	if err := r.sweepGitHubReadiness(ctx); err != nil && !errors.Is(err, errReadinessIncomplete) {
		t.Fatal(err)
	}
	fake.mu.Lock()
	defer fake.mu.Unlock()
	if fake.initialReads[number] != 1 || len(fake.initialReads) <= 400 {
		t.Errorf("the sweep read %d pull requests, and that of the second repository %d times; want over 400, and it once",
			len(fake.initialReads), fake.initialReads[number])
	}
}

// TestASweepFinishesFirstWhatTheLastLeftOpen gives one of the last pull requests that fit into a sweep
// further pages, which GitHub gives only one after the other. More pull requests wait than two sweeps
// read, and too few further pages are wanted to fill a query before the end of a sweep. Beside it stands
// one with more check runs than Dispatch reads: that is an answer, and it holds nothing back. No rule
// requires a check here, so the task that waits for it starts.
func TestASweepFinishesFirstWhatTheLastLeftOpen(t *testing.T) {
	t.Parallel()
	const pulls, tooLong, long = 1100, 469, 470
	for name, give := range map[string]func(*windowTestGitHub, map[string]any){
		"five pages of check runs": func(fake *windowTestGitHub, pull map[string]any) {
			pull["statusCheckRollup"] = fake.pagesOfChecks(long, windowReadinessCheckPages)
		},
		"further pages of reviews": func(fake *windowTestGitHub, pull map[string]any) {
			fake.reviewsPastBound, fake.reviewPageHead, fake.reviewPages = true, fmt.Sprintf("head-%d", long), windowReviewPages-3
			pull["latestOpinionatedReviews"] = map[string]any{"pageInfo": map[string]any{"hasNextPage": true, "endCursor": "first"}, "nodes": []any{}}
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			r, fake := newReadinessTestReconcile(t)
			fake.readinessBranchRules, fake.readinessRuleTime = []any{}, func(string) {}
			fake.readinessPages = map[string]map[string]any{}
			seedOpenHeads(t, ctx, r.pool, pulls)
			if _, err := r.pool.Exec(ctx, `
				insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
				values ($1, 'main', 'base', '{}', now())`, readinessReadsRepo); err != nil {
				t.Fatal(err)
			}
			seedReviewedReadinessPulls(t, r, reviewedReadinessPull{tooLong, "main"}, reviewedReadinessPull{long, "main"})
			var others []int
			for n := 1; n <= pulls; n++ {
				fake.direct[n] = answerReadiness(n, "main", "base", "base", 0)
				if n != tooLong && n != long {
					others = append(others, n)
				}
			}
			fake.direct[tooLong]["statusCheckRollup"] = fake.pagesOfChecks(tooLong, windowReadinessCheckPages*windowReadinessCheckPageSize+1)
			give(fake, fake.direct[long])
			startReadinessReviews(t, r, others...)
			if _, err := r.pool.Exec(ctx, `
				insert into pull_request_window_facts (repo, number, head_sha, github_readiness_fence)
				select $1, n, 'head-' || n, jsonb_build_object('asked', jsonb_build_object('at', clock_timestamp() - interval '1 second' * (2000 - n), 'report', 0))
				from generate_series(1, $2::integer) n
				on conflict (repo, number) do update set github_readiness_fence = excluded.github_readiness_fence`, readinessReadsRepo, pulls); err != nil {
				t.Fatal(err)
			}
			for sweep, want := range []struct {
				complete bool
				tooLong  int
			}{{false, 1}, {true, 0}} {
				if err := r.sweepGitHubReadiness(ctx); err != nil && !errors.Is(err, errReadinessIncomplete) {
					t.Fatal(err)
				}
				if got := fake.takeReadsOf(long); got != 1 {
					t.Errorf("sweep %d asked #%d %d times, want once", sweep+1, long, got)
				}
				if got := fake.takeReadsOf(tooLong); got != want.tooLong {
					t.Errorf("sweep %d asked #%d %d times, want %d", sweep+1, tooLong, got, want.tooLong)
				}
				requireNextTasks(t, r, fmt.Sprintf("after sweep %d", sweep+1), map[int]bool{tooLong: true, long: want.complete})
			}
			if got := fake.takeReadsOf(pulls); got != 0 {
				t.Errorf("two sweeps asked the last of %d pull requests %d times, so the second was not full", pulls, got)
			}
		})
	}
}

// TestAnEventAnEntryAndAReportAreReadAtTheNextWake gives the repair's loop a wake for each of them in
// one minute.
func TestAnEventAnEntryAndAReportAreReadAtTheNextWake(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r, fake := newReviewedReadiness(t, reviewedReadinessPull{7, "main"}, reviewedReadinessPull{9, "main"})
	seedWindowHead(t, ctx, r.pool, readinessReadsRepo, 8, "main")
	fake.mu.Lock()
	fake.pulls = append(fake.pulls, answerReadiness(8, "main", "base", "base", 0))
	fake.mu.Unlock()
	if _, err := r.pool.Exec(ctx, `delete from workflow_run_reports p using workflow_run_launches l
		where l.issue_key = p.issue_key and l.run_id = p.run_id and l.task = 'review-9'`); err != nil {
		t.Fatal(err)
	}
	if err := r.sweepGitHubReadiness(ctx); err != nil {
		t.Fatal(err)
	}
	awaitRead := awaitReadinessQueries(fake)
	wake := make(chan struct{})
	clock := startReadinessLoop(t, r, windowReadinessRepairLease, func(ctx context.Context, leases duty.Leases) {
		r.splitReadinessWake(ctx, leases, wake, windowReadinessRepairInterval)
	})
	edge := windowTestStart.Add(windowReadinessRepairInterval)
	clock.AwaitArmedAt(t, "the first look", edge)
	event := readinessReadsIntake(t, r)
	repaired := func(what string, number int) {
		t.Helper()
		for _, other := range []int{7, 8, 9} {
			fake.takeReadsOf(other)
		}
		clock.Advance(2 * windowWakeGap)
		wake <- struct{}{}
		awaitRead(t, what)
		clock.AwaitArmedAt(t, "the minute's edge after "+what, edge)
		for _, other := range []int{7, 8, 9} {
			if got := fake.takeReadsOf(other); got != 0 && other != number || got != 1 && other == number {
				t.Errorf("after %s the loop read #%d %d times", what, other, got)
			}
		}
	}
	event(7)
	repaired("the first event", 7)
	event(7)
	repaired("the second event", 7)

	startReadinessReviews(t, r, 8)
	if err := OweReviewedReadiness(ctx, r.pool, "LINK-1"); err != nil {
		t.Fatal(err)
	}
	repaired("the start of a review", 8)

	readinessSetIssue{r, "LINK-1", 9}.report(t, "default/review-9", "pass", "pass", nil)
	if err := OweReviewedReadiness(ctx, r.pool, "LINK-1"); err != nil {
		t.Fatal(err)
	}
	repaired("the report of a review", 9)
	requireNextTasks(t, r, "before the minute's edge", map[int]bool{7: true, 9: true})

	if err := OweReviewedReadiness(ctx, r.pool, "LINK-1"); err != nil {
		t.Fatal(err)
	}
	if marked, err := r.readinessWoken(ctx); err != nil || marked {
		t.Errorf("with nothing new to read, marked=%t, %v", marked, err)
	}
}

// TestTheOldestUnansweredEventIsReadFirst has a member of a staging that lands, two pull requests with
// events and one whose answer was incomplete wait for the same read. Events over a minute old come after
// the younger ones, since the sweep takes them. They stay in the repair's set, in case no sweep runs.
func TestTheOldestUnansweredEventIsReadFirst(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pulls := []reviewedReadinessPull{{6, "main"}, {7, "main"}, {8, "main"}, {9, "main"}}
	r, fake := newReviewedReadiness(t, pulls...)
	if err := r.sweepGitHubReadiness(ctx); err != nil {
		t.Fatal(err)
	}
	event := readinessReadsIntake(t, r)
	incomplete := answerReadiness(6, "main", "base", "base", 0)
	incomplete["mergeable"], incomplete["potentialMergeCommit"] = "UNKNOWN", nil
	incomplete["reviewDecision"] = "APPROVED"
	fake.setPull(incomplete)
	event(6)
	if _, err := r.pool.Exec(ctx, `update pull_request_window_facts set github_readiness = null where number = 6`); err != nil {
		t.Fatal(err)
	}
	readOwedReadiness(t, r)
	passReadinessTime(t, r, 2*time.Minute)
	order := func(when, query string, want ...int) {
		t.Helper()
		members, err := r.collectReadinessMembers(ctx, query, readinessReadsRepo, nil, windowReadinessRepairReads, []int{}, windowReadinessRepairInterval)
		if err != nil {
			t.Fatal(err)
		}
		var got []int
		for _, member := range members {
			got = append(got, member.number)
		}
		if !slices.Equal(got, want) {
			t.Errorf("%s: the next read takes %v, want %v", when, got, want)
		}
	}
	order("without an event", windowReadinessWokenDue)
	order("without an event, at the minute", windowReadinessDue, 6)

	event(9)
	event(7)
	event(9)
	stageReadinessMember(t, r, 8)
	routeReadinessPush(t, r, "main", "base", "base-2", false)
	order("after the events", windowReadinessWokenDue, 8, 9, 7)
	order("after the events, at the minute", windowReadinessDue, 8, 9, 7, 6)

	if _, err := r.pool.Exec(ctx, `update pull_request_window_facts set github_readiness_fence = github_readiness_fence - 'event_at' where number = 9`); err != nil {
		t.Fatal(err)
	}
	order("with a row that an older release wrote", windowReadinessWokenDue, 8, 7, 9)

	readOwedReadiness(t, r)
	order("after the read", windowReadinessWokenDue)
	event(7)
	event(9)
	event(7)
	event(8)
	order("after new events", windowReadinessWokenDue, 8, 7, 9)
	passReadinessTime(t, r, 2*windowReadinessRepairInterval)
	event(6)
	order("once those are over a minute old and a newer one came", windowReadinessWokenDue, 8, 6, 7, 9)
	left, err := r.collectReadinessMembers(ctx, windowReadinessLeft, readinessReadsRepo, []int{}, windowReadinessCheckBatch, windowReadinessRepairInterval)
	if err != nil {
		t.Fatal(err)
	}
	var sweeps []int
	for _, member := range left {
		sweeps = append(sweeps, member.number)
	}
	if want := []int{7, 9, 8}; !slices.Equal(sweeps, want) {
		t.Errorf("a sweep takes %v first, want the events over a minute old of the repair's set, %v", sweeps, want)
	}
}
