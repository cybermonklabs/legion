//go:build testhooks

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

func TestRecordDeployedEventAcquiresPullRequestLockBeforeOwnerLock(t *testing.T) {
	t.Parallel()

	t.Run("blocks on P before taking issue owner lock", func(t *testing.T) {
		t.Parallel()
		pool := storetest.Open(t).Pool
		ctx := testwait.Context(t)
		settings := seedDeliverySettings(t, ctx, pool)
		seedDeployedIssues(t, ctx, pool)
		merged := time.Date(2024, 1, 1, 1, 0, 0, 0, time.UTC)
		completedAt := merged.Add(70 * time.Minute)
		seedMergedPullRequest(t, ctx, pool, "acme/widgets", 611, merged, deployedIssue)
		seedDeployRun(t, ctx, pool, 911, merged.Add(30*time.Minute), completedAt, DeliveryJobConclusionSuccess)
		attributeLinearHistory(t, ctx, pool, "acme/widgets", settings.Production())
		shipped := shippedPullRequest{
			Repo: "acme/widgets", Number: 611, IssueKey: deployedIssue,
			RunID: 911, CompletedAt: completedAt,
		}

		holder, err := pool.Begin(ctx)
		if err != nil {
			t.Fatalf("begin holder tx: %v", err)
		}
		defer func() { _ = holder.Rollback(context.Background()) }()
		if err := lockHeadLinkReadOf(ctx, holder, "acme/widgets", 611); err != nil {
			t.Fatalf("hold P: %v", err)
		}

		type outcome struct {
			wrote bool
			err   error
		}
		recorderPool, recorderPID := oneConnectionPool(t, pool)
		done := make(chan outcome, 1)
		go func() {
			wrote, err := recordDeployedEvent(ctx, recorderPool, events.NewBroker(), shipped)
			done <- outcome{wrote: wrote, err: err}
		}()

		if early, answeredEarly := storetest.WaitForQueuedBehind(t, holder, recorderPID, done); answeredEarly {
			t.Fatalf("recordDeployedEvent finished (wrote %v, err %v) while P was held", early.wrote, early.err)
		}
		if holdsTransactionID(t, pool, recorderPID) {
			t.Fatal("recordDeployedEvent holds a transaction id while waiting on P")
		}
		if held := grantedAdvisoryLocks(t, ctx, pool, recorderPID, "ExclusiveLock", "ShareLock"); held != 0 {
			t.Fatalf("recordDeployedEvent holds %d advisory lock(s) while waiting on P; want 0 (must not hold owner lock before P)", held)
		}

		probe, err := pool.Begin(ctx)
		if err != nil {
			t.Fatalf("begin owner lock probe tx: %v", err)
		}
		defer func() { _ = probe.Rollback(context.Background()) }()
		if err := store.LockOwner(ctx, probe, store.IssueOwner(deployedIssue)); err != nil {
			t.Fatalf("acquire issue owner lock while recordDeployedEvent waits on P: %v", err)
		}
		if err := probe.Rollback(ctx); err != nil {
			t.Fatalf("release owner lock probe: %v", err)
		}

		if err := holder.Rollback(ctx); err != nil {
			t.Fatalf("release P: %v", err)
		}
		res := testwait.Receive(t, "recordDeployedEvent to finish after P release", done)
		if res.err != nil || !res.wrote {
			t.Fatalf("recordDeployedEvent = (%v, %v), want (true, nil)", res.wrote, res.err)
		}
		requireDeployedEvent(t, ctx, pool, deployedIssue, "acme/widgets", 611, 911, "2024-01-01T02:10:00Z")
	})

	t.Run("serializes behind a concurrent head write holding P", func(t *testing.T) {
		t.Parallel()
		pool := storetest.Open(t).Pool
		ctx := testwait.Context(t)
		settings := seedDeliverySettings(t, ctx, pool)
		seedDeployedIssues(t, ctx, pool)
		merged := time.Date(2024, 1, 1, 1, 0, 0, 0, time.UTC)
		completedAt := merged.Add(70 * time.Minute)

		initialIssue := deployedOtherIssue
		if err := UpsertPullRequestHead(ctx, pool, nil, PullRequestHead{
			Repo: "acme/widgets", Number: 612,
			HeadSHA: fmt.Sprintf("%040x", 612), HeadRef: "legion/work", BaseRef: "main",
			State: "merged", IssueKey: &initialIssue, AttributionSource: string(sourceTitleBody),
			AttributionComplete: true, Title: "work", URL: "https://github.com/acme/widgets/pull/612",
			EventAt: &merged, CheckedAt: &merged,
			MergeCommitSHA: fmt.Sprintf("%040x", 1612), MergedAt: &merged,
		}); err != nil {
			t.Fatalf("seed head row: %v", err)
		}
		seedMergedPullRequest(t, ctx, pool, "acme/widgets", 612, merged, deployedIssue)
		seedDeployRun(t, ctx, pool, 912, merged.Add(30*time.Minute), completedAt, DeliveryJobConclusionSuccess)
		attributeLinearHistory(t, ctx, pool, "acme/widgets", settings.Production())

		broker := events.NewBroker()
		headTx, err := pool.Begin(ctx)
		if err != nil {
			t.Fatalf("begin head write tx: %v", err)
		}
		defer func() { _ = headTx.Rollback(context.Background()) }()
		movedAt := merged.Add(time.Minute)
		movedIssue := deployedIssue
		if err := store.AsOwner(ctx, headTx, store.OwnerStoresPullRequestHeads, func(tx pgx.Tx) error {
			_, err := upsertPullRequestHeadInTx(ctx, tx, nil, PullRequestHead{
				Repo: "acme/widgets", Number: 612,
				HeadSHA: fmt.Sprintf("%040x", 612), HeadRef: "legion/work", BaseRef: "main",
				State: "merged", IssueKey: &movedIssue, AttributionSource: string(sourceTitleBody),
				AttributionComplete: true, Title: "work", URL: "https://github.com/acme/widgets/pull/612",
				EventAt: &movedAt, CheckedAt: &movedAt,
				MergeCommitSHA: fmt.Sprintf("%040x", 1612), MergedAt: &merged,
			})
			return err
		}); err != nil {
			t.Fatalf("run concurrent head write in tx: %v", err)
		}

		shipped := shippedPullRequest{
			Repo: "acme/widgets", Number: 612, IssueKey: deployedIssue,
			RunID: 912, CompletedAt: completedAt,
		}
		type outcome struct {
			wrote bool
			err   error
		}
		recorderPool, recorderPID := oneConnectionPool(t, pool)
		done := make(chan outcome, 1)
		go func() {
			wrote, err := recordDeployedEvent(ctx, recorderPool, broker, shipped)
			done <- outcome{wrote: wrote, err: err}
		}()

		if early, answeredEarly := storetest.WaitForQueuedBehind(t, headTx, recorderPID, done); answeredEarly {
			t.Fatalf("recordDeployedEvent finished (wrote %v, err %v) while head write held P", early.wrote, early.err)
		}
		if holdsTransactionID(t, pool, recorderPID) {
			t.Fatal("recordDeployedEvent holds a transaction id while waiting behind head write")
		}
		if held := grantedAdvisoryLocks(t, ctx, pool, recorderPID, "ExclusiveLock", "ShareLock"); held != 0 {
			t.Fatalf("recordDeployedEvent holds %d advisory lock(s) while waiting behind head write; want 0", held)
		}

		if err := headTx.Commit(ctx); err != nil {
			t.Fatalf("commit head write: %v", err)
		}
		res := testwait.Receive(t, "recordDeployedEvent to finish after head write commit", done)
		if res.err != nil || !res.wrote {
			t.Fatalf("recordDeployedEvent = (%v, %v), want (true, nil)", res.wrote, res.err)
		}
		requireDeployedEvent(t, ctx, pool, deployedIssue, "acme/widgets", 612, 912, "2024-01-01T02:10:00Z")
	})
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
	for _, repo := range []string{forkRepo, parentRepo} {
		if err := UpsertPullRequest(ctx, pool, DeliveryPullRequest{
			Repo: repo, Number: number, Title: "the work", URL: parentURL(number), Author: "octocat",
		}); err != nil {
			t.Fatalf("seed delivery row for %s: %v", repo, err)
		}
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
		for _, table := range []string{"pull_request_heads", "delivery_pull_requests"} {
			if rowLockedByAnother(t, ctx, pool, `select 1 from `+table+` where repo = $1 and number = $2`, repo, number) {
				t.Fatalf("moveParentRow locked %s row %s#%d before acquiring lower P", table, repo, number)
			}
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

func TestWriteStoredRowsSkipsIssueKeyTriggerOnUnchangedRows(t *testing.T) {
	t.Parallel()
	pool := storetest.Open(t).Pool
	ctx := testwait.Context(t)

	if _, err := pool.Exec(ctx, `
		create table test_issue_key_trigger_hits (repo text not null, number int not null);
		create function test_record_issue_key_trigger() returns trigger language plpgsql as $$
		begin
			insert into test_issue_key_trigger_hits (repo, number) values (new.repo, new.number);
			return null;
		end $$;
		create trigger test_issue_key_update_of
			after update of issue_key on delivery_pull_requests
			for each row execute function test_record_issue_key_trigger();
	`); err != nil {
		t.Fatalf("install test trigger: %v", err)
	}

	issue := seedHeadIssue(t, ctx, pool, 720)
	merged := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	inputs := ownHead("acme/widgets", AttributionInputs{
		TitleKeys:     []string{issue},
		TitleOnlyKeys: []string{issue},
	})

	for number, credited := range map[int]*string{721: &issue, 722: nil} {
		source := sourceNone
		if credited != nil {
			source = sourceTitleBody
		}
		if err := UpsertPullRequestHead(ctx, pool, nil, PullRequestHead{
			Repo: "acme/widgets", Number: number,
			PullRepositoryID: testRepositoryID("acme/widgets"), PullRequestID: testPullRequestID("acme/widgets", number),
			HeadSHA: fmt.Sprintf("%040x", number), HeadRef: "legion/work", BaseRef: "main",
			State: "merged", IssueKey: credited, AttributionSource: string(source), AttributionComplete: true,
			Title: issue + ": the work", URL: fmt.Sprintf("https://github.com/acme/widgets/pull/%d", number), EventAt: &merged, CheckedAt: &merged,
			MergeCommitSHA: fmt.Sprintf("%040x", 1000+number), MergedAt: &merged,
		}); err != nil {
			t.Fatalf("seed head row #%d: %v", number, err)
		}
	}
	if err := UpsertPullRequest(ctx, pool, DeliveryPullRequest{
		Repo: "acme/widgets", Number: 721, Title: issue + ": already attributed",
		URL: "https://github.com/acme/widgets/pull/721", Author: "octocat",
		CreatedAt: &merged, MergedAt: &merged, IssueKey: &issue, Attribution: inputs,
	}); err != nil {
		t.Fatalf("seed unchanged row #721: %v", err)
	}

	if err := UpsertPullRequest(ctx, pool, DeliveryPullRequest{
		Repo: "acme/widgets", Number: 722, Title: issue + ": needs attribution",
		URL: "https://github.com/acme/widgets/pull/722", Author: "octocat",
		CreatedAt: &merged, MergedAt: &merged, IssueKey: nil, Attribution: inputs,
	}); err != nil {
		t.Fatalf("seed changed row #722: %v", err)
	}

	if err := UpsertPullRequestHead(ctx, pool, nil, PullRequestHead{
		Repo: "acme/widgets", Number: 723,
		PullRepositoryID: testRepositoryID("acme/widgets"), PullRequestID: testPullRequestID("acme/widgets", 723),
		HeadSHA: fmt.Sprintf("%040x", 723), HeadRef: "legion/work", BaseRef: "main",
		State: "merged", IssueKey: nil, AttributionSource: string(sourceNone),
		AttributionComplete: true, Title: issue + ": head behind delivery",
		URL: "https://github.com/acme/widgets/pull/723", EventAt: &merged, CheckedAt: &merged,
		MergeCommitSHA: fmt.Sprintf("%040x", 1723), MergedAt: &merged,
	}); err != nil {
		t.Fatalf("seed head row #723: %v", err)
	}
	if err := UpsertPullRequest(ctx, pool, DeliveryPullRequest{
		Repo: "acme/widgets", Number: 723, Title: issue + ": head behind delivery",
		URL: "https://github.com/acme/widgets/pull/723", Author: "octocat",
		CreatedAt: &merged, MergedAt: &merged, IssueKey: &issue, Attribution: inputs,
	}); err != nil {
		t.Fatalf("seed delivery row #723: %v", err)
	}

	if _, err := pool.Exec(ctx, `delete from test_issue_key_trigger_hits`); err != nil {
		t.Fatalf("clear trigger hits: %v", err)
	}

	holder, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin attribution lock holder: %v", err)
	}
	defer func() { _ = holder.Rollback(context.Background()) }()
	if err := lockStoredPullRequestHeads(ctx, holder, []string{"acme/widgets", "acme/widgets"}, []int{722, 723}); err != nil {
		t.Fatalf("hold changed pull request locks: %v", err)
	}
	type outcome struct {
		changed int64
		err     error
	}
	attributorPool, attributorPID := oneConnectionPool(t, pool)
	done := make(chan outcome, 1)
	go func() {
		changed, err := NewAttributor().AttributePullRequests(ctx, attributorPool, events.NewBroker(), 50)
		done <- outcome{changed: changed, err: err}
	}()
	if early, answeredEarly := storetest.WaitForQueuedBehind(t, holder, attributorPID, done); answeredEarly {
		t.Fatalf("AttributePullRequests finished (changed %d, err %v) while P was held", early.changed, early.err)
	}
	if holdsTransactionID(t, pool, attributorPID) {
		t.Fatal("AttributePullRequests holds a transaction id before acquiring all P locks")
	}
	for _, number := range []int{722, 723} {
		if rowLockedByAnother(t, ctx, pool, `select 1 from delivery_pull_requests where repo = 'acme/widgets' and number = $1`, number) {
			t.Fatalf("AttributePullRequests locked delivery row #%d before acquiring P", number)
		}
	}
	if rowLockedByAnother(t, ctx, pool, `select 1 from pull_request_heads where repo = 'acme/widgets' and number = 723`) {
		t.Fatal("AttributePullRequests locked the head before acquiring P")
	}
	if err := holder.Rollback(ctx); err != nil {
		t.Fatalf("release attribution locks: %v", err)
	}
	result := testwait.Receive(t, "AttributePullRequests to finish after P release", done)
	if result.err != nil {
		t.Fatalf("AttributePullRequests: %v", result.err)
	}
	if result.changed != 1 {
		t.Fatalf("AttributePullRequests changed = %d, want 1", result.changed)
	}

	for _, number := range []int{721, 722, 723} {
		var checkedAt *time.Time
		var storedIssue *string
		if err := pool.QueryRow(ctx, `
			select attribution_checked_at, issue_key from delivery_pull_requests
			where repo = 'acme/widgets' and number = $1
		`, number).Scan(&checkedAt, &storedIssue); err != nil {
			t.Fatalf("read delivery row #%d: %v", number, err)
		}
		if checkedAt == nil {
			t.Fatalf("row #%d attribution_checked_at is nil after AttributePullRequests", number)
		}
		if storedIssue == nil || *storedIssue != issue {
			t.Fatalf("row #%d issue_key = %v, want %s", number, storedIssue, issue)
		}
	}

	var headIssue *string
	if err := pool.QueryRow(ctx, `select issue_key from pull_request_heads where repo = 'acme/widgets' and number = 723`).Scan(&headIssue); err != nil {
		t.Fatalf("read head row #723: %v", err)
	}
	if headIssue == nil || *headIssue != issue {
		t.Fatalf("head row #723 issue_key = %v, want %s", headIssue, issue)
	}

	rows, err := pool.Query(ctx, `select number from test_issue_key_trigger_hits order by number`)
	if err != nil {
		t.Fatalf("read trigger hits: %v", err)
	}
	hits, err := pgx.CollectRows(rows, pgx.RowTo[int])
	if err != nil {
		t.Fatalf("collect trigger hits: %v", err)
	}
	if !slices.Equal(hits, []int{722}) {
		t.Fatalf("UPDATE OF issue_key trigger fired for %v, want only [722]", hits)
	}
}

func TestDeliveryPullRequestStoreWritersAcquirePullRequestLockBeforeRowLock(t *testing.T) {
	t.Parallel()
	const repo = "acme/widgets"
	merged := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)

	for _, tc := range []struct {
		name   string
		number int
		prep   func(t *testing.T, ctx context.Context, pool *store.Pool, number int)
		write  func(ctx context.Context, pool *store.Pool, number int, listed time.Time, issue string) error
		verify func(t *testing.T, ctx context.Context, pool *store.Pool, number int, issue string)
	}{
		{
			name:   "DeletePullRequest",
			number: 731,
			write: func(ctx context.Context, pool *store.Pool, number int, _ time.Time, _ string) error {
				_, err := DeletePullRequest(ctx, pool, DeliverySettings{}, repo, number, time.Now().Add(time.Hour))
				return err
			},
			verify: func(t *testing.T, ctx context.Context, pool *store.Pool, number int, _ string) {
				var count int
				if err := pool.QueryRow(ctx, `select count(*) from delivery_pull_requests where repo = $1 and number = $2`, repo, number).Scan(&count); err != nil {
					t.Fatalf("count deleted row: %v", err)
				}
				if count != 0 {
					t.Fatalf("row still present after DeletePullRequest")
				}
			},
		},
		{
			name:   "StoreAttributionInputs",
			number: 732,
			write: func(ctx context.Context, pool *store.Pool, number int, listed time.Time, issue string) error {
				headRepo := repo
				return StoreAttributionInputs(ctx, pool, repo, number, listed, AttributionInputs{
					TitleKeys:     []string{issue},
					BranchKeys:    []string{issue},
					TitleOnlyKeys: []string{issue},
					HeadRepo:      &headRepo,
				}, []string{"sess-1"})
			},
			verify: func(t *testing.T, ctx context.Context, pool *store.Pool, number int, issue string) {
				var branchKeys []string
				if err := pool.QueryRow(ctx, `select attribution_branch_keys from delivery_pull_requests where repo = $1 and number = $2`, repo, number).Scan(&branchKeys); err != nil {
					t.Fatalf("read branch keys: %v", err)
				}
				if !slices.Equal(branchKeys, []string{issue}) {
					t.Fatalf("attribution_branch_keys = %v, want [%s]", branchKeys, issue)
				}
			},
		},
		{
			name:   "StoreGoneAttributionInputs",
			number: 733,
			prep: func(t *testing.T, ctx context.Context, pool *store.Pool, number int) {
				if err := ForgetAttributionInputs(ctx, pool, repo, number); err != nil {
					t.Fatalf("mark inputs stale: %v", err)
				}
			},
			write: func(ctx context.Context, pool *store.Pool, number int, listed time.Time, issue string) error {
				headRepo := repo
				return StoreGoneAttributionInputs(ctx, pool, repo, number, listed, AttributionInputs{
					TitleKeys:     []string{issue},
					TitleOnlyKeys: []string{issue},
					HeadRepo:      &headRepo,
				}, nil)
			},
			verify: func(t *testing.T, ctx context.Context, pool *store.Pool, number int, _ string) {
				var goneSince *time.Time
				if err := pool.QueryRow(ctx, `select attribution_gone_since from delivery_pull_requests where repo = $1 and number = $2`, repo, number).Scan(&goneSince); err != nil {
					t.Fatalf("read attribution_gone_since: %v", err)
				}
				if goneSince == nil {
					t.Fatal("attribution_gone_since is nil after StoreGoneAttributionInputs")
				}
			},
		},
		{
			name:   "ForgetAttributionInputs",
			number: 734,
			write: func(ctx context.Context, pool *store.Pool, number int, _ time.Time, _ string) error {
				return ForgetAttributionInputs(ctx, pool, repo, number)
			},
			verify: func(t *testing.T, ctx context.Context, pool *store.Pool, number int, _ string) {
				var stale bool
				if err := pool.QueryRow(ctx, `select attribution_inputs_stale from delivery_pull_requests where repo = $1 and number = $2`, repo, number).Scan(&stale); err != nil {
					t.Fatalf("read attribution_inputs_stale: %v", err)
				}
				if !stale {
					t.Fatal("attribution_inputs_stale is false after ForgetAttributionInputs")
				}
			},
		},
		{
			name:   "UpsertPullRequest",
			number: 735,
			write: func(ctx context.Context, pool *store.Pool, number int, _ time.Time, issue string) error {
				return UpsertPullRequest(ctx, pool, DeliveryPullRequest{
					Repo: repo, Number: number, Title: issue + ": retitled",
					URL: fmt.Sprintf("https://github.com/%s/pull/%d", repo, number), Author: "octocat",
					CreatedAt: &merged, MergedAt: &merged, IssueKey: &issue,
					Attribution: ownHead(repo, AttributionInputs{TitleKeys: []string{issue}, TitleOnlyKeys: []string{issue}}),
				})
			},
			verify: func(t *testing.T, ctx context.Context, pool *store.Pool, number int, issue string) {
				var title string
				if err := pool.QueryRow(ctx, `select title from delivery_pull_requests where repo = $1 and number = $2`, repo, number).Scan(&title); err != nil {
					t.Fatalf("read title: %v", err)
				}
				if title != issue+": retitled" {
					t.Fatalf("title = %q, want %q", title, issue+": retitled")
				}
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := storetest.Open(t).Pool
			ctx := testwait.Context(t)
			issue := seedHeadIssue(t, ctx, pool, tc.number)
			if err := UpsertPullRequest(ctx, pool, DeliveryPullRequest{
				Repo: repo, Number: tc.number, Title: issue + ": seeded",
				URL: fmt.Sprintf("https://github.com/%s/pull/%d", repo, tc.number), Author: "octocat",
				CreatedAt: &merged, MergedAt: &merged, IssueKey: &issue,
				Attribution: ownHead(repo, AttributionInputs{TitleKeys: []string{issue}, TitleOnlyKeys: []string{issue}}),
			}); err != nil {
				t.Fatalf("seed row #%d: %v", tc.number, err)
			}
			if tc.prep != nil {
				tc.prep(t, ctx, pool, tc.number)
			}
			var listed time.Time
			if err := pool.QueryRow(ctx, `select updated_at from delivery_pull_requests where repo = $1 and number = $2`, repo, tc.number).Scan(&listed); err != nil {
				t.Fatalf("read listed updated_at: %v", err)
			}

			holder, err := pool.Begin(ctx)
			if err != nil {
				t.Fatalf("begin holder tx: %v", err)
			}
			defer func() { _ = holder.Rollback(context.Background()) }()
			if err := lockHeadLinkReadOf(ctx, holder, repo, tc.number); err != nil {
				t.Fatalf("hold P: %v", err)
			}

			writerPool, writerPID := oneConnectionPool(t, pool)
			done := make(chan error, 1)
			go func() {
				done <- tc.write(ctx, writerPool, tc.number, listed, issue)
			}()

			if early, answeredEarly := storetest.WaitForQueuedBehind(t, holder, writerPID, done); answeredEarly {
				t.Fatalf("%s finished (%v) while P was held", tc.name, early)
			}
			if holdsTransactionID(t, pool, writerPID) {
				t.Fatalf("%s holds a transaction id while waiting on P", tc.name)
			}
			if rowLockedByAnother(t, ctx, pool, `select 1 from delivery_pull_requests where repo = $1 and number = $2`, repo, tc.number) {
				t.Fatalf("%s locked the delivery_pull_requests row before acquiring P", tc.name)
			}

			if err := holder.Rollback(ctx); err != nil {
				t.Fatalf("release P: %v", err)
			}
			if err := testwait.Receive(t, tc.name+" to finish after P release", done); err != nil {
				t.Fatalf("%s: %v", tc.name, err)
			}
			tc.verify(t, ctx, pool, tc.number, issue)
		})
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
