package delivery

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	listedClaimsAtTheBound = 2000
	listedClaimEvent       = "2026-03-01T00:00:00Z"
	listedClaimLater       = "2026-03-01T00:01:00Z"
)

type listedClaim struct {
	Key    string
	InRepo bool
}

type listedClaims struct {
	r                       *WindowReconcile
	fake                    *windowTestGitHub
	lists, listsWithTheText int
}

// newListedClaims answers a repository whose merge bot was just switched on: open pull requests, each
// with a stored head row and no claim. The text of each names LINK-<its number>.
func newListedClaims(t *testing.T, open int) *listedClaims {
	t.Helper()
	ctx := t.Context()
	r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
	seedWindowRepository(t, ctx, r.pool)
	r.WithHeads(windowAttributor().WithMergeBotClaims([]string{callsRepo}), nil).WithEveryPullRequest([]string{callsRepo})
	l := &listedClaims{r: r, fake: fake}
	// A page of 100 such texts is larger than the client's limit for other answers.
	filler := strings.Repeat("The work. ", 1500)
	fake.pulls = nil
	for n := 1; n <= open; n++ {
		body := fmt.Sprintf("Dispatch: LINK-%d\n%s", n, filler)
		pull := windowTestPull(n, "main")
		pull["updatedAt"], pull["body"] = listedClaimEvent, body
		pull["headRepository"] = map[string]any{"nameWithOwner": callsRepo}
		pull["latestOpinionatedReviews"] = map[string]any{"pageInfo": map[string]any{"hasNextPage": false}, "nodes": []any{}}
		fake.pulls = append(fake.pulls, pull)
		fake.rest[n] = linkTestPull(n, fmt.Sprintf("LINK-%d: the work", n))
		fake.rest[n]["body"] = body
	}
	fake.reply = func(_ http.ResponseWriter, _, query string) bool {
		if strings.Contains(query, "pullRequests(states:OPEN") {
			l.lists++
			if strings.Contains(query, " body ") {
				l.listsWithTheText++
			}
		}
		return false
	}
	seedHeads(t, ctx, r.pool, `
		insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, event_at, url)
		select $1, n, 'head-' || n, 'branch-' || n, 'main', 'open', $3::timestamptz, 'https://github.com/' || $1 || '/pull/' || n
		from generate_series(1, $2::integer) n
		on conflict (repo, number) do update set event_at = excluded.event_at, url = excluded.url`, callsRepo, open, listedClaimEvent)
	return l
}

func (l *listedClaims) pull(n int) map[string]any { return l.fake.pulls[n-1] }

func (l *listedClaims) exec(t *testing.T, statement string, args ...any) {
	t.Helper()
	if _, err := l.r.pool.Exec(t.Context(), statement, args...); err != nil {
		t.Fatal(err)
	}
}

func (l *listedClaims) oweLinkRead(t *testing.T, n int) {
	t.Helper()
	l.exec(t, `insert into pull_request_link_reads (repo, number, generation, due_at)
		values ($1, $2, nextval('pull_request_link_read_generations'), clock_timestamp() + interval '1 hour')`, callsRepo, n)
}

func (l *listedClaims) read(ctx context.Context) (*windowPassCost, error) {
	cost := &windowPassCost{lane: githubapp.GraphQLBulk}
	_, err := l.r.readRepository(ctx, callsRepo, true, windowTurn{}, cost)
	return cost, err
}

func (l *listedClaims) stored(t *testing.T) map[int]listedClaim {
	t.Helper()
	rows, err := l.r.pool.Query(t.Context(), `
		select h.number, c.body_issue_key, c.head_in_repo
		from pull_request_heads h join merge_bot_pull_request_claims c on c.repo = h.repo and c.number = h.number
		where merge_bot_claimed_issue(h) is not null`)
	if err != nil {
		t.Fatal(err)
	}
	claims := map[int]listedClaim{}
	var n int
	var claim listedClaim
	if _, err := pgx.ForEachRow(rows, []any{&n, &claim.Key, &claim.InRepo}, func() error {
		claims[n] = claim
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return claims
}

func (l *listedClaims) wantREST(t *testing.T, numbers ...int) {
	t.Helper()
	var got []int
	for pull, reads := range windowRESTReads(l.fake) {
		_, number, _ := strings.Cut(pull, "#")
		n, err := strconv.Atoi(number)
		if err != nil {
			t.Fatal(err)
		}
		got = append(got, slices.Repeat([]int{n}, reads)...)
	}
	slices.Sort(got)
	if !slices.Equal(got, numbers) {
		t.Errorf("REST read %d pull requests, want %d: read %v, want %v", len(got), len(numbers), got[:min(len(got), 20)], numbers[:min(len(numbers), 20)])
	}
}

func (l *listedClaims) wantClaims(t *testing.T, open int, others map[int]listedClaim) {
	t.Helper()
	got := l.stored(t)
	wrong := 0
	for n := 1; n <= open; n++ {
		want, other := others[n]
		if !other {
			want = listedClaim{Key: fmt.Sprintf("LINK-%d", n), InRepo: true}
		}
		claim, stored := got[n]
		if !stored || claim != want {
			if wrong++; wrong <= 10 {
				t.Errorf("#%d has the claim %+v (stored: %t), want %+v", n, claim, stored, want)
			}
		}
	}
	if wrong > 10 {
		t.Errorf("%d of %d claims are wrong", wrong, open)
	}
}

func TestTheListBringsTheClaimsAfterAMergeBotIsSwitchedOn(t *testing.T) {
	t.Parallel()
	t.Run("at the bound", func(t *testing.T) {
		t.Parallel()
		l := newListedClaims(t, listedClaimsAtTheBound)
		withTheText, err := l.read(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		l.wantREST(t)
		l.wantClaims(t, listedClaimsAtTheBound, nil)
		const pages = listedClaimsAtTheBound / 100
		if l.lists != pages || l.listsWithTheText != pages {
			t.Errorf("%d of %d list queries asked for the text, want %d of %d", l.listsWithTheText, l.lists, pages, pages)
		}
		// No pull request is approved, so this read asks for the same pages and writes none of them.
		l.r.WithEveryPullRequest(nil)
		without, err := l.read(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if l.lists != 2*pages || l.listsWithTheText != pages {
			t.Errorf("with every claim stored, %d of %d further list queries asked for the text, want none of %d",
				l.listsWithTheText-pages, l.lists-pages, pages)
		}
		if withTheText.queries != without.queries || withTheText.points != without.points {
			t.Errorf("the read with the text took %d queries and %d points, and the read without it %d and %d",
				withTheText.queries, withTheText.points, without.queries, without.points)
		}
	})

	t.Run("each pull request that the list cannot answer has one REST read", func(t *testing.T) {
		t.Parallel()
		const (
			editedLater = iota + 1
			eventBetween
			rowIsNewer
			headGone
			fork
			headRefused
			linkOwed
			headMoved
			commentedLater
			rowUndated
			beside, tooLarge = 101, 102
			open             = tooLarge
		)
		ctx := t.Context()
		l := newListedClaims(t, open)

		l.pull(editedLater)["updatedAt"], l.pull(editedLater)["lastEditedAt"] = listedClaimLater, listedClaimLater
		l.fake.rest[editedLater]["updated_at"] = listedClaimLater

		l.pull(eventBetween)["updatedAt"] = listedClaimLater
		l.fake.rest[eventBetween]["updated_at"] = listedClaimLater
		l.fake.rest[eventBetween]["body"] = "Dispatch: LINK-902"

		l.exec(t, `update pull_request_heads set event_at = $3 where repo = $1 and number = $2`, callsRepo, rowIsNewer, listedClaimLater)
		l.fake.rest[rowIsNewer]["updated_at"] = listedClaimLater
		l.fake.rest[rowIsNewer]["body"] = "Dispatch: LINK-903"

		l.pull(headGone)["headRepository"] = nil
		l.pull(fork)["headRepository"] = map[string]any{"nameWithOwner": "fork/widgets"}
		l.fake.nodeRefused = map[int]string{headRefused: "headRepository"}

		l.oweLinkRead(t, linkOwed)

		l.pull(headMoved)["headRefOid"] = "moved"
		l.fake.rest[headMoved]["head"].(map[string]any)["sha"] = "moved"

		l.pull(commentedLater)["updatedAt"], l.pull(commentedLater)["lastEditedAt"] = listedClaimLater, listedClaimEvent

		l.exec(t, `update pull_request_heads set event_at = null where repo = $1 and number = $2`, callsRepo, rowUndated)

		l.pull(tooLarge)["body"] = "Dispatch: LINK-102\n" + strings.Repeat("x", 8<<20)

		holder, err := l.r.pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		release := sync.OnceFunc(func() { _ = holder.Rollback(context.Background()) })
		t.Cleanup(release)
		if err := LockPullRequestHead(ctx, holder, callsRepo, eventBetween); err != nil {
			t.Fatal(err)
		}
		intake := newIntake(tuningFor(t), nil, l.r.pool, nil, l.r.github, nil, nil, l.r.attributor)
		event := make(chan error, 1)
		go func() {
			_, err := intake.recordPullRequestHead(ctx, map[string]string{
				"kind": "pr", "action": "edited", "state": "open", "merged": "false", "repo": callsRepo,
				"number": fmt.Sprint(eventBetween), "title": "LINK-2: the work", "body": "Dispatch: LINK-902",
				"head_ref": "branch-2", "head_repo": callsRepo, "head_sha": "head-2", "base_ref": "main",
				"url": "https://github.com/acme/widgets/pull/2", "updated_at": listedClaimLater,
			}, eventBetween)
			event <- err
		}()
		storetest.WaitForLockWaiters(t, holder, 1)
		read := make(chan error, 1)
		go func() {
			_, err := l.read(ctx)
			read <- err
		}()
		storetest.WaitForLockWaiters(t, holder, 2)
		release()
		if err := testwait.Receive(t, "the event", event); err != nil {
			t.Fatal(err)
		}
		if err := testwait.Receive(t, "the complete read", read); err != nil {
			t.Fatal(err)
		}

		// A complete read makes every owed link read by REST.
		l.wantREST(t, editedLater, eventBetween, rowIsNewer, headRefused, linkOwed, headMoved, rowUndated, beside, tooLarge)
		l.wantClaims(t, open, map[int]listedClaim{
			eventBetween: {Key: "LINK-902", InRepo: true},
			rowIsNewer:   {Key: "LINK-903", InRepo: true},
			headGone:     {},
			fork:         {Key: "LINK-5"},
		})
		if l.lists != 3 || l.listsWithTheText != 2 {
			t.Errorf("%d of %d list queries asked for the text, want 2 of 3: the page past the limit goes once more without it", l.listsWithTheText, l.lists)
		}
	})

	t.Run("with 100 missing and one link read owed", func(t *testing.T) {
		t.Parallel()
		const missing, linkOwed, open = 100, 101, 101
		l := newListedClaims(t, open)
		l.oweLinkRead(t, linkOwed)
		// The owed read goes out before the list. It fails, so it is still owed when the list is asked.
		l.fake.restRefused = true
		l.fake.beforeList = func() {
			l.fake.mu.Lock()
			defer l.fake.mu.Unlock()
			l.fake.restRefused = false
		}
		if _, err := l.read(t.Context()); err != nil {
			t.Fatal(err)
		}
		if l.lists != 2 || l.listsWithTheText != 0 {
			t.Errorf("%d of %d list queries asked for the text, want none of 2", l.listsWithTheText, l.lists)
		}
		numbers := make([]int, open)
		for i := range numbers {
			numbers[i] = i + 1
		}
		l.wantREST(t, numbers...)
		l.wantClaims(t, missing, nil)
	})
}
