package delivery

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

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

func TestWindowReconcilePassPublishesOpenPullInventory(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name        string
		everyRepo   string
		changeList  func(*windowTestGitHub)
		wantErr     string
		wantWitness bool
	}{
		{
			name:        "complete every-pull-request pass",
			everyRepo:   "acme/widgets",
			wantWitness: true,
		},
		{
			name:      "approval-filtered pass",
			everyRepo: "acme/other",
		},
		{
			name:      "partially refused list",
			everyRepo: "acme/widgets",
			changeList: func(fake *windowTestGitHub) {
				fake.nodeRefused = map[int]string{9: "latestOpinionatedReviews"}
			},
			wantErr: "the list's read of #9",
		},
		{
			name:      "complete list followed by a failed retained read",
			everyRepo: "acme/widgets",
			changeList: func(fake *windowTestGitHub) {
				fake.pulls = fake.pulls[:1]
				fake.directRefused = true
			},
			wantErr: "retained pull requests: window GraphQL INTERNAL",
		},
		{
			name:      "duplicate pull request",
			everyRepo: "acme/widgets",
			changeList: func(fake *windowTestGitHub) {
				fake.pulls = append(fake.pulls, fake.pulls[1])
			},
		},
		{
			name: "nonempty page with missing pagination metadata", everyRepo: "acme/widgets",
			changeList: func(fake *windowTestGitHub) {
				fake.omitListPaging = true
			},
		},
		{
			name: "page with missing pull request nodes", everyRepo: "acme/widgets",
			changeList: func(fake *windowTestGitHub) {
				fake.omitListNodes = true
			},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
			ctx := t.Context()
			seedWindowHead(t, ctx, r.pool, "acme/widgets", 9, "main")
			draft := windowTestUnapprovedPull(9, "main", "head-9")
			draft["isDraft"] = true
			fake.mu.Lock()
			fake.pulls = append(fake.pulls, draft)
			if row.changeList != nil {
				row.changeList(fake)
			}
			fake.mu.Unlock()

			var witnesses []OpenPullInventory
			r.WithEveryPullRequest([]string{row.everyRepo}).
				WithOpenPullInventory(ctx.Done(), func(witness OpenPullInventory) {
					witnesses = append(witnesses, witness)
				})
			err := r.Pass(ctx)
			var passAt time.Time
			if row.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), row.wantErr) {
					t.Fatalf("Pass error = %v, want it to contain %q", err, row.wantErr)
				}
			} else {
				if err != nil {
					t.Fatalf("Pass: %v", err)
				}
				if err := r.pool.QueryRow(ctx, `select read_at from merge_window_repositories where repo = 'acme/widgets'`).Scan(&passAt); err != nil {
					t.Fatalf("read completed repository pass: %v", err)
				}
				if passAt.IsZero() {
					t.Fatal("completed repository pass has no read_at")
				}
			}

			if !row.wantWitness {
				if len(witnesses) != 0 {
					t.Fatalf("Pass published open pull inventories %+v, want none", witnesses)
				}
				return
			}
			if len(witnesses) != 1 {
				t.Fatalf("Pass published %d open pull inventories, want one", len(witnesses))
			}
			got := witnesses[0]
			wantHeads := map[int]string{7: "head-7", 9: "head-9"}
			if got.Repo != "acme/widgets" || !got.PassAt.Equal(passAt) || !maps.Equal(got.Heads, wantHeads) {
				t.Errorf("open pull inventory = %+v, want repo acme/widgets, pass %v, heads %v", got, passAt, wantHeads)
			}
		})
	}

	t.Run("later complete pass does not publish after the census", func(t *testing.T) {
		t.Parallel()
		r, _ := newWindowTestReconcile(t, &windowTestCI{present: true})
		done := make(chan struct{})
		witnesses := make(chan OpenPullInventory, 2)
		r.WithEveryPullRequest([]string{"acme/widgets"}).
			WithOpenPullInventory(done, func(witness OpenPullInventory) { witnesses <- witness })
		run := startWindowRun(t, r, nil)
		next := run.next(t, "the reconcile wait after the startup census pass")
		if !next.Equal(windowTestSecondDue) {
			t.Fatalf("the startup pass did not finish: next tick %v, want %v", next, windowTestSecondDue)
		}
		var first OpenPullInventory
		select {
		case first = <-witnesses:
		default:
			t.Fatal("the completed startup pass did not supply the census inventory")
		}
		close(done)

		run.clock.Set(next)
		if tick := run.next(t, "the reconcile wait after its second complete pass"); !tick.Equal(next.Add(WindowReconcileInterval)) {
			t.Fatalf("the second pass did not finish: next tick %v", tick)
		}
		var second time.Time
		if err := r.pool.QueryRow(t.Context(), `select read_at from merge_window_repositories where repo = 'acme/widgets'`).Scan(&second); err != nil {
			t.Fatal(err)
		}
		if !second.After(first.PassAt) {
			t.Fatalf("the later pass did not refresh the repository: first %v, second %v", first.PassAt, second)
		}
		select {
		case extra := <-witnesses:
			t.Errorf("the later pass published an inventory after the census finished: %+v", extra)
		default:
		}
	})
}

func TestTheCensusReadsABotOffRepositoryWithoutTouchingTheWindow(t *testing.T) {
	t.Parallel()
	const repo = "acme/widgets"

	t.Run("complete native queue repository", func(t *testing.T) {
		ctx := t.Context()
		r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
		seedUnapprovedWindowPull(t, ctx, r.pool, 8)
		seedUnapprovedWindowPull(t, ctx, r.pool, 9)
		seedUnapprovedWindowPull(t, ctx, r.pool, 10)
		fake.mu.Lock()
		fake.app.handle("GET /repos/acme/widgets/rules/branches/main", func(w http.ResponseWriter, _ *http.Request) {
			mustEncode(t, w, []any{map[string]any{"type": "merge_queue"}})
		})
		queued := windowTestUnapprovedPull(8, "main", "head-8")
		draft := windowTestUnapprovedPull(10, "main", "head-10")
		draft["isDraft"] = true
		fake.pulls = append(fake.pulls, queued, windowTestUnapprovedPull(9, "main", "head-9"), draft)
		fake.direct[8] = queued
		fake.queue = []any{map[string]any{
			"position": 1, "state": "QUEUED",
			"pullRequest": map[string]any{"number": 8, "headRefOid": "head-8"},
		}}
		fake.mu.Unlock()
		var checkWrites atomic.Int64
		recordCheckWrite := func(w http.ResponseWriter, _ *http.Request) {
			checkWrites.Add(1)
			mustEncode(t, w, map[string]any{"id": 1})
		}
		fake.app.handle("POST /repos/{owner}/{repo}/check-runs", recordCheckWrite)
		fake.app.handle("PATCH /repos/{owner}/{repo}/check-runs/{id}", recordCheckWrite)

		if err := r.Pass(ctx); err != nil {
			t.Fatalf("ordinary reconciliation: %v", err)
		}
		now := windowSnapshotNow(t, ctx, r.pool)
		snapshot := func() mergewindow.Snapshot {
			t.Helper()
			s, err := windowAttributor().LoadWindowSnapshot(ctx, r.pool, repo, now)
			if err != nil {
				t.Fatalf("load ordinary window: %v", err)
			}
			return s
		}
		numbers := func(s mergewindow.Snapshot) []int {
			result := make([]int, 0, len(s.PullRequests))
			for _, pull := range s.PullRequests {
				result = append(result, pull.Number)
			}
			slices.Sort(result)
			return result
		}
		before := snapshot()
		wantCandidates := []int{7, 8}
		if got := numbers(before); !slices.Equal(got, wantCandidates) {
			t.Fatalf("ordinary window before census = %v, want %v", got, wantCandidates)
		}
		if !before.Rules.MergeQueue || before.QueueUnread != "" || len(before.Queue) != 1 || before.Queue[0].Number != 8 {
			t.Fatalf("ordinary window did not read native queue with #8: rule enabled %t, queue %+v, unread %q", before.Rules.MergeQueue, before.Queue, before.QueueUnread)
		}
		var storedHeadsJSON []byte
		if err := r.pool.QueryRow(ctx, `
			select jsonb_object_agg(number, head_sha) from pull_request_heads
			where repo = $1 and state = 'open'`, repo).Scan(&storedHeadsJSON); err != nil {
			t.Fatal(err)
		}
		var storedHeads map[int]string
		if err := json.Unmarshal(storedHeadsJSON, &storedHeads); err != nil {
			t.Fatal(err)
		}
		facts := func() string {
			t.Helper()
			var contents string
			if err := r.pool.QueryRow(ctx, `
				select jsonb_build_object(
					'heads', (select jsonb_agg(to_jsonb(h) order by number) from pull_request_heads h where repo = $1),
					'facts', (select jsonb_agg(to_jsonb(f) order by number) from pull_request_window_facts f where repo = $1),
					'reviews', (select jsonb_agg(to_jsonb(r) order by number, reviewer) from pull_request_reviews r where repo = $1),
					'checks', (select jsonb_agg(to_jsonb(c) order by number, head_sha) from pull_request_window_checks c where repo = $1),
					'queue', (select to_jsonb(q) from merge_window_queues q where repo = $1),
					'repository', (select to_jsonb(w) from merge_window_repositories w where repo = $1)
				)::text`, repo).Scan(&contents); err != nil {
				t.Fatal(err)
			}
			return contents
		}
		beforeFacts := facts()
		writesBefore := checkWrites.Load()

		got, err := r.CensusOpenInventory(ctx, repo)
		if err != nil {
			t.Errorf("CensusOpenInventory: %v", err)
		}
		want := map[int]string{7: "head-7", 8: "head-8", 9: "head-9", 10: "head-10"}
		if got.Repo != repo || got.PassAt.IsZero() || !maps.Equal(got.Heads, want) {
			t.Errorf("census inventory = %+v, want a complete %s read with heads %v", got, repo, want)
		}
		if got.DirectBase == nil || *got.DirectBase != strings.Repeat("b", 40) {
			t.Errorf("census inventory did not carry the default branch head from GitHub: %+v", got)
		}
		if !maps.Equal(got.Heads, storedHeads) {
			t.Errorf("census inventory heads %v do not cover stored open heads %v", got.Heads, storedHeads)
		}
		if after := numbers(snapshot()); !slices.Equal(after, wantCandidates) {
			t.Errorf("ordinary window after census = %v, want %v", after, wantCandidates)
		}
		if facts() != beforeFacts {
			t.Error("census changed stored window facts")
		}
		if writes := checkWrites.Load() - writesBefore; writes != 0 {
			t.Errorf("census sent %d check-run writes to GitHub, want none", writes)
		}
	})

	t.Run("page two fails after page one succeeds", func(t *testing.T) {
		r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
		fake.mu.Lock()
		for number := 8; number <= 107; number++ {
			fake.pulls = append(fake.pulls, windowTestUnapprovedPull(number, "main", fmt.Sprintf("head-%d", number)))
		}
		fake.mu.Unlock()

		ctx := t.Context()
		full, err := r.CensusOpenInventory(ctx, repo)
		if err != nil || len(full.Heads) != 101 || full.Heads[107] != "head-107" {
			t.Fatalf("two-page inventory = %+v, %v; want 101 heads including #107 on page two", full, err)
		}
		for _, refusal := range []string{"whole page", "one node"} {
			t.Run(refusal, func(t *testing.T) {
				var pages atomic.Int64
				fake.mu.Lock()
				fake.failListOf, fake.nodeRefused = "", nil
				fake.beforeList = func() {
					if pages.Add(1) != 2 {
						return
					}
					fake.mu.Lock()
					defer fake.mu.Unlock()
					if refusal == "whole page" {
						fake.failListOf = repo
					} else {
						fake.nodeRefused = map[int]string{107: "latestOpinionatedReviews"}
					}
				}
				fake.mu.Unlock()
				got, err := r.CensusOpenInventory(t.Context(), repo)
				if err == nil || got.Repo != "" || !got.PassAt.IsZero() || got.Heads != nil {
					t.Errorf("incomplete census inventory = %+v, %v; want no inventory and an error", got, err)
				}
				if got := pages.Load(); got != 2 {
					t.Errorf("read %d open-list pages, want two", got)
				}
			})
		}
	})
}
