package delivery

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/githubtest"
)

// A result at a commit a later push replaced is answered by the stored former head of its pull
// request: the results read asks GitHub nothing about it (INFRA-3663).
func TestAFormerHeadIsAStoredHead(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	const former = "2222222222222222222222222222222222222222"
	const current = "3333333333333333333333333333333333333333"
	const never = "4444444444444444444444444444444444444444"
	at := time.Now()
	if err := UpsertPullRequestHead(ctx, pool, nil, PullRequestHead{
		Repo: "acme/widgets", Number: 7, HeadSHA: current, HeadRef: "topic-7", BaseRef: "main", State: "open",
		AttributionSource: "none", AttributionComplete: true, Title: "the work",
		URL: "https://github.com/acme/widgets/pull/7", EventAt: &at,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `insert into pull_request_former_heads (repo, number, head_sha) values ('acme/widgets', 7, $1)`, former); err != nil {
		t.Fatal(err)
	}
	var none HeadAnswers
	for _, row := range []struct {
		what, sha string
		stored    bool
	}{
		{"the current head", current, true},
		{"a former head", former, true},
		{"a commit no head of a stored pull request was", never, false},
	} {
		stored, _, err := HeadStoredAt(ctx, pool, "Acme/Widgets", row.sha, "", none)
		if err != nil {
			t.Fatal(err)
		}
		if stored != row.stored {
			t.Fatalf("HeadStoredAt at %s = %v, want %v", row.what, stored, row.stored)
		}
	}
}

// An answer naming no pull request headed at its commit, made while pull request events arrive, is
// kept until a head is written at the commit: a month or a year later it still holds every
// process off (INFRA-3663).
func TestANoPullRequestAnswerIsKeptForGood(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	const sha = "5555555555555555555555555555555555555555"
	now := time.Date(2026, 12, 28, 23, 0, 0, 0, time.UTC)
	if err := RecordCommitPullAnswered(ctx, pool, "acme/widgets", sha, CommitPullHeldForGood, now, false); err != nil {
		t.Fatal(err)
	}
	for _, later := range []time.Duration{72 * time.Hour, 30 * 24 * time.Hour, 365 * 24 * time.Hour} {
		answered, err := AnsweredCommitPulls(ctx, pool, []string{sha}, now.Add(later))
		if err != nil {
			t.Fatal(err)
		}
		if held, found := answered[[2]string{"acme/widgets", sha}]; !found || !held {
			t.Fatalf("the answer %s after it: answered %v, held %v; want answered and held", later, found, held)
		}
	}
	var stamped bool
	if err := pool.QueryRow(ctx, `select answered_at is not null from commit_pull_reads where sha = $1`, sha).Scan(&stamped); err != nil {
		t.Fatal(err)
	}
	if !stamped {
		t.Fatal("the answer has no answered_at, want the moment it was stored")
	}
}

const (
	cybermonklabsInstallation = 177587497
	otherInstallation         = 4242
)

// No 60 minutes hold more than CommitPullReadsPerHour commit-pulls reads of one installation, across
// a clock hour's turn too: the budget counts the minutes up to each read, not the clock hour's
// (INFRA-3663). Another installation's reads draw on their own budget. The database's minute of each
// take is given here as a literal (takeCommitPullReadAt), where production reads the database's
// clock.
func TestCommitPullReadsStayInTheBudgetInEveryRollingHour(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	start := time.Date(2026, 12, 26, 6, 59, 0, 0, time.UTC)
	var granted []time.Time
	take := func(installation int64, at time.Time) bool {
		t.Helper()
		taken, err := takeCommitPullReadAt(ctx, pool, installation, at)
		if err != nil {
			t.Fatal(err)
		}
		if taken && installation == cybermonklabsInstallation {
			granted = append(granted, at)
		}
		return taken
	}
	for read := range CommitPullReadsPerHour {
		if !take(cybermonklabsInstallation, start) {
			t.Fatalf("read %d of the minute was refused, want the first %d taken", read+1, CommitPullReadsPerHour)
		}
	}
	if take(cybermonklabsInstallation, start.Add(30*time.Second)) {
		t.Fatalf("read %d in one minute was taken, want refused", CommitPullReadsPerHour+1)
	}
	if !take(otherInstallation, start) {
		t.Fatal("another installation's read was refused, want its own budget")
	}
	for _, after := range []time.Duration{time.Minute, 59*time.Minute + 30*time.Second} {
		if take(cybermonklabsInstallation, start.Add(after)) {
			t.Fatalf("a read %s after %d reads was taken, want refused: the budget bounds every 60 minutes, not the clock hour", after, CommitPullReadsPerHour)
		}
	}
	for read := range 10 {
		if !take(cybermonklabsInstallation, start.Add(61*time.Minute)) {
			t.Fatalf("read %d 61 minutes after the spent minute was refused, want taken", read+1)
		}
	}
	for index, from := range granted {
		within := 0
		for _, at := range granted[index:] {
			if at.Sub(from) < time.Hour {
				within++
			}
		}
		if within > CommitPullReadsPerHour {
			t.Fatalf("the 60 minutes from %s hold %d reads, want at most %d", from, within, CommitPullReadsPerHour)
		}
	}
}

// Readers on separate connections, as separate processes are, share one budget.
func TestConcurrentReadersShareTheCommitPullReadBudget(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	at := time.Date(2026, 12, 27, 1, 13, 0, 0, time.UTC)
	var mu sync.Mutex
	var wait sync.WaitGroup
	taken := 0
	for range 2 {
		wait.Add(1)
		go func() {
			defer wait.Done()
			for range CommitPullReadsPerHour * 3 / 4 {
				ok, err := takeCommitPullReadAt(ctx, pool, cybermonklabsInstallation, at)
				if err != nil {
					t.Error(err)
					return
				}
				if ok {
					mu.Lock()
					taken++
					mu.Unlock()
				}
			}
		}()
	}
	wait.Wait()
	if taken != CommitPullReadsPerHour {
		t.Fatalf("two readers of %d tries each took %d reads in one minute, want %d", CommitPullReadsPerHour*3/4, taken, CommitPullReadsPerHour)
	}
}

// installationSends counts the requests a fake GitHub receives with an installation token, by the
// installation of that token (installationIDFromToken). The App's own requests, an installation
// lookup or a token mint, carry the App's key and are not counted.
type installationSends struct {
	mu   sync.Mutex
	sent map[int64]int
}

func (s *installationSends) record(r *http.Request) {
	if !strings.HasPrefix(strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "), "ghs_fake_") {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.sent == nil {
		s.sent = map[int64]int{}
	}
	s.sent[installationIDFromToken(r)]++
}

func (s *installationSends) snapshot() map[int64]int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return maps.Clone(s.sent)
}

func commitPullPermitsByInstallation(t *testing.T, ctx context.Context, pool *store.Pool) map[int64]int {
	t.Helper()
	rows, err := pool.Query(ctx, `select installation, sum(used)::integer from commit_pull_read_minutes group by installation`)
	if err != nil {
		t.Fatalf("read the commit-pulls budget: %v", err)
	}
	defer rows.Close()
	charged := map[int64]int{}
	for rows.Next() {
		var installation int64
		var used int
		if err := rows.Scan(&installation, &used); err != nil {
			t.Fatalf("read the commit-pulls budget: %v", err)
		}
		charged[installation] = used
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the commit-pulls budget: %v", err)
	}
	return charged
}

func commitPullPermitsTaken(t *testing.T, ctx context.Context, pool *store.Pool) int64 {
	t.Helper()
	var used int64
	if err := pool.QueryRow(ctx, `select coalesce(sum(used), 0) from commit_pull_read_minutes`).Scan(&used); err != nil {
		t.Fatalf("read the commit-pulls budget: %v", err)
	}
	return used
}

// leaveCommitPullPermits spends all but left of installation's budget in the database's minute.
func leaveCommitPullPermits(t *testing.T, ctx context.Context, pool *store.Pool, installation int64, left int) {
	t.Helper()
	if _, err := pool.Exec(ctx, `insert into commit_pull_read_minutes values ($1::bigint, date_trunc('minute', now()), $2)`,
		installation, CommitPullReadsPerHour-left); err != nil {
		t.Fatalf("spend the commit-pulls budget of installation %d: %v", installation, err)
	}
}

// Each request a commit-pulls read sends takes one permit, of the installation whose token sends
// it: a fork's commit whose pull request is its parent's charges the fork's installation for the
// fork's own pages and its parent's name, and the parent's installation for the parent's commits.
// Two spellings of one repository charge its one installation (INFRA-3663).
func TestEachRequestOfACommitPullsReadTakesAPermitOfItsTokensInstallation(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	issue := seedHeadIssue(t, ctx, pool, 6)
	const sha = "6a6a6a6a6a6a6a6a6a6a6a6a6a6a6a6a6a6a6a6a"
	fake := newFakeGitHub(t)
	fake.handle("GET /repos/upstream/widgets/installation", func(w http.ResponseWriter, _ *http.Request) {
		mustEncode(t, w, map[string]any{"id": 2, "app_slug": "delivery-test", "permissions": fake.permissions})
	})
	serveForkOf(t, fake, forkRepo, parentRepo)
	serveForkOf(t, fake, "Acme/Widgets", parentRepo)
	listed := func(w http.ResponseWriter, _ *http.Request) {
		mustEncode(t, w, []any{parentPullJSON(41, "Tidy the popup", "fix", sha, "open")})
	}
	fake.handle("GET /repos/acme/widgets/commits/{sha}/pulls", listed)
	fake.handle("GET /repos/Acme/Widgets/commits/{sha}/pulls", listed)
	fake.handle("GET /repos/upstream/widgets/pulls/41/commits", func(w http.ResponseWriter, _ *http.Request) {
		mustEncode(t, w, []any{map[string]any{"sha": sha, "commit": map[string]any{"message": "fix: the popup\n\nDispatch: " + issue}}})
	})
	var sends installationSends
	client := newAppClient(t, githubtest.Spec{Record: sends.record, Handle: fake.mux.ServeHTTP})
	for _, spelling := range []string{forkRepo, "Acme/Widgets"} {
		if _, err := NewAttributor().ReadCommitPulls(ctx, pool, client, nil, spelling, sha, time.Now()); errors.Is(err, ErrCommitPullPaced) {
			t.Fatalf("the read of %s at the fork's commit was paced with the budget unspent: %v", spelling, err)
		}
	}
	sent := sends.snapshot()
	if sent[1] == 0 || sent[2] == 0 {
		t.Fatalf("the reads sent %v requests by installation, want some on the fork's installation 1 and on the parent's 2", sent)
	}
	if charged := commitPullPermitsByInstallation(t, ctx, pool); !maps.Equal(charged, sent) {
		t.Fatalf("the budget charged %v permits by installation, want one for each request sent, %v", charged, sent)
	}
}

// A commit-pulls read takes a permit for each page it asks for: where the budget holds two reads and
// GitHub lists the commit's pull requests on three pages, the read sends two pages, answers no pull
// request and ErrCommitPullPaced (INFRA-3663).
func TestACommitPullsReadTakesAPermitForEachPage(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	const sha = "7b7b7b7b7b7b7b7b7b7b7b7b7b7b7b7b7b7b7b7b"
	fake := newFakeGitHub(t)
	var pages atomic.Int32
	fake.handle("GET /repos/acme/widgets/commits/{sha}/pulls", func(w http.ResponseWriter, r *http.Request) {
		pages.Add(1)
		page, _ := strconv.Atoi(cmp.Or(r.URL.Query().Get("page"), "1"))
		if page < 3 {
			scheme := "http"
			if r.TLS != nil {
				scheme = "https"
			}
			w.Header().Set("Link", fmt.Sprintf(`<%s://%s%s?per_page=30&page=%d>; rel="next"`, scheme, r.Host, r.URL.Path, page+1))
		}
		mustEncode(t, w, []any{})
	})
	leaveCommitPullPermits(t, ctx, pool, 1, 2)
	pulls, err := NewAttributor().ReadCommitPulls(ctx, pool, fake.newTestClient(), nil, "acme/widgets", sha, time.Now())
	if !errors.Is(err, ErrCommitPullPaced) || len(pulls.Heads) != 0 {
		t.Fatalf("a read of three pages with two permits left answered %d pull requests and %v, want none and ErrCommitPullPaced", len(pulls.Heads), err)
	}
	if sent := pages.Load(); sent != 2 {
		t.Fatalf("the read sent %d pages with two permits left, want 2: one permit for each page", sent)
	}
}

// A page GitHub answers 502 and the read asks for again takes a permit for each try (INFRA-3663).
func TestARetriedPageTakesAPermitForEachTry(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	const sha = "8c8c8c8c8c8c8c8c8c8c8c8c8c8c8c8c8c8c8c8c"
	fake := newFakeGitHub(t)
	var tries atomic.Int32
	fake.handle("GET /repos/acme/widgets/commits/{sha}/pulls", func(w http.ResponseWriter, _ *http.Request) {
		if tries.Add(1) == 1 {
			w.WriteHeader(http.StatusBadGateway)
			fmt.Fprint(w, `{"message":"Bad Gateway"}`)
			return
		}
		mustEncode(t, w, []any{})
	})
	if _, err := NewAttributor().ReadCommitPulls(ctx, pool, fake.newTestClient(), nil, "acme/widgets", sha, time.Now()); err != nil {
		t.Fatalf("read a page GitHub answered 502 and then 200: %v", err)
	}
	if sent := tries.Load(); sent != 2 {
		t.Fatalf("the read sent the page %d times, want 2: a 502 and its retry", sent)
	}
	if taken := commitPullPermitsTaken(t, ctx, pool); taken != 2 {
		t.Fatalf("the budget holds %d permits after a page that took two tries, want 2", taken)
	}
}
