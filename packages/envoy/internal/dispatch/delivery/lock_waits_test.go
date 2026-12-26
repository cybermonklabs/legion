package delivery

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// Each lock a delivery request writer takes waits for its holder past the role's default
// statement_timeout and gives its transaction back the bound in force before (store.ExecLockWait,
// store.QueueLockWait): the deploy, the group write, the drain, the intake line, the head write,
// the write of a merged head's kept CI runs, a settlement holding a pull request's facts row
// ahead, a base move's mark of a repository's merge-window base, a readiness write of a commit's
// check runs, or a write of a repository's readiness policy holds it to its commit, and a
// readiness read waits behind that policy write (storetest.RequireLockWaitsPastTheRolesDefault).
// The park takes the link read's lock of each pull request it parks, the same lock a head write
// of that pull request takes, so a park waits behind a head write.
//
//nolint:paralleltest // it runs every statement under the 200 ms role default storetest.RequireLockWaitsPastTheRolesDefault sets, a wall-clock bound parallel tests' load could push past.
func TestTheDeliveryWritersLocksWaitPastTheRolesDefault(t *testing.T) {
	database := storetest.Open(t)
	if _, err := database.Pool.Exec(t.Context(), `
		insert into pull_request_window_facts (repo, number, head_sha) values ('example/wait', 7, 'head-7')`); err != nil {
		t.Fatalf("seed the facts row the facts lock holds: %v", err)
	}
	if _, err := database.Pool.Exec(t.Context(), `
		insert into agent_sessions (id, person) values ('lock-wait-session', 'alice');
		insert into delivery_session_groups (id, name, created_by, updated_by)
		values ('00000000-0000-4000-8000-000000000975', 'Lock wait group',
			'{"kind":"system","id":"lock-wait"}', '{"kind":"system","id":"lock-wait"}');
		insert into delivery_session_group_members (session_id, group_id)
		values ('lock-wait-session', '00000000-0000-4000-8000-000000000975');
	`); err != nil {
		t.Fatalf("seed the session group lock targets: %v", err)
	}
	sessionParent := func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `select id from agent_sessions where id = 'lock-wait-session' for update`)
		return err
	}
	sessionParents := func(ctx context.Context, tx pgx.Tx) error {
		return lockSessionGroupSessions(ctx, tx, []string{"lock-wait-session"})
	}
	groupRow := func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `select id from delivery_session_groups
			where id = '00000000-0000-4000-8000-000000000975' for update`)
		return err
	}
	memberRow := func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `select session_id from delivery_session_group_members
			where session_id = 'lock-wait-session' for update`)
		return err
	}
	currentGroup := func(ctx context.Context, tx pgx.Tx) error {
		_, err := lockCurrentSessionGroup(ctx, tx, "00000000-0000-4000-8000-000000000975", nil)
		return err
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
	storetest.RequireLockWaitsPastTheRolesDefault(t, database, []storetest.LockWait{
		{Name: "a program's deploys (lockDeployProgram)", Hold: deploys, Wait: deploys},
		{Name: "the session groups (lockSessionGroups)", Hold: lockSessionGroups, Wait: lockSessionGroups},
		{Name: "the canonical group session (lockSessionGroupSessions)", Hold: sessionParent, Wait: sessionParents},
		{Name: "the group metadata (lockCurrentSessionGroup)", Hold: groupRow, Wait: currentGroup},
		{Name: "the complete group membership (lockCurrentSessionGroup)", Hold: memberRow, Wait: currentGroup},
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
	})
}
