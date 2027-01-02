package delivery

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func grantedAdvisoryLocks(t *testing.T, ctx context.Context, pool *store.Pool, pid uint32, modes ...string) int {
	t.Helper()
	var count int
	if err := pool.QueryRow(ctx, `
		select count(*) from pg_locks
		where pid = $1 and locktype = 'advisory' and granted and mode = any($2::text[])
	`, pid, modes).Scan(&count); err != nil {
		t.Fatalf("read granted advisory locks of backend %d: %v", pid, err)
	}
	return count
}

func lockStoredPullRequestHeads(ctx context.Context, tx pgx.Tx, repos []string, numbers []int) error {
	if err := lockNamedPullHeads(ctx, tx, repos, numbers, nil, nil); err != nil {
		return err
	}
	return markPullRequestWriter(ctx, tx, repos, numbers)
}

func TestPullRequestHeadLockTakesTheDeployedKeyOfEachSpelling(t *testing.T) {
	t.Parallel()
	const deployed = `select pg_advisory_xact_lock(hashtextextended('pull-request-link-read:' || lower($1) || '#' || $2::bigint::text, 0))`
	for _, tc := range []struct {
		name, hold, wait string
		waits            bool
	}{
		{"a bare name", "example/repo", "Example/Repo", true},
		{"a .git name", "Example/Repo.git", "example/repo.git", true},
		{"a repeated suffix", "example/repo.git.git", "Example/Repo.git.git", true},
		{"another spelling", "example/repo", "Example/Repo.git", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := storetest.Open(t).Pool
			ctx := testwait.Context(t)

			holder, err := pool.Begin(ctx)
			if err != nil {
				t.Fatalf("begin holder tx: %v", err)
			}
			defer func() { _ = holder.Rollback(context.Background()) }()
			if _, err := holder.Exec(ctx, deployed, tc.hold, 42); err != nil {
				t.Fatalf("hold the deployed lock for %q: %v", tc.hold, err)
			}

			waiterPool, waiterPID := oneConnectionPool(t, pool)
			done := make(chan error, 1)
			go func() {
				tx, err := waiterPool.Begin(ctx)
				if err != nil {
					done <- err
					return
				}
				defer func() { _ = tx.Rollback(context.Background()) }()
				if err := lockHeadLinkReadOf(ctx, tx, tc.wait, 42); err != nil {
					done <- err
					return
				}
				done <- tx.Commit(ctx)
			}()

			early, answered := storetest.WaitForQueuedBehind(t, holder, waiterPID, done)
			if answered == tc.waits {
				t.Fatalf("lockHeadLinkReadOf(%q, 42) finished=%t (%v) while a deployed build holds %q, want it to wait=%t", tc.wait, answered, early, tc.hold, tc.waits)
			}
			if err := holder.Rollback(ctx); err != nil {
				t.Fatalf("release holder lock: %v", err)
			}
			if !answered {
				early = testwait.Receive(t, "lockHeadLinkReadOf to finish after release", done)
			}
			if early != nil {
				t.Fatalf("lockHeadLinkReadOf(%q, 42): %v", tc.wait, early)
			}
		})
	}
}

func TestMoveParentRowAcquiresSortedPullRequestLocksBeforeRowLocks(t *testing.T) {
	t.Parallel()
	pool := storetest.Open(t).Pool
	ctx := testwait.Context(t)

	var number int
	for candidate := 710; candidate < 780; candidate++ {
		var forkKey, parentKey int64
		if err := pool.QueryRow(ctx, `
			select `+store.PullRequestHeadLockKeyOf("$1")+`, `+store.PullRequestHeadLockKeyOf("$2")+`
			from (values ($3::bigint)) pr(number)
		`, forkRepo, parentRepo, candidate).Scan(&forkKey, &parentKey); err != nil {
			t.Fatalf("compute lock keys for #%d: %v", candidate, err)
		}
		if forkKey > parentKey {
			number = candidate
			break
		}
	}
	if number == 0 {
		t.Fatal("could not find a pull request number where forkRepo lock key exceeds parentRepo lock key")
	}

	issue := seedHeadIssue(t, ctx, pool, number)
	readAt := time.Now().Add(-48 * time.Hour)
	storeForkKeyedRow(t, ctx, pool, number, parentURL(number), "open", issue, readAt)
	if err := UpsertPullRequestHead(ctx, pool, nil, PullRequestHead{
		Repo: parentRepo, Number: number, HeadSHA: fmt.Sprintf("%040x", number),
		HeadRef: "legion/work", BaseRef: "main", State: "open", IssueKey: &issue,
		AttributionSource: string(sourceBranch), AttributionComplete: true,
		Title: "the work", URL: parentURL(number), EventAt: &readAt, CheckedAt: &readAt,
	}); err != nil {
		t.Fatalf("seed destination head: %v", err)
	}
	var revision int64
	if err := pool.QueryRow(ctx, `select revision from pull_request_moves_owed where repo = $1 and number = $2`, forkRepo, number).Scan(&revision); err != nil {
		t.Fatalf("read owed move revision: %v", err)
	}

	lowHolder, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin low-key holder tx: %v", err)
	}
	defer func() { _ = lowHolder.Rollback(context.Background()) }()
	if err := lockHeadLinkReadOf(ctx, lowHolder, parentRepo, number); err != nil {
		t.Fatalf("hold low key (%s#%d): %v", parentRepo, number, err)
	}

	type outcome struct {
		moved bool
		err   error
	}
	moverPool, moverPID := oneConnectionPool(t, pool)
	reconcile := NewReconcile(moverPool, nil, events.NewBroker(), NewAttributor())
	done := make(chan outcome, 1)
	go func() {
		moved, err := reconcile.moveParentRow(ctx, parentRowCandidate{
			repo: forkRepo, number: number, urlRepo: parentRepo, revision: revision,
		})
		done <- outcome{moved: moved, err: err}
	}()

	if early, answeredEarly := storetest.WaitForQueuedBehind(t, lowHolder, moverPID, done); answeredEarly {
		t.Fatalf("moveParentRow finished (moved %v, err %v) while destination P was held", early.moved, early.err)
	}
	if held := grantedAdvisoryLocks(t, ctx, pool, moverPID, "ExclusiveLock"); held != 0 {
		t.Fatalf("moveParentRow holds %d locks on names while waiting on lower key; want 0 (must lock in sorted key order)", held)
	}
	if holdsTransactionID(t, pool, moverPID) {
		t.Fatal("moveParentRow holds a transaction id while waiting on lower P")
	}
	for _, repo := range []string{forkRepo, parentRepo} {
		if rowLockedByAnother(t, ctx, pool, `select 1 from pull_request_heads where repo = $1 and number = $2`, repo, number) {
			t.Fatalf("moveParentRow locked the head of %s#%d before acquiring lower P", repo, number)
		}
	}
	if rowLockedByAnother(t, ctx, pool, `select 1 from pull_request_moves_owed where repo = $1 and number = $2`, forkRepo, number) {
		t.Fatal("moveParentRow locked the owed move before acquiring lower P")
	}

	highHolder, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin high-key holder tx: %v", err)
	}
	defer func() { _ = highHolder.Rollback(context.Background()) }()
	if err := lockHeadLinkReadOf(ctx, highHolder, forkRepo, number); err != nil {
		t.Fatalf("hold high key (%s#%d): %v", forkRepo, number, err)
	}
	if err := lowHolder.Rollback(ctx); err != nil {
		t.Fatalf("release low key: %v", err)
	}

	if early, answeredEarly := storetest.WaitForQueuedBehind(t, highHolder, moverPID, done); answeredEarly {
		t.Fatalf("moveParentRow finished (moved %v, err %v) while source P was held", early.moved, early.err)
	}
	if held := grantedAdvisoryLocks(t, ctx, pool, moverPID, "ExclusiveLock"); held != 1 {
		t.Fatalf("moveParentRow holds %d locks on names while waiting on higher P, want its lower P lock alone", held)
	}
	if holdsTransactionID(t, pool, moverPID) {
		t.Fatal("moveParentRow holds a transaction id while waiting on higher P")
	}
	for _, repo := range []string{forkRepo, parentRepo} {
		for _, table := range []string{"pull_request_heads", "delivery_pull_requests"} {
			if rowLockedByAnother(t, ctx, pool, `select 1 from `+table+` where repo = $1 and number = $2`, repo, number) {
				t.Fatalf("moveParentRow locked %s row %s#%d before acquiring higher P", table, repo, number)
			}
		}
	}
	if rowLockedByAnother(t, ctx, pool, `select 1 from pull_request_moves_owed where repo = $1 and number = $2`, forkRepo, number) {
		t.Fatal("moveParentRow locked the owed move before acquiring higher P")
	}

	if err := highHolder.Rollback(ctx); err != nil {
		t.Fatalf("release high key: %v", err)
	}
	res := testwait.Receive(t, "moveParentRow to finish after both P locks released", done)
	if res.err != nil || !res.moved {
		t.Fatalf("moveParentRow = (%v, %v), want (true, nil)", res.moved, res.err)
	}
	movedRow, ok := readParentRow(t, ctx, pool, parentRepo, number)
	if !ok || movedRow.readViaText() != forkRepo {
		t.Fatalf("moved row = (%+v, %v), want stored under %s with read_via %s", movedRow, ok, parentRepo, forkRepo)
	}
}

func TestPullRequestWriterMarksAccumulateUntilTransactionEnd(t *testing.T) {
	t.Parallel()
	pool := storetest.Open(t).Pool
	ctx := testwait.Context(t)
	one, _ := oneConnectionPool(t, pool)
	tx, err := one.Begin(ctx)
	if err != nil {
		t.Fatalf("begin writer transaction: %v", err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	if err := lockHeadLinkReadOf(ctx, tx, "Example/Zebra.git", 41); err != nil {
		t.Fatalf("lock first item: %v", err)
	}
	if err := lockStoredPullRequestHeads(ctx, tx,
		[]string{"example/alpha", "example/zebra", "Example/Alpha.git"}, []int{42, 41, 42}); err != nil {
		t.Fatalf("lock overlapping items: %v", err)
	}
	if err := lockHeadLinkReadOf(ctx, tx, "Example/Beta.GIT", 43); err != nil {
		t.Fatalf("lock last item: %v", err)
	}
	var marked []string
	if err := tx.QueryRow(ctx, `
		select array(select jsonb_array_elements_text(current_setting('dispatch.pull_request_item_writers')::jsonb))
	`).Scan(&marked); err != nil {
		t.Fatalf("read writer marks: %v", err)
	}
	want := []string{"example/alpha#42", "example/alpha.git#42", "example/beta.git#43", "example/zebra#41", "example/zebra.git#41"}
	if !slices.Equal(marked, want) {
		t.Fatalf("writer marks = %q, want %q", marked, want)
	}
	if err := lockStoredPullRequestHeads(ctx, tx, nil, nil); err != nil {
		t.Fatalf("mark an empty lock batch without losing earlier marks: %v", err)
	}
	if err := tx.QueryRow(ctx, `
		select array(select jsonb_array_elements_text(current_setting('dispatch.pull_request_item_writers')::jsonb))
	`).Scan(&marked); err != nil {
		t.Fatalf("read writer marks after empty batch: %v", err)
	}
	if !slices.Equal(marked, want) {
		t.Fatalf("empty batch replaced writer marks: got %q, want %q", marked, want)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit writer transaction: %v", err)
	}
	for _, end := range []string{"rollback", "commit"} {
		tx, err := one.Begin(ctx)
		if err != nil {
			t.Fatalf("begin transaction after %s: %v", end, err)
		}
		defer func() { _ = tx.Rollback(context.Background()) }()
		var inherited string
		if err := tx.QueryRow(ctx, `select coalesce(nullif(current_setting('dispatch.pull_request_item_writers', true), ''), '[]')`).Scan(&inherited); err != nil {
			t.Fatalf("read inherited marks: %v", err)
		}
		if inherited != "[]" {
			t.Fatalf("new transaction inherited writer marks %s", inherited)
		}
		if err := lockStoredPullRequestHeads(ctx, tx, nil, nil); err != nil {
			t.Fatalf("mark an initially empty lock batch: %v", err)
		}
		if err := tx.QueryRow(ctx, `select current_setting('dispatch.pull_request_item_writers')`).Scan(&inherited); err != nil {
			t.Fatalf("read empty batch marks: %v", err)
		}
		if inherited != "[]" {
			t.Fatalf("empty batch writer marks = %s, want []", inherited)
		}
		if err := lockHeadLinkReadOf(ctx, tx, "example/transient", 44); err != nil {
			t.Fatalf("lock transient item: %v", err)
		}
		if end == "rollback" {
			err = tx.Rollback(ctx)
		} else {
			err = tx.Commit(ctx)
		}
		if err != nil {
			t.Fatalf("%s writer transaction: %v", end, err)
		}
	}
	var remaining string
	if err := one.QueryRow(ctx, `select coalesce(nullif(current_setting('dispatch.pull_request_item_writers', true), ''), '[]')`).Scan(&remaining); err != nil {
		t.Fatalf("read marks after transaction end: %v", err)
	}
	if remaining != "[]" {
		t.Fatalf("transaction-local writer marks survived transaction end: %s", remaining)
	}
}

func TestQueueObservedPullRequestAcquiresPullRequestLockBeforeInsert(t *testing.T) {
	t.Parallel()
	for _, inTransaction := range []bool{false, true} {
		t.Run(fmt.Sprintf("existing transaction %t", inTransaction), func(t *testing.T) {
			t.Parallel()
			pool := storetest.Open(t).Pool
			ctx := testwait.Context(t)
			holder, err := pool.Begin(ctx)
			if err != nil {
				t.Fatalf("begin P holder: %v", err)
			}
			defer func() { _ = holder.Rollback(context.Background()) }()
			if err := lockHeadLinkReadOf(ctx, holder, "example/observed", 901); err != nil {
				t.Fatalf("hold P: %v", err)
			}
			if _, err := holder.Exec(ctx, `
				insert into pull_request_items (repo, number, item_claims_unread, item_words_unread) values ('example/observed', 901, true, true)
			`); err != nil {
				t.Fatalf("store the item in the holder: %v", err)
			}
			var q windowDB = pool
			var caller pgx.Tx
			if inTransaction {
				caller, err = pool.Begin(ctx)
				if err != nil {
					t.Fatalf("begin observation transaction: %v", err)
				}
				defer func() { _ = caller.Rollback(context.Background()) }()
				q = caller
			}
			err = QueueObservedPullRequest(ctx, q, "Example/Observed.git", 901)
			if !store.ReadSQLState(err).Is(pgerrcode.LockNotAvailable) || strings.HasPrefix(err.Error(), "queue observed pull request") {
				t.Fatalf("QueueObservedPullRequest ends with %v while normalized P is held, want P refused before the insert", err)
			}
			if err := holder.Rollback(ctx); err != nil {
				t.Fatalf("release P: %v", err)
			}
			if err := QueueObservedPullRequest(ctx, q, "Example/Observed.git", 901); err != nil {
				t.Fatalf("QueueObservedPullRequest once P is free: %v", err)
			}
			if caller != nil {
				var marked bool
				if err := caller.QueryRow(ctx, `
					select current_setting('dispatch.pull_request_item_writers')::jsonb ? 'example/observed#901'
				`).Scan(&marked); err != nil {
					t.Fatalf("read the writer marker: %v", err)
				}
				if !marked {
					t.Fatal("observation did not retain its writer marker in the caller's transaction")
				}
				if err := caller.Commit(ctx); err != nil {
					t.Fatalf("commit the observation: %v", err)
				}
			}
			var unread bool
			if err := pool.QueryRow(ctx, `
				select item_claims_unread from pull_request_items
				where repo = 'example/observed' and number = 901
			`).Scan(&unread); err != nil {
				t.Fatalf("read observed item: %v", err)
			}
			if !unread {
				t.Fatal("the new observation did not leave its words unread")
			}
		})
	}
}

func TestQueueObservedPullRequestKeepsCallerTransactionAndExistingEvidence(t *testing.T) {
	t.Parallel()
	pool := storetest.Open(t).Pool
	ctx := testwait.Context(t)
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin observation transaction: %v", err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	if err := lockHeadLinkReadOf(ctx, tx, "example/observed", 902); err != nil {
		t.Fatalf("hold P before observation: %v", err)
	}
	if err := QueueObservedPullRequest(ctx, tx, "Example/Observed.git", 902); err != nil {
		t.Fatalf("queue observation after P in caller transaction: %v", err)
	}
	var inside, outside bool
	if err := tx.QueryRow(ctx, `
		select exists (select from pull_request_items where repo = 'example/observed' and number = 902)
	`).Scan(&inside); err != nil {
		t.Fatalf("read observation in caller transaction: %v", err)
	}
	if err := pool.QueryRow(ctx, `
		select exists (select from pull_request_items where repo = 'example/observed' and number = 902)
	`).Scan(&outside); err != nil {
		t.Fatalf("read observation outside caller transaction: %v", err)
	}
	if !inside || outside {
		t.Fatalf("observation visibility inside = %t, outside = %t; want true, false before caller commit", inside, outside)
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatalf("roll back caller transaction: %v", err)
	}
	if err := pool.QueryRow(ctx, `
		select exists (select from pull_request_items where repo = 'example/observed' and number = 902)
	`).Scan(&outside); err != nil {
		t.Fatalf("read rolled-back observation: %v", err)
	}
	if outside {
		t.Fatal("QueueObservedPullRequest committed outside its caller's transaction")
	}
	if err := QueueObservedPullRequest(ctx, pool, "Example/Observed.git", 902); err != nil {
		t.Fatalf("queue committed observation: %v", err)
	}
	existingTx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin existing-evidence transaction: %v", err)
	}
	defer func() { _ = existingTx.Rollback(context.Background()) }()
	if err := lockHeadLinkReadOf(ctx, existingTx, "example/observed", 902); err != nil {
		t.Fatalf("lock existing item: %v", err)
	}
	if _, err := existingTx.Exec(ctx, `
		update pull_request_items set item_claims_unread = false, own_inputs = '{}'::jsonb
		where repo = 'example/observed' and number = 902
	`); err != nil {
		t.Fatalf("store existing evidence: %v", err)
	}
	if err := QueueObservedPullRequest(ctx, existingTx, "EXAMPLE/OBSERVED", 902); err != nil {
		t.Fatalf("repeat observation after P and existing item write: %v", err)
	}
	var unchanged bool
	if err := existingTx.QueryRow(ctx, `
		select not item_claims_unread and own_inputs = '{}'::jsonb
		from pull_request_items where repo = 'example/observed' and number = 902
	`).Scan(&unchanged); err != nil {
		t.Fatalf("read evidence after repeated observation: %v", err)
	}
	if !unchanged {
		t.Fatal("repeated observation replaced existing evidence or made its words unread")
	}
	if err := existingTx.Commit(ctx); err != nil {
		t.Fatalf("commit existing evidence: %v", err)
	}
	for _, input := range []struct {
		repo   string
		number int
	}{
		{repo: "not a repository", number: 902},
		{repo: "example/observed", number: 0},
	} {
		if err := QueueObservedPullRequest(ctx, pool, input.repo, input.number); err == nil {
			t.Fatalf("accepted invalid observation %q#%d", input.repo, input.number)
		}
	}
}

func rowLockedByAnother(t *testing.T, ctx context.Context, pool *store.Pool, query string, args ...any) bool {
	t.Helper()
	probe, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the probe: %v", err)
	}
	defer func() { _ = probe.Rollback(context.Background()) }()
	_, err = probe.Exec(ctx, query+` for no key update nowait`, args...)
	switch {
	case err == nil:
		return false
	case store.ReadSQLState(err).Is(pgerrcode.LockNotAvailable):
		return true
	default:
		t.Fatalf("probe the row's lock: %v", err)
		return false
	}
}
