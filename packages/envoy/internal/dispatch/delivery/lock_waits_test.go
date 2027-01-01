package delivery

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The delivery lock helpers wait past the role's default statement_timeout and restore it
// before the transaction continues. The head upsert takes both a shared repository lock and
// a pull request head lock. Head writers share the repository lock, and a default-branch
// write takes it exclusively. A park waits behind the pull request head lock the upsert holds.
//
//nolint:paralleltest // it runs every statement under the 200 ms role default storetest.RequireLockWaitsPastTheRolesDefault sets, a wall-clock bound parallel tests' load could push past.
func TestTheDeliveryWritersLocksWaitPastTheRolesDefault(t *testing.T) {
	database := storetest.Open(t)
	drains := recordDrainTransactions(t, t.Context(), database.Pool)
	const repo = "example/wait"
	if _, err := database.Pool.Exec(t.Context(), `
		insert into pull_request_window_facts (repo, number, head_sha) values ('example/wait', 7, 'head-7')`); err != nil {
		t.Fatalf("seed the facts row the facts lock holds: %v", err)
	}
	if _, err := database.Pool.Exec(t.Context(), `
		insert into pull_request_heads (repo, number, head_sha, base_ref, state, attribution_source,
			checked_at, attribution_rule, attribution_complete, read_inputs_digest)
		values ('example/wait', 7, 'head-7', 'main', 'open', 'commit_message', now(), $1, true, 'kept-inputs')`,
		AttributionRuleVersion); err != nil {
		t.Fatalf("seed the head row whose read is kept: %v", err)
	}
	for _, statement := range []string{
		`insert into pull_request_heads (repo, number, head_sha, state) values ('example/wait', 9, 'head-9', 'merged')`,
		`insert into delivery_pull_requests (repo, number, title, url, author, merged_at)
			values ('example/wait', 9, 'Waited for', 'https://github.com/example/wait/pull/9', 'octocat', now())`,
		`insert into pull_request_items (repo, number) values ('example/wait', 9) on conflict do nothing`,
		`insert into delivery_runs (repo, run_id, kind, pr_number, head_sha, head_commit_at, started_at, url)
			values ('example/wait', 90, 'pr_checks', 9, 'head-9', now(), now(), 'https://github.com/example/wait/actions/runs/90')`,
		`insert into merge_window_merge_groups (repo, head_sha, head_ref, base_sha) values ('example/wait', 'group-9', 'gh-readonly-queue/main/pr-9-base', 'base')`,
		`insert into merge_bot_stagings (repo, id, group_id, base_sha, members, commits, sha, ended_at)
			values ('example/wait', gen_random_uuid(), gen_random_uuid(), 'base', '[{"number":9,"lower":[]}]', '[]', 'staging-9', now())`,
	} {
		if _, err := database.Pool.Exec(t.Context(), statement); err != nil {
			t.Fatalf("seed the rows that a write of a delivery locks: %v", err)
		}
	}
	heldRow := func(table, column string, value any) func(context.Context, pgx.Tx) error {
		return func(ctx context.Context, tx pgx.Tx) error {
			held, err := tx.Exec(ctx, `select 1 from `+table+` where repo = 'example/wait' and `+column+` = $1 for update`, value)
			if err == nil && held.RowsAffected() != 1 {
				err = fmt.Errorf("the test holds %d rows of %s, want 1", held.RowsAffected(), table)
			}
			return err
		}
	}
	pullRequestRows := func(ctx context.Context, tx pgx.Tx) error {
		return lockPullRequestRows(ctx, tx, PullRequestKey{Repo: "example/wait", Number: 9})
	}
	deploys := func(ctx context.Context, tx pgx.Tx) error {
		return lockDeployProgram(ctx, tx, "example/wait", "renderer")
	}
	checkedProgramSet := func(ctx context.Context, tx pgx.Tx) error {
		return LockCheckedDeploys(ctx, tx, "example/wait", nil)
	}
	checkedPrograms := func(ctx context.Context, tx pgx.Tx) error {
		return LockCheckedDeploys(ctx, tx, "example/wait", []string{"renderer"})
	}
	changes := func(ctx context.Context, tx pgx.Tx) error {
		batch := &pgx.Batch{}
		var locks advisorystore.Batch
		queueLockChanges(batch, &locks)
		return locks.Send(ctx, tx, batch).Close()
	}
	headLinkRead := func(ctx context.Context, tx pgx.Tx) error { return lockHeadLinkReadOf(ctx, tx, "example/wait", 7) }
	headUpsert := func(ctx context.Context, tx pgx.Tx) error {
		_, err := upsertPullRequestHeadInTx(ctx, tx, nil, PullRequestHead{
			Repo: repo, Number: 8, HeadSHA: "head-8", HeadRef: "work", BaseRef: "main", State: "open",
		})
		return err
	}
	repositoryHeadWrites := func(ctx context.Context, tx pgx.Tx) error {
		return LockRepositoryHeadWrites(ctx, tx, []string{repo})
	}
	exclusiveRepositoryLock := func(ctx context.Context, tx pgx.Tx) error {
		return store.LockAdvisory(ctx, tx, store.AdvisoryLock{Key: repositoryBranchLockKey, Arg: repo})
	}
	parks := func(ctx context.Context, tx pgx.Tx) error {
		return lockParkableLinkReadsOf(ctx, tx, "example/wait", []int64{7, 8})
	}
	storedHeads := func(ctx context.Context, tx pgx.Tx) error {
		return lockStoredPullRequestHeads(ctx, tx, []string{"example/wait"}, []int{7})
	}
	facts := func(ctx context.Context, tx pgx.Tx) error {
		return lockWindowFacts(ctx, tx, "example/wait", 7)
	}
	windowBase := func(ctx context.Context, tx pgx.Tx) error {
		return lockWindowBase(ctx, tx, "example/wait")
	}
	readinessChecks := func(ctx context.Context, tx pgx.Tx) error {
		return lockReadinessChecks(ctx, tx, "example/wait", "head-7")
	}
	readinessPolicy := func(ctx context.Context, tx pgx.Tx) error {
		return lockReadinessPolicy(ctx, tx, "example/wait")
	}
	readinessPolicyRead := func(ctx context.Context, tx pgx.Tx) error {
		return lockReadinessPolicyShared(ctx, tx, "example/wait")
	}
	keptHead := func(ctx context.Context, tx pgx.Tx) error {
		stored, err := readKeptHead(ctx, tx, "example/wait", 7, "head-7", "main", keptRead{digest: "kept-inputs"})
		if err != nil {
			return err
		}
		if stored == nil || stored.issueKey != nil || stored.source != "commit_message" || !stored.complete || stored.checkedAt == nil {
			return fmt.Errorf("the kept head read = %+v, want its complete commit attribution with no issue and a read time", stored)
		}
		return nil
	}
	storetest.RequireLockWaitsPastTheRolesDefault(t, database, []storetest.LockWait{
		{Name: "a program's deploys (lockDeployProgram)", Hold: deploys, Wait: deploys},
		{Name: "a close's check of a repository's deploys behind a deploy write (LockCheckedDeploys)", Hold: deploys, Wait: checkedProgramSet},
		{Name: "a close's check of a program's deploys behind its deploy write (LockCheckedDeploys)", Hold: deploys, Wait: checkedPrograms},
		{Name: "the session groups (lockSessionGroups)", Hold: lockSessionGroups, Wait: lockSessionGroups},
		{Name: "the change log (queueLockChanges)", Hold: changes, Wait: changes},
		{Name: "a pull request's link read (lockHeadLinkReadOf)", Hold: headLinkRead, Wait: headLinkRead},
		{Name: "a pull request's head upsert (upsertPullRequestHeadInTx)", Hold: exclusiveRepositoryLock, Wait: headUpsert},
		{Name: "a repository's head writers (LockRepositoryHeadWrites)", Hold: exclusiveRepositoryLock, Wait: repositoryHeadWrites},
		{Name: "the park's link reads behind a head write (lockParkableLinkReadsOf)", Hold: headUpsert, Wait: parks},
		{Name: "the stored pull requests' heads (lockStoredPullRequestHeads)", Hold: storedHeads, Wait: storedHeads},
		{Name: "a pull request's facts row behind a settlement (lockWindowFacts)", Hold: facts, Wait: facts},
		{Name: "a repository's merge-window base (lockWindowBase)", Hold: windowBase, Wait: windowBase},
		{Name: "a commit's readiness check runs (lockReadinessChecks)", Hold: readinessChecks, Wait: readinessChecks},
		{Name: "a repository's readiness policy (lockReadinessPolicy)", Hold: readinessPolicy, Wait: readinessPolicy},
		{Name: "a readiness read behind a policy write (lockReadinessPolicyShared)", Hold: readinessPolicy, Wait: readinessPolicyRead},
		{Name: "a delivery's commit (lockPullRequestRows)", Hold: heldRow("pull_request_item_heads", "number", 9), Wait: pullRequestRows},
		{Name: "a delivery's head (lockPullRequestRows)", Hold: heldRow("pull_request_heads", "number", 9), Wait: pullRequestRows},
		{Name: "a delivery's item (lockPullRequestRows)", Hold: heldRow("pull_request_items", "number", 9), Wait: pullRequestRows},
		{Name: "a delivery's merge group (lockPullRequestRows)", Hold: heldRow("merge_window_merge_groups", "head_sha", "group-9"), Wait: pullRequestRows},
		{Name: "a delivery's staging (lockPullRequestRows)", Hold: heldRow("merge_bot_stagings", "sha", "staging-9"), Wait: pullRequestRows},
		{Name: "a delivery's run (lockPullRequestRows)", Hold: heldRow("delivery_runs", "run_id", 90), Wait: pullRequestRows},
		{Name: "a delivery (lockPullRequestRows)", Hold: heldRow("delivery_pull_requests", "number", 9), Wait: pullRequestRows},
		{Name: "a pull request's kept attribution (readKeptHead)", Hold: keptHead, Wait: keptHead},
	})
	t.Run("a repository's default-branch write (writeRepositoryBranch)", func(t *testing.T) {
		requireRepositoryBranchWriteWait(t, database.Pool, repo)
	})
	t.Run("the move of the pending changes (DrainPending)", func(t *testing.T) {
		requireDrainWait(t, database.Pool, changes, drains)
	})
}

func requireDrainWait(t *testing.T, pool *store.Pool, hold func(context.Context, pgx.Tx) error, drains func() []drainTransaction) {
	t.Helper()
	ctx := t.Context()
	drainer, pid := oneConnectionPool(t, pool)
	if before := storetest.StatementTimeoutIn(t, drainer, "before the drain"); before != storetest.LockWaitRoleDefault {
		t.Fatalf("the drain starts at statement_timeout %s, want %s", before, storetest.LockWaitRoleDefault)
	}
	recordPending(t, ctx, pool, "WARMED", 1)
	for {
		_, err := DrainPending(ctx, drainer)
		if err == nil {
			break
		}
		if !store.ReadSQLState(err).Is(pgerrcode.QueryCanceled) {
			t.Fatalf("warm the drain's connection: %v", err)
		}
	}
	drains()
	recordPending(t, ctx, pool, "WAITED", 1)
	holder, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer rollbackOnItsOwnContext(ctx, holder)
	if err := hold(ctx, holder); err != nil {
		t.Fatalf("hold the change log's lock: %v", err)
	}
	drained := make(chan error, 1)
	go func() {
		_, err := DrainPending(ctx, drainer)
		drained <- err
	}()
	if err, early := storetest.WaitForQueuedBehind(t, holder, pid, drained); early {
		t.Fatalf("the drain answered %v before it queued behind the change log's lock", err)
	}
	storetest.HoldPastTheDefault(t)
	if err := holder.Commit(ctx); err != nil {
		t.Fatalf("release the change log's lock: %v", err)
	}
	if err := testwait.Receive(t, "the drain that waited past the role default", drained); err != nil {
		t.Fatalf("the drain answered %v after the change log's lock was released, want nil", err)
	}
	if moves := drains(); len(moves) != 1 || moves[0].moved != 1 || moves[0].bound != storetest.LockWaitRoleDefault.String() {
		t.Fatalf("the moves after the wait = %+v, want one of 1 change under the role default %s", moves, storetest.LockWaitRoleDefault)
	}
}

func requireRepositoryBranchWriteWait(t *testing.T, pool *store.Pool, repo string) {
	t.Helper()
	ctx := t.Context()
	writer, pid := oneConnectionPool(t, pool)
	if before := storetest.StatementTimeoutIn(t, writer, "before the branch write"); before != storetest.LockWaitRoleDefault {
		t.Fatalf("the branch writer starts at statement_timeout %s, want %s", before, storetest.LockWaitRoleDefault)
	}
	write := func(readAt time.Time) error {
		var timeout string
		if err := writeRepositoryBranch(ctx, writer, nil, repo, "main", readAt, func(ctx context.Context, tx pgx.Tx) (bool, error) {
			return false, tx.QueryRow(ctx, `show statement_timeout`).Scan(&timeout)
		}); err != nil {
			return err
		}
		if want := storetest.LockWaitRoleDefault.String(); timeout != want {
			return fmt.Errorf("statement_timeout after the branch lock = %q, want %q", timeout, want)
		}
		return nil
	}
	if err := write(time.Unix(1, 0)); err != nil {
		t.Fatalf("warm the branch writer's connection: %v", err)
	}
	holder, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer rollbackOnItsOwnContext(ctx, holder)
	if err := LockRepositoryHeadWrites(ctx, holder, []string{repo}); err != nil {
		t.Fatalf("hold the shared repository lock: %v", err)
	}
	written := make(chan error, 1)
	go func() { written <- write(time.Unix(2, 0)) }()
	if err, early := storetest.WaitForQueuedBehind(t, holder, pid, written); early {
		t.Fatalf("the branch write answered %v before it queued behind the shared repository lock", err)
	}
	storetest.HoldPastTheDefault(t)
	if err := holder.Commit(ctx); err != nil {
		t.Fatalf("release the shared repository lock: %v", err)
	}
	if err := testwait.Receive(t, "the branch write that waited past the role default", written); err != nil {
		t.Fatalf("the branch write answered %v after the shared lock was released, want nil", err)
	}
}

func TestKeptHeadReadsRestoreTheBoundAndRejectOtherInputs(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := t.Context()
	if _, err := database.Pool.Exec(ctx, `
		with kept as (insert into projects (key, name, default_assignee) values ('KEPT', 'KEPT', 'alice') returning key)
		insert into issues (key, project_key, number, title, status, created_by, rank)
		select 'KEPT-1', key, 1, 'KEPT-1', 'todo', '{"kind":"system","id":"delivery-test"}', 'U' from kept`); err != nil {
		t.Fatalf("seed issue KEPT-1: %v", err)
	}
	seedProjectRepository(t, ctx, database.Pool, "KEPT", "Kept attribution", "example/kept")
	seedProjectRepositoryID(t, ctx, database.Pool, "KEPT", "example/kept", 31)
	if _, err := database.Pool.Exec(ctx, `
		insert into pull_request_heads (repo, number, head_sha, base_ref, state, issue_key, attribution_source,
			checked_at, attribution_rule, attribution_complete, read_inputs_digest, pull_request_id)
		values
			('example/kept', 7, 'head-7', 'main', 'open', null, 'commit_message', now(), $1, true, 'kept-inputs', 707),
			('example/kept', 8, 'head-7', 'main', 'open', 'KEPT-1', 'commit_message', now(), $1, true, 'kept-inputs', null)`,
		AttributionRuleVersion); err != nil {
		t.Fatalf("seed the complete head attribution: %v", err)
	}
	tx := storetest.BoundedTransaction(t, database, 3*time.Second)
	for _, reader := range []struct {
		name string
		read func(number int, head string, kept keptRead) (*keptAttribution, error)
		q    storetest.RowQuerier
	}{
		{name: "pool", q: database.Pool, read: func(number int, head string, kept keptRead) (*keptAttribution, error) {
			return readKeptHeadAlone(ctx, database.Pool, "example/kept", number, head, "main", kept)
		}},
		{name: "transaction", q: tx, read: func(number int, head string, kept keptRead) (*keptAttribution, error) {
			return readKeptHead(ctx, tx, "example/kept", number, head, "main", kept)
		}},
	} {
		t.Run(reader.name, func(t *testing.T) {
			before := storetest.StatementTimeoutIn(t, reader.q, "before the kept head reads")
			for _, input := range []struct {
				name, head, digest string
				number             int
				heldID, pullID     int64
				want               bool
				wantIssue          string
			}{
				{name: "matching inputs", number: 7, head: "head-7", digest: "kept-inputs", want: true},
				{name: "matching pull ID", number: 7, head: "head-7", digest: "kept-inputs", pullID: 707, want: true},
				{name: "mismatched pull ID", number: 7, head: "head-7", digest: "kept-inputs", pullID: 808},
				{name: "another head", number: 7, head: "head-8", digest: "kept-inputs"},
				{name: "another digest", number: 7, head: "head-7", digest: "other-inputs"},
				{name: "credited matching repository ID", number: 8, head: "head-7", digest: "kept-inputs", heldID: 31, pullID: 808, want: true, wantIssue: "KEPT-1"},
				{name: "credited mismatched repository ID", number: 8, head: "head-7", digest: "kept-inputs", heldID: 32},
				{name: "credited unknown repository ID", number: 8, head: "head-7", digest: "kept-inputs"},
			} {
				t.Run(input.name, func(t *testing.T) {
					stored, err := reader.read(input.number, input.head, keptRead{digest: input.digest, heldID: input.heldID, pullID: input.pullID})
					if err != nil {
						t.Fatalf("read the kept attribution: %v", err)
					}
					if (stored != nil) != input.want {
						t.Fatalf("the kept attribution = %+v, want present %v", stored, input.want)
					}
					if stored != nil {
						if input.wantIssue == "" && stored.issueKey != nil || input.wantIssue != "" && (stored.issueKey == nil || *stored.issueKey != input.wantIssue) {
							t.Errorf("the kept attribution = %+v, want issue %q and no issue pointer when empty", stored, input.wantIssue)
						}
						if stored.source != "commit_message" || !stored.complete || stored.checkedAt == nil {
							t.Errorf("the kept attribution = %+v, want the complete commit attribution and a read time", stored)
						}
					}
					if after := storetest.StatementTimeoutIn(t, reader.q, "after the kept head read"); after != before {
						t.Errorf("statement_timeout after the read = %s, want the preceding %s", after, before)
					}
				})
			}
		})
	}
}
