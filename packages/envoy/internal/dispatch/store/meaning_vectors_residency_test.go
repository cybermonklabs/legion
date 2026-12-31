package store

import (
	"context"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

func residencyPartition(t *testing.T, db *Store, project string, copies map[string]int) string {
	t.Helper()
	ctx := context.Background()
	if _, err := db.Pool.Exec(ctx, `insert into projects (key, name, default_assignee) values ($1, $1, 'alice@example.test')`, project); err != nil {
		t.Fatalf("make project %s: %v", project, err)
	}
	if err := db.EnsureMeaningVectorPartitions(ctx); err != nil {
		t.Fatalf("make the meaning vector partitions: %v", err)
	}
	for kind, n := range copies {
		residencyCopies(t, db, project, kind, n)
	}
	var partition string
	if err := db.Pool.QueryRow(ctx, `select public.meaning_vectors_partition_name($1)`, project).Scan(&partition); err != nil {
		t.Fatal(err)
	}
	return partition
}

func residencyCopies(t *testing.T, db *Store, project, kind string, n int) {
	t.Helper()
	if _, err := db.Pool.Exec(context.Background(), `insert into meaning_vectors (project_key, kind, id, owner_id, author_kind, model, embedding)
		select $1, $2, $2 || '-' || g, $2 || '-' || g, 'user', 'test',
		       (select array_agg(case when d = 1 + g % 1536 then 1 else 0.01 end order by d) from generate_series(1, 1536) d)::halfvec(1536)
		  from generate_series(1, $3::int) g`, project, kind, n); err != nil {
		t.Fatalf("write %d %s copies of %s: %v", n, kind, project, err)
	}
}

func buildResidencyGraph(t *testing.T, db *Store, partition string, kind MeaningGraphKind) {
	t.Helper()
	statement := `create index ` + MeaningGraphName(partition, kind.Key) + ` on ` + partition +
		` using hnsw (` + kind.Column + ` ` + kind.OpClass + `) with (m = 16, ef_construction = 64)`
	if kind.Predicate != "" {
		statement += ` where ` + kind.Predicate
	}
	if _, err := db.Pool.Exec(context.Background(), statement); err != nil {
		t.Fatalf("%s: %v", statement, err)
	}
}

func residencyRows(t *testing.T, db *Store, partition string) map[string][]uint32 {
	t.Helper()
	rows, err := db.Pool.Query(context.Background(), `select coalesce(x.relname::text, '(gone)'), r.graph_oid::bigint
		  from meaning_vectors_residency r
		  left join pg_class x on x.oid = r.graph_oid
		 where r.partition_oid = $1::regclass`, partition)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	byKind := map[string][]uint32{}
	for rows.Next() {
		var name string
		var oid int64
		if err := rows.Scan(&name, &oid); err != nil {
			t.Fatal(err)
		}
		kind := strings.TrimSuffix(strings.TrimPrefix(name, partition+"_"), "_hnsw")
		byKind[kind] = append(byKind[kind], uint32(oid))
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return byKind
}

func residencyGraphs(t *testing.T, db *Store, project string) map[string]MeaningVectorIndex {
	t.Helper()
	indexes, err := ReadMeaningVectorIndexes(context.Background(), db.Pool, []string{project})
	if err != nil {
		t.Fatal(err)
	}
	byKind := map[string]MeaningVectorIndex{}
	for _, index := range indexes {
		byKind[index.Kind] = index
	}
	return byKind
}

// TestARebuiltGraphsResidencyRowReplacesItsOldOne holds the residency to one row per graph, keyed
// by the graph's OID: the five graphs of one partition, each recorded, give five rows. Rebuilt by
// REINDEX INDEX CONCURRENTLY, the document graph has another OID under the same name, and the
// record of the new graph removes the old one's row: the partition still has five rows, the
// document kind's names the new OID, and every row names a graph that is valid, ready and live. A
// plain REINDEX keeps the OID, so only a concurrent rebuild or a drop and a create can leave an old
// row behind. Its controls: a record without its delete of the old row leaves six rows, and a key
// by partition (the table before 20261223070100) leaves one row for five graphs.
func TestARebuiltGraphsResidencyRowReplacesItsOldOne(t *testing.T) {
	t.Parallel()
	db := openLabelTestStore(t)
	ctx := context.Background()
	partition := residencyPartition(t, db, "MVREB", map[string]int{"issue": 3, "ask_part": 3, "message_block": 3, "document_block": 3, "comment_block": 3})
	for _, kind := range MeaningGraphKinds {
		buildResidencyGraph(t, db, partition, kind)
	}
	epoch, err := db.MeaningVectorResidencyEpoch(ctx)
	if err != nil {
		t.Fatal(err)
	}
	graphs := residencyGraphs(t, db, "MVREB")
	if len(graphs) != len(MeaningGraphKinds) {
		t.Fatalf("the prewarm reads the graphs %v of MVREB, want one of each of the %d kinds", slices.Sorted(maps.Keys(graphs)), len(MeaningGraphKinds))
	}
	for _, kind := range MeaningGraphKinds {
		if recorded, err := RecordMeaningVectorResidency(ctx, db.Pool, graphs[kind.Key], epoch); err != nil || !recorded {
			t.Fatalf("record the %s graph: recorded %t, error %v", kind.Key, recorded, err)
		}
	}
	if rows := residencyRows(t, db, partition); len(rows) != len(MeaningGraphKinds) {
		t.Fatalf("five recorded graphs left the rows %v, want one for each graph", rows)
	}
	old := graphs["document"].Graph.OID
	if _, err := db.Pool.Exec(ctx, `reindex index concurrently `+MeaningGraphName(partition, "document")); err != nil {
		t.Fatal(err)
	}
	rebuilt := residencyGraphs(t, db, "MVREB")["document"]
	if rebuilt.Graph.OID == old {
		t.Fatalf("the rebuilt document graph kept its OID %d, so the record would update its row in place", old)
	}
	if recorded, err := RecordMeaningVectorResidency(ctx, db.Pool, rebuilt, epoch); err != nil || !recorded {
		t.Fatalf("record the rebuilt document graph: recorded %t, error %v", recorded, err)
	}
	rows := residencyRows(t, db, partition)
	count := 0
	for _, oids := range rows {
		count += len(oids)
	}
	if count != len(MeaningGraphKinds) || !slices.Equal(rows["document"], []uint32{rebuilt.Graph.OID}) || len(rows["(gone)"]) != 0 {
		t.Errorf("after the rebuilt graph's record the rows are %v (%d in all), want five, the document kind's naming only the new OID %d, none naming the old %d",
			rows, count, rebuilt.Graph.OID, old)
	}
	var stale int
	if err := db.Pool.QueryRow(ctx, `select count(*) from meaning_vectors_residency r
		 where not exists (select from pg_index i where i.indexrelid = r.graph_oid and i.indisvalid and i.indisready and i.indislive)`).Scan(&stale); err != nil || stale != 0 {
		t.Errorf("%d residency rows (error %v) name a graph that is not valid, ready and live", stale, err)
	}
}

func reachKinds(bound map[string]int) []MeaningGraphKind {
	kinds := slices.Clone(MeaningGraphKinds)
	for i := range kinds {
		kinds[i].ExactBound = bound[kinds[i].Key]
	}
	return kinds
}

// TestTheReachAnswersEachSliceExactWalkedColdOrMissing holds the reach a search reads in its own
// transaction (ReadMeaningReach), per graph kind and project, with the slice's copies: MVRCH holds
// 30 copies of each kind and is analyzed, so each count is its statistics' estimate. A bit kind's
// slice at its bound (documents, 30 of 30) or below it (comments) is Exact; the issue slice, 30
// copies at an issue bound of 30, is not below that prefix kind's bound, and its graph is recorded
// warm, so it is Walked; the ask slice's graph is built and not recorded, so it is Cold, its count
// 30 uncapped above its bound of 10; the message slice has no graph, so it is Missing. MVRC2 has a
// graph whose build set its row estimate but no column statistics, so it counts its copies, capped
// at its bound and one more (Missing, 11 of 30); MVRC3 has no partition, so its copies in the
// default partition are counted and its large slice is Missing. Its control is the same reach of
// the ask slice once its graph is recorded: Walked.
func TestTheReachAnswersEachSliceExactWalkedColdOrMissing(t *testing.T) {
	t.Parallel()
	db := openLabelTestStore(t)
	ctx := context.Background()
	every := map[string]int{"issue": 30, "ask_part": 30, "message_block": 30, "document_block": 30, "comment_block": 30}
	partition := residencyPartition(t, db, "MVRCH", every)
	other := residencyPartition(t, db, "MVRC2", map[string]int{"message_block": 30})
	issue, _ := MeaningGraphKindOf("issue")
	ask, _ := MeaningGraphKindOf("ask")
	buildResidencyGraph(t, db, partition, issue)
	buildResidencyGraph(t, db, partition, ask)
	buildResidencyGraph(t, db, other, issue)
	if _, err := db.Pool.Exec(ctx, `analyze `+partition); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Pool.Exec(ctx, `insert into projects (key, name, default_assignee) values ('MVRC3', 'MVRC3', 'alice@example.test')`); err != nil {
		t.Fatal(err)
	}
	residencyCopies(t, db, "MVRC3", "message_block", 30)
	epoch, err := db.MeaningVectorResidencyEpoch(ctx)
	if err != nil {
		t.Fatal(err)
	}
	graphs := residencyGraphs(t, db, "MVRCH")
	if recorded, err := RecordMeaningVectorResidency(ctx, db.Pool, graphs["issue"], epoch); err != nil || !recorded {
		t.Fatalf("record MVRCH's issue graph: recorded %t, error %v", recorded, err)
	}
	kinds := reachKinds(map[string]int{"issue": 30, "ask": 10, "message": 10, "document": 30, "comment": 31})
	reach, err := ReadMeaningReach(ctx, db.Pool, []string{"MVRCH", "MVRC2", "MVRC3"}, kinds)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []struct {
		kind, project string
		reach         MeaningReach
	}{
		{"issue", "MVRCH", MeaningReach{State: MeaningReachWalked, Copies: 30}},
		{"ask", "MVRCH", MeaningReach{State: MeaningReachCold, Copies: 30}},
		{"message", "MVRCH", MeaningReach{State: MeaningReachMissing, Copies: 30}},
		{"document", "MVRCH", MeaningReach{State: MeaningReachExact, Copies: 30}},
		{"comment", "MVRCH", MeaningReach{State: MeaningReachExact, Copies: 30}},
		{"message", "MVRC2", MeaningReach{State: MeaningReachMissing, Copies: 11}},
		{"issue", "MVRC2", MeaningReach{State: MeaningReachExact, Copies: 0}},
		{"document", "MVRC2", MeaningReach{State: MeaningReachExact, Copies: 0}},
		{"message", "MVRC3", MeaningReach{State: MeaningReachMissing, Copies: 11}},
		{"comment", "MVRC3", MeaningReach{State: MeaningReachExact, Copies: 0}},
	} {
		if got := reach[want.kind][want.project]; got != want.reach {
			t.Errorf("the reach of %s's %s slice is %+v, want %+v", want.project, want.kind, got, want.reach)
		}
	}
	for _, kind := range kinds {
		if len(reach[kind.Key]) != 3 {
			t.Errorf("the reach of the %s slices names %d projects, want each of the 3 asked", kind.Key, len(reach[kind.Key]))
		}
	}
	if recorded, err := RecordMeaningVectorResidency(ctx, db.Pool, graphs["ask"], epoch); err != nil || !recorded {
		t.Fatalf("record MVRCH's ask graph: recorded %t, error %v", recorded, err)
	}
	reach, err = ReadMeaningReach(ctx, db.Pool, []string{"MVRCH"}, kinds)
	if err != nil {
		t.Fatal(err)
	}
	if got := reach["ask"]["MVRCH"]; got != (MeaningReach{State: MeaningReachWalked, Copies: 30}) {
		t.Errorf("control: once recorded, the reach of MVRCH's ask slice is %+v, want Walked with 30 copies", got)
	}
}

// A detach that commits after the reading transaction's snapshot leaves the partition and its warm
// graph in the snapshot's catalog, but a walk of meaning_vectors finds nothing of the project any
// more. So its large slices are Missing, not Walked or Cold, and moving.
func TestALargeSliceWhosePartitionIsDetachedAfterTheSnapshotIsNotWalked(t *testing.T) {
	t.Parallel()
	db := openLabelTestStore(t)
	ctx := t.Context()
	partition := residencyPartition(t, db, "MVRCH", map[string]int{"issue": 30, "ask_part": 30})
	issue, _ := MeaningGraphKindOf("issue")
	ask, _ := MeaningGraphKindOf("ask")
	buildResidencyGraph(t, db, partition, issue)
	buildResidencyGraph(t, db, partition, ask)
	execFixture(t, ctx, db, "analyze the partition", `analyze `+partition)
	epoch, err := db.MeaningVectorResidencyEpoch(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if recorded, err := RecordMeaningVectorResidency(ctx, db.Pool, residencyGraphs(t, db, "MVRCH")["issue"], epoch); err != nil || !recorded {
		t.Fatalf("record MVRCH's issue graph: recorded %t, error %v", recorded, err)
	}
	search, err := db.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = search.Rollback(context.Background()) }()
	if _, err := search.Exec(ctx, `select from projects limit 1`); err != nil {
		t.Fatal(err)
	}
	reached := func(stage string, q Queryer, ofIssue, ofAsk MeaningReach) {
		t.Helper()
		reach, err := ReadMeaningReach(ctx, q, []string{"MVRCH"}, reachKinds(map[string]int{"issue": 10, "ask": 10}))
		if err != nil {
			t.Fatal(err)
		}
		if got := reach["issue"]["MVRCH"]; got != ofIssue {
			t.Errorf("%s: the reach of the issue slice is %+v, want %+v", stage, got, ofIssue)
		}
		if got := reach["ask"]["MVRCH"]; got != ofAsk {
			t.Errorf("%s: the reach of the ask slice is %+v, want %+v", stage, got, ofAsk)
		}
	}
	reached("control: before the detach", db.Pool, MeaningReach{State: MeaningReachWalked, Copies: 30}, MeaningReach{State: MeaningReachCold, Copies: 30})
	execFixture(t, ctx, db, "detach the partition", `alter table meaning_vectors detach partition `+partition)
	missing := MeaningReach{State: MeaningReachMissing, Copies: 30, Moving: true}
	reached("detached after the snapshot", search, missing, missing)
}

// TestARecordedGraphGoesColdWhenItsFilesOrTheServersStartChange holds the reach to the record of
// the graph's current files under the epoch of the server's current start: a recorded graph is
// Walked, and is Cold once it is rebuilt concurrently (another OID) or in place (another file), its
// partition rewritten in place (VACUUM FULL), the record emptied as crash recovery empties every
// unlogged table, or the epoch left by an earlier start, which a clean restart leaves. Each has its
// control: the graph recorded again under the epoch the store answers then, after which it is Walked.
func TestARecordedGraphGoesColdWhenItsFilesOrTheServersStartChange(t *testing.T) {
	t.Parallel()
	db := openLabelTestStore(t)
	ctx := context.Background()
	partition := residencyPartition(t, db, "MVCLD", map[string]int{"document_block": 20})
	document, _ := MeaningGraphKindOf("document")
	buildResidencyGraph(t, db, partition, document)
	kinds := reachKinds(map[string]int{"document": 0})
	state := func() MeaningReachState {
		t.Helper()
		reach, err := ReadMeaningReach(ctx, db.Pool, []string{"MVCLD"}, kinds)
		if err != nil {
			t.Fatal(err)
		}
		return reach["document"]["MVCLD"].State
	}
	record := func(why string) {
		t.Helper()
		epoch, err := db.MeaningVectorResidencyEpoch(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if recorded, err := RecordMeaningVectorResidency(ctx, db.Pool, residencyGraphs(t, db, "MVCLD")["document"], epoch); err != nil || !recorded {
			t.Fatalf("%s: record the graph: recorded %t, error %v", why, recorded, err)
		}
		if got := state(); got != MeaningReachWalked {
			t.Fatalf("control, %s: the recorded graph's slice is %v, want Walked", why, got)
		}
	}
	if got := state(); got != MeaningReachCold {
		t.Fatalf("the built graph no pass recorded leaves its slice %v, want Cold", got)
	}
	record("the first record")
	for _, change := range []struct{ why, statement string }{
		{"the graph rebuilt concurrently", `reindex index concurrently ` + MeaningGraphName(partition, "document")},
		{"the graph rebuilt in place", `reindex index ` + MeaningGraphName(partition, "document")},
		{"the partition rewritten in place", `vacuum full ` + partition},
		{"the record emptied as crash recovery empties it", `truncate meaning_vectors_residency, meaning_vectors_residency_epochs`},
		{"an epoch of an earlier server start", `update meaning_vectors_residency_epochs set server_started = server_started - interval '1 hour'`},
	} {
		if _, err := db.Pool.Exec(ctx, change.statement); err != nil {
			t.Fatalf("%s: %v", change.why, err)
		}
		if got := state(); got != MeaningReachCold {
			t.Errorf("%s: the slice is %v, want Cold", change.why, got)
		}
		record("the record after " + change.why)
	}
}
