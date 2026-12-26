package delivery

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

//nolint:paralleltest // it runs every statement under the 200 ms role default storetest.RequireLockWaitsPastTheRolesDefault sets, a wall-clock bound parallel tests' load could push past.
func TestTheDeliveryWritersLocksWaitPastTheRolesDefault(t *testing.T) {
	database := storetest.Open(t)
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
	deploys := func(ctx context.Context, tx pgx.Tx) error {
		return lockDeployProgram(ctx, tx, "example/wait", "renderer")
	}
	changes := func(ctx context.Context, tx pgx.Tx) error {
		batch := &pgx.Batch{}
		queueLockChanges(batch)
		return tx.SendBatch(ctx, batch).Close()
	}
	headLinkRead := func(ctx context.Context, tx pgx.Tx) error { return lockHeadLinkReadOf(ctx, tx, "example/wait", 7) }
	parks := func(ctx context.Context, tx pgx.Tx) error {
		return lockParkableLinkReadsOf(ctx, tx, "example/wait", []int64{7, 8})
	}
	mergedHeadCI := func(ctx context.Context, tx pgx.Tx) error {
		return lockMergedHeadCI(ctx, tx, "example/wait", "0123456789abcdef0123456789abcdef01234567")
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
		{Name: "the session groups (lockSessionGroups)", Hold: lockSessionGroups, Wait: lockSessionGroups},
		{Name: "the change log (queueLockChanges)", Hold: changes, Wait: changes},
		{Name: "a pull request's link read (lockHeadLinkReadOf)", Hold: headLinkRead, Wait: headLinkRead},
		{Name: "the park's link reads behind a head write (lockParkableLinkReadsOf)", Hold: headLinkRead, Wait: parks},
		{Name: "a merged head's kept CI runs (lockMergedHeadCI)", Hold: mergedHeadCI, Wait: mergedHeadCI},
		{Name: "the stored pull requests' heads (lockStoredPullRequestHeads)", Hold: storedHeads, Wait: storedHeads},
		{Name: "a pull request's facts row behind a settlement (lockWindowFacts)", Hold: facts, Wait: facts},
		{Name: "a repository's merge-window base (lockWindowBase)", Hold: windowBase, Wait: windowBase},
		{Name: "a commit's readiness check runs (lockReadinessChecks)", Hold: readinessChecks, Wait: readinessChecks},
		{Name: "a repository's readiness policy (lockReadinessPolicy)", Hold: readinessPolicy, Wait: readinessPolicy},
		{Name: "a readiness read behind a policy write (lockReadinessPolicyShared)", Hold: readinessPolicy, Wait: readinessPolicyRead},
		{Name: "a pull request's kept attribution (readKeptHead)", Hold: keptHead, Wait: keptHead},
	})
}

func TestKeptHeadReadsRestoreTheBoundAndRejectOtherInputs(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := t.Context()
	if _, err := database.Pool.Exec(ctx, `
		insert into pull_request_heads (repo, number, head_sha, base_ref, state, attribution_source,
			checked_at, attribution_rule, attribution_complete, read_inputs_digest)
		values ('example/kept', 7, 'head-7', 'main', 'open', 'commit_message', now(), $1, true, 'kept-inputs')`,
		AttributionRuleVersion); err != nil {
		t.Fatalf("seed the complete head attribution: %v", err)
	}
	tx := storetest.BoundedTransaction(t, database, 3*time.Second)
	for _, reader := range []struct {
		name string
		db   store.LockWaiter
		q    storetest.RowQuerier
	}{
		{name: "pool", db: database.Pool, q: database.Pool},
		{name: "transaction", db: tx, q: tx},
	} {
		t.Run(reader.name, func(t *testing.T) {
			before := storetest.StatementTimeoutIn(t, reader.q, "before the kept head reads")
			for _, input := range []struct {
				name, head, digest string
				want               bool
			}{
				{name: "matching inputs", head: "head-7", digest: "kept-inputs", want: true},
				{name: "another head", head: "head-8", digest: "kept-inputs"},
				{name: "another digest", head: "head-7", digest: "other-inputs"},
			} {
				t.Run(input.name, func(t *testing.T) {
					stored, err := readKeptHead(ctx, reader.db, "example/kept", 7, input.head, "main", keptRead{digest: input.digest})
					if err != nil {
						t.Fatalf("read the kept attribution: %v", err)
					}
					if (stored != nil) != input.want {
						t.Fatalf("the kept attribution = %+v, want present %v", stored, input.want)
					}
					if stored != nil && (stored.issueKey != nil || stored.source != "commit_message" || !stored.complete || stored.checkedAt == nil) {
						t.Errorf("the kept attribution = %+v, want the complete commit attribution with no issue and a read time", stored)
					}
					if after := storetest.StatementTimeoutIn(t, reader.q, "after the kept head read"); after != before {
						t.Errorf("statement_timeout after the read = %s, want the preceding %s", after, before)
					}
				})
			}
		})
	}
}
