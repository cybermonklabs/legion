package graphstore

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// Each lock-only statement of the store's writers waits for its holder past the role's default
// statement_timeout and gives its transaction back the bound in force before
// (store.ExecLockWait, store.ExecLockWaitTag, store.WriteBatch.QueueLockWait, and a lens kind's
// lock as every take of the advisory lock registry that waits, advisorystore's lockwait.go): a
// writer ahead holds the lock through its whole transaction
// (storetest.RequireLockWaitsPastTheRolesDefault).
// The nodes are one issue node, one interaction node and one lens node the test writes first:
//   - the scope fill's lock of the nodes whose scope it fills (FillScopes, lockScopeNodes);
//   - a run's interaction node (LockInteraction), which frames and the sweep take first;
//   - the node whose pointer a retarget moves (planRetarget), which then reads the node's
//     pointers and answers ErrPointerNotHeld for the issue node, which holds none;
//   - the lenses whose kind a write states (lockLenses), which the write's pointer check takes
//     before it reads their kinds;
//   - a lens kind's id (AddLensKind), held as another add of that id holds it.
//
//nolint:paralleltest // it runs every statement under the 200 ms role default storetest.RequireLockWaitsPastTheRolesDefault sets, a wall-clock bound parallel tests' load could push past.
func TestTheWritersLockWaitsPastTheRolesDefault(t *testing.T) {
	ctx := context.Background()
	database := storetest.Open(t)
	alice := model.Actor{Kind: "user", ID: "alice"}
	at := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	node := IssueNode("WAIT-1", "WAIT", alice, at)
	writeNode(t, ctx, database, node)
	run := uuid.NewString()
	writeNode(t, ctx, database, Node{
		Kind: KindInteraction, ID: run, Supertag: KindInteraction,
		Visibility: VisibilityProject, State: StateLive, MadeAt: at, MadeBy: alice, SourceEvent: NoEvent,
	})
	lens := uuid.NewString()
	writeNode(t, ctx, database, Node{
		Kind: KindLens, ID: lens, Supertag: KindLens,
		Visibility: VisibilityProject, State: StateLive, Project: "WAIT", MadeAt: at, MadeBy: alice, SourceEvent: NoEvent,
	})
	scope := func(ctx context.Context, tx pgx.Tx) error {
		return store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
			lockScopeNodes(b, []string{node.Kind}, []string{node.ID})
			return nil
		})
	}
	interaction := func(ctx context.Context, tx pgx.Tx) error {
		held, err := LockInteraction(ctx, tx, run)
		if err == nil && !held {
			err = errors.New("the store held no interaction node of the run to take")
		}
		return err
	}
	holdIssueNode := func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, NodeRowLockSQL, node.Kind, node.ID)
		return err
	}
	retarget := func(ctx context.Context, tx pgx.Tx) error {
		pointer := Tuple{FromKind: node.Kind, FromID: node.ID, Kind: TupleTriggeredBy, ToKind: KindIssue, ToID: "WAIT-2"}
		if _, err := planRetarget(ctx, tx, pointer, KindIssue, "WAIT-3"); !errors.Is(err, ErrPointerNotHeld) {
			return err
		}
		return nil
	}
	lenses := func(ctx context.Context, tx pgx.Tx) error {
		return store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
			lockLenses(b, []string{lens})
			return nil
		})
	}
	kind := LensKind{ID: "wait-lens", Words: "A lens the lock-wait test adds.", Source: "lock_waits_test.go", Reference: "TestTheWritersLockWaitsPastTheRolesDefault"}
	holdLensKind := func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `select pg_advisory_xact_lock(hashtext('lens-kind:' || $1))`, kind.ID)
		return err
	}
	addLensKind := func(ctx context.Context, tx pgx.Tx) error {
		_, err := AddLensKind(ctx, tx, kind, at)
		return err
	}
	storetest.RequireLockWaitsPastTheRolesDefault(t, database, []storetest.LockWait{
		{Name: "the nodes whose scope the fill fills (lockScopeNodes)", Hold: scope, Wait: scope},
		{Name: "a run's interaction node (LockInteraction)", Hold: interaction, Wait: interaction},
		{Name: "the node whose pointer a retarget moves (planRetarget)", Hold: holdIssueNode, Wait: retarget},
		{Name: "the lenses whose kind a write states (lockLenses)", Hold: lenses, Wait: lenses},
		{Name: "a lens kind's id (AddLensKind)", Hold: holdLensKind, Wait: addLensKind},
	})
}
