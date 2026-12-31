package delivery

import (
	"context"
	"fmt"
	"io"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/githubtest"
)

type compareAnswers struct {
	t       *testing.T
	mu      sync.Mutex
	answers map[[2]string]string
	asked   map[[2]string]int
}

const (
	answerBehind       = "compare-behind.json"
	answerIdentical    = "compare-identical.json"
	answerAhead        = "compare-ahead.json"
	answerDiverged     = "compare-diverged.json"
	answerNotAvailable = "compare-not-available.json"
	answerNotFound     = "not found"
	answerFails        = "fails"
	answerRateLimited  = "rate limited"
	answerRefused      = "refused"
	answerThrottled    = "throttled"
)

func newCompareAnswers(t *testing.T, fake *fakeGitHub) *compareAnswers {
	answers := &compareAnswers{t: t, answers: map[[2]string]string{}, asked: map[[2]string]int{}}
	bodies := map[string][]byte{}
	for _, name := range []string{answerBehind, answerIdentical, answerAhead, answerDiverged, answerNotAvailable} {
		bodies[name] = githubtest.ReadFixture(t, name)
	}
	fake.handle("GET /repos/{owner}/{repo}/compare/{basehead}", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("page") != "2" || r.URL.Query().Get("per_page") != "1" {
			t.Errorf("the compare was asked for %s, want page 2 of one commit", r.URL.RawQuery)
		}
		base, head, _ := strings.Cut(r.PathValue("basehead"), "...")
		pair := [2]string{base, head}
		answers.mu.Lock()
		answers.asked[pair]++
		answer, known := answers.answers[pair]
		answers.mu.Unlock()
		switch {
		case !known:
			t.Errorf("the compare of deploy %s with merge %s was asked, which the test does not answer", base, head)
			w.WriteHeader(http.StatusNotFound)
		case answer == answerNotFound:
			w.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(w, `{"message":"Not Found"}`)
		case answer == answerFails:
			w.WriteHeader(http.StatusBadGateway)
		case answer == answerRateLimited:
			w.Header().Set("X-Ratelimit-Remaining", "0")
			w.Header().Set("X-Ratelimit-Reset", strconv.FormatInt(time.Now().Add(time.Hour).Unix(), 10))
			w.WriteHeader(http.StatusForbidden)
			_, _ = io.WriteString(w, `{"message":"API rate limit exceeded for installation ID 1."}`)
		case answer == answerRefused:
			w.WriteHeader(http.StatusForbidden)
			_, _ = io.WriteString(w, `{"message":"Resource not accessible by integration"}`)
		case answer == answerThrottled:
			w.WriteHeader(http.StatusUnprocessableEntity)
			_, _ = io.WriteString(w, `{"message":"Validation failed, or the endpoint has been spammed."}`)
		default:
			body, captured := bodies[answer]
			if !captured {
				t.Errorf("the compare of deploy %s with merge %s answers %q, which no captured answer holds", base, head, answer)
			}
			if answer == answerNotAvailable {
				w.WriteHeader(http.StatusUnprocessableEntity)
			}
			_, _ = w.Write(body)
		}
	})
	return answers
}

func (a *compareAnswers) answer(deploy, merge, fixture string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.answers[[2]string{deploy, merge}] = fixture
}

func (a *compareAnswers) calls() (total, most int) {
	a.mu.Lock()
	defer a.mu.Unlock()
	for _, n := range a.asked {
		total += n
		most = max(most, n)
	}
	return total, most
}

func commitNumbered(n int) string { return fmt.Sprintf("%040x", n) }

type commitReads struct {
	mu   sync.Mutex
	read map[[2]string]int
}

func newCommitReads(fake *fakeGitHub) *commitReads {
	reads := &commitReads{read: map[[2]string]int{}}
	fake.handle("GET /repos/{owner}/{repo}/commits/{sha}", func(w http.ResponseWriter, r *http.Request) {
		reads.mu.Lock()
		reads.read[[2]string{r.PathValue("owner") + "/" + r.PathValue("repo"), r.PathValue("sha")}]++
		reads.mu.Unlock()
		_, _ = io.WriteString(w, r.PathValue("sha"))
	})
	return reads
}

func (c *commitReads) reads(repo, commit string) (reads, total int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, n := range c.read {
		total += n
	}
	return c.read[[2]string{repo, commit}], total
}

type attributionRig struct {
	ctx      context.Context
	pool     *store.Pool
	compares *compareAnswers
	commits  *commitReads
	r        *Reconcile
}

func newAttributionRig(t *testing.T) *attributionRig {
	pool, ctx := deliveryTestPool(t)
	seedDeliverySettings(t, ctx, pool)
	fake := newFakeGitHub(t)
	return &attributionRig{
		ctx: ctx, pool: pool, compares: newCompareAnswers(t, fake), commits: newCommitReads(fake),
		r: NewReconcile(pool, fake.newTestClient(), events.NewBroker(), NewAttributor()),
	}
}

func (rig *attributionRig) merged(t *testing.T, repo string, number int, merge string, merged time.Time) {
	t.Helper()
	created := merged.Add(-time.Hour)
	if err := UpsertPullRequest(rig.ctx, rig.pool, DeliveryPullRequest{
		Repo: repo, Number: number, Title: "feat: a change", URL: fmt.Sprintf("https://github.com/%s/pull/%d", repo, number),
		Author: "octocat", CreatedAt: &created, MergedAt: &merged, MergeCommitSHA: new(merge),
	}); err != nil {
		t.Fatalf("store %s#%d: %v", repo, number, err)
	}
}

func (rig *attributionRig) reopened(t *testing.T, repo string, number int, at time.Time) {
	t.Helper()
	if err := UpsertPullRequestHead(rig.ctx, rig.pool, nil, PullRequestHead{
		Repo: repo, Number: number, HeadSHA: commitNumbered(100), HeadRef: "change", BaseRef: "main", State: "open",
		Title: "feat: a change", URL: fmt.Sprintf("https://github.com/%s/pull/%d", repo, number),
		EventAt: &at, FromEvent: true, Reopened: true,
	}); err != nil {
		t.Fatalf("reopen %s#%d: %v", repo, number, err)
	}
}

func (rig *attributionRig) deployed(t *testing.T, repo, program, commit string, deployedAt time.Time) int64 {
	t.Helper()
	var id int64
	if err := rig.pool.QueryRow(rig.ctx, `insert into deploys (repo, program, commit_sha, deployed_at, source, url, recorded_by)
		values ($1, $2, $3, $4, 'route', '', '{"kind":"system","id":"test"}') returning id`, repo, program, commit, deployedAt).Scan(&id); err != nil {
		t.Fatalf("store the deploy of %s at %s: %v", repo, commit, err)
	}
	return id
}

func (rig *attributionRig) pass(t *testing.T) {
	t.Helper()
	if err := rig.r.reconcileDeployAttribution(rig.ctx); err != nil {
		t.Fatalf("the attribution pass: %v", err)
	}
}

func (rig *attributionRig) deployOf(t *testing.T, repo string, number int) int64 {
	t.Helper()
	var deploy int64
	err := rig.pool.QueryRow(rig.ctx, `select coalesce((select deploy_id from pull_request_deploys where repo = lower($1) and number = $2), 0)`, repo, number).Scan(&deploy)
	if err != nil {
		t.Fatal(err)
	}
	return deploy
}

func (rig *attributionRig) statusOf(t *testing.T, repo string, number int) DeployedStatus {
	t.Helper()
	prs, err := ListPullRequestsInWindow(rig.ctx, rig.pool, time.Unix(0, 0), time.Now())
	if err != nil {
		t.Fatal(err)
	}
	deployedRepos, err := ReadDeployedRepositories(rig.ctx, rig.pool)
	if err != nil {
		t.Fatal(err)
	}
	for _, pr := range prs {
		if pr.Repo == repo && pr.Number == number {
			return ComputeDeployedStatus(pr, "acme/widgets", deployedRepos)
		}
	}
	t.Fatalf("%s#%d is not listed", repo, number)
	return ""
}

func TestAPullRequestOfEitherRepositoryIsDeployedWhenTheDeployedCommitContainsItsMerge(t *testing.T) {
	t.Parallel()
	rig := newAttributionRig(t)
	merged := time.Now().Add(-48 * time.Hour)
	rig.merged(t, "acme/widgets", 1, commitNumbered(101), merged)
	rig.merged(t, "acme/legion", 2, commitNumbered(102), merged)
	widgets := rig.deployed(t, "acme/widgets", "renderer", commitNumbered(1), merged.Add(time.Hour))
	legion := rig.deployed(t, "acme/legion", "daemon", commitNumbered(2), merged.Add(time.Hour))
	rig.compares.answer(commitNumbered(1), commitNumbered(101), answerBehind)
	rig.compares.answer(commitNumbered(2), commitNumbered(102), answerIdentical)
	for _, repo := range []string{"acme/widgets", "acme/legion"} {
		if status := rig.statusOf(t, repo, map[string]int{"acme/widgets": 1, "acme/legion": 2}[repo]); status != DeployedStatusWaiting {
			t.Fatalf("before the pass, %s's pull request is %q, want waiting", repo, status)
		}
	}
	rig.pass(t)
	if got := rig.deployOf(t, "acme/widgets", 1); got != widgets {
		t.Errorf("acme/widgets#1 is deployed by %d, want %d, whose commit holds its merge (behind)", got, widgets)
	}
	if got := rig.deployOf(t, "acme/legion", 2); got != legion {
		t.Errorf("acme/legion#2 is deployed by %d, want %d, whose commit is its merge (identical)", got, legion)
	}
	if status := rig.statusOf(t, "acme/legion", 2); status != DeployedStatusDeployed {
		t.Errorf("acme/legion#2 is %q, want deployed: a repository with deploys is tracked", status)
	}
}

// TestAPullRequestThatMergesAgainTakesNoDeployOfItsFirstMerge: a pass has found the deploy that holds
// a pull request's merge. Before it stores that, the pull request is opened again and merged at another
// commit. The pass then stores nothing, and the next one finds the deploy that holds the second merge.
func TestAPullRequestThatMergesAgainTakesNoDeployOfItsFirstMerge(t *testing.T) {
	t.Parallel()
	rig := newAttributionRig(t)
	merged := time.Now().Add(-48 * time.Hour)
	rig.merged(t, "acme/widgets", 1, commitNumbered(101), merged)
	ofFirst := rig.deployed(t, "acme/widgets", "renderer", commitNumbered(1), merged.Add(time.Hour))
	listed, err := listUnattributedPullRequests(rig.ctx, rig.pool, attributionPassPullRequests)
	if err != nil || len(listed) != 1 {
		t.Fatalf("the pass lists %v (%v), want acme/widgets#1 alone", listed, err)
	}

	rig.reopened(t, "acme/widgets", 1, merged.Add(90*time.Minute))
	rig.merged(t, "acme/widgets", 1, commitNumbered(102), merged.Add(2*time.Hour))
	if stored, err := attributePullRequest(rig.ctx, rig.pool, listed[0], ofFirst); err != nil || stored {
		t.Errorf("the pass stored the deploy of the first merge: %t (%v), want that it stores nothing", stored, err)
	}
	if got := rig.shownDeploys(t)["acme/widgets"]; got != 0 {
		t.Errorf("the second merge shows the deploy %d of the first, want none", got)
	}

	ofSecond := rig.deployed(t, "acme/widgets", "renderer", commitNumbered(2), merged.Add(3*time.Hour))
	rig.compares.answer(commitNumbered(2), commitNumbered(102), answerBehind)
	rig.pass(t)
	if got := rig.shownDeploys(t)["acme/widgets"]; got != ofSecond {
		t.Errorf("after the next pass the pull request shows the deploy %d, want %d, whose commit holds the second merge (%d holds the first)", got, ofSecond, ofFirst)
	}
}

// TestASecondMergeStoredBeforeItsReopenKeepsNoDeployOfTheFirst: a pull request stands under two
// spellings of its repository, both with the deploy that holds its merge, and its issue has the event of
// that deploy. The same merge stored again changes nothing. Then its second merge is stored, and the
// reopen that came before it only after that. No row shows the first merge's deploy any more. The next
// pass finds the deploy that holds the second merge, and the issue gets the event of that one too.
func TestASecondMergeStoredBeforeItsReopenKeepsNoDeployOfTheFirst(t *testing.T) {
	t.Parallel()
	rig := newAttributionRig(t)
	seedDeployedIssues(t, rig.ctx, rig.pool)
	settings, err := GetSettings(rig.ctx, rig.pool)
	if err != nil {
		t.Fatal(err)
	}
	const firstRun, secondRun = "900", "901"
	merged := time.Now().Add(-48 * time.Hour)
	stored := func(commit int, at time.Time) {
		t.Helper()
		created, issue := merged.Add(-time.Hour), deployedIssue
		if err := UpsertPullRequest(rig.ctx, rig.pool, DeliveryPullRequest{
			Repo: "acme/widgets", Number: 1, Title: "feat: a change", URL: "https://github.com/acme/widgets/pull/1",
			Author: "octocat", CreatedAt: &created, MergedAt: &at, MergeCommitSHA: new(commitNumbered(commit)), IssueKey: &issue,
		}); err != nil {
			t.Fatalf("store the merge at commit %d: %v", commit, err)
		}
	}
	deployed := func(commit int, at time.Time, run string) int64 {
		t.Helper()
		id := rig.deployed(t, "acme/widgets", "renderer", commitNumbered(commit), at)
		if _, err := rig.pool.Exec(rig.ctx, `update deploys set run_id = $2::text::bigint where id = $1`, id, run); err != nil {
			t.Fatalf("give the deploy %d its run %s: %v", id, run, err)
		}
		return id
	}
	requireEvents := func(when string, want ...string) {
		t.Helper()
		if _, err := RecordDeployedEvents(rig.ctx, rig.pool, settings, events.NewBroker()); err != nil {
			t.Fatalf("%s: record the deployed events: %v", when, err)
		}
		var runs []string
		for _, event := range deployedEvents(t, rig.ctx, rig.pool, deployedIssue) {
			runs = append(runs, string(event.Payload["run_id"]))
		}
		if !slices.Equal(runs, want) {
			t.Errorf("%s: %s has the deployed events of the runs %v, want %v", when, deployedIssue, runs, want)
		}
	}
	requireShown := func(when string, want map[string]int64) {
		t.Helper()
		if shown := rig.shownDeploys(t); !maps.Equal(shown, want) {
			t.Errorf("%s: the pull request shows the deploys %v, want %v", when, shown, want)
		}
	}

	stored(101, merged)
	rig.merged(t, "Acme/Widgets", 1, commitNumbered(101), merged)
	ofFirst := deployed(1, merged.Add(time.Hour), firstRun)
	rig.compares.answer(commitNumbered(1), commitNumbered(101), answerBehind)
	rig.pass(t)
	requireEvents("after the first deploy", firstRun)
	stored(101, merged)
	requireShown("once the first merge is stored again", map[string]int64{"acme/widgets": ofFirst, "Acme/Widgets": ofFirst})
	requireEvents("once the first merge is stored again", firstRun)

	stored(102, merged.Add(2*time.Hour))
	requireShown("once the second merge is stored", map[string]int64{"acme/widgets": 0, "Acme/Widgets": 0})
	if kept := rig.deployOf(t, "acme/widgets", 1); kept != 0 {
		t.Errorf("once the second merge is stored the kept table holds the deploy %d, want none", kept)
	}
	requireEvents("once the second merge is stored", firstRun)

	rig.reopened(t, "acme/widgets", 1, merged.Add(90*time.Minute))
	ofSecond := deployed(2, merged.Add(3*time.Hour), secondRun)
	rig.compares.answer(commitNumbered(2), commitNumbered(102), answerBehind)
	rig.pass(t)
	requireShown("after the late reopen and the next pass", map[string]int64{"acme/widgets": ofSecond})
	requireEvents("after the late reopen and the next pass", firstRun, secondRun)
}

func TestAPullRequestIsNotDeployedByACommitThatDoesNotContainItsMergeWhateverTheTimes(t *testing.T) {
	t.Parallel()
	rig := newAttributionRig(t)
	merged := time.Now().Add(-48 * time.Hour)
	rig.merged(t, "acme/widgets", 1, commitNumbered(101), merged)
	rig.deployed(t, "acme/widgets", "renderer", commitNumbered(1), merged.Add(time.Hour))
	rig.compares.answer(commitNumbered(1), commitNumbered(101), answerAhead)
	rig.pass(t)
	if got := rig.deployOf(t, "acme/widgets", 1); got != 0 {
		t.Fatalf("acme/widgets#1 is deployed by %d, a deploy after its merge whose commit does not hold it", got)
	}
	if status := rig.statusOf(t, "acme/widgets", 1); status != DeployedStatusWaiting {
		t.Fatalf("acme/widgets#1 is %q, want waiting", status)
	}
	holder := rig.deployed(t, "acme/widgets", "renderer", commitNumbered(3), merged.Add(2*time.Hour))
	rig.compares.answer(commitNumbered(3), commitNumbered(101), answerBehind)
	rig.pass(t)
	if got := rig.deployOf(t, "acme/widgets", 1); got != holder {
		t.Fatalf("acme/widgets#1 is deployed by %d, want %d, the first deploy whose commit holds its merge", got, holder)
	}
}

func TestARollbackDeploysNoPullRequestAgain(t *testing.T) {
	t.Parallel()
	rig := newAttributionRig(t)
	merged := time.Now().Add(-48 * time.Hour)
	rig.merged(t, "acme/widgets", 1, commitNumbered(101), merged)
	first := rig.deployed(t, "acme/widgets", "renderer", commitNumbered(1), merged.Add(time.Hour))
	rig.compares.answer(commitNumbered(1), commitNumbered(101), answerBehind)
	rig.pass(t)
	if got := rig.deployOf(t, "acme/widgets", 1); got != first {
		t.Fatalf("acme/widgets#1 is deployed by %d, want %d", got, first)
	}
	rig.merged(t, "acme/widgets", 2, commitNumbered(102), merged.Add(2*time.Hour))
	rig.deployed(t, "acme/widgets", "renderer", commitNumbered(0), merged.Add(3*time.Hour))
	again := rig.deployed(t, "acme/widgets", "renderer", commitNumbered(4), merged.Add(4*time.Hour))
	rig.compares.answer(commitNumbered(0), commitNumbered(102), answerAhead)
	rig.compares.answer(commitNumbered(1), commitNumbered(102), answerAhead)
	rig.compares.answer(commitNumbered(4), commitNumbered(102), answerBehind)
	rig.pass(t)
	if got := rig.deployOf(t, "acme/widgets", 1); got != first {
		t.Errorf("after the rollback acme/widgets#1 is deployed by %d, want %d still", got, first)
	}
	if got := rig.deployOf(t, "acme/widgets", 2); got != again {
		t.Errorf("acme/widgets#2 is deployed by %d, want %d, the deploy after the rollback that holds it", got, again)
	}
	if _, most := rig.compares.calls(); most > 1 {
		t.Errorf("a pair was asked %d times, want once", most)
	}
}

func TestADivergedDeployHoldsNoMergeOfTheOtherSide(t *testing.T) {
	t.Parallel()
	rig := newAttributionRig(t)
	merged := time.Now().Add(-48 * time.Hour)
	rig.merged(t, "acme/widgets", 1, commitNumbered(101), merged)
	rig.deployed(t, "acme/widgets", "renderer", commitNumbered(1), merged.Add(time.Hour))
	rig.compares.answer(commitNumbered(1), commitNumbered(101), answerDiverged)
	rig.pass(t)
	if got := rig.deployOf(t, "acme/widgets", 1); got != 0 {
		t.Fatalf("acme/widgets#1 is deployed by %d, a deploy that diverged from its merge", got)
	}
}

func TestAPullRequestIsAskedAboutOnceForEachDeployAndThenAnsweredFromTheStore(t *testing.T) {
	t.Parallel()
	rig := newAttributionRig(t)
	merged := time.Now().Add(-48 * time.Hour)
	rig.merged(t, "acme/widgets", 1, commitNumbered(101), merged)
	rig.deployed(t, "acme/widgets", "renderer", commitNumbered(1), merged.Add(time.Hour))
	rig.compares.answer(commitNumbered(1), commitNumbered(101), answerAhead)
	rig.pass(t)
	if total, _ := rig.compares.calls(); total != 1 {
		t.Fatalf("the first pass made %d calls, want 1", total)
	}
	rig.pass(t)
	if total, _ := rig.compares.calls(); total != 1 {
		t.Fatalf("a pass with no new deploy made %d more calls, want none: the answer is stored", total-1)
	}
	holder := rig.deployed(t, "acme/widgets", "renderer", commitNumbered(2), merged.Add(2*time.Hour))
	rig.compares.answer(commitNumbered(2), commitNumbered(101), answerBehind)
	rig.pass(t)
	if total, most := rig.compares.calls(); total != 2 || most != 1 {
		t.Fatalf("after the new deploy the passes made %d calls, the most for one pair %d: want 2, each pair once", total, most)
	}
	if got := rig.deployOf(t, "acme/widgets", 1); got != holder {
		t.Fatalf("acme/widgets#1 is deployed by %d, want %d", got, holder)
	}
}

func TestAnAttributionPassSpendsAtMostItsCallAllowance(t *testing.T) {
	t.Parallel()
	rig := newAttributionRig(t)
	merged := time.Now().Add(-48 * time.Hour)
	for i := range 3 {
		rig.deployed(t, "acme/widgets", "renderer", commitNumbered(i+1), merged.Add(time.Duration(i+1)*time.Hour))
	}
	for number := 1; number <= 100; number++ {
		rig.merged(t, "acme/widgets", number, commitNumbered(1000+number), merged.Add(time.Duration(number)*time.Second))
		rig.compares.answer(commitNumbered(1), commitNumbered(1000+number), answerAhead)
		rig.compares.answer(commitNumbered(2), commitNumbered(1000+number), answerDiverged)
		rig.compares.answer(commitNumbered(3), commitNumbered(1000+number), answerBehind)
	}
	before := 0
	for pass, want := range []int{100, 100, 100, 0} {
		rig.pass(t)
		total, most := rig.compares.calls()
		if total-before != want || most > 1 {
			t.Fatalf("pass %d made %d calls, the most for one pair %d: want %d, each pair once", pass+1, total-before, most, want)
		}
		before = total
	}
	var attributed int
	if err := rig.pool.QueryRow(rig.ctx, `select count(*) from pull_request_deploys`).Scan(&attributed); err != nil || attributed != 100 {
		t.Fatalf("%d pull requests are attributed, %v: want all 100", attributed, err)
	}
}

func TestADeployMadeBeforeTheMergeIsNeverAsked(t *testing.T) {
	t.Parallel()
	rig := newAttributionRig(t)
	merged := time.Now().Add(-48 * time.Hour)
	merge := commitNumbered(1001)
	rig.merged(t, "acme/widgets", 1, merge, merged)
	const before = 150
	if _, err := rig.pool.Exec(rig.ctx, `insert into deploys (repo, program, commit_sha, deployed_at, source, url, recorded_by)
		select 'acme/widgets', 'renderer', lpad(to_hex(n), 40, '0'), $1::timestamptz - n * interval '1 minute', 'route', '',
			'{"kind":"system","id":"test"}'
		from generate_series(1, $2::int) n`, merged, before); err != nil {
		t.Fatalf("store the deploys deployed before the merge: %v", err)
	}
	for n := 1; n <= before; n++ {
		rig.compares.answer(commitNumbered(n), merge, answerAhead)
	}
	holder := rig.deployed(t, "acme/widgets", "renderer", commitNumbered(500), merged.Add(time.Hour))
	rig.compares.answer(commitNumbered(500), merge, answerBehind)
	rig.pass(t)
	if total, _ := rig.compares.calls(); total != 1 {
		t.Fatalf("the pass made %d calls, want 1: a deploy deployed before the merge is no candidate", total)
	}
	if got := rig.deployOf(t, "acme/widgets", 1); got != holder {
		t.Fatalf("acme/widgets#1 is deployed by %d, want %d, the first deploy after its merge that holds it", got, holder)
	}
}

func TestAHoldUnknownLeavesThePullRequestListed(t *testing.T) {
	t.Parallel()
	rig := newAttributionRig(t)
	merged := time.Now().Add(-48 * time.Hour)
	rig.merged(t, "acme/widgets", 1, commitNumbered(101), merged)
	first := rig.deployed(t, "acme/widgets", "renderer", commitNumbered(1), merged.Add(time.Hour))
	rig.deployed(t, "acme/widgets", "renderer", commitNumbered(2), merged.Add(2*time.Hour))
	rig.compares.answer(commitNumbered(1), commitNumbered(101), answerFails)
	rig.compares.answer(commitNumbered(2), commitNumbered(101), answerBehind)
	rig.pass(t)
	if got := rig.deployOf(t, "acme/widgets", 1); got != 0 {
		t.Fatalf("acme/widgets#1 is deployed by %d while GitHub could not say whether the first deploy holds it", got)
	}
	pending, err := listUnattributedPullRequests(rig.ctx, rig.pool, attributionPassPullRequests)
	if err != nil || len(pending) != 1 {
		t.Fatalf("the pull requests left to attribute are %+v, %v: want acme/widgets#1", pending, err)
	}
	rig.compares.answer(commitNumbered(1), commitNumbered(101), answerBehind)
	rig.pass(t)
	if got := rig.deployOf(t, "acme/widgets", 1); got != first {
		t.Fatalf("acme/widgets#1 is deployed by %d, want %d, the first deploy that holds its merge", got, first)
	}
}

func TestAnUnreadableRepositoryCostsOneCallAPassAndTheOthersAreStillAttributed(t *testing.T) {
	t.Parallel()
	rig := newAttributionRig(t)
	merged := time.Now().Add(-48 * time.Hour)
	unreadable := attributionPassCalls + 1
	rig.deployed(t, "acme/gadgets", "renderer", commitNumbered(1), merged.Add(time.Hour))
	for number := 1; number <= unreadable; number++ {
		rig.merged(t, "acme/gadgets", number, commitNumbered(1000+number), merged.Add(time.Duration(number)*time.Second))
		rig.compares.answer(commitNumbered(1), commitNumbered(1000+number), answerFails)
	}
	rig.merged(t, "acme/widgets", 1, commitNumbered(2001), merged.Add(time.Hour))
	holder := rig.deployed(t, "acme/widgets", "renderer", commitNumbered(2), merged.Add(2*time.Hour))
	rig.compares.answer(commitNumbered(2), commitNumbered(2001), answerBehind)
	before := 0
	for pass, want := range []int{2, 1} {
		rig.pass(t)
		total, _ := rig.compares.calls()
		if total-before != want {
			t.Fatalf("pass %d made %d calls, want %d: one for acme/gadgets, which GitHub cannot answer for, and one for each other pull request it can attribute", pass+1, total-before, want)
		}
		before = total
		if got := rig.deployOf(t, "acme/widgets", 1); got != holder {
			t.Fatalf("after pass %d acme/widgets#1 is deployed by %d, want %d", pass+1, got, holder)
		}
		pending, err := listUnattributedPullRequests(rig.ctx, rig.pool, attributionPassPullRequests)
		if err != nil || len(pending) != unreadable {
			t.Fatalf("after pass %d the pull requests left to attribute number %d, %v: want acme/gadgets's %d", pass+1, len(pending), err, unreadable)
		}
	}
}
