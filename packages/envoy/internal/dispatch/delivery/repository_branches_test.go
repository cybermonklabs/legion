package delivery

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestRepositoryBranchRefreshWaitsForTheHeadFinalization(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	broker := events.NewBroker()
	issue := seedHeadIssue(t, ctx, pool, 90)
	head := attributedHeadRow(190, &issue, sourceBranch)
	head.Repo = "Acme/Widgets"
	head.State, head.MergeCommitSHA = "merged", finalizedMerge
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer rollbackOnItsOwnContext(ctx, tx)
	if _, err := upsertPullRequestHeadInTx(ctx, tx, broker, head); err != nil {
		t.Fatal(err)
	}
	pid := int(tx.Conn().PgConn().PID())
	observed := time.Now()
	done := make(chan error, 1)
	go func() {
		done <- recordRepositoryBranch(ctx, pool, broker, "acme/widgets", "main", observed)
	}()
	testwait.Until(t, "the branch refresh to wait for the head writer's repository lock", func() (bool, bool) {
		select {
		case err := <-done:
			t.Fatalf("the branch refresh finished before the head writer committed: %v", err)
		default:
		}
		var blocked bool
		if err := pool.QueryRow(ctx, `select exists (
			select 1 from pg_locks l where l.locktype = 'advisory' and not l.granted
				and $1::integer = any(pg_blocking_pids(l.pid)))`, pid).Scan(&blocked); err != nil {
			t.Fatal(err)
		}
		return blocked, blocked
	})
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "the branch refresh that waited for the head transaction", done); err != nil {
		t.Fatal(err)
	}
	if err := recordRepositoryBranch(ctx, pool, broker, head.Repo, "old-default", observed.Add(-time.Minute)); err != nil {
		t.Fatal(err)
	}
	var branch string
	if err := pool.QueryRow(ctx, `select default_branch from repository_default_branches where repo = 'acme/widgets'`).Scan(&branch); err != nil {
		t.Fatal(err)
	}
	if branch != "main" {
		t.Fatalf("the older observation left branch %q, want main", branch)
	}
	found := finalizedPayloads(t, ctx, pool, issue)
	if len(found) != 2 || found[0].Protected || !found[1].Protected || found[1].Repository != head.Repo {
		t.Fatalf("the concurrent writes left %+v, want an unprotected event and one correction for %s", found, head.Repo)
	}
	t.Logf("the refresh waited behind the mixed-case head and appended one protected correction")
}

func TestRepositoryBranchRefreshCorrectsTwoLegacySpellingsOnce(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	broker := events.NewBroker()
	issue := seedHeadIssue(t, ctx, pool, 91)
	head := attributedHeadRow(191, &issue, sourceBranch)
	head.State, head.MergeCommitSHA = "merged", finalizedMerge
	if err := UpsertPullRequestHead(ctx, pool, broker, head); err != nil {
		t.Fatal(err)
	}
	if found := finalizedPayloads(t, ctx, pool, issue); len(found) != 1 || found[0].Protected {
		t.Fatalf("the initial merge left %+v, want one unprotected event", found)
	}
	tag, err := pool.Exec(ctx, `insert into pull_request_heads
		(repo, number, head_sha, head_ref, base_ref, state, merge_commit_sha, issue_key, attribution_complete, attribution_source)
		select 'Acme/Widgets', number, head_sha, head_ref, base_ref, state, merge_commit_sha, issue_key, attribution_complete, attribution_source
		from pull_request_heads where repo = $1 and number = $2`, head.Repo, head.Number)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("add the second spelling of the attributed head: %v, %v", tag, err)
	}
	if err := recordRepositoryBranch(ctx, pool, broker, head.Repo, "main", time.Now()); err != nil {
		t.Fatal(err)
	}
	if found := finalizedPayloads(t, ctx, pool, issue); len(found) != 2 || found[0].Protected || !found[1].Protected {
		t.Fatalf("the refresh left %+v, want one correction for the pull request stored twice", found)
	}
}

func TestRepositoryBranchRefreshSkipsFreshReadsAndRetriesStaleOnes(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	const repo = "acme/widgets"
	seedProjectRepository(t, ctx, pool, "BRANCH", "Branch metadata", repo)
	fake := newFakeGitHub(t)
	var reads atomic.Int32
	fake.handle("GET /repos/"+repo, func(w http.ResponseWriter, _ *http.Request) {
		reads.Add(1)
		fmt.Fprintf(w, `{"full_name":%q,"default_branch":"main"}`, repo)
	})
	client, broker := fake.newTestClient(), events.NewBroker()
	pass := func(want int32) {
		t.Helper()
		if err := RefreshRepositoryBranches(ctx, pool, broker, client); err != nil {
			t.Fatal(err)
		}
		if got := reads.Load(); got != want {
			t.Errorf("repository metadata reads = %d, want %d", got, want)
		}
	}
	pass(1)
	if _, err := pool.Exec(ctx, `update repository_default_branches set read_at = now() - interval '59 minutes' where repo = $1`, repo); err != nil {
		t.Fatal(err)
	}
	pass(1)
	if _, err := pool.Exec(ctx, `update repository_default_branches set read_at = now() - interval '61 minutes' where repo = $1`, repo); err != nil {
		t.Fatal(err)
	}
	pass(2)
}

func TestRepositoryBranchRefreshBacksOffARefusedRepository(t *testing.T) {
	t.Parallel()
	for _, status := range []int{http.StatusForbidden, http.StatusNotFound} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			const repo = "acme/widgets"
			seedProjectRepository(t, ctx, pool, "BRANCH", "Branch metadata", repo)
			fake := newFakeGitHub(t)
			var reads atomic.Int32
			var recovered atomic.Bool
			fake.handle("GET /repos/"+repo, func(w http.ResponseWriter, _ *http.Request) {
				reads.Add(1)
				if recovered.Load() {
					fmt.Fprintf(w, `{"full_name":%q,"default_branch":"main"}`, repo)
					return
				}
				w.WriteHeader(status)
				fmt.Fprintf(w, `{"message":%q}`, http.StatusText(status))
			})
			client, broker := fake.newTestClient(), events.NewBroker()
			for range 2 {
				if err := RefreshRepositoryBranches(ctx, pool, broker, client); err != nil {
					t.Fatal(err)
				}
			}
			if got := reads.Load(); got != 1 {
				t.Errorf("repository metadata reads after HTTP %d = %d, want 1", status, got)
			}
			var recorded bool
			if err := pool.QueryRow(ctx, `select exists (select from repository_default_branches where repo = $1)`, repo).Scan(&recorded); err != nil {
				t.Fatal(err)
			}
			if recorded {
				t.Errorf("GitHub HTTP %d left a default branch record for %s", status, repo)
			}
			recovered.Store(true)
			if _, err := pool.Exec(ctx, `update repository_default_branch_read_retries
				set retry_at = now() - interval '1 minute' where repo = $1`, repo); err != nil {
				t.Fatal(err)
			}
			if err := RefreshRepositoryBranches(ctx, pool, broker, client); err != nil {
				t.Fatal(err)
			}
			var branch string
			if err := pool.QueryRow(ctx, `select default_branch from repository_default_branches where repo = $1`, repo).Scan(&branch); err != nil || branch != "main" || reads.Load() != 2 {
				t.Fatalf("after retry expiry: branch=%q, reads=%d, err=%v, want main after exactly two reads", branch, reads.Load(), err)
			}
		})
	}
}

func refuseCommitsThatWrite(ctx context.Context, written string, refuse func() error) context.Context {
	return store.WithBeforeCommit(ctx, func(ctx context.Context, tx pgx.Tx) error {
		var writes bool
		if err := tx.QueryRow(ctx, `select exists (`+written+`)`).Scan(&writes); err != nil || !writes {
			return err
		}
		return refuse()
	})
}

func TestARepositoryWhoseWriteFailsLeavesTheNextPassToTheOthers(t *testing.T) {
	t.Parallel()
	const failing, following = "acme/a-failing", "acme/b-following"
	for what, written := range map[string]string{
		"its branch":    `select from repository_default_branches where repo = '` + failing + `' and xmin = pg_current_xact_id()::xid`,
		"its GitHub id": `select from project_repository_ids where repo = '` + failing + `'`,
	} {
		t.Run(what, func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			seedProjectRepository(t, ctx, pool, "FAIL", "A repository whose write fails", failing)
			seedProjectRepository(t, ctx, pool, "NEXT", "The repository after it", following)
			fake := newFakeGitHub(t)
			reads := map[string]*atomic.Int32{failing: {}, following: {}}
			for repo, count := range reads {
				fake.handle("GET /repos/"+repo, func(w http.ResponseWriter, _ *http.Request) {
					count.Add(1)
					fmt.Fprintf(w, `{"full_name":%q,"default_branch":"main","id":%d}`, repo, testRepositoryID(repo))
				})
			}
			refusal := errors.New("refuse the failing repository's write")
			refused := refuseCommitsThatWrite(ctx, written, func() error { return refusal })
			client, broker := fake.newTestClient(), events.NewBroker()
			if err := RefreshRepositoryBranches(refused, pool, broker, client); !errors.Is(err, refusal) {
				t.Fatalf("the pass answered %v, want the refused write", err)
			}
			if err := RefreshRepositoryBranches(refused, pool, broker, client); err != nil {
				t.Fatalf("the next pass answered %v, want none: the failed repository waits for its retry", err)
			}
			if first, second := reads[failing].Load(), reads[following].Load(); first != 1 || second != 1 {
				t.Errorf("two passes read %s %d times and %s %d times, want each once", failing, first, following, second)
			}
			if _, err := pool.Exec(ctx, `update repository_default_branch_read_retries set retry_at = now() - interval '1 minute'`); err != nil {
				t.Fatal(err)
			}
			if err := RefreshRepositoryBranches(ctx, pool, broker, client); err != nil {
				t.Fatal(err)
			}
			var branches, ids, waiting int
			if err := pool.QueryRow(ctx, `select (select count(*) from repository_default_branches where default_branch = 'main'),
				(select count(*) from project_repository_ids where repository_id is not null),
				(select count(*) from repository_default_branch_read_retries)`).Scan(&branches, &ids, &waiting); err != nil {
				t.Fatal(err)
			}
			if branches != 2 || ids != 2 || waiting != 0 {
				t.Errorf("after the retry %d repositories hold their branch, %d their id and %d wait, want 2, 2 and 0", branches, ids, waiting)
			}
		})
	}
}

func TestFailingRepositoriesLeaveATurnToTheRepositoriesAfterThem(t *testing.T) {
	t.Parallel()
	const good = "acme/z-good"
	for name, tc := range map[string]struct {
		perPass          int
		endsInsideAWrite bool
	}{
		"a pass has time for two":                   {perPass: 2},
		"each failing write uses up its whole pass": {perPass: 1, endsInsideAWrite: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			fake := newFakeGitHub(t)
			var read []string
			var endPass context.CancelFunc
			repositories := []string{"acme/a-failing-1", "acme/a-failing-2", "acme/a-failing-3", "acme/a-failing-4", "acme/a-failing-5", good}
			for i, repo := range repositories {
				seedProjectRepository(t, ctx, pool, fmt.Sprintf("REPO%c", 'A'+i), "A repository", repo)
				fake.handle("GET /repos/"+repo, func(w http.ResponseWriter, _ *http.Request) {
					if len(read) == tc.perPass {
						endPass()
						return
					}
					read = append(read, repo)
					fmt.Fprintf(w, `{"full_name":%q,"default_branch":"main"}`, repo)
				})
			}
			refused := refuseCommitsThatWrite(ctx, `select from repository_default_branches where repo like 'acme/a-failing-%'`, func() error {
				if tc.endsInsideAWrite {
					endPass()
				}
				return errors.New("refuse a failing repository's branch")
			})
			client, broker := fake.newTestClient(), events.NewBroker()
			var passes [][]string
			for range repositories {
				var pass context.Context
				pass, endPass = context.WithCancel(refused)
				read = nil
				_ = refreshRepositoryBranchesIn(refused, pass, pool, broker, client, "")
				endPass()
				passes = append(passes, read)
				if slices.Contains(read, good) {
					var branch string
					if err := pool.QueryRow(ctx, `select default_branch from repository_default_branches where repo = $1`, good).Scan(&branch); err != nil || branch != "main" {
						t.Errorf("the good repository holds the branch %q, %v, want main", branch, err)
					}
					return
				}
				if _, err := pool.Exec(ctx, `update repository_default_branch_read_retries set retry_at = retry_at - $1::interval`, repositoryBranchRetryAfter+time.Minute); err != nil {
					t.Fatal(err)
				}
			}
			t.Errorf("no pass read %s, although each repository could fail once before it: %v", good, passes)
		})
	}
}

func TestAServerWithoutItsLeaseStoresNoWaitOfARepository(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	const lease, repo = "repository-branches-test", "acme/widgets"
	fence, err := duty.AdvanceGeneration(ctx, pool, lease)
	if err != nil {
		t.Fatal(err)
	}
	held, end := duty.WithFence(ctx, fence)
	defer end()
	first, second := time.Now().Add(time.Minute).Truncate(time.Microsecond), time.Now().Add(time.Hour)
	if err := delayRepositoryRead(held, pool, repo, first); err != nil {
		t.Fatal(err)
	}
	if _, err := duty.AdvanceGeneration(ctx, pool, lease); err != nil {
		t.Fatal(err)
	}
	if err := delayRepositoryRead(held, pool, repo, second); !errors.Is(err, duty.ErrFenced) {
		t.Errorf("a server that lost its lease stored a wait: %v, want fenced", err)
	}
	var until time.Time
	if err := pool.QueryRow(ctx, `select retry_at from repository_default_branch_read_retries where repo = $1`, repo).Scan(&until); err != nil || !until.Equal(first) {
		t.Errorf("the repository waits until %s, %v, want %s", until, err, first)
	}
}

func TestAMergeWindowDefaultBranchChangeCorrectsFinalization(t *testing.T) {
	t.Parallel()
	reconcile, _ := newWindowTestReconcile(t, &windowTestCI{present: true})
	ctx, pool := t.Context(), reconcile.pool
	issue := seedHeadIssue(t, ctx, pool, 192)
	broker := events.NewBroker()
	reconcile.WithHeads(reconcile.attributor, broker)
	const repo = "acme/widgets"
	if _, err := pool.Exec(ctx, `insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
		values ($1, 'trunk', 'base', '{}', now() - interval '2 minutes')`, repo); err != nil {
		t.Fatal(err)
	}
	if err := recordRepositoryBranch(ctx, pool, broker, repo, "trunk", time.Now().Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}
	head := attributedHeadRow(192, &issue, sourceBranch)
	head.State, head.MergeCommitSHA = "merged", finalizedMerge
	if err := UpsertPullRequestHead(ctx, pool, broker, head); err != nil {
		t.Fatal(err)
	}
	if found := finalizedPayloads(t, ctx, pool, issue); len(found) != 1 || found[0].Protected {
		t.Fatalf("before the window read the issue holds %+v, want one unprotected event", found)
	}
	if err := reconcile.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	var branch string
	if err := pool.QueryRow(ctx, `select default_branch from merge_window_repositories where repo = $1`, repo).Scan(&branch); err != nil || branch != "main" {
		t.Fatalf("the window recorded branch %q, error %v, want main", branch, err)
	}
	if found := finalizedPayloads(t, ctx, pool, issue); len(found) != 2 || found[0].Protected || !found[1].Protected {
		t.Fatalf("after the window read the issue holds %+v, want one unprotected event and one protected correction", found)
	}
}

func TestFinalizationPrefersANewerWindowDefaultBranch(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	issue := seedHeadIssue(t, ctx, pool, 193)
	broker := events.NewBroker()
	const repo = "acme/widgets"
	if err := recordRepositoryBranch(ctx, pool, broker, repo, "trunk", time.Now().Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}
	seedDefaultBranch(t, ctx, pool)
	head := attributedHeadRow(193, &issue, sourceBranch)
	head.State, head.MergeCommitSHA = "merged", finalizedMerge
	if err := UpsertPullRequestHead(ctx, pool, broker, head); err != nil {
		t.Fatal(err)
	}
	if found := finalizedPayloads(t, ctx, pool, issue); len(found) != 1 || !found[0].Protected {
		t.Fatalf("the newer window branch left %+v, want one protected event", found)
	}
	if err := recordRepositoryBranch(ctx, pool, broker, repo, "trunk", time.Now()); err != nil {
		t.Fatal(err)
	}
	if found := finalizedPayloads(t, ctx, pool, issue); len(found) != 2 || !found[0].Protected || found[1].Protected {
		t.Fatalf("refreshing the same stored branch left %+v, want the newer observation to add an unprotected correction", found)
	}
}

func TestAResultsBranchReadRetriesAfterItsCorrectionRollsBack(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	issue := seedHeadIssue(t, ctx, pool, 194)
	broker := events.NewBroker()
	head := attributedHeadRow(194, &issue, sourceBranch)
	head.State, head.MergeCommitSHA = "merged", finalizedMerge
	if err := UpsertPullRequestHead(ctx, pool, broker, head); err != nil {
		t.Fatal(err)
	}
	fake := newFakeGitHub(t)
	var reads atomic.Int32
	fake.handle("GET /repos/"+head.Repo, func(w http.ResponseWriter, _ *http.Request) {
		reads.Add(1)
		fmt.Fprintf(w, `{"full_name":%q,"default_branch":"main"}`, head.Repo)
	})
	client, branches := fake.newTestClient(), &Branches{}
	refused := store.WithBeforeCommit(ctx, func(context.Context, pgx.Tx) error {
		return errors.New("refuse the correction's commit")
	})
	now := time.Now()
	if branch, read := branches.DefaultBranchOf(refused, client, &BranchWrite{Pool: pool, Broker: broker}, head.Repo, now); branch != "main" || read != RepositoryReadable {
		t.Fatalf("GitHub answered %q, %v, want main and readable", branch, read)
	}
	var recorded bool
	if err := pool.QueryRow(ctx, `select exists (select from repository_default_branches where repo = $1)`, head.Repo).Scan(&recorded); err != nil || recorded {
		t.Fatalf("the failed correction left repository record=%t, err=%v", recorded, err)
	}
	if found := finalizedPayloads(t, ctx, pool, issue); len(found) != 1 || found[0].Protected {
		t.Fatalf("the failed correction left %+v, want the original unprotected event", found)
	}
	if branch, read := branches.DefaultBranchOf(ctx, client, &BranchWrite{Pool: pool, Broker: broker}, head.Repo, now); branch != "main" || read != RepositoryReadable || reads.Load() != 2 {
		t.Fatalf("the next writer read answered %q, %v after %d GitHub reads, want main from a second read", branch, read, reads.Load())
	}
	if found := finalizedPayloads(t, ctx, pool, issue); len(found) != 2 || found[0].Protected || !found[1].Protected {
		t.Fatalf("the retry left %+v, want one protected correction after the original event", found)
	}
}

func TestARequestsBranchReadCorrectsTheMergeOfAHiddenIssue(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	pool, ctx := database.Pool, t.Context()
	blocker, waiting := seedHeadIssue(t, ctx, pool, 195), seedHeadIssue(t, ctx, pool, 196)
	if _, err := pool.Exec(ctx, `insert into issue_links (issue_key, kind, target_key) values ($1, 'blocked_by', $2)`, waiting, blocker); err != nil {
		t.Fatal(err)
	}
	broker := events.NewBroker()
	head := attributedHeadRow(195, &blocker, sourceBranch)
	head.State, head.MergeCommitSHA = "merged", finalizedMerge
	if err := UpsertPullRequestHead(ctx, pool, broker, head); err != nil {
		t.Fatal(err)
	}
	fake := newFakeGitHub(t)
	fake.handle("GET /repos/"+head.Repo, func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprintf(w, `{"full_name":%q,"default_branch":"main"}`, head.Repo)
	})
	requests := storetest.Request(t, database).Pool
	request := store.WithViewer(ctx, store.Viewer{Person: "outsider@example.com", Sees: []string{"OTHER"}})
	var seen int
	if err := requests.QueryRow(request, `select count(*) from issues`).Scan(&seen); err != nil || seen != 0 {
		t.Fatalf("the request sees %d issues (%v), want both hidden", seen, err)
	}
	for _, step := range []struct {
		name        string
		rules       []store.OwnerRule
		corrections int
	}{
		{"a route that does not store pull request heads", []store.OwnerRule{store.OwnerFiltersIssueKeys}, 0},
		{"a route that stores pull request heads", []store.OwnerRule{store.OwnerStoresPullRequestHeads}, 1},
	} {
		served := store.WithOwnerRules(request, step.name, step.rules)
		branch, read := (&Branches{}).DefaultBranchOf(served, fake.newTestClient(), &BranchWrite{Pool: requests, Broker: broker}, head.Repo, time.Now())
		if branch != "main" || read != RepositoryReadable {
			t.Fatalf("%s: GitHub answered %q, %v, want main and readable", step.name, branch, read)
		}
		var recorded, told int
		if err := pool.QueryRow(ctx, `
			select (select count(*) from repository_default_branches where repo = $1 and default_branch = 'main'),
			       (select count(*) from events where issue_key = $2 and type = $3)`,
			head.Repo, waiting, model.IssueEligibilityChangedEventType).Scan(&recorded, &told); err != nil {
			t.Fatal(err)
		}
		found := finalizedPayloads(t, ctx, pool, blocker)
		if recorded != step.corrections || told != step.corrections || len(found) != 1+step.corrections || found[len(found)-1].Protected != (step.corrections == 1) {
			t.Fatalf("%s stored %d default branches, told %s %d times and left %+v, want %d of each correction",
				step.name, recorded, waiting, told, found, step.corrections)
		}
	}
}

// TestARepositoryBranchWriteOfAHolderThatLostItsLeaseWritesNothing checks the fence of
// writeRepositoryBranch itself, the write of a pass's "record repository" stage and of the branch
// refresh: a holder of the window reconcile's lease whose generation a later holder has passed
// writes no default branch and runs no window write, and the later holder's write lands.
func TestARepositoryBranchWriteOfAHolderThatLostItsLeaseWritesNothing(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	const repo = "acme/widgets"
	holder := func() context.Context {
		t.Helper()
		fence, err := duty.AdvanceGeneration(ctx, pool, windowReconcileLease)
		if err != nil {
			t.Fatal(err)
		}
		held, end := duty.WithFence(ctx, fence)
		t.Cleanup(end)
		return held
	}
	rows := func() string {
		t.Helper()
		var held string
		if err := pool.QueryRow(ctx, `select coalesce(jsonb_agg(to_jsonb(b) order by b.repo), '[]')::text from repository_default_branches b`).Scan(&held); err != nil {
			t.Fatal(err)
		}
		return held
	}
	var windowWrites atomic.Int32
	write := func(held context.Context) error {
		return writeRepositoryBranch(held, pool, nil, repo, "main", time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC), func(writeCtx context.Context, tx pgx.Tx) (bool, error) {
			windowWrites.Add(1)
			_, err := tx.Exec(writeCtx, `select 1`)
			return false, err
		})
	}
	former, successor := holder(), holder()
	before := rows()
	if err := write(former); !errors.Is(err, duty.ErrFenced) {
		t.Errorf("the former holder's write answered %v, want %v", err, duty.ErrFenced)
	}
	if after := rows(); after != before {
		t.Errorf("the former holder's write left %s, want %s", after, before)
	}
	if err := write(successor); err != nil {
		t.Fatalf("the successor's write: %v", err)
	}
	if rows() == before {
		t.Error("control: the successor's write recorded no default branch")
	}
	if got := windowWrites.Load(); got < 1 {
		t.Errorf("control: the window write ran %d times, want the successor's at least", got)
	}
}
