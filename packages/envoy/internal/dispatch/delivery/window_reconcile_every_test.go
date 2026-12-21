package delivery

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// windowTestUnapprovedPull is GitHub's answer to the window's read of open pull request #number on
// base at head, with no opinionated review.
func windowTestUnapprovedPull(number int, base, head string) map[string]any {
	pull := windowTestPull(number, base)
	pull["headRefOid"] = head
	pull["latestOpinionatedReviews"] = map[string]any{"pageInfo": map[string]any{"hasNextPage": false}, "nodes": []any{}}
	return pull
}

// seedUnapprovedWindowPull writes open pull request acme/widgets#number at head-<number> on main
// as its events would have: its head row, and window facts that say it is no draft. No review
// names it.
func seedUnapprovedWindowPull(t *testing.T, ctx context.Context, pool *store.Pool, number int) {
	t.Helper()
	seedWindowHead(t, ctx, pool, "acme/widgets", number, "main")
	recordWindowPayload(t, ctx, pool, map[string]any{"kind": "pr", "action": "opened", "number": strconv.Itoa(number),
		"head_sha": fmt.Sprintf("head-%d", number), "base_ref": "main", "draft": "false"})
}

// windowHeadAndDraft is acme/widgets#number's window facts as one line: the head they are of and
// the draft flag.
func windowHeadAndDraft(t *testing.T, ctx context.Context, pool *store.Pool, number int) string {
	t.Helper()
	var line string
	if err := pool.QueryRow(ctx, `
		select 'head=' || head_sha || ' draft=' || coalesce(draft::text, 'unread')
		from pull_request_window_facts where repo = 'acme/widgets' and number = $1`, number).Scan(&line); err != nil {
		t.Fatalf("read the window facts of #%d: %v", number, err)
	}
	return line
}

// everyWindowSelection is the numbers of the pull requests the window answers for acme/widgets as
// a repository whose merge bot is on reads it (readWindow's every, Attributor.LoadEveryWindowSnapshot).
func everyWindowSelection(t *testing.T, ctx context.Context, pool *store.Pool) []int {
	t.Helper()
	read, err := readWindow(ctx, pool, windowPullRequests, "acme/widgets", mergewindow.ApprovalCheck{}, true, true)
	if err != nil {
		t.Fatalf("readWindow: %v", err)
	}
	numbers := make([]int, len(read.PullRequests))
	for i, p := range read.PullRequests {
		numbers[i] = p.Head.Number
	}
	return numbers
}

// In a repository whose merge bot is on, the window judges every open pull request that is not a
// draft, approved or not, so a push, a draft change or a close no event carried would leave an
// unapproved pull request judged at the head and the state its last event left. One complete pass
// repairs both: #9, unapproved, which GitHub now holds at head-9b as a draft, gets that head and
// that flag in its facts and its head row repaired over REST (headRow), so the window no longer
// judges it; #10, unapproved, which GitHub closed and its list no longer answers, is read directly
// (readRetained) and its head row closed. In check mode the pass reads the same.
//
// The control is the same pass in a repository WithEveryPullRequest does not name, which reads
// neither pull request: the list records only approved ones there, and no review retains them.
func TestABotRepositorysPassReadsAnUnapprovedPullRequestNoEventReached(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name      string
		build     func(*testing.T) (*WindowReconcile, *windowTestGitHub)
		every     bool
		facts     string
		head      string
		closed    string
		rest      map[string]int
		direct    int
		selection []int
	}{
		{"a repository whose merge bot is on", func(t *testing.T) (*WindowReconcile, *windowTestGitHub) {
			return newWindowTestReconcile(t, &windowTestCI{present: true})
		}, true, "head=head-9b draft=true", "head-9b", "closed",
			map[string]int{"acme/widgets#9": 1, "acme/widgets#10": 1}, 1, []int{7}},
		{"a repository whose merge bot is on, in check mode", newApprovalCheckReconcile, true,
			"head=head-9b draft=true", "head-9b", "closed",
			map[string]int{"acme/widgets#9": 1, "acme/widgets#10": 1}, 1, []int{7}},
		{"a repository whose merge bot is off", func(t *testing.T) (*WindowReconcile, *windowTestGitHub) {
			return newWindowTestReconcile(t, &windowTestCI{present: true})
		}, false, "head=head-9 draft=false", "head-9", "open", map[string]int{}, 0, []int{7, 9, 10}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r, fake := row.build(t)
			if row.every {
				r.WithEveryPullRequest([]string{"acme/widgets"})
			}
			ctx := t.Context()
			seedUnapprovedWindowPull(t, ctx, r.pool, 9)
			seedUnapprovedWindowPull(t, ctx, r.pool, 10)
			moved := windowTestUnapprovedPull(9, "main", "head-9b")
			moved["isDraft"] = true
			closed := windowTestUnapprovedPull(10, "main", "head-10")
			closed["state"] = "CLOSED"
			closedREST := windowRESTPullAt(10, "an unapproved change", "main", "head-10")
			closedREST["state"] = "closed"
			fake.mu.Lock()
			fake.pulls = append(fake.pulls, moved)
			fake.direct[10] = closed
			fake.rest[9] = windowRESTPullAt(9, "an unapproved change", "main", "head-9b")
			fake.rest[10] = closedREST
			fake.mu.Unlock()

			if err := r.Pass(ctx); err != nil {
				t.Fatalf("Pass: %v", err)
			}
			if got := windowHeadAndDraft(t, ctx, r.pool, 9); got != row.facts {
				t.Errorf("#9's window facts after the pass = %s, want %s", got, row.facts)
			}
			if got := readHead(t, ctx, r.pool, "acme/widgets", 9); got.HeadSHA != row.head || got.State != "open" {
				t.Errorf("#9's head row after the pass = %s, %s; want %s, open", got.HeadSHA, got.State, row.head)
			}
			if got := readHead(t, ctx, r.pool, "acme/widgets", 10); got.State != row.closed {
				t.Errorf("#10's head row after the pass is %s, want %s", got.State, row.closed)
			}
			if got := windowRESTReads(fake); !maps.Equal(got, row.rest) {
				t.Errorf("the pass read %v over REST, want %v", got, row.rest)
			}
			fake.mu.Lock()
			direct := fake.directReads
			fake.mu.Unlock()
			if direct != row.direct {
				t.Errorf("the pass made %d direct reads, want %d", direct, row.direct)
			}
			if got := everyWindowSelection(t, ctx, r.pool); !slices.Equal(got, row.selection) {
				t.Errorf("a window that judges every open pull request answers %v after the pass, want %v", got, row.selection)
			}
		})
	}
}
