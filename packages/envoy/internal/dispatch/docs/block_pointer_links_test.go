package docs

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"sort"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func claimPointing(id, serves, body string) string {
	return ":::claim{#" + id + " serves=\"" + serves + "\"}\n" + body + "\n:::\n"
}

// seedPointerAttribute writes the supertag node of typeName, the attribute node of its attrName
// pointer and the attribute_of tuple that ties them, as migration 20261109051232 seeds the
// shipped schema's nodes into graph_nodes. The tuple arm of graph_edges reads a pointer's
// allowed targets from this attribute node (block_pointer_targets), not from the citing row, so
// a test over a type the shipped schema does not hold - claim - seeds its node here or the arm
// finds no targets. targets is the types the pointer may name, null for no limit.
func seedPointerAttribute(t *testing.T, database *store.Store, typeName, attrName string, targets []string) {
	t.Helper()
	updatePointerTargets(t, database, typeName, attrName, targets)
	if _, err := database.Pool.Exec(context.Background(), `
		insert into graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
		values ('supertag', $1, 'supertag', 'project', 'live', '{}'::jsonb, now(), '{"kind":"system","id":"block-schema-seed"}', 0)
		on conflict (kind, id) do nothing`, typeName); err != nil {
		t.Fatalf("seed the %s supertag node: %v", typeName, err)
	}
	if _, err := database.Pool.Exec(context.Background(), `
		insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, legacy_source_seq, asserted)
		select 'attribute', $1, 'attribute_of', 'supertag', $2, now(), '{"kind":"system","id":"block-schema-seed"}', 0, null, true
		where not exists (
			select 1 from graph_tuples held
			where held.from_kind = 'attribute' and held.from_id = $1 and held.kind = 'attribute_of'
			  and held.to_kind = 'supertag' and held.to_id = $2 and held.source_event = 0 and held.asserted)`,
		typeName+"/"+attrName, typeName); err != nil {
		t.Fatalf("tie the %s/%s attribute to its supertag: %v", typeName, attrName, err)
	}
}

// updatePointerTargets writes the attribute node of typeName's attrName pointer with targets,
// which is what a schema change and its notify-driven reinstall do in a deployment
// (pmdoc/schemanodes). It is a write of one node, no pass over any document: the tuple arm
// reads the new targets at once, which is how a change to an attribute's targets reaches every
// link of that attribute with no reindex of the documents that cite it.
func updatePointerTargets(t *testing.T, database *store.Store, typeName, attrName string, targets []string) {
	t.Helper()
	attributes := map[string]any{"kind": "block[]", "name": attrName, "store_name": attrName, "position": 0}
	if targets != nil {
		attributes["targets"] = targets
	}
	encoded, err := json.Marshal(attributes)
	if err != nil {
		t.Fatalf("encode the %s/%s attribute: %v", typeName, attrName, err)
	}
	if _, err := database.Pool.Exec(context.Background(), `
		insert into graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
		values ('attribute', $1, 'attribute', 'project', 'live', $2, now(), '{"kind":"system","id":"block-schema-seed"}', 0)
		on conflict (kind, id) do update set attributes = excluded.attributes`,
		typeName+"/"+attrName, encoded); err != nil {
		t.Fatalf("seed the %s/%s attribute node: %v", typeName, attrName, err)
	}
}

// writeIndexedDocument creates document slug of CORE-1 holding markdown as its version 1, written
// and indexed in one transaction as an upload of a new document is, and returns its uuid.
func writeIndexedDocument(t *testing.T, database *store.Store, service *Service, slug, markdown string) string {
	t.Helper()
	ctx := context.Background()
	var id string
	if err := database.Pool.QueryRow(ctx, `
		insert into artifacts (issue_key, project_key, slug, name, kind, is_primary, created_by)
		values ('CORE-1', 'CORE', $1, $1 || '.md', 'doc', false, '{"kind":"user","id":"alice"}')
		returning id::text
	`, slug).Scan(&id); err != nil {
		t.Fatalf("create document %s: %v", slug, err)
	}
	if err := joinedWrite(service, func(ctx context.Context) error {
		written, err := service.SeedText(ctx, id, markdown, model.Actor{Kind: "user", ID: "alice"})
		if err != nil {
			return err
		}
		tx, _ := txFromContext(ctx)
		if _, err := tx.Exec(ctx, `
			insert into artifact_versions (artifact_id, number, markdown, authors)
			values ($1, 1, $2, '[{"kind":"user","id":"alice"}]')
		`, id, written.Markdown); err != nil {
			return err
		}
		_, write, err := service.IndexDocumentReferences(ctx, id, 1, written.Markdown)
		if err != nil {
			return err
		}
		// The caller of IndexDocumentReferences appends the pass's tuples under the event that
		// caused the write, as the version-write and reconciliation paths do (block_index.go's
		// Caused). This helper writes no event, so the tuples carry the store's sentinel, which
		// is what a version no event recorded leaves. Without this the rows and their nodes are
		// written but the tuples are not, and the graph_edges tuple arm, which answers every row
		// that names its node, would answer nothing for this document.
		return causeInWritePhase(ctx, tx, write, graphstore.NoEvent)
	}); err != nil {
		t.Fatalf("write document %s: %v", slug, err)
	}
	return id
}

// editIndexedDocument applies ops to the document and writes the version they leave, as an agent's
// edit is.
func editIndexedDocument(t *testing.T, service *Service, artifactID string, ops ...model.EditOp) {
	t.Helper()
	if err := joinedWrite(service, func(ctx context.Context) error {
		if _, err := service.ApplyOps(ctx, artifactID, ops, model.Actor{Kind: "user", ID: "alice"}, nil); err != nil {
			return err
		}
		result, err := service.SnapshotVersion(ctx, artifactID, model.Actor{Kind: "user", ID: "alice"})
		if err == nil && !result.Wrote {
			t.Errorf("the edit of %s wrote no version", artifactID)
		}
		return err
	}); err != nil {
		t.Fatalf("edit %s: %v", artifactID, err)
	}
}

// requireLinksTo fails unless the graph lists exactly want ("<kind> <source node id>") pointing at
// the block node nodeID.
func requireLinksTo(t *testing.T, database *store.Store, stage, nodeID string, want ...string) {
	t.Helper()
	edges, err := refs.Edges(context.Background(), database.Pool, model.Actor{}, refs.Query{Direction: "in", Kind: "block", ID: nodeID})
	if err != nil {
		t.Fatalf("%s: read the links to %s: %v", stage, nodeID, err)
	}
	got := make([]string, len(edges))
	for index, edge := range edges {
		got[index] = edge.Kind + " " + edge.Node.ID
	}
	sort.Strings(got)
	sort.Strings(want)
	if len(got) != len(want) || len(got) > 0 && !reflect.DeepEqual(got, want) {
		t.Fatalf("%s: links to %s = %q, want %q", stage, nodeID, got, want)
	}
}

// pointerRow is one block_refs row, every column a test compares.
type pointerRow struct {
	BlockID, Kind, ToKind, ToID string
	ToTypes                     []string
	CreatedVersion              int
	CreatedAt                   time.Time
	SourceSeq                   *int64
}

func pointerRowsOf(t *testing.T, database *store.Store, artifactID string) []pointerRow {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select block_id, kind, to_kind, to_id, to_types, created_version, created_at, source_seq
		from block_refs where artifact_id = $1 order by block_id, kind, to_kind, to_id
	`, artifactID)
	if err != nil {
		t.Fatalf("read block_refs: %v", err)
	}
	found, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (pointerRow, error) {
		var pointer pointerRow
		err := row.Scan(&pointer.BlockID, &pointer.Kind, &pointer.ToKind, &pointer.ToID, &pointer.ToTypes, &pointer.CreatedVersion, &pointer.CreatedAt, &pointer.SourceSeq)
		return pointer, err
	})
	if err != nil {
		t.Fatalf("scan block_refs: %v", err)
	}
	return found
}

// requirePublishedByTheReconciliation fails unless again, the document's block_refs after the
// reconciliation, holds written, the rows its version write stored, in every column but
// source_seq, and every row of again has as its source_seq the one references.published event
// the reconciliation appended for the document. The version write records no event, so every row
// it stores has no source_seq. The reconciliation publishes those rows at the one event it
// appends and keeps each row's created_version and created_at. after is the newest event before
// the reconciliation, and version the version it indexed.
func requirePublishedByTheReconciliation(t *testing.T, database *store.Store, artifactID string, version int, after int64, written, again []pointerRow) {
	t.Helper()
	for _, row := range written {
		if row.SourceSeq != nil {
			t.Fatalf("the version write stored the %s row of block %s to %s:%s with source_seq %d, want none: the write records no event",
				row.Kind, row.BlockID, row.ToKind, row.ToID, *row.SourceSeq)
		}
	}
	type reconciliationEvent struct {
		ID      int64
		Type    string
		Payload string
	}
	rows, err := database.Pool.Query(context.Background(), `
		select id, type, payload::text from events where id > $1 and payload->>'artifact_id' = $2 order by id
	`, after, artifactID)
	if err != nil {
		t.Fatalf("read the events the reconciliation appended for %s: %v", artifactID, err)
	}
	appended, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (reconciliationEvent, error) {
		var event reconciliationEvent
		err := row.Scan(&event.ID, &event.Type, &event.Payload)
		return event, err
	})
	if err != nil {
		t.Fatalf("scan the events the reconciliation appended for %s: %v", artifactID, err)
	}
	if len(appended) != 1 {
		t.Fatalf("the reconciliation appended %d event(s) for %s, %+v, want its one references.published", len(appended), artifactID, appended)
	}
	published := appended[0]
	if published.Type != "references.published" {
		t.Fatalf("the reconciliation appended event %d of type %q for %s, want references.published", published.ID, published.Type, artifactID)
	}
	var payload model.ReferencesPublishedEventPayload
	if err := json.Unmarshal([]byte(published.Payload), &payload); err != nil {
		t.Fatalf("decode the payload of references.published %d: %v", published.ID, err)
	}
	if payload.ArtifactID != artifactID || payload.Version != version {
		t.Fatalf("the reconciliation's references.published %d names version %d of %s, want version %d of %s",
			published.ID, payload.Version, payload.ArtifactID, version, artifactID)
	}
	unstamped := make([]pointerRow, len(again))
	for index, row := range again {
		if row.SourceSeq == nil || *row.SourceSeq != published.ID {
			got := "null"
			if row.SourceSeq != nil {
				got = fmt.Sprint(*row.SourceSeq)
			}
			t.Fatalf("after the reconciliation the %s row of block %s to %s:%s has source_seq %s, want the reconciliation's references.published %d",
				row.Kind, row.BlockID, row.ToKind, row.ToID, got, published.ID)
		}
		row.SourceSeq = nil
		unstamped[index] = row
	}
	if !reflect.DeepEqual(unstamped, written) {
		t.Fatalf("block_refs after the reconciliation, source_seq aside, = %#v, want the version write's %#v", unstamped, written)
	}
}

// stateAttributeOf appends an attribute_of tuple from typeName's attrName attribute to its
// supertag, asserting or retracting it, as a schema change that adds or removes the attribute from
// the type does.
func stateAttributeOf(t *testing.T, database *store.Store, typeName, attrName string, asserted bool) {
	t.Helper()
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the attribute_of write: %v", err)
	}
	defer tx.Rollback(ctx)
	if err := graphstore.Write(ctx, tx, nil, []graphstore.Tuple{{
		FromKind: "attribute", FromID: typeName + "/" + attrName, Kind: "attribute_of", ToKind: "supertag", ToID: typeName,
		At: time.Now(), Who: model.Actor{Kind: "system", ID: "block-schema-seed"}, SourceEvent: graphstore.NoEvent, Asserted: asserted,
	}}); err != nil {
		t.Fatalf("state the attribute_of of %s/%s %t: %v", typeName, attrName, asserted, err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the attribute_of write: %v", err)
	}
}

// requirePointerTargets fails unless block_pointer_targets answers want for the pointer attribute
// of the block at nodeID: the targets graph_edges' tuple arm holds that block's links to, nil for
// no limit.
func requirePointerTargets(t *testing.T, database *store.Store, stage, nodeID, attribute string, want []string) {
	t.Helper()
	var targets []string
	if err := database.Pool.QueryRow(context.Background(),
		`select block_pointer_targets($1, $2)`, nodeID, attribute).Scan(&targets); err != nil {
		t.Fatalf("%s: read the targets of %s's %s: %v", stage, nodeID, attribute, err)
	}
	if !reflect.DeepEqual(targets, want) {
		t.Fatalf("%s: block_pointer_targets(%s, %s) = %#v, want %#v", stage, nodeID, attribute, targets, want)
	}
}
