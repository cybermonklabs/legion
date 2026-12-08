package graphcensus

import (
	"context"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestTheObjectPassMarksExistingNodesWithoutRestatingThem(t *testing.T) {
	database := storetest.Open(t)
	seedObjectMarkerRows(t, database, 1, 1)
	writeEveryOwedNode(t, database)
	executeStatements(t, database, `
		update issues set node_kind = null, node_address = null;
		update artifacts set node_kind = null, node_address = null;
	`)
	// The snapshot includes every node column (attributes and state included), its physical row
	// version, and every tuple (the state history included). A marker-only repair writes none.
	before := objectMarkerStoreSnapshot(t, database)
	pass, err := WriteOwedObjectNodes(t.Context(), database, 0)
	if err != nil || pass.Rows != 0 || pass.Marked != 2 || pass.More || pass.Moved != nil {
		t.Fatalf("repair node_kind/node_address of the issue and artifact without restating nodes: %+v, %v", pass, err)
	}
	if after := objectMarkerStoreSnapshot(t, database); after != before {
		t.Fatalf("marker-only repair changed node attributes, state history or tuple count:\nbefore %s\nafter %s", before, after)
	}
	requireCompleteObjectMarkers(t, database, 2)
}

func TestTheObjectPassCreatesAndMarksRowsFromOlderBuilds(t *testing.T) {
	database := storetest.Open(t)
	seedObjectMarkerRows(t, database, 1, 1)
	var nodes int
	if err := database.Pool.QueryRow(t.Context(), `select count(*) from graph_nodes where kind in ('issue', 'artifact')`).Scan(&nodes); err != nil || nodes != 0 {
		t.Fatalf("older-build fixture has %d issue and artifact nodes, want none: %v", nodes, err)
	}
	pass, err := WriteOwedObjectNodes(t.Context(), database, 0)
	if err != nil || pass.Rows != 2 || pass.Marked != 2 || pass.More || pass.Moved != nil {
		t.Fatalf("create nodes and fill node_kind/node_address for older-build rows: %+v, %v", pass, err)
	}
	requireCompleteObjectMarkers(t, database, 2)
}

func TestTheObjectPassBoundsItsMarkerBatchesAndResumes(t *testing.T) {
	database := storetest.Open(t)
	// More than one batch of issues needs only marking. More than one batch of artifacts
	// needs nodes as well. Each budget must allow one full batch independently of the other.
	owed := backfillBatch + 1
	seedObjectMarkerRows(t, database, owed, 0)
	writeEveryOwedNode(t, database)
	executeStatements(t, database, `update issues set node_kind = null, node_address = null`)
	insertObjectMarkerArtifacts(t, database, owed)
	pass, err := WriteOwedObjectNodes(t.Context(), database, 1)
	if err != nil || pass.Moved != nil || !pass.More || pass.Rows != backfillBatch || pass.Marked != backfillBatch {
		t.Fatalf("one run must keep separate node and node_kind/node_address marker batch budgets: %+v, %v; want Rows=%d Marked=%d More=true",
			pass, err, backfillBatch, backfillBatch)
	}
	var issueMarks, artifactNodes, artifactMarks int
	if err := database.Pool.QueryRow(t.Context(), `
		select (select count(*) from issues where node_kind = 'issue' and node_address = key),
		       (select count(*) from graph_nodes where kind = 'artifact'),
		       (select count(*) from artifacts where node_kind is not null or node_address is not null)
	`).Scan(&issueMarks, &artifactNodes, &artifactMarks); err != nil {
		t.Fatal(err)
	}
	if issueMarks != backfillBatch || artifactNodes != backfillBatch || artifactMarks != 0 {
		t.Fatalf("after one batch: issue node_kind/node_address=%d, artifact nodes=%d, artifact markers=%d; want %d, %d, 0",
			issueMarks, artifactNodes, artifactMarks, backfillBatch, backfillBatch)
	}
	for pass.More {
		pass, err = WriteOwedObjectNodes(t.Context(), database, 1)
		if err != nil || pass.Moved != nil || pass.Rows > backfillBatch || pass.Marked > backfillBatch {
			t.Fatalf("resume within separate node and node_kind/node_address marker batch budgets: %+v, %v", pass, err)
		}
		if pass.More && pass.Rows == 0 && pass.Marked == 0 {
			t.Fatalf("resumed object pass made no progress on node_kind/node_address: %+v", pass)
		}
	}
	requireCompleteObjectMarkers(t, database, 2*owed)
	before := objectMarkerStoreSnapshot(t, database)
	pass, err = WriteOwedObjectNodes(t.Context(), database, 1)
	if err != nil || pass.Rows != 0 || pass.Marked != 0 || pass.More || pass.Moved != nil {
		t.Fatalf("completed node_kind/node_address repair owes no more work: %+v, %v", pass, err)
	}
	if after := objectMarkerStoreSnapshot(t, database); after != before {
		t.Fatal("completed object pass duplicated a state statement or rewrote a node")
	}
}

func seedObjectMarkerRows(t *testing.T, database *store.Store, issues, artifacts int) {
	t.Helper()
	executeStatements(t, database, `insert into projects (key, name, default_assignee) values ('MRK', 'Markers', 'alice')`)
	if _, err := database.Pool.Exec(t.Context(), `
		insert into issues (key, project_key, number, title, created_by, rank)
		select 'MRK-' || lpad(n::text, 6, '0'), 'MRK', n, 'An older issue', '{"kind":"user","id":"alice"}', 'U' || n
		from generate_series(1, $1::integer) n
	`, issues); err != nil {
		t.Fatalf("insert older-build issues with null node_kind/node_address: %v", err)
	}
	insertObjectMarkerArtifacts(t, database, artifacts)
}

func insertObjectMarkerArtifacts(t *testing.T, database *store.Store, count int) {
	t.Helper()
	if _, err := database.Pool.Exec(t.Context(), `
		insert into artifacts (project_key, slug, name, kind, is_primary, created_by)
		select 'MRK', 'notes-' || n, 'Notes ' || n, 'doc', false, '{"kind":"user","id":"alice"}'
		from generate_series(1, $1::integer) n
	`, count); err != nil {
		t.Fatalf("insert older-build artifacts with null node_kind/node_address: %v", err)
	}
}

func objectMarkerStoreSnapshot(t *testing.T, database *store.Store) string {
	t.Helper()
	var snapshot string
	if err := database.Pool.QueryRow(context.Background(), `
		select jsonb_build_object(
		  'nodes', (select jsonb_agg(to_jsonb(n) || jsonb_build_object('xmin', n.xmin::text) order by n.kind, n.id) from graph_nodes n),
		  'tuples', (select jsonb_agg(to_jsonb(t) order by t.seq) from graph_tuples t),
		  'tuple_count', (select count(*) from graph_tuples))::text
	`).Scan(&snapshot); err != nil {
		t.Fatalf("snapshot node attributes, state history and tuple count: %v", err)
	}
	return snapshot
}

func requireCompleteObjectMarkers(t *testing.T, database *store.Store, want int) {
	t.Helper()
	var rows, correct, states int
	if err := database.Pool.QueryRow(t.Context(), `
		with objects as (
		  select 'issue' as kind, key as address, node_kind, node_address from issues
		  union all
		  select 'artifact', ref_key, node_kind, node_address from artifacts
		)
		select count(*), count(*) filter (where o.node_kind = o.kind and o.node_address = o.address and n.state <> 'gone'),
		       (select count(*) from graph_tuples where from_kind in ('issue', 'artifact') and kind = 'state' and asserted and to_id = 'live')
		from objects o left join graph_nodes n on n.kind = o.node_kind and n.id = o.node_address
	`).Scan(&rows, &correct, &states); err != nil {
		t.Fatal(err)
	}
	if rows != want || correct != want || states != want {
		t.Fatalf("node_kind/node_address identify their own standing nodes for %d of %d rows, live state statements=%d; want %d rows and one live state statement each",
			correct, rows, states, want)
	}
	var duplicates int
	if err := database.Pool.QueryRow(t.Context(), `
		select count(*) from (select from_kind, from_id from graph_tuples where from_kind in ('issue', 'artifact') and kind = 'state'
		  group by from_kind, from_id having count(*) <> 1) repeated
	`).Scan(&duplicates); err != nil || duplicates != 0 {
		t.Fatalf("object nodes with duplicate state statements=%d: %v", duplicates, err)
	}
}
