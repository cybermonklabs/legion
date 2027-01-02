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
	pull["latestOpinionatedReviews"] = map[string]any{"pageInfo": map[string]any{"hasNextPage": false}, "nodes": []any{}}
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
	read, err := readWindow(ctx, pool, windowPullRequests, "acme/widgets", mergewindow.ApprovalCheck{}, true)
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

func TestVerificationBootReadsAChangedHeadBeyondTheLinkedReadLimit(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	const repo = "acme/widgets"
	r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
	fake.mu.Lock()
	fake.pulls = []map[string]any{windowTestUnapprovedPull(7, "main", "head-7")}
	fake.mu.Unlock()
	if err := r.Pass(ctx); err != nil {
		t.Fatalf("seed the previous complete read: %v", err)
	}
	var previous string
	if err := r.pool.QueryRow(ctx, `select complete_read_at::text from merge_window_repositories where repo = $1`, repo).Scan(&previous); err != nil {
		t.Fatal(err)
	}
	if _, err := r.pool.Exec(ctx, `
		insert into pull_request_heads (repo, number, head_sha, state)
		select $1, n, 'merged-' || n, 'merged' from generate_series(100, 119) n`, repo); err != nil {
		t.Fatal(err)
	}
	if _, err := r.pool.Exec(ctx, `
		insert into pull_request_link_reads (repo, number, generation, due_at)
		select $1, number, nextval('pull_request_link_read_generations'),
			case when number = 7 then '2000-01-02'::timestamptz else '2000-01-01'::timestamptz end
		from pull_request_heads where repo = $1`, repo); err != nil {
		t.Fatal(err)
	}
	fake.mu.Lock()
	fake.pulls = []map[string]any{windowTestUnapprovedPull(7, "main", "head-7b")}
	fake.rest[7] = windowRESTPullAt(7, "The moved head", "main", "head-7b")
	fake.mu.Unlock()
	r.WithEventFeed(caughtUpFeed()).WithOpenHeadRecovery([]string{repo})
	pending := map[string]bool{repo: true}
	if _, err := r.sweep(ctx, false, pending); err != nil {
		t.Fatalf("read the repository on warm boot: %v", err)
	}
	var advanced bool
	if err := r.pool.QueryRow(ctx, `select complete_read_at > $2::timestamptz from merge_window_repositories where repo = $1`,
		repo, previous).Scan(&advanced); err != nil {
		t.Fatal(err)
	}
	if held := readHead(t, ctx, r.pool, repo, 7); !advanced || pending[repo] || held.HeadSHA != "head-7b" {
		t.Fatalf("warm boot advanced the census=%t, still owes recovery=%t, and holds #%d at %s; want a completed census at head-7b",
			advanced, pending[repo], 7, held.HeadSHA)
	}
}

func TestVerificationHeadRecoveryKeepsAnUnapprovedBaseOutOfTheWindow(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	const repo = "acme/widgets"
	r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
	top := windowTestPull(7, "branch-9")
	top["stack"] = map[string]any{"number": 3, "baseRefName": "main", "size": 2}
	fake.mu.Lock()
	fake.pulls = []map[string]any{windowTestUnapprovedPull(9, "main", "head-9"), top}
	fake.rest[7] = windowRESTPullAt(7, "The approved upper pull request", "branch-9", "head-7")
	fake.rest[9] = windowRESTPullAt(9, "The unapproved base pull request", "main", "head-9")
	fake.mu.Unlock()
	if err := r.Pass(ctx); err != nil {
		t.Fatalf("read the window before verification head recovery: %v", err)
	}
	selected := func() []int {
		t.Helper()
		read, err := ReadWindow(ctx, r.pool, repo)
		if err != nil {
			t.Fatalf("ReadWindow: %v", err)
		}
		numbers := make([]int, 0, len(read.PullRequests))
		for _, pull := range read.PullRequests {
			numbers = append(numbers, pull.Head.Number)
		}
		return numbers
	}
	if got := selected(); !slices.Equal(got, []int{7}) {
		t.Fatalf("before recovery the window selects %v; want the approved upper pull request alone", got)
	}
	r.WithOpenHeadRecovery([]string{repo})
	if err := r.Pass(ctx); err != nil {
		t.Fatalf("read the window with verification head recovery enabled: %v", err)
	}
	if held := readHead(t, ctx, r.pool, repo, 9); held.HeadSHA != "head-9" {
		t.Fatalf("verification recovered #%d at %s; want head-9", 9, held.HeadSHA)
	}
	if got := selected(); !slices.Equal(got, []int{7}) {
		t.Fatalf("after verification recovered the unapproved base, the window selects %v; want the approved upper pull request alone", got)
	}
	every, err := readWindow(ctx, r.pool, windowPullRequests, repo, mergewindow.ApprovalCheck{}, true)
	if err != nil {
		t.Fatalf("read the same stack in a merge-bot window: %v", err)
	}
	if !slices.ContainsFunc(every.PullRequests, func(p WindowPullRequest) bool {
		return p.Head.Number == 9 && p.SelectedLayer
	}) {
		t.Fatalf("the merge-bot window has no stack layer for its recovered base #9: %+v", every.PullRequests)
	}
	fake.mu.Lock()
	fake.pulls = []map[string]any{windowTestPull(9, "main"), top}
	fake.mu.Unlock()
	if err := r.Pass(ctx); err != nil {
		t.Fatalf("read the now-approved base through the ordinary window: %v", err)
	}
	if base := windowFactsOf(t, r, 9); !base.SelectedLayer || base.Head.recoveredForVerification {
		t.Fatalf("after reading the base's approval, selected layer=%t and recovered for verification=%t; want an ordinary window layer",
			base.SelectedLayer, base.Head.recoveredForVerification)
	}
}

func TestPullRequestEventClearsItsVerificationRecoveryFlag(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pool, _ := deliveryTestPool(t)
	head := PullRequestHead{Repo: "acme/widgets", Number: 9, HeadSHA: "head-9", HeadRef: "branch-9", BaseRef: "main",
		State: "open", recoveredForVerification: true}
	if err := UpsertPullRequestHead(ctx, pool, nil, head); err != nil {
		t.Fatal(err)
	}
	recovered := func() bool {
		t.Helper()
		var flagged bool
		if err := pool.QueryRow(ctx, `select recovered_for_verification from pull_request_heads where repo = $1 and number = $2`,
			head.Repo, head.Number).Scan(&flagged); err != nil {
			t.Fatal(err)
		}
		return flagged
	}
	if !recovered() {
		t.Fatal("the recovered head was not flagged")
	}
	head.recoveredForVerification = false
	head.FromEvent, head.EventAt = true, new(windowTestStart)
	if err := UpsertPullRequestHead(ctx, pool, nil, head); err != nil {
		t.Fatal(err)
	}
	if recovered() {
		t.Fatal("the pull request event left its head flagged as recovered for verification")
	}
}

func TestVerificationBootRechecksAStoredOpenPullRequestMissingFromTheCensus(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	const repo, head = "acme/widgets", "head-7"
	r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
	if err := UpsertPullRequestHead(ctx, r.pool, nil, PullRequestHead{Repo: repo, Number: 9, HeadSHA: head,
		HeadRef: "branch-9", BaseRef: "main", State: "open", VerifiedHeadRepository: "another-owner/widgets"}); err != nil {
		t.Fatal(err)
	}
	fork := windowTestUnapprovedPull(9, "main", head)
	fork["isCrossRepository"] = true
	closed := windowTestUnapprovedPull(7, "main", head)
	closed["state"] = "CLOSED"
	closedREST := windowRESTPullAt(7, "Closed while Dispatch was down", "main", head)
	closedREST["state"] = "closed"
	fake.mu.Lock()
	fake.pulls = []map[string]any{fork}
	fake.direct[7] = closed
	fake.rest[7] = closedREST
	fake.mu.Unlock()
	open := func() []int {
		t.Helper()
		var numbers []int
		if err := r.pool.QueryRow(ctx, `select array(select number from pull_request_heads
			where repo = $1 and state = 'open' and head_sha = $2 order by number)`, repo, head).Scan(&numbers); err != nil {
			t.Fatal(err)
		}
		return numbers
	}
	if got := open(); !slices.Equal(got, []int{7, 9}) {
		t.Fatalf("before recovery, the stored open pull requests at the shared head are %v; want [7 9]", got)
	}
	r.WithOpenHeadRecovery([]string{repo})
	if _, err := r.pool.Exec(ctx, `insert into pull_request_link_reads (repo, number, generation, due_at)
		values ($1, 7, nextval('pull_request_link_read_generations'), 'infinity')
		on conflict (repo, number) do update set due_at = excluded.due_at`, repo); err != nil {
		t.Fatal(err)
	}
	fake.mu.Lock()
	fake.restForbidden = true
	fake.mu.Unlock()
	if err := r.Pass(ctx); err == nil || !strings.Contains(err.Error(), "recover #7 absent from the open pull request list") {
		t.Fatalf("the boot census with a refused direct read returned %v; want a recovery error for #7", err)
	}
	var ready bool
	if err := r.pool.QueryRow(ctx, `select exists (select 1 from merge_window_repositories
		where repo = $1 and verification_heads_recovered_at is not null)`, repo).Scan(&ready); err != nil {
		t.Fatal(err)
	}
	if ready {
		t.Fatal("the boot census recorded head recovery despite the refused read of #7")
	}
	fake.mu.Lock()
	fake.restForbidden = false
	fake.mu.Unlock()
	if err := r.Pass(ctx); err != nil {
		t.Fatalf("read all verification heads: %v", err)
	}
	if got := open(); !slices.Equal(got, []int{9}) {
		t.Fatalf("after recovery, the stored open pull requests at the shared head are %v; want only fork #9", got)
	}
}
