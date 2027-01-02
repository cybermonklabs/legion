package delivery

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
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
	pid := int(storetest.ConnOf(tx).PgConn().PID())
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
	if _, err := pool.Exec(ctx, `update repository_default_branches set read_at = now() - interval '23 hours 59 minutes' where repo = $1`, repo); err != nil {
		t.Fatal(err)
	}
	pass(1)
	if _, err := pool.Exec(ctx, `update repository_default_branches set read_at = now() - interval '24 hours 1 minute' where repo = $1`, repo); err != nil {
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
			var hourLater bool
			if err := pool.QueryRow(ctx, `select retry_at between now() + interval '59 minutes' and now() + interval '61 minutes'
				from repository_default_branch_read_retries where repo = $1`, repo).Scan(&hourLater); err != nil || !hourLater {
				t.Errorf("after GitHub HTTP %d the next read of %s waits an hour: %t, %v; want true", status, repo, hourLater, err)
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

// TestNoPassReadsTheDefaultBranchOfARepositoryThatOnlyTheDeliveryRecordTies: a row of the delivery record
// that ties a pull request to an issue has no pass read its repository's default branch. A stored head
// with the issue does.
func TestNoPassReadsTheDefaultBranchOfARepositoryThatOnlyTheDeliveryRecordTies(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	const repo = "acme/recorded"
	issue := seedHeadIssue(t, ctx, pool, 91)
	if _, err := pool.Exec(ctx, `insert into delivery_pull_requests (repo, number, title, url, author, merged_at, issue_key)
		values ('Acme/Recorded', 191, 'Merged', 'https://github.com/acme/recorded/pull/191', 'octocat', now(), $1)`, issue); err != nil {
		t.Fatal(err)
	}
	fake := newFakeGitHub(t)
	var reads atomic.Int32
	fake.handle("GET /repos/"+repo, func(w http.ResponseWriter, _ *http.Request) {
		reads.Add(1)
		fmt.Fprintf(w, `{"full_name":%q,"default_branch":"main"}`, repo)
	})
	client, broker := fake.newTestClient(), events.NewBroker()
	pass := func(when string, want int32) {
		t.Helper()
		if err := RefreshRepositoryBranches(ctx, pool, broker, client); err != nil {
			t.Fatal(err)
		}
		if got := reads.Load(); got != want {
			t.Errorf("%s, the passes read %s %d times, want %d", when, repo, got, want)
		}
	}
	pass("with a row of the delivery record alone", 0)
	if _, err := pool.Exec(ctx, `insert into pull_request_heads (repo, number, head_sha, state, issue_key, attribution_complete)
		values ($1, 191, repeat('a', 40), 'merged', $2, true)`, repo, issue); err != nil {
		t.Fatal(err)
	}
	pass("once the stored head has the issue", 1)
}

func TestARepositoryThatTheAppGainsIsReadByTheNextPass(t *testing.T) {
	t.Parallel()
	const gained, unread = "acme/a-gained", "acme/b-never-read"
	for name, tc := range map[string]struct {
		refused func(context.Context, *store.Pool, *events.Broker, *githubapp.Client) error
		want    []string
	}{
		"a project named it before": {
			refused: func(ctx context.Context, pool *store.Pool, broker *events.Broker, client *githubapp.Client) error {
				if err := RecordProjectRepository(ctx, pool, broker, client, gained); !cannotSeeRepository(err) {
					return fmt.Errorf("naming the repository answered %v, want GitHub's refusal", err)
				}
				return nil
			},
			want: []string{gained, unread},
		},
		"a pass read it before, and another process recorded its branch since": {
			refused: func(ctx context.Context, pool *store.Pool, broker *events.Broker, client *githubapp.Client) error {
				return errors.Join(RefreshRepositoryBranches(ctx, pool, broker, client),
					recordRepositoryBranch(ctx, pool, broker, gained, "main", time.Now()))
			},
			want: []string{unread, gained},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			fake := newFakeGitHub(t)
			var sees atomic.Bool
			var read []string
			for _, repo := range []string{gained, unread} {
				fake.handle("GET /repos/"+repo, func(w http.ResponseWriter, _ *http.Request) {
					if !sees.Load() {
						w.WriteHeader(http.StatusNotFound)
						return
					}
					read = append(read, repo)
					fmt.Fprintf(w, `{"full_name":%q,"default_branch":"main","id":%d}`, repo, testRepositoryID(repo))
				})
			}
			client, broker := fake.newTestClient(), events.NewBroker()
			nameRepository := func(project, repo string) {
				t.Helper()
				seedProjectRepository(t, ctx, pool, project, "A repository", repo)
				if _, err := pool.Exec(ctx, `delete from project_repository_ids`); err != nil {
					t.Fatal(err)
				}
			}
			nameRepository("GAIN", gained)
			if err := tc.refused(ctx, pool, broker, client); err != nil {
				t.Fatal(err)
			}
			nameRepository("NEXT", unread)
			sees.Store(true)
			if err := RefreshRepositoryBranches(ctx, pool, broker, client); err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(read, tc.want) {
				t.Errorf("the pass after the App got access read %v, want %v", read, tc.want)
			}
			var id int64
			if err := pool.QueryRow(ctx, `select coalesce(max(repository_id), 0) from project_repository_ids where repo = $1`, gained).Scan(&id); err != nil || id != testRepositoryID(gained) {
				t.Errorf("after that pass the project holds the GitHub id %d of %s, %v; want %d", id, gained, err, testRepositoryID(gained))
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
		"its GitHub id": `select from project_repository_ids where repo = '` + failing + `' and xmin = pg_current_xact_id()::xid`,
	} {
		t.Run(what, func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			seedProjectRepository(t, ctx, pool, "FAIL", "A repository whose write fails", failing)
			seedProjectRepository(t, ctx, pool, "NEXT", "The repository after it", following)
			if _, err := pool.Exec(ctx, `delete from project_repository_ids`); err != nil {
				t.Fatal(err)
			}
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
			if err := recordRepositoryBranch(ctx, pool, broker, failing, "main", time.Now()); err != nil {
				t.Fatal(err)
			}
			var waits bool
			if err := pool.QueryRow(ctx, `select exists (select from repository_default_branch_read_retries where repo = $1 and retry_at > now())`, failing).Scan(&waits); err != nil || !waits {
				t.Errorf("after another writer recorded the branch, %s waits for its retry: %t, %v, want its wait kept", failing, waits, err)
			}
			if _, err := pool.Exec(ctx, `update repository_default_branch_read_retries set retry_at = now() - interval '1 minute'`); err != nil {
				t.Fatal(err)
			}
			if _, err := pool.Exec(ctx, `update repository_default_branches set read_at = now() - interval '25 hours'`); err != nil {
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
				_ = refreshRepositoryBranchesIn(refused, pass, pool, broker, client, "", repositoryBranchReads)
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

// A healthy repository whose write needs most of a pass is cut where failing ones used up the time
// before it. It keeps its place then, and is the first of a later pass.
func TestARepositoryCutByTheEndOfAPassKeepsItsPlace(t *testing.T) {
	t.Parallel()
	const good = "acme/z-good"
	pool, ctx := deliveryTestPool(t)
	fake := newFakeGitHub(t)
	var read []string
	var endPass context.CancelFunc
	for i, repo := range []string{"acme/a-failing-1", "acme/a-failing-2", "acme/a-failing-3", good} {
		seedProjectRepository(t, ctx, pool, fmt.Sprintf("REPO%c", 'A'+i), "A repository", repo)
		fake.handle("GET /repos/"+repo, func(w http.ResponseWriter, _ *http.Request) {
			read = append(read, repo)
			fmt.Fprintf(w, `{"full_name":%q,"default_branch":"main"}`, repo)
		})
	}
	refusal := errors.New("refuse a failing repository's branch")
	writes := refuseCommitsThatWrite(ctx, `select from repository_default_branches where repo like 'acme/a-failing-%'`, func() error { return refusal })
	writes = refuseCommitsThatWrite(writes, `select from repository_default_branches where repo = '`+good+`'`, func() error {
		if len(read) == 1 {
			return nil
		}
		endPass()
		return context.Canceled
	})
	client, broker := fake.newTestClient(), events.NewBroker()
	var passes [][]string
	for range 4 {
		var pass context.Context
		pass, endPass = context.WithCancel(writes)
		read = nil
		_ = refreshRepositoryBranchesIn(writes, pass, pool, broker, client, "", repositoryBranchReads)
		endPass()
		passes = append(passes, read)
		var recorded bool
		if err := pool.QueryRow(ctx, `select exists (select from repository_default_branches where repo = $1)`, good).Scan(&recorded); err != nil {
			t.Fatal(err)
		}
		if recorded {
			return
		}
		if _, err := pool.Exec(ctx, `update repository_default_branch_read_retries set retry_at = retry_at - $1::interval`, repositoryBranchRetryAfter+time.Minute); err != nil {
			t.Fatal(err)
		}
	}
	t.Errorf("no pass recorded the branch of %s, although it fits into a pass of its own: %v", good, passes)
}

func TestARepositoryWithoutItsGitHubIDGoesBeforeOneWithAnOldBranch(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	fake := newFakeGitHub(t)
	var read []string
	for i, repo := range []string{"acme/a-old-branch", "acme/b-no-id"} {
		seedProjectRepository(t, ctx, pool, fmt.Sprintf("REPO%c", 'A'+i), "A repository", repo)
		fake.handle("GET /repos/"+repo, func(w http.ResponseWriter, _ *http.Request) {
			read = append(read, repo)
			fmt.Fprintf(w, `{"full_name":%q,"default_branch":"main","id":%d}`, repo, testRepositoryID(repo))
		})
	}
	if _, err := pool.Exec(ctx, `
		with unrecorded as (delete from project_repository_ids where repo = 'acme/b-no-id')
		insert into repository_default_branches (repo, default_branch, read_at) values
			('acme/a-old-branch', 'main', now() - interval '25 hours'), ('acme/b-no-id', 'main', now())`); err != nil {
		t.Fatal(err)
	}
	if err := RefreshRepositoryBranches(ctx, pool, events.NewBroker(), fake.newTestClient()); err != nil {
		t.Fatal(err)
	}
	if want := []string{"acme/b-no-id", "acme/a-old-branch"}; !slices.Equal(read, want) {
		t.Errorf("the pass read %v, want %v", read, want)
	}
}

// A new default branch corrects the finished pull requests of its repository in batches. The pass goes
// on where the last batch ended, and in the end each pull request's newest event has the answer of the
// branch that stands, with one event for each change of that answer. The later batches need no answer of
// GitHub, which refuses each read here, and other repositories whose reads use up the time of every
// pass do not hold them back.
func TestADefaultBranchCorrectsItsFinishedPullRequestsInBatches(t *testing.T) {
	t.Parallel()
	const repo, pulls = "acme/widgets", repositoryBranchCorrectionBatch + 60
	previousRelease := func(ctx context.Context, pool *store.Pool, broker *events.Broker, branch string) error {
		return pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, `update repository_default_branches set default_branch = $2, read_at = now() where repo = $1`, repo, branch); err != nil {
				return err
			}
			_, err := appendFinalizedEvents(ctx, tx, broker, finalizedCorrections, repo, 0, pulls)
			return err
		})
	}
	record := func(ctx context.Context, pool *store.Pool, broker *events.Broker, branch string) error {
		return recordRepositoryBranch(ctx, pool, broker, repo, branch, time.Now())
	}
	atOnce := func(statement string) func(context.Context, *store.Pool, *events.Broker, string) error {
		return func(ctx context.Context, pool *store.Pool, _ *events.Broker, _ string) error {
			_, err := pool.Exec(ctx, statement, repo)
			return err
		}
	}
	for name, tc := range map[string]struct {
		change      func(context.Context, *store.Pool, *events.Broker, string) error
		branch      string
		protected   bool
		first, rest int
		reads       int32
		hanging     int
	}{
		"one change": {protected: true, first: 2, rest: 2},
		"the reads of four others use up each pass":      {protected: true, first: 2, rest: 2, hanging: 4},
		"the branch changes back in the middle":          {change: record, branch: "trunk", first: 3, rest: 1},
		"the release before changes it in the middle":    {change: previousRelease, branch: "trunk", first: 3, rest: 1},
		"another writer records the same branch between": {change: record, branch: "main", protected: true, first: 2, rest: 2},
		"the App loses the repository in the middle": {
			change:    atOnce(`update repository_default_branches set read_at = now() - interval '25 hours' where repo = $1`),
			protected: true, first: 2, rest: 2, reads: 1,
		},
		"the repository waits after a refused read": {
			change:    atOnce(`insert into repository_default_branch_read_retries (repo, retry_at) values ($1, now() + interval '1 hour')`),
			protected: true, first: 2, rest: 2,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			issue := seedHeadIssue(t, ctx, pool, 195)
			seedProjectRepository(t, ctx, pool, "BATCH", "A repository with many finished pull requests", repo)
			if _, err := pool.Exec(ctx, `insert into pull_request_heads
				(repo, number, head_sha, head_ref, base_ref, state, merge_commit_sha, issue_key, attribution_complete, attribution_source)
				select $1, n, md5(n::text), 'work-' || n, 'main', 'merged', md5('merge ' || n), $2, true, 'branch' from generate_series(1, $3::int) n`,
				repo, issue, pulls); err != nil {
				t.Fatal(err)
			}
			if _, err := pool.Exec(ctx, `insert into events (issue_key, seq, type, actor, payload, notify)
				select issue_key, (select coalesce(max(seq), 0) from events where issue_key = $1) + number, $2, '{"kind":"system","id":"test"}',
					jsonb_build_object('repository', repo, 'number', number, 'state', state, 'protected', false), false
				from pull_request_heads`, issue, FinalizedEventType); err != nil {
				t.Fatal(err)
			}
			if _, err := pool.Exec(ctx, `update issues set last_seq = (select max(seq) from events where issue_key = key) where key = $1`, issue); err != nil {
				t.Fatal(err)
			}
			wantPlace := func(when string, want *int) {
				t.Helper()
				var after *int
				if err := pool.QueryRow(ctx, `select corrections_after from repository_default_branches where repo = $1`, repo).Scan(&after); err != nil {
					t.Fatal(err)
				}
				if after == nil && want == nil || after != nil && want != nil && *after == *want {
					return
				}
				t.Errorf("%s the corrections stand at %s, want %s", when, placeText(after), placeText(want))
			}
			broker := events.NewBroker()
			if err := record(ctx, pool, broker, "main"); err != nil {
				t.Fatal(err)
			}
			wantPlace("after the first batch", new(repositoryBranchCorrectionBatch))
			if tc.change != nil {
				if err := tc.change(ctx, pool, broker, tc.branch); err != nil {
					t.Fatal(err)
				}
				wantPlace("after the second write", new(repositoryBranchCorrectionBatch))
			}
			fake := newFakeGitHub(t)
			var reads atomic.Int32
			fake.handle("GET /repos/"+repo, func(w http.ResponseWriter, _ *http.Request) {
				reads.Add(1)
				http.Error(w, `{"message":"Not Found"}`, http.StatusNotFound)
			})
			var endPass context.CancelFunc
			for i := range tc.hanging {
				other := fmt.Sprintf("acme/a-hanging-%d", i)
				seedProjectRepository(t, ctx, pool, fmt.Sprintf("HANG%c", 'A'+i), "A repository whose reads hang", other)
				fake.handle("GET /repos/"+other, func(http.ResponseWriter, *http.Request) { endPass() })
			}
			for range 2 {
				var pass context.Context
				pass, endPass = context.WithCancel(ctx)
				err := refreshRepositoryBranchesIn(ctx, pass, pool, events.NewBroker(), fake.newTestClient(), "", repositoryBranchReads)
				endPass()
				if err != nil && tc.hanging == 0 {
					t.Fatal(err)
				}
			}
			if got := reads.Load(); got != tc.reads {
				t.Errorf("the passes read the repository %d times, want %d", got, tc.reads)
			}
			wantPlace("after the passes", nil)
			rows, err := pool.Query(ctx, `select (payload->>'number')::int, count(*), (array_agg((payload->>'protected')::bool order by seq desc))[1]
				from events where issue_key = $1 and type = $2 group by 1 order by 1`, issue, FinalizedEventType)
			if err != nil {
				t.Fatal(err)
			}
			seen, wrong := 0, 0
			var number, held int
			var protected bool
			if _, err := pgx.ForEachRow(rows, []any{&number, &held, &protected}, func() error {
				seen++
				want := tc.rest
				if number <= repositoryBranchCorrectionBatch {
					want = tc.first
				}
				if protected != tc.protected || held != want {
					if wrong++; wrong <= 3 {
						t.Errorf("pull request %d ends protected %t after %d events, want %t after %d", number, protected, held, tc.protected, want)
					}
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			if seen != pulls {
				t.Errorf("%d pull requests hold an event, want %d", seen, pulls)
			}
		})
	}
}

func placeText(place *int) string {
	if place == nil {
		return "none"
	}
	return strconv.Itoa(*place)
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
	if err := delayRepositoryRead(held, pool, repo, repositoryRetry{at: first}); err != nil {
		t.Fatal(err)
	}
	if _, err := duty.AdvanceGeneration(ctx, pool, lease); err != nil {
		t.Fatal(err)
	}
	if err := delayRepositoryRead(held, pool, repo, repositoryRetry{at: second}); !errors.Is(err, duty.ErrFenced) {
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

func TestAResultsBranchReadRecordsTheGitHubIDOfTheIssueRepository(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	const repo, refusedRepo = "acme/forked-widgets", "acme/refused-widgets"
	issue := seedHeadIssue(t, ctx, pool, 195)
	nameRepository := func(name string) {
		t.Helper()
		if _, err := pool.Exec(ctx, `update issues set repo = $2 where key = $1`, issue, name); err != nil {
			t.Fatal(err)
		}
	}
	fake := newFakeGitHub(t)
	reads := map[string]*atomic.Int32{repo: {}, refusedRepo: {}}
	for name, count := range reads {
		fake.handle("GET /repos/"+name, func(w http.ResponseWriter, _ *http.Request) {
			count.Add(1)
			fmt.Fprintf(w, `{"id":%d,"full_name":%q,"default_branch":"main"}`, testRepositoryID(name), name)
		})
	}
	client, write := fake.newTestClient(), &BranchWrite{Pool: pool, Broker: events.NewBroker()}
	recorded := func(name string) int64 {
		t.Helper()
		var got int64
		if err := pool.QueryRow(ctx, `select coalesce((select repository_id from project_repository_ids
			where project = $1 and repo = $2), 0)`, deliveryProject, name).Scan(&got); err != nil {
			t.Fatal(err)
		}
		return got
	}
	readable := func(what, branch string, read RepositoryRead) {
		t.Helper()
		if branch != "main" || read != RepositoryReadable {
			t.Fatalf("%s answered %q, %v, want main and readable", what, branch, read)
		}
	}

	nameRepository(repo)
	branch, read := (&Branches{}).ReadDefaultBranchOf(ctx, client, &BranchCarry{}, repo, time.Now())
	readable("the read-only read", branch, read)
	if got := recorded(repo); got != 0 {
		t.Fatalf("a read-only results read recorded GitHub id %d for %s", got, repo)
	}
	branch, read = (&Branches{}).DefaultBranchOf(ctx, client, write, repo, time.Now())
	readable("the writer's read", branch, read)
	if got, want := recorded(repo), testRepositoryID(repo); got != want || reads[repo].Load() != 2 {
		t.Fatalf("after %d GitHub reads, %s's project holds GitHub id %d for %s, want %d from the writer's read", reads[repo].Load(), issue, got, repo, want)
	}

	nameRepository(refusedRepo)
	refused := refuseCommitsThatWrite(ctx, `select from project_repository_ids where repo = '`+refusedRepo+`'`,
		func() error { return errors.New("refuse the GitHub id's write") })
	branches, now := &Branches{}, time.Now()
	for range 2 {
		branch, read = branches.DefaultBranchOf(refused, client, write, refusedRepo, now)
		readable("a read whose id write fails", branch, read)
	}
	var stored bool
	if err := pool.QueryRow(ctx, `select exists (select from repository_default_branches where repo = $1)`, refusedRepo).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if got := recorded(refusedRepo); got != 0 || !stored || reads[refusedRepo].Load() != 1 {
		t.Fatalf("a refused id write left id %d, branch stored %t, after %d GitHub reads; want no id, the branch, and 1 read: the branch pass retries the id",
			got, stored, reads[refusedRepo].Load())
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
