package delivery

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/ratelimit"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/githubtest"
)

// errTheTestsMinuteEnds ends a fill at its first refusal: the test's minute is its only one.
var errTheTestsMinuteEnds = errors.New("the test ends the fill with its minute")

// endTheMinute is a minute wait that ends the fill (mergerFillTiming.nextMinute).
func endTheMinute(context.Context) error { return errTheTestsMinuteEnds }

// testFill is a reconcile whose merger fill waits for nothing between two reads and calls
// nextMinute where a minute ends at the allowance's refusal.
func testFill(t testing.TB, pool *store.Pool, client *githubapp.Client, attributor *Attributor, nextMinute func(context.Context) error) *Reconcile {
	t.Helper()
	reconcile := NewReconcile(pool, client, events.NewBroker(), attributor)
	reconcile.mergerFill = mergerFillTiming{space: func(context.Context) error { return nil }, nextMinute: nextMinute}
	return reconcile
}

// passTheMinute is a minute wait that moves the merger-fill row's minute back one minute, as the
// database's clock would find it at the next minute, and goes on.
func passTheMinute(pool *store.Pool) func(context.Context) error {
	return func(ctx context.Context) error {
		_, err := pool.Exec(ctx, `
			update github_request_allowances set minute = minute - interval '1 minute' where name = $1
		`, mergerFillAllowance)
		return err
	}
}

// withinOneDatabaseMinute returns once the database's current minute has at least 20 s left,
// waiting for the next minute where it has fewer: a test whose requests must stay in one minute of
// the database's clock, but for the minutes it passes itself (passTheMinute), takes far less.
func withinOneDatabaseMinute(t testing.TB, ctx context.Context, pool *store.Pool) {
	t.Helper()
	var left float64
	if err := pool.QueryRow(ctx, `
		select extract(epoch from date_trunc('minute', now()) + interval '1 minute' - now())
	`).Scan(&left); err != nil {
		t.Fatalf("read the database's minute: %v", err)
	}
	if left < 20 {
		time.Sleep(time.Duration(left*float64(time.Second)) + 100*time.Millisecond)
	}
}

// seedMergedRow stores a merged pull request the reconcile's head pass leaves alone (read now, by
// this build's rule), with the merge facts given; nil and "" store none.
func seedMergedRow(t testing.TB, ctx context.Context, pool *store.Pool, repo string, number int, mergedAt *time.Time, mergeCommit string, mergedBy *string) {
	t.Helper()
	if _, err := pool.Exec(ctx, `
		insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, event_at, checked_at,
			attribution_rule, merged_at, merge_commit_sha, merged_by)
		values ($1, $2, $3, 'legion/work', 'main', 'merged', now(), now(), $4, $5, $6, $7)
	`, repo, number, fmt.Sprintf("%040d", number), AttributionRuleVersion, mergedAt, mergeCommit, mergedBy); err != nil {
		t.Fatalf("store %s#%d: %v", repo, number, err)
	}
}

// pullReads are the pull request reads among requests.
func pullReads(requests []string) []string {
	var reads []string
	for _, request := range requests {
		path, isGet := strings.CutPrefix(request, "GET /repos/")
		parts := strings.Split(path, "/")
		if isGet && len(parts) == 4 && parts[2] == "pulls" {
			reads = append(reads, request)
		}
	}
	return reads
}

// fillGitHub is a fake GitHub for the fill: its App answers every repository's installation, and
// pull answers each pull request read.
func fillGitHub(t *testing.T, pull func(w http.ResponseWriter, repo string, number int)) (*fakeGitHub, *requestLog) {
	t.Helper()
	fake := newFakeGitHub(t)
	fake.handle("GET /repos/{owner}/{repo}/pulls/{number}", func(w http.ResponseWriter, r *http.Request) {
		number, err := strconv.Atoi(r.PathValue("number"))
		if err != nil {
			t.Errorf("a read of pull request %q", r.PathValue("number"))
		}
		pull(w, r.PathValue("owner")+"/"+r.PathValue("repo"), number)
	})
	return fake, &requestLog{}
}

// answerCaptured writes the captured answer name.
func answerCaptured(t *testing.T, w http.ResponseWriter, name string) {
	t.Helper()
	_, _ = w.Write(capturedBytes(t, name))
}

// minutes holds the fill to its bound at each minute's end (a refusal) and once it has ended: the
// requests the fake received since the minute before are at most MergerFillReadsPerMinute. Its
// wait passes the minute (passTheMinute) after every check, and calls at, when set, first.
type minutes struct {
	t        *testing.T
	pool     *store.Pool
	requests *requestLog
	ended    int
	at       func(minute int)
	seen     int
}

func (m *minutes) check() {
	m.t.Helper()
	all := len(m.requests.all())
	if sent := all - m.seen; sent > MergerFillReadsPerMinute {
		m.t.Errorf("minute %d: the fake received %d requests, more than the bound %d", m.ended+1, sent, MergerFillReadsPerMinute)
	}
	m.seen = all
}

func (m *minutes) wait(ctx context.Context) error {
	m.check()
	if m.at != nil {
		m.at(m.ended)
	}
	m.ended++
	return passTheMinute(m.pool)(ctx)
}

// One merged pull request with no merger costs the fill one read of it, under the token a cold
// cache mints, and no read of its commits; the row then holds GitHub's merger.
func TestTheFillGivesAMergedPullRequestItsMerger(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedMergedRow(t, ctx, pool, "acme/widgets", 61, nil, "", nil)
	fake, requests := fillGitHub(t, func(w http.ResponseWriter, _ string, _ int) { answerCaptured(t, w, "6553.json") })
	testFill(t, pool, fake.countedClient(requests), unrenamed(), endTheMinute).fillMergers(ctx)
	seen := requests.all()
	if reads := pullReads(seen); !slices.Equal(reads, []string{"GET /repos/acme/widgets/pulls/61"}) {
		t.Errorf("the fill read %q, want #61 once", reads)
	}
	for _, request := range seen {
		if strings.Contains(request, "/commits") {
			t.Errorf("the fill read %s; it reads no commits", request)
		}
	}
	stored := readHeadMerge(t, ctx, pool, "acme/widgets", 61)
	if shownLogin(stored.mergedBy) != "sjawhar" || stored.unreadableAt != nil || stored.triedAt == nil {
		t.Errorf("after the fill #61 holds %s, unreadable at %v, read at %v; want sjawhar, readable, read now",
			shownLogin(stored.mergedBy), stored.unreadableAt, stored.triedAt)
	}
}

// A merged row an older build stored with no merge time and no merge commit gets both from the
// fill's read, beside its merger; a row that holds a merge time keeps it and gains the commit.
// (The issue's read of the filled row, whose merger names the session of its passed merger run, is
// api's TestTheMergerIsThePersonOrThePassedMergerRun: this package cannot import that one.)
func TestTheFillCompletesAnOlderMergedRow(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	captured := capturedPayload(t, "6944.json")
	held := captured.MergedAt.Add(-time.Hour)
	seedMergedRow(t, ctx, pool, "acme/widgets", 70, nil, "", nil)
	seedMergedRow(t, ctx, pool, "acme/widgets", 71, &held, "", nil)
	fake, requests := fillGitHub(t, func(w http.ResponseWriter, _ string, _ int) { answerCaptured(t, w, "6944.json") })
	testFill(t, pool, fake.countedClient(requests), unrenamed(), endTheMinute).fillMergers(ctx)
	for _, row := range []struct {
		number   int
		mergedAt time.Time
	}{{70, *captured.MergedAt}, {71, held}} {
		stored := readHeadMerge(t, ctx, pool, "acme/widgets", row.number)
		if shownLogin(stored.mergedBy) != "legion-implementer[bot]" || stored.mergeCommit != *captured.MergeCommitSHA ||
			stored.mergedAt == nil || !stored.mergedAt.Equal(row.mergedAt) {
			t.Errorf("after the fill #%d holds %s, %q at %v; want legion-implementer[bot], %q at %s", row.number,
				shownLogin(stored.mergedBy), stored.mergeCommit, stored.mergedAt, *captured.MergeCommitSHA, row.mergedAt)
		}
	}
}

// A merge GitHub names no merger for (merged-null.json) keeps the merge's commit and time the
// fill's read gives, keeps no merger, and is marked so that no later pass reads it again.
func TestTheFillKeepsTheCommitOfAMergeWithNoMerger(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	captured := capturedPayload(t, "merged-null.json")
	seedMergedRow(t, ctx, pool, "acme/widgets", 72, nil, "", nil)
	fake, requests := fillGitHub(t, func(w http.ResponseWriter, _ string, _ int) { answerCaptured(t, w, "merged-null.json") })
	client := fake.countedClient(requests)
	testFill(t, pool, client, unrenamed(), endTheMinute).fillMergers(ctx)
	stored := readHeadMerge(t, ctx, pool, "acme/widgets", 72)
	if stored.mergedBy != nil || stored.unreadableAt == nil || stored.mergeCommit != *captured.MergeCommitSHA ||
		stored.mergedAt == nil || !stored.mergedAt.Equal(*captured.MergedAt) {
		t.Errorf("after the fill #72 holds %s, unreadable at %v, %q at %v; want no merger, unreadable, %q at %s",
			shownLogin(stored.mergedBy), stored.unreadableAt, stored.mergeCommit, stored.mergedAt,
			*captured.MergeCommitSHA, *captured.MergedAt)
	}
	before := len(requests.all())
	if err := passTheMinute(pool)(ctx); err != nil {
		t.Fatalf("pass the minute: %v", err)
	}
	testFill(t, pool, client, unrenamed(), endTheMinute).fillMergers(ctx)
	if seen := requests.all()[before:]; len(seen) != 0 {
		t.Errorf("the next pass sent %q, want nothing", seen)
	}
}

// boundRows is the 25 merged rows two of the bound's tests read: #1 to #13 of acme/widgets and #14
// to #25 of acme/tools, the higher number merged later.
func boundRows(t *testing.T, ctx context.Context, pool *store.Pool) map[int]string {
	t.Helper()
	base := time.Date(2026, time.November, 1, 0, 0, 0, 0, time.UTC)
	repos := map[int]string{}
	for number := 1; number <= 25; number++ {
		repo := "acme/widgets"
		if number > 13 {
			repo = "acme/tools"
		}
		mergedAt := base.Add(time.Duration(number) * time.Hour)
		seedMergedRow(t, ctx, pool, repo, number, &mergedAt, "", nil)
		repos[number] = repo
	}
	return repos
}

// A minute of the fill sends GitHub at most MergerFillReadsPerMinute requests of every kind: a
// cold cache's installation lookups and token mint, the pull request reads and a redirect GitHub
// answers one of them with, each one. A redirect answered when one request of the minute is left
// sends its target nothing. A read GitHub answered 502 is read again by a later pass, which keeps
// the bound in each of its minutes too.
func TestTheFillSendsNoMoreRequestsThanItsBoundInAMinute(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	repos := boundRows(t, ctx, pool)
	var mu sync.Mutex
	failedOnce := map[int]bool{}
	redirected := 0
	var requests *requestLog
	fake, requests := fillGitHub(t, func(w http.ResponseWriter, _ string, number int) {
		mu.Lock()
		defer mu.Unlock()
		switch {
		case len(requests.all()) == MergerFillReadsPerMinute && redirected == 0:
			redirected = number
			w.Header().Set("Location", fmt.Sprintf("/moved/pulls/%d", number))
			w.WriteHeader(http.StatusMovedPermanently)
		case number%5 == 0 && !failedOnce[number]:
			failedOnce[number] = true
			w.WriteHeader(http.StatusBadGateway)
			_, _ = w.Write([]byte(`{"message":"Server Error"}`))
		default:
			answerCaptured(t, w, "6553.json")
		}
	})
	moved := 0
	fake.handle("GET /moved/pulls/{number}", func(w http.ResponseWriter, _ *http.Request) {
		moved++
		answerCaptured(t, w, "6553.json")
	})
	client := fake.countedClient(requests)
	withinOneDatabaseMinute(t, ctx, pool)

	testFill(t, pool, client, unrenamed(), endTheMinute).fillMergers(ctx)
	seen := requests.all()
	if len(seen) > MergerFillReadsPerMinute {
		t.Errorf("the minute sent GitHub %d requests, more than the bound %d: %q", len(seen), MergerFillReadsPerMinute, seen)
	}
	if redirected == 0 || moved != 0 {
		t.Errorf("GitHub redirected #%d and its target was read %d times; want the last request of the minute redirected and its target unread", redirected, moved)
	}
	mu.Lock()
	failedInTheMinute := slices.Sorted(maps.Keys(failedOnce))
	mu.Unlock()
	if len(failedInTheMinute) == 0 {
		t.Fatal("no read of the minute was answered 502")
	}

	later := &minutes{t: t, pool: pool, requests: requests, seen: len(seen)}
	if err := passTheMinute(pool)(ctx); err != nil {
		t.Fatalf("pass the minute: %v", err)
	}
	testFill(t, pool, client, unrenamed(), later.wait).fillMergers(ctx)
	later.check()
	for _, number := range failedInTheMinute {
		if stored := readHeadMerge(t, ctx, pool, repos[number], number); shownLogin(stored.mergedBy) != "sjawhar" {
			t.Errorf("#%d, answered 502 in the first minute, holds %s after the later pass, want sjawhar", number, shownLogin(stored.mergedBy))
		}
	}
}

// One invocation of the fill goes on a minute at a time until no row is left that it has not read:
// a minute ends at the allowance's refusal, and the same invocation goes on in the next. A row a
// refusal left unread is read in the next minute; a row whose read was sent and failed is read
// again only by a later invocation, after every row not yet read.
func TestTheFillGoesOnUntilNoneIsLeft(t *testing.T) {
	t.Parallel()

	t.Run("25 rows GitHub answers fill over two minutes of one invocation", func(t *testing.T) {
		t.Parallel()
		pool, ctx := deliveryTestPool(t)
		repos := boundRows(t, ctx, pool)
		fake, requests := fillGitHub(t, func(w http.ResponseWriter, _ string, _ int) { answerCaptured(t, w, "6553.json") })
		client := fake.countedClient(requests)
		withinOneDatabaseMinute(t, ctx, pool)
		left := func() int {
			var count int
			if err := pool.QueryRow(ctx, `select count(*) from pull_request_heads where merged_by is null`).Scan(&count); err != nil {
				t.Fatalf("count the rows with no merger: %v", err)
			}
			return count
		}
		each := &minutes{t: t, pool: pool, requests: requests, at: func(minute int) {
			if minute == 0 && left() == 0 {
				t.Error("the first minute filled every row: the bound did not end it")
			}
		}}
		testFill(t, pool, client, unrenamed(), each.wait).fillMergers(ctx)
		each.check()
		if each.ended == 0 {
			t.Error("no minute of the invocation ended at a refusal")
		}
		if got := left(); got != 0 {
			t.Errorf("after the invocation %d rows hold no merger, want none", got)
		}
		if reads := pullReads(requests.all()); len(reads) != len(repos) {
			t.Errorf("the invocation read %d pull requests, want each of the %d once: %q", len(reads), len(repos), reads)
		}
		before := len(requests.all())
		if err := passTheMinute(pool)(ctx); err != nil {
			t.Fatalf("pass the minute: %v", err)
		}
		testFill(t, pool, client, unrenamed(), endTheMinute).fillMergers(ctx)
		if seen := requests.all()[before:]; len(seen) != 0 {
			t.Errorf("the follow-up invocation sent %q, want nothing", seen)
		}
	})

	t.Run("an older row a person merged is filled beside 25 newer merges with no merger", func(t *testing.T) {
		t.Parallel()
		pool, ctx := deliveryTestPool(t)
		repos := boundRows(t, ctx, pool)
		older := time.Date(2026, time.October, 1, 0, 0, 0, 0, time.UTC)
		seedMergedRow(t, ctx, pool, "acme/widgets", 100, &older, "", nil)
		fake, requests := fillGitHub(t, func(w http.ResponseWriter, _ string, number int) {
			if number == 100 {
				answerCaptured(t, w, "6553.json")
				return
			}
			answerCaptured(t, w, "merged-null.json")
		})
		client := fake.countedClient(requests)
		withinOneDatabaseMinute(t, ctx, pool)
		each := &minutes{t: t, pool: pool, requests: requests}
		testFill(t, pool, client, unrenamed(), each.wait).fillMergers(ctx)
		each.check()
		if stored := readHeadMerge(t, ctx, pool, "acme/widgets", 100); shownLogin(stored.mergedBy) != "sjawhar" {
			t.Errorf("the older row holds %s, want sjawhar", shownLogin(stored.mergedBy))
		}
		for number, repo := range repos {
			if stored := readHeadMerge(t, ctx, pool, repo, number); stored.mergedBy != nil || stored.unreadableAt == nil {
				t.Errorf("#%d holds %s, unreadable at %v; want no merger, unreadable", number, shownLogin(stored.mergedBy), stored.unreadableAt)
			}
		}
		before := len(requests.all())
		if err := passTheMinute(pool)(ctx); err != nil {
			t.Fatalf("pass the minute: %v", err)
		}
		testFill(t, pool, client, unrenamed(), endTheMinute).fillMergers(ctx)
		if seen := requests.all()[before:]; len(seen) != 0 {
			t.Errorf("the next pass sent %q, want nothing", seen)
		}
	})

	t.Run("an older readable row is read beside 25 newer rows whose every read fails", func(t *testing.T) {
		t.Parallel()
		pool, ctx := deliveryTestPool(t)
		repos := boundRows(t, ctx, pool)
		older := time.Date(2026, time.October, 1, 0, 0, 0, 0, time.UTC)
		seedMergedRow(t, ctx, pool, "acme/widgets", 100, &older, "", nil)
		fake, requests := fillGitHub(t, func(w http.ResponseWriter, _ string, number int) {
			if number == 100 {
				answerCaptured(t, w, "6553.json")
				return
			}
			w.WriteHeader(http.StatusBadGateway)
			_, _ = w.Write([]byte(`{"message":"Server Error"}`))
		})
		client := fake.countedClient(requests)
		withinOneDatabaseMinute(t, ctx, pool)
		each := &minutes{t: t, pool: pool, requests: requests}
		testFill(t, pool, client, unrenamed(), each.wait).fillMergers(ctx)
		each.check()
		reads := pullReads(requests.all())
		if distinct := slices.Compact(slices.Sorted(slices.Values(reads))); len(reads) != 26 || len(distinct) != 26 {
			t.Errorf("the invocation read %d pull requests, %d of them distinct; want each of the 26 rows once: %q", len(reads), len(distinct), reads)
		}
		if stored := readHeadMerge(t, ctx, pool, "acme/widgets", 100); shownLogin(stored.mergedBy) != "sjawhar" {
			t.Errorf("the older row holds %s, want sjawhar", shownLogin(stored.mergedBy))
		}
		for number, repo := range repos {
			if stored := readHeadMerge(t, ctx, pool, repo, number); stored.mergedBy != nil || stored.unreadableAt != nil || stored.triedAt == nil {
				t.Errorf("#%d holds %s, unreadable at %v, read at %v; want no merger, still readable, read", number,
					shownLogin(stored.mergedBy), stored.unreadableAt, stored.triedAt)
			}
		}
		before := len(pullReads(requests.all()))
		if err := passTheMinute(pool)(ctx); err != nil {
			t.Fatalf("pass the minute: %v", err)
		}
		again := &minutes{t: t, pool: pool, requests: requests, seen: len(requests.all())}
		testFill(t, pool, client, unrenamed(), again.wait).fillMergers(ctx)
		again.check()
		if reread := pullReads(requests.all())[before:]; len(reread) != len(repos) {
			t.Errorf("the later invocation read %d pull requests, want the %d that failed: %q", len(reread), len(repos), reread)
		}
	})
}

// A pass a shutdown cuts short leaves its count in the allowance row, and the next process's pass
// in the same minute draws from that count: the two together send GitHub at most the bound.
func TestTheFillsBoundHoldsAcrossAProcessHandoff(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	leases := deliveryTestLeases(t, pool)
	boundRows(t, ctx, pool)
	fake, requests := fillGitHub(t, func(w http.ResponseWriter, _ string, _ int) { answerCaptured(t, w, "6553.json") })
	shutdownA, stopA := context.WithCancel(ctx)
	defer stopA()
	const cutAt = 8
	shared := func(record func(*http.Request)) *githubapp.Client {
		return newAppClient(t, githubtest.Spec{Record: record, Handle: fake.mux.ServeHTTP})
	}
	clientA := shared(func(r *http.Request) {
		requests.record(r)
		if len(requests.all()) == cutAt {
			stopA()
		}
	})
	clientB := shared(requests.record)
	withinOneDatabaseMinute(t, ctx, pool)
	due := time.Now()
	testFill(t, pool, clientA, unrenamed(), endTheMinute).leasedPass(shutdownA, leases, due)
	afterA := len(requests.all())
	if afterA < cutAt {
		t.Fatalf("process A's pass sent %d requests before its shutdown, want %d", afterA, cutAt)
	}
	testFill(t, pool, clientB, unrenamed(), endTheMinute).leasedPass(ctx, leases, due)
	seen := requests.all()
	if len(seen) == afterA {
		t.Fatal("process B's pass sent nothing: it did not run in the period A's shutdown left unserved")
	}
	if len(seen) > MergerFillReadsPerMinute {
		t.Errorf("A and B sent GitHub %d requests in one minute, more than the bound %d: %q", len(seen), MergerFillReadsPerMinute, seen)
	}
}

// Two processes' reconcile passes at once run one fill between them, under the reconcile's lease:
// each row is read once.
func TestTwoProcessesNeverReadOnePullRequestTwice(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	leases := deliveryTestLeases(t, pool)
	repos := boundRows(t, ctx, pool)
	fake, requests := fillGitHub(t, func(w http.ResponseWriter, _ string, _ int) { answerCaptured(t, w, "6553.json") })
	due := time.Now()
	var passes sync.WaitGroup
	for range 2 {
		reconcile := testFill(t, pool, fake.countedClient(requests), unrenamed(), passTheMinute(pool))
		passes.Go(func() { reconcile.leasedPass(ctx, leases, due) })
	}
	passes.Wait()
	reads := pullReads(requests.all())
	counted := map[string]int{}
	for _, read := range reads {
		counted[read]++
	}
	for number, repo := range repos {
		read := fmt.Sprintf("GET /repos/%s/pulls/%d", repo, number)
		if counted[read] != 1 {
			t.Errorf("%s#%d was read %d times, want once", repo, number, counted[read])
		}
		if stored := readHeadMerge(t, ctx, pool, repo, number); shownLogin(stored.mergedBy) != "sjawhar" {
			t.Errorf("%s#%d holds %s, want sjawhar", repo, number, shownLogin(stored.mergedBy))
		}
	}
}

// A pull request GitHub answers gone, and one of a repository the App is not installed on, keep no
// merger and are not read again. One GitHub fails to answer (503) is read once in its pass, and
// again by a later pass.
func TestAPullRequestGitHubDoesNotAnswerForKeepsNoMerger(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, repo string
		answer     int
		installed  bool
		final      bool
	}{
		{"a pull request GitHub answers 404", "acme/widgets", http.StatusNotFound, true, true},
		{"a repository the App is not installed on", "acme/uninstalled", http.StatusOK, false, true},
		{"a pull request GitHub answers 503", "acme/widgets", http.StatusServiceUnavailable, true, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			seedMergedRow(t, ctx, pool, row.repo, 80, nil, "", nil)
			fake, requests := fillGitHub(t, func(w http.ResponseWriter, _ string, _ int) {
				if row.answer == http.StatusOK {
					answerCaptured(t, w, "6553.json")
					return
				}
				w.WriteHeader(row.answer)
				_, _ = fmt.Fprintf(w, `{"message":%q}`, http.StatusText(row.answer))
			})
			if !row.installed {
				fake.answerInstallation(row.repo, http.StatusNotFound)
			}
			client := fake.countedClient(requests)
			testFill(t, pool, client, unrenamed(), endTheMinute).fillMergers(ctx)
			stored := readHeadMerge(t, ctx, pool, row.repo, 80)
			if stored.mergedBy != nil || (stored.unreadableAt != nil) != row.final || stored.triedAt == nil {
				t.Errorf("after the fill #80 holds %s, unreadable at %v, read at %v; want no merger, unreadable %t, read",
					shownLogin(stored.mergedBy), stored.unreadableAt, stored.triedAt, row.final)
			}
			wantReads := 1
			if !row.installed {
				wantReads = 0
			}
			if reads := pullReads(requests.all()); len(reads) != wantReads {
				t.Errorf("the fill read %q, want %d reads of #80", reads, wantReads)
			}
			before := len(requests.all())
			if err := passTheMinute(pool)(ctx); err != nil {
				t.Fatalf("pass the minute: %v", err)
			}
			testFill(t, pool, client, unrenamed(), endTheMinute).fillMergers(ctx)
			later := pullReads(requests.all()[before:])
			switch {
			case row.final && len(requests.all()) != before:
				t.Errorf("the later pass sent %q, want nothing", requests.all()[before:])
			case !row.final && len(later) != 1:
				t.Errorf("the later pass read %q, want #80 again", later)
			}
		})
	}
}

// A row stored under a name its repository was renamed away from is read under the new name: the
// App answers 404 for the installation of the old one. The row holds the merger.
func TestTheFillReadsARowUnderARenamedRepositorysNewName(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedRenamedGadgets(t, ctx, pool)
	seedMergedRow(t, ctx, pool, gadgetsOldRepo, 530, nil, "", nil)
	fake, requests := fillGitHub(t, func(w http.ResponseWriter, repo string, _ int) {
		if repo != gadgetsRepo {
			t.Errorf("the fill read the pull request under %s, want %s", repo, gadgetsRepo)
		}
		answerCaptured(t, w, "6553.json")
	})
	testFill(t, pool, fake.countedClient(requests), NewAttributor(renamesOf(t, ctx, pool)), endTheMinute).fillMergers(ctx)
	var repositories []string
	for _, request := range requests.all() {
		if strings.Contains(request, " /repos/") {
			repositories = append(repositories, request)
		}
	}
	want := []string{"GET /repos/" + gadgetsRepo + "/installation", "GET /repos/" + gadgetsRepo + "/pulls/530"}
	if !slices.Equal(repositories, want) {
		t.Errorf("the fill asked GitHub of repositories %q, want %q", repositories, want)
	}
	if stored := readHeadMerge(t, ctx, pool, gadgetsOldRepo, 530); shownLogin(stored.mergedBy) != "sjawhar" {
		t.Errorf("the row under %s holds %s, want sjawhar", gadgetsOldRepo, shownLogin(stored.mergedBy))
	}
}

// A merged pull request whose row names its merger is never read; one the fill gave its merger is
// not read again.
func TestAMergedPullRequestWithAMergerIsNotReadAgain(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	known := "sjawhar"
	seedMergedRow(t, ctx, pool, "acme/widgets", 90, nil, "", &known)
	seedMergedRow(t, ctx, pool, "acme/widgets", 91, nil, "", nil)
	fake, requests := fillGitHub(t, func(w http.ResponseWriter, _ string, _ int) { answerCaptured(t, w, "6553.json") })
	client := fake.countedClient(requests)
	testFill(t, pool, client, unrenamed(), endTheMinute).fillMergers(ctx)
	if reads := pullReads(requests.all()); !slices.Equal(reads, []string{"GET /repos/acme/widgets/pulls/91"}) {
		t.Errorf("the fill read %q, want #91 alone", reads)
	}
	before := len(requests.all())
	if err := passTheMinute(pool)(ctx); err != nil {
		t.Fatalf("pass the minute: %v", err)
	}
	testFill(t, pool, client, unrenamed(), endTheMinute).fillMergers(ctx)
	if seen := requests.all()[before:]; len(seen) != 0 {
		t.Errorf("the next pass sent %q, want nothing", seen)
	}
}

// A GitHub rate limit in force on the App, which every Dispatch process shares
// (githubapp/ratelimit), ends the fill before it sends anything, and leaves the row as it was.
func TestARateLimitInForceEndsTheFillBeforeItReads(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedMergedRow(t, ctx, pool, "acme/widgets", 95, nil, "", nil)
	if err := ratelimit.New(pool).Record(ctx, githubapp.AppScope, time.Hour); err != nil {
		t.Fatalf("record the limit: %v", err)
	}
	fake, requests := fillGitHub(t, func(w http.ResponseWriter, _ string, _ int) { answerCaptured(t, w, "6553.json") })
	testFill(t, pool, fake.countedClient(requests), unrenamed(), endTheMinute).fillMergers(ctx)
	if seen := requests.all(); len(seen) != 0 {
		t.Errorf("the fill sent %q under a limit in force, want nothing", seen)
	}
	if stored := readHeadMerge(t, ctx, pool, "acme/widgets", 95); stored.triedAt != nil || stored.mergedBy != nil {
		t.Errorf("#95 holds %s, read at %v; want it as it was", shownLogin(stored.mergedBy), stored.triedAt)
	}
}
