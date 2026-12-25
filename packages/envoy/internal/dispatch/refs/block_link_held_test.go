package refs

import (
	"context"
	"encoding/json"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

var heldSeedWriter = model.Actor{Kind: "user", ID: "alice"}

type heldShapedSeed struct {
	database    *store.Store
	spec, notes parentDocument
	ask         string
	shaped      Target
}

// seedHeldShaped writes BLKREC-1's spec-md through the block index: its blocks are the requirement
// r1, the callout c1 and the answered ask a1, which shaped r1, so the ask's node states the shaped
// tie and spec-md's block_refs row of it names that node. BLKPRIV is private and alice's, and holds
// notes-md, which has no version yet; every other project is public.
func seedHeldShaped(t *testing.T) heldShapedSeed {
	t.Helper()
	database := storetest.Open(t)
	spec := newParentDocument(t, database, "REC", "spec-md")
	requirement := "dispatch://" + spec.issue + "/artifact/spec-md#b-r1"
	ref, parsed := text.ParseRef(requirement, text.Origins{})
	shaped, targeted := TargetOf(ref)
	if !parsed || !targeted {
		t.Fatalf("read %s as a block's address: parsed %t, targeted %t", requirement, parsed, targeted)
	}
	version := renderTypedVersion(t, ":::requirement{#r1}\nThe requirement.\n:::\n\n"+
		":::callout{#c1 kind=\"note\" title=\"T\"}\nA note.\n:::\n\n"+
		":::ask{#a1 shaped=\""+requirement+"\"}\nWhich transport?\n:::\n")
	record := spec.writeVersion(t, 1, version.markdown, heldSeedWriter)
	ask := answeredAsk(t, spec, "a1", record.at)
	indexWhole(t, database, spec, 1, version, record)

	notes := newParentDocument(t, database, "PRIV", "notes-md")
	if _, err := database.Pool.Exec(context.Background(), `update projects set owner = 'alice', visibility = 'private' where key = $1`,
		parentProject("PRIV")); err != nil {
		t.Fatalf("make %s private: %v", parentProject("PRIV"), err)
	}
	return heldShapedSeed{database: database, spec: spec, notes: notes, ask: ask, shaped: shaped}
}

func heldProjects(t *testing.T, pool *store.Pool, publicOnly bool) []string {
	t.Helper()
	return heldColumn(t, pool, "read the projects", `select key from projects where not $1 or visibility = 'public' order by key`, publicOnly)
}

func heldColumn(t *testing.T, pool *store.Pool, what, statement string, args ...any) []string {
	t.Helper()
	rows, err := pool.Query(context.Background(), statement, args...)
	if err != nil {
		t.Fatalf("%s: %v", what, err)
	}
	values, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("%s: %v", what, err)
	}
	return values
}

func heldEdges(t *testing.T, pool *store.Pool, who model.Actor, query Query) []Edge {
	t.Helper()
	edges, err := Edges(context.Background(), pool, who, query)
	if err != nil {
		t.Fatalf("read the edges %s of %s %s for %+v: %v", query.Direction, query.Kind, query.ID, who, err)
	}
	return edges
}

func heldNodeLine(t *testing.T, pool *store.Pool, who model.Actor, query Query) string {
	t.Helper()
	node, found, err := Node(context.Background(), pool, who, query.Kind, query.ID, query.Kind == graphstore.KindArtifact && query.Direction == "in")
	if err != nil {
		t.Fatalf("resolve the node %s %s for %+v: %v", query.Kind, query.ID, who, err)
	}
	if !found {
		return ""
	}
	encoded, err := json.Marshal(node)
	if err != nil {
		t.Fatalf("encode the node %+v: %v", node, err)
	}
	return string(encoded)
}

func heldEdgeLines(t *testing.T, edges []Edge) []string {
	t.Helper()
	lines := make([]string, 0, len(edges))
	for _, edge := range edges {
		encoded, err := json.Marshal(edge.GraphEdge)
		if err != nil {
			t.Fatalf("encode the edge %+v: %v", edge.GraphEdge, err)
		}
		lines = append(lines, string(encoded))
	}
	slices.Sort(lines)
	return lines
}

func heldClosureLines(t *testing.T, pool *store.Pool, who model.Actor, issue string) []string {
	t.Helper()
	references, err := Closure(context.Background(), pool, who, issue, text.Origins{})
	if err != nil {
		t.Fatalf("read the closure of %s for %+v: %v", issue, who, err)
	}
	var lines []string
	add := func(what string, value any) {
		encoded, err := json.Marshal(value)
		if err != nil {
			t.Fatalf("encode the %s %+v of %s's closure: %v", what, value, issue, err)
		}
		lines = append(lines, what+" "+string(encoded))
	}
	for _, member := range references.Members {
		add("member", member)
	}
	for _, link := range references.Links {
		add("link", link)
	}
	for _, link := range references.LinkedFrom {
		add("linked_from", link)
	}
	slices.Sort(lines)
	return lines
}

func describeHeldQuery(query Query) string {
	described := query.Direction + " " + query.Kind + " " + query.ID
	if query.WholeDocuments {
		described += " (whole documents)"
	}
	return described
}

// TestAHeldReadListsAnAnsweredAsksShapedEdgeAsTheUnheldReadDoes holds the inbound read of a
// document whose block an answered ask shaped to the tie the ask's node states, whose block_refs
// row names the ask's node rather than a block: the read lists the ask's shaped edge at the block
// for the server's reader; alice, whose viewer is held but who may read every project, reads what
// the server's reader reads; and bob, who may read the public projects alone, still reads the
// edge, since nothing hides the ask or the block from him.
func TestAHeldReadListsAnAnsweredAsksShapedEdgeAsTheUnheldReadDoes(t *testing.T) {
	t.Parallel()
	seed := seedHeldShaped(t)
	pool := seed.database.Pool
	query := Query{Direction: "in", Kind: graphstore.KindArtifact, ID: seed.spec.refKey}
	listsShaped := func(edges []Edge) bool {
		return slices.ContainsFunc(edges, func(edge Edge) bool {
			return edge.Kind == TupleShaped && edge.Node.Kind == graphstore.KindAsk && edge.Node.ID == seed.ask &&
				edge.Block != nil && edge.Block.ID == seed.shaped.ID
		})
	}

	server := heldEdges(t, pool, model.ServerReader, query)
	if !listsShaped(server) {
		t.Fatalf("the server's reader reads the edges into %s\n\t%v\nwith no shaped edge from the ask %s at %s, so this test would prove nothing",
			seed.spec.refKey, heldEdgeLines(t, server), seed.ask, seed.shaped.ID)
	}
	alice := model.Actor{Kind: "user", ID: "alice",
		Viewer: &model.Viewer{Person: "alice", Open: true, AnyPrivate: true, Sees: heldProjects(t, pool, false)}}
	bob := model.Actor{Kind: "user", ID: "bob",
		Viewer: &model.Viewer{Open: true, AnyPrivate: true, Sees: heldProjects(t, pool, true)}}

	aliceEdges := heldEdges(t, pool, alice, query)
	if !listsShaped(aliceEdges) {
		t.Errorf("alice, held, reads no shaped edge from the ask %s at %s into %s, which the server's reader reads", seed.ask, seed.shaped.ID, seed.spec.refKey)
	}
	if got, want := heldEdgeLines(t, aliceEdges), heldEdgeLines(t, server); !slices.Equal(got, want) {
		t.Errorf("alice, held, reads the edges into %s apart from the server's reader: %s", seed.spec.refKey, lineDiff(got, want))
	}
	if bobEdges := heldEdges(t, pool, bob, query); !listsShaped(bobEdges) {
		t.Errorf("bob, who may read the public projects, reads the edges into %s\n\t%v\nwith no shaped edge from the ask %s at %s",
			seed.spec.refKey, heldEdgeLines(t, bobEdges), seed.ask, seed.shaped.ID)
	}
}

// TestEachHeldStatementAnswersAReaderWhoSeesEveryRowAsTheUnheldOne holds every held statement of
// the graph read to the unheld one for a reader whose viewer is held but may read every project.
// The seed holds a block_refs row of each node kind the store writes - a block's link that names
// its node, a link in a row that names no node, and an answered ask's shaped, which names the ask's
// node - a typed pointer whose target's type its attribute lists and one whose target's type it
// does not, and a private document's block reserved for alice. Each issue, document, block and ask
// resolves alike for the held reader and for the same reader with a viewer that sees every row, and
// each one it resolves, as a route resolves the node it reads first, answers both alike: Edges in
// and out, the whole-documents read of a document, and the Closure of each issue. The readers are
// alice, and a reader who proves no author against the server's reader.
func TestEachHeldStatementAnswersAReaderWhoSeesEveryRowAsTheUnheldOne(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	seed := seedHeldShaped(t)
	database, pool, spec := seed.database, seed.database.Pool, seed.spec
	specURL := "dispatch://" + spec.issue + "/artifact/spec-md#b-"

	checks := newParentDocument(t, database, "CHK", "checks-md")
	checks.indexWhole(t, 1, renderTypedVersion(t, ":::check{#k1 serves=\""+specURL+"r1\" surface=\"api\"}\nThe first check.\n:::\n\n"+
		":::check{#k2 serves=\""+specURL+"c1\" surface=\"api\"}\nThe second check.\n:::\n\n"+
		"See "+specURL+"r1 under dispatch://"+spec.issue+" now.\n\n"+
		":::callout{#n1 kind=\"note\" title=\"T\"}\nAn older note.\n:::\n"), heldSeedWriter)
	if _, err := pool.Exec(ctx, `
		insert into block_refs (artifact_id, block_id, from_node, to_kind, to_id, kind, created_version)
		values ($1::uuid, 'n1', $2, 'issue', $3, 'mentions', 1)`, checks.artifact, checks.address("n1"), spec.issue); err != nil {
		t.Fatalf("write n1's link as a build before the store wrote it: %v", err)
	}

	private := renderTypedVersion(t, "A private note on "+specURL+"r1 here.\n\nAnother note on dispatch://"+spec.issue+" here.\n")
	seed.notes.indexWhole(t, 1, private, heldSeedWriter)
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the reservation: %v", err)
	}
	defer tx.Rollback(context.WithoutCancel(ctx))
	reserveForAuthor(t, tx, BlockNodeKind, seed.notes.address(private.blocks[0].ID))
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the reservation: %v", err)
	}

	if got := heldColumn(t, pool, "read the node kinds block_refs names", `select distinct coalesce(node_kind, '') from block_refs order by 1`); !slices.Equal(got, []string{"", graphstore.KindAsk, BlockNodeKind}) {
		t.Fatalf("block_refs names the node kinds %q, want a row that names none, an ask's and a block's, so the oracle would compare nothing of the missing ones", got)
	}
	if got, want := heldColumn(t, pool, "read the typed pointers", `select from_node || ' serves ' || to_id from block_refs where kind = 'serves' order by 1`),
		[]string{checks.address("k1") + " serves " + spec.address("r1"), checks.address("k2") + " serves " + spec.address("c1")}; !slices.Equal(got, want) {
		t.Fatalf("block_refs holds the pointers %q, want %q", got, want)
	}

	var reads []Query
	issues := heldColumn(t, pool, "read the issues", `select key from issues order by key`)
	for _, issue := range issues {
		reads = append(reads, Query{Direction: "in", Kind: "issue", ID: issue}, Query{Direction: "out", Kind: "issue", ID: issue})
	}
	for _, document := range heldColumn(t, pool, "read the documents' ref_keys", `select ref_key from artifacts order by ref_key`) {
		reads = append(reads, Query{Direction: "in", Kind: graphstore.KindArtifact, ID: document},
			Query{Direction: "in", Kind: graphstore.KindArtifact, ID: document, WholeDocuments: true})
	}
	for _, document := range heldColumn(t, pool, "read the documents' ids", `select id::text from artifacts order by ref_key`) {
		reads = append(reads, Query{Direction: "out", Kind: graphstore.KindArtifact, ID: document})
	}
	for _, block := range heldColumn(t, pool, "read the blocks", `select node_id from document_blocks order by node_id`) {
		reads = append(reads, Query{Direction: "in", Kind: BlockNodeKind, ID: block}, Query{Direction: "out", Kind: BlockNodeKind, ID: block})
	}
	for _, ask := range heldColumn(t, pool, "read the asks", `select id::text from asks order by id`) {
		reads = append(reads, Query{Direction: "in", Kind: graphstore.KindAsk, ID: ask}, Query{Direction: "out", Kind: graphstore.KindAsk, ID: ask})
	}

	every := heldProjects(t, pool, false)
	for _, pair := range []struct {
		name         string
		unheld, held model.Actor
	}{
		{"alice", model.Actor{Kind: "user", ID: "alice", Viewer: model.ServerViewer},
			model.Actor{Kind: "user", ID: "alice", Viewer: &model.Viewer{Person: "alice", Open: true, AnyPrivate: true, Sees: every}}},
		{"a reader who proves no author", model.ServerReader,
			model.Actor{Viewer: &model.Viewer{Open: true, AnyPrivate: true, Sees: every}}},
	} {
		t.Run(pair.name, func(t *testing.T) {
			for _, query := range reads {
				heldNode, unheldNode := heldNodeLine(t, pool, pair.held, query), heldNodeLine(t, pool, pair.unheld, query)
				if heldNode != unheldNode {
					t.Errorf("Node %s: the held read resolves %q, the unheld one %q", describeHeldQuery(query), heldNode, unheldNode)
					continue
				}
				if heldNode == "" {
					continue
				}
				got, want := heldEdgeLines(t, heldEdges(t, pool, pair.held, query)), heldEdgeLines(t, heldEdges(t, pool, pair.unheld, query))
				if !slices.Equal(got, want) {
					t.Errorf("Edges %s: the held read answers apart from the unheld one: %s", describeHeldQuery(query), lineDiff(got, want))
				}
			}
			for _, issue := range issues {
				if got, want := heldClosureLines(t, pool, pair.held, issue), heldClosureLines(t, pool, pair.unheld, issue); !slices.Equal(got, want) {
					t.Errorf("Closure of %s: the held read answers apart from the unheld one: %s", issue, lineDiff(got, want))
				}
			}
		})
	}
}
