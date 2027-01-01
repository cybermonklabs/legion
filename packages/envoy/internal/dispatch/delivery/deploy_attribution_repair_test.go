package delivery

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/events"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

func (rig *attributionRig) repairPass(t *testing.T) {
	t.Helper()
	if err := rig.r.reconcileDeployAttributionRepair(rig.ctx); err != nil {
		t.Fatalf("the attribution repair pass: %v", err)
	}
}

func listedForRepair(t *testing.T, ctx context.Context, pool *store.Pool) []int {
	t.Helper()
	pending, err := listPullRequestsWithAnEarlierDeploy(ctx, pool, attributionPassPullRequests)
	if err != nil {
		t.Fatalf("list the attributed pull requests an earlier deploy may hold: %v", err)
	}
	numbers := make([]int, len(pending))
	for i, pr := range pending {
		numbers[i] = pr.number
	}
	return numbers
}

func (a *compareAnswers) askedOf(deploy, merge string) int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.asked[[2]string{deploy, merge}]
}

func deployTables(t *testing.T, ctx context.Context, pool *store.Pool) map[string]string {
	t.Helper()
	rows, err := pool.Query(ctx, `select tablename from pg_tables where schemaname = current_schema() and tablename like 'deploy%' order by tablename`)
	if err != nil {
		t.Fatalf("list the deploy tables: %v", err)
	}
	names, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("list the deploy tables: %v", err)
	}
	tables := make(map[string]string, len(names))
	for _, name := range names {
		var stored string
		if err := pool.QueryRow(ctx, `select coalesce(string_agg(t::text, E'\n' order by t::text), '') from `+pgx.Identifier{name}.Sanitize()+` t`).Scan(&stored); err != nil {
			t.Fatalf("read the rows of %s: %v", name, err)
		}
		tables[name] = stored
	}
	if tables["deploys"] == "" {
		t.Fatalf("the deploy tables %v hold no row of deploys: the reading saw nothing to compare", slices.Sorted(maps.Keys(tables)))
	}
	return tables
}

// TestADeployStoredLateBeforeTheAttributedOneTakesTheAttributionWithNoSecondDeployedEvent: a
// merge that the commits of deploys B and C both hold is attributed to B, the only deploy, and its
// issue gets one issue.deployed. The deploy of C, which completed before B, is then stored: the
// next reconcile moves the attribution to C, the first deploy in time order that holds the merge,
// changes no deploy row and so not which deploy is current, and writes no second issue.deployed.
func TestADeployStoredLateBeforeTheAttributedOneTakesTheAttributionWithNoSecondDeployedEvent(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	settings := seedDeliverySettings(t, ctx, pool)
	seedDeployedIssues(t, ctx, pool)
	merged := time.Date(2024, 1, 1, 1, 0, 0, 0, time.UTC)
	seedMergedPullRequest(t, ctx, pool, "acme/widgets", 501, merged, deployedIssue)
	seedHeadRowIDs(t, ctx, pool, "acme/widgets", 501, deployedIssue)
	seedDeployRun(t, ctx, pool, 900, merged.Add(time.Hour), merged.Add(70*time.Minute), DeliveryJobConclusionSuccess)
	fake := newFakeGitHub(t)
	answerGitHub(t, fake, nil)
	compares := newCompareAnswers(t, fake)
	merge, commitB, commitC := fmt.Sprintf("%040x", 501), fmt.Sprintf("%040d", 900), fmt.Sprintf("%040d", 899)
	compares.answer(commitB, merge, answerBehind)
	compares.answer(commitC, merge, answerBehind)
	broker := events.NewBroker()
	reconcile := NewReconcile(pool, fake.newTestClient(), broker, NewAttributor())

	deployOfRun := func(run int64) int64 {
		t.Helper()
		var id int64
		if err := pool.QueryRow(ctx, `select id from deploys where source = 'delivery_run' and run_id = $1`, run).Scan(&id); err != nil {
			t.Fatalf("read the deploy of run %d: %v", run, err)
		}
		return id
	}
	attributed := func() int64 {
		t.Helper()
		var deploy int64
		if err := pool.QueryRow(ctx, `select coalesce((select deploy_id from pull_request_deploys where repo = 'acme/widgets' and number = 501), 0)`).Scan(&deploy); err != nil {
			t.Fatalf("read the attribution of acme/widgets#501: %v", err)
		}
		return deploy
	}
	pass := func(what string) {
		t.Helper()
		reconcile.runOnce(ctx)
		read, err := GetSettings(ctx, pool)
		if err != nil || read.LastError != nil || read.LastReconcileAt == nil {
			t.Fatalf("%s: settings %+v, %v; want a healthy pass", what, read, err)
		}
	}
	current := func(what string, want int64) {
		t.Helper()
		deploy, err := currentDeploy(ctx, pool, "acme/widgets", "delivery")
		if err != nil || deploy.ID != want {
			t.Fatalf("%s: the current deploy of acme/widgets's delivery program is %d, %v; want %d, B", what, deploy.ID, err, want)
		}
	}
	count := func(query string, args ...any) int {
		t.Helper()
		var n int
		if err := pool.QueryRow(ctx, query, args...).Scan(&n); err != nil {
			t.Fatalf("count with %q: %v", query, err)
		}
		return n
	}
	const changes = `select count(*) from delivery_changes where kind = 'pull_request' and lower(repo) = 'acme/widgets' and ref = '501'`
	const deployWritten = `select count(*) from events where type = $1`

	pass("the pass that records B")
	deployB := deployOfRun(900)
	if got := attributed(); got != deployB {
		t.Fatalf("after the first pass acme/widgets#501 is deployed by %d, want %d, B", got, deployB)
	}
	requireDeployedEvent(t, ctx, pool, deployedIssue, "acme/widgets", 501, 900, "2024-01-01T02:10:00Z")
	marked := deployedEventAt(t, ctx, pool, "acme/widgets", 501)

	seedDeployRun(t, ctx, pool, 899, merged.Add(30*time.Minute), merged.Add(65*time.Minute), DeliveryJobConclusionSuccess)
	if recorded, err := RecordProductionDeploys(ctx, pool, broker, settings); err != nil || recorded != 1 {
		t.Fatalf("store the deploy of C: %d recorded, %v; want 1", recorded, err)
	}
	deployC := deployOfRun(899)
	if got := attributed(); got != deployB {
		t.Fatalf("the write of C moved the attribution of acme/widgets#501 to %d, want it left at %d, B: the attribution step moves it", got, deployB)
	}
	current("after C is stored", deployB)
	stored := deployTables(t, ctx, pool)
	written, logged := count(deployWritten, model.DeployWrittenEventType), count(changes)
	asked, _ := compares.calls()

	pass("the pass after C is stored")
	if got := attributed(); got != deployC {
		t.Fatalf("after C is stored, a pass leaves acme/widgets#501 deployed by %d, want %d, C, the first deploy in time order whose commit holds its merge", got, deployC)
	}
	if total, _ := compares.calls(); total-asked != 1 || compares.askedOf(commitC, merge) != 1 {
		t.Fatalf("the pass made %d compares, %d of C: want one, of C; B's answer is stored", total-asked, compares.askedOf(commitC, merge))
	}
	if after := deployTables(t, ctx, pool); !maps.Equal(after, stored) {
		t.Fatalf("the pass that moved the attribution changed the deploy tables:\nbefore %v\nafter  %v", stored, after)
	}
	if got := count(deployWritten, model.DeployWrittenEventType); got != written {
		t.Fatalf("the pass that moved the attribution wrote %d deploy.written events, want none", got-written)
	}
	current("after the attribution moved", deployB)
	if got := count(changes); got != logged+1 {
		t.Fatalf("the move logged %d changes of acme/widgets#501, want one: the views of its deploy read again", got-logged)
	}
	requireDeployedEvent(t, ctx, pool, deployedIssue, "acme/widgets", 501, 900, "2024-01-01T02:10:00Z")
	if at := deployedEventAt(t, ctx, pool, "acme/widgets", 501); at == nil || !at.Equal(*marked) {
		t.Fatalf("the marker of acme/widgets#501 is %v, want the first pass's %v", at, marked)
	}

	pass("a pass with nothing to move")
	if total, _ := compares.calls(); total-asked != 1 || attributed() != deployC {
		t.Fatalf("a later pass made %d compares in all since C was stored and left acme/widgets#501 deployed by %d: want the one compare of C and deploy %d", total-asked, attributed(), deployC)
	}
}

// TestLaterRepairPassesMoveEveryAttributionThatAPassLeftUnfinished: more attributed pull requests
// than one pass lists, each of which an earlier deploy stored late holds. The first pass's call
// allowance runs out, the second ends at a compare GitHub fails for one pull request, and the
// passes after it move every attribution, that one's once GitHub answers.
func TestLaterRepairPassesMoveEveryAttributionThatAPassLeftUnfinished(t *testing.T) {
	t.Parallel()
	rig := newAttributionRig(t)
	merged := time.Now().Add(-48 * time.Hour)
	const prs = attributionPassPullRequests + 1
	const inconclusive = attributionPassCalls + attributionPassCalls/2
	earlier, later := commitNumbered(1), commitNumbered(2)
	laterDeploy := rig.deployed(t, "acme/widgets", "renderer", later, merged.Add(2*time.Hour))
	for number := 1; number <= prs; number++ {
		merge := commitNumbered(1000 + number)
		rig.merged(t, "acme/widgets", number, merge, merged.Add(time.Duration(number)*time.Second))
		rig.compares.answer(later, merge, answerBehind)
		rig.compares.answer(earlier, merge, answerBehind)
	}
	rig.compares.answer(earlier, commitNumbered(1000+inconclusive), answerFails)
	for pass := 1; ; pass++ {
		pending, err := listUnattributedPullRequests(rig.ctx, rig.pool, attributionPassPullRequests)
		if err != nil {
			t.Fatal(err)
		}
		if len(pending) == 0 {
			break
		}
		if pass > 3 {
			t.Fatalf("%d pull requests are still unattributed after three attribution passes, want none", len(pending))
		}
		rig.pass(t)
	}
	for number := 1; number <= prs; number++ {
		if got := rig.deployOf(t, "acme/widgets", number); got != laterDeploy {
			t.Fatalf("acme/widgets#%d is deployed by %d, want %d, the only deploy", number, got, laterDeploy)
		}
	}
	earlierDeploy := rig.deployed(t, "acme/widgets", "renderer", earlier, merged.Add(time.Hour))
	attributedTo := func(from, to int) map[int64]int {
		t.Helper()
		deploys := map[int64]int{}
		for number := from; number <= to; number++ {
			deploys[rig.deployOf(t, "acme/widgets", number)]++
		}
		return deploys
	}

	if listed := listedForRepair(t, rig.ctx, rig.pool); len(listed) != attributionPassPullRequests || listed[0] != 1 {
		t.Fatalf("the first repair pass lists %d pull requests from #%v, want %d from #1: more are owed than one pass lists", len(listed), listed[:min(1, len(listed))], attributionPassPullRequests)
	}
	asked, _ := rig.compares.calls()
	rig.repairPass(t)
	total, _ := rig.compares.calls()
	if total-asked != attributionPassCalls {
		t.Fatalf("the first repair pass made %d compares, want its allowance of %d", total-asked, attributionPassCalls)
	}
	if moved, kept := attributedTo(1, attributionPassCalls), attributedTo(attributionPassCalls+1, prs); moved[earlierDeploy] != attributionPassCalls || kept[laterDeploy] != prs-attributionPassCalls {
		t.Fatalf("after the first repair pass #1-#%d are deployed by %v and the rest by %v: want %d, the earlier deploy, then %d, where the allowance ran out",
			attributionPassCalls, moved, kept, earlierDeploy, laterDeploy)
	}

	asked = total
	rig.repairPass(t)
	total, _ = rig.compares.calls()
	if total-asked != inconclusive-attributionPassCalls {
		t.Fatalf("the second repair pass made %d compares, want %d: one for each pull request up to #%d, whose compare fails and ends the pass for its repository", total-asked, inconclusive-attributionPassCalls, inconclusive)
	}
	if moved, kept := attributedTo(1, inconclusive-1), attributedTo(inconclusive, prs); moved[earlierDeploy] != inconclusive-1 || kept[laterDeploy] != prs-inconclusive+1 {
		t.Fatalf("after the second repair pass #1-#%d are deployed by %v and the rest by %v: want %d, then %d from #%d, whose compare failed",
			inconclusive-1, moved, kept, earlierDeploy, laterDeploy, inconclusive)
	}
	if listed := listedForRepair(t, rig.ctx, rig.pool); len(listed) != prs-inconclusive+1 || listed[0] != inconclusive {
		t.Fatalf("after the second repair pass %d pull requests are listed, from #%v: want %d, from #%d, whose compare failed", len(listed), listed[:min(1, len(listed))], prs-inconclusive+1, inconclusive)
	}

	rig.compares.answer(earlier, commitNumbered(1000+inconclusive), answerBehind)
	for pass := 3; ; pass++ {
		listed := listedForRepair(t, rig.ctx, rig.pool)
		if len(listed) == 0 {
			break
		}
		if pass > 5 {
			t.Fatalf("after %d repair passes %d pull requests are still listed, from #%d: want none", pass-1, len(listed), listed[0])
		}
		rig.repairPass(t)
	}
	if moved := attributedTo(1, prs); moved[earlierDeploy] != prs {
		t.Fatalf("after the repair passes the pull requests are deployed by %v, want all %d by %d, the earlier deploy", moved, prs, earlierDeploy)
	}
	if got := rig.compares.askedOf(earlier, commitNumbered(1000+inconclusive)); got != 2 {
		t.Fatalf("the earlier deploy was compared with #%d's merge %d times, want twice: the failed compare, then the one GitHub answered", inconclusive, got)
	}
	if _, most := rig.compares.calls(); most > 2 {
		t.Fatalf("a pair was compared %d times, want each once and only the failed one twice", most)
	}
}

// TestAnAttributionWhoseEarlierDeploysAllHoldNoMergeIsNotListedForRepair: once the attribution
// pass has stored that each deploy before the attributed one does not hold the merge, nothing is
// listed and the repair asks GitHub nothing. A deploy stored late before the attributed one is
// listed only for the pull request whose merge it is not known not to hold.
func TestAnAttributionWhoseEarlierDeploysAllHoldNoMergeIsNotListedForRepair(t *testing.T) {
	t.Parallel()
	rig := newAttributionRig(t)
	merged := time.Now().Add(-48 * time.Hour)
	first, second := commitNumbered(1001), commitNumbered(1002)
	rig.merged(t, "acme/widgets", 1, first, merged)
	rig.merged(t, "acme/widgets", 2, second, merged)
	rig.deployed(t, "acme/widgets", "renderer", commitNumbered(1), merged.Add(time.Hour))
	holder := rig.deployed(t, "acme/widgets", "renderer", commitNumbered(3), merged.Add(3*time.Hour))
	for _, merge := range []string{first, second} {
		rig.compares.answer(commitNumbered(1), merge, answerAhead)
		rig.compares.answer(commitNumbered(3), merge, answerBehind)
	}
	rig.pass(t)
	for _, number := range []int{1, 2} {
		if got := rig.deployOf(t, "acme/widgets", number); got != holder {
			t.Fatalf("acme/widgets#%d is deployed by %d, want %d", number, got, holder)
		}
	}
	if listed := listedForRepair(t, rig.ctx, rig.pool); len(listed) != 0 {
		t.Fatalf("after the attribution pass %v are listed for repair, want none: it stored that the deploy before the attributed one holds neither merge", listed)
	}
	asked, _ := rig.compares.calls()
	rig.repairPass(t)
	if total, _ := rig.compares.calls(); total != asked {
		t.Fatalf("a repair pass with nothing listed made %d compares, want none", total-asked)
	}

	late := commitNumbered(2)
	if _, err := rig.pool.Exec(rig.ctx, `insert into commit_holds (repo, commit_sha, merge_sha, holds, checked_at) values ('acme/widgets', $1, $2, false, now())`, late, first); err != nil {
		t.Fatalf("store that the late deploy's commit does not hold #1's merge: %v", err)
	}
	rig.deployed(t, "acme/widgets", "renderer", late, merged.Add(2*time.Hour))
	rig.compares.answer(late, second, answerAhead)
	if listed := listedForRepair(t, rig.ctx, rig.pool); !slices.Equal(listed, []int{2}) {
		t.Fatalf("after a deploy is stored late before the attributed one, %v are listed for repair, want [2]: its commit is known not to hold #1's merge", listed)
	}
	changes := func() int {
		t.Helper()
		var n int
		if err := rig.pool.QueryRow(rig.ctx, `select count(*) from delivery_changes where kind = 'pull_request'`).Scan(&n); err != nil {
			t.Fatalf("count the changes of pull requests: %v", err)
		}
		return n
	}
	logged := changes()
	rig.repairPass(t)
	if got := changes(); got != logged {
		t.Fatalf("the repair pass, which found no earlier holder, logged %d changes of pull requests, want none", got-logged)
	}
	if total, _ := rig.compares.calls(); total-asked != 1 || rig.compares.askedOf(late, second) != 1 || rig.compares.askedOf(late, first) != 0 {
		t.Fatalf("the repair pass made %d compares, %d of the late deploy with #2's merge and %d with #1's: want one, of #2's", total-asked, rig.compares.askedOf(late, second), rig.compares.askedOf(late, first))
	}
	for _, number := range []int{1, 2} {
		if got := rig.deployOf(t, "acme/widgets", number); got != holder {
			t.Fatalf("after the repair pass acme/widgets#%d is deployed by %d, want %d: the late deploy holds neither merge", number, got, holder)
		}
	}
	if listed := listedForRepair(t, rig.ctx, rig.pool); len(listed) != 0 {
		t.Fatalf("after the repair pass %v are listed, want none", listed)
	}
}
