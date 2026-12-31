//go:build testhooks

package delivery

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func windowTestUnapprovedPull(number int, base, head string) map[string]any {
	pull := windowTestPull(number, base)
	pull["headRefOid"] = head
	pull["reviewDecision"] = "REVIEW_REQUIRED"
	return pull
}

func seedUnapprovedWindowPull(t *testing.T, ctx context.Context, pool *store.Pool, number int) {
	t.Helper()
	seedWindowHead(t, ctx, pool, "acme/widgets", number, "main")
	recordWindowPayload(t, ctx, pool, map[string]any{"kind": "pr", "action": "opened", "number": strconv.Itoa(number),
		"head_sha": fmt.Sprintf("head-%d", number), "base_ref": "main", "draft": "false"})
}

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

func everyWindowSelection(t *testing.T, ctx context.Context, pool *store.Pool) []int {
	t.Helper()
	read, err := readWindow(ctx, pool, windowPullRequests, "acme/widgets", true)
	if err != nil {
		t.Fatalf("readWindow: %v", err)
	}
	numbers := make([]int, len(read.PullRequests))
	for i, p := range read.PullRequests {
		numbers[i] = p.Head.Number
	}
	return numbers
}

// If this test fails because it is brittle, delete it.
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
			map[string]int{"acme/widgets#9": 1, "acme/widgets#10": 1}, 1, []int{7, 9}},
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

func TestAnUnreadPullRequestOnAnotherTrunkHoldsNothingOnTheDefaultBranch(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedWindowRepository(t, ctx, pool)
	seedApprovedSeven(t, ctx, pool, "head-7")
	seedUnapprovedWindowPull(t, ctx, pool, 8)
	seedUnapprovedWindowPull(t, ctx, pool, 9)
	if _, err := pool.Exec(ctx, `
		update pull_request_heads set checked_at = clock_timestamp() where repo = 'acme/widgets' and number = 7;
		update pull_request_heads set base_ref = case number when 8 then 'release' else 'branch-8' end
		where repo = 'acme/widgets' and number in (8, 9);
		update pull_request_window_facts
		set stack_head = 'head-8', stack_base = 'release', stack_number = null, stack_base_ref = null
		where repo = 'acme/widgets' and number = 8;
		update pull_request_window_facts
		set stack_head = 'head-9', stack_base = 'branch-8', stack_number = 33, stack_base_ref = 'main'
		where repo = 'acme/widgets' and number = 9`); err != nil {
		t.Fatal(err)
	}
	s, err := windowAttributor().LoadEveryWindowSnapshot(ctx, pool, "acme/widgets", windowSnapshotNow(t, ctx, pool))
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(s.PullRequests, func(p mergewindow.PullRequest) bool {
		return p.Number == 8 && p.BaseRef == "release" && p.GitHubReadiness == nil
	}) {
		t.Fatalf("snapshot did not include unread #8 on release: %+v", s.PullRequests)
	}
	for _, head := range mergewindow.Evaluate(s, nil).Heads {
		for _, p := range head.PullRequests {
			if p.Number != 7 {
				continue
			}
			if slices.ContainsFunc(p.Unread, func(fact string) bool { return strings.Contains(fact, "#8") }) {
				t.Fatalf("#7 is %v on %v: #8 lands on release and holds nothing on main", p.Kind, p.Unread)
			}
			return
		}
	}
	t.Fatal("no verdict for #7")
}
