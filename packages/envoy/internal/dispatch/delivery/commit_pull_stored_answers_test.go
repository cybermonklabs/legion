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

	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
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
// stored to be kept until a head is written at the commit, and is kept so only while its commit has
// a result recorded within CommitPullRereadHorizon, as only such an answer is read again by the
// backstop (TakeCommitPullRereads). A commit with no such result, here none at all, has its answer
// held as an answer naming no pull request was before: until CommitPullHeldUntil of the moment it
// was answered, 36 to 72 hours after it, so a read after that asks GitHub again (INFRA-3663).
func TestAnAnswerOfACommitWithNoRecentResultIsHeldAsBefore(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	const sha = "5555555555555555555555555555555555555555"
	if err := RecordCommitPullAnswered(ctx, pool, "acme/widgets", sha, CommitPullHeldForGood, time.Now(), false); err != nil {
		t.Fatal(err)
	}
	var answeredAt time.Time
	if err := pool.QueryRow(ctx, `select answered_at from commit_pull_reads where sha = $1`, sha).Scan(&answeredAt); err != nil {
		t.Fatalf("read when the answer was stored: %v", err)
	}
	end := CommitPullHeldUntil(sha, answeredAt)
	for _, row := range []struct {
		what     string
		at       time.Time
		answered bool
	}{
		{"an hour after it was answered", answeredAt.Add(time.Hour), true},
		{"a second before its hold ends", end.Add(-time.Second), true},
		{"when its hold ends", end, false},
		{"30 days after it was answered", answeredAt.Add(30 * 24 * time.Hour), false},
	} {
		answered, err := AnsweredCommitPulls(ctx, pool, []string{sha}, row.at)
		if err != nil {
			t.Fatal(err)
		}
		if _, found := answered[[2]string{"acme/widgets", sha}]; found != row.answered {
			t.Errorf("the answer of a commit with no result, read %s: answered %v, want %v (its hold ends at %s)", row.what, found, row.answered, end.Format(time.RFC3339))
		}
	}
}

const (
	cybermonklabsInstallation = 177587497
	otherInstallation         = 4242
)

// No 60 minutes hold more than CommitPullReadsPerHour commit-pulls reads of one installation, across
// a clock hour's turn too: the budget counts the minutes up to each read, not the clock hour's, and
// two minutes more, as a permit's send can go in the minute after the permit's and the database's
// clock can step a minute forward (INFRA-3663). Another installation's reads draw on their own
// budget. The database's minute of each take is given here as a literal (takeCommitPullReadAt),
// where production reads the database's clock.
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
	for _, after := range []time.Duration{time.Minute, 59*time.Minute + 30*time.Second, 61*time.Minute + 30*time.Second, 62*time.Minute + 30*time.Second} {
		if take(cybermonklabsInstallation, start.Add(after)) {
			t.Fatalf("a read %s after %d reads was taken, want refused: the budget counts the 62 minutes before each read's minute, not the clock hour", after, CommitPullReadsPerHour)
		}
	}
	for read := range 10 {
		if !take(cybermonklabsInstallation, start.Add(63*time.Minute)) {
			t.Fatalf("read %d 63 minutes after the spent minute was refused, want taken", read+1)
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

// A request the transport sends again below the permit takes a permit for each send: net/http sends
// a GET again on a new connection where the reused one closed after the request went out and before
// GitHub answered, and GitHub may have read both (INFRA-3663). The first read leaves a kept-alive
// connection; the fake GitHub closes it on the second read's first send, after reading the request.
func TestARequestTheTransportSendsAgainTakesAPermitForEachSend(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	const kept = "9d9d9d9d9d9d9d9d9d9d9d9d9d9d9d9d9d9d9d9d"
	const sha = "aeaeaeaeaeaeaeaeaeaeaeaeaeaeaeaeaeaeaeae"
	fake := newFakeGitHub(t)
	var sends atomic.Int32
	fake.handle("GET /repos/acme/widgets/commits/{sha}/pulls", func(w http.ResponseWriter, r *http.Request) {
		if r.PathValue("sha") == sha && sends.Add(1) == 1 {
			conn, _, err := http.NewResponseController(w).Hijack()
			if err != nil {
				t.Errorf("take the connection of the first send: %v", err)
				return
			}
			_ = conn.Close()
			return
		}
		mustEncode(t, w, []any{})
	})
	client := fake.newTestClient()
	attributor := NewAttributor()
	if _, err := attributor.ReadCommitPulls(ctx, pool, client, nil, "acme/widgets", kept, time.Now()); err != nil {
		t.Fatalf("read the commit whose answer leaves a kept-alive connection: %v", err)
	}
	before := commitPullPermitsTaken(t, ctx, pool)
	if _, err := attributor.ReadCommitPulls(ctx, pool, client, nil, "acme/widgets", sha, time.Now()); err != nil {
		t.Fatalf("read the commit whose first send lost its connection: %v", err)
	}
	if sent := sends.Load(); sent != 2 {
		t.Fatalf("GitHub received the commit's request %d times, want 2: the send whose connection closed and the transport's own send again", sent)
	}
	if taken := commitPullPermitsTaken(t, ctx, pool) - before; taken != 2 {
		t.Fatalf("the read took %d permits for the 2 sends GitHub received, want one for each send", taken)
	}
}

// Two commit-pulls reads of one results read share its memo of a pull request's commits
// (CommitMessageReads): one reads them and the other waits for that answer. Where the budget
// refuses that one request, neither read answers the pull request: the read that waited on the
// refused one is paced too, and answers no head attributed without its commit messages
// (INFRA-3663). Each read has a permit for its own page, and GitHub answers neither page until both
// are asked, so both reads reach the pull request's commits together.
func TestReadsSharingARefusedCommitReadAreBothPaced(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedProjectRepository(t, ctx, pool, "GDGT", "Gadgets", gadgetsRepo)
	const number = 62
	const before = "5555555555555555555555555555555555555555"
	fake := newFakeGitHub(t)
	var pages atomic.Int32
	bothAsked := make(chan struct{})
	fake.handle("GET /repos/acme/gadgets/commits/{sha}/pulls", func(w http.ResponseWriter, r *http.Request) {
		if pages.Add(1) == 2 {
			close(bothAsked)
		}
		select {
		case <-bothAsked:
		case <-time.After(30 * time.Second):
			t.Errorf("the other read's page never came: the two reads did not run side by side")
		case <-r.Context().Done():
			return
		}
		mustEncode(t, w, []any{headReadPullJSON(number, false)})
	})
	var commitReads atomic.Int32
	fake.handle(fmt.Sprintf("GET /repos/acme/gadgets/pulls/%d/commits", number), func(w http.ResponseWriter, _ *http.Request) {
		commitReads.Add(1)
		mustEncode(t, w, []any{headReadCommit(headReadX, "feat: the work")})
	})
	leaveCommitPullPermits(t, ctx, pool, 1, 2)
	client := fake.newTestClient()
	messages := &CommitMessageReads{}
	shas := []string{before, headReadX}
	pulls := make([]CommitPulls, len(shas))
	errs := make([]error, len(shas))
	var reads sync.WaitGroup
	for index, sha := range shas {
		reads.Go(func() {
			pulls[index], errs[index] = NewAttributor().ReadCommitPulls(ctx, pool, client, messages, gadgetsRepo, sha, time.Now())
		})
	}
	reads.Wait()
	for index, sha := range shas {
		if !errors.Is(errs[index], ErrCommitPullPaced) || len(pulls[index].Heads) != 0 {
			t.Errorf("the read at %s answered %d pull requests and %v, want none and ErrCommitPullPaced: #%d's commits were never read",
				sha, len(pulls[index].Heads), errs[index], number)
		}
	}
	if sent := commitReads.Load(); sent != 0 {
		t.Errorf("GitHub was asked for #%d's commits %d times with no permit left, want 0", number, sent)
	}
}

// A paced read's refusal is of its own permit, not GitHub's answer, so the memo keeps none of it:
// the merge refresh of the same results read, which takes no permit, reads the pull request's
// commits as it would with no paced read before it (INFRA-3663).
func TestAPacedCommitReadLeavesNothingInTheMemo(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	own := seedGadgetsIssue(t, ctx, pool, 1)
	const number = 63
	fake := newFakeGitHub(t)
	fake.handle(fmt.Sprintf("GET /repos/acme/gadgets/pulls/%d", number), func(w http.ResponseWriter, _ *http.Request) {
		mustEncode(t, w, headReadPullJSON(number, false))
	})
	fake.handle("GET /repos/acme/gadgets/commits/{sha}/pulls", func(w http.ResponseWriter, _ *http.Request) {
		mustEncode(t, w, []any{headReadPullJSON(number, false)})
	})
	var commitReads atomic.Int32
	fake.handle(fmt.Sprintf("GET /repos/acme/gadgets/pulls/%d/commits", number), func(w http.ResponseWriter, _ *http.Request) {
		commitReads.Add(1)
		mustEncode(t, w, []any{headReadCommit(headReadX, "feat: the work\n\nDispatch: "+own)})
	})
	leaveCommitPullPermits(t, ctx, pool, 1, 1)
	client := fake.newTestClient()
	messages := &CommitMessageReads{}
	attributor := NewAttributor()
	if _, err := attributor.ReadCommitPulls(ctx, pool, client, messages, gadgetsRepo, headReadX, time.Now()); !errors.Is(err, ErrCommitPullPaced) {
		t.Fatalf("a read with one permit for its page and its pull request's commits answered %v, want ErrCommitPullPaced", err)
	}
	if err := attributor.RefreshPullRequestHead(ctx, pool, client, nil, messages, gadgetsRepo, number, time.Now()); err != nil {
		t.Fatalf("refresh #%d after the paced read: %v", number, err)
	}
	if sent := commitReads.Load(); sent != 1 {
		t.Fatalf("GitHub was asked for #%d's commits %d times, want once, by the refresh", number, sent)
	}
	if got := readHead(t, ctx, pool, gadgetsRepo, number); creditedTo(got.IssueKey) != own {
		t.Errorf("#%d is credited to %q after the refresh, want %s, which its commit names", number, creditedTo(got.IssueKey), own)
	}
}

// A former head answers for its commit only as its pull request's current row would: a row an
// incomplete write left (attribution_complete false) may be the asking issue's pull request unless
// it credits that issue, so its former heads answer nothing and the results read reads the commit
// through (INFRA-3663).
func TestAFormerHeadOfAnIncompletePullRequestIsNotAStoredHead(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	issue := seedHeadIssue(t, ctx, pool, 8)
	const former = "2222222222222222222222222222222222222222"
	const current = "3333333333333333333333333333333333333333"
	at := time.Now()
	if err := UpsertPullRequestHead(ctx, pool, nil, PullRequestHead{
		Repo: "acme/widgets", Number: 8, HeadSHA: current, HeadRef: "topic-8", BaseRef: "main", State: "open",
		AttributionSource: "none", Title: "the work", URL: "https://github.com/acme/widgets/pull/8", EventAt: &at,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `insert into pull_request_former_heads (repo, number, head_sha) values ('acme/widgets', 8, $1)`, former); err != nil {
		t.Fatal(err)
	}
	var none HeadAnswers
	for _, row := range []struct {
		what, credits, asking string
		complete              bool
		stored                bool
	}{
		{"an incomplete row crediting no issue", "", issue, false, false},
		{"an incomplete row crediting the asking issue", issue, issue, false, true},
		{"an incomplete row crediting another issue", issue, "HEAD-9", false, false},
		{"a complete row crediting no issue", "", issue, true, true},
	} {
		var credits *string
		if row.credits != "" {
			credits = &row.credits
		}
		if _, err := pool.Exec(ctx, `update pull_request_heads set issue_key = $1, attribution_complete = $2
			where repo = 'acme/widgets' and number = 8`, credits, row.complete); err != nil {
			t.Fatal(err)
		}
		stored, _, err := HeadStoredAt(ctx, pool, "Acme/Widgets", former, row.asking, none)
		if err != nil {
			t.Fatal(err)
		}
		if stored != row.stored {
			t.Errorf("HeadStoredAt at the former head of %s, asked for %s = %v, want %v", row.what, row.asking, stored, row.stored)
		}
	}
}

// A former head that a complete pull request and an incomplete, uncredited one shared answers
// nothing: the incomplete one may be the asking issue's pull request, so the complete one does not
// answer for it, and the results read reads the commit through as it would with no former heads
// stored. Once the incomplete one credits the asking issue, the former head answers the commit
// (INFRA-3663).
func TestAFormerHeadSharedWithAnIncompletePullRequestIsNotAStoredHead(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	issue := seedHeadIssue(t, ctx, pool, 10)
	const former = "2222222222222222222222222222222222222222"
	at := time.Now()
	for number, head := range map[int]string{10: "3333333333333333333333333333333333333333", 11: "4444444444444444444444444444444444444444"} {
		if err := UpsertPullRequestHead(ctx, pool, nil, PullRequestHead{
			Repo: "acme/widgets", Number: number, HeadSHA: head, HeadRef: fmt.Sprintf("topic-%d", number), BaseRef: "main", State: "open",
			AttributionSource: "none", Title: "the work", URL: fmt.Sprintf("https://github.com/acme/widgets/pull/%d", number), EventAt: &at,
		}); err != nil {
			t.Fatal(err)
		}
		if _, err := pool.Exec(ctx, `insert into pull_request_former_heads (repo, number, head_sha) values ('acme/widgets', $1, $2)`, number, former); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := pool.Exec(ctx, `update pull_request_heads set attribution_complete = (number = 10), issue_key = null where repo = 'acme/widgets'`); err != nil {
		t.Fatal(err)
	}
	var none HeadAnswers
	stored, unattributed, err := HeadStoredAt(ctx, pool, "Acme/Widgets", former, issue, none)
	if err != nil {
		t.Fatal(err)
	}
	if stored || unattributed {
		t.Fatalf("HeadStoredAt at a former head of complete #10 and incomplete, uncredited #11 = (%v, %v), want (false, false): #11 may be %s's pull request",
			stored, unattributed, issue)
	}
	if _, err := pool.Exec(ctx, `update pull_request_heads set issue_key = $1 where repo = 'acme/widgets' and number = 11`, issue); err != nil {
		t.Fatal(err)
	}
	if stored, unattributed, err = HeadStoredAt(ctx, pool, "Acme/Widgets", former, issue, none); err != nil {
		t.Fatal(err)
	}
	if !stored || unattributed {
		t.Fatalf("HeadStoredAt at the former head once incomplete #11 credits %s = (%v, %v), want (true, false)", issue, stored, unattributed)
	}
}

// A send the transport would make again takes a permit before it goes, as each first send does: two
// reads whose first sends take the hour's last two permits and lose their kept-alive connections
// send nothing again, the hour holds no send more than the budget, both reads are paced, and the
// next read sends nothing (INFRA-3663).
func TestASendAgainOnASpentBudgetIsNotSent(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	const warmA = "c4c4c4c4c4c4c4c4c4c4c4c4c4c4c4c4c4c4c4c4"
	const warmB = "c5c5c5c5c5c5c5c5c5c5c5c5c5c5c5c5c5c5c5c5"
	const shaA = "d6d6d6d6d6d6d6d6d6d6d6d6d6d6d6d6d6d6d6d6"
	const shaB = "d7d7d7d7d7d7d7d7d7d7d7d7d7d7d7d7d7d7d7d7"
	const next = "e8e8e8e8e8e8e8e8e8e8e8e8e8e8e8e8e8e8e8e8"
	meet := func(left *atomic.Int32, all chan struct{}, what string) {
		if left.Add(-1) == 0 {
			close(all)
		}
		select {
		case <-all:
		case <-time.After(10 * time.Second):
			t.Errorf("%s: the other request did not arrive", what)
		}
	}
	var warmLeft, firstLeft atomic.Int32
	warmLeft.Store(2)
	firstLeft.Store(2)
	warmAll, firstAll := make(chan struct{}), make(chan struct{})
	var sendsA, sendsB, nextSends atomic.Int32
	fake := newFakeGitHub(t)
	fake.handle("GET /repos/acme/widgets/commits/{sha}/pulls", func(w http.ResponseWriter, r *http.Request) {
		sends := &sendsA
		switch r.PathValue("sha") {
		case warmA, warmB:
			meet(&warmLeft, warmAll, "the warm reads, which leave two kept-alive connections")
			mustEncode(t, w, []any{})
			return
		case next:
			nextSends.Add(1)
			mustEncode(t, w, []any{})
			return
		case shaB:
			sends = &sendsB
		}
		if sends.Add(1) == 1 {
			meet(&firstLeft, firstAll, "the first sends, both in flight on the last permits")
			conn, _, err := http.NewResponseController(w).Hijack()
			if err != nil {
				t.Errorf("take the connection of a first send: %v", err)
				return
			}
			_ = conn.Close()
			return
		}
		mustEncode(t, w, []any{})
	})
	client := fake.newTestClient()
	attributor := NewAttributor()
	readTogether := func(shas ...string) []error {
		errs := make([]error, len(shas))
		var group sync.WaitGroup
		for index, sha := range shas {
			group.Add(1)
			go func(index int, sha string) {
				defer group.Done()
				_, errs[index] = attributor.ReadCommitPulls(ctx, pool, client, nil, "acme/widgets", sha, time.Now())
			}(index, sha)
		}
		group.Wait()
		return errs
	}
	if err := errors.Join(readTogether(warmA, warmB)...); err != nil {
		t.Fatalf("read the two commits whose answers leave two kept-alive connections: %v", err)
	}
	if _, err := pool.Exec(ctx, `delete from commit_pull_read_minutes`); err != nil {
		t.Fatal(err)
	}
	leaveCommitPullPermits(t, ctx, pool, 1, 2)
	errs := readTogether(shaA, shaB)
	if a, b := sendsA.Load(), sendsB.Load(); a != 1 || b != 1 {
		t.Fatalf("GitHub received the two commits' requests %d and %d times, want once each: a send again on a spent budget is not sent", a, b)
	}
	if taken := commitPullPermitsTaken(t, ctx, pool); taken != CommitPullReadsPerHour {
		t.Fatalf("the budget holds %d permits, want %d: no send goes without a permit", taken, CommitPullReadsPerHour)
	}
	for index, sha := range []string{shaA, shaB} {
		if !errors.Is(errs[index], ErrCommitPullPaced) {
			t.Errorf("the read of %s, whose send again found the budget spent, answered %v, want ErrCommitPullPaced", sha, errs[index])
		}
	}
	if _, err := attributor.ReadCommitPulls(ctx, pool, client, nil, "acme/widgets", next, time.Now()); !errors.Is(err, ErrCommitPullPaced) {
		t.Fatalf("the read after the budget was spent answered %v, want ErrCommitPullPaced", err)
	}
	if sent := nextSends.Load(); sent != 0 {
		t.Fatalf("the paced read sent %d requests, want 0", sent)
	}
}

// minuteEndReads is what readAroundAMinuteEnd saw: each later read's answer, and the most sends any
// 60 minutes of the moments GitHub received them hold.
type minuteEndReads struct {
	early, again, later error
	most                int
}

// readAroundAMinuteEnd takes one permit 100 ms before a minute ends and sends it 500 ms after, then
// takes the hour's other 1,999 permits in the next minute and sends them a second after it ends.
// It steps the database's clock forward by step, then reads 100 ms and 200 ms past the hour from
// that minute's end, and two minutes after that. The test's clock stands in for the database's
// (takeCommitPullReadAt) and for the moment GitHub receives each send.
func readAroundAMinuteEnd(t *testing.T, step time.Duration) minuteEndReads {
	t.Helper()
	pool, ctx := deliveryTestPool(t)
	boundary := time.Date(2026, 12, 26, 7, 0, 0, 0, time.UTC)
	var mu sync.Mutex
	var now time.Time
	var late, ahead time.Duration
	var sent []time.Time
	fake := newFakeGitHub(t)
	fake.handle("GET /repos/acme/widgets/commits/{sha}/pulls", func(w http.ResponseWriter, _ *http.Request) {
		mu.Lock()
		sent = append(sent, now.Add(late))
		mu.Unlock()
		mustEncode(t, w, []any{})
	})
	client := fake.newTestClient()
	permits := githubapp.WithRESTInstallationPermit(ctx, func(ctx context.Context, installation int64) error {
		mu.Lock()
		at := now.Add(ahead)
		mu.Unlock()
		taken, err := takeCommitPullReadAt(ctx, pool, installation, at)
		if err != nil {
			return err
		}
		if !taken {
			return ErrCommitPullPaced
		}
		return nil
	})
	read := func(sha string, at time.Time, delay time.Duration) error {
		mu.Lock()
		now, late = at, delay
		mu.Unlock()
		return client.ListCommitPullRequests(permits, "acme", "widgets", sha, 1, nil, func([]byte) error { return nil })
	}
	if err := read("a9a9a9a9a9a9a9a9a9a9a9a9a9a9a9a9a9a9a9a9", boundary.Add(-100*time.Millisecond), 600*time.Millisecond); err != nil {
		t.Fatalf("the read whose permit is taken 100 ms before %s: %v", boundary.Format(time.TimeOnly), err)
	}
	if _, err := pool.Exec(ctx, `insert into commit_pull_read_minutes values (1, $1, $2)`, boundary, CommitPullReadsPerHour-1); err != nil {
		t.Fatalf("take the hour's other permits: %v", err)
	}
	mu.Lock()
	for range CommitPullReadsPerHour - 1 {
		sent = append(sent, boundary.Add(time.Second))
	}
	ahead = step
	mu.Unlock()
	var reads minuteEndReads
	reads.early = read("b9b9b9b9b9b9b9b9b9b9b9b9b9b9b9b9b9b9b9b9", boundary.Add(time.Hour+100*time.Millisecond), 0)
	reads.again = read("d9d9d9d9d9d9d9d9d9d9d9d9d9d9d9d9d9d9d9d9", boundary.Add(time.Hour+200*time.Millisecond), 0)
	reads.later = read("c9c9c9c9c9c9c9c9c9c9c9c9c9c9c9c9c9c9c9c9", boundary.Add(time.Hour+2*time.Minute+100*time.Millisecond), 0)
	mu.Lock()
	defer mu.Unlock()
	for _, from := range sent {
		within := 0
		for _, at := range sent {
			if !at.Before(from) && at.Sub(from) < time.Hour {
				within++
			}
		}
		reads.most = max(reads.most, within)
	}
	return reads
}

// A send can go in the minute after its permit's, and no 60 minutes of sends hold more than
// CommitPullReadsPerHour still, also where the database's clock steps a minute forward: a request
// whose permit is taken 100 ms before a minute ends and whose send goes 500 ms after it, with the
// hour's other 1,999 sends a second after it, leaves no permit for a read 100 ms past the hour from
// that minute's end, while the first send is still in the last 60 minutes; a read two minutes later
// is taken (INFRA-3663).
func TestASendInTheMinuteAfterItsPermitStaysInTheBudget(t *testing.T) {
	t.Parallel()
	for _, step := range []time.Duration{0, time.Minute} {
		t.Run(fmt.Sprintf("the database's clock stepped %s forward", step), func(t *testing.T) {
			t.Parallel()
			reads := readAroundAMinuteEnd(t, step)
			if reads.most > CommitPullReadsPerHour {
				t.Errorf("some 60 minutes hold %d sends, want at most %d", reads.most, CommitPullReadsPerHour)
			}
			if reads.early == nil || reads.again == nil {
				t.Errorf("the reads 100 and 200 ms past the hour from the minute's end answered %v and %v, want both refused: the first send is still in their last 60 minutes", reads.early, reads.again)
			}
			if reads.later != nil {
				t.Errorf("the read two minutes later answered %v, want it sent", reads.later)
			}
		})
	}
}

// A forward step of the database's clock of more than a minute counts the oldest minutes of the
// budget no more before their sends leave the last 60 minutes, and admits their permits again once:
// with a step of two minutes, the one permit taken in the minute before the hour's other 1,999 is
// dropped, so the read 100 ms past the hour from that minute's end is taken and those 60 minutes
// hold 2,001 sends, and the read after it is refused (INFRA-3663: the bound the pull request states).
func TestAClockStepOfTwoMinutesAdmitsTheDroppedMinutesPermitsOnce(t *testing.T) {
	t.Parallel()
	reads := readAroundAMinuteEnd(t, 2*time.Minute)
	if reads.most != CommitPullReadsPerHour+1 {
		t.Errorf("the most sends any 60 minutes hold is %d, want %d: the dropped minute's one permit admitted once", reads.most, CommitPullReadsPerHour+1)
	}
	if reads.early != nil {
		t.Errorf("the read 100 ms past the hour answered %v, want it sent on the dropped minute's permit", reads.early)
	}
	if reads.again == nil {
		t.Error("the read 200 ms past the hour was sent, want refused: the dropped minute's permit is admitted once")
	}
	if reads.later != nil {
		t.Errorf("the read two minutes later answered %v, want it sent", reads.later)
	}
}

// sendDeadlines is a transport that keeps the end of the context each commit-pulls request goes to
// it with, then sends the request on its own copy of net/http's transport, where a send again
// keeps the context of the first send.
type sendDeadlines struct {
	base *http.Transport
	mu   sync.Mutex
	ends []attemptEnd
}

type attemptEnd struct {
	end     time.Time
	bounded bool
}

func (s *sendDeadlines) RoundTrip(r *http.Request) (*http.Response, error) {
	if strings.HasSuffix(r.URL.Path, "/pulls") {
		end, bounded := r.Context().Deadline()
		s.mu.Lock()
		s.ends = append(s.ends, attemptEnd{end, bounded})
		s.mu.Unlock()
	}
	return s.base.RoundTrip(r)
}

// Each send of a commit-pulls request goes under a minute after each permit it took, also where the
// client bounds a call at two hours: the attempt's end is set before its first permit is asked for,
// and each permit it asks for, the one before the transport sends the request again included, and
// each send it makes are bound by that end, so a permit's minute and the one after it hold each of
// its sends (INFRA-3663).
func TestEachSendGoesUnderAMinuteAfterItsPermit(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	const warm = "f1f1f1f1f1f1f1f1f1f1f1f1f1f1f1f1f1f1f1f1"
	const sha = "f2f2f2f2f2f2f2f2f2f2f2f2f2f2f2f2f2f2f2f2"
	var sends atomic.Int32
	fake := newFakeGitHub(t)
	fake.handle("GET /repos/acme/widgets/commits/{sha}/pulls", func(w http.ResponseWriter, r *http.Request) {
		if r.PathValue("sha") == sha && sends.Add(1) == 1 {
			conn, _, err := http.NewResponseController(w).Hijack()
			if err != nil {
				t.Errorf("take the connection of the first send: %v", err)
				return
			}
			_ = conn.Close()
			return
		}
		mustEncode(t, w, []any{})
	})
	transport := &sendDeadlines{base: http.DefaultTransport.(*http.Transport).Clone()}
	t.Cleanup(transport.base.CloseIdleConnections)
	client := fake.newTestClient(githubapp.WithHTTPClient(&http.Client{Transport: transport}), githubapp.WithRequestTimeout(2*time.Hour))
	var mu sync.Mutex
	var asked []time.Time
	var permitEnds []attemptEnd
	permits := githubapp.WithRESTInstallationPermit(ctx, func(ctx context.Context, installation int64) error {
		end, bounded := ctx.Deadline()
		mu.Lock()
		asked = append(asked, time.Now())
		permitEnds = append(permitEnds, attemptEnd{end, bounded})
		mu.Unlock()
		taken, err := TakeCommitPullRead(ctx, pool, installation)
		if err != nil {
			return err
		}
		if !taken {
			return ErrCommitPullPaced
		}
		return nil
	})
	list := func(sha string) error {
		return client.ListCommitPullRequests(permits, "acme", "widgets", sha, 1, nil, func([]byte) error { return nil })
	}
	if err := list(warm); err != nil {
		t.Fatalf("read the commit whose answer leaves a kept-alive connection: %v", err)
	}
	mu.Lock()
	asked, permitEnds = nil, nil
	mu.Unlock()
	transport.mu.Lock()
	transport.ends = nil
	transport.mu.Unlock()
	if err := list(sha); err != nil {
		t.Fatalf("read the commit whose first send loses its connection: %v", err)
	}
	if sent := sends.Load(); sent != 2 {
		t.Fatalf("GitHub received the request %d times, want 2: the first send and the transport's send again", sent)
	}
	mu.Lock()
	defer mu.Unlock()
	transport.mu.Lock()
	defer transport.mu.Unlock()
	if len(asked) != 2 || len(transport.ends) == 0 {
		t.Fatalf("the read asked for %d permits and gave the transport %d attempts, want 2 permits and an attempt", len(asked), len(transport.ends))
	}
	within := asked[0].Add(time.Minute)
	for index, end := range permitEnds {
		if !end.bounded || !end.end.Before(within) {
			t.Errorf("permit %d was asked for with an end at %s (bounded %v), want one before %s, a minute after the first permit was asked for", index+1, end.end.Format(time.RFC3339Nano), end.bounded, within.Format(time.RFC3339Nano))
		}
	}
	for index, end := range transport.ends {
		if !end.bounded || !end.end.Before(within) {
			t.Errorf("attempt %d went to the transport with an end at %s (bounded %v), want one before %s, a minute after the first permit was asked for", index+1, end.end.Format(time.RFC3339Nano), end.bounded, within.Format(time.RFC3339Nano))
		}
	}
}

// A request whose permit comes past the attempt's end is not sent: where the client bounds a call at
// a second and the permit is granted two seconds after it was asked for, GitHub receives nothing,
// as the end is set before the permit is asked for (INFRA-3663).
func TestARequestWhosePermitComesPastItsEndIsNotSent(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	const sha = "f3f3f3f3f3f3f3f3f3f3f3f3f3f3f3f3f3f3f3f3"
	var sends atomic.Int32
	fake := newFakeGitHub(t)
	fake.handle("GET /repos/acme/widgets/commits/{sha}/pulls", func(w http.ResponseWriter, _ *http.Request) {
		sends.Add(1)
		mustEncode(t, w, []any{})
	})
	client := fake.newTestClient(githubapp.WithRequestTimeout(time.Second))
	permits := githubapp.WithRESTInstallationPermit(ctx, func(ctx context.Context, installation int64) error {
		taken, err := TakeCommitPullRead(ctx, pool, installation)
		if err != nil {
			return err
		}
		if !taken {
			return ErrCommitPullPaced
		}
		time.Sleep(2 * time.Second)
		return nil
	})
	err := client.ListCommitPullRequests(permits, "acme", "widgets", sha, 1, nil, func([]byte) error { return nil })
	if sent := sends.Load(); sent != 0 {
		t.Fatalf("GitHub received %d sends of a request whose permit came a second past the attempt's end, want 0", sent)
	}
	if err == nil {
		t.Fatal("the read whose permit came past its end answered no error, want the end's")
	}
}

// askAgainOnceEnded is a transport that, at each commit-pulls send it gets, ends the caller's
// context and then asks the request for its body again, as net/http does before it sends a
// request again. It keeps what each ask answered and sends no commit-pulls request to GitHub; the
// other requests go on its own copy of net/http's transport.
type askAgainOnceEnded struct {
	base   *http.Transport
	end    context.CancelFunc
	mu     sync.Mutex
	sends  int
	asked  []error
	noBody bool
}

func (a *askAgainOnceEnded) RoundTrip(r *http.Request) (*http.Response, error) {
	if !strings.HasSuffix(r.URL.Path, "/pulls") {
		return a.base.RoundTrip(r)
	}
	a.end()
	a.mu.Lock()
	defer a.mu.Unlock()
	a.sends++
	if r.GetBody == nil {
		a.noBody = true
	} else {
		body, err := r.GetBody()
		if body != nil {
			_ = body.Close()
		}
		a.asked = append(a.asked, err)
	}
	if r.Body != nil {
		_ = r.Body.Close()
	}
	return nil, errors.New("the test's transport sends no commit-pulls request")
}

// A permit is not asked for once the attempt's context has ended: where the caller's context ends
// after the first permit, and net/http then asks the request for its body again to send it again,
// the body answers the context's end and no second permit is asked for (INFRA-3663).
func TestASendAgainAfterTheCallersEndAsksNoPermit(t *testing.T) {
	t.Parallel()
	const sha = "f4f4f4f4f4f4f4f4f4f4f4f4f4f4f4f4f4f4f4f4"
	fake := newFakeGitHub(t)
	fake.handle("GET /repos/acme/widgets/commits/{sha}/pulls", func(w http.ResponseWriter, _ *http.Request) {
		mustEncode(t, w, []any{})
	})
	caller, end := context.WithCancel(t.Context())
	defer end()
	transport := &askAgainOnceEnded{base: http.DefaultTransport.(*http.Transport).Clone(), end: end}
	t.Cleanup(transport.base.CloseIdleConnections)
	client := fake.newTestClient(githubapp.WithHTTPClient(&http.Client{Transport: transport}))
	var permits atomic.Int32
	ctx := githubapp.WithRESTInstallationPermit(caller, func(context.Context, int64) error {
		permits.Add(1)
		return nil
	})
	if err := client.ListCommitPullRequests(ctx, "acme", "widgets", sha, 1, nil, func([]byte) error { return nil }); err == nil {
		t.Fatal("the read whose caller ended answered no error, want one")
	}
	transport.mu.Lock()
	defer transport.mu.Unlock()
	if transport.noBody || transport.sends == 0 {
		t.Fatalf("the commit-pulls request went to the transport %d times, with no GetBody %v; want a GetBody that asks its permit first", transport.sends, transport.noBody)
	}
	for index, err := range transport.asked {
		if !errors.Is(err, context.Canceled) {
			t.Errorf("ask %d for the body again after the caller's end answered %v, want context.Canceled", index+1, err)
		}
	}
	if asked := permits.Load(); asked != 1 {
		t.Fatalf("the read asked for %d permits, want 1: none once the caller's context has ended", asked)
	}
}
