package delivery

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/testwait"
)

func anyQuota() githubrate.QuotaSnapshot { return githubrate.QuotaSnapshot{} }

type pullAnswer struct {
	pull    map[string]any
	commits []any
}

// TestANewHeadsWordsAreReadAfterItsEventIsStored holds GitHub's answer to the reader while a push arrives. The events ask GitHub
// for nothing and do not wait for the reader, which then reads the head that overtook it.
func TestANewHeadsWordsAreReadAfterItsEventIsStored(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		during bool
		again  time.Duration
	}{
		{"the push arrives during the read", true, unreadWordsGap},
		{"GitHub answers with a head from before a push that was stored long ago", false, 15 * time.Minute},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			p := newChangingPull(t, firstSourcePull{title: "Work", branch: "work", commits: []string{"feat: work"}})
			now := time.Now().UTC().Truncate(time.Second)
			if tc.during {
				p.opened = now.Add(-time.Hour)
			}
			p.link(t, p.own, firstSourceURL(unreadRemovalNumber))
			woken := listenConn(t, p.ctx, p.pool, UnreadWordsChannel)

			var answer, served atomic.Pointer[pullAnswer]
			stores := func() { answer.Store(&pullAnswer{p.json(), p.commitsJSON(len(p.commits))}) }
			github, asked := newFakeGitHub(t), make(chan struct{}, 8)
			release := make(chan struct{})
			path := fmt.Sprintf("GET /repos/acme/gadgets/pulls/%d", unreadRemovalNumber)
			github.handle(path, func(w http.ResponseWriter, _ *http.Request) {
				held := answer.Load()
				asked <- struct{}{}
				<-release
				served.Store(held)
				mustEncode(t, w, held.pull)
			})
			github.handle(path+"/commits", func(w http.ResponseWriter, _ *http.Request) { mustEncode(t, w, served.Load().commits) })
			words := NewReconcile(p.pool, github.newTestClient(), nil, NewAttributor()).unreadWords(anyQuota)

			p.event(t, "opened")
			nextNotification(t, woken, "the first head to wake the reader")
			stores()
			if !tc.during {
				p.push(t, "feat: work\n\nDispatch: HIDE-1")
			}
			passed := make(chan time.Time, 1)
			go func() { passed <- words.pass(p.ctx, now) }()
			testwait.Receive(t, "the reader to ask GitHub", asked)
			if tc.during {
				p.push(t, "feat: work\n\nDispatch: HIDE-1")
			}
			nextNotification(t, woken, "the pushed head to wake the reader")
			if got := p.reads.Load(); got != 0 {
				t.Errorf("the two events asked GitHub %d times, want never", got)
			}
			p.requireWords(t, "after the push", itemWordsState{unread: true, due: true})
			stores()
			close(release)
			testwait.Receive(t, "the overtaken pass to end", passed)

			var due time.Time
			if err := p.pool.QueryRow(p.ctx, `select item_claims_retry_after from pull_request_items where repo = $1 and number = $2`,
				p.key.Repo, p.key.Number).Scan(&due); err != nil || !due.Equal(now.Add(tc.again)) {
				t.Fatalf("the overtaken read is due again at %s, %v; want after %s", due, err, tc.again)
			}
			words.pass(p.ctx, due)
			p.requireWords(t, "after the next pass", itemWordsState{readHead: pushedHead})
			p.requireHidden(t, "after the next pass", true)
		})
	}
}

func TestTheReaderOfUnreadWordsStartsWithWhatIsUnread(t *testing.T) {
	t.Parallel()
	p := newChangingPull(t, firstSourcePull{title: "Work", branch: "work", commits: []string{"feat: work"}})
	p.link(t, p.own, firstSourceURL(unreadRemovalNumber))
	p.event(t, "opened")
	ctx, stop := context.WithCancel(p.ctx)
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		p.reconcile.RunUnreadWords(ctx, nil, anyQuota)
	}()
	testwait.Eventually(t, "the words of the stored head to be read", func() bool {
		var read bool
		if err := p.pool.QueryRow(p.ctx, `select own_inputs is not null from pull_request_items where repo = $1 and number = $2`,
			p.key.Repo, p.key.Number).Scan(&read); err != nil {
			t.Fatal(err)
		}
		return read
	})
	stop()
	testwait.Receive(t, "the reader to stop", ended)
}

const standingRefusal = `
	select coalesce(case when item_claims_gone_since <= item_refused_at then item_refusal end, ''),
		coalesce(item_claims_gone_since, 'epoch'), coalesce(item_claims_retry_after, 'epoch'), own_inputs is not null
	from pull_request_items where repo = $1 and number = $2`

// TestARefusedReadKeepsItsReasonAndHoldsNoOtherUp reads one pull request of each kind of refusal, one whose answer never comes and
// one that GitHub gives, in one pass. A server of the release before then ends a refusal and stores one of its own.
func TestARefusedReadKeepsItsReasonAndHoldsNoOtherUp(t *testing.T) {
	t.Parallel()
	rig := newItemProtectionRig(t)
	const closedRepo = "acme/closed"
	const missing, forbidden, cutOff, silent, readable, uninstalled = 1, 2, 3, 4, 5, 6
	now := time.Now().UTC().Truncate(time.Second).Add(time.Minute)
	fake := newFakeGitHub(t)
	fake.answerInstallation(closedRepo, http.StatusNotFound)
	refuses := func(status int) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(status)
			fmt.Fprintf(w, `{"message":%q}`, http.StatusText(status))
		}
	}
	whole := &firstSourcePull{title: "Work", branch: "work", commits: []string{"feat: work"}}
	fake.handle("GET /repos/acme/gadgets/pulls/1", refuses(http.StatusNotFound))
	fake.handle("GET /repos/acme/gadgets/pulls/2", func(w http.ResponseWriter, _ *http.Request) { mustEncode(t, w, firstSourcePullJSON(forbidden, *whole)) })
	fake.handle("GET /repos/acme/gadgets/pulls/2/commits", refuses(http.StatusForbidden))
	long := firstSourcePull{title: "Work", branch: "work", merged: true, commits: slices.Repeat([]string{"feat: work"}, pullRequestCommitsLimit+1)}
	fake.handle("GET /repos/acme/gadgets/pulls/3", func(w http.ResponseWriter, _ *http.Request) { mustEncode(t, w, firstSourcePullJSON(cutOff, long)) })
	fake.handle("GET /repos/acme/gadgets/pulls/3/commits", func(w http.ResponseWriter, _ *http.Request) {
		mustEncode(t, w, firstSourceCommitsJSON(cutOff, long)[1:])
	})
	fake.handle("GET /repos/acme/gadgets/compare/{basehead}", func(w http.ResponseWriter, _ *http.Request) {
		mustEncode(t, w, map[string]any{"commits": []any{}})
	})
	fake.handle("GET /repos/acme/gadgets/pulls/4", func(_ http.ResponseWriter, r *http.Request) { <-r.Context().Done() })
	serveFirstSourcePull(t, fake, readable, whole)
	for repo, numbers := range map[string][]int{gadgetsRepo: {missing, forbidden, cutOff, silent, readable}, closedRepo: {uninstalled}} {
		for _, number := range numbers {
			if err := QueueObservedPullRequest(rig.ctx, rig.pool, repo, number); err != nil {
				t.Fatal(err)
			}
		}
	}
	words := NewReconcile(rig.pool, fake.newTestClient(), nil, NewAttributor()).unreadWords(anyQuota)
	words.readLimit = 3 * time.Second
	words.pass(rig.ctx, now)

	epoch, later := time.Unix(0, 0).UTC(), now.Add(15*time.Minute)
	type state struct {
		refusal     itemRefusal
		since, next time.Time
		read        bool
	}
	requireState := func(when, repo string, number int, want state) {
		t.Helper()
		var got state
		if err := rig.pool.QueryRow(rig.ctx, standingRefusal, repo, number).Scan(&got.refusal, &got.since, &got.next, &got.read); err != nil {
			t.Fatal(err)
		}
		if got.since, got.next = got.since.UTC(), got.next.UTC(); got != want {
			t.Errorf("%s, %s#%d is %+v, want %+v", when, repo, number, got, want)
		}
	}
	for _, tc := range []struct {
		repo   string
		number int
		want   state
	}{
		{gadgetsRepo, missing, state{itemNotFound, now, later, false}},
		{gadgetsRepo, forbidden, state{itemRefused, now, later, false}},
		{gadgetsRepo, cutOff, state{itemCommitsCutOff, now, later, false}},
		{closedRepo, uninstalled, state{itemNotInstalled, now, later, false}},
		{gadgetsRepo, silent, state{"", epoch, later, false}},
		{gadgetsRepo, readable, state{"", epoch, epoch, true}},
	} {
		requireState("after one pass", tc.repo, tc.number, tc.want)
	}

	older := func(statement string, at time.Time) {
		t.Helper()
		if _, err := rig.pool.Exec(rig.ctx, statement, gadgetsRepo, missing, at); err != nil {
			t.Fatal(err)
		}
	}
	older(`update pull_request_items set item_claims_gone_since = null, item_claims_retry_after = $3 where repo = $1 and number = $2`, later)
	requireState("once the release before has ended the refusal", gadgetsRepo, missing, state{"", epoch, later, false})
	older(`update pull_request_items set item_claims_gone_since = coalesce(item_claims_gone_since, $3::timestamptz) where repo = $1 and number = $2`, later)
	requireState("once the release before has stored a refusal, which has no reason", gadgetsRepo, missing, state{"", later, later, false})
	words.pass(rig.ctx, later)
	requireState("once this release is refused again", gadgetsRepo, missing, state{itemNotFound, later, later.Add(15 * time.Minute), false})
}

// TestTheReaderOfUnreadWordsLeavesAnAccountItsLastRequests gives one account one request less than a quarter of its hour, and
// another exactly the quarter, with nothing left of its GraphQL budget, which these reads do not use.
func TestTheReaderOfUnreadWordsLeavesAnAccountItsLastRequests(t *testing.T) {
	t.Parallel()
	rig := newItemProtectionRig(t)
	const other, otherInstallation, number = "other/widgets", 2, 7
	now := time.Now().UTC().Truncate(time.Second).Add(time.Minute)
	fake := newFakeGitHub(t)
	fake.handle("GET /repos/other/{repo}/installation", func(w http.ResponseWriter, _ *http.Request) {
		mustEncode(t, w, map[string]any{"id": otherInstallation, "app_slug": "delivery-test", "permissions": fake.permissions})
	})
	asked := map[string]*atomic.Int32{gadgetsRepo: {}, other: {}}
	for repo, count := range asked {
		pull := firstSourcePull{title: "Work", branch: "work", commits: []string{"feat: work"}, headRepo: repo, baseRepo: repo}
		path := fmt.Sprintf("GET /repos/%s/pulls/%d", repo, number)
		fake.handle(path, func(w http.ResponseWriter, _ *http.Request) {
			count.Add(1)
			mustEncode(t, w, firstSourcePullJSON(number, pull))
		})
		fake.handle(path+"/commits", func(w http.ResponseWriter, _ *http.Request) { mustEncode(t, w, firstSourceCommitsJSON(number, pull)) })
		if err := QueueObservedPullRequest(rig.ctx, rig.pool, repo, number); err != nil {
			t.Fatal(err)
		}
	}
	reset := now.Add(20 * time.Minute)
	window := func(installation, resource string, remaining int) githubrate.QuotaWindow {
		return githubrate.QuotaWindow{
			QuotaSource: githubrate.QuotaSource{Installation: installation, Resource: resource}, Limit: 15000, Remaining: remaining, Reset: reset,
		}
	}
	words := NewReconcile(rig.pool, fake.newTestClient(), nil, NewAttributor()).unreadWords(func() githubrate.QuotaSnapshot {
		return githubrate.QuotaSnapshot{Windows: []githubrate.QuotaWindow{
			window("1", githubrate.Core, 3749), window("2", githubrate.Core, 3750), window("2", githubrate.GraphQL, 0),
		}}
	})
	requireAsked := func(when string, acme, others int32) {
		t.Helper()
		if a, o := asked[gadgetsRepo].Load(), asked[other].Load(); a != acme || o != others {
			t.Errorf("%s, GitHub was asked for %d pull requests of the held account and %d of the other, want %d and %d", when, a, o, acme, others)
		}
	}
	words.pass(rig.ctx, now)
	requireAsked("in the first pass", 0, 1)
	words.pass(rig.ctx, reset.Add(-time.Second))
	requireAsked("a second before the reset", 0, 1)
	words.pass(rig.ctx, reset)
	requireAsked("at the reset", 1, 1)
}

func TestTwoWorkersClaimDifferentPullRequests(t *testing.T) {
	t.Parallel()
	rig := newItemProtectionRig(t)
	now := time.Now().Add(time.Minute)
	keys := func(numbers ...int) []PullRequestKey {
		pulls := make([]PullRequestKey, len(numbers))
		for i, number := range numbers {
			pulls[i] = PullRequestKey{Repo: gadgetsRepo, Number: number}
		}
		return pulls
	}
	for number := 1; number <= 3; number++ {
		if err := QueueObservedPullRequest(rig.ctx, rig.pool, gadgetsRepo, number); err != nil {
			t.Fatal(err)
		}
	}
	first, err := rig.pool.Begin(rig.ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = first.Rollback(context.Background()) }()
	claim := func(who string, claimed []PullRequestKey, err error, want []PullRequestKey) {
		t.Helper()
		slices.SortFunc(claimed, func(a, b PullRequestKey) int { return strings.Compare(fmt.Sprint(a), fmt.Sprint(b)) })
		if err != nil || !slices.Equal(claimed, want) {
			t.Fatalf("%s claims %+v, %v; want %+v", who, claimed, err, want)
		}
	}
	claimed, err := claimUnreadPullRequests(rig.ctx, first, 2, now, nil)
	claim("the first worker", claimed, err, keys(1, 2))
	claimed, err = claimUnreadPullRequests(testwait.Context(t), rig.pool, 3, now, nil)
	claim("a second worker, while the first claim is open,", claimed, err, keys(3))
	if err := first.Commit(rig.ctx); err != nil {
		t.Fatal(err)
	}
	claimed, err = claimUnreadPullRequests(rig.ctx, rig.pool, 3, now, nil)
	claim("a worker after both", claimed, err, keys())
	claimed, err = claimUnreadPullRequests(rig.ctx, rig.pool, 3, now.Add(unreadWordsScan), nil)
	claim("a worker once the claims have run out, as after a crash,", claimed, err, keys(1, 2, 3))
}
