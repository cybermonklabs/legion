package delivery

import (
	"net/http"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/events"
)

func turnsEnded(t *testing.T, rig *attributionRig) map[int]time.Time {
	t.Helper()
	rows, err := rig.pool.Query(rig.ctx, `select number, attribution_tried_at from delivery_pull_requests
		where repo = 'acme/widgets' and attribution_tried_at is not null`)
	if err != nil {
		t.Fatalf("read the ends of the turns: %v", err)
	}
	defer rows.Close()
	ended := map[int]time.Time{}
	for rows.Next() {
		var number int
		var at time.Time
		if err := rows.Scan(&number, &at); err != nil {
			t.Fatalf("scan the end of a turn: %v", err)
		}
		ended[number] = at
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the ends of the turns: %v", err)
	}
	return ended
}

func requireTurnsInOrder(t *testing.T, ended map[int]time.Time, numbers []int, since time.Time, what string) {
	t.Helper()
	previous := since
	for _, number := range numbers {
		at, stamped := ended[number]
		if !stamped {
			t.Fatalf("%s: acme/widgets#%d has no attribution_tried_at, want the end of its turn", what, number)
		}
		if !at.After(previous) {
			t.Fatalf("%s: acme/widgets#%d's turn ended at %v, not after %v: the turns are not in the order %v", what, number, at, previous, numbers)
		}
		previous = at
	}
}

func TestAPullRequestWhosePairCannotBeAnsweredTakesItsTurn(t *testing.T) {
	t.Parallel()
	rig := newAttributionRig(t)
	pool, ctx := rig.pool, rig.ctx
	var probes atomic.Int32
	rig.github.handle("GET /repos/acme/widgets", func(w http.ResponseWriter, _ *http.Request) {
		probes.Add(1)
		mustEncode(t, w, map[string]any{"full_name": "acme/widgets", "default_branch": "main"})
	})

	merged := time.Now().Add(-48 * time.Hour)
	const blocked = 60
	unanswerable, holding := commitNumbered(1), commitNumbered(2)
	rig.deployed(t, "acme/widgets", "renderer", unanswerable, merged.Add(time.Hour))
	numbers := make([]int, 0, blocked)
	for number := 1; number <= blocked; number++ {
		merge := commitNumbered(1000 + number)
		rig.merged(t, "acme/widgets", number, merge, merged.Add(time.Duration(number)*time.Second))
		rig.compares.answer(unanswerable, merge, answerNotFound)
		rig.compares.answer(holding, merge, answerBehind)
		numbers = append(numbers, number)
	}
	after := blocked + 1
	rig.merged(t, "acme/widgets", after, commitNumbered(1000+after), merged.Add(2*time.Hour))
	holder := rig.deployed(t, "acme/widgets", "renderer", holding, merged.Add(3*time.Hour))
	rig.compares.answer(holding, commitNumbered(1000+after), answerBehind)
	changes := func() int {
		t.Helper()
		var n int
		if err := pool.QueryRow(ctx, `select count(*) from delivery_changes`).Scan(&n); err != nil {
			t.Fatalf("count delivery_changes: %v", err)
		}
		return n
	}
	blockedAttributed := func(what string) {
		t.Helper()
		var attributed, stored int
		if err := pool.QueryRow(ctx, `select (select count(*) from pull_request_deploys where number <> $1),
			(select count(*) from commit_holds where commit_sha = $2)`, after, unanswerable).Scan(&attributed, &stored); err != nil {
			t.Fatal(err)
		}
		if attributed != 0 || stored != 0 {
			t.Fatalf("%s: %d blocked pull requests are attributed and %d answers of the deploy GitHub could not answer are stored, want none of either", what, attributed, stored)
		}
	}

	rig.pass(t)
	if got := rig.deployOf(t, "acme/widgets", after); got != holder {
		t.Fatalf("after the first pass acme/widgets#%d is deployed by %d, want %d: a pair that fails in a readable repository holds back no other pull request of it", after, got, holder)
	}
	if total, most := rig.compares.calls(); total != blocked+1 || most != 1 {
		t.Fatalf("the first pass asked %d compares, the most for one pair %d: want %d, one for each pull request, and none of the deploy after the one GitHub could not answer", total, most, blocked+1)
	}
	if _, total := rig.commits.reads("acme/widgets", unanswerable); total != 1 {
		t.Fatalf("the first pass read commits %d times in all, want once: the deploy's commit, once", total)
	}
	blockedAttributed("after the first pass")
	if got := probes.Load(); got != 0 {
		t.Errorf("the first pass read the repository %d times, want none: the read of the deploy's commit tells the compare's 404 apart", got)
	}
	for _, number := range []int{1, blocked} {
		pair := MissingFact{Kind: FactHolds, Repo: "acme/widgets", Commit: unanswerable, Merge: commitNumbered(1000 + number)}
		if refusal := refusalIfStored(t, ctx, pool, pair); refusal != string(RefusedCommitNotFound) {
			t.Errorf("after the first pass the pair of #%d stores the refusal %q, want %s: GitHub holds the deploy's commit and answered the compare 404",
				number, refusal, RefusedCommitNotFound)
		}
	}
	first := turnsEnded(t, rig)
	if len(first) != blocked {
		t.Fatalf("after the first pass %d pull requests record the end of a turn at an unknown pair, want the %d blocked ones", len(first), blocked)
	}
	requireTurnsInOrder(t, first, numbers, time.Time{}, "the first pass")

	untried := blocked + 2
	rig.merged(t, "acme/widgets", untried, commitNumbered(1000+untried), merged.Add(30*time.Minute))
	rig.compares.answer(unanswerable, commitNumbered(1000+untried), answerNotFound)
	rig.compares.answer(holding, commitNumbered(1000+untried), answerBehind)
	pending, err := listUnattributedPullRequests(ctx, pool, attributionPassPullRequests)
	if err != nil {
		t.Fatal(err)
	}
	listed := make([]int, len(pending))
	for i, pr := range pending {
		listed[i] = pr.number
	}
	turns := append([]int{untried}, numbers...)
	if !slices.Equal(listed, turns) {
		t.Fatalf("the second pass lists %v, want %v: #%d, which no turn has tried, then the blocked ones in the order their turns ended", listed, turns, untried)
	}
	logged := changes()
	rig.pass(t)
	if got := changes(); got != logged {
		t.Errorf("the second pass logged %d changes of a row, want none: attribution_tried_at is no field of a view", got-logged)
	}
	if total, _ := rig.compares.calls(); total != blocked+2 {
		t.Fatalf("the second pass asked %d compares, want 1, of #%d alone: each blocked pull request's pair is a refusal the first pass stored", total-(blocked+1), untried)
	}
	if got := probes.Load(); got != 0 {
		t.Errorf("the two passes read the repository %d times, want none", got)
	}
	if _, total := rig.commits.reads("acme/widgets", unanswerable); total != 2 {
		t.Fatalf("the two passes read commits %d times in all, want twice: the deploy's commit, once each", total)
	}
	blockedAttributed("after the second pass")
	requireTurnsInOrder(t, turnsEnded(t, rig), turns, first[blocked], "the second pass")
}

func TestOneRepositoryWithManyPullRequestsHoldsBackNoOtherRepository(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		unreadable bool
	}{
		{name: "GitHub cannot read the repository", unreadable: true},
		{name: "no pair of the repository holds", unreadable: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			seedDeliverySettings(t, ctx, pool)
			fake := newFakeGitHub(t)
			if tc.unreadable {
				fake.answerInstallation("acme/gadgets", http.StatusNotFound)
			}
			rig := &attributionRig{ctx: ctx, pool: pool, compares: newCompareAnswers(t, fake), r: NewReconcile(pool, fake.newTestClient(), events.NewBroker(), NewAttributor())}

			merged := time.Now().Add(-48 * time.Hour)
			const many = 250
			rig.deployed(t, "acme/gadgets", "renderer", commitNumbered(1), merged.Add(time.Hour))
			for number := 1; number <= many; number++ {
				rig.merged(t, "acme/gadgets", number, commitNumbered(1000+number), merged.Add(time.Duration(number)*time.Second))
				rig.compares.answer(commitNumbered(1), commitNumbered(1000+number), answerAhead)
			}
			rig.merged(t, "acme/widgets", 1, commitNumbered(2001), merged.Add(time.Hour))
			holder := rig.deployed(t, "acme/widgets", "renderer", commitNumbered(2), merged.Add(2*time.Hour))
			rig.compares.answer(commitNumbered(2), commitNumbered(2001), answerBehind)

			pending, err := listUnattributedPullRequests(ctx, pool, attributionPassPullRequests)
			if err != nil || len(pending) != attributionPassPullRequests {
				t.Fatalf("the listing holds %d pull requests, %v: want %d", len(pending), err, attributionPassPullRequests)
			}
			if second := pending[1]; second.repo != "acme/widgets" || second.number != 1 {
				t.Fatalf("the listing's second pull request is %s#%d, want acme/widgets#1, the first of its repository", second.repo, second.number)
			}
			rig.pass(t)
			if got := rig.deployOf(t, "acme/widgets", 1); got != holder {
				t.Fatalf("after the first pass acme/widgets#1 is deployed by %d, want %d: the %d pull requests of acme/gadgets, merged before it, held it back", got, holder, many)
			}
		})
	}
}
