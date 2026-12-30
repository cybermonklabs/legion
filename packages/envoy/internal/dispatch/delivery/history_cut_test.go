package delivery

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var errTestHistoryDeadline = errors.New("the test's history deadline passed")

type cutConsumer string

const (
	cutStore           cutConsumer = "a writer's store"
	cutAnswers         cutConsumer = "a read-only caller's answers"
	cutReadThrough     cutConsumer = "a recorded result's read-through"
	cutRefresh         cutConsumer = "a writer's refresh"
	cutReadOnlyRefresh cutConsumer = "a read-only refresh"
)

var cutConsumers = []cutConsumer{cutStore, cutAnswers, cutReadThrough, cutRefresh, cutReadOnlyRefresh}

type sendRequest func(*http.Request) (*http.Response, error)

type cutTransport struct {
	base   http.RoundTripper
	around func(r *http.Request, send sendRequest) (*http.Response, error)
}

func (c *cutTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if c.around == nil {
		return c.base.RoundTrip(r)
	}
	return c.around(r, c.base.RoundTrip)
}

func answeredInMemory(r *http.Request, send sendRequest) (*http.Response, error) {
	response, err := send(r.WithContext(context.WithoutCancel(r.Context())))
	if err != nil {
		return nil, err
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if err != nil {
		return nil, err
	}
	response.Body = io.NopCloser(bytes.NewReader(body))
	return response, nil
}

var pullReadPath = regexp.MustCompile(`/pulls/[0-9]+$`)

func armsHistoryRead(r *http.Request) bool {
	return r.Method == http.MethodGet && (strings.HasSuffix(r.URL.Path, "/pulls") || pullReadPath.MatchString(r.URL.Path))
}

func isTokenMint(r *http.Request) bool {
	return r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/access_tokens")
}

func isComparison(r *http.Request) bool {
	return r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/compare/")
}

type stopInWait struct{ pass func() }

func (s stopInWait) Sleep(ctx context.Context, _ time.Duration) error {
	s.pass()
	<-ctx.Done()
	return ctx.Err()
}

type cutRun struct {
	t          *testing.T
	pool       *store.Pool
	fake       *fakeGitHub
	h          *servedHistory
	calls      *historyCalls
	attributor *Attributor
	transport  *cutTransport
	client     *githubapp.Client
	slots      bool
	limit      chan struct{}
	armed      atomic.Bool
	pass       func()
	endCaller  context.CancelFunc
	caller     context.Context
	read       context.Context
}

func newCutRun(t *testing.T, number int, plant func(r *cutRun)) *cutRun {
	t.Helper()
	pool, ctx := deliveryTestPool(t)
	r := &cutRun{t: t, pool: pool, fake: newFakeGitHub(t), attributor: NewAttributor(), transport: &cutTransport{base: http.DefaultTransport}}
	r.fake.tokenLifetime = time.Minute
	r.h = longHistory(deliveryRepo, number, seedHeadIssue(t, ctx, pool, number))
	stop, pass := context.WithCancelCause(context.Background())
	t.Cleanup(func() { pass(context.Canceled) })
	r.pass = func() { pass(errTestHistoryDeadline) }
	r.caller, r.endCaller = context.WithCancel(ctx)
	t.Cleanup(r.endCaller)
	plant(r)
	r.calls = serveHistory(t, r.fake, r.h)
	r.client = r.fake.newTestClient(githubapp.WithHTTPClient(&http.Client{Transport: r.transport}))
	read := r.caller
	if r.slots {
		read = withCallSlots(read, 1)
		r.limit = read.Value(callSlotsKey{}).(callSlots).limit
	}
	r.read = WithHistoryDeadline(read, stop, nil)
	return r
}

func (r *cutRun) holdAt(what string) {
	var once sync.Once
	r.h.fail = func(_ http.ResponseWriter, req *http.Request, at string, _ int) bool {
		held := false
		if at == what {
			once.Do(func() { held = true })
		}
		if !held {
			return false
		}
		r.pass()
		<-req.Context().Done()
		return true
	}
}

func (r *cutRun) answerFirstComparison(status int) {
	var once sync.Once
	r.h.fail = func(w http.ResponseWriter, _ *http.Request, at string, _ int) bool {
		first := false
		if at == "compare" {
			once.Do(func() { first = true })
		}
		if !first {
			return false
		}
		w.WriteHeader(status)
		fmt.Fprintf(w, `{"message":%q}`, http.StatusText(status))
		return true
	}
}

func (r *cutRun) aroundHistoryMint(handle func(req *http.Request, send sendRequest) (*http.Response, error)) {
	r.transport.around = func(req *http.Request, send sendRequest) (*http.Response, error) {
		if armsHistoryRead(req) {
			r.armed.Store(true)
		}
		if !isTokenMint(req) || !r.armed.CompareAndSwap(true, false) {
			return send(req)
		}
		return handle(req, send)
	}
}

func (r *cutRun) stopAfterFirstComparison() {
	var once sync.Once
	r.transport.around = func(req *http.Request, send sendRequest) (*http.Response, error) {
		first := false
		if isComparison(req) {
			once.Do(func() { first = true })
		}
		if !first {
			return send(req)
		}
		response, err := answeredInMemory(req, send)
		r.pass()
		<-req.Context().Done()
		return response, err
	}
}

type cutRowState struct {
	head, issue, title, eventAt string
	complete, unchecked         bool
	failedAt, wholeRead         bool
	rule                        int
}

func (r *cutRun) seedRow() {
	r.t.Helper()
	if _, err := r.pool.Exec(context.Background(), `
		insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, issue_key,
			attribution_source, title, url, event_at, checked_at, attribution_rule, attribution_complete)
		values ($1, $2, $3, 'topic', 'main', 'open', null, 'none', 'An older title', $4,
			'2026-01-01T00:00:00Z', null, 0, false)`,
		deliveryRepo, r.h.number, r.h.headSHA(), r.h.url()); err != nil {
		r.t.Fatalf("store the row of %s#%d before the refresh: %v", deliveryRepo, r.h.number, err)
	}
}

func (r *cutRun) rowState() (cutRowState, bool) {
	r.t.Helper()
	var state cutRowState
	err := r.pool.QueryRow(context.Background(), `
		select head_sha, coalesce(issue_key, ''), title, event_at::text, attribution_complete, checked_at is null,
			read_failed_at is not null, attribution_whole_read_at is not null, attribution_rule
		from pull_request_heads where lower(repo) = lower($1) and number = $2`, deliveryRepo, r.h.number).
		Scan(&state.head, &state.issue, &state.title, &state.eventAt, &state.complete, &state.unchecked,
			&state.failedAt, &state.wholeRead, &state.rule)
	if err != nil {
		if strings.Contains(err.Error(), "no rows") {
			return cutRowState{}, false
		}
		r.t.Fatalf("read the row of %s#%d: %v", deliveryRepo, r.h.number, err)
	}
	return state, true
}

func (r *cutRun) wantNoRow(what string) {
	r.t.Helper()
	if state, stored := r.rowState(); stored {
		r.t.Errorf("%s stored %s#%d as %+v, want no row: a history its deadline stopped stores nothing", what, deliveryRepo, r.h.number, state)
	}
}

func (r *cutRun) consume(consumer cutConsumer, messages *CommitMessageReads, at string, wantCut bool) {
	t := r.t
	t.Helper()
	now := time.Now()
	switch consumer {
	case cutStore, cutAnswers:
		pulls, err := r.attributor.ReadCommitPulls(r.read, r.pool, r.client, messages, HeadAnswers{}, deliveryRepo, at, now)
		if err != nil && wantCut {
			t.Fatalf("read the commit's pull requests: %v", err)
		}
		if wantCut && (len(pulls.Heads) != 1 || !pulls.Heads[0].HistoryCut()) {
			t.Errorf("the read answered %d heads, the first cut %t, want #%d's head carrying its stopped history", len(pulls.Heads), len(pulls.Heads) == 1 && pulls.Heads[0].HistoryCut(), r.h.number)
		}
		if consumer == cutAnswers {
			var answers HeadAnswers
			answers.Add(pulls)
			if !answers.empty() {
				t.Errorf("the read-only caller's answers lay a head of #%d, whose history its deadline stopped, want none", r.h.number)
			}
			return
		}
		if written, err := StoreCommitPulls(r.read, r.pool, nil, pulls, nil); written != 0 {
			t.Errorf("the store took up %d rows (%v), want none", written, err)
		}
		r.wantNoRow("the writer's store")
	case cutReadThrough:
		if written, _, err := r.attributor.ReadThroughCommitPulls(r.read, r.pool, r.client, nil, deliveryRepo, at, now); written != 0 {
			t.Errorf("the read-through wrote %d rows (%v), want none", written, err)
		}
		r.wantNoRow("the read-through")
	case cutRefresh:
		r.seedRow()
		before, _ := r.rowState()
		_, err := r.attributor.RefreshPullRequestHead(r.read, r.pool, r.client, nil, messages, deliveryRepo, r.h.number, now)
		if wantCut && !HistoryCut(err) {
			t.Errorf("the refresh answered %v, want the stop of #%d's history", err, r.h.number)
		}
		if after, _ := r.rowState(); after != before {
			t.Errorf("the refresh wrote #%d from %+v to %+v, want the row as it stood", r.h.number, before, after)
		}
	case cutReadOnlyRefresh:
		pulls, err := r.attributor.ReadPullRequestHead(r.read, r.pool, r.client, messages, deliveryRepo, r.h.number, now, HeadAnswers{})
		if len(pulls.Heads) != 0 || !HistoryCut(err) {
			t.Errorf("the read-only refresh answered %d heads and %v, want no head and the stop of #%d's history", len(pulls.Heads), err, r.h.number)
		}
	}
}

type historyCutKind struct {
	name  string
	reach []cutConsumer
	plant func(r *cutRun)
}

var historyCutKinds = []historyCutKind{
	{name: "K1 a commit-list page in flight at the stop", reach: cutConsumers,
		plant: func(r *cutRun) { r.holdAt("list") }},
	{name: "K2 a compare page in flight at the stop", reach: cutConsumers,
		plant: func(r *cutRun) { r.holdAt("compare") }},
	{name: "K3 the pull request read inside the history read", reach: []cutConsumer{cutStore, cutAnswers, cutReadThrough},
		plant: func(r *cutRun) { r.holdAt("pull") }},
	{name: "K4 a call-slot wait inside the history read", reach: []cutConsumer{cutStore, cutAnswers, cutRefresh, cutReadOnlyRefresh},
		plant: func(r *cutRun) {
			r.slots = true
			r.aroundHistoryMint(func(req *http.Request, send sendRequest) (*http.Response, error) {
				response, err := answeredInMemory(req, send)
				r.limit <- struct{}{}
				time.AfterFunc(200*time.Millisecond, r.pass)
				return response, err
			})
		}},
	{name: "K5 a page's token mint inside the history read", reach: cutConsumers,
		plant: func(r *cutRun) {
			r.aroundHistoryMint(func(req *http.Request, _ sendRequest) (*http.Response, error) {
				r.pass()
				<-req.Context().Done()
				return nil, req.Context().Err()
			})
		}},
	{name: "K6 the wait before a retry ended by the stop", reach: cutConsumers,
		plant: func(r *cutRun) {
			r.answerFirstComparison(http.StatusBadGateway)
			r.attributor.WithPageWaits(stopInWait{pass: r.pass})
		}},
	{name: "K7 a 502 answered when the stop ended before the retry decision", reach: cutConsumers,
		plant: func(r *cutRun) {
			r.answerFirstComparison(http.StatusBadGateway)
			r.stopAfterFirstComparison()
		}},
}

// TestAHistoryCutInAResultsReadStoresAndLaysNothing: a pull request of 300 commits, past the 250
// GitHub lists, whose history reads its commit list and its comparison, has its history read stopped
// by its history deadline (WithHistoryDeadline) in each way a stop reaches it: a page in flight, the
// pull request's read inside the history read where the answer named no count, a wait for a call
// slot, a page's token mint, the wait before a retry, and a 502 that came as the stop ended. Each
// consumer a results read hands the answer to makes nothing of it: a writer's store writes no row, a
// read-only caller's answers lay no head, a recorded result's read-through writes no row, a writer's
// refresh, as the merge-time and unproven re-reads make it, answers the stop and leaves the row as
// it stood, and a read-only refresh answers no head and the stop.
func TestAHistoryCutInAResultsReadStoresAndLaysNothing(t *testing.T) {
	t.Parallel()
	for kindIndex, kind := range historyCutKinds {
		t.Run(kind.name, func(t *testing.T) {
			t.Parallel()
			for consumerIndex, consumer := range kind.reach {
				t.Run(string(consumer), func(t *testing.T) {
					t.Parallel()
					r := newCutRun(t, 9400+10*kindIndex+consumerIndex, kind.plant)
					r.consume(consumer, &CommitMessageReads{Writer: consumer == cutStore || consumer == cutRefresh}, sha(fmt.Sprintf("%d", kindIndex)), true)
				})
			}
		})
	}
}

// TestACallersOwnEndDuringAHistoryReadStoresNothing: where the caller of a results read ends while
// its history read is under way, a writer's store, a recorded result's read-through and a writer's
// refresh run their writes on that ended context, so none of them writes a row.
func TestACallersOwnEndDuringAHistoryReadStoresNothing(t *testing.T) {
	t.Parallel()
	for index, consumer := range []cutConsumer{cutStore, cutReadThrough, cutRefresh} {
		t.Run(string(consumer), func(t *testing.T) {
			t.Parallel()
			r := newCutRun(t, 9480+index, func(r *cutRun) {
				var once sync.Once
				r.h.fail = func(_ http.ResponseWriter, req *http.Request, at string, _ int) bool {
					held := false
					if at == "compare" {
						once.Do(func() { held = true })
					}
					if !held {
						return false
					}
					r.endCaller()
					<-req.Context().Done()
					return true
				}
			})
			r.consume(consumer, &CommitMessageReads{Writer: true}, sha("8"), false)
		})
	}
}

// TestAMemoHitOfAnEarlierCutIsACutToo: a request's memo of its history reads (CommitMessageReads)
// keeps a history its deadline stopped as that stop, so a later consumer of the same request that
// reads the same pull request at the same head and base takes the stop with no call of the
// history and makes nothing of it, as the first consumer made nothing.
func TestAMemoHitOfAnEarlierCutIsACutToo(t *testing.T) {
	t.Parallel()
	for index, consumer := range []cutConsumer{cutStore, cutAnswers, cutRefresh, cutReadOnlyRefresh} {
		t.Run(string(consumer), func(t *testing.T) {
			t.Parallel()
			r := newCutRun(t, 9490+index, func(r *cutRun) { r.holdAt("compare") })
			messages := &CommitMessageReads{Writer: true}
			first, err := r.attributor.ReadCommitPulls(r.read, r.pool, r.client, messages, HeadAnswers{}, deliveryRepo, sha("9"), time.Now())
			if err != nil || len(first.Heads) != 1 || !first.Heads[0].HistoryCut() {
				t.Fatalf("the first read answered %d heads and %v, want #%d's head with its history stopped", len(first.Heads), err, r.h.number)
			}
			before := r.calls.total()
			r.consume(consumer, messages, sha("a"), true)
			if made := r.calls.total() - before; made != 0 {
				t.Errorf("the later consumer made %d calls of #%d's history, want none: the memo answers it", made, r.h.number)
			}
		})
	}
}

func (r *cutRun) seedProvenRow(issue string) {
	r.t.Helper()
	if _, err := r.pool.Exec(context.Background(), `
		insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, issue_key, attribution_source,
			title, url, event_at, checked_at, attribution_rule, attribution_complete, attribution_whole_read_at,
			attribution_commit_trailer_keys, attribution_commit_keys, attribution_commit_keys_head, attribution_history_decided,
			attribution_history_repo, attribution_history_base)
		values ($1, $2, $3::text, 'topic', 'main', 'open', $4::text, 'commit_message', 'An older title', $5,
			'2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z', $6, true, clock_timestamp(),
			array[$4::text], array[]::text[], $3::text, true, $1::text, $7)`,
		deliveryRepo, r.h.number, r.h.headSHA(), issue, r.h.url(), AttributionRuleVersion, r.h.base); err != nil {
		r.t.Fatalf("store the proven row of %s#%d: %v", deliveryRepo, r.h.number, err)
	}
}

// TestStoredKeysStandInForNoCutHistory: a pull request's row holds the keys a whole history read
// proved at its head and base under this build's rule, and they trailer its issue. A writer's
// refresh of the row whose history read its deadline stops at the comparison answers the stop: the
// stored keys do not stand in for the stopped history, and the row stays as it stood.
func TestStoredKeysStandInForNoCutHistory(t *testing.T) {
	t.Parallel()
	r := newCutRun(t, 9500, func(r *cutRun) { r.holdAt("compare") })
	r.seedProvenRow(fmt.Sprintf("HEAD-%d", r.h.number))
	before, _ := r.rowState()
	_, err := r.attributor.RefreshPullRequestHead(r.read, r.pool, r.client, nil, &CommitMessageReads{Writer: true}, deliveryRepo, r.h.number, time.Now())
	if !HistoryCut(err) {
		t.Errorf("the refresh answered %v, want the stop of #%d's history", err, r.h.number)
	}
	if after, _ := r.rowState(); after != before {
		t.Errorf("the refresh wrote #%d from %+v to %+v, want the row as it stood", r.h.number, before, after)
	}
}

func (r *cutRun) branchAnswers(sha string) int {
	r.t.Helper()
	var answers int
	if err := r.pool.QueryRow(context.Background(),
		`select count(*) from branch_commits where lower(repo) = lower($1) and sha = $2`, deliveryRepo, sha).Scan(&answers); err != nil {
		r.t.Fatalf("read the branch answers of %s: %v", sha, err)
	}
	return answers
}

// TestACutMergedPullRequestWritesAndSharesNoMerge: a merged pull request of 300 commits has its
// history read stopped at its comparison. A writer's store, a recorded result's read-through and a
// writer's refresh write no row and no branch answer of its merge commit, a read-only caller's
// answers lay neither its head nor its merge, and a read-only refresh answers no head and the stop.
func TestACutMergedPullRequestWritesAndSharesNoMerge(t *testing.T) {
	t.Parallel()
	for index, consumer := range cutConsumers {
		t.Run(string(consumer), func(t *testing.T) {
			t.Parallel()
			r := newCutRun(t, 9510+index, func(r *cutRun) {
				r.h.merged = true
				r.holdAt("compare")
			})
			r.consume(consumer, &CommitMessageReads{Writer: consumer == cutStore || consumer == cutRefresh}, sha("c"), true)
			merge := fmt.Sprintf("%040x", r.h.number)
			if answers := r.branchAnswers(merge); answers != 0 {
				t.Errorf("%s recorded %d branch answers of #%d's merge commit, want none from a stopped history", consumer, answers, r.h.number)
			}
		})
	}
}

// TestACutReadThroughEndsTheHoldsItsWriteWouldHaveEnded: while a recorded result's read-through
// holds a pull request's history at GitHub, another process records that no pull request heads the
// pull request's head commit. The history stops at its deadline: the read-through writes no row of
// the pull request, and it ends that hold, as its write of the head would have.
func TestACutReadThroughEndsTheHoldsItsWriteWouldHaveEnded(t *testing.T) {
	t.Parallel()
	r := newCutRun(t, 9530, func(r *cutRun) {
		var once sync.Once
		r.h.fail = func(_ http.ResponseWriter, req *http.Request, at string, _ int) bool {
			first := false
			if at == "compare" {
				once.Do(func() { first = true })
			}
			if !first {
				return false
			}
			if _, err := r.pool.Exec(context.Background(), `
				insert into commit_pull_reads (repo, sha, not_before, answered, answered_whole_at)
				values ($1, $2, now() + interval '1 hour', true, clock_timestamp())`, deliveryRepo, r.h.headSHA()); err != nil {
				t.Errorf("record another process's hold of %s: %v", r.h.headSHA(), err)
			}
			r.pass()
			<-req.Context().Done()
			return true
		}
	})
	r.consume(cutReadThrough, &CommitMessageReads{}, sha("d"), true)
	var holds int
	if err := r.pool.QueryRow(context.Background(),
		`select count(*) from commit_pull_reads where lower(repo) = lower($1) and sha = $2`, deliveryRepo, r.h.headSHA()).Scan(&holds); err != nil {
		t.Fatal(err)
	}
	if holds != 0 {
		t.Errorf("the stopped read-through left %d holds of %s, want the hold its write would have ended ended", holds, r.h.headSHA())
	}
}

func parentRowState(t *testing.T, pool *store.Pool, number int) string {
	t.Helper()
	var state string
	if err := pool.QueryRow(context.Background(), `
		select format('head %s, issue %s, title %s, read_via %s, event %s, checked %s, failed %s, complete %s, marked %s, rule %s',
			head_sha, coalesce(issue_key, ''), title, coalesce(read_via, ''), event_at, coalesce(checked_at::text, ''),
			read_failed_at is not null, attribution_complete, attribution_whole_read_at is not null, attribution_rule)
		from pull_request_heads where repo = $1 and number = $2`, parentRepo, number).Scan(&state); err != nil {
		t.Fatalf("read the row of %s#%d: %v", parentRepo, number, err)
	}
	return state
}

// TestARefreshOfAParentRowReadThroughAForkWritesNothingOfACutHistory: an open pull request of a
// fork's parent is stored under the parent, read through the fork (read_via), with a read time. A
// writer's refresh of the row, whose history read its deadline stops at the commit list, answers the
// stop and writes nothing: the row keeps its read time and rule, as it stood.
func TestARefreshOfAParentRowReadThroughAForkWritesNothingOfACutHistory(t *testing.T) {
	t.Parallel()
	const number = 9540
	pool, ctx := deliveryTestPool(t)
	issue := seedHeadIssue(t, ctx, pool, number)
	checked := time.Date(2026, 12, 11, 8, 0, 0, 0, time.UTC)
	storeStaleHeadRow(t, ctx, pool, issue, staleHeadRow{repo: parentRepo, state: "open", number: number, checkedAt: &checked})
	fake := newFakeGitHub(t)
	fake.answerInstallation(parentRepo, http.StatusNotFound)
	serveForkOf(t, fake, forkRepo, parentRepo)
	pull := parentPullJSON(number, "Tidy the popup", "fix", fmt.Sprintf("%040x", number), "open")
	pull["commits"], pull["updated_at"] = 300, "2026-12-12T09:00:00Z"
	fake.handle(fmt.Sprintf("GET /repos/%s/pulls/%d", parentRepo, number), func(w http.ResponseWriter, _ *http.Request) {
		mustEncode(t, w, pull)
	})
	stop, pass := context.WithCancelCause(context.Background())
	t.Cleanup(func() { pass(context.Canceled) })
	fake.handle(fmt.Sprintf("GET /repos/%s/pulls/%d/commits", parentRepo, number), func(_ http.ResponseWriter, r *http.Request) {
		pass(errTestHistoryDeadline)
		<-r.Context().Done()
	})
	before := parentRowState(t, pool, number)
	_, err := NewAttributor().RefreshPullRequestHead(WithHistoryDeadline(ctx, stop, nil), pool, fake.newTestClient(), nil,
		&CommitMessageReads{Writer: true}, parentRepo, number, time.Now())
	if !HistoryCut(err) {
		t.Errorf("the refresh answered %v, want the stop of %s#%d's history", err, parentRepo, number)
	}
	if after := parentRowState(t, pool, number); after != before {
		t.Errorf("the refresh wrote %s#%d from %s to %s, want the row as it stood", parentRepo, number, before, after)
	}
}

// TestARetryTheStopRefusesIsACutOnlyInsideAHistoryRead: a page whose retry its context's end
// refuses joins that end's cause to its answer only inside a history read. There, a comparison page
// GitHub answered 502 as the stop ended reads as the stop, while a 500 and a rate limit that came as
// the stop ended stay failures of their own kinds. Outside a history read, on a context that carries
// no history deadline or one that carries it beside its history reads, a refused 502 retry answers
// the 502 with no error, as it always has.
func TestARetryTheStopRefusesIsACutOnlyInsideAHistoryRead(t *testing.T) {
	t.Parallel()
	t.Run("inside a history read", func(t *testing.T) {
		t.Parallel()
		for index, row := range []struct {
			name    string
			status  int
			header  map[string]string
			body    string
			cut     bool
			limited bool
		}{
			{name: "a 502 is joined and is a cut", status: http.StatusBadGateway, body: `{"message":"Bad Gateway"}`, cut: true},
			{name: "a 500 is not joined and is a failure", status: http.StatusInternalServerError, body: `{"message":"Server Error"}`},
			{name: "a rate limit keeps its own kind", status: http.StatusTooManyRequests, header: map[string]string{"Retry-After": "60"},
				body: `{"message":"You have exceeded a secondary rate limit."}`, limited: true},
		} {
			t.Run(row.name, func(t *testing.T) {
				t.Parallel()
				fake := newFakeGitHub(t)
				h := longHistory(deliveryRepo, 9470+index, "")
				var once sync.Once
				h.fail = func(w http.ResponseWriter, _ *http.Request, at string, _ int) bool {
					first := false
					if at == "compare" {
						once.Do(func() { first = true })
					}
					if !first {
						return false
					}
					for name, value := range row.header {
						w.Header().Set(name, value)
					}
					w.WriteHeader(row.status)
					fmt.Fprint(w, row.body)
					return true
				}
				serveHistory(t, fake, h)
				stop, pass := context.WithCancelCause(context.Background())
				defer pass(context.Canceled)
				r := &cutRun{t: t, transport: &cutTransport{base: http.DefaultTransport}, pass: func() { pass(errTestHistoryDeadline) }}
				r.stopAfterFirstComparison()
				client := fake.newTestClient(githubapp.WithHTTPClient(&http.Client{Transport: r.transport}))
				token := func(ctx context.Context) (string, error) { return client.RepositoryToken(ctx, "acme", "widgets") }
				_, _, err := fetchCommitMessagesWithToken(WithHistoryDeadline(t.Context(), stop, nil), noPageWaits{}, client, token, "acme", "widgets", h.number, historyOptionsOf(h))
				if HistoryCut(err) != row.cut {
					t.Errorf("the history read answered %v, a cut %t, want a cut %t", err, HistoryCut(err), row.cut)
				}
				if !row.cut && (err == nil || !strings.Contains(err.Error(), strconv.Itoa(row.status))) {
					t.Errorf("the history read answered %v, want its own failure naming %d", err, row.status)
				}
				if _, limited := githubapp.AsRateLimit(err); limited != row.limited {
					t.Errorf("the history read answered %v, a rate limit %t, want %t", err, limited, row.limited)
				}
			})
		}
	})
	t.Run("outside a history read", func(t *testing.T) {
		t.Parallel()
		for _, row := range []struct {
			name     string
			deadline bool
		}{
			{name: "a context that carries no history deadline"},
			{name: "a results read's context beside its history reads", deadline: true},
		} {
			t.Run(row.name, func(t *testing.T) {
				t.Parallel()
				ctx, end := context.WithCancel(t.Context())
				defer end()
				if row.deadline {
					stop, pass := context.WithCancelCause(context.Background())
					defer pass(context.Canceled)
					ctx = WithHistoryDeadline(ctx, stop, nil)
				}
				tries := 0
				_, status, _, err := askGitHubPage(ctx, noPageWaits{}, func(context.Context) ([]byte, int, http.Header, error) {
					tries++
					end()
					return nil, http.StatusBadGateway, nil, nil
				})
				if tries != 1 || status != http.StatusBadGateway || err != nil {
					t.Errorf("the page made %d tries and answered %d and %v, want one try and the 502 with no error", tries, status, err)
				}
			})
		}
	})
}
