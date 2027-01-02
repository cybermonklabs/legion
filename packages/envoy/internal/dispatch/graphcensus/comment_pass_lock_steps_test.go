package graphcensus

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/facts"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/lockstep"
)

// TestTheCommentPassTakesTheStoreLockOrder is the check c-lock-order of the comment pass's two store
// writers, writeCommentBatch and fillDirectPostParties, both store write call sites the register the
// code-rule analyzer storewriters holds lists.
//
// Each subtest seeds what its arm writes from, then holds, each in a transaction of its own, a row
// of every step the arm takes and a row of a step it does not take, runs the arm alone on a
// connection of its own, and follows it through the holds (followTheRun): the arm must never queue
// behind a step's row it does not take, must take every step it does take, and must take them as
// the invariants on markInboxReadThreads have them (lockstep.RequireTheStoreLockOrder). The subtest
// then reads what the arm wrote, so the run it followed is the one that committed.
func TestTheCommentPassTakesTheStoreLockOrder(t *testing.T) {
	t.Run("writeCommentBatch takes its comments' owner rows, then every node row ascending, then the tuple append and the comments rows", requireTheCommentBatchLockOrder)
	t.Run("fillDirectPostParties takes no owner lock and no comments row, then the node row and the parties tuple", requireTheDirectPartiesFillLockOrder)
}

func requireTheCommentBatchLockOrder(t *testing.T) {
	ctx := context.Background()
	writes := newAddressingWrites(t)
	database := writes.database
	facts.LetRowsDiffer(t, database.Pool)
	alice := model.Actor{Kind: "user", ID: "alice"}
	writes.createIssue(t, "CENS-1", 1, "U", alice)

	session := model.Actor{Kind: "session", ID: "ses_lock_steps"}
	zed := model.Actor{Kind: "user", ID: "zed"}
	amy := model.Actor{Kind: "user", ID: "amy"}
	type seededComment struct {
		id    string
		by    model.Actor
		event int64
	}
	comments := []*seededComment{
		{id: "00000000-0000-4000-8000-000000000c01", by: session},
		{id: "00000000-0000-4000-8000-000000000c02", by: zed},
		{id: "00000000-0000-4000-8000-000000000c03", by: amy},
	}
	for _, seeded := range comments {
		seeded.event = writes.write(t, func(ctx context.Context, tx pgx.Tx) (model.Event, error) {
			author, err := json.Marshal(seeded.by)
			if err != nil {
				return model.Event{}, err
			}
			comment := model.Comment{ID: seeded.id, IssueKey: new("CENS-1"), Author: seeded.by, Body: "Written before the store existed."}
			if err := tx.QueryRow(ctx, `
				insert into comments (id, issue_key, author, body) values ($1::uuid, $2, $3, $4) returning created_at
			`, comment.ID, comment.IssueKey, author, comment.Body).Scan(&comment.CreatedAt); err != nil {
				return model.Event{}, err
			}
			comment.Mentions, comment.Deliveries = []model.Mention{}, []model.CommentDelivery{}
			return model.Event{
				IssueKey: new("CENS-1"), Type: "comment.created", Actor: seeded.by,
				Payload: model.CommentEventPayload{Comment: comment},
			}, nil
		}).ID
	}
	c1, c2, c3 := comments[0], comments[1], comments[2]
	now := time.Now()
	commentNode := func(id string) graphstore.Node {
		return graphstore.Node{
			Type: graphstore.TypeComment, ID: id,
			Visibility: graphstore.VisibilityProject, State: graphstore.StateLive,
			MadeAt: now, MadeBy: censusWriter, SourceEvent: graphstore.NoEvent,
		}
	}
	nodeHold := func(name, kind, id string, node graphstore.Node) *lockstep.Hold {
		return holdWrite(t, database, &lockstep.Hold{
			Name: name, Step: lockstep.StepNode, Taken: true, Kind: kind, ID: id,
			Statement: "insert into graph_nodes (",
		}, []graphstore.Node{node}, nil)
	}

	owner := lockstep.HoldOwner(t, database, &lockstep.Hold{
		Name: "issue CENS-1's owner lock", Step: lockstep.StepOwner, Taken: true,
		Statement: lockstep.OwnerLockStatement,
		Unlocked:  []string{"graph_nodes", "graph_tuples"},
	}, store.IssueOwner("CENS-1"))
	project := lockstep.HoldRow(t, database, &lockstep.Hold{Name: "project CENS's row", Step: lockstep.StepEvent},
		`select 1 from projects where key = $1 for update`, "CENS")
	firstComment := nodeHold("comment c1's node row", graphstore.KindComment, c1.id, commentNode(c1.id))
	secondComment := nodeHold("comment c2's node row", graphstore.KindComment, c2.id, commentNode(c2.id))
	amyNode := nodeHold("person amy's node row", graphstore.KindPerson, "amy",
		graphstore.PersonNode("amy", censusWriter, now, graphstore.NoEvent))
	zedNode := nodeHold("person zed's node row", graphstore.KindPerson, "zed",
		graphstore.PersonNode("zed", censusWriter, now, graphstore.NoEvent))
	sessionNode := nodeHold("session ses_lock_steps's node row", graphstore.KindSession, session.ID,
		graphstore.SessionNode(session.ID, censusWriter, now, graphstore.NoEvent))
	state := holdWrite(t, database, &lockstep.Hold{
		Name: "comment c1's state tuple", Step: lockstep.StepTuple, Taken: true,
		Statement: "with written as (",
	}, nil, []graphstore.Tuple{{
		FromKind: graphstore.KindComment, FromID: c1.id, Attribute: graphstore.AttributeState, ToKind: graphstore.KindValue, ToID: graphstore.StateLive,
		At: now, Who: c1.by, SourceEvent: c1.event, Asserted: true,
	}})
	amyAuthored := holdWrite(t, database, &lockstep.Hold{
		Name: "comment c3's authored_by tuple", Step: lockstep.StepTuple, Taken: true,
		Statement: "with written as (",
	}, nil, []graphstore.Tuple{{
		FromKind: graphstore.KindComment, FromID: c3.id, Kind: graphstore.LinkAuthoredBy, ToKind: graphstore.KindPerson, ToID: "amy",
		At: now, Who: c3.by, SourceEvent: c3.event, Asserted: true,
	}})
	row := lockstep.HoldRow(t, database, &lockstep.Hold{
		Name: "comment c1's comments row", Step: lockstep.StepProjection, Taken: true, Names: firstComment,
		Statement: "update comments c set node_kind",
	}, `select 1 from comments where id = $1::uuid for no key update`, c1.id)

	var written int64
	followTheRun(t, database, "writeCommentBatch", func(ctx context.Context, database *store.Store) error {
		var err error
		written, _, err = writeCommentRows(ctx, database, 0, time.Minute)
		return err
	}, []*lockstep.Hold{owner, project, firstComment, secondComment, amyNode, zedNode, sessionNode, state, amyAuthored, row})

	for _, seeded := range comments {
		authorKind, authorID, _ := graphstore.AuthorOf(seeded.by)
		var nodeKind, nodeAddress *string
		var authored int64
		if err := database.Pool.QueryRow(ctx, `
			select c.node_kind, c.node_address,
			       (select count(*) from graph_tuples
			        where from_kind = $2 and from_id = c.id::text and kind = $3 and to_kind = $4 and to_id = $5
			          and source_event = $6 and asserted)
			from comments c where c.id = $1::uuid
		`, seeded.id, graphstore.KindComment, graphstore.TupleAuthoredBy, authorKind, authorID, seeded.event).Scan(
			&nodeKind, &nodeAddress, &authored); err != nil {
			t.Fatalf("read comment %s back: %v", seeded.id, err)
		}
		if nodeKind == nil || *nodeKind != graphstore.KindComment || nodeAddress == nil || *nodeAddress != seeded.id || authored != 1 {
			t.Errorf("comment %s names (%v, %v) and has %d authored_by tuple(s) to %s %s, want (%s, %s) and one: the run the test followed is not one that committed",
				seeded.id, nodeKind, nodeAddress, authored, authorKind, authorID, graphstore.KindComment, seeded.id)
		}
	}
	if written != 3 {
		t.Errorf("the batch wrote %d comments, want 3", written)
	}
}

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
		FromKind: graphstore.KindComment, FromID: post.id, Attribute: graphstore.AttributeParties,
		ToKind: graphstore.KindValue, ToID: "person:alice " + target,
		At: post.createdAt, Who: alice, SourceEvent: created, Asserted: true,
	}})

	followTheRun(t, database, "fillDirectPostParties", func(ctx context.Context, database *store.Store) error {
		_, err := fillDirectPostParties(ctx, database)
		return err
	}, []*lockstep.Hold{owner, row, nodeRow, tuple})

	requireCommentScope(t, database, post.id, "the direct post whose node held no parties", "", "person:alice", target)
}

func holdWrite(t *testing.T, database *store.Store, hold *lockstep.Hold, nodes []graphstore.Node, tuples []graphstore.Tuple) *lockstep.Hold {
	t.Helper()
	lockstep.Begin(t, database, hold)
	if err := graphstore.Write(context.Background(), hold.Tx, nodes, tuples); err != nil {
		t.Fatalf("hold %s: %v", hold.Name, err)
	}
	return hold
}

func followTheRun(t *testing.T, database *store.Store, batch string, run func(context.Context, *store.Store) error, holds []*lockstep.Hold) {
	t.Helper()
	const application = "comment-pass-under-test"
	single := storetest.SingleConnectionNamed(t, database, application)
	done := make(chan error, 1)
	go func() { done <- run(context.Background(), single) }()
	pid := storetest.LockWaitingBackend(t, database, application, done)
	lockstep.Follow(t, database, batch, pid, done, holds)
}
