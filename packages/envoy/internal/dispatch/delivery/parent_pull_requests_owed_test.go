package delivery

import (
	"context"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/cireconcile/checkstore"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/githubtest"
)

const pullRequestMovesOwedMigration = 20261222142001

func recordedClient(t *testing.T, fake *fakeGitHub) (*githubapp.Client, func() []string) {
	t.Helper()
	var mu sync.Mutex
	var sent []string
	client := newAppClient(t, githubtest.Spec{
		Record: func(r *http.Request) {
			mu.Lock()
			defer mu.Unlock()
			sent = append(sent, r.Method+" "+r.URL.Path)
		},
		Handle: fake.mux.ServeHTTP,
	})
	return client, func() []string {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(sent)
	}
}

func rowVersions(t *testing.T, ctx context.Context, pool *store.Pool) map[string]string {
	t.Helper()
	rows, err := pool.Query(ctx, `select repo || '#' || number, xmin::text from pull_request_heads`)
	if err != nil {
		t.Fatalf("read the rows' versions: %v", err)
	}
	versions := map[string]string{}
	var key, version string
	if _, err := pgx.ForEachRow(rows, []any{&key, &version}, func() error {
		versions[key] = version
		return nil
	}); err != nil {
		t.Fatalf("read the rows' versions: %v", err)
	}
	return versions
}

func owedMoves(t *testing.T, ctx context.Context, pool *store.Pool) []string {
	t.Helper()
	rows, err := pool.Query(ctx, `select repo || '#' || number from pull_request_moves_owed order by repo, number`)
	if err != nil {
		t.Errorf("read the owed moves: %v", err)
		return nil
	}
	owed, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Errorf("read the owed moves: %v", err)
		return nil
	}
	return owed
}

func forkURL(number int) string {
	return fmt.Sprintf("https://github.com/%s/pull/%d", forkRepo, number)
}

func transferredPull(number int, repo string) map[string]any {
	pull := parentPullJSON(number, "the work", "legion/work", fmt.Sprintf("%040x", number), "open")
	pull["html_url"] = fmt.Sprintf("https://github.com/%s/pull/%d", repo, number)
	pull["head"].(map[string]any)["repo"] = map[string]any{"full_name": repo}
	pull["base"].(map[string]any)["repo"] = map[string]any{"full_name": repo}
	return pull
}

func TestAPassOverRowsNoWriteChangedAsksGitHubNothingAndWritesNothing(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	issue := seedHeadIssue(t, ctx, pool, 3)
	now := time.Now().UTC().Truncate(time.Microsecond)
	readAt := now.Add(-10 * time.Minute)
	storeForkKeyedRow(t, ctx, pool, 41, parentURL(41), "open", issue, readAt)
	storeForkKeyedRow(t, ctx, pool, 42, "https://github.com/acme/renamed/pull/42", "open", issue, readAt)
	storeForkKeyedRow(t, ctx, pool, 43, "https://github.com/elsewhere/widgets/pull/43", "open", issue, readAt)
	storeForkKeyedRow(t, ctx, pool, 44, forkURL(44), "open", issue, readAt)
	fake := newFakeGitHub(t)
	fake.answerInstallation(parentRepo, http.StatusNotFound)
	fake.answerInstallation("elsewhere/widgets", http.StatusNotFound)
	serveForkOf(t, fake, forkRepo, parentRepo)
	reads := &parentReads{}
	servePulls(t, fake, reads, map[string]map[string]any{
		parentRepo + "#41":     parentPullJSON(41, "the work", "legion/work", fmt.Sprintf("%040x", 41), "open"),
		"elsewhere/widgets#43": transferredPull(43, "elsewhere/widgets"),
	})

	first := NewReconcile(pool, fake.newTestClient(), events.NewBroker(), NewAttributor()).WithCheckDebt(checkstore.Debt{})
	if err := first.ReadParentPullRequests(ctx, now); err != nil {
		t.Fatalf("the first pass: %v", err)
	}
	if row, held := readParentRow(t, ctx, pool, parentRepo, 41); !held || row.readViaText() != forkRepo {
		t.Fatalf("premise: after the first pass (%s, 41) = %+v (held %v), want it moved, read via %s", parentRepo, row, held, forkRepo)
	}
	if got := reads.of("elsewhere/widgets#43"); len(got) != 1 {
		t.Fatalf("premise: the first pass read elsewhere/widgets#43 %d times, want once", len(got))
	}
	for _, number := range []int{42, 43, 44} {
		if _, held := readParentRow(t, ctx, pool, forkRepo, number); !held {
			t.Fatalf("premise: after the first pass (%s, %d) is gone", forkRepo, number)
		}
	}
	if owed := owedMoves(t, ctx, pool); len(owed) != 0 {
		t.Errorf("after the first pass the moves of %v are owed, want none: each check settles its owe", owed)
	}
	if _, err := pool.Exec(ctx, `update pull_request_heads set url = url, checked_at = $3 where repo = $1 and number = $2`,
		forkRepo, 42, now); err != nil {
		t.Fatalf("rewrite (%s, 42) with its own url: %v", forkRepo, err)
	}
	before := rowVersions(t, ctx, pool)

	client, sent := recordedClient(t, fake)
	second := NewReconcile(pool, client, events.NewBroker(), NewAttributor()).WithCheckDebt(checkstore.Debt{})
	if err := second.ReadParentPullRequests(ctx, now.Add(5*time.Minute)); err != nil {
		t.Fatalf("the second process's pass: %v", err)
	}
	if got := sent(); len(got) != 0 {
		t.Errorf("the second process's pass over rows no write changed asked GitHub %q, want nothing", got)
	}
	if after := rowVersions(t, ctx, pool); !maps.Equal(after, before) {
		t.Errorf("the second process's pass wrote rows: their versions went from %v to %v", before, after)
	}
}

func TestARowTheReleaseBeforeWritesUnderTheForkIsCheckedOnceAfterItsWrite(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	issue := seedHeadIssue(t, ctx, pool, 3)
	now := time.Now().UTC().Truncate(time.Microsecond)
	readAt := now.Add(-10 * time.Minute)
	fake := newFakeGitHub(t)
	fake.answerInstallation(parentRepo, http.StatusNotFound)
	fake.answerInstallation("elsewhere/widgets", http.StatusNotFound)
	serveForkOf(t, fake, forkRepo, parentRepo)
	reads := &parentReads{}
	servePulls(t, fake, reads, map[string]map[string]any{
		parentRepo + "#45":     parentPullJSON(45, "the work", "legion/work", fmt.Sprintf("%040x", 45), "open"),
		parentRepo + "#46":     parentPullJSON(46, "the work", "legion/work", fmt.Sprintf("%040x", 46), "open"),
		parentRepo + "#48":     parentPullJSON(48, "the work", "legion/work", fmt.Sprintf("%040x", 48), "open"),
		"elsewhere/widgets#47": transferredPull(47, "elsewhere/widgets"),
	})
	reconcile := NewReconcile(pool, fake.newTestClient(), events.NewBroker(), NewAttributor()).WithCheckDebt(checkstore.Debt{})
	if err := reconcile.ReadParentPullRequests(ctx, now); err != nil {
		t.Fatalf("the pass over no row: %v", err)
	}

	setURL := func(number int, url string) {
		t.Helper()
		if _, err := pool.Exec(ctx, `update pull_request_heads set url = $3 where repo = $1 and number = $2`, forkRepo, number, url); err != nil {
			t.Fatalf("give (%s, %d) the url %s: %v", forkRepo, number, url, err)
		}
	}
	storeForkKeyedRow(t, ctx, pool, 45, parentURL(45), "open", issue, readAt)
	storeForkKeyedRow(t, ctx, pool, 46, forkURL(46), "open", issue, readAt)
	setURL(46, parentURL(46))
	storeForkKeyedRow(t, ctx, pool, 47, "https://github.com/elsewhere/widgets/pull/47", "open", issue, readAt)
	storeForkKeyedRow(t, ctx, pool, 48, parentURL(48), "open", issue, readAt)
	setURL(48, forkURL(48))

	if err := reconcile.ReadParentPullRequests(ctx, now.Add(5*time.Minute)); err != nil {
		t.Fatalf("the pass after the writes: %v", err)
	}
	for _, number := range []int{45, 46} {
		if row, held := readParentRow(t, ctx, pool, parentRepo, number); !held || row.readViaText() != forkRepo {
			t.Errorf("(%s, %d) = %+v (held %v), want it moved, read via %s", parentRepo, number, row, held, forkRepo)
		}
	}
	for key, want := range map[string]int{parentRepo + "#45": 1, parentRepo + "#46": 1, "elsewhere/widgets#47": 1, parentRepo + "#48": 0} {
		if got := reads.of(key); len(got) != want {
			t.Errorf("the pass read %s %d times, want %d", key, len(got), want)
		}
	}
	for _, number := range []int{47, 48} {
		if row, held := readParentRow(t, ctx, pool, forkRepo, number); !held || row.readVia != nil {
			t.Errorf("(%s, %d) = %+v (held %v), want it as stored", forkRepo, number, row, held)
		}
	}
	if owed := owedMoves(t, ctx, pool); len(owed) != 0 {
		t.Errorf("after the pass the moves of %v are owed, want none", owed)
	}

	client, sent := recordedClient(t, fake)
	second := NewReconcile(pool, client, events.NewBroker(), NewAttributor()).WithCheckDebt(checkstore.Debt{})
	if err := second.ReadParentPullRequests(ctx, now.Add(10*time.Minute)); err != nil {
		t.Fatalf("the second process's pass: %v", err)
	}
	if got := sent(); len(got) != 0 {
		t.Errorf("the second process's pass asked GitHub %q, want nothing", got)
	}
}

func TestTheMigrationOwesTheMoveOfEachRowStoredBeforeIt(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	issue := seedHeadIssue(t, ctx, pool, 3)
	for _, statement := range []string{
		`drop table pull_request_moves_owed`,
		`drop function pull_request_moves_owe() cascade`,
		`drop function pull_request_heads_moves_to(text, integer, text, text)`,
		fmt.Sprintf(`delete from schema_migrations where version = %d`, pullRequestMovesOwedMigration),
	} {
		if _, err := pool.Exec(ctx, statement); err != nil {
			t.Fatalf("put the database back to before migration %d (%s): %v", pullRequestMovesOwedMigration, statement, err)
		}
	}
	readAt := time.Now().Add(-10 * time.Minute)
	storeForkKeyedRow(t, ctx, pool, 51, parentURL(51), "open", issue, readAt)
	storeForkKeyedRow(t, ctx, pool, 52, "https://github.com/elsewhere/widgets/pull/52", "merged", issue, readAt)
	storeForkKeyedRow(t, ctx, pool, 53, forkURL(53), "open", issue, readAt)
	storeForkKeyedRow(t, ctx, pool, 54, "https://github.com/ACME/Widgets/pull/54", "open", issue, readAt)
	storeForkKeyedRow(t, ctx, pool, 55, "", "open", issue, readAt)
	storeForkKeyedRow(t, ctx, pool, 56, parentURL(57), "open", issue, readAt)
	storeParentRow(t, ctx, pool, 58, fmt.Sprintf("%040x", 58), issue, readAt)

	if err := storetest.WithTestDeadline(t, &store.Store{Pool: pool}).Migrate(ctx); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	if got, want := owedMoves(t, ctx, pool), []string{forkRepo + "#51", forkRepo + "#52"}; !slices.Equal(got, want) {
		t.Errorf("the migration owes the moves of %v, want %v", got, want)
	}
	var body string
	if err := pool.QueryRow(ctx, `select prosrc from pg_proc where proname = 'pull_request_heads_moves_to'`).Scan(&body); err != nil {
		t.Fatalf("read pull_request_heads_moves_to: %v", err)
	}
	if !strings.Contains(body, "'"+refs.PullRequestURLPattern+"'") {
		t.Errorf("pull_request_heads_moves_to matches no refs.PullRequestURLPattern: %s", body)
	}
}

func TestAWriteThatOwesTheMoveDuringItsReadStands(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	issue := seedHeadIssue(t, ctx, pool, 3)
	storeForkKeyedRow(t, ctx, pool, 59, "https://github.com/elsewhere/widgets/pull/59", "open", issue, time.Now().Add(-10*time.Minute))
	fake := newFakeGitHub(t)
	fake.answerInstallation(parentRepo, http.StatusNotFound)
	fake.answerInstallation("elsewhere/widgets", http.StatusNotFound)
	serveForkOf(t, fake, forkRepo, parentRepo)
	var rewritten atomic.Bool
	fake.handle("GET /repos/elsewhere/widgets/pulls/59", func(w http.ResponseWriter, _ *http.Request) {
		if _, err := pool.Exec(ctx, `update pull_request_heads set url = $3 where repo = $1 and number = $2`, forkRepo, 59, parentURL(59)); err != nil {
			t.Errorf("give (%s, 59) the parent's url during its read: %v", forkRepo, err)
		} else {
			rewritten.Store(true)
		}
		mustEncode(t, w, transferredPull(59, "elsewhere/widgets"))
	})
	servePulls(t, fake, &parentReads{}, map[string]map[string]any{
		parentRepo + "#59": parentPullJSON(59, "the work", "legion/work", fmt.Sprintf("%040x", 59), "open"),
	})
	var buffer lockedBuffer
	reconcile := NewReconcile(pool, fake.newTestClient(), events.NewBroker(), NewAttributor()).WithCheckDebt(checkstore.Debt{})
	reconcile.log = slog.New(slog.NewJSONHandler(&buffer, nil))

	moved, err := reconcile.moveParentPullRequests(ctx)
	if !rewritten.Load() {
		t.Fatalf("control: the read of elsewhere/widgets#59 never ran, so nothing gave the row the parent's url")
	}
	if err != nil || moved != 0 {
		t.Fatalf("the first move answered %d, %v; want 0 and no error: the pull request it read was transferred", moved, err)
	}
	moved, err = reconcile.moveParentPullRequests(ctx)
	if err != nil || moved != 1 {
		t.Fatalf("the second move answered %d, %v; want 1 and no error: the write during the read owed the row's move", moved, err)
	}
	if row, held := readParentRow(t, ctx, pool, parentRepo, 59); !held || row.readViaText() != forkRepo {
		t.Fatalf("(%s, 59) = %+v (held %v), want it moved, read via %s", parentRepo, row, held, forkRepo)
	}
}

func TestARowWhoseMoveReadFailsIsCheckedAgainAtTheNextPass(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	issue := seedHeadIssue(t, ctx, pool, 3)
	storeForkKeyedRow(t, ctx, pool, 60, parentURL(60), "open", issue, time.Now().Add(-10*time.Minute))
	fake := newFakeGitHub(t)
	fake.answerInstallation(parentRepo, http.StatusNotFound)
	serveForkOf(t, fake, forkRepo, parentRepo)
	var asked atomic.Int32
	fake.handle("GET /repos/upstream/widgets/pulls/60", func(w http.ResponseWriter, _ *http.Request) {
		if asked.Add(1) == 1 {
			w.WriteHeader(http.StatusInternalServerError)
			fmt.Fprint(w, `{"message":"Server Error"}`)
			return
		}
		mustEncode(t, w, parentPullJSON(60, "the work", "legion/work", fmt.Sprintf("%040x", 60), "open"))
	})
	reconcile := NewReconcile(pool, fake.newTestClient(), events.NewBroker(), NewAttributor()).WithCheckDebt(checkstore.Debt{})

	moved, err := reconcile.moveParentPullRequests(ctx)
	if got := asked.Load(); got != 1 {
		t.Fatalf("control: the first move read %s#60 %d times, want once", parentRepo, got)
	}
	if err != nil || moved != 0 {
		t.Fatalf("the first move answered %d, %v; want 0 and no error: its read failed", moved, err)
	}
	moved, err = reconcile.moveParentPullRequests(ctx)
	if err != nil || moved != 1 {
		t.Fatalf("the second move answered %d, %v; want 1 and no error: the failed read left the row owed", moved, err)
	}
	if row, held := readParentRow(t, ctx, pool, parentRepo, 60); !held || row.readViaText() != forkRepo {
		t.Fatalf("(%s, 60) = %+v (held %v), want it moved, read via %s", parentRepo, row, held, forkRepo)
	}
}
