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

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const pullRequestMovesOwedMigration, pullRequestMovesOwedAgainMigration = 20261222142001, 20270101170012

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

// owedMoves lists the live owed moves, which a write owed.
func owedMoves(t *testing.T, ctx context.Context, pool *store.Pool) []string {
	t.Helper()
	return movesOwed(t, ctx, pool, false)
}

// owedAgainMoves lists the moves the moves pass owed again (oweMovesAgain).
func owedAgainMoves(t *testing.T, ctx context.Context, pool *store.Pool) []string {
	t.Helper()
	return movesOwed(t, ctx, pool, true)
}

func movesOwed(t *testing.T, ctx context.Context, pool *store.Pool, again bool) []string {
	t.Helper()
	rows, err := pool.Query(ctx, `select repo || '#' || number from pull_request_moves_owed where owed_again = $1 order by repo, number`, again)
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

func deleteForkMoveDebt(t *testing.T, ctx context.Context, pool *store.Pool, want int) {
	t.Helper()
	deleted, err := pool.Exec(ctx, `delete from pull_request_moves_owed where repo = $1`, forkRepo)
	if err != nil {
		t.Fatalf("simulate the older build settling the moves under %s: %v", forkRepo, err)
	}
	if got := deleted.RowsAffected(); got != int64(want) {
		t.Fatalf("control: deleted %d owed moves under %s, want %d", got, forkRepo, want)
	}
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

	first := NewReconcile(pool, fake.newTestClient(), events.NewBroker(), NewAttributor())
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
	second := NewReconcile(pool, client, events.NewBroker(), NewAttributor())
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
	reconcile := NewReconcile(pool, fake.newTestClient(), events.NewBroker(), NewAttributor())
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
	second := NewReconcile(pool, client, events.NewBroker(), NewAttributor())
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
		`drop function pull_request_moves_owed_gone()`,
		`drop function pull_request_move_settle(text, integer, bigint)`,
		`drop function pull_request_heads_moves_to(text, integer, text, text)`,
		fmt.Sprintf(`delete from schema_migrations where version in (%d, %d)`, pullRequestMovesOwedMigration, pullRequestMovesOwedAgainMigration),
	} {
		if _, err := pool.Exec(ctx, statement); err != nil {
			t.Fatalf("put the database back to before migrations %d and %d (%s): %v",
				pullRequestMovesOwedMigration, pullRequestMovesOwedAgainMigration, statement, err)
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
	if got := owedAgainMoves(t, ctx, pool); len(got) != 0 {
		t.Errorf("the migrations owe the moves of %v again, want none: only the moves pass owes a move again", got)
	}
	var body string
	if err := pool.QueryRow(ctx, `select prosrc from pg_proc where proname = 'pull_request_heads_moves_to'`).Scan(&body); err != nil {
		t.Fatalf("read pull_request_heads_moves_to: %v", err)
	}
	if !strings.Contains(body, "'"+refs.PullRequestURLPattern+"'") {
		t.Errorf("pull_request_heads_moves_to matches no refs.PullRequestURLPattern: %s", body)
	}
}

func movesOwedAgainReceipts(t *testing.T, ctx context.Context, pool *store.Pool) []string {
	t.Helper()
	rows, err := pool.Query(ctx, `select build from release_pass_receipts where pass = $1 order by build`, movesOwedAgainPass)
	if err != nil {
		t.Fatalf("read the receipts of %s: %v", movesOwedAgainPass, err)
	}
	builds, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the receipts of %s: %v", movesOwedAgainPass, err)
	}
	return builds
}

func TestTheMovesPassOwesEligibleMovesAgainOnceUnderItsReceipt(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	const settled, stillOwed, ineligible = 51, 52, 53
	readAt := time.Now().Add(-10 * time.Minute)
	storeForkKeyedRow(t, ctx, pool, settled, parentURL(settled), "open", "", readAt)
	storeForkKeyedRow(t, ctx, pool, stillOwed, parentURL(stillOwed), "open", "", readAt)
	storeForkKeyedRow(t, ctx, pool, ineligible, forkURL(ineligible), "open", "", readAt)
	olderBuildSettles := func(number int) {
		t.Helper()
		if tag, err := pool.Exec(ctx, `delete from pull_request_moves_owed where repo = $1 and number = $2`, forkRepo, number); err != nil || tag.RowsAffected() != 1 {
			t.Fatalf("control: the older build settled %d moves of %s#%d (%v), want 1", tag.RowsAffected(), forkRepo, number, err)
		}
	}
	olderBuildSettles(settled)
	key := func(number int) string { return fmt.Sprintf("%s#%d", forkRepo, number) }
	const thisBuild = "1111111111111111111111111111111111111111"
	reconcile := NewReconcile(pool, newFakeGitHub(t).newTestClient(), events.NewBroker(), NewAttributor()).ServesBuild(thisBuild)
	oweAgain := func() {
		t.Helper()
		if err := reconcile.oweMovesAgain(ctx); err != nil {
			t.Fatalf("owe the moves again: %v", err)
		}
	}
	check := func(step string, live, again, receipts []string) {
		t.Helper()
		if got := owedMoves(t, ctx, pool); !slices.Equal(got, live) {
			t.Errorf("%s: the live owed moves are %v, want %v", step, got, live)
		}
		if got := owedAgainMoves(t, ctx, pool); !slices.Equal(got, again) {
			t.Errorf("%s: the moves owed again are %v, want %v", step, got, again)
		}
		if got := movesOwedAgainReceipts(t, ctx, pool); !slices.Equal(got, receipts) {
			t.Errorf("%s: the receipts of %s name %v, want %v", step, movesOwedAgainPass, got, receipts)
		}
	}
	check("control: before the pass", []string{key(stillOwed)}, nil, nil)

	oweAgain()
	check("the first pass", []string{key(stillOwed)}, []string{key(settled)}, []string{thisBuild})

	var revision int64
	if err := pool.QueryRow(ctx, `select revision from pull_request_moves_owed where repo = $1 and number = $2`, forkRepo, settled).Scan(&revision); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, settleMoveQuery, forkRepo, settled, revision); err != nil {
		t.Fatalf("settle %s: %v", key(settled), err)
	}
	oweAgain()
	check("this build's settle keeps the receipt, and the next pass owes nothing again", []string{key(stillOwed)}, nil, []string{thisBuild})

	olderBuildSettles(stillOwed)
	check("a delete by the build before takes the receipt away", nil, nil, nil)
	oweAgain()
	check("the pass after the build before's delete", nil, []string{key(settled), key(stillOwed)}, []string{thisBuild})

	if _, err := pool.Exec(ctx, `update pull_request_heads set url = $3 where repo = $1 and number = $2`,
		forkRepo, stillOwed, fmt.Sprintf("https://github.com/UPSTREAM/Widgets/pull/%d", stillOwed)); err != nil {
		t.Fatalf("owe the move of %s by a write: %v", key(stillOwed), err)
	}
	check("a write owes its move live again", []string{key(stillOwed)}, []string{key(settled)}, []string{thisBuild})
}

func TestTheMovesOwedGoneTriggerHasNoPublicExecuteGrantAndNamesThePass(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	var publicExecute bool
	var body string
	if err := pool.QueryRow(ctx, `
		select exists (
			select from pg_catalog.aclexplode(coalesce(p.proacl, pg_catalog.acldefault('f', p.proowner))) a
			where a.grantee = 0 and a.privilege_type = 'EXECUTE'
		), p.prosrc
		from pg_catalog.pg_proc p where p.oid = 'public.pull_request_moves_owed_gone()'::regprocedure
	`).Scan(&publicExecute, &body); err != nil {
		t.Fatalf("read the owed-move delete trigger function: %v", err)
	}
	if publicExecute {
		t.Error("PUBLIC can execute pull_request_moves_owed_gone")
	}
	if !strings.Contains(body, "'"+movesOwedAgainPass+"'") {
		t.Errorf("pull_request_moves_owed_gone takes away no receipt of %s: %s", movesOwedAgainPass, body)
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
	reconcile := NewReconcile(pool, fake.newTestClient(), events.NewBroker(), NewAttributor())
	reconcile.log = slog.New(slog.NewJSONHandler(&buffer, nil))

	moved, _, err := reconcile.moveParentPullRequests(ctx)
	if !rewritten.Load() {
		t.Fatalf("control: the read of elsewhere/widgets#59 never ran, so nothing gave the row the parent's url")
	}
	if err != nil || moved != 0 {
		t.Fatalf("the first move answered %d, %v; want 0 and no error: the pull request it read was transferred", moved, err)
	}
	moved, _, err = reconcile.moveParentPullRequests(ctx)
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
	reconcile := NewReconcile(pool, fake.newTestClient(), events.NewBroker(), NewAttributor())

	moved, _, err := reconcile.moveParentPullRequests(ctx)
	if got := asked.Load(); got != 1 {
		t.Fatalf("control: the first move read %s#60 %d times, want once", parentRepo, got)
	}
	if err != nil || moved != 0 {
		t.Fatalf("the first move answered %d, %v; want 0 and no error: its read failed", moved, err)
	}
	moved, _, err = reconcile.moveParentPullRequests(ctx)
	if err != nil || moved != 1 {
		t.Fatalf("the second move answered %d, %v; want 1 and no error: the failed read left the row owed", moved, err)
	}
	if row, held := readParentRow(t, ctx, pool, parentRepo, 60); !held || row.readViaText() != forkRepo {
		t.Fatalf("(%s, 60) = %+v (held %v), want it moved, read via %s", parentRepo, row, held, forkRepo)
	}
}

func TestASettledParentMoveWaitsForVerifiedStoredEvidenceWithoutGitHubReads(t *testing.T) {
	t.Parallel()
	r := newWriterRig(t, true)
	const number, pullID = 65, 65001
	now := time.Now().UTC()
	p := r.serve(writerPull{repo: parentRepo, number: number, pullID: pullID, headRepo: forkRepo,
		headID: writerForkID, headRef: "legion/" + r.issue})
	storeForkKeyedRow(t, r.ctx, r.pool, number, p.url(), "open", r.issue, now)
	if _, err := r.pool.Exec(r.ctx, `
		update pull_request_heads set pull_request_id = $3, pull_repository_id = $4,
			head_repo = $1, head_repo_id = $5, head_sha = $6, head_ref = $7
		where repo = $1 and number = $2`, forkRepo, number, pullID, writerBaseID, writerForkID, p.sha(), p.headRef); err != nil {
		t.Fatal(err)
	}
	deleteForkMoveDebt(t, r.ctx, r.pool, 1)

	client, sent := recordedClient(t, r.fake)
	reconcile := NewReconcile(r.pool, client, events.NewBroker(), NewAttributor())
	if moved, _, err := reconcile.moveParentPullRequests(r.ctx); err != nil {
		t.Fatal(err)
	} else if moved != 0 || len(sent()) != 0 {
		t.Fatalf("the historical pass moved %d rows and sent %q, want no move and no GitHub request", moved, sent())
	}
	if got, want := owedAgainMoves(t, r.ctx, r.pool), []string{fmt.Sprintf("%s#%d", forkRepo, number)}; !slices.Equal(got, want) {
		t.Fatalf("the moves owed again are %v, want %v", got, want)
	}

	r.seed(p, writerSeed{headRepo: forkRepo, headRepoID: writerForkID, pullRepoID: writerBaseID})
	if _, err := r.pool.Exec(r.ctx, `update pull_request_heads set pull_request_id = $3 where repo = $1 and number = $2`,
		parentRepo, number, pullID); err != nil {
		t.Fatal(err)
	}
	if moved, _, err := reconcile.moveParentPullRequests(r.ctx); moved != 1 || err != nil {
		t.Fatalf("the pass with verified evidence moved %d rows, error %v, want one move", moved, err)
	}
	if got := sent(); len(got) != 0 {
		t.Errorf("the pass with verified evidence sent %q, want no GitHub request", got)
	}
	if r.row(forkRepo, number).found {
		t.Error("the fork-keyed duplicate is still stored")
	}
	if row := r.row(parentRepo, number); !row.found || row.headRepoID != writerForkID || row.issue != r.issue {
		t.Errorf("the surviving parent row is %+v, want the verified fork ID %d and credit to %s", row, writerForkID, r.issue)
	}
}

func storeMatchingParentMoveHead(t *testing.T, ctx context.Context, pool *store.Pool, number int, at time.Time) {
	t.Helper()
	pullID, parentID, forkID := testPullRequestID(parentRepo, number), testRepositoryID(parentRepo), testRepositoryID(forkRepo)
	if err := UpsertPullRequestHead(ctx, pool, nil, PullRequestHead{
		Repo: parentRepo, Number: number, HeadSHA: fmt.Sprintf("%040x", number), HeadRef: "legion/work",
		BaseRef: "main", State: "open", AttributionSource: string(sourceNone), AttributionComplete: true,
		Title: "the work", URL: parentURL(number), EventAt: &at, CheckedAt: &at, HeadRepo: forkRepo,
		HeadRepoID: forkID, HeldRepositoryID: forkID, PullRepositoryID: parentID, PullRequestID: pullID,
	}); err != nil {
		t.Fatalf("store the observed parent head %s#%d: %v", parentRepo, number, err)
	}
	if _, err := pool.Exec(ctx, `
		update pull_request_heads set pull_request_id = $3, pull_repository_id = $4, head_repo = $1, head_repo_id = $5
		where repo = $1 and number = $2`, forkRepo, number, pullID, parentID, forkID); err != nil {
		t.Fatalf("store the verified identity of %s#%d: %v", forkRepo, number, err)
	}
}

func TestHistoricalInstalledParentMovesWaitForOneBuildAndUseStoredEvidence(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	issue := seedHeadIssue(t, ctx, pool, 3)
	now := time.Now().UTC().Truncate(time.Microsecond)
	const moved, refused = 61, 62
	for _, number := range []int{moved, refused} {
		storeForkKeyedRow(t, ctx, pool, number, parentURL(number), "open", issue, now.Add(-10*time.Minute))
	}
	storeMatchingParentMoveHead(t, ctx, pool, moved, now)
	deleteForkMoveDebt(t, ctx, pool, 2)
	before := rowVersions(t, ctx, pool)

	const thisBuild, olderBuild = "1111111111111111111111111111111111111111", "2222222222222222222222222222222222222222"
	registerLiveProcess(t, ctx, pool, thisBuild)
	olderLeaves := registerLiveProcess(t, ctx, pool, olderBuild)
	fake := newFakeGitHub(t)
	client, sent := recordedClient(t, fake)
	first := NewReconcile(pool, client, events.NewBroker(), NewAttributor()).ServesBuild(thisBuild)

	if err := first.ReadParentPullRequests(ctx, now); err != nil {
		t.Fatalf("the pass while both builds live: %v", err)
	}
	if got := sent(); len(got) != 0 {
		t.Errorf("the mixed fleet asked GitHub %q, want no requests", got)
	}
	if after := rowVersions(t, ctx, pool); !maps.Equal(after, before) {
		t.Errorf("the mixed fleet changed stored rows from %v to %v", before, after)
	}
	if got := owedMoves(t, ctx, pool); len(got) != 0 {
		t.Errorf("the mixed fleet added %v to the original move queue, want it empty", got)
	}
	if got := owedAgainMoves(t, ctx, pool); len(got) != 0 {
		t.Errorf("the mixed fleet owed the moves of %v again, want none until one build serves", got)
	}

	olderLeaves()
	if err := first.ReadParentPullRequests(ctx, now.Add(5*time.Minute)); err != nil {
		t.Fatalf("the first pass with one build: %v", err)
	}
	if got := sent(); len(got) != 0 {
		t.Errorf("the first uniform pass sent %q, want no GitHub requests", got)
	}
	if _, held := readParentRow(t, ctx, pool, forkRepo, moved); held {
		t.Errorf("%s#%d is still keyed under the fork", forkRepo, moved)
	}
	if row, held := readParentRow(t, ctx, pool, parentRepo, moved); !held || row.readVia != nil || creditedTo(row.issueKey) != issue {
		t.Errorf("%s#%d = %+v (held %v), want it keyed under its installed parent and still credited to %s",
			parentRepo, moved, row, held, issue)
	}
	var target string
	if err := pool.QueryRow(ctx, `select coalesce(pull_request_heads_moves_to(repo, number, url, read_via), '')
		from pull_request_heads where repo = $1 and number = $2`, forkRepo, refused).Scan(&target); err != nil || target != parentRepo {
		t.Fatalf("control: the refused row %s#%d still matches the move to %q (%v), want %q", forkRepo, refused, target, err, parentRepo)
	}
	if _, held := readParentRow(t, ctx, pool, parentRepo, refused); held {
		t.Errorf("the refused row also appears under %s#%d", parentRepo, refused)
	}
	if got := owedMoves(t, ctx, pool); len(got) != 0 {
		t.Fatalf("after the uniform pass the moves of %v are still owed, want none", got)
	}
	if got, want := owedAgainMoves(t, ctx, pool), []string{fmt.Sprintf("%s#%d", forkRepo, refused)}; !slices.Equal(got, want) {
		t.Errorf("after the uniform pass the moves owed again are %v, want the unverified %v alone", got, want)
	}

	client, sent = recordedClient(t, fake)
	second := NewReconcile(pool, client, events.NewBroker(), NewAttributor()).ServesBuild(thisBuild)
	if err := second.ReadParentPullRequests(ctx, now.Add(10*time.Minute)); err != nil {
		t.Fatalf("the second process's uniform pass: %v", err)
	}
	if got := sent(); len(got) != 0 {
		t.Errorf("the second process asked GitHub %q, want no requests after the first process checked both rows", got)
	}
	if got := owedMoves(t, ctx, pool); len(got) != 0 {
		t.Errorf("the second process owes the moves of %v, want none", got)
	}
}

// A move of an installed parent's row into the parent's own row (the survivor) reads the pull
// request through no fork: the survivor's read_via stays null, as its route does. So the move keeps
// the survivor's task base retry time, which a move that gives the survivor a read_via clears (main's
// move into a survivor). A cleared time would make the survivor due for a task base read of GitHub
// that main, which kept the fork's row beside the parent's, did not make.
func TestAnInstalledParentMoveKeepsTheSurvivorsTaskBaseRetry(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	issue := seedHeadIssue(t, ctx, pool, 3)
	now := time.Now().UTC().Truncate(time.Microsecond)
	const moved = 63
	storeForkKeyedRow(t, ctx, pool, moved, parentURL(moved), "open", issue, now.Add(-10*time.Minute))
	storeMatchingParentMoveHead(t, ctx, pool, moved, now)
	deleteForkMoveDebt(t, ctx, pool, 1)
	if tag, err := pool.Exec(ctx, `update pull_request_heads set task_base_refresh_after = 'infinity'
		where repo = $1 and number = $2 and read_via is null`, parentRepo, moved); err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("hold the task base read of %s#%d: %d rows, %v", parentRepo, moved, tag.RowsAffected(), err)
	}
	const thisBuild = "1111111111111111111111111111111111111111"
	registerLiveProcess(t, ctx, pool, thisBuild)
	client, sent := recordedClient(t, newFakeGitHub(t))
	if err := NewReconcile(pool, client, events.NewBroker(), NewAttributor()).ServesBuild(thisBuild).ReadParentPullRequests(ctx, now.Add(5*time.Minute)); err != nil {
		t.Fatalf("the uniform pass: %v", err)
	}
	if got := sent(); len(got) != 0 {
		t.Errorf("the uniform pass sent %q, want no GitHub requests", got)
	}
	if _, held := readParentRow(t, ctx, pool, forkRepo, moved); held {
		t.Fatalf("fixture premise: %s#%d is still keyed under the fork", forkRepo, moved)
	}
	var readVia *string
	var retry string
	if err := pool.QueryRow(ctx, `select read_via, coalesce(task_base_refresh_after::text, 'null')
		from pull_request_heads where repo = $1 and number = $2`, parentRepo, moved).Scan(&readVia, &retry); err != nil {
		t.Fatalf("read the survivor %s#%d: %v", parentRepo, moved, err)
	}
	if readVia != nil || retry != "infinity" {
		t.Errorf("the survivor %s#%d has read_via %v and task base retry %s, want no read_via and infinity", parentRepo, moved, readVia, retry)
	}
}

func TestAnInstalledParentMoveTransfersOnlyPendingUnreadMarks(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		pending bool
	}{
		{name: "answered fork mark"},
		{name: "pending fork mark", pending: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			issue := seedHeadIssue(t, ctx, pool, 3)
			const number = 66
			checkedAt := time.Now().UTC().Truncate(time.Microsecond)
			storeForkKeyedRow(t, ctx, pool, number, parentURL(number), "open", issue, checkedAt.Add(-time.Minute))
			storeMatchingParentMoveHead(t, ctx, pool, number, checkedAt)

			var parentMark, forkMark int64
			if err := pool.QueryRow(ctx, `select unread_marks from pull_request_heads where repo = $1 and number = $2`,
				parentRepo, number).Scan(&parentMark); err != nil {
				t.Fatal(err)
			}
			attributor := NewAttributor()
			if marked, err := attributor.LeaveClosedHeadsUnread(ctx, pool, forkRepo, "legion/work", strings.Repeat("0", 40), ""); err != nil || marked != 1 {
				t.Fatalf("a push marked %d fork rows, error %v, want one", marked, err)
			}
			if err := pool.QueryRow(ctx, `select unread_marks from pull_request_heads where repo = $1 and number = $2`,
				forkRepo, number).Scan(&forkMark); err != nil || forkMark <= parentMark {
				t.Fatalf("fork mark %d, error %v, want higher than parent mark %d", forkMark, err, parentMark)
			}
			forkReadAt := checkedAt.Add(time.Minute)
			if !tc.pending {
				if err := MarkPullRequestHeadChecked(ctx, pool, forkRepo, number, forkMark, forkReadAt); err != nil {
					t.Fatal(err)
				}
			}
			source, held := readParentRow(t, ctx, pool, forkRepo, number)
			if !held || (source.checkedAt == nil) != tc.pending ||
				source.checkedAt != nil && !source.checkedAt.Equal(forkReadAt) {
				t.Fatalf("fork before the move = %+v (held %t), want pending = %t", source, held, tc.pending)
			}

			client, sent := recordedClient(t, newFakeGitHub(t))
			reconcile := NewReconcile(pool, client, events.NewBroker(), attributor)
			if moved, _, err := reconcile.moveParentPullRequests(ctx); err != nil || moved != 1 {
				t.Fatalf("installed parent move answered %d, %v, want one move", moved, err)
			}
			if got := sent(); !slices.Equal(got, []string{"GET /repos/" + parentRepo + "/installation"}) {
				t.Errorf("the move sent %q, want only the parent installation lookup", got)
			}
			if _, held := readParentRow(t, ctx, pool, forkRepo, number); held {
				t.Fatal("the fork row survived the move")
			}
			row, held := readParentRow(t, ctx, pool, parentRepo, number)
			if !held || row.readVia != nil || creditedTo(row.issueKey) != issue || row.headRepoText() != forkRepo {
				t.Fatalf("parent after the move = %+v (held %t), want the installed parent row with fork identity and credit to %s", row, held, issue)
			}
			var mark int64
			if err := pool.QueryRow(ctx, `select unread_marks from pull_request_heads where repo = $1 and number = $2`,
				parentRepo, number).Scan(&mark); err != nil {
				t.Fatal(err)
			}
			if tc.pending {
				if row.checkedAt != nil || mark != forkMark {
					t.Errorf("parent has checked_at %v and mark %d, want pending with fork mark %d", row.checkedAt, mark, forkMark)
				}
			} else if row.checkedAt == nil || !row.checkedAt.Equal(checkedAt) || mark != parentMark {
				t.Errorf("parent has checked_at %v and mark %d, want the survivor's original stamp %s and mark %d",
					row.checkedAt, mark, checkedAt, parentMark)
			}
		})
	}
}

// TestAMoveKeepsTheForksCIRepairOnlyWhereMainKeptTheForksRow: the fork's row and the parent's row of
// one pull request stand at the same head with the same GitHub id, and the fork's row has a whole
// read standing. Main moved no row of an installed parent: it kept the fork's row, and that row's
// whole read, beside the parent's, so the survivor's CI repair names the fork and the fork's whole
// read is asked on the survivor (the control). Main's CI reconcile read the kept row only while it
// was open and not given up at its head, so where the fork's row is closed, or given up, the
// survivor keeps no CI repair of the fork and asks no read of it. Main's move of a row of a parent
// that is not installed dropped the fork's row with its whole read and read the survivor through
// the fork (read_via); once read_via cleared, main read only the parent. So that survivor keeps no
// CI repair of the fork, which would keep the fork in its repair scope after read_via clears, and
// asks no read of the fork.
//
// Mutants: the CI repair and the fork's whole read kept on every move (no fromStored); kept for a
// closed or given-up fork row (no sourceReadable).
func TestAMoveKeepsTheForksCIRepairOnlyWhereMainKeptTheForksRow(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name          string
		installed     bool
		state         string
		givenUp, kept bool
	}{
		{name: "control, an installed parent", installed: true, state: "open", kept: true},
		{name: "an installed parent, the fork's row closed", installed: true, state: "closed"},
		{name: "an installed parent, the fork's row given up at its head", installed: true, state: "open", givenUp: true},
		{name: "a parent that is not installed", state: "open"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			issue := seedHeadIssue(t, ctx, pool, 4)
			const number = 67
			sha := fmt.Sprintf("%040x", number)
			checkedAt := time.Now().UTC().Truncate(time.Microsecond)
			storeForkKeyedRow(t, ctx, pool, number, parentURL(number), tc.state, issue, checkedAt.Add(-time.Minute))
			storeMatchingParentMoveHead(t, ctx, pool, number, checkedAt)
			if _, err := pool.Exec(ctx, `update pull_request_heads set ci_read_whole_sha = head_sha,
				ci_gave_up_sha = case when $3 then head_sha end where repo = $1 and number = $2`,
				forkRepo, number, tc.givenUp); err != nil {
				t.Fatalf("ask the whole read of %s#%d: %v", forkRepo, number, err)
			}
			fake := newFakeGitHub(t)
			reads := &parentReads{}
			key := fmt.Sprintf("%s#%d", parentRepo, number)
			if !tc.installed {
				fake.answerInstallation(parentRepo, http.StatusNotFound)
				serveForkOf(t, fake, forkRepo, parentRepo)
				servePulls(t, fake, reads, map[string]map[string]any{key: parentPullJSON(number, "the work", "legion/work", sha, "open")})
			}
			client, _ := recordedClient(t, fake)
			reconcile := NewReconcile(pool, client, events.NewBroker(), NewAttributor())
			if moved, _, err := reconcile.moveParentPullRequests(ctx); err != nil || moved != 1 {
				t.Fatalf("the move answered %d, %v, want one move", moved, err)
			}
			if _, held := readParentRow(t, ctx, pool, forkRepo, number); held {
				t.Fatal("the fork row survived the move")
			}
			if got, want := len(reads.of(key)), map[bool]int{true: 0, false: 1}[tc.installed]; got != want {
				t.Fatalf("read %s %d times, want %d", key, got, want)
			}
			var readVia *string
			var repair bool
			var repairText string
			var forkAsked bool
			if err := pool.QueryRow(ctx, `
				select read_via, coalesce(ci_fork_repair->>'repo' = lower($3) and ci_fork_repair->>'sha' = head_sha
					and ci_fork_repair->>'pull_id' = pull_request_id::text, false), coalesce(ci_fork_repair::text, ''),
					coalesce(ci_read_whole_scoped->lower($3)->>'sha' = head_sha, false)
				from pull_request_heads where repo = $1 and number = $2`,
				parentRepo, number, forkRepo).Scan(&readVia, &repair, &repairText, &forkAsked); err != nil {
				t.Fatalf("read the survivor %s: %v", key, err)
			}
			if tc.installed {
				if readVia != nil || repair != tc.kept || forkAsked != tc.kept {
					t.Fatalf("the survivor of an installed parent's move has read_via %v, a CI repair of the fork %t (%s), "+
						"the fork's whole read asked %t; want no read_via, and the repair and the read %t, as main kept the fork's row "+
						"and read it only while it was open and not given up", readVia, repair, repairText, forkAsked, tc.kept)
				}
				return
			}
			if readVia == nil || !strings.EqualFold(*readVia, forkRepo) {
				t.Fatalf("the survivor's read_via = %v, want %s, as main's move set it", readVia, forkRepo)
			}
			if repairText != "" || forkAsked {
				t.Errorf("the survivor holds the CI repair %q and the fork's whole read asked %t, where main dropped the fork's row "+
					"and its whole read and read the fork only through read_via", repairText, forkAsked)
			}
		})
	}
}

func TestHistoricalInstalledParentMovesLeaveUnverifiedRowsOwedWithoutCalls(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	now := time.Now().UTC()
	const first, rows = 101, 61
	fake := newFakeGitHub(t)
	for number := first; number < first+rows; number++ {
		repo := parentRepo
		if number != first {
			repo = fmt.Sprintf("upstream/widgets-%d", number)
		}
		fake.installationRepos = append(fake.installationRepos, repo)
		url := fmt.Sprintf("https://github.com/%s/pull/%d", repo, number)
		storeForkKeyedRow(t, ctx, pool, number, url, "open", "", now.Add(-10*time.Minute))
	}
	storeMatchingParentMoveHead(t, ctx, pool, first, now)
	deleteForkMoveDebt(t, ctx, pool, rows)
	client, sent := recordedClient(t, fake)

	reconcile := NewReconcile(pool, client, events.NewBroker(), NewAttributor())
	if err := reconcile.ReadParentPullRequests(ctx, now); err != nil {
		t.Fatalf("the pass with %d historical targets: %v", rows, err)
	}
	if requests := sent(); len(requests) != 0 {
		t.Errorf("the historical moves sent %q, want no GitHub requests", requests)
	}
	if row, held := readParentRow(t, ctx, pool, parentRepo, first); !held || row.readVia != nil {
		t.Errorf("control: %s#%d = %+v (held %v), want it moved under its installed parent", parentRepo, first, row, held)
	}
	var remaining int
	if err := pool.QueryRow(ctx, `select count(*) from pull_request_moves_owed`).Scan(&remaining); err != nil {
		t.Fatalf("count the moves still owed: %v", err)
	}
	if remaining != rows-1 {
		t.Errorf("after one pass %d of %d historical moves are owed, want only the verified move settled", remaining, rows)
	}
}

// The older build settles the row as main does for an installed parent, before or after the
// new build's first uniform pass. A later pass of the new build must still move it.
func TestReviewAMoveTheOlderBuildSettledAfterTheSeedStillMoves(t *testing.T) {
	t.Parallel()
	for _, afterFirstPass := range []bool{false, true} {
		name := "control: the older build settled it before the first uniform pass"
		if afterFirstPass {
			name = "the older build settled it after the first uniform pass"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newWriterRig(t, true)
			reconcile := NewReconcile(r.pool, r.client, events.NewBroker(), NewAttributor())
			pass := func() {
				if _, _, err := reconcile.moveParentPullRequests(r.ctx); err != nil {
					t.Fatal(err)
				}
			}
			if afterFirstPass {
				pass()
			}
			p := r.serve(writerPull{repo: parentRepo, number: 545, headRepo: forkRepo, headID: writerForkID, headRef: "legion/work", title: "the work"})
			storeForkKeyedRow(t, r.ctx, r.pool, p.number, parentURL(p.number), "open", r.issue, time.Now().Add(-time.Hour))
			if tag, err := r.pool.Exec(r.ctx, `delete from pull_request_moves_owed where repo = $1 and number = $2`, forkRepo, p.number); err != nil || tag.RowsAffected() != 1 {
				t.Fatalf("control: the older build settled %d owed rows (%v), want 1", tag.RowsAffected(), err)
			}
			storeMatchingParentMoveHead(t, r.ctx, r.pool, p.number, time.Now())
			for range 3 {
				pass()
			}
			if r.row(forkRepo, p.number).found || !r.row(parentRepo, p.number).found {
				t.Errorf("after three passes the row is under the fork %v and under the parent %v, want the parent alone",
					r.row(forkRepo, p.number).found, r.row(parentRepo, p.number).found)
			}
		})
	}
}

// The pass owes the moves again under a lock of pull_request_moves_owed (oweMovesAgainIn), so a
// delete of an owed move by the build before, made while the pass's transaction is open, waits for
// that transaction to commit. Its trigger then sees the receipt and takes it away, and the next pass
// owes the deleted move again. Without the lock the delete commits at once, its trigger misses the
// receipt the pass has not committed yet, and the receipt then stands over a move no debt holds.
// Two connections: the pass's transaction, and the build before's delete. The controls are the
// first move owed again in the transaction, and the delete that ends without an error.
// Mutant: oweMovesAgainIn without the lock (c7044591 ran the query alone), whose receipt stands.
func TestADeleteByTheBuildBeforeWhileThePassOwesMovesAgainTakesItsReceiptAway(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	const settled, deletedDuring = 63, 64
	readAt := time.Now().Add(-10 * time.Minute)
	storeForkKeyedRow(t, ctx, pool, settled, parentURL(settled), "open", "", readAt)
	storeForkKeyedRow(t, ctx, pool, deletedDuring, parentURL(deletedDuring), "open", "", readAt)
	key := func(number int) string { return fmt.Sprintf("%s#%d", forkRepo, number) }
	deleter, err := pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire the build before's connection: %v", err)
	}
	defer deleter.Release()
	var deleterPID uint32
	if err := deleter.QueryRow(ctx, `select pg_backend_pid()`).Scan(&deleterPID); err != nil {
		t.Fatalf("read the build before's backend: %v", err)
	}
	olderBuildDeletes := func(number int) error {
		tag, err := deleter.Exec(ctx, `delete from pull_request_moves_owed where repo = $1 and number = $2`, forkRepo, number)
		if err == nil && tag.RowsAffected() != 1 {
			err = fmt.Errorf("deleted %d debts of %s, want 1", tag.RowsAffected(), key(number))
		}
		return err
	}
	if err := olderBuildDeletes(settled); err != nil {
		t.Fatalf("control: the build before settles %s: %v", key(settled), err)
	}
	const thisBuild = "2222222222222222222222222222222222222222"

	tx, err := pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		t.Fatalf("open the pass's transaction: %v", err)
	}
	deleted := make(chan error, 1)
	started, ended := false, false
	defer func() {
		_ = tx.Rollback(context.WithoutCancel(ctx))
		if started && !ended {
			<-deleted
		}
	}()
	owed, err := oweMovesAgainIn(ctx, tx, thisBuild)
	if err != nil || owed != 1 {
		t.Fatalf("control: the pass owed %d moves again in its transaction (%v), want 1, %s", owed, err, key(settled))
	}

	started = true
	go func() { deleted <- olderBuildDeletes(deletedDuring) }()
	var deleteErr error
	testwait.Eventually(t, "the build before's delete to wait for the pass's lock, or to end", func() bool {
		select {
		case deleteErr = <-deleted:
			ended = true
			return true
		default:
		}
		var waits bool
		err := pool.QueryRow(ctx, `select exists (select from pg_locks where pid = $1 and not granted)`, deleterPID).Scan(&waits)
		return err != nil || waits
	})
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the pass's transaction: %v", err)
	}
	if !ended {
		deleteErr, ended = <-deleted, true
	}
	if deleteErr != nil {
		t.Fatalf("control: the build before's delete of %s: %v", key(deletedDuring), deleteErr)
	}
	if got := movesOwedAgainReceipts(t, ctx, pool); len(got) != 0 {
		t.Errorf("the receipts of %s name %v after the build before deleted %s during the pass, want none: no pass owes that move again",
			movesOwedAgainPass, got, key(deletedDuring))
	}
	if got := owedMoves(t, ctx, pool); len(got) != 0 {
		t.Errorf("control: the live owed moves are %v, want none", got)
	}

	reconcile := NewReconcile(pool, newFakeGitHub(t).newTestClient(), events.NewBroker(), NewAttributor()).ServesBuild(thisBuild)
	if err := reconcile.oweMovesAgain(ctx); err != nil {
		t.Fatalf("owe the moves again at the next pass: %v", err)
	}
	if got, want := owedAgainMoves(t, ctx, pool), []string{key(settled), key(deletedDuring)}; !slices.Equal(got, want) {
		t.Errorf("the next pass left the moves %v owed again, want %v", got, want)
	}
	if got := movesOwedAgainReceipts(t, ctx, pool); !slices.Equal(got, []string{thisBuild}) {
		t.Errorf("the next pass left the receipts %v of %s, want %v", got, movesOwedAgainPass, []string{thisBuild})
	}
}
