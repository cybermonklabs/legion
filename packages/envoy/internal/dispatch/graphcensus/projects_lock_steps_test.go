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
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/lockstep"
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

	var report []KindBackfill
	followTheRun(t, database, "writeObjectBatch", func(ctx context.Context, database *store.Store) (err error) {
		report, err = backfillObjectNodes(ctx, database)
		return err
	}, []*lockstep.Hold{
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
	for _, done := range report {
		if done.Kind == graphstore.KindArtifact && (done.Rows != 3 || done.Nodes != 3 || !done.Complete) {
			t.Errorf("the backfill reports %#v for documents, want 3 rows, 3 nodes and every document complete", done)
		}
	}
	var tuples int64
	if err := database.Pool.QueryRow(ctx, `select count(*) from graph_tuples where from_kind = $1`, graphstore.KindArtifact).Scan(&tuples); err != nil || tuples != 9 {
		t.Errorf("the store holds %d tuple(s) out of the three documents (%v), want 9: the visibility, state and project of each", tuples, err)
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
