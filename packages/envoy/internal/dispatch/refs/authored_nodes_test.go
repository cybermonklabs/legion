package refs

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// servesKindForTest is the kind of the tuple a serves pointer states, its attribute's name.
const servesKindForTest = "serves"

// authoredKindsForTest are the kinds of the relations the authored pass states out of a block:
// its membership, its placement and its serves.
var authoredKindsForTest = []string{TupleInDocument, graphstore.TuplePartOf, servesKindForTest}

// The write that accepts a version above the deferral bound states its requirements, checks and
// plan tasks, each block a chain of two containers above one of them climbs through, a check it
// retyped into a decision and a requirement it removed, node for node and relation for relation
// as the block index states the same blocks of the same version (PlanBlocks), and writes no row:
// the rows stay the block-index reconciliation's (spec R16, "Earlier builds"). The block index
// that indexes the version afterwards, as the reconciliation does, keeps every node that write
// stated whole and every relation it stated at its value.
//
// Version 1 holds two requirements and a check serving the first, indexed whole. Version 2 holds
// a callout whose bullet list's item holds a second callout holding a plan task serving the first
// requirement; the first requirement as it was; the check's id as a decision; and no second
// requirement. The block index's statement of version 2 is read in a transaction that rolls back,
// and the deferred write's in one that commits, over the same blocks. A relation is compared by
// the asserted value of its newest tuple: its sequence, time, writer and source_event are the
// writing transaction's own.
func TestADeferredVersionStatesItsTypedBlocksAsTheBlockIndexDoes(t *testing.T) {
	t.Parallel()
	database := parentDatabase(t)
	ctx := context.Background()
	document := newParentDocument(t, database, "AUT", "authored-md")
	alice := model.Actor{Kind: "user", ID: "alice"}
	pointer := func(id string) string { return BlockRef("dispatch://"+document.issue+"/artifact/authored-md", id) }

	first := renderTypedVersion(t, ":::requirement{#r1}\nThe requirement.\n:::\n\n"+
		":::requirement{#r-gone}\nA requirement the next version removes.\n:::\n\n"+
		":::check{#c9 serves=\""+pointer("r1")+"\"}\nA check the next version retypes into a decision.\n:::\n")
	firstRecord := document.writeVersion(t, 1, first.markdown, alice)
	indexWhole(t, database, document, 1, first, firstRecord)

	second := renderTypedVersion(t, ":::::callout{#k-outer kind=\"note\" title=\"\"}\n- An item.\n\n"+
		"  ::::callout{#k-inner kind=\"note\" title=\"\"}\n"+
		"  :::plan_task{#t1 serves=\""+pointer("r1")+"\"}\n  The task.\n  :::\n  ::::\n:::::\n\n"+
		":::requirement{#r1}\nThe requirement.\n:::\n\n"+
		":::decision{#c9}\nThe check, retyped into a decision.\n:::\n")
	secondRecord := document.writeVersion(t, 2, second.markdown, alice)
	var list string
	for _, block := range second.blocks {
		if block.Type == "bullet_list" {
			list = block.ID
		}
	}
	if list == "" {
		t.Fatalf("version 2 renders no bullet list: %+v", second.blocks)
	}
	added := []string{"k-outer", list, "k-inner", "t1"}
	ids := append(slices.Clone(added), "r1", "c9", "r-gone")

	// The block index's statement of version 2, which rolls back.
	ordinary := func() authoredRead {
		tx, err := database.Pool.Begin(ctx)
		if err != nil {
			t.Fatalf("begin the block index of version 2: %v", err)
		}
		defer func() { _ = tx.Rollback(ctx) }()
		facts, err := versionFacts(ctx, tx, document.artifact, 2, second, writerSources(tx, document.artifact, alice))
		if err != nil {
			t.Fatalf("read the typed facts of version 2: %v", err)
		}
		_, won, write, err := IndexBlocks(ctx, tx, document.artifact, 2, secondRecord.at, second.markdown, second.blocks, second.located, second.pointers, text.Origins{}, facts)
		if err != nil || !won {
			t.Fatalf("the block index of version 2: won %t, %v", won, err)
		}
		if err := graphstore.Caused(ctx, tx, write, secondRecord.event); err != nil {
			t.Fatalf("append what the block index of version 2 stated: %v", err)
		}
		return readAuthored(t, tx, document, ids)
	}()

	// The deferred write's statement of version 2, which commits.
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the deferred write of version 2: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	before := readAuthored(t, tx, document, ids)
	facts, err := versionFacts(ctx, tx, document.artifact, 2, second, writerSources(tx, document.artifact, alice))
	if err != nil {
		t.Fatalf("read the typed facts of version 2: %v", err)
	}
	index, err := ReadBlockIndex(ctx, tx, document.artifact)
	if err != nil {
		t.Fatalf("read the block index: %v", err)
	}
	record, err := ReadIndexedVersion(ctx, tx, document.artifact, 2)
	if err != nil {
		t.Fatalf("read version 2's record: %v", err)
	}
	plan, err := PlanDecisionNodes(ctx, tx, index, document.artifact, 2, secondRecord.at, facts, graphstore.Uncaused{}, &AuthoredVersion{
		Record: record, Blocks: second.blocks, Pointers: second.pointers,
	})
	if err != nil {
		t.Fatalf("plan the deferred write of version 2: %v", err)
	}
	if err := store.RunWrite(ctx, tx, plan.Queue); err != nil {
		t.Fatalf("write the deferred write of version 2: %v", err)
	}
	if err := graphstore.Caused(ctx, tx, plan.Stated(), secondRecord.event); err != nil {
		t.Fatalf("append what the deferred write of version 2 stated: %v", err)
	}
	deferred := readAuthored(t, tx, document, ids)
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the deferred write of version 2: %v", err)
	}
	if stands := blockStandVersion(t, database, document.artifact); stands != nil {
		t.Fatalf("the deferred write left the document's block index standing at version %d, want it owed", *stands)
	}

	// No row: a block version 2 added has none, and every row of version 1 stands as it was,
	// the removed requirement's among them, until the reconciliation indexes the version.
	for _, id := range added {
		if deferred.rows[id] != 0 {
			t.Errorf("the deferred write wrote %d row(s) of block %s, which the reconciliation writes", deferred.rows[id], id)
		}
	}
	if !maps.Equal(before.rows, deferred.rows) {
		t.Errorf("the deferred write moved the rows of the blocks from %v to %v, want them as version 1 left them", before.rows, deferred.rows)
	}

	// The nodes and the relations, as the block index states them.
	for _, finding := range authoredNodeDifferences("the block index", ordinary, "the deferred write", deferred) {
		t.Error(finding)
	}
	for _, finding := range authoredRelationDifferences("the block index", ordinary, "the deferred write", deferred, authoredKindsForTest) {
		t.Error(finding)
	}

	// What the retype, the chain and the removal leave, named, so a fault both passes shared
	// would still fail the test.
	requireAuthoredNode(t, deferred, document.address("c9"), DecisionSupertag, graphstore.StateLive)
	requireAuthoredNode(t, deferred, document.address("r-gone"), BlockSupertag, graphstore.StateGone)
	for _, id := range added {
		requireAuthoredNode(t, deferred, document.address(id), BlockSupertag, graphstore.StateLive)
	}
	for _, placed := range []struct{ id, parentKind, parent string }{
		{"t1", BlockNodeKind, document.address("k-inner")},
		{"k-inner", BlockNodeKind, document.address(list)},
		{list, BlockNodeKind, document.address("k-outer")},
		{"k-outer", graphstore.KindArtifact, document.refKey},
	} {
		relation := authoredRelation{fromKind: BlockNodeKind, fromID: document.address(placed.id), kind: graphstore.TuplePartOf, toKind: placed.parentKind, toID: placed.parent}
		if asserted, held := deferred.current[relation]; !held || !asserted {
			t.Errorf("the deferred write places %s at %v (held %t), want its part_of to %s %s", placed.id, asserted, held, placed.parentKind, placed.parent)
		}
	}
	served := authoredRelation{fromKind: BlockNodeKind, fromID: document.address("t1"), kind: servesKindForTest, toKind: BlockNodeKind, toID: document.address("r1")}
	if asserted, held := deferred.current[served]; !held || !asserted {
		t.Errorf("the plan task's serves of the requirement reads %t (held %t), want it asserted", asserted, held)
	}
	retired := authoredRelation{fromKind: BlockNodeKind, fromID: document.address("c9"), kind: servesKindForTest, toKind: BlockNodeKind, toID: document.address("r1")}
	if asserted, held := deferred.current[retired]; !held || asserted {
		t.Errorf("the decision retyped from a check serves the requirement at %t (held %t), want that serves retracted", asserted, held)
	}
	for _, kind := range []string{TupleInDocument, graphstore.TuplePartOf} {
		relation := authoredRelation{fromKind: BlockNodeKind, fromID: document.address("r-gone"), kind: kind, toKind: graphstore.KindArtifact, toID: document.refKey}
		if asserted, held := deferred.current[relation]; !held || !asserted {
			t.Errorf("the removed requirement's %s reads %t (held %t), want it kept on the gone node", kind, asserted, held)
		}
	}

	// The block index the reconciliation runs over version 2 keeps every node the deferred write
	// stated whole and every relation it stated at its value; a tuple it appends of one of those
	// relations states the same value again.
	indexWhole(t, database, document, 2, second, secondRecord)
	reconciled := readAuthored(t, database.Pool, document, ids)
	for _, finding := range authoredNodeDifferences("the deferred write", deferred, "the block index after it", reconciled) {
		t.Error(finding)
	}
	repeats, findings := authoredKept("the block index after the deferred write", deferred, reconciled)
	for _, finding := range findings {
		t.Error(finding)
	}
	t.Logf("the block index after the deferred write appended %d tuple(s) that state again a relation the write stated: %v", len(repeats), repeats)
}

// authoredRelation is one relation of the store: its near end, its kind and its far end.
type authoredRelation struct{ fromKind, fromID, kind, toKind, toID string }

// authoredTuple is one graph_tuples row a read holds.
type authoredTuple struct {
	relation    authoredRelation
	seq         int64
	asserted    bool
	sourceEvent int64
}

// authoredRead is what readAuthored read of some blocks of a document: each node's graph_nodes
// row whole, by address; every tuple out of them, and every prevented_by into them, in log order;
// the value of each relation those tuples state now, the asserted of its newest tuple; and how
// many document_blocks rows each block holds.
type authoredRead struct {
	nodes   map[string]string
	tuples  []authoredTuple
	current map[authoredRelation]bool
	rows    map[string]int
}

// readAuthored reads through q what authoredRead holds of the blocks ids of document.
func readAuthored(t *testing.T, q store.Queryer, document parentDocument, ids []string) authoredRead {
	t.Helper()
	ctx := context.Background()
	addresses := make([]string, len(ids))
	for index, id := range ids {
		addresses[index] = document.address(id)
	}
	read := authoredRead{nodes: map[string]string{}, current: map[authoredRelation]bool{}, rows: map[string]int{}}
	found, err := q.Query(ctx, `select n.id, to_jsonb(n)::text from graph_nodes n where n.kind = $1 and n.id = any($2::text[])`, BlockNodeKind, addresses)
	if err != nil {
		t.Fatalf("read the nodes of %v: %v", ids, err)
	}
	for found.Next() {
		var address, row string
		if err := found.Scan(&address, &row); err != nil {
			found.Close()
			t.Fatalf("read the nodes of %v: %v", ids, err)
		}
		read.nodes[address] = row
	}
	if err := found.Err(); err != nil {
		t.Fatalf("read the nodes of %v: %v", ids, err)
	}
	found, err = q.Query(ctx, `
		select t.from_kind, t.from_id, t.kind, t.to_kind, t.to_id, t.seq, t.asserted, t.source_event from graph_tuples t
		where t.from_kind = $1 and t.from_id = any($2::text[]) and t.to_kind <> $3
		   or t.to_kind = $1 and t.to_id = any($2::text[]) and t.kind = $4
		order by t.seq
	`, BlockNodeKind, addresses, graphstore.KindValue, graphstore.TuplePreventedBy)
	if err != nil {
		t.Fatalf("read the tuples of %v: %v", ids, err)
	}
	read.tuples, err = pgx.CollectRows(found, func(row pgx.CollectableRow) (authoredTuple, error) {
		var tuple authoredTuple
		relation := &tuple.relation
		err := row.Scan(&relation.fromKind, &relation.fromID, &relation.kind, &relation.toKind, &relation.toID, &tuple.seq, &tuple.asserted, &tuple.sourceEvent)
		return tuple, err
	})
	if err != nil {
		t.Fatalf("read the tuples of %v: %v", ids, err)
	}
	for _, tuple := range read.tuples {
		read.current[tuple.relation] = tuple.asserted
	}
	found, err = q.Query(ctx, `select block_id, count(*) from document_blocks where artifact_id = $1::uuid and block_id = any($2::text[]) group by block_id`,
		document.artifact, ids)
	if err != nil {
		t.Fatalf("read the rows of %v: %v", ids, err)
	}
	for found.Next() {
		var id string
		var count int
		if err := found.Scan(&id, &count); err != nil {
			found.Close()
			t.Fatalf("read the rows of %v: %v", ids, err)
		}
		read.rows[id] = count
	}
	if err := found.Err(); err != nil {
		t.Fatalf("read the rows of %v: %v", ids, err)
	}
	return read
}

// authoredNodeDifferences is each node a holds whose graph_nodes row b does not hold whole.
func authoredNodeDifferences(aName string, a authoredRead, bName string, b authoredRead) []string {
	var findings []string
	for _, address := range slices.Sorted(maps.Keys(a.nodes)) {
		if row, held := b.nodes[address]; !held || row != a.nodes[address] {
			findings = append(findings, fmt.Sprintf("%s holds the node %s as %s, where %s holds %s", bName, address, row, aName, a.nodes[address]))
		}
	}
	return findings
}

// authoredRelationDifferences is each relation of kinds that one of a and b states and the other
// does not state at the same value.
func authoredRelationDifferences(aName string, a authoredRead, bName string, b authoredRead, kinds []string) []string {
	var findings []string
	for _, pair := range []struct {
		name, other string
		read, held  authoredRead
	}{{aName, bName, a, b}, {bName, aName, b, a}} {
		for relation, asserted := range pair.read.current {
			if !slices.Contains(kinds, relation.kind) {
				continue
			}
			if value, held := pair.held.current[relation]; !held || value != asserted {
				findings = append(findings, fmt.Sprintf("%s states %+v at %t, where %s states it at %t (held %t)", pair.name, relation, asserted, pair.other, value, held))
			}
		}
	}
	slices.Sort(findings)
	return findings
}

// authoredKept is, of the tuples after appended past what before held, each one of a relation
// before stated that states its value again, as its kind and source_event, and a finding for each
// one that states another value, and for each relation before stated whose value after does not
// hold.
func authoredKept(where string, before, after authoredRead) ([]string, []string) {
	var findings, repeats []string
	var last int64
	for _, tuple := range before.tuples {
		last = max(last, tuple.seq)
	}
	for _, tuple := range after.tuples {
		value, stated := before.current[tuple.relation]
		if tuple.seq <= last || !stated {
			continue
		}
		if tuple.asserted != value {
			findings = append(findings, fmt.Sprintf("%s appended %+v at %t, where the write stated it at %t", where, tuple.relation, tuple.asserted, value))
			continue
		}
		repeats = append(repeats, fmt.Sprintf("%s source_event=%d", tuple.relation.kind, tuple.sourceEvent))
	}
	for relation, value := range before.current {
		if now, held := after.current[relation]; !held || now != value {
			findings = append(findings, fmt.Sprintf("%s holds %+v at %t, where the write stated it at %t", where, relation, now, value))
		}
	}
	slices.Sort(findings)
	return repeats, findings
}

// requireAuthoredNode fails the test unless read holds the node at address under supertag at
// state.
func requireAuthoredNode(t *testing.T, read authoredRead, address, supertag, state string) {
	t.Helper()
	var node struct {
		Supertag string `json:"supertag"`
		State    string `json:"state"`
	}
	if row, held := read.nodes[address]; !held || json.Unmarshal([]byte(row), &node) != nil || node.Supertag != supertag || node.State != state {
		t.Errorf("the node %s reads %q, want it %s under the supertag %s", address, read.nodes[address], state, supertag)
	}
}

// blockStandVersion is the version document_block_versions says the document's blocks stand at,
// nil while it owes its block index.
func blockStandVersion(t *testing.T, database *store.Store, artifactID string) *int {
	t.Helper()
	var version *int
	if err := database.Pool.QueryRow(context.Background(),
		`select version from document_block_versions where artifact_id = $1::uuid`, artifactID).Scan(&version); err != nil {
		t.Fatalf("read the block index of %s: %v", artifactID, err)
	}
	return version
}
