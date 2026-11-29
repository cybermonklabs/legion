package delivery

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/pglisten"
	"github.com/sjawhar/envoy/internal/testwait"
)

// windowTestCI is a fake of the listener's CI record: every head answers the same.
type windowTestCI struct {
	mu      sync.Mutex
	state   cistore.State
	present bool
	err     error
}

func (c *windowTestCI) Head(context.Context, string, string, string, string) (cistore.State, bool, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.state, c.present, c.err
}

func (c *windowTestCI) set(state cistore.State, present bool, err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.state, c.present, c.err = state, present, err
}

// windowTestGitHub is a fake of the reads the window reconcile makes of GitHub: the merge queue,
// the approval search, which answers pulls, and the direct read, which answers direct by number
// and null with a NOT_FOUND error for a number it lacks, as GitHub answers a pull request it
// refuses. A REST read of a pull request, which only the repair of a missing head row makes,
// answers rest by number and 404 for a number it lacks. It fails the test on a query that asks
// for a check rollup.
type windowTestGitHub struct {
	mu           sync.Mutex
	pulls        []map[string]any
	direct       map[int]map[string]any
	rest         map[int]map[string]any
	failSearchOf string // a repository whose search GitHub refuses as a whole
	stackRefused bool   // the search refuses its first node's stack fields
	beforeQueue  func()
	queue        []any // the merge queue's entries; none when nil
	directReads  int
	restPulls    int  // REST reads of a pull request
	queueReads   int  // reads of the merge queue
	queueRefused bool // GitHub refuses every read of the merge queue
	// endlessReviews answers every further page of a pull request's reviews with one more page.
	endlessReviews bool
	reviewPages    int
}

func windowTestPull(number int, base string) map[string]any {
	head := fmt.Sprintf("head-%d", number)
	return map[string]any{"number": number, "state": "OPEN", "headRefOid": head, "headRefName": fmt.Sprintf("branch-%d", number), "baseRefName": base, "isDraft": false,
		"stack": nil,
		"latestOpinionatedReviews": map[string]any{"pageInfo": map[string]any{"hasNextPage": false}, "nodes": []any{
			map[string]any{"databaseId": number, "state": "APPROVED", "submittedAt": "2026-01-01T00:00:00Z", "author": map[string]any{"login": "alice"}, "commit": map[string]any{"oid": head}},
		}}}
}

// newWindowTestReconcile is a reconcile of repos (acme/widgets when none is named) against a
// fake GitHub whose search answers #7, approved at its head, whose head row is seeded as the
// pull request's events would have written it. It paces nothing.
func newWindowTestReconcile(t *testing.T, ci CIRecords, repos ...string) (*WindowReconcile, *windowTestGitHub) {
	t.Helper()
	if len(repos) == 0 {
		repos = []string{"acme/widgets"}
	}
	pool, ctx := deliveryTestPool(t)
	seedWindowHead(t, ctx, pool, "acme/widgets", 7, "main")
	fake := newFakeGitHub(t)
	state := &windowTestGitHub{pulls: []map[string]any{windowTestPull(7, "main")}, direct: map[int]map[string]any{}, rest: map[int]map[string]any{}}
	fake.handle("POST /graphql", func(w http.ResponseWriter, req *http.Request) {
		var body struct {
			Query     string         `json:"query"`
			Variables map[string]any `json:"variables"`
		}
		if err := json.NewDecoder(req.Body).Decode(&body); err != nil {
			t.Error(err)
		}
		if strings.Contains(body.Query, "statusCheckRollup") {
			t.Error("the window reconcile asked GitHub for a check rollup")
		}
		state.mu.Lock()
		before := state.beforeQueue
		state.mu.Unlock()
		if before != nil && strings.Contains(body.Query, "mergeQueue") {
			before()
		}
		state.mu.Lock()
		defer state.mu.Unlock()
		data := map[string]any{"rateLimit": map[string]any{"cost": 1, "remaining": 4999}}
		var errs []any
		switch {
		case strings.Contains(body.Query, "mergeQueue") && state.queueRefused:
			state.queueReads++
			mustEncode(t, w, map[string]any{"data": nil, "errors": []any{map[string]any{"type": "INTERNAL", "message": "Something went wrong while executing your query."}}})
			return
		case strings.Contains(body.Query, "mergeQueue"):
			state.queueReads++
			data["repository"] = map[string]any{"nameWithOwner": fmt.Sprintf("%v/%v", body.Variables["owner"], body.Variables["name"]),
				"defaultBranchRef": map[string]any{"name": "main", "target": map[string]any{"oid": "base"}},
				"mergeQueue":       map[string]any{"entries": map[string]any{"pageInfo": map[string]any{"hasNextPage": false}, "nodes": append([]any{}, state.queue...)}}}
		case strings.Contains(body.Query, "latestOpinionatedReviews(first:20,after:$cursor)") && state.endlessReviews:
			state.reviewPages++
			data["repository"] = map[string]any{"pullRequest": map[string]any{"latestOpinionatedReviews": map[string]any{
				"pageInfo": map[string]any{"hasNextPage": true, "endCursor": fmt.Sprintf("page-%d", state.reviewPages)}, "nodes": []any{}}}}
		case strings.Contains(body.Query, "search("):
			if !strings.Contains(body.Query, "stack{") {
				t.Error("the search does not ask for the pull request's stack")
			}
			if strings.Contains(fmt.Sprint(body.Variables["query"]), "repo:"+state.failSearchOf+" ") {
				mustEncode(t, w, map[string]any{"data": nil, "errors": []any{map[string]any{"type": "INTERNAL", "message": "Something went wrong while executing your query."}}})
				return
			}
			nodes := make([]any, len(state.pulls))
			for i, pull := range state.pulls {
				nodes[i] = pull
			}
			if state.stackRefused && len(nodes) > 0 {
				refused := map[string]any{}
				for k, v := range state.pulls[0] {
					refused[k] = v
				}
				refused["stack"] = nil
				nodes[0] = refused
				errs = append(errs, map[string]any{"type": "FORBIDDEN", "message": "Resource not accessible by integration", "path": []any{"search", "nodes", 0, "stack"}})
			}
			data["search"] = map[string]any{"pageInfo": map[string]any{"hasNextPage": false}, "nodes": nodes}
		default:
			state.directReads++
			repository := map[string]any{}
			for i := 0; ; i++ {
				alias := fmt.Sprintf("p%d", i)
				n, ok := body.Variables[fmt.Sprintf("n%d", i)].(float64)
				if !ok {
					break
				}
				if pull, found := state.direct[int(n)]; found {
					repository[alias] = pull
					continue
				}
				repository[alias] = nil
				errs = append(errs, map[string]any{"type": "NOT_FOUND", "message": fmt.Sprintf("Could not resolve to a PullRequest with the number of %d.", int(n)), "path": []any{"repository", alias}})
			}
			data["repository"] = repository
		}
		response := map[string]any{"data": data}
		if errs != nil {
			response["errors"] = errs
		}
		mustEncode(t, w, response)
	})
	fake.handle("GET /repos/{owner}/{repo}/rules/branches/main", func(w http.ResponseWriter, _ *http.Request) {
		mustEncode(t, w, []any{
			map[string]any{"type": "required_status_checks", "parameters": map[string]any{"required_status_checks": []any{map[string]any{"context": "ci-ok"}}}},
			map[string]any{"type": "code_scanning", "parameters": map[string]any{"code_scanning_tools": []any{map[string]any{"tool": "CodeQL"}}}},
		})
	})
	fake.handle("GET /repos/{owner}/{repo}/pulls/{number}", func(w http.ResponseWriter, req *http.Request) {
		state.mu.Lock()
		defer state.mu.Unlock()
		state.restPulls++
		number, _ := strconv.Atoi(req.PathValue("number"))
		pull, ok := state.rest[number]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			mustEncode(t, w, map[string]any{"message": "Not Found"})
			return
		}
		mustEncode(t, w, pull)
	})
	fake.handle("GET /repos/{owner}/{repo}/pulls/{number}/commits", func(w http.ResponseWriter, _ *http.Request) {
		mustEncode(t, w, []any{})
	})
	r := NewWindowReconcile(pool, fake.newTestClient(), ci, repos, nil)
	r.wait = func(context.Context, time.Duration) error { return nil }
	return r, state
}

// seedWindowHead writes an open pull request's head row, head-<n> on branch-<n>, as its events
// would have, so the reconcile finds it open and writes it none (headRow).
func seedWindowHead(t *testing.T, ctx context.Context, pool *store.Pool, repo string, number int, base string) {
	t.Helper()
	head := PullRequestHead{Repo: repo, Number: number, HeadSHA: fmt.Sprintf("head-%d", number), HeadRef: fmt.Sprintf("branch-%d", number), BaseRef: base, State: "open"}
	if err := UpsertPullRequestHead(ctx, pool, nil, head); err != nil {
		t.Fatalf("seed the head row of %s#%d: %v", repo, number, err)
	}
}

// windowFactsOf is #n as ReadWindow answers it.
func windowFactsOf(t *testing.T, r *WindowReconcile, n int) WindowPullRequest {
	t.Helper()
	got, err := ReadWindow(t.Context(), r.pool, "acme/widgets")
	if err != nil {
		t.Fatalf("ReadWindow: %v", err)
	}
	for _, p := range got.PullRequests {
		if p.Head.Number == n {
			return p
		}
	}
	t.Fatalf("ReadWindow answered no #%d: %+v", n, got)
	return WindowPullRequest{}
}

// factsRow is #n's facts row of acme/widgets, as windowRows renders one, or "" with none.
func factsRow(t *testing.T, r *WindowReconcile, n int) string {
	t.Helper()
	var row string
	err := r.pool.QueryRow(t.Context(), `
		select 'head=' || f.head_sha || ' queued=' || f.queued::text
			|| ' failed=[' || coalesce(array_to_string(c.failed_checks, ' '), '') || '] checks=' || coalesce(c.head_sha, '')
			|| ' unread=[' || array_to_string(
				case when coalesce(c.unread, true) then array_prepend('checks', f.unread) else f.unread end, ' ') || ']'
		from pull_request_window_facts f
		left join pull_request_window_checks c on (c.repo, c.number, c.head_sha) = (f.repo, f.number, f.head_sha)
		where f.repo = 'acme/widgets' and f.number = $1`, n).Scan(&row)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("read the facts of #%d: %v", n, err)
	}
	return row
}

// An approval whose review event never arrived is found by the next pass: the search answers #7
// approved at its head, the pass records the review, and the write notifies the window's channel.
// The pass also records the repository's required checks, the code-scanning tool among them.
func TestWindowReconcileRecordsALostApproval(t *testing.T) {
	t.Parallel()
	r, _ := newWindowTestReconcile(t, &windowTestCI{present: true})
	conn, err := r.pool.Acquire(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Release()
	if _, err := conn.Exec(t.Context(), "listen "+MergeWindowChannel); err != nil {
		t.Fatal(err)
	}
	if err := r.Pass(t.Context()); err != nil {
		t.Fatalf("Pass: %v", err)
	}
	p := windowFactsOf(t, r, 7)
	if len(p.Reviews) != 1 || p.Reviews[0].Reviewer != "alice" || p.Reviews[0].State != "APPROVED" || p.Reviews[0].CommitSHA != "head-7" {
		t.Fatalf("#7's reviews after the pass = %+v, want alice's approval at head-7", p.Reviews)
	}
	notification, err := conn.Conn().WaitForNotification(testwait.Context(t))
	if err != nil || notification.Channel != MergeWindowChannel {
		t.Fatalf("notification = %v, %v; want one on %s", notification, err, MergeWindowChannel)
	}
	read, err := ReadWindow(t.Context(), r.pool, "acme/widgets")
	if err != nil || read.Repository == nil || !slices.Equal(read.Repository.RequiredChecks, []string{"CodeQL", "ci-ok"}) || read.Repository.BaseSHA != "base" {
		t.Fatalf("the repository after the pass = %+v, %v; want base and the required CodeQL and ci-ok", read.Repository, err)
	}
}

// A head's failed checks come from the listener's CI record, never from GitHub: a record of 150
// runs whose ci-ok failed writes ci-ok at the head, and Ready finds #7 not ready with nothing
// unread. A failed read, an absent record and a record that expired after an earlier pass each
// write no checks fact, keep the fields as they were and mark checks unread, so Ready has
// something unread to name. A later record clears the entry and gives the real list.
func TestWindowReconcileReadsFailedChecksFromTheCIRecord(t *testing.T) {
	t.Parallel()
	failing := cistore.State{Generation: 1, Checks: map[string]cistore.Check{"ci-ok": {CheckRunID: 1, Status: "completed", Conclusion: "failure"}}}
	for i := range 149 {
		failing.Checks[fmt.Sprintf("check-%d", i)] = cistore.Check{Status: "completed", Conclusion: "success"}
	}
	for _, mode := range []string{"present", "failed read", "absent", "expired"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			ci := &windowTestCI{state: failing, present: true}
			r, _ := newWindowTestReconcile(t, ci)
			want := "head=head-7 queued=false failed=[ci-ok] checks=head-7 unread=[]"
			switch mode {
			case "failed read":
				ci.set(cistore.State{}, false, errors.New("the CI record could not be read"))
				want = "head=head-7 queued=false failed=[] checks= unread=[checks]"
			case "absent":
				ci.set(cistore.State{}, false, nil)
				want = "head=head-7 queued=false failed=[] checks= unread=[checks]"
			case "expired":
				if err := r.Pass(t.Context()); err != nil {
					t.Fatalf("the pass before the record expired: %v", err)
				}
				ci.set(cistore.State{}, false, nil)
				want = "head=head-7 queued=false failed=[ci-ok] checks=head-7 unread=[checks]"
			}
			if err := r.Pass(t.Context()); err != nil {
				t.Fatalf("Pass: %v", err)
			}
			if got := factsRow(t, r, 7); got != want {
				t.Fatalf("#7's facts = %s, want %s", got, want)
			}
			p := windowFactsOf(t, r, 7)
			ready := mergewindow.Ready(mergewindow.PullRequest{Number: 7, Head: p.Head.HeadSHA, FactsHead: p.Facts.HeadSHA,
				Approvals:    []mergewindow.Approval{{Reviewer: "alice", Commit: "head-7"}},
				FailedChecks: p.Facts.FailedChecks, ChecksHead: p.Facts.ChecksHead, Unread: p.Facts.Unread}, []string{"ci-ok"})
			if ready.Ready || (mode == "present") != (ready.Unread == "") {
				t.Fatalf("Ready(#7) = %+v; want not ready, with something unread unless the record was read", ready)
			}
			ci.set(cistore.State{Generation: 2, Checks: map[string]cistore.Check{"ci-ok": {CheckRunID: 2, Status: "completed", Conclusion: "success"}}}, true, nil)
			if err := r.Pass(t.Context()); err != nil {
				t.Fatalf("the pass after the record came: %v", err)
			}
			if got, want := factsRow(t, r, 7), "head=head-7 queued=false failed=[] checks=head-7 unread=[]"; got != want {
				t.Fatalf("#7's facts after the record came = %s, want %s", got, want)
			}
		})
	}
}

// A pass's pace in a heavy case: queries GitHub takes 11.1 s per 9 to answer, 9 search pages of
// one repository and 8 of the other, 36 pages of direct reads of 720 retained approvals, and the
// two queue reads, 55 queries in all. Each is followed by twice its duration, and the complete
// pass takes no more than 204 s.
func TestWindowReconcilePacesWithinThePassBound(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	for _, repo := range []string{"acme/widgets", "acme/other"} {
		if _, err := pool.Exec(ctx, `insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state) select $1, n, 'head-' || n, 'branch-' || n, 'main', 'open' from generate_series(1, 360) n`, repo); err != nil {
			t.Fatal(err)
		}
		if _, err := pool.Exec(ctx, `insert into pull_request_reviews (repo, number, reviewer, review_id, state, commit_sha, submitted_at) select $1, n, 'alice', n, 'APPROVED', 'head-' || n, now() from generate_series(1, 360) n`, repo); err != nil {
			t.Fatal(err)
		}
	}
	const took = 11100 * time.Millisecond / 9
	var mu sync.Mutex
	now := time.Now()
	queries := 0
	pages := map[string]int{}
	var waits []time.Duration
	fake := newFakeGitHub(t)
	fake.handle("POST /graphql", func(w http.ResponseWriter, req *http.Request) {
		var body struct {
			Query     string         `json:"query"`
			Variables map[string]any `json:"variables"`
		}
		if err := json.NewDecoder(req.Body).Decode(&body); err != nil {
			t.Error(err)
		}
		mu.Lock()
		defer mu.Unlock()
		queries++
		now = now.Add(took)
		data := map[string]any{"rateLimit": map[string]any{"cost": 1, "remaining": 4999}}
		switch {
		case strings.Contains(body.Query, "mergeQueue"):
			data["repository"] = map[string]any{"defaultBranchRef": map[string]any{"name": "main", "target": map[string]any{"oid": "base"}}, "mergeQueue": nil}
		case strings.Contains(body.Query, "search("):
			key := fmt.Sprint(body.Variables["query"])
			pages[key]++
			last := 9
			if strings.Contains(key, "acme/other") {
				last = 8
			}
			data["search"] = map[string]any{"pageInfo": map[string]any{"hasNextPage": pages[key] < last, "endCursor": fmt.Sprint(pages[key])}, "nodes": []any{}}
		default:
			repository := map[string]any{}
			for i := 0; ; i++ {
				n, ok := body.Variables[fmt.Sprintf("n%d", i)].(float64)
				if !ok {
					break
				}
				pull := windowTestPull(int(n), "main")
				pull["latestOpinionatedReviews"] = map[string]any{"nodes": []any{}, "pageInfo": map[string]any{"hasNextPage": false}}
				repository[fmt.Sprintf("p%d", i)] = pull
			}
			data["repository"] = repository
		}
		mustEncode(t, w, map[string]any{"data": data})
	})
	fake.handle("GET /repos/{owner}/{repo}/rules/branches/main", func(w http.ResponseWriter, _ *http.Request) { mustEncode(t, w, []any{}) })
	r := NewWindowReconcile(pool, fake.newTestClient(), &windowTestCI{present: true}, []string{"acme/widgets", "acme/other"}, nil)
	r.now = func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return now
	}
	r.wait = func(_ context.Context, d time.Duration) error {
		mu.Lock()
		defer mu.Unlock()
		waits = append(waits, d)
		now = now.Add(d)
		return nil
	}
	start := r.now()
	if err := r.Pass(ctx); err != nil {
		t.Fatalf("Pass: %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if queries != 55 || len(waits) != 55 {
		t.Fatalf("the pass made %d queries and %d waits, want 55 of each", queries, len(waits))
	}
	for _, wait := range waits {
		if wait != 2*took {
			t.Fatalf("a query of %s was followed by a wait of %s, want %s", took, wait, 2*took)
		}
	}
	if pass := now.Sub(start); pass > 204*time.Second {
		t.Fatalf("the complete pass took %s, want at most 204s", pass)
	}
}

// A stacked pull request whose events never said so: #9's base is #8's branch, and the search
// answers #9's stack, 3 of trunk main, in the GraphQL fields themselves. The pass records it at
// #9's head and base, and ReadWindow answers #9 and, through its chain, #8. No pass reads a pull
// request over REST. A stack field GitHub refuses marks #9's stack unread rather than no stack.
func TestWindowReconcileReadsAStackItsEventsMissed(t *testing.T) {
	t.Parallel()
	for _, refused := range []bool{false, true} {
		t.Run(fmt.Sprintf("refused=%t", refused), func(t *testing.T) {
			t.Parallel()
			r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
			seedWindowHead(t, t.Context(), r.pool, "acme/widgets", 8, "main")
			seedWindowHead(t, t.Context(), r.pool, "acme/widgets", 9, "branch-8")
			stacked := windowTestPull(9, "branch-8")
			stacked["stack"] = map[string]any{"number": 3, "baseRefName": "main", "size": 2}
			fake.mu.Lock()
			fake.pulls, fake.stackRefused = []map[string]any{stacked}, refused
			fake.mu.Unlock()
			for range 2 {
				if err := r.Pass(t.Context()); err != nil {
					t.Fatalf("Pass: %v", err)
				}
			}
			p := windowFactsOf(t, r, 9)
			if refused {
				if !slices.Contains(p.Facts.Unread, "stack") || p.Facts.StackNumber != nil || p.Facts.StackHead != "" {
					t.Fatalf("#9's facts after a refused stack = %+v, want its stack unread and no stack written", p.Facts)
				}
			} else {
				if p.Facts.StackNumber == nil || *p.Facts.StackNumber != 3 || p.Facts.StackBaseRef == nil || *p.Facts.StackBaseRef != "main" ||
					p.Facts.StackHead != "head-9" || p.Facts.StackBase != "branch-8" || slices.Contains(p.Facts.Unread, "stack") {
					t.Fatalf("#9's facts = %+v, want stack 3 of trunk main known at head-9 and branch-8", p.Facts)
				}
				windowFactsOf(t, r, 8)
			}
			fake.mu.Lock()
			defer fake.mu.Unlock()
			if fake.restPulls != 0 {
				t.Fatalf("two passes read a pull request over REST %d times, want none", fake.restPulls)
			}
		})
	}
}

// A queue read must not clear the pending refresh of a move committed after that read began.
func TestAReconcileWriteDoesNotUndoANewerEvent(t *testing.T) {
	t.Parallel()
	r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
	seedApprovedSeven(t, t.Context(), r.pool, "head-7")
	entered, release := make(chan struct{}), make(chan struct{})
	fake.mu.Lock()
	fake.pulls = nil
	fake.beforeQueue = sync.OnceFunc(func() { close(entered); <-release })
	fake.mu.Unlock()
	done := make(chan error, 1)
	go func() { done <- r.Pass(t.Context()) }()
	testwait.Receive(t, "the queue read began", entered)
	if _, err := RecordWindowEnvelope(t.Context(), r.pool, []string{"acme/widgets"}, `{"kind":"pr","repo":"acme/widgets","number":"7","action":"enqueued","head_sha":"head-7"}`); err != nil {
		t.Fatal(err)
	}
	close(release)
	if err := testwait.Receive(t, "the pass ended", done); err != nil {
		t.Fatalf("Pass: %v", err)
	}
	if got, want := windowQueueBasis(t, r, 7), `queued=false unread=true basis=""`; got != want {
		t.Fatalf("the pass changed the queue observation to %s, want %s", got, want)
	}
}

// A read that fails as a whole marks nothing unread: the facts the events wrote stand,
// and the repository's read_at stays at its last complete read, from which the evaluator says
// how long GitHub has not been read. One repository's failure does not stop the pass reading the
// next.
func TestAFailedReconcileMarksNothingUnread(t *testing.T) {
	t.Parallel()
	r, fake := newWindowTestReconcile(t, &windowTestCI{present: true}, "acme/widgets", "acme/other")
	if err := r.Pass(t.Context()); err != nil {
		t.Fatalf("the first pass: %v", err)
	}
	readAt := func(repo string) time.Time {
		t.Helper()
		var at time.Time
		if err := r.pool.QueryRow(t.Context(), `select read_at from merge_window_repositories where repo = $1`, repo).Scan(&at); err != nil {
			t.Fatalf("read_at of %s: %v", repo, err)
		}
		return at
	}
	widgets, other := readAt("acme/widgets"), readAt("acme/other")
	fake.mu.Lock()
	fake.failSearchOf = "acme/widgets"
	fake.mu.Unlock()
	err := r.Pass(t.Context())
	if err == nil || !strings.Contains(err.Error(), "acme/widgets") || strings.Contains(err.Error(), "acme/other") {
		t.Fatalf("the pass whose search of acme/widgets failed = %v, want an error naming acme/widgets alone", err)
	}
	if got, want := factsRow(t, r, 7), "head=head-7 queued=false failed=[] checks=head-7 unread=[]"; got != want {
		t.Fatalf("#7's facts after a failed search = %s, want %s as the first pass left them", got, want)
	}
	if got := readAt("acme/widgets"); !got.Equal(widgets) {
		t.Fatalf("acme/widgets' read_at = %v after a failed read, want %v", got, widgets)
	}
	if got := readAt("acme/other"); !got.After(other) {
		t.Fatalf("acme/other's read_at = %v, want it after %v: the failure of acme/widgets stopped its read", got, other)
	}
}

// A direct read GitHub answers null for one pull request marks that pull request's state and
// reviews unread, reads the others of the query, and completes the pass. The retained
// approvals are #20, which GitHub refuses, and #21, which it answers open and approved.
func TestTheDirectReadMarksOnlyThePullRequestGitHubRefused(t *testing.T) {
	t.Parallel()
	r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
	for _, n := range []int{20, 21} {
		seedWindowHead(t, t.Context(), r.pool, "acme/widgets", n, "main")
		if _, err := RecordWindowEnvelope(t.Context(), r.pool, []string{"acme/widgets"}, fmt.Sprintf(`{"kind":"review","action":"submitted","repo":"acme/widgets","number":"%d","head_sha":"head-%d","author":"bob","review_id":"%d","state":"approved","commit_id":"head-%d","submitted_at":"2026-01-01T00:00:00Z"}`, n, n, n, n)); err != nil {
			t.Fatal(err)
		}
	}
	fake.mu.Lock()
	fake.pulls, fake.direct[21] = nil, windowTestPull(21, "main")
	fake.mu.Unlock()
	if err := r.Pass(t.Context()); err != nil {
		t.Fatalf("Pass: %v", err)
	}
	if got, want := factsRow(t, r, 20), "head=head-20 queued=false failed=[] checks= unread=[checks reviews state]"; got != want {
		t.Fatalf("#20's facts = %s, want %s", got, want)
	}
	if got, want := factsRow(t, r, 21), "head=head-21 queued=false failed=[] checks=head-21 unread=[]"; got != want {
		t.Fatalf("#21's facts = %s, want %s", got, want)
	}
	if read, err := ReadWindow(t.Context(), r.pool, "acme/widgets"); err != nil || read.Repository == nil {
		t.Fatalf("the repository after the pass = %+v, %v; want its complete read recorded", read.Repository, err)
	}
}

// A retained approval of a pull request that closed is read once: the direct read finds it closed,
// which removes its reviews and its queue place, so the next pass does not read it again.
func TestAClosedPullRequestLeavesTheRetainedSet(t *testing.T) {
	t.Parallel()
	r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
	if _, err := RecordWindowEnvelope(t.Context(), r.pool, []string{"acme/widgets"}, `{"kind":"review","action":"submitted","repo":"acme/widgets","number":"30","head_sha":"head-30","author":"bob","review_id":"30","state":"approved","commit_id":"head-30","submitted_at":"2026-01-01T00:00:00Z"}`); err != nil {
		t.Fatal(err)
	}
	closed := windowTestPull(30, "main")
	closed["state"] = "MERGED"
	fake.mu.Lock()
	fake.direct[30] = closed
	fake.mu.Unlock()
	for range 2 {
		if err := r.Pass(t.Context()); err != nil {
			t.Fatalf("Pass: %v", err)
		}
	}
	var reviews int
	if err := r.pool.QueryRow(t.Context(), `select count(*) from pull_request_reviews where repo = 'acme/widgets' and number = 30`).Scan(&reviews); err != nil || reviews != 0 {
		t.Fatalf("the merged #30 keeps %d reviews (%v), want none", reviews, err)
	}
	fake.mu.Lock()
	defer fake.mu.Unlock()
	if fake.directReads != 1 {
		t.Fatalf("two passes read the merged #30 directly %d times, want once", fake.directReads)
	}
}

// Each writer of pull_request_reviews keys a reviewer by one spelling, GraphQL's: GitHub's webhooks
// and REST name an App's account `name[bot]`, and GraphQL's Bot.login names it `name`. A row for
// each writer, each with a bot and a person: the intake's review envelope, and the reconcile's
// search.
func TestBothWritersKeyAReviewerByOneSpelling(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, writer, login, want string
	}{
		{"the intake, a bot", "intake", "legion-reviewer[bot]", "legion-reviewer"},
		{"the intake, a person", "intake", "alice", "alice"},
		{"the reconcile, a bot as GraphQL names it", "reconcile", "legion-reviewer", "legion-reviewer"},
		{"the reconcile, a bot named as REST names it", "reconcile", "legion-reviewer[bot]", "legion-reviewer"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
			switch row.writer {
			case "intake":
				payload, err := json.Marshal(map[string]string{"kind": "review", "action": "submitted", "repo": "acme/widgets", "number": "7", "head_sha": "head-7",
					"author": row.login, "review_id": "70", "state": "approved", "commit_id": "head-7", "submitted_at": "2026-01-01T00:00:00Z"})
				if err != nil {
					t.Fatal(err)
				}
				if _, err := RecordWindowEnvelope(t.Context(), r.pool, []string{"acme/widgets"}, string(payload)); err != nil {
					t.Fatal(err)
				}
			case "reconcile":
				pull := windowTestPull(7, "main")
				pull["latestOpinionatedReviews"] = map[string]any{"pageInfo": map[string]any{"hasNextPage": false}, "nodes": []any{
					map[string]any{"databaseId": 70, "state": "APPROVED", "submittedAt": "2026-01-01T00:00:00Z", "author": map[string]any{"login": row.login}, "commit": map[string]any{"oid": "head-7"}},
				}}
				fake.mu.Lock()
				fake.pulls = []map[string]any{pull}
				fake.mu.Unlock()
				if err := r.Pass(t.Context()); err != nil {
					t.Fatalf("Pass: %v", err)
				}
			}
			var reviewers []string
			for _, review := range windowFactsOf(t, r, 7).Reviews {
				reviewers = append(reviewers, review.Reviewer)
			}
			if !slices.Equal(reviewers, []string{row.want}) {
				t.Fatalf("the %s wrote %q's review under %q, want %q", row.writer, row.login, reviewers, row.want)
			}
		})
	}
}

// A stack GitHub answers without its number or trunk is no answer about the stack: that pull
// request's stack is marked unread, nothing is written as its stack, and the pass reads the rest.
func TestAnIncompleteStackMarksOnlyItsStackUnread(t *testing.T) {
	t.Parallel()
	r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
	pull := windowTestPull(7, "main")
	pull["stack"] = map[string]any{"number": 3, "baseRefName": nil, "size": 2}
	fake.mu.Lock()
	fake.pulls = []map[string]any{pull}
	fake.mu.Unlock()
	if err := r.Pass(t.Context()); err != nil {
		t.Fatalf("an incomplete stack failed the read of the repository: %v", err)
	}
	p := windowFactsOf(t, r, 7)
	if !slices.Contains(p.Facts.Unread, "stack") || p.Facts.StackHead != "" || p.Facts.StackNumber != nil {
		t.Fatalf("#7's facts after an incomplete stack = %+v, want its stack unread and none written", p.Facts)
	}
	if len(p.Reviews) != 1 {
		t.Fatalf("#7's reviews = %+v, want alice's approval read beside the stack", p.Reviews)
	}
}

// A partial queue read retains the last observed membership but marks it unread. Only a later
// queue read can reestablish that membership.
func TestAQueueEntryWithNoPullRequestMarksTheQueuedRowsUnread(t *testing.T) {
	t.Parallel()
	r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
	seedWindowHead(t, t.Context(), r.pool, "acme/widgets", 8, "main")
	fake.mu.Lock()
	fake.pulls = append(fake.pulls, windowTestPull(8, "main"))
	queued := map[string]any{"headCommit": map[string]any{"oid": "group-9"}, "pullRequest": map[string]any{"number": 8, "headRefOid": "head-8"}}
	fake.queue = []any{queued}
	fake.mu.Unlock()
	if err := r.Pass(t.Context()); err != nil {
		t.Fatalf("initial queue read: %v", err)
	}
	fake.mu.Lock()
	fake.queue = []any{map[string]any{"headCommit": map[string]any{"oid": "group-9"}, "pullRequest": nil}}
	fake.mu.Unlock()
	if err := r.Pass(t.Context()); err != nil {
		t.Fatalf("a queue entry with no pull request failed the read of the repository: %v", err)
	}
	read, err := ReadWindow(t.Context(), r.pool, "acme/widgets")
	if err != nil || read.Repository == nil || !slices.Equal(read.MergeGroups, []string{"group-9"}) {
		t.Fatalf("after a partial queue: repository %+v, groups %v, %v; want the read recorded and group-9", read.Repository, read.MergeGroups, err)
	}
	facts := windowFactsOf(t, r, 8).Facts
	ready := mergewindow.Ready(mergewindow.PullRequest{Number: 8, Head: "head-8", FactsHead: facts.HeadSHA, Queued: facts.Queued, Unread: facts.Unread}, []string{"ci-ok"})
	if !facts.Queued || !slices.Contains(facts.Unread, mergewindow.UnreadQueue) || ready.Ready || ready.Unread == "" {
		t.Fatalf("#8 after a partial queue read = %+v, Ready %+v; want prior membership unread and not ready", facts, ready)
	}
	fake.mu.Lock()
	fake.queue = []any{queued}
	fake.mu.Unlock()
	if err := r.Pass(t.Context()); err != nil {
		t.Fatalf("Pass: %v", err)
	}
	if got, want := factsRow(t, r, 8), "head=head-8 queued=true failed=[] checks=head-8 unread=[]"; got != want {
		t.Fatalf("#8 after a complete queue read confirms its queue place = %s, want %s", got, want)
	}
	fake.mu.Lock()
	fake.queue = nil
	fake.mu.Unlock()
	if err := r.Pass(t.Context()); err != nil {
		t.Fatalf("Pass: %v", err)
	}
	if windowFactsOf(t, r, 8).Facts.Queued {
		t.Fatal("a complete queue read with no entry left #8 queued")
	}
}

// An open pull request the read returns and no event wrote a head row for gets one, as the
// delivery reconcile writes it, so the window reads it: without the row it would be no subject
// and hold nothing.
func TestAPullRequestNoEventReachedGetsItsHeadRow(t *testing.T) {
	t.Parallel()
	r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
	fake.mu.Lock()
	fake.pulls = []map[string]any{windowTestPull(11, "main")}
	fake.rest[11] = map[string]any{
		"number": 11, "title": "an approved change", "body": "", "html_url": "https://github.com/acme/widgets/pull/11",
		"state": "open", "merged": false, "updated_at": "2026-03-01T00:00:00Z",
		"head": map[string]any{"ref": "branch-11", "sha": "head-11", "repo": map[string]any{"full_name": "acme/widgets"}},
		"base": map[string]any{"ref": "main"},
	}
	fake.mu.Unlock()
	if err := r.Pass(t.Context()); err != nil {
		t.Fatalf("Pass: %v", err)
	}
	p := windowFactsOf(t, r, 11)
	if p.Head.HeadSHA != "head-11" || p.Head.BaseRef != "main" || len(p.Reviews) != 1 {
		t.Fatalf("#11 = %+v; want its head row at head-11 on main and alice's approval", p)
	}
	fake.mu.Lock()
	reads := fake.restPulls
	fake.mu.Unlock()
	if err := r.Pass(t.Context()); err != nil {
		t.Fatalf("Pass: %v", err)
	}
	fake.mu.Lock()
	defer fake.mu.Unlock()
	if fake.restPulls != reads {
		t.Fatalf("a second pass read #11 over REST again (%d reads, want %d): its head row is written", fake.restPulls, reads)
	}
}

// A merge group GitHub destroyed while a queue read that still listed it was in flight stays
// destroyed: the read's record of the group cannot open it again, and ReadWindow answers no
// destroyed group.
func TestADestroyedMergeGroupStaysDestroyed(t *testing.T) {
	t.Parallel()
	r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
	fake.mu.Lock()
	fake.queue = []any{map[string]any{"headCommit": map[string]any{"oid": "group-9"}, "pullRequest": map[string]any{"number": 7, "headRefOid": "head-7"}}}
	fake.beforeQueue = sync.OnceFunc(func() {
		if _, err := RecordWindowEnvelope(t.Context(), r.pool, []string{"acme/widgets"}, `{"kind":"merge_group","action":"destroyed","repo":"acme/widgets","head_sha":"group-9","head_ref":"queue","base_sha":"base"}`); err != nil {
			t.Error(err)
		}
	})
	fake.mu.Unlock()
	if err := r.Pass(t.Context()); err != nil {
		t.Fatalf("Pass: %v", err)
	}
	if read, err := ReadWindow(t.Context(), r.pool, "acme/widgets"); err != nil || len(read.MergeGroups) != 0 {
		t.Fatalf("the merge groups after a queue read that listed a group destroyed during it = %v, %v; want none", read.MergeGroups, err)
	}
}

// The reconcile's own write of the base never undoes a push event that moved it during the
// pass: a pass that began at b1 and read b1 from GitHub keeps the b2 a push wrote meanwhile.
func TestAReconcileDoesNotMoveTheBaseBackOverAPush(t *testing.T) {
	t.Parallel()
	r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
	if _, err := r.pool.Exec(t.Context(), `
		insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
		values ('acme/widgets', 'main', 'base', '{}', now())`); err != nil {
		t.Fatal(err)
	}
	fake.mu.Lock()
	fake.beforeQueue = sync.OnceFunc(func() {
		if _, err := RecordWindowEnvelope(t.Context(), r.pool, []string{"acme/widgets"}, `{"kind":"push","repo":"acme/widgets","ref":"refs/heads/main","before":"base","after":"b2"}`); err != nil {
			t.Error(err)
		}
	})
	fake.mu.Unlock()
	if err := r.Pass(t.Context()); err != nil {
		t.Fatalf("Pass: %v", err)
	}
	if read, err := ReadWindow(t.Context(), r.pool, "acme/widgets"); err != nil || read.Repository == nil || read.Repository.BaseSHA != "b2" {
		t.Fatalf("the base after a pass that read base and a push to b2 during it = %+v, %v; want b2", read.Repository, err)
	}
}

// The reconcile's read of a head's CI record and the head's settlements reduce into one checks
// fact by the same order (packages/contracts/README.md): the listener's record can be a partial
// view of the head (recreated after its TTL, or read before a webhook reached it), so a record
// that leaves out a check the settlements found failed keeps that failure, a record older than a
// settlement of the same runs changes nothing, and a newer run of the check clears it.
func TestWindowReconcilePreservesCheckFacts(t *testing.T) {
	t.Parallel()
	red := windowSettlement("head-7", 3, []windowSettledRun{{"ci-ok", 900, "failure"}})
	for _, row := range []struct {
		name       string
		settlement cistore.Summary
		record     cistore.State
		want       string
	}{
		{"a readable record that leaves out the red check", red,
			cistore.State{Generation: 4, Checks: map[string]cistore.Check{"lint": {Name: "lint", CheckRunID: 950, Status: "completed", Conclusion: "success"}}},
			"checks=head-7 failed=[ci-ok] unread=false"},
		{"a record of the same run at an older generation", windowSettlement("head-7", 5, []windowSettledRun{{"ci-ok", 900, "failure"}}),
			cistore.State{Generation: 4, Checks: map[string]cistore.Check{"ci-ok": {Name: "ci-ok", CheckRunID: 900, Status: "in_progress"}}},
			"checks=head-7 failed=[ci-ok] unread=false"},
		{"a later green run of the red check", red,
			cistore.State{Generation: 6, Checks: map[string]cistore.Check{"ci-ok": {Name: "ci-ok", CheckRunID: 901, Status: "completed", Conclusion: "success"}}},
			"checks=head-7 failed=[] unread=false"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r, _ := newWindowTestReconcile(t, &windowTestCI{state: row.record, present: true})
			recordWindowSettlement(t, t.Context(), r.pool, row.settlement)
			if err := r.Pass(t.Context()); err != nil {
				t.Fatalf("Pass: %v", err)
			}
			if got := windowCurrentChecks(t, t.Context(), r.pool); got != row.want {
				t.Fatalf("#7's checks after the pass = %s, want %s", got, row.want)
			}
		})
	}
}

// windowQueueBasis is #n's queue place as ReadWindow answers it, and whether Ready finds it
// ready on the queued basis alone (no approval is given).
func windowQueueBasis(t *testing.T, r *WindowReconcile, n int) string {
	t.Helper()
	facts := windowFactsOf(t, r, n).Facts
	ready := mergewindow.Ready(mergewindow.PullRequest{Number: n, Head: fmt.Sprintf("head-%d", n), FactsHead: facts.HeadSHA, Queued: facts.Queued, Unread: facts.Unread}, []string{"ci-ok"})
	return fmt.Sprintf("queued=%t unread=%t basis=%q", facts.Queued, slices.Contains(facts.Unread, mergewindow.UnreadQueue), ready.Basis)
}

// GitHub leaves a pull request's updated_at as it is when the pull request enters or leaves the
// merge queue, so every queue move of one pull request can carry the same time, and Dispatch's
// redelivery can replay one an hour later. A queue move is a reason to read the queue, never the
// queue's answer: until a read of the queue that began after it, the pull request is ready on no
// queued basis, and the read's answer is what it holds after.
func TestQueueRefreshReadsCurrentMembership(t *testing.T) {
	t.Parallel()
	const tied = "2026-11-29T12:53:35Z"
	move := func(action string) string {
		return fmt.Sprintf(`{"kind":"pr","repo":"acme/widgets","number":"7","action":%q,"head_sha":"head-7","base_ref":"main","draft":"false","updated_at":%q}`, action, tied)
	}
	record := func(t *testing.T, r *WindowReconcile, payloads ...string) {
		t.Helper()
		for _, payload := range payloads {
			if _, err := RecordWindowEnvelope(t.Context(), r.pool, []string{"acme/widgets"}, payload); err != nil {
				t.Fatal(err)
			}
		}
	}
	t.Run("tied moves replayed before the reconciliation", func(t *testing.T) {
		t.Parallel()
		r, _ := newWindowTestReconcile(t, &windowTestCI{present: true})
		seedApprovedSeven(t, t.Context(), r.pool, "head-7")
		record(t, r, move("enqueued"), move("dequeued"), move("enqueued"))
		if got, want := windowQueueBasis(t, r, 7), `queued=false unread=true basis=""`; got != want {
			t.Fatalf("#7 after tied queue moves and no read = %s, want %s", got, want)
		}
		if err := r.Pass(t.Context()); err != nil {
			t.Fatalf("Pass: %v", err)
		}
		if got, want := windowQueueBasis(t, r, 7), `queued=false unread=false basis=""`; got != want {
			t.Fatalf("#7 after a queue read that holds no entry = %s, want %s", got, want)
		}
	})
	t.Run("a tied move replayed after the reconciliation", func(t *testing.T) {
		t.Parallel()
		r, _ := newWindowTestReconcile(t, &windowTestCI{present: true})
		if err := r.Pass(t.Context()); err != nil {
			t.Fatalf("Pass: %v", err)
		}
		record(t, r, move("enqueued"))
		if got, want := windowQueueBasis(t, r, 7), `queued=false unread=true basis=""`; got != want {
			t.Fatalf("#7 after an enqueue replayed after the read = %s, want %s", got, want)
		}
	})
	t.Run("a move during a queue read needs another read", func(t *testing.T) {
		t.Parallel()
		r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
		ctx, cancel := context.WithCancel(t.Context())
		leases, err := r.pool.Leases()
		if err != nil {
			cancel()
			t.Fatal(err)
		}
		lease, err := leases.For(windowReconcileLease)
		if err != nil {
			cancel()
			t.Fatal(err)
		}
		hub := &pglisten.Hub{Owner: "window-test", Dial: r.pool.Listener}
		wake := hub.Wake(MergeWindowQueueChannel)
		listenerDone, runnerDone := make(chan struct{}), make(chan struct{})
		go func() { defer close(listenerDone); hub.Run(ctx) }()
		go func() { defer close(runnerDone); r.Run(ctx, lease, wake) }()
		t.Cleanup(func() { cancel(); <-runnerDone; <-listenerDone })
		readAt := func() (time.Time, bool) {
			read, err := ReadWindow(ctx, r.pool, "acme/widgets")
			if err != nil {
				t.Fatal(err)
			}
			if read.Repository == nil {
				return time.Time{}, false
			}
			return read.Repository.ReadAt, true
		}
		boot := testwait.Until(t, "the initial full reconcile", readAt)
		entered, release := make(chan struct{}), make(chan struct{})
		fake.mu.Lock()
		fake.queue = []any{map[string]any{"pullRequest": map[string]any{"number": 7, "headRefOid": "head-7"}, "headCommit": map[string]any{"oid": "group-7"}}}
		fake.beforeQueue = func() {
			select {
			case entered <- struct{}{}:
			case <-ctx.Done():
				return
			}
			select {
			case <-release:
			case <-ctx.Done():
			}
		}
		fake.mu.Unlock()
		waitForRead := func() {
			t.Helper()
			select {
			case <-entered:
			case <-testwait.Context(t).Done():
				t.Fatal("no queue read followed the committed queue move")
			}
		}
		record(t, r, move("enqueued"))
		waitForRead()
		record(t, r, move("dequeued"))
		release <- struct{}{}
		waitForRead()
		if got, want := windowQueueBasis(t, r, 7), `queued=false unread=true basis=""`; got != want {
			t.Fatalf("read predating the second move recorded %s, want %s", got, want)
		}
		release <- struct{}{}
		testwait.Until(t, "the queue read following the second move", func() (string, bool) {
			basis := windowQueueBasis(t, r, 7)
			return basis, basis == `queued=true unread=false basis="queued"`
		})
		if at, _ := readAt(); !at.Equal(boot) {
			t.Fatalf("a queue move repeated the full reconcile: %s became %s", boot, at)
		}
	})
	t.Run("a refusal retains the observation and a successful read releases the retry", func(t *testing.T) {
		t.Parallel()
		r, fake := newWindowTestReconcile(t, &windowTestCI{})
		ctx := t.Context()
		fake.mu.Lock()
		fake.pulls = nil
		fake.queue = []any{map[string]any{"pullRequest": map[string]any{"number": 7, "headRefOid": "head-7"}, "headCommit": map[string]any{"oid": "group-7"}}}
		fake.mu.Unlock()
		record(t, r, move("enqueued"))
		if err := r.RefreshQueues(ctx); err != nil {
			t.Fatal(err)
		}
		if got, want := windowQueueBasis(t, r, 7), `queued=true unread=false basis="queued"`; got != want {
			t.Fatalf("initial queue read = %s, want %s", got, want)
		}
		fake.mu.Lock()
		fake.queue, fake.queueRefused = nil, true
		fake.mu.Unlock()
		record(t, r, move("dequeued"))
		if err := r.RefreshQueues(ctx); err == nil {
			t.Fatal("a refused queue read returned success")
		}
		const pending = `queued=true unread=true basis=""`
		if got := windowQueueBasis(t, r, 7); got != pending {
			t.Fatalf("refused queue read = %s, want %s", got, pending)
		}
		fake.mu.Lock()
		reads := fake.queueReads
		fake.mu.Unlock()
		if err := r.RefreshQueues(ctx); err != nil {
			t.Fatalf("wake during retry delay: %v", err)
		}
		fake.mu.Lock()
		if got := fake.queueReads; got != reads {
			fake.mu.Unlock()
			t.Fatalf("wake during retry delay made %d queue reads, want %d", got, reads)
		}
		fake.queueRefused = false
		fake.beforeQueue = func() {
			if _, err := RecordWindowEnvelope(ctx, r.pool, []string{"acme/widgets"}, move("dequeued")); err != nil {
				t.Errorf("record move while the read is in flight: %v", err)
			}
		}
		fake.mu.Unlock()
		if err := r.Pass(ctx); err != nil {
			t.Fatal(err)
		}
		if got := windowQueueBasis(t, r, 7); got != pending {
			t.Fatalf("read that began before the new queue move = %s, want %s", got, pending)
		}
		fake.mu.Lock()
		fake.beforeQueue = nil
		fake.mu.Unlock()
		if err := r.RefreshQueues(ctx); err != nil {
			t.Fatal(err)
		}
		fake.mu.Lock()
		gotReads := fake.queueReads
		fake.mu.Unlock()
		if gotReads != reads+2 {
			t.Fatalf("complete pass and the following refresh made %d queue reads, want 2", gotReads-reads)
		}
		window, err := ReadWindow(ctx, r.pool, "acme/widgets")
		if err != nil {
			t.Fatal(err)
		}
		if len(window.PullRequests) != 0 {
			t.Fatalf("the departure should leave no verdict candidates, got %+v", window.PullRequests)
		}
	})
}

// A merge group GitHub destroyed, and one no queue entry heads for an hour, stays closed for as
// long as Dispatch's webhook redelivery can bring its checks_requested back (72 hours): a late
// checks_requested opens neither again. A group destroyed longer ago than that is deleted.
func TestAPrunedMergeGroupDoesNotOpenAgain(t *testing.T) {
	t.Parallel()
	r, _ := newWindowTestReconcile(t, &windowTestCI{present: true})
	group := func(action, head string) string {
		return fmt.Sprintf(`{"kind":"merge_group","action":%q,"repo":"acme/widgets","head_sha":%q,"head_ref":"queue","base_sha":"base"}`, action, head)
	}
	for _, payload := range []string{group("checks_requested", "destroyed"), group("destroyed", "destroyed"), group("checks_requested", "abandoned"), group("checks_requested", "ancient"), group("destroyed", "ancient")} {
		if _, err := RecordWindowEnvelope(t.Context(), r.pool, []string{"acme/widgets"}, payload); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := r.pool.Exec(t.Context(), `
		update merge_window_merge_groups set received_at = now() - interval '2 hours',
			destroyed_at = case when head_sha = 'ancient' then now() - interval '73 hours' when destroyed_at is not null then now() - interval '2 hours' end`); err != nil {
		t.Fatal(err)
	}
	if err := r.Pass(t.Context()); err != nil {
		t.Fatalf("Pass: %v", err)
	}
	for _, payload := range []string{group("checks_requested", "destroyed"), group("checks_requested", "abandoned")} {
		if _, err := RecordWindowEnvelope(t.Context(), r.pool, []string{"acme/widgets"}, payload); err != nil {
			t.Fatal(err)
		}
	}
	if read, err := ReadWindow(t.Context(), r.pool, "acme/widgets"); err != nil || len(read.MergeGroups) != 0 {
		t.Fatalf("the open merge groups after late checks_requested of a destroyed and a pruned group = %v, %v; want none", read.MergeGroups, err)
	}
	var ancient int
	if err := r.pool.QueryRow(t.Context(), `select count(*) from merge_window_merge_groups where head_sha = 'ancient'`).Scan(&ancient); err != nil || ancient != 0 {
		t.Fatalf("the group destroyed 73 hours ago has %d rows (%v), want none", ancient, err)
	}
}

// A pull request whose opinionated reviews run past windowReviewPages pages is not read to their
// end: its reviews are marked unread after that many pages, and the pass reads the rest of the
// repository. #7's approval event came before the pass, so Dispatch holds #7 as approved.
func TestTheReviewPagesOfOnePullRequestAreBounded(t *testing.T) {
	t.Parallel()
	r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
	if _, err := RecordWindowEnvelope(t.Context(), r.pool, []string{"acme/widgets"}, `{"kind":"review","action":"submitted","repo":"acme/widgets","number":"7","head_sha":"head-7","author":"bob","review_id":"70","state":"approved","commit_id":"head-7","submitted_at":"2026-01-01T00:00:00Z"}`); err != nil {
		t.Fatal(err)
	}
	pull := windowTestPull(7, "main")
	pull["latestOpinionatedReviews"].(map[string]any)["pageInfo"] = map[string]any{"hasNextPage": true, "endCursor": "page-0"}
	fake.mu.Lock()
	fake.pulls, fake.endlessReviews = []map[string]any{pull}, true
	fake.mu.Unlock()
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	if err := r.Pass(ctx); err != nil {
		t.Fatalf("Pass over a pull request with endless review pages: %v", err)
	}
	if p := windowFactsOf(t, r, 7); !slices.Contains(p.Facts.Unread, mergewindow.UnreadReviews) {
		t.Fatalf("#7's facts after endless review pages = %+v, want its reviews unread", p.Facts)
	}
	fake.mu.Lock()
	defer fake.mu.Unlock()
	if fake.reviewPages != windowReviewPages-1 {
		t.Fatalf("the pass read %d further pages of #7's reviews, want %d: %d pages in all", fake.reviewPages, windowReviewPages-1, windowReviewPages)
	}
}

// A queue refresh reads through the reconcile's own pace: three queue moves of three pull
// requests fold into one read of the queue, that read's query is followed by a wait of twice the
// query's time, as every query of a complete pass is (githubapp.GraphQLWait at
// WindowGraphQLTimePerMinute), and a refresh with no move left to answer asks GitHub nothing.
func TestAQueueRefreshKeepsTheWindowsGraphQLPace(t *testing.T) {
	t.Parallel()
	r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
	const took = 1234 * time.Millisecond
	var mu sync.Mutex
	clock := time.Now()
	var waits []time.Duration
	// Each reading of the clock is one query's time after the one before, so each query, timed
	// from one reading to the next, takes took.
	r.now = func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		clock = clock.Add(took)
		return clock
	}
	r.wait = func(_ context.Context, d time.Duration) error {
		mu.Lock()
		defer mu.Unlock()
		waits = append(waits, d)
		return nil
	}
	for _, move := range []string{
		`{"kind":"pr","repo":"acme/widgets","number":"7","action":"enqueued","head_sha":"head-7"}`,
		`{"kind":"pr","repo":"acme/widgets","number":"8","action":"dequeued","head_sha":"head-8"}`,
		`{"kind":"pr","repo":"acme/widgets","number":"9","action":"synchronize","head_sha":"head-9"}`,
	} {
		if _, err := RecordWindowEnvelope(t.Context(), r.pool, []string{"acme/widgets"}, move); err != nil {
			t.Fatal(err)
		}
	}
	for range 2 {
		if err := r.RefreshQueues(t.Context()); err != nil {
			t.Fatalf("RefreshQueues: %v", err)
		}
	}
	var waiting int
	if err := r.pool.QueryRow(t.Context(), `select count(*) from pull_request_window_facts where queue_request is not null`).Scan(&waiting); err != nil || waiting != 0 {
		t.Fatalf("%d rows still wait for a queue read (%v), want none", waiting, err)
	}
	fake.mu.Lock()
	reads := fake.queueReads
	fake.mu.Unlock()
	mu.Lock()
	defer mu.Unlock()
	if reads != 1 || !slices.Equal(waits, []time.Duration{2 * took}) {
		t.Fatalf("two refreshes after three moves read the queue %d times with waits %v, want one read and a wait of %s", reads, waits, 2*took)
	}
}

// windowCapture is one of testdata/window_*.json, an answer of GitHub's that TestWindowReconcileLive
// captured from cybermonklabs/legion: the request's variables, and GitHub's response.
func windowCapture(t *testing.T, kind string) (map[string]any, json.RawMessage) {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", "window_"+kind+".json"))
	if err != nil {
		t.Fatalf("read the captured %s answer: %v", kind, err)
	}
	var capture struct {
		Request struct {
			Variables map[string]any `json:"variables"`
		} `json:"request"`
		Response json.RawMessage `json:"response"`
	}
	if err := json.Unmarshal(data, &capture); err != nil {
		t.Fatalf("decode the captured %s answer: %v", kind, err)
	}
	return capture.Request.Variables, capture.Response
}

// The reconcile reads GitHub's own answers as TestWindowReconcileLive captured them from
// cybermonklabs/legion (testdata/window_*.json): its merge queue, the first page of its approval
// search, served as the last, a direct read of a merged pull request, and its branch rules. Each
// searched pull request is recorded at its head with each of its opinionated reviews, each queue
// entry is queued and its head a merge group, the rules give ci-ok, pr-title and the CodeQL tool,
// and the merged pull request leaves the retained set.
func TestWindowReconcileReadsGitHubsCapturedAnswers(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	_, queue := windowCapture(t, "queue")
	_, searched := windowCapture(t, "search")
	directVariables, direct := windowCapture(t, "direct")
	_, rules := windowCapture(t, "rules")
	var page struct {
		Data struct {
			Search struct {
				PageInfo map[string]any `json:"pageInfo"`
				Nodes    []struct {
					Number  int    `json:"number"`
					Head    string `json:"headRefOid"`
					Reviews struct {
						PageInfo windowPage `json:"pageInfo"`
						Nodes    []struct {
							State string `json:"state"`
						} `json:"nodes"`
					} `json:"latestOpinionatedReviews"`
				} `json:"nodes"`
			} `json:"search"`
			RateLimit any `json:"rateLimit"`
		} `json:"data"`
	}
	if err := json.Unmarshal(searched, &page); err != nil {
		t.Fatal(err)
	}
	var lastPage map[string]any
	if err := json.Unmarshal(searched, &lastPage); err != nil {
		t.Fatal(err)
	}
	lastPage["data"].(map[string]any)["search"].(map[string]any)["pageInfo"].(map[string]any)["hasNextPage"] = false
	var queued struct {
		Data struct {
			Repository struct {
				Queue struct {
					Entries struct {
						Nodes []struct {
							Head struct {
								OID string `json:"oid"`
							} `json:"headCommit"`
							Pull struct {
								Number int `json:"number"`
							} `json:"pullRequest"`
						} `json:"nodes"`
					} `json:"entries"`
				} `json:"mergeQueue"`
			} `json:"repository"`
		} `json:"data"`
	}
	if err := json.Unmarshal(queue, &queued); err != nil {
		t.Fatal(err)
	}
	merged := int(directVariables["n0"].(float64))
	var directAnswer struct {
		Data struct {
			Repository map[string]json.RawMessage `json:"repository"`
		} `json:"data"`
	}
	if err := json.Unmarshal(direct, &directAnswer); err != nil || directAnswer.Data.Repository["p0"] == nil {
		t.Fatalf("decode the captured direct read: %v", err)
	}
	if len(page.Data.Search.Nodes) == 0 || len(queued.Data.Repository.Queue.Entries.Nodes) == 0 {
		t.Fatalf("the captures hold %d searched and %d queued pull requests, want some of each", len(page.Data.Search.Nodes), len(queued.Data.Repository.Queue.Entries.Nodes))
	}
	fake := newFakeGitHub(t)
	fake.handle("POST /graphql", func(w http.ResponseWriter, req *http.Request) {
		var body struct {
			Query     string         `json:"query"`
			Variables map[string]any `json:"variables"`
		}
		if err := json.NewDecoder(req.Body).Decode(&body); err != nil {
			t.Error(err)
		}
		switch {
		case strings.Contains(body.Query, "mergeQueue"):
			_, _ = w.Write(queue)
		case strings.Contains(body.Query, "search("):
			mustEncode(t, w, lastPage)
		case strings.Contains(body.Query, "pullRequest(number:$n0)"):
			// The captured merged pull request where the batch asks for it; a queued pull request
			// beyond the captured search page, which no capture answers, null as a refusal.
			repository := map[string]any{}
			var errs []any
			for i := 0; ; i++ {
				alias := fmt.Sprintf("p%d", i)
				n, ok := body.Variables[fmt.Sprintf("n%d", i)].(float64)
				if !ok {
					break
				}
				if int(n) == merged {
					repository[alias] = directAnswer.Data.Repository["p0"]
					continue
				}
				repository[alias] = nil
				errs = append(errs, map[string]any{"type": "NOT_FOUND", "message": "not captured", "path": []any{"repository", alias}})
			}
			mustEncode(t, w, map[string]any{"data": map[string]any{"repository": repository}, "errors": errs})
		default:
			t.Errorf("a query the captures do not answer: %s %v", body.Query, body.Variables)
			http.Error(w, "not captured", http.StatusInternalServerError)
		}
	})
	fake.handle("GET /repos/cybermonklabs/legion/rules/branches/main", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write(rules) })
	if _, err := pool.Exec(ctx, `
		insert into pull_request_reviews (repo, number, reviewer, review_id, state, commit_sha, submitted_at)
		values ('cybermonklabs/legion', $1, 'alice', 1, 'APPROVED', 'old', now())`, merged); err != nil {
		t.Fatal(err)
	}
	r := NewWindowReconcile(pool, fake.newTestClient(), &windowTestCI{present: true}, []string{"cybermonklabs/legion"}, nil)
	r.wait = func(context.Context, time.Duration) error { return nil }
	if err := r.Pass(ctx); err != nil {
		t.Fatalf("Pass over the captured answers: %v", err)
	}
	for _, pull := range page.Data.Search.Nodes {
		if pull.Reviews.PageInfo.HasNextPage {
			t.Fatalf("the captured #%d has a second page of reviews, which this test does not serve", pull.Number)
		}
		var head string
		var reviews int
		if err := pool.QueryRow(ctx, `
			select f.head_sha, (select count(*) from pull_request_reviews r where r.repo = f.repo and r.number = f.number)
			from pull_request_window_facts f where f.repo = 'cybermonklabs/legion' and f.number = $1`, pull.Number).Scan(&head, &reviews); err != nil {
			t.Fatalf("the facts of the searched #%d: %v", pull.Number, err)
		}
		if head != pull.Head || reviews != len(pull.Reviews.Nodes) {
			t.Fatalf("the searched #%d is recorded at %s with %d reviews, want %s with %d", pull.Number, head, reviews, pull.Head, len(pull.Reviews.Nodes))
		}
	}
	for _, entry := range queued.Data.Repository.Queue.Entries.Nodes {
		var isQueued, isGroup bool
		if err := pool.QueryRow(ctx, `
			select coalesce((select queued from pull_request_window_facts where repo = 'cybermonklabs/legion' and number = $1), false),
				exists (select 1 from merge_window_merge_groups where repo = 'cybermonklabs/legion' and head_sha = $2)`,
			entry.Pull.Number, entry.Head.OID).Scan(&isQueued, &isGroup); err != nil || !isQueued || !isGroup {
			t.Fatalf("the queue entry #%d at %s: queued %t, a merge group %t (%v); want both", entry.Pull.Number, entry.Head.OID, isQueued, isGroup, err)
		}
	}
	read, err := ReadWindow(ctx, pool, "cybermonklabs/legion")
	if err != nil || read.Repository == nil || !slices.Equal(read.Repository.RequiredChecks, []string{"CodeQL", "ci-ok", "pr-title"}) {
		t.Fatalf("the repository = %+v, %v; want the required CodeQL, ci-ok and pr-title", read.Repository, err)
	}
	var left int
	if err := pool.QueryRow(ctx, `select count(*) from pull_request_reviews where repo = 'cybermonklabs/legion' and number = $1`, merged).Scan(&left); err != nil || left != 0 {
		t.Fatalf("the merged #%d keeps %d reviews (%v), want none", merged, left, err)
	}
}
