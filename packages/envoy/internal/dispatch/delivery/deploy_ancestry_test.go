package delivery

import (
	"context"
	"errors"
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
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/testwait"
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
	rig.mergedOf(t, repo, number, merge, merged, nil)
}

func (rig *attributionRig) mergedOf(t *testing.T, repo string, number int, merge string, merged time.Time, issue *string) {
	t.Helper()
	if err := UpsertPullRequest(rig.ctx, rig.pool, rowOfMerge(repo, number, merge, merged, issue)); err != nil {
		t.Fatalf("store %s#%d: %v", repo, number, err)
	}
}

func rowOfMerge(repo string, number int, merge string, merged time.Time, issue *string) DeliveryPullRequest {
	var commit *string
	if merge != "" {
		commit = &merge
	}
	created := merged.Add(-time.Hour)
	return DeliveryPullRequest{
		Repo: repo, Number: number, Title: "feat: a change", URL: fmt.Sprintf("https://github.com/%s/pull/%d", repo, number),
		Author: "octocat", CreatedAt: &created, MergedAt: &merged, MergeCommitSHA: commit, IssueKey: issue,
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

func (rig *attributionRig) deployedBy(t *testing.T, commit string, deployedAt time.Time, run string) int64 {
	t.Helper()
	id := rig.deployed(t, "acme/widgets", "renderer", commit, deployedAt)
	if _, err := rig.pool.Exec(rig.ctx, `update deploys set run_id = $2::text::bigint where id = $1`, id, run); err != nil {
		t.Fatalf("give the deploy %d its run %s: %v", id, run, err)
	}
	return id
}

func (rig *attributionRig) eventRuns(t *testing.T) []string {
	t.Helper()
	settings, err := GetSettings(rig.ctx, rig.pool)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := RecordDeployedEvents(rig.ctx, rig.pool, settings, events.NewBroker()); err != nil {
		t.Fatalf("record the deployed events: %v", err)
	}
	return rig.runsOf(t, deployedIssue)
}

func (rig *attributionRig) runsOf(t *testing.T, issue string) []string {
	t.Helper()
	var runs []string
	for _, event := range deployedEvents(t, rig.ctx, rig.pool, issue) {
		runs = append(runs, string(event.Payload["run_id"]))
	}
	return runs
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

// TestASecondMergeStoredBeforeItsReopenKeepsNoDeployOfTheFirst: a pull request has a row for each spelling
// of its repository, each with the deploy that holds its merge, and its issue has the event of that deploy.
// The same merge stored again changes nothing. Then its second merge is stored, and the reopen that came
// before it only after that. From the first write of the second merge on, no row shows the first merge's
// deploy, no pass looks for it, and a pass that had found it stores nothing. The next deploy holds the
// second merge: each row shows it, and the issue gets its event. A late write of the first merge then
// changes neither.
func TestASecondMergeStoredBeforeItsReopenKeepsNoDeployOfTheFirst(t *testing.T) {
	t.Parallel()
	const ofIssue, other = "acme/widgets", "Acme/Widgets"
	for name, tc := range map[string]struct {
		first, second, kept []string
		bothOfIssue         bool
	}{
		"both rows are of the issue":                {first: []string{ofIssue, other}, second: []string{other, ofIssue}, kept: []string{ofIssue, other}, bothOfIssue: true},
		"only the row of the issue is stored again": {first: []string{ofIssue, other}, second: []string{ofIssue}, kept: []string{ofIssue}},
		"the other row is stored again first":       {first: []string{ofIssue, other}, second: []string{other, ofIssue}, kept: []string{ofIssue, other}},
		"the other row is new":                      {first: []string{ofIssue}, second: []string{other, ofIssue}, kept: []string{ofIssue, other}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := newAttributionRig(t)
			seedDeployedIssues(t, rig.ctx, rig.pool)
			merged := time.Now().Add(-48 * time.Hour)
			stored := func(repo string, commit int, at time.Time) {
				t.Helper()
				issue := new(deployedIssue)
				if repo == other && !tc.bothOfIssue {
					issue = nil
				}
				rig.mergedOf(t, repo, 1, commitNumbered(commit), at, issue)
			}
			require := func(when string, rows []string, deploy int64, runs ...string) {
				t.Helper()
				want := map[string]int64{}
				for _, repo := range rows {
					want[repo] = deploy
				}
				if shown := rig.shownDeploys(t); !maps.Equal(shown, want) {
					t.Errorf("%s: the pull request shows the deploys %v, want %v", when, shown, want)
				}
				if kept := rig.deployOf(t, ofIssue, 1); kept != deploy {
					t.Errorf("%s: the kept table holds the deploy %d, want %d", when, kept, deploy)
				}
				if got := rig.eventRuns(t); !slices.Equal(got, runs) {
					t.Errorf("%s: %s has the deployed events of the runs %v, want %v", when, deployedIssue, got, runs)
				}
			}

			for _, repo := range tc.first {
				stored(repo, 101, merged)
			}
			ofFirst := rig.deployedBy(t, commitNumbered(1), merged.Add(time.Hour), "900")
			rig.compares.answer(commitNumbered(1), commitNumbered(101), answerBehind)
			rig.pass(t)
			for _, repo := range tc.first {
				stored(repo, 101, merged)
			}
			require("once the first merge is stored again", tc.first, ofFirst, "900")

			rows := slices.Clone(tc.first)
			for _, repo := range tc.second {
				stored(repo, 102, merged.Add(2*time.Hour))
				if !slices.Contains(rows, repo) {
					rows = append(rows, repo)
				}
				when := "once the second merge is stored as " + repo
				require(when, rows, 0, "900")
				listed, err := listUnattributedPullRequests(rig.ctx, rig.pool, attributionPassPullRequests)
				if err != nil {
					t.Fatal(err)
				}
				for _, pr := range listed {
					if pr.merge != commitNumbered(102) {
						t.Errorf("%s: the pass's list holds %s#%d with the first merge", when, pr.repo, pr.number)
					}
				}
				if stored, err := attributePullRequest(rig.ctx, rig.pool, unattributedPullRequest{
					repo: ofIssue, number: 1, merge: commitNumbered(101), mergedAt: merged,
				}, ofFirst); err != nil || stored {
					t.Errorf("%s: a pass stored the deploy that it had found for the first merge: %t (%v), want that it stores nothing", when, stored, err)
				}
				rig.pass(t)
				require(when+" and a pass ran", rows, 0, "900")
			}

			rig.reopened(t, ofIssue, 1, merged.Add(90*time.Minute))
			ofSecond := rig.deployedBy(t, commitNumbered(2), merged.Add(3*time.Hour), "901")
			rig.compares.answer(commitNumbered(2), commitNumbered(102), answerBehind)
			rig.pass(t)
			require("after the late reopen and the next deploy", tc.kept, ofSecond, "900", "901")

			stored(other, 101, merged)
			rig.pass(t)
			require("after a late write of the first merge", []string{ofIssue, other}, ofSecond, "900", "901")
		})
	}
}

// TestADeployListedBeforeASecondMergeWritesNoEvent: the second merge is stored between the list of the
// pull requests whose deploy has no event yet and the write of that event. The write records nothing before
// the second merge has a deploy, and the event of that deploy once it has one, also where another server has
// recorded the event of the first merge's deploy in that time.
func TestADeployListedBeforeASecondMergeWritesNoEvent(t *testing.T) {
	t.Parallel()
	for name, recorded := range map[string][]string{
		"no one has recorded the event":         nil,
		"another server has recorded the event": {"900"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := newAttributionRig(t)
			seedDeployedIssues(t, rig.ctx, rig.pool)
			merged := time.Now().Add(-48 * time.Hour)
			rig.mergedOf(t, "acme/widgets", 1, commitNumbered(101), merged, new(deployedIssue))
			rig.deployedBy(t, commitNumbered(1), merged.Add(time.Hour), "900")
			rig.compares.answer(commitNumbered(1), commitNumbered(101), answerBehind)
			rig.pass(t)
			listed, err := listUnrecordedShipped(rig.ctx, rig.pool, "acme/widgets")
			if err != nil || len(listed) != 1 {
				t.Fatalf("the pull requests without the event of their deploy are %v (%v), want acme/widgets#1 alone", listed, err)
			}
			if recorded != nil {
				rig.eventRuns(t)
			}

			rig.mergedOf(t, "acme/widgets", 1, commitNumbered(102), merged.Add(2*time.Hour), new(deployedIssue))
			if wrote, err := recordDeployedEvent(rig.ctx, rig.pool, events.NewBroker(), listed[0]); err != nil || wrote {
				t.Errorf("the write recorded the event of the first merge's deploy: %t (%v), want that it records nothing", wrote, err)
			}
			if got := rig.eventRuns(t); !slices.Equal(got, recorded) {
				t.Errorf("%s has the deployed events of the runs %v before the next deploy, want %v", deployedIssue, got, recorded)
			}

			rig.deployedBy(t, commitNumbered(2), merged.Add(3*time.Hour), "901")
			rig.compares.answer(commitNumbered(2), commitNumbered(102), answerBehind)
			rig.pass(t)
			if wrote, err := recordDeployedEvent(rig.ctx, rig.pool, events.NewBroker(), listed[0]); err != nil || !wrote {
				t.Errorf("beside the second merge's deploy the write recorded an event: %t (%v), want that it records that deploy's", wrote, err)
			}
			if got, want := rig.eventRuns(t), append(recorded, "901"); !slices.Equal(got, want) {
				t.Errorf("%s has the deployed events of the runs %v after the next deploy, want %v", deployedIssue, got, want)
			}
		})
	}
}

// TestAnEventWhoseDeployChangesBeforeItsMarkIsNotWritten: the write of a deploy's event has read the deploy
// and waits for the pull request's row. The write that holds the row gives the pull request another deploy,
// so the first deploy's event is not stored. The next pass stores the event of the deploy that the pull
// request has.
func TestAnEventWhoseDeployChangesBeforeItsMarkIsNotWritten(t *testing.T) {
	t.Parallel()
	rig := newAttributionRig(t)
	seedDeployedIssues(t, rig.ctx, rig.pool)
	merged := time.Now().Add(-48 * time.Hour)
	rig.mergedOf(t, "acme/widgets", 1, commitNumbered(101), merged, new(deployedIssue))
	rig.deployedBy(t, commitNumbered(1), merged.Add(time.Hour), "900")
	rig.compares.answer(commitNumbered(1), commitNumbered(101), answerBehind)
	rig.pass(t)
	listed, err := listUnrecordedShipped(rig.ctx, rig.pool, "acme/widgets")
	if err != nil || len(listed) != 1 {
		t.Fatalf("the pull requests without the event of their deploy are %v (%v), want acme/widgets#1 alone", listed, err)
	}
	another := rig.deployedBy(t, commitNumbered(2), merged.Add(2*time.Hour), "901")

	change, err := rig.pool.Begin(rig.ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = change.Rollback(rig.ctx) }()
	if _, err := change.Exec(rig.ctx, `update delivery_pull_requests set deploy_id = $1 where repo = 'acme/widgets' and number = 1`, another); err != nil {
		t.Fatalf("give the pull request another deploy: %v", err)
	}
	writer, pid := oneConnectionPool(t, rig.pool)
	var wrote bool
	written := make(chan error, 1)
	go func() {
		var err error
		wrote, err = recordDeployedEvent(rig.ctx, writer, events.NewBroker(), listed[0])
		written <- err
	}()
	if err, early := storetest.WaitForQueuedBehind(t, change, pid, written); early {
		t.Fatalf("the event's write ended (%v) while another write held the pull request's row", err)
	}
	if err := change.Commit(rig.ctx); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "the event's write to end", written); err != nil {
		t.Fatalf("the event's write: %v", err)
	}
	if got := rig.runsOf(t, deployedIssue); wrote || len(got) != 0 {
		t.Errorf("the write recorded an event: %t, and %s has those of the runs %v, want none: the pull request has another deploy now", wrote, deployedIssue, got)
	}
	if got, want := rig.eventRuns(t), []string{"901"}; !slices.Equal(got, want) {
		t.Errorf("after the next pass %s has the deployed events of the runs %v, want %v", deployedIssue, got, want)
	}
}

// TestALastMergeWithoutAKnownCommitChangesNoDeploy: the second merge of two pull requests is stored before
// its commit is known, once without one and once with an empty one. The one that has the first merge's
// deploy keeps it, and no pass looks for a deploy of the other one's first merge. Once the commit is known
// neither has a deploy.
func TestALastMergeWithoutAKnownCommitChangesNoDeploy(t *testing.T) {
	t.Parallel()
	const deployed, waiting = 1, 2
	rig := newAttributionRig(t)
	merged := time.Now().Add(-48 * time.Hour)
	rig.merged(t, "acme/widgets", deployed, commitNumbered(101), merged)
	ofFirst := rig.deployed(t, "acme/widgets", "renderer", commitNumbered(1), merged.Add(time.Hour))
	rig.compares.answer(commitNumbered(1), commitNumbered(101), answerBehind)
	rig.pass(t)
	rig.merged(t, "acme/widgets", waiting, commitNumbered(201), merged)
	for _, step := range []struct {
		when   string
		commit *string
		want   int64
	}{
		{when: "while the commit is not known", want: ofFirst},
		{when: "while the commit is empty", commit: new(""), want: ofFirst},
		{when: "once the commit is known", commit: new(commitNumbered(102))},
	} {
		for _, number := range []int{deployed, waiting} {
			second := rowOfMerge("Acme/Widgets", number, "", merged.Add(2*time.Hour), nil)
			second.MergeCommitSHA = step.commit
			if err := UpsertPullRequest(rig.ctx, rig.pool, second); err != nil {
				t.Fatalf("%s: store the second merge of %d: %v", step.when, number, err)
			}
		}
		if kept := rig.deployOf(t, "acme/widgets", deployed); kept != step.want {
			t.Errorf("%s the kept table holds the deploy %d, want %d", step.when, kept, step.want)
		}
		listed, err := listUnattributedPullRequests(rig.ctx, rig.pool, attributionPassPullRequests)
		if err != nil || len(listed) != 0 {
			t.Errorf("%s the pass's list holds %v (%v), want none: no deploy is as late as the second merge", step.when, listed, err)
		}
	}
}

// TestRowsMergedAtOnceAtTwoCommitsHaveOneMerge: the two rows of a pull request have one time of the merge
// and two commits. In whichever order they were stored, the merge is that of the row whose spelling comes
// first, so the pass lists that row alone. Where that row's commit is not known, it is the other row's.
func TestRowsMergedAtOnceAtTwoCommitsHaveOneMerge(t *testing.T) {
	t.Parallel()
	const first, second = "Acme/Widgets", "acme/widgets"
	rig := newAttributionRig(t)
	merged := time.Now().Add(-48 * time.Hour)
	cases := []struct {
		name    string
		stored  []string
		commits map[string]string
		want    string
	}{
		{"the first spelling is stored first", []string{first, second}, map[string]string{first: commitNumbered(101), second: commitNumbered(201)}, commitNumbered(101)},
		{"the first spelling is stored last", []string{second, first}, map[string]string{first: commitNumbered(102), second: commitNumbered(202)}, commitNumbered(102)},
		{"the first spelling has no commit", []string{first, second}, map[string]string{second: commitNumbered(203)}, commitNumbered(203)},
	}
	for i, tc := range cases {
		for _, repo := range tc.stored {
			rig.merged(t, repo, i+1, tc.commits[repo], merged)
		}
	}
	rig.deployed(t, "acme/widgets", "renderer", commitNumbered(1), merged.Add(time.Hour))
	listed, err := listUnattributedPullRequests(rig.ctx, rig.pool, attributionPassPullRequests)
	if err != nil {
		t.Fatal(err)
	}
	merges := map[int]string{}
	for _, pr := range listed {
		merges[pr.number] += pr.merge
	}
	for i, tc := range cases {
		if got := merges[i+1]; got != tc.want {
			t.Errorf("%s: the pass lists the merge %q, want %q", tc.name, got, tc.want)
		}
	}
}

// TestADeployWithoutItsMergeStaysWhenAMergeIsStored: the release before can keep a deploy without the merge
// that it was found for. No stored merge shows that it is another one's, so the pull request keeps it.
func TestADeployWithoutItsMergeStaysWhenAMergeIsStored(t *testing.T) {
	t.Parallel()
	rig := newAttributionRig(t)
	merged := time.Now().Add(-48 * time.Hour)
	rig.merged(t, "acme/widgets", 1, commitNumbered(101), merged)
	deploy := rig.deployed(t, "acme/widgets", "renderer", commitNumbered(1), merged.Add(time.Hour))
	if _, err := rig.pool.Exec(rig.ctx, `insert into pull_request_deploys (repo, number, merge_sha, deploy_id) values ('acme/widgets', 1, '', $1)`, deploy); err != nil {
		t.Fatalf("keep the deploy as the release before: %v", err)
	}
	rig.merged(t, "acme/widgets", 1, commitNumbered(101), merged)
	if shown, want := rig.shownDeploys(t), map[string]int64{"acme/widgets": deploy}; !maps.Equal(shown, want) {
		t.Errorf("the pull request shows the deploys %v, want %v", shown, want)
	}
}

// TestAWriteWaitsForAPassHoldingNoRowOfThePullRequest: a pass locks a pull request's rows in the order of
// their spellings. Each write that changes both rows waits for the pass's first row and holds none that the
// pass locks next.
func TestAWriteWaitsForAPassHoldingNoRowOfThePullRequest(t *testing.T) {
	t.Parallel()
	const one, other = "acme/widgets", "Acme/Widgets"
	head := func(state string) PullRequestHead {
		return PullRequestHead{
			Repo: one, Number: 1, HeadSHA: commitNumbered(100), HeadRef: "change", BaseRef: "main", State: state,
			Title: "feat: a change", URL: "https://github.com/acme/widgets/pull/1",
		}
	}
	ofAnotherIssue := func(ctx context.Context, pool *store.Pool, _ time.Time) error {
		moved := head("merged")
		moved.IssueKey, moved.AttributionSource, moved.AttributionComplete = new(deployedOtherIssue), string(sourceTitleBody), true
		moved.CheckedAt = new(time.Now())
		return UpsertPullRequestHead(ctx, pool, events.NewBroker(), moved)
	}
	both := func(deploy int64) map[string]int64 { return map[string]int64{one: deploy, other: deploy} }
	for name, tc := range map[string]struct {
		before func(ctx context.Context, pool *store.Pool) error
		write  func(ctx context.Context, pool *store.Pool, merged time.Time) error
		shown  func(deploy int64) map[string]int64
		runs   []string
		also   []string
	}{
		"the second merge": {
			write: func(ctx context.Context, pool *store.Pool, merged time.Time) error {
				return UpsertPullRequest(ctx, pool, rowOfMerge(one, 1, commitNumbered(102), merged.Add(2*time.Hour), new(deployedIssue)))
			},
			shown: func(int64) map[string]int64 { return both(0) },
		},
		"the event of the deploy": {
			write: func(ctx context.Context, pool *store.Pool, _ time.Time) error {
				wrote, err := recordDeployedEvent(ctx, pool, events.NewBroker(), shippedPullRequest{Repo: one, Number: 1, IssueKey: deployedIssue})
				if err == nil && !wrote {
					err = errors.New("the write recorded no event")
				}
				return err
			},
			shown: both, runs: []string{"900"},
		},
		"a head of another issue": {write: ofAnotherIssue, shown: both, also: []string{"900"}},
		"the same head again, with its rows at the former issue": {
			before: func(ctx context.Context, pool *store.Pool) error {
				if err := ofAnotherIssue(ctx, pool, time.Time{}); err != nil {
					return err
				}
				_, err := pool.Exec(ctx, `update delivery_pull_requests set issue_key = $1`, deployedIssue)
				return err
			},
			write: ofAnotherIssue, shown: both, also: []string{"900"},
		},
		"the pull request opens again": {
			write: func(ctx context.Context, pool *store.Pool, merged time.Time) error {
				opened := head("open")
				opened.EventAt, opened.FromEvent, opened.Reopened = new(merged.Add(time.Hour)), true, true
				return UpsertPullRequestHead(ctx, pool, events.NewBroker(), opened)
			},
			shown: func(int64) map[string]int64 { return nil },
		},
		"its stored words are out of date": {
			write: func(ctx context.Context, pool *store.Pool, _ time.Time) error {
				return ForgetAttributionInputs(ctx, pool, one, 1)
			},
			shown: both, runs: []string{"900"},
		},
		"one of its rows is deleted": {
			write: func(ctx context.Context, pool *store.Pool, _ time.Time) error {
				left, err := DeletePullRequest(ctx, pool, DeliverySettings{UpdatedAt: time.Now().Add(time.Hour)}, one, 1, time.Now().Add(time.Hour))
				if err == nil && left {
					err = errors.New("the delete left the row")
				}
				return err
			},
			shown: func(deploy int64) map[string]int64 { return map[string]int64{other: deploy} }, runs: []string{"900"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := newAttributionRig(t)
			seedDeployedIssues(t, rig.ctx, rig.pool)
			merged := time.Now().Add(-48 * time.Hour)
			for _, repo := range []string{one, other} {
				rig.mergedOf(t, repo, 1, commitNumbered(101), merged, new(deployedIssue))
			}
			deploy := rig.deployedBy(t, commitNumbered(1), merged.Add(time.Hour), "900")
			rig.compares.answer(commitNumbered(1), commitNumbered(101), answerBehind)
			rig.pass(t)
			if tc.before != nil {
				if err := tc.before(rig.ctx, rig.pool); err != nil {
					t.Fatalf("store what stands before the write: %v", err)
				}
			}
			if _, err := rig.pool.Exec(rig.ctx, `update delivery_pull_requests set title = title where repo = $1 and number = 1`, other); err != nil {
				t.Fatalf("store the row that the pass locks first behind the other one: %v", err)
			}

			pass, err := rig.pool.Begin(rig.ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = pass.Rollback(rig.ctx) }()
			if _, err := pass.Exec(rig.ctx, `select from delivery_pull_requests where repo = $1 and number = 1 for no key update`, other); err != nil {
				t.Fatalf("lock the row that the pass locks first: %v", err)
			}
			writer, pid := oneConnectionPool(t, rig.pool)
			written := make(chan error, 1)
			go func() { written <- tc.write(rig.ctx, writer, merged) }()
			if err, early := storetest.WaitForQueuedBehind(t, pass, pid, written); early {
				t.Fatalf("the write ended (%v) while the pass held a row that it changes", err)
			}
			if rowLockedByAnother(t, rig.ctx, rig.pool, `select from delivery_pull_requests where repo = $1 and number = 1`, one) {
				t.Error("the write waits for the pass and holds the row that the pass locks next")
			}
			if err := pass.Commit(rig.ctx); err != nil {
				t.Fatal(err)
			}
			if err := testwait.Receive(t, "the write to end", written); err != nil {
				t.Fatalf("the write: %v", err)
			}
			if shown, want := rig.shownDeploys(t), tc.shown(deploy); !maps.Equal(shown, want) {
				t.Errorf("the pull request shows the deploys %v, want %v", shown, want)
			}
			if got := rig.eventRuns(t); !slices.Equal(got, tc.runs) {
				t.Errorf("%s has the deployed events of the runs %v, want %v", deployedIssue, got, tc.runs)
			}
			if got := rig.runsOf(t, deployedOtherIssue); !slices.Equal(got, tc.also) {
				t.Errorf("%s has the deployed events of the runs %v, want %v", deployedOtherIssue, got, tc.also)
			}
		})
	}
}

// TestASettlementAndAWriteOfADeployBothFinish: the settlement of a pull request's item changes both of its stored
// rows. A write of its deploy that begins meanwhile waits for it and holds neither row.
func TestASettlementAndAWriteOfADeployBothFinish(t *testing.T) {
	t.Parallel()
	const one, other = "acme/widgets", "Acme/Widgets"
	merge, merged := commitNumbered(101), time.Now().Add(-48*time.Hour)
	for name, tc := range map[string]struct {
		attributed []string
		write      func(rig *attributionRig, pool *store.Pool, deploy int64) error
	}{
		"the deploy that a pass found": {write: func(rig *attributionRig, pool *store.Pool, deploy int64) error {
			_, err := attributePullRequest(rig.ctx, pool, unattributedPullRequest{repo: one, number: 1, merge: merge, mergedAt: merged}, deploy)
			return err
		}},
		"the deploy of the other row": {attributed: []string{one}, write: func(rig *attributionRig, pool *store.Pool, _ int64) error {
			return takeDeploysOfOtherRows(rig.ctx, pool)
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := newAttributionRig(t)
			seedDeployedIssues(t, rig.ctx, rig.pool)
			for _, repo := range []string{one, other} {
				rig.mergedOf(t, repo, 1, merge, merged, new(deployedIssue))
			}
			deploy := rig.deployedBy(t, commitNumbered(1), merged.Add(time.Hour), "900")
			for _, repo := range tc.attributed {
				rig.leftWithDeploy(t, repo, &deploy)
			}
			settle := func(pool *store.Pool) error {
				return (&store.Store{Pool: pool}).SettleItemClaimMarks(rig.ctx, "")
			}
			if err := settle(rig.pool); err != nil {
				t.Fatal(err)
			}
			if _, err := rig.pool.Exec(rig.ctx, `insert into pull_request_item_claim_marks (repo, number, own_issue_keys) values ($1, 1, array[$2::text])`,
				one, deployedOtherIssue); err != nil {
				t.Fatal(err)
			}

			reader, err := rig.pool.Begin(rig.ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = reader.Rollback(rig.ctx) }()
			if _, err := reader.Exec(rig.ctx, `select from delivery_pull_requests where repo = $1 and number = 1 for no key update`, one); err != nil {
				t.Fatalf("hold one of the rows that the settlement changes: %v", err)
			}
			settler, settlerPID := oneConnectionPool(t, rig.pool)
			settled := make(chan error, 1)
			go func() { settled <- settle(settler) }()
			if err, early := storetest.WaitForQueuedBehind(t, reader, settlerPID, settled); early {
				t.Fatalf("the settlement ended (%v) and changed no stored row", err)
			}
			writer, writerPID := oneConnectionPool(t, rig.pool)
			written := make(chan error, 1)
			go func() { written <- tc.write(rig, writer, deploy) }()
			if err, early := storetest.WaitForQueuedBehindBackend(t, &store.Store{Pool: rig.pool}, settlerPID, writerPID, written); early {
				t.Fatalf("the write ended (%v) beside the open settlement: the two did not meet", err)
			}
			if err := reader.Commit(rig.ctx); err != nil {
				t.Fatal(err)
			}
			requireNotDeadlocked(t, "the settlement", testwait.Receive(t, "the settlement to end", settled))
			requireNotDeadlocked(t, "the write", testwait.Receive(t, "the write to end", written))
			if shown, want := rig.shownDeploys(t), map[string]int64{one: deploy, other: deploy}; !maps.Equal(shown, want) {
				t.Errorf("the pull request shows the deploys %v, want %v", shown, want)
			}
		})
	}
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
