//go:build testhooks

package dependencies_test

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/advisorystore"
)

const (
	deploymentHeld     = "the deployment"
	deploymentHeldMode = "ShareLock"
)

func dependencyLocksOf(t *testing.T, database *store.Store, backend uint32) map[string]string {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select case classid
			when $2::int::oid then 'the tree of ' || coalesce((select string_agg(key, ' or ') from issues where hashtext(key)::oid = objid), objid::text)
			when hashtext('dispatch-issue-dependencies-deployment')::oid then $3
			when hashtext('dispatch-issue-dependencies')::oid then 'a project'
			when hashtext('dispatch-delivery-evidence-deployment')::oid then 'the delivery evidence, which no write takes'
			else 'the lock class ' || classid end, mode
		from pg_locks
		where pid = $1 and granted and locktype = 'advisory' and objsubid = 2 and classid in
			($2::int::oid, hashtext('dispatch-issue-dependencies-deployment')::oid, hashtext('dispatch-issue-dependencies')::oid, hashtext('dispatch-delivery-evidence-deployment')::oid)`,
		backend, advisorystore.DependencyTreeLockNamespace, deploymentHeld)
	if err != nil {
		t.Fatal(err)
	}
	held := map[string]string{}
	var name, mode string
	if _, err := pgx.ForEachRow(rows, []any{&name, &mode}, func() error { held[name] = mode; return nil }); err != nil {
		t.Fatalf("read the dependency locks of backend %d: %v", backend, err)
	}
	return held
}

func (roles dependencyRoles) rootOf(role string) string {
	roles.t.Helper()
	root := roles.key(role)
	if chain := roles.rig.cross.Chain(root); len(chain) > 0 {
		root = chain[len(chain)-1]
	}
	return root
}

func (kind dependencyKind) locks(roles dependencyRoles) map[string]string {
	roles.t.Helper()
	want := map[string]string{}
	for _, role := range kind.shared {
		want["the tree of "+roles.rootOf(role)] = "ShareLock"
	}
	for _, role := range kind.exclusive {
		want["the tree of "+roles.rootOf(role)] = "ExclusiveLock"
	}
	for _, role := range kind.ownKeys {
		want["the tree of "+roles.key(role)] = "ExclusiveLock"
	}
	if !kind.noDeploymentLock {
		want[deploymentHeld] = deploymentHeldMode
	}
	return want
}

//nolint:paralleltest // The rig turns on the process-wide writer of qualified plan needs.
func TestEachDependencyWriteHoldsTheTreesOfItsRow(t *testing.T) {
	sideBySide(t, dependencyKinds(), kindName, func(t *testing.T, rig *dependencyRig, i int, kind dependencyKind) {
		roles := kind.seed(t, rig, fmt.Sprintf("HELD%d", i+1))
		want, before := kind.locks(roles), rig.graph(t)
		t.Run("witnessed", func(t *testing.T) {
			if !kind.noDeploymentLock {
				apitest.InstallDependencyWitness(t, rig.Database)
			}
			write := start(t, rig.Handler, kind.request(roles), appendsEvent)
			if held := dependencyLocksOf(t, rig.Database, write.arrives(t)); !maps.Equal(held, want) {
				t.Errorf("%s holds\n%v\nwant\n%v", kind.name, held, want)
			}
			if answer := write.answers(t); answer.Code/100 != 2 {
				t.Errorf("%s answered %d %s", kind.name, answer.Code, answer.Body)
			}
			for _, sent := range write.sent.beforeTrees {
				if sent.canWait() && !sent.noted {
					t.Errorf("%s is not noted as a dependency write at its statement: %s", kind.name, sent.sql)
				}
			}
		})
		if changed := rig.graph(t) != before; changed == kind.keepsGraph {
			t.Errorf("%s changed the wait graph: %t, want %t", kind.name, changed, !kind.keepsGraph)
		}
	})
	t.Run("a close on checks whose tree another write holds", aCloseRepeatsWhileItsTreeIsHeld)
}

//nolint:paralleltest // The rig turns on the process-wide writer of qualified plan needs.
func TestACloseLocksTheOwnersOfClosedIssuesThatWaitOnIt(t *testing.T) {
	rig := newDependencyRig(t)
	roles := planting("issue", "waiter").then(func(roles dependencyRoles) {
		roles.waits("waiter", "issue")
		roles.set("waiter", `status = 'done', closed_at = now()`)
	})(t, rig, "WAITER")
	holder := hold(t, rig.Database, func(ctx context.Context, tx pgx.Tx) error {
		return store.LockOwner(ctx, tx, store.IssueOwner(roles.key("waiter")))
	})
	write := start(t, rig.Handler, patching("v2", "issue", map[string]any{"status": "done"})(roles), nil)
	write.waitsBehind(t, rig.Database, holder)
	holder.release(t)
	apitest.WantStatus(t, "the close", write.answers(t), http.StatusOK)
}

//nolint:paralleltest // The rig turns on the process-wide writer of qualified plan needs.
func TestAStateWriteHoldsTheTreeOfAnIssueThatClosesWhileItWaits(t *testing.T) {
	rig := newDependencyRig(t)
	roles := planting("issue")(t, rig, "MOVED")
	closing := hold(t, rig.Database, func(ctx context.Context, tx pgx.Tx) error {
		if err := store.LockOwner(ctx, tx, store.IssueOwner(roles.key("issue"))); err != nil {
			return err
		}
		return statement(`update issues set `+closedIssue+` where key = $1`, roles.key("issue"))(ctx, tx)
	})
	write := start(t, rig.Handler, putting("issue", map[string]any{"state": "in_progress"})(roles), appendsEvent)
	write.waitsBehind(t, rig.Database, closing)
	if err := closing.tx.Commit(t.Context()); err != nil {
		t.Fatalf("close the issue: %v", err)
	}
	want := dependencyKind{exclusive: []string{"issue"}}.locks(roles)
	if held := dependencyLocksOf(t, rig.Database, write.arrives(t)); !maps.Equal(held, want) {
		t.Errorf("the state write that reopens the issue holds\n%v\nwant\n%v", held, want)
	}
	apitest.WantStatus(t, "the state write", write.answers(t), http.StatusOK)
}
