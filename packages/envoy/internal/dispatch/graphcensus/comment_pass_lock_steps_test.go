package graphcensus

import (
	"context"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/lockstep"
)

// TestTheCommentPassTakesTheStoreLockOrder is the comment pass's half of the check c-lock-order
// for its store writer beside the comment batch, which TestEveryBackfillBatchTakesTheStoreLockOrder
// proves: fillDirectPostParties, a store write call site the register the code-rule analyzer
// storewriters holds lists.
//
// The subtest seeds what the arm writes from, then holds, each in a transaction of its own, a row
// of every step the arm takes and a row of every step it does not take, runs the arm alone on a
// connection of its own, and follows it through the holds (followTheRun): the arm must never queue
// behind a step's row it does not take, must take every step it does take, and must take them as
// the invariants on markInboxReadThreads have them (lockstep.RequireTheStoreLockOrder). The subtest
// then reads what the arm wrote, so the run it followed is the one that committed.
func TestTheCommentPassTakesTheStoreLockOrder(t *testing.T) {
	t.Run("fillDirectPostParties takes no owner lock and no comments row, then the node row and the parties tuple", requireTheDirectPartiesFillLockOrder)
}

// fillDirectPostPartiesRun is the comment pass's walk of the direct posts alone, as a run
// followTheRun follows.
func fillDirectPostPartiesRun(ctx context.Context, database *store.Store) (BackfillReport, error) {
	_, err := fillDirectPostParties(ctx, database)
	return BackfillReport{}, err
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
