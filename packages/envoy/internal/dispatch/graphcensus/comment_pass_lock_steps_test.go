package graphcensus

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/lockstep"
)

// TestTheCommentPassTakesTheStoreLockOrder is the comment pass's half of the check c-lock-order
// for its two store writers beside the comment batch, which TestEveryBackfillBatchTakesTheStoreLockOrder
// proves: refs.RestateOwnerMoves, which the pass runs in restateOwnerMoveBatch, and
// fillDirectPostParties, each a store write call site the register the code-rule analyzer
// storewriters holds lists.
//
// Each subtest seeds what one arm writes from, then holds, each in a transaction of its own, a row
// of every step the arm takes and a row of every step it does not take, runs the arm alone on a
// connection of its own, and follows it through the holds (followTheRun): the arm must never queue
// behind a step's row it does not take, must take every step it does take, and must take them as
// the invariants on markInboxReadThreads have them (lockstep.RequireTheStoreLockOrder). The subtest
// then reads what the arm wrote, so the run it followed is the one that committed.
func TestTheCommentPassTakesTheStoreLockOrder(t *testing.T) {
	t.Run("restateOwnerMoveBatch takes no owner lock and no comments row for a post on no issue, then the post's node row", requireTheOwnerMoveLockOrder)
	t.Run("fillDirectPostParties takes no owner lock and no comments row, then the node row and the parties tuple", requireTheDirectPartiesFillLockOrder)
}

// restateOwnerMovesRun is the comment pass's owner-move arm alone, as a run followTheRun follows.
func restateOwnerMovesRun(ctx context.Context, database *store.Store) (BackfillReport, error) {
	_, _, err := restateMovedOwners(ctx, database, nil)
	return BackfillReport{}, err
}

// fillDirectPostPartiesRun is the comment pass's walk of the direct posts alone, as a run
// followTheRun follows.
func fillDirectPostPartiesRun(ctx context.Context, database *store.Store) (BackfillReport, error) {
	_, err := fillDirectPostParties(ctx, database)
	return BackfillReport{}, err
}

// requireTheOwnerMoveLockOrder holds restateOwnerMoveBatch to its steps over a carried post to a
// role whose owner the mirror's trigger moved: the post has no issue and no document, so the lock
// it stands under is its own comments row (refs.LockCommentOwners), which the batch takes first,
// and then the node row it restates. The parties it states carry the sentinel, which gives the
// tuple no repeat key a hold can stand on, so the node row is the one store step held. An issue's
// owner lock is held beside them, which the batch must never queue behind.
func requireTheOwnerMoveLockOrder(t *testing.T) {
	writes := newAddressingWrites(t)
	database := writes.database
	ctx := context.Background()
	alice := model.Actor{Kind: "user", ID: "alice"}
	writes.createIssue(t, "CENS-1", 1, "U", alice)
	role, holder := "role:reviewer", "ses_lock_holder"
	post := movedPost{
		id: "33333333-3333-4333-8333-0000000000c1", author: alice,
		createdAt: time.Date(2026, 12, 3, 9, 0, 0, 0, time.UTC), carriedRole: &role,
	}
	writeMovedPost(t, database, post)
	if pass, err := WriteOwedObjectNodes(ctx, database, 0); err != nil || pass.More {
		t.Fatalf("state the post's node with its role's parties: %+v, %v", pass, err)
	}
	if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		for _, statement := range []struct {
			sql  string
			args []any
		}{
			{`select set_config('dispatch.mirroring', 'on', true)`, nil},
			{`update comments set direct_session_id = $1 where id = $2::uuid`, []any{holder, post.id}},
			{`insert into comment_owner_moves (comment_id, moved_at) values ($1::uuid, $2)`, []any{post.id, post.createdAt.Add(time.Hour)}},
		} {
			if _, err := tx.Exec(ctx, statement.sql, statement.args...); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("move the post's owner as the mirror's trigger moves it: %v", err)
	}

	owner := lockstep.HoldOwner(t, database, &lockstep.Hold{Name: "issue CENS-1's owner lock", Step: lockstep.StepOwner},
		store.IssueOwner("CENS-1"))
	row := lockstep.HoldRow(t, database, &lockstep.Hold{
		Name: "the post's comments row, the lock it stands under", Step: lockstep.StepOwner, Taken: true,
		Statement: "select 1 from comments",
	}, `select 1 from comments where id = $1::uuid for no key update`, post.id)
	nodeRow := lockstep.HoldRow(t, database, &lockstep.Hold{
		Name: "the post's node row", Step: lockstep.StepNode, Taken: true, Kind: graphstore.KindComment, ID: post.id,
	}, `select 1 from graph_nodes where kind = $1 and id = $2 for no key update`, graphstore.KindComment, post.id)

	followTheRun(t, database, "restateOwnerMoveBatch", restateOwnerMovesRun, []*lockstep.Hold{owner, row, nodeRow})

	requireCommentScope(t, database, post.id, "the post whose owner moved", "", "person:alice", "session:"+holder)
}

// requireTheDirectPartiesFillLockOrder holds fillDirectPostParties to its steps over a direct post
// whose node a build before this one stated with no parties, caused by its message's event: the
// walk takes no owner lock and no lock of the comments row, then the node row (FillScopes' lock in
// ascending order) and the parties tuple, under the node's own cause, which gives the tuple a
// repeat key a hold stands on. An issue's owner lock is held beside them, which the walk must
// never queue behind.
func requireTheDirectPartiesFillLockOrder(t *testing.T) {
	writes := newAddressingWrites(t)
	database := writes.database
	alice := model.Actor{Kind: "user", ID: "alice"}
	writes.createIssue(t, "CENS-1", 1, "U", alice)
	session := "ses_lock_direct"
	target := "session:" + session
	post := movedPost{
		id: "33333333-3333-4333-8333-0000000000c2", author: alice,
		createdAt: time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC), directSession: &session,
	}
	created := writeMovedPostWithEvent(t, writes, post, "message.created", &target)
	writePartylessCommentNode(t, database, post.id, alice, post.createdAt, created)

	owner := lockstep.HoldOwner(t, database, &lockstep.Hold{Name: "issue CENS-1's owner lock", Step: lockstep.StepOwner},
		store.IssueOwner("CENS-1"))
	row := lockstep.HoldRow(t, database, &lockstep.Hold{Name: "the post's comments row", Step: lockstep.StepProjection},
		`select 1 from comments where id = $1::uuid for no key update`, post.id)
	nodeRow := lockstep.HoldRow(t, database, &lockstep.Hold{
		Name: "the post's node row", Step: lockstep.StepNode, Taken: true, Kind: graphstore.KindComment, ID: post.id,
		Statement: "select 1 from graph_nodes held",
	}, `select 1 from graph_nodes where kind = $1 and id = $2 for no key update`, graphstore.KindComment, post.id)
	tuple := holdWrite(t, database, &lockstep.Hold{
		Name: "the post's parties tuple", Step: lockstep.StepTuple, Taken: true,
		Statement: "with filled as (",
	}, nil, []graphstore.Tuple{{
		FromKind: graphstore.KindComment, FromID: post.id, Kind: graphstore.AttributeParties,
		ToKind: graphstore.KindValue, ToID: "person:alice " + target,
		At: post.createdAt, Who: alice, SourceEvent: created, Asserted: true,
	}})

	followTheRun(t, database, "fillDirectPostParties", fillDirectPostPartiesRun, []*lockstep.Hold{owner, row, nodeRow, tuple})

	requireCommentScope(t, database, post.id, "the direct post whose node held no parties", "", "person:alice", target)
}
