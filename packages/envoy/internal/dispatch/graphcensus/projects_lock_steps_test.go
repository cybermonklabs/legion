package graphcensus

import (
	"context"
	"encoding/json"
	"io"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/graphstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/refs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest/lockstep"
)

const zedDocumentID = "00000000-0000-4000-8000-0000000000d3"

func requireTheObjectBatchLockOrder(t *testing.T) {
	database := storetest.Open(t)
	ctx := context.Background()
	alice := model.Actor{Kind: "user", ID: "alice"}
	acme := seedIssueDocument(t, database, "ACME", acmeDocumentID, "Written before the store existed.")
	core := seedIssueDocument(t, database, "CORE", coreDocumentID, "Written before the store existed.")
	if _, err := database.Pool.Exec(ctx, `insert into projects (key, name, default_assignee) values ('ZED', 'Zed', 'alice')`); err != nil {
		t.Fatalf("seed project ZED: %v", err)
	}
	zed := preStoreDocument{artifactID: zedDocumentID}
	if err := database.Pool.QueryRow(ctx, `
		insert into artifacts (id, project_key, slug, name, kind, is_primary, created_by)
		values ($1::uuid, 'ZED', 'notes', 'notes.md', 'doc', false, '{"kind":"user","id":"alice"}')
		returning ref_key
	`, zed.artifactID).Scan(&zed.refKey); err != nil {
		t.Fatalf("create project ZED's document: %v", err)
	}
	now := time.Now()
	if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		return graphstore.Write(ctx, tx, []graphstore.Node{
			graphstore.IssueNode("ACME-1", "ACME", alice, now), graphstore.IssueNode("CORE-1", "CORE", alice, now),
		}, nil)
	}); err != nil {
		t.Fatalf("write the issues' nodes: %v", err)
	}
	acmeCreated := insertIssueEvent(t, database, "ACME-1", 1, "artifact.created",
		map[string]any{"artifact": map[string]any{"id": acme.artifactID}})

	ownerUnlocked := []string{"graph_nodes", "graph_tuples"}
	ownerHold := func(name string, owner store.Owner) *lockstep.Hold {
		return lockstep.HoldOwner(t, database, &lockstep.Hold{
			Name: name, Step: lockstep.StepOwner, Taken: true,
			Statement: lockstep.OwnerLockStatement, Unlocked: ownerUnlocked,
		}, owner)
	}
	issueOwner := func(issue string) *lockstep.Hold {
		return ownerHold("issue "+issue+"'s owner lock", store.IssueOwner(issue))
	}
	zedOwner := ownerHold(zed.refKey+"'s owner lock", store.ArtifactOwner(zed.artifactID))
	nodeHold := func(document preStoreDocument, project string) *lockstep.Hold {
		return holdWrite(t, database, &lockstep.Hold{
			Name: document.refKey + "'s node row", Step: lockstep.StepNode, Taken: true,
			Kind: graphstore.KindArtifact, ID: document.refKey, Statement: "insert into graph_nodes (",
		}, []graphstore.Node{graphstore.ArtifactNode(document.refKey, project, "", backfillActor, now)}, nil)
	}
	state := holdWrite(t, database, &lockstep.Hold{
		Name: acme.refKey + "'s state tuple", Step: lockstep.StepTuple, Taken: true,
		Statement: "with written as (",
	}, nil, []graphstore.Tuple{{
		FromKind: graphstore.KindArtifact, FromID: acme.refKey, Kind: graphstore.AttributeState,
		ToKind: graphstore.KindValue, ToID: graphstore.StateLive,
		At: now, Who: alice, SourceEvent: acmeCreated, Asserted: true,
	}})
	project := lockstep.HoldRow(t, database, &lockstep.Hold{Name: "project CORE's row", Step: lockstep.StepEvent},
		`select 1 from projects where key = $1 for update`, "CORE")

	report := followTheBackfill(t, database, "writeObjectBatch", []*lockstep.Hold{
		issueOwner("CORE-1"), issueOwner("ACME-1"), zedOwner,
		nodeHold(zed, "ZED"), nodeHold(core, "CORE"), nodeHold(acme, "ACME"), state, project,
	})

	for _, want := range []struct {
		document preStoreDocument
		project  string
		cause    int64
	}{{acme, "ACME", acmeCreated}, {core, "CORE", graphstore.NoEvent}, {zed, "ZED", graphstore.NoEvent}} {
		var nodeState string
		var nodeProject *string
		var cause, stated int64
		if err := database.Pool.QueryRow(ctx, `
			select n.state, n.project_key, n.source_event,
			       (select count(*) from graph_tuples t
			        where t.from_kind = n.kind and t.from_id = n.id and t.kind = $3 and t.to_kind = $4
			          and t.to_id = n.state and t.source_event = n.source_event and t.asserted)
			from graph_nodes n where n.kind = $1 and n.id = $2
		`, graphstore.KindArtifact, want.document.refKey, graphstore.AttributeState, graphstore.KindValue).Scan(
			&nodeState, &nodeProject, &cause, &stated); err != nil {
			t.Fatalf("read %s's node back: %v", want.document.refKey, err)
		}
		if nodeState != graphstore.StateLive || nodeProject == nil || *nodeProject != want.project || cause != want.cause || stated != 1 {
			t.Errorf("%s's node is %s in project %v under event %d with %d state tuple(s) under it, want live in %s under %d with one: the run the test followed is not one that committed",
				want.document.refKey, nodeState, nodeProject, cause, stated, want.project, want.cause)
		}
	}
	if done := reportedKind(t, report, graphstore.KindArtifact); done.Rows != 3 || done.Nodes != 3 || done.Tuples != 9 || !done.Complete {
		t.Errorf("the backfill reports %#v for documents, want 3 rows, 3 nodes, 9 tuples (visibility, state and project of each) and the cutover complete", done)
	}
}

func requireTheBlockScopeBatchLockOrder(t *testing.T) {
	database := storetest.Open(t)
	ctx := context.Background()
	document := seedIssueDocument(t, database, "CORE", coreDocumentID, "First.\n\nSecond.\n")
	if _, err := Backfill(ctx, database, io.Discard); err != nil {
		t.Fatalf("backfill the issue and its document before their blocks exist: %v", err)
	}
	alice := model.Actor{Kind: "user", ID: "alice"}
	made := time.Date(2026, 11, 3, 10, 0, 0, 0, time.UTC)
	versioned := insertIssueEvent(t, database, "CORE-1", 1, "artifact.version",
		map[string]any{"artifact_id": document.artifactID, "version": map[string]any{"number": 1}})
	blockIDs := []string{"first", "second"}
	addresses := make([]string, len(blockIDs))
	nodes := make([]graphstore.Node, len(blockIDs))
	memberships := make([]graphstore.Tuple, len(blockIDs))
	for index, blockID := range blockIDs {
		addresses[index] = document.refKey + "#" + blockID
		nodes[index] = graphstore.Node{
			Kind: refs.BlockNodeKind, ID: addresses[index], Supertag: refs.BlockSupertag,
			Visibility: graphstore.VisibilityProject, State: graphstore.StateLive,
			MadeAt: made, MadeBy: alice, SourceEvent: versioned,
		}
		memberships[index] = graphstore.Tuple{
			FromKind: refs.BlockNodeKind, FromID: addresses[index], Kind: refs.TupleInDocument,
			ToKind: graphstore.KindArtifact, ToID: document.refKey,
			At: made, Who: alice, SourceEvent: versioned, Asserted: true,
		}
	}
	if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		if err := graphstore.Write(ctx, tx, nodes, memberships); err != nil {
			return err
		}
		for index, blockID := range blockIDs {
			if _, err := tx.Exec(ctx, `
				insert into document_blocks (artifact_id, block_id, node_id, type, text_sha256, excerpt, changed_version, changed_at, node_kind, node_address)
				values ($1::uuid, $2, $3, 'paragraph', '', $4, 1, $5, $6, $3)
			`, document.artifactID, blockID, addresses[index], "Block "+blockID+".", made, refs.BlockNodeKind); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("seed the block nodes naming no project and the rows that name them: %v", err)
	}

	owner := lockstep.HoldOwner(t, database, &lockstep.Hold{
		Name: "issue CORE-1's owner lock", Step: lockstep.StepOwner, Taken: true,
		Statement: lockstep.OwnerLockStatement,
		Unlocked:  []string{"document_block_versions", "graph_nodes", "graph_tuples"},
	}, store.IssueOwner("CORE-1"))
	fence := lockstep.HoldRow(t, database, &lockstep.Hold{
		Name: "the document's document_block_versions row", Step: lockstep.StepFence, Taken: true,
		Kind: "document", ID: document.artifactID,
		Statement: "select 1 from document_block_versions where artifact_id = $1 for no key update",
		Unlocked:  []string{"graph_nodes", "graph_tuples"},
	}, `select 1 from document_block_versions where artifact_id = $1::uuid for update`, document.artifactID)
	nodeHold := func(address string) *lockstep.Hold {
		return lockstep.HoldRow(t, database, &lockstep.Hold{
			Name: address + "'s node row", Step: lockstep.StepNode, Taken: true, Kind: refs.BlockNodeKind, ID: address,
			Statement: "select 1 from graph_nodes held",
		}, `select 1 from graph_nodes where kind = $1 and id = $2 for no key update`, refs.BlockNodeKind, address)
	}
	tuple := holdWrite(t, database, &lockstep.Hold{
		Name: addresses[0] + "'s project tuple", Step: lockstep.StepTuple, Taken: true,
		Statement: "with filled as (",
	}, nil, []graphstore.Tuple{{
		FromKind: refs.BlockNodeKind, FromID: addresses[0], Kind: graphstore.AttributeProject,
		ToKind: graphstore.KindValue, ToID: "CORE",
		At: made, Who: alice, SourceEvent: versioned, Asserted: true,
	}})
	row := lockstep.HoldRow(t, database, &lockstep.Hold{Name: addresses[0] + "'s document_blocks row", Step: lockstep.StepProjection},
		`select 1 from document_blocks where artifact_id = $1::uuid and block_id = $2 for no key update`, document.artifactID, blockIDs[0])
	project := lockstep.HoldRow(t, database, &lockstep.Hold{Name: "project CORE's row", Step: lockstep.StepEvent},
		`select 1 from projects where key = $1 for update`, "CORE")

	report := followTheBackfill(t, database, "writeScopeBatch",
		[]*lockstep.Hold{owner, fence, nodeHold(addresses[1]), nodeHold(addresses[0]), tuple, row, project})

	for _, address := range addresses {
		requireScopeFilledUnder(t, database, refs.BlockNodeKind, address, "CORE", versioned)
	}
	if done := reportedKind(t, report, refs.BlockNodeKind+"_project"); done.Rows != 2 || done.Nodes != 2 || done.Tuples != 2 || !done.Complete {
		t.Errorf("the backfill reports %#v for the block scopes, want 2 rows, 2 nodes, 2 tuples and every block complete", done)
	}
}

func requireTheCommentScopeBatchLockOrder(t *testing.T) {
	database := storetest.Open(t)
	ctx := context.Background()
	if _, err := database.Pool.Exec(ctx, `
		insert into projects (key, name, default_assignee) values ('SCOP', 'Scopes', 'alice');
		insert into issues (key, project_key, number, title, created_by, rank)
		values ('SCOP-1', 'SCOP', 1, 'One', '{"kind":"user","id":"alice"}', 'U');
	`); err != nil {
		t.Fatalf("seed issue SCOP-1: %v", err)
	}
	if _, err := Backfill(ctx, database, io.Discard); err != nil {
		t.Fatalf("backfill the issue before its comment exists: %v", err)
	}
	const comment = "22222222-2222-4222-8222-000000000001"
	alice := model.Actor{Kind: "user", ID: "alice"}
	at := time.Date(2026, 11, 2, 7, 30, 0, 0, time.UTC)
	created := insertIssueEvent(t, database, "SCOP-1", 1, "comment.created", map[string]any{"id": comment})
	node, facts := graphstore.CommentFacts(nil, comment, alice, at, created, "", "", "", nil)
	if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		if err := graphstore.Write(ctx, tx, []graphstore.Node{node}, facts); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `
			insert into comments (id, issue_key, author, body, created_at, node_kind, node_address)
			values ($1::uuid, 'SCOP-1', '{"kind":"user","id":"alice"}', 'On the issue.', $2, $3, $1)
		`, comment, at, graphstore.KindComment)
		return err
	}); err != nil {
		t.Fatalf("seed the comment node naming no project and the row that names it: %v", err)
	}

	owner := lockstep.HoldRow(t, database, &lockstep.Hold{Name: "issue SCOP-1's row", Step: lockstep.StepOwner},
		`select 1 from issues where key = $1 for update`, "SCOP-1")
	project := lockstep.HoldRow(t, database, &lockstep.Hold{Name: "project SCOP's row", Step: lockstep.StepEvent},
		`select 1 from projects where key = $1 for update`, "SCOP")
	row := lockstep.HoldRow(t, database, &lockstep.Hold{Name: "the comment's comments row", Step: lockstep.StepProjection},
		`select 1 from comments where id = $1::uuid for no key update`, comment)
	nodeRow := lockstep.HoldRow(t, database, &lockstep.Hold{
		Name: "the comment's node row", Step: lockstep.StepNode, Taken: true, Kind: graphstore.KindComment, ID: comment,
		Statement: "select 1 from graph_nodes held",
	}, `select 1 from graph_nodes where kind = $1 and id = $2 for no key update`, graphstore.KindComment, comment)
	tuple := holdWrite(t, database, &lockstep.Hold{
		Name: "the comment's project tuple", Step: lockstep.StepTuple, Taken: true,
		Statement: "with filled as (",
	}, nil, []graphstore.Tuple{{
		FromKind: graphstore.KindComment, FromID: comment, Kind: graphstore.AttributeProject,
		ToKind: graphstore.KindValue, ToID: "SCOP",
		At: at, Who: alice, SourceEvent: created, Asserted: true,
	}})

	report := followTheBackfill(t, database, "writeScopeBatch", []*lockstep.Hold{owner, project, row, nodeRow, tuple})

	requireScopeFilledUnder(t, database, graphstore.KindComment, comment, "SCOP", created)
	if done := reportedKind(t, report, graphstore.KindComment+"_project"); done.Rows != 1 || done.Nodes != 1 || done.Tuples != 1 || !done.Complete {
		t.Errorf("the backfill reports %#v for the comment scopes, want 1 row, 1 node, 1 tuple and every comment complete", done)
	}
}

func requireScopeFilledUnder(t *testing.T, database *store.Store, kind, id, project string, cause int64) {
	t.Helper()
	var named *string
	var stated int64
	if err := database.Pool.QueryRow(context.Background(), `
		select n.project_key,
		       (select count(*) from graph_tuples t
		        where t.from_kind = n.kind and t.from_id = n.id and t.kind = $3 and t.to_kind = $4
		          and t.to_id = $5 and t.source_event = $6 and t.asserted)
		from graph_nodes n where n.kind = $1 and n.id = $2
	`, kind, id, graphstore.AttributeProject, graphstore.KindValue, project, cause).Scan(&named, &stated); err != nil {
		t.Fatalf("read node %s/%s back: %v", kind, id, err)
	}
	if named == nil || *named != project || stated != 1 {
		t.Errorf("node %s/%s names project %v and holds %d project tuple(s) naming %s under event %d, want %s and one: the run the test followed is not one that committed",
			kind, id, named, stated, project, cause, project)
	}
}

func insertIssueEvent(t *testing.T, database *store.Store, issue string, seq int, eventType string, payload map[string]any) int64 {
	t.Helper()
	encoded, err := json.Marshal(payload)
	if err != nil {
		t.Fatalf("encode the payload of %s's %s event: %v", issue, eventType, err)
	}
	var event int64
	if err := database.Pool.QueryRow(context.Background(), `
		insert into events (issue_key, seq, type, actor, payload, notify)
		values ($1, $2, $3, '{"kind":"user","id":"alice"}', $4, false)
		returning id
	`, issue, seq, eventType, encoded).Scan(&event); err != nil {
		t.Fatalf("append %s's %s event: %v", issue, eventType, err)
	}
	return event
}
