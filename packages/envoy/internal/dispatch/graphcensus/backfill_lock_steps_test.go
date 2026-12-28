package graphcensus

import (
	"context"
	"encoding/json"
	"io"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/lockstep"
)

func TestEveryBackfillBatchTakesTheStoreLockOrder(t *testing.T) {
	t.Run("writeBlockRefBatch takes the owner row, the fence, its block_refs rows, then the tuple append, and no node row", requireTheBlockRefBatchLockOrder)
	t.Run("writeCommentBatch takes its comments' owner rows, then every node row ascending, then the tuple append and the comments rows", requireTheCommentBatchLockOrder)
	t.Run("writeRoleBatch takes no owner row, then its node rows ascending and the part_of tuple", requireTheRoleBatchLockOrder)
	t.Run("writeSessionBatch takes no owner row, then its node rows ascending", requireTheSessionBatchLockOrder)
	t.Run("writeObjectBatch takes its documents' owner locks in ascending owner key, then each run's node rows ascending and its tuples, and no event", requireTheObjectBatchLockOrder)
	t.Run("writeScopeBatch over block nodes takes the owner lock, the fence, then the node rows ascending and the project tuple, and no projection row", requireTheBlockScopeBatchLockOrder)
	t.Run("writeScopeBatch over a comment node takes no owner lock and no fence, then the node row and the project tuple", requireTheCommentScopeBatchLockOrder)
	t.Run("writeOwedRun takes no owner row, then the run's going_requests row, then its node rows ascending and the tuple append", requireTheOwedRunLockOrder)
	t.Run("writeRunFrames takes no owner row and no run row, then the run's interaction node row and the tuple append", requireTheRunFramesLockOrder)
	t.Run("writeGoneRun takes no owner row, then the run's interaction node row, which it moves", requireTheGoneRunLockOrder)
	t.Run("writeEndedPreventions takes the checks' owner row, then for key share the node rows its tuples name, ascending, then the tuple append", requireTheEndedPreventionsLockOrder)
}

func requireTheBlockRefBatchLockOrder(t *testing.T) {
	database := storetest.Open(t)
	ctx := context.Background()
	document := seedPreStoreDocument(t, database, "only")
	block := document.refKey + "#only"
	if _, err := Backfill(ctx, database, io.Discard); err != nil {
		t.Fatalf("backfill the block before its reference exists: %v", err)
	}
	const sourceSeq int64 = 9500001
	if _, err := database.Pool.Exec(ctx, `
		insert into block_refs (artifact_id, block_id, from_node, to_kind, to_id, kind, created_version, source_seq)
		values ($1::uuid, 'only', $2, 'issue', 'CORE-1', 'mentions', 1, $3)
	`, document.artifactID, block, sourceSeq); err != nil {
		t.Fatalf("write the block's reference to CORE-1: %v", err)
	}

	owner := lockstep.HoldOwner(t, database, &lockstep.Hold{
		Name: "issue CORE-1's owner lock", Step: lockstep.StepOwner, Taken: true,
		Statement: lockstep.OwnerLockStatement,
		Unlocked:  []string{"document_block_versions", "block_refs", "graph_nodes", "graph_tuples"},
	}, store.IssueOwner("CORE-1"))
	fence := lockstep.HoldRow(t, database, &lockstep.Hold{
		Name: "the document's document_block_versions row", Step: lockstep.StepFence, Taken: true,
		Statement: "select 1 from document_block_versions where artifact_id = $1 for no key update",
		Unlocked:  []string{"block_refs", "graph_nodes", "graph_tuples"},
	}, `select 1 from document_block_versions where artifact_id = $1::uuid for update`, document.artifactID)
	row := lockstep.HoldRow(t, database, &lockstep.Hold{
		Name: "the block_refs row", Step: lockstep.StepHeld, Taken: true,
		Statement: "select r.artifact_id::text, r.block_id, r.kind, r.to_kind, r.to_id from block_refs r",
	}, `select 1 from block_refs where artifact_id = $1::uuid and block_id = 'only' for no key update`, document.artifactID)
	tuple := holdWrite(t, database, &lockstep.Hold{
		Name: "the reference's mentions tuple", Step: lockstep.StepTuple, Taken: true,
		Statement: "insert into graph_tuples (",
	}, nil, []graphstore.Tuple{{
		FromKind: refs.BlockNodeKind, FromID: block, Kind: "mentions", ToKind: "issue", ToID: "CORE-1",
		At: time.Now(), Who: backfillActor, SourceEvent: sourceSeq, Asserted: true,
	}})
	node := lockstep.HoldRow(t, database, &lockstep.Hold{Name: "the block's node row", Step: lockstep.StepNode},
		`select 1 from graph_nodes where kind = $1 and id = $2 for no key update`, refs.BlockNodeKind, block)
	project := lockstep.HoldRow(t, database, &lockstep.Hold{Name: "project CORE's row", Step: lockstep.StepEvent},
		`select 1 from projects where key = $1 for update`, "CORE")

	report := followTheBackfill(t, database, "writeBlockRefBatch", []*lockstep.Hold{owner, fence, row, tuple, node, project})

	var nodeKind, nodeAddress *string
	var tuples int64
	if err := database.Pool.QueryRow(ctx, `
		select r.node_kind, r.node_address,
		       (select count(*) from graph_tuples
		        where from_kind = $2 and from_id = $3 and kind = 'mentions' and to_kind = 'issue'
		          and to_id = 'CORE-1' and source_event = $4 and asserted)
		from block_refs r where r.artifact_id = $1::uuid and r.block_id = 'only'
	`, document.artifactID, refs.BlockNodeKind, block, sourceSeq).Scan(&nodeKind, &nodeAddress, &tuples); err != nil {
		t.Fatalf("read the block reference back: %v", err)
	}
	if nodeKind == nil || *nodeKind != refs.BlockNodeKind || nodeAddress == nil || *nodeAddress != block || tuples != 1 {
		t.Errorf("the block reference names (%v, %v) and has %d mentions tuple(s), want (%s, %s) and one: the run the test followed is not one that committed",
			nodeKind, nodeAddress, tuples, refs.BlockNodeKind, block)
	}
	if done := reportedKind(t, report, "block_ref"); done.Rows != 1 || done.Tuples != 1 || !done.Complete {
		t.Errorf("the backfill reports %#v for block references, want 1 row, 1 tuple and the cutover complete", done)
	}
}

func requireTheCommentBatchLockOrder(t *testing.T) {
	ctx := context.Background()
	writes := newAddressingWrites(t)
	database := writes.database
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
			Kind: graphstore.KindComment, ID: id, Supertag: graphstore.KindComment,
			Visibility: graphstore.VisibilityProject, State: graphstore.StateLive,
			MadeAt: now, MadeBy: backfillActor, SourceEvent: graphstore.NoEvent,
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
		graphstore.PersonNode("amy", backfillActor, now, graphstore.NoEvent))
	zedNode := nodeHold("person zed's node row", graphstore.KindPerson, "zed",
		graphstore.PersonNode("zed", backfillActor, now, graphstore.NoEvent))
	sessionNode := nodeHold("session ses_lock_steps's node row", graphstore.KindSession, session.ID,
		graphstore.SessionNode(session.ID, backfillActor, now, graphstore.NoEvent))
	state := holdWrite(t, database, &lockstep.Hold{
		Name: "comment c1's state tuple", Step: lockstep.StepTuple, Taken: true,
		Statement: "with written as (",
	}, nil, []graphstore.Tuple{{
		FromKind: graphstore.KindComment, FromID: c1.id, Kind: graphstore.AttributeState, ToKind: graphstore.KindValue, ToID: graphstore.StateLive,
		At: now, Who: c1.by, SourceEvent: c1.event, Asserted: true,
	}})
	amyAuthored := holdWrite(t, database, &lockstep.Hold{
		Name: "comment c3's authored_by tuple", Step: lockstep.StepTuple, Taken: true,
		Statement: "with written as (",
	}, nil, []graphstore.Tuple{{
		FromKind: graphstore.KindComment, FromID: c3.id, Kind: graphstore.TupleAuthoredBy, ToKind: graphstore.KindPerson, ToID: "amy",
		At: now, Who: c3.by, SourceEvent: c3.event, Asserted: true,
	}})
	row := lockstep.HoldRow(t, database, &lockstep.Hold{
		Name: "comment c1's comments row", Step: lockstep.StepProjection, Taken: true, Names: firstComment,
		Statement: "update comments c set node_kind",
	}, `select 1 from comments where id = $1::uuid for no key update`, c1.id)

	report := followTheBackfill(t, database, "writeCommentBatch",
		[]*lockstep.Hold{owner, project, firstComment, secondComment, amyNode, zedNode, sessionNode, state, amyAuthored, row})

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
	if done := reportedKind(t, report, graphstore.KindComment); done.Rows != 3 || !done.Complete {
		t.Errorf("the backfill reports %#v for comments, want 3 rows and the cutover complete", done)
	}
}

func requireTheRoleBatchLockOrder(t *testing.T) {
	const role = "lock-steps-role"
	writes := newAddressingWrites(t)
	database := writes.database
	alice := model.Actor{Kind: "user", ID: "alice"}
	writes.createIssue(t, "CENS-1", 1, "U", alice)
	routed := writes.route(t, "CENS-1", role, alice)
	page := graphstore.RolePageID(role)
	if graphstore.KindPage >= graphstore.KindRole {
		t.Fatalf("the page kind %q does not sort below the role kind %q; the test needs the order the batch lists its nodes in and ascending order to disagree",
			graphstore.KindPage, graphstore.KindRole)
	}
	now := time.Now()

	owner := lockstep.HoldOwner(t, database, &lockstep.Hold{Name: "issue CENS-1's owner lock", Step: lockstep.StepOwner},
		store.IssueOwner("CENS-1"))
	project := lockstep.HoldRow(t, database, &lockstep.Hold{Name: "project CENS's row", Step: lockstep.StepEvent},
		`select 1 from projects where key = $1 for update`, "CENS")
	pageNode := holdWrite(t, database, &lockstep.Hold{
		Name: "the role's page's node row", Step: lockstep.StepNode, Taken: true, Kind: graphstore.KindPage, ID: page,
		Statement: "with graph_claims as materialized (",
	}, []graphstore.Node{graphstore.PageNode(page, backfillActor, now, graphstore.NoEvent)}, nil)
	roleNode := holdWrite(t, database, &lockstep.Hold{
		Name: "the role's node row", Step: lockstep.StepNode, Taken: true, Kind: graphstore.KindRole, ID: role,
		Statement: "with graph_claims as materialized (",
	}, []graphstore.Node{graphstore.RoleNode(role, backfillActor, now, graphstore.NoEvent)}, nil)
	partOf := holdWrite(t, database, &lockstep.Hold{
		Name: "the page's part_of tuple", Step: lockstep.StepTuple, Taken: true,
		Statement: "with graph_claims as materialized (",
	}, nil, []graphstore.Tuple{{
		FromKind: graphstore.KindPage, FromID: page, Kind: graphstore.TuplePartOf, ToKind: graphstore.KindRole, ToID: role,
		At: now, Who: backfillActor, SourceEvent: routed.ID, Asserted: true,
	}})

	report := followTheBackfill(t, database, "writeRoleBatch", []*lockstep.Hold{owner, project, pageNode, roleNode, partOf})

	requireBackfilledRole(t, database, role, routed.ID)
	if done := reportedKind(t, report, graphstore.KindRole); done.Rows != 1 || done.Nodes != 2 || !done.Complete {
		t.Errorf("the backfill reports %#v for roles, want 1 row, 2 nodes and every role complete", done)
	}
}

const (
	coreDocumentID = "00000000-0000-4000-8000-0000000000d1"
	acmeDocumentID = "00000000-0000-4000-8000-0000000000d2"
)

func TestTheBlockBatchTakesEveryOwnerRowBeforeAnyFenceRow(t *testing.T) {
	database := storetest.Open(t)
	ctx := context.Background()
	core := seedIssueDocument(t, database, "CORE", coreDocumentID, "Written before the store existed.")
	acme := seedIssueDocument(t, database, "ACME", acmeDocumentID, "Written before the store existed.")
	seedPreStoreBlock(t, database, core, "only")
	seedPreStoreBlock(t, database, acme, "only")

	ownerHold := func(issue string) *lockstep.Hold {
		return lockstep.HoldOwner(t, database, &lockstep.Hold{
			Name: "issue " + issue + "'s owner lock", Step: lockstep.StepOwner, Taken: true, Kind: "issue", ID: issue,
			Statement: lockstep.OwnerLockStatement,
			Unlocked:  []string{"document_block_versions", "document_blocks", "graph_nodes", "graph_tuples"},
		}, store.IssueOwner(issue))
	}
	fenceHold := func(document preStoreDocument) *lockstep.Hold {
		return lockstep.HoldRow(t, database, &lockstep.Hold{
			Name: document.refKey + "'s document_block_versions row", Step: lockstep.StepFence, Taken: true,
			Kind: "document", ID: document.artifactID,
			Statement: "select 1 from document_block_versions where artifact_id = $1 for no key update",
			Unlocked:  []string{"document_blocks", "graph_nodes", "graph_tuples"},
		}, `select 1 from document_block_versions where artifact_id = $1::uuid for update`, document.artifactID)
	}
	holds := []*lockstep.Hold{ownerHold("ACME-1"), ownerHold("CORE-1"), fenceHold(core), fenceHold(acme)}

	report := followTheBackfill(t, database, "writeBlockBatch", holds)

	var named int64
	if err := database.Pool.QueryRow(ctx, `
		select count(*) from document_blocks
		where artifact_id = any($1::uuid[]) and block_id = 'only' and node_kind = $2 and node_address is not null
	`, []string{core.artifactID, acme.artifactID}, refs.BlockNodeKind).Scan(&named); err != nil {
		t.Fatalf("read the two blocks back: %v", err)
	}
	if named != 2 {
		t.Errorf("%d of the two blocks name their node, want both: the run the test followed is not one that committed", named)
	}
	if done := reportedKind(t, report, refs.BlockNodeKind); done.Rows != 2 {
		t.Errorf("the backfill reports %#v for blocks, want 2 rows", done)
	}
}

const (
	coreAskID = "00000000-0000-4000-8000-0000000000a1"
	acmeAskID = "00000000-0000-4000-8000-0000000000a2"
)

const askBatchSession = "session-ask-batch-follower"

func TestTheAskBatchesTakeEveryOwnerRowBeforeTheirRows(t *testing.T) {
	ownerHolds := func(t *testing.T, database *store.Store, unlocked ...string) []*lockstep.Hold {
		var holds []*lockstep.Hold
		for _, issue := range []string{"ACME-1", "CORE-1"} {
			holds = append(holds, lockstep.HoldOwner(t, database, &lockstep.Hold{
				Name: "issue " + issue + "'s owner lock", Step: lockstep.StepOwner, Taken: true, Kind: "issue", ID: issue,
				Statement: lockstep.OwnerLockStatement,
				Unlocked:  unlocked,
			}, store.IssueOwner(issue)))
		}
		return holds
	}
	t.Run("writeAskBatch takes both owner locks ascending, then its asks rows", func(t *testing.T) {
		database := storetest.Open(t)
		seedAskBatchAsks(t, database)
		if _, err := backfillObjectNodes(context.Background(), database); err != nil {
			t.Fatalf("write the nodes of the two asks, whose rows the object pass locks as their sources: %v", err)
		}
		holds := ownerHolds(t, database, "asks", "graph_tuples")
		for _, ask := range []string{coreAskID, acmeAskID} {
			holds = append(holds, lockstep.HoldRow(t, database, &lockstep.Hold{
				Name: "ask " + ask + "'s row", Step: lockstep.StepHeld, Taken: true,
				Statement: "select k.id from asks k",
				Unlocked:  []string{"graph_tuples"},
			}, `select 1 from asks where id = $1::uuid for no key update`, ask))
		}

		report := followTheBackfill(t, database, "writeAskBatch", holds)

		requireNamedNodes(t, database, `select count(*) from asks where id = any($1::uuid[]) and node_kind = 'ask' and node_address = id::text`, "asks")
		if done := reportedKind(t, report, "asks"); done.Rows != 2 {
			t.Errorf("the backfill reports %#v for asks, want 2 rows", done)
		}
	})
	t.Run("writeAskFollowerBatch takes both owner locks ascending, then its ask_followers rows", func(t *testing.T) {
		database := storetest.Open(t)
		seedAskBatchAsks(t, database)
		if _, err := Backfill(context.Background(), database, io.Discard); err != nil {
			t.Fatalf("state the two asks before their followers exist: %v", err)
		}
		for _, ask := range []string{coreAskID, acmeAskID} {
			if _, err := database.Pool.Exec(context.Background(), `
				insert into ask_followers (ask_id, session_id) values ($1::uuid, $2)
			`, ask, askBatchSession); err != nil {
				t.Fatalf("follow ask %s as the release before follows it: %v", ask, err)
			}
		}
		holds := ownerHolds(t, database, "ask_followers", "graph_tuples")
		for _, ask := range []string{coreAskID, acmeAskID} {
			holds = append(holds, lockstep.HoldRow(t, database, &lockstep.Hold{
				Name: "ask " + ask + "'s follower row", Step: lockstep.StepHeld, Taken: true,
				Statement: "select f.ask_id::text, f.session_id, f.since",
				Unlocked:  []string{"graph_tuples"},
			}, `select 1 from ask_followers where ask_id = $1::uuid and session_id = $2 for update`, ask, askBatchSession))
		}

		report := followTheBackfill(t, database, "writeAskFollowerBatch", holds)

		requireNamedNodes(t, database, `select count(*) from ask_followers where ask_id = any($1::uuid[]) and node_kind = 'ask' and node_address = ask_id::text`, "ask_followers")
		if done := reportedKind(t, report, "ask_followers"); done.Rows != 2 {
			t.Errorf("the backfill reports %#v for ask followers, want 2 rows", done)
		}
	})
}

func seedAskBatchAsks(t *testing.T, database *store.Store) {
	t.Helper()
	ctx := context.Background()
	for project, ask := range map[string]string{"CORE": coreAskID, "ACME": acmeAskID} {
		if _, err := database.Pool.Exec(ctx, `
			insert into projects (key, name, default_assignee) values ($1, $1, 'alice')
		`, project); err != nil {
			t.Fatalf("seed project %s: %v", project, err)
		}
		if _, err := database.Pool.Exec(ctx, `
			insert into issues (key, project_key, number, title, created_by, rank)
			values ($1 || '-1', $1, 1, 'One', '{"kind":"user","id":"alice"}', 'U')
		`, project); err != nil {
			t.Fatalf("seed issue %s-1: %v", project, err)
		}
		if _, err := database.Pool.Exec(ctx, `
			insert into asks (id, issue_key, author, question) values ($1::uuid, $2 || '-1', '{"kind":"user","id":"alice"}', 'Ship it?')
		`, ask, project); err != nil {
			t.Fatalf("seed the ask of %s-1: %v", project, err)
		}
	}
}

func requireNamedNodes(t *testing.T, database *store.Store, count, table string) {
	t.Helper()
	var named int64
	if err := database.Pool.QueryRow(context.Background(), count, []string{coreAskID, acmeAskID}).Scan(&named); err != nil {
		t.Fatalf("read the two %s rows back: %v", table, err)
	}
	if named != 2 {
		t.Errorf("%d of the two %s rows name their node, want both: the run the test followed is not one that committed", named, table)
	}
}

func seedIssueDocument(t *testing.T, database *store.Store, project, id, markdown string) preStoreDocument {
	t.Helper()
	ctx := context.Background()
	issue := project + "-1"
	if _, err := database.Pool.Exec(ctx, `
		insert into projects (key, name, default_assignee) values ($1, $1, 'alice')
	`, project); err != nil {
		t.Fatalf("seed project %s: %v", project, err)
	}
	if _, err := database.Pool.Exec(ctx, `
		insert into issues (key, project_key, number, title, created_by, rank)
		values ($1, $2, 1, 'One', '{"kind":"user","id":"alice"}', 'U')
	`, issue, project); err != nil {
		t.Fatalf("seed issue %s: %v", issue, err)
	}
	document := preStoreDocument{artifactID: id}
	if err := database.Pool.QueryRow(ctx, `
		insert into artifacts (id, issue_key, project_key, slug, name, kind, is_primary, created_by)
		values ($1::uuid, $2, $3, 'spec', 'spec.md', 'doc', false, '{"kind":"user","id":"alice"}')
		returning ref_key
	`, id, issue, project).Scan(&document.refKey); err != nil {
		t.Fatalf("create %s's document: %v", issue, err)
	}
	if _, err := database.Pool.Exec(ctx, `
		insert into artifact_versions (artifact_id, number, markdown, authors)
		values ($1::uuid, 1, $2, '[{"kind":"user","id":"alice"}]')
	`, id, markdown); err != nil {
		t.Fatalf("write version 1 of %s: %v", document.refKey, err)
	}
	return document
}

func seedPreStoreBlock(t *testing.T, database *store.Store, document preStoreDocument, blockID string) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), `
		insert into document_blocks (artifact_id, block_id, node_id, type, text_sha256, excerpt, changed_version, changed_at)
		values ($1::uuid, $2, $3, 'paragraph', '', $4, 1, now())
	`, document.artifactID, blockID, document.refKey+"#"+blockID, "Block "+blockID+"."); err != nil {
		t.Fatalf("write block %s of %s: %v", blockID, document.refKey, err)
	}
}

func holdWrite(t *testing.T, database *store.Store, hold *lockstep.Hold, nodes []graphstore.Node, tuples []graphstore.Tuple) *lockstep.Hold {
	t.Helper()
	lockstep.Begin(t, database, hold)
	if err := graphstore.Write(context.Background(), hold.Tx, nodes, tuples); err != nil {
		t.Fatalf("hold %s: %v", hold.Name, err)
	}
	return hold
}

const (
	firstRowSecurityMigration = 20261225163000

	sourceLockRole     = "source-lock-role"
	sourceLockAuthor   = "ses_source_lock_author"
	sourceLockFollower = "ses_source_lock_follower"
)

func seedSourceLockRows(t *testing.T, database *store.Store) (comment string) {
	t.Helper()
	ctx := context.Background()
	seedPreStoreDocument(t, database, "only")
	if _, err := database.Pool.Exec(ctx, `
		insert into issues (key, project_key, number, title, route, created_by, rank)
		values ('CORE-2', 'CORE', 2, 'Routed to a role', $1, '{"kind":"user","id":"alice"}', 'V')
	`, "role:"+sourceLockRole); err != nil {
		t.Fatalf("write the routed issue: %v", err)
	}
	if err := database.Pool.QueryRow(ctx, `
		insert into comments (issue_key, author, body)
		values ('CORE-1', jsonb_build_object('kind', 'session', 'id', $1::text), 'Written before the store existed.') returning id::text
	`, sourceLockAuthor).Scan(&comment); err != nil {
		t.Fatalf("write the comment: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `
		with asked as (
			insert into asks (issue_key, author, question) values ('CORE-1', '{"kind":"user","id":"alice"}', 'Who follows?') returning id
		)
		insert into ask_followers (ask_id, session_id) select id, $1 from asked
	`, sourceLockFollower); err != nil {
		t.Fatalf("write the ask and its follower: %v", err)
	}
	return comment
}

func TestTheBackfillCompletesOnADatabaseFromBeforeTheSourceLocks(t *testing.T) {
	database := openBefore(t, firstRowSecurityMigration)
	seedSourceLockRows(t, database)
	report, err := Backfill(context.Background(), database, io.Discard)
	if err != nil {
		t.Fatalf("backfill a database that has no source-lock function: %v", err)
	}
	for _, kind := range []string{refs.BlockNodeKind, graphstore.KindComment, graphstore.KindRole, graphstore.KindSession, graphstore.KindAsk} {
		if done := reportedKind(t, report, kind); done.Rows == 0 || !done.Complete {
			t.Errorf("the backfill reports %#v for %s, want its rows written and the kind complete", done, kind)
		}
	}
}

func TestTheBackfillTakesTheSourceLocksWhereTheirFunctionIsThere(t *testing.T) {
	database := storetest.Open(t)
	comment := seedSourceLockRows(t, database)
	if _, err := database.Pool.Exec(context.Background(), `insert into agent_sessions (id) values ($1)`, sourceLockFollower); err != nil {
		t.Fatalf("write the follower's session: %v", err)
	}
	followTheBackfill(t, database, "batches", []*lockstep.Hold{
		lockstep.HoldRow(t, database, &lockstep.Hold{
			Name: "the comment's row", Step: lockstep.StepHeld, Taken: true,
			Statement: "select public.dispatch_lock_graph_inputs(",
		}, `select 1 from comments where id = $1::uuid for update`, comment),
		lockstep.HoldRow(t, database, &lockstep.Hold{
			Name: "the follower's session row", Step: lockstep.StepHeld, Taken: true,
			Statement: "with graph_sources_locked as materialized ( select public.dispatch_lock_graph_inputs(",
		}, `select 1 from agent_sessions where id = $1 for update`, sourceLockFollower),
	})
}

func followTheBackfill(t *testing.T, database *store.Store, batch string, holds []*lockstep.Hold) BackfillReport {
	t.Helper()
	return followTheRun(t, database, batch, wholeBackfill, holds)
}

func followTheRun(t *testing.T, database *store.Store, batch string, run backfillRun, holds []*lockstep.Hold) BackfillReport {
	t.Helper()
	pid, answered := startRun(t, database, run)
	done := make(chan error, 1)
	var report BackfillReport
	go func() {
		answer := <-answered
		report = answer.report
		done <- answer.err
	}()
	lockstep.Follow(t, database, "the backfill's "+batch, pid, done, holds)
	return report
}

func reportedKind(t *testing.T, report BackfillReport, kind string) KindBackfill {
	t.Helper()
	for _, done := range report.Kinds {
		if done.Kind == kind {
			return done
		}
	}
	t.Fatalf("the backfill reports no %s kind: %#v", kind, report)
	return KindBackfill{}
}
