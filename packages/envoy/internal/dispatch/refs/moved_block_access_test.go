package refs

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

const (
	movedBlock        = "MOV-1/moved-a#b1"
	movedPrivateBlock = "PRIV-1/secret#b1"
	movedSecondBlock  = "MOV-2/moved-b#b1"
	movedBesideBlock  = "MOV-2/beside-b#b1"
	movedNoBlock      = "MOV-9/none#b1"
	movedKeptDocument = "MOV-3/kept"
	movedKeptBlock    = movedKeptDocument + "#b1"

	movedPrivateLens      = "acce5500-0000-4000-8000-000000000901"
	movedPrivateLensOther = "acce5500-0000-4000-8000-000000000902"
	movedPrivateRisk      = "acce5500-0000-4000-8000-000000000903"
	movedPrivateRiskOther = "acce5500-0000-4000-8000-000000000904"
	movedKeptLens         = "acce5500-0000-4000-8000-000000000905"
	movedKeptLensOther    = "acce5500-0000-4000-8000-000000000906"
	movedKeptRisk         = "acce5500-0000-4000-8000-000000000907"
	movedKeptRiskOther    = "acce5500-0000-4000-8000-000000000908"
)

var (
	movedOutsider = model.Actor{Kind: "user", ID: "bob", Viewer: &model.Viewer{Open: true, AnyPrivate: true, Sees: []string{"MOV"}}}
	movedInsider  = model.Actor{Kind: "user", ID: "alice",
		Viewer: &model.Viewer{Person: "alice", Open: true, AnyPrivate: true, Sees: []string{"MOV", "PRIV"}}}
	movedServerViewed = model.Actor{Kind: "user", ID: "bob", Viewer: model.ServerViewer}
)

// seedMovedBlockAccess writes the planner's MOV-1 and MOV-2 (PRIV private and alice's, MOV
// public): moved-a, whose block cites MOV-1 beside the block of PRIV-1/secret, and moved-b, whose
// block cites MOV-2 beside beside-b's block, which is reserved for alice; both documents then move
// to MOV-3, so each block keeps a node id that names no document. moved-a's block also cites MOV-4
// to MOV-8, each beside one other citer: a removed block of a readable document (MOV-4), an id that
// names no document (MOV-5), a removed block of PRIV-1/secret (MOV-6), an id that names PRIV-1/secret
// and no block of it (MOV-7), and the block of MOV-3/kept, a document reserved for alice whose block
// is not reserved (MOV-8). Each block of MOV-3/open cites moved-a's block beside another address:
// PRIV-1/secret's block, beside-b's block, and an address no document holds. The lenses and risks are
// bare graph rows of MOV, each pair with one parent on moved-a's block and one on a block of
// PRIV-1/secret or of MOV-3/kept.
func seedMovedBlockAccess(t *testing.T, ctx context.Context, pool *store.Pool) {
	t.Helper()
	const alice = `'{"kind":"user","id":"alice"}'::jsonb`
	node := func(kind, id string) string {
		return `('` + kind + `', '` + id + `', '` + kind + `', 'project', 'live', now(), ` + alice + `, 0, 'MOV', null)`
	}
	partOf := func(fromKind, fromID, block string) string {
		return `('` + fromKind + `', '` + fromID + `', 'part_of', '` + BlockNodeKind + `', '` + block + `', now(), ` + alice + `, 0, true)`
	}
	seedInOneTransaction(t, ctx, pool, "moved block access fixture", []struct{ what, statement string }{
		{"create the projects", `insert into projects (key, name, default_assignee, owner, visibility) values
			('PRIV', 'PRIV', 'alice', 'alice', 'private'), ('MOV', 'MOV', 'alice', null, 'public')`},
		{"create the issues", `insert into issues (key, project_key, number, title, created_by, rank)
			select 'PRIV-1', 'PRIV', 1, 'Private 1', ` + alice + `, 'U'
			union all
			select 'MOV-' || n, 'MOV', n, 'Move ' || n, ` + alice + `, 'U' from generate_series(1, 8) n`},
		{"create the documents", `insert into artifacts (id, issue_key, project_key, slug, name, kind, created_by)
			select md5(d.slug)::uuid, d.issue_key, d.project_key, d.slug, d.slug, 'doc', ` + alice + `
			from (values ('moved-a', 'MOV-1', 'MOV'), ('secret', 'PRIV-1', 'PRIV'), ('moved-b', 'MOV-2', 'MOV'),
				('beside-b', 'MOV-2', 'MOV'), ('open', 'MOV-3', 'MOV'), ('kept', 'MOV-3', 'MOV')) d (slug, issue_key, project_key)`},
		{"version the documents", `insert into artifact_versions (artifact_id, number, authors)
			select id, 1, '[{"kind":"user","id":"alice"}]' from artifacts`},
		{"index the documents' blocks", `insert into document_blocks (artifact_id, block_id, node_id, type, text_sha256, excerpt, changed_version, changed_at)
			select a.id, b.block_id, a.ref_key || '#' || b.block_id, 'paragraph', 'sha', 'Block of ' || a.slug, 1, now()
			from artifacts a join (values ('moved-a', 'b1'), ('secret', 'b1'), ('moved-b', 'b1'), ('beside-b', 'b1'),
				('open', 'b1'), ('open', 'b2'), ('open', 'b3'), ('kept', 'b1')) b (slug, block_id) on b.slug = a.slug`},
		{"link the blocks, the removed ones among them", `insert into block_refs (artifact_id, block_id, from_node, to_kind, to_id, kind, created_version)
			select a.id, l.block_id, a.ref_key || '#' || l.block_id, l.to_kind, l.to_id, 'mentions', 1
			from artifacts a join (values
				('moved-a', 'b1', 'issue', 'MOV-1'), ('moved-a', 'b1', 'issue', 'MOV-4'), ('moved-a', 'b1', 'issue', 'MOV-5'),
				('moved-a', 'b1', 'issue', 'MOV-6'), ('moved-a', 'b1', 'issue', 'MOV-7'), ('moved-a', 'b1', 'issue', 'MOV-8'),
				('secret', 'b1', 'issue', 'MOV-1'), ('secret', 'b9', 'issue', 'MOV-6'),
				('moved-b', 'b1', 'issue', 'MOV-2'), ('beside-b', 'b1', 'issue', 'MOV-2'),
				('open', 'b9', 'issue', 'MOV-4'),
				('open', 'b1', 'block', '` + movedBlock + `'), ('open', 'b1', 'block', '` + movedPrivateBlock + `'),
				('open', 'b2', 'block', '` + movedBlock + `'), ('open', 'b2', 'block', '` + movedBesideBlock + `'),
				('open', 'b3', 'block', '` + movedBlock + `'), ('open', 'b3', 'block', '` + movedNoBlock + `'),
				('kept', 'b1', 'issue', 'MOV-8')
			) l (slug, block_id, to_kind, to_id) on l.slug = a.slug`},
		{"cite from ids that name no block", `insert into refs (from_kind, from_id, to_kind, to_id, kind) values
			('block', '` + movedNoBlock + `', 'issue', 'MOV-5', 'mentions'),
			('block', 'PRIV-1/secret#b7', 'issue', 'MOV-7', 'mentions')`},
		{"move the documents", `update artifacts set issue_key = 'MOV-3' where slug in ('moved-a', 'moved-b')`},
		{"store the lenses and the risks", `insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event, project_key, parties) values
			` + strings.Join([]string{
			node(graphstore.KindLens, movedPrivateLens), node(graphstore.KindLens, movedPrivateLensOther),
			node(graphstore.KindRisk, movedPrivateRisk), node(graphstore.KindRisk, movedPrivateRiskOther),
			node(graphstore.KindLens, movedKeptLens), node(graphstore.KindLens, movedKeptLensOther),
			node(graphstore.KindRisk, movedKeptRisk), node(graphstore.KindRisk, movedKeptRiskOther),
		}, ",\n\t\t\t")},
		{"place them", `insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted) values
			` + strings.Join([]string{
			partOf(graphstore.KindLens, movedPrivateLens, movedBlock), partOf(graphstore.KindLens, movedPrivateLensOther, movedPrivateBlock),
			partOf(graphstore.KindRisk, movedPrivateRisk, movedBlock), partOf(graphstore.KindRisk, movedPrivateRiskOther, movedPrivateBlock),
			partOf(graphstore.KindLens, movedKeptLens, movedBlock), partOf(graphstore.KindLens, movedKeptLensOther, movedKeptBlock),
			partOf(graphstore.KindRisk, movedKeptRisk, movedBlock), partOf(graphstore.KindRisk, movedKeptRiskOther, movedKeptBlock),
		}, ",\n\t\t\t")},
	})
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the reservations: %v", err)
	}
	defer tx.Rollback(context.WithoutCancel(ctx))
	reserveForAuthor(t, tx, BlockNodeKind, movedBesideBlock)
	reserveForAuthor(t, tx, graphstore.KindArtifact, movedKeptDocument)
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the reservations: %v", err)
	}
}

// TestAWithheldBlockDecidesNoVisibleMovedBlock holds the moved-block rule to the data without the
// blocks a reader may not read. A block of a document that moved keeps a node id that names no
// document: a batch of that one id draws it, and a batch of two or more draws it only where another
// id names its document's current ref_key. On an inbound read a citing block the reader may not read
// - of PRIV, reserved for alice, or of a document reserved for alice - is no row of the edge
// statement, as on the data without it, so it never reaches the batch the moved block is decided
// over; the loader answers no such block, and counts it as an address no block holds, as an id
// that names no block counts. A removed block or such an id the reader may read, and on an outbound
// read a hidden address the readable block's text holds, still decides as at the base. alice reads
// as at the base.
func TestAWithheldBlockDecidesNoVisibleMovedBlock(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	seedMovedBlockAccess(t, ctx, database.Pool)
	pool := database.Pool

	blocksIn := func(t *testing.T, who model.Actor, query Query) []string {
		t.Helper()
		edges, err := Edges(ctx, pool, who, query)
		if err != nil {
			t.Fatalf("read the edges of %+v for %s: %v", query, who.ID, err)
		}
		blocks := []string{}
		for _, edge := range edges {
			if edge.Node.Kind == BlockNodeKind {
				blocks = append(blocks, edge.Node.ID)
			}
		}
		slices.Sort(blocks)
		return blocks
	}
	resolved := func(t *testing.T, who model.Actor, kind string, ids ...string) map[[2]string]resolvedNode {
		t.Helper()
		rows := make([]edgeRow, 0, len(ids))
		for _, id := range ids {
			rows = append(rows, edgeRow{otherKind: kind, otherID: id})
		}
		nodes, err := resolveNodes(ctx, pool, who, false, allScopes, rows)
		if err != nil {
			t.Fatalf("resolve the %s nodes %v for %s: %v", kind, ids, who.ID, err)
		}
		return nodes
	}
	blocksResolved := func(t *testing.T, who model.Actor, ids ...string) []string {
		t.Helper()
		blocks := []string{}
		for key := range resolved(t, who, BlockNodeKind, ids...) {
			if key[0] == BlockNodeKind {
				blocks = append(blocks, key[1])
			}
		}
		slices.Sort(blocks)
		return blocks
	}
	type reader struct {
		name string
		who  model.Actor
	}
	var (
		bobHeld      = reader{"bob, held", movedOutsider}
		bobNotHeld   = reader{"bob, not held", openOutsider}
		bobServer    = reader{"bob, with the server's viewer", movedServerViewed}
		aliceHeld    = reader{"alice, held", movedInsider}
		aliceNotHeld = reader{"alice, not held", openInsider}
	)
	none := []string{}
	type read struct {
		reader reader
		what   string
		got    func(t *testing.T, who model.Actor) []string
		want   []string
	}
	edgesIn := func(issue string) func(t *testing.T, who model.Actor) []string {
		return func(t *testing.T, who model.Actor) []string {
			return blocksIn(t, who, Query{Direction: "in", Kind: "issue", ID: issue})
		}
	}
	edgesOut := func(block string) func(t *testing.T, who model.Actor) []string {
		return func(t *testing.T, who model.Actor) []string {
			return blocksIn(t, who, Query{Direction: "out", Kind: BlockNodeKind, ID: block})
		}
	}
	resolve := func(ids ...string) func(t *testing.T, who model.Actor) []string {
		return func(t *testing.T, who model.Actor) []string { return blocksResolved(t, who, ids...) }
	}
	check := func(t *testing.T, reads []read) {
		t.Helper()
		for _, one := range reads {
			if got := one.got(t, one.reader.who); !slices.Equal(got, one.want) {
				t.Errorf("%s: %s draws the blocks %v, want %v", one.reader.name, one.what, got, one.want)
			}
		}
	}

	t.Run("the first moved document", func(t *testing.T) {
		check(t, []read{
			{bobHeld, "Edges in MOV-1", edgesIn("MOV-1"), []string{movedBlock}},
			{aliceHeld, "Edges in MOV-1", edgesIn("MOV-1"), []string{movedPrivateBlock}},
		})
	})
	t.Run("the second moved document", func(t *testing.T) {
		check(t, []read{
			{bobHeld, "Edges in MOV-2", edgesIn("MOV-2"), []string{movedSecondBlock}},
			{bobServer, "Edges in MOV-2", edgesIn("MOV-2"), []string{movedSecondBlock}},
			{aliceHeld, "Edges in MOV-2", edgesIn("MOV-2"), []string{movedBesideBlock}},
		})
	})
	t.Run("an id no block holds", func(t *testing.T) {
		check(t, []read{
			{bobHeld, "resolveNodes of the moved block beside " + movedNoBlock, resolve(movedBlock, movedNoBlock), none},
			{aliceHeld, "resolveNodes of the moved block beside " + movedNoBlock, resolve(movedBlock, movedNoBlock), none},
		})
	})
	t.Run("a removed block of a readable document and a stale id", func(t *testing.T) {
		check(t, []read{
			{bobHeld, "Edges in MOV-4, beside a removed block of MOV-3/open", edgesIn("MOV-4"), none},
			{aliceHeld, "Edges in MOV-4, beside a removed block of MOV-3/open", edgesIn("MOV-4"), none},
			{bobHeld, "Edges in MOV-5, beside " + movedNoBlock, edgesIn("MOV-5"), none},
			{aliceHeld, "Edges in MOV-5, beside " + movedNoBlock, edgesIn("MOV-5"), none},
		})
	})
	t.Run("a removed block of a document of PRIV and an id of one", func(t *testing.T) {
		check(t, []read{
			{bobHeld, "Edges in MOV-6, beside a removed block of PRIV-1/secret", edgesIn("MOV-6"), []string{movedBlock}},
			{aliceHeld, "Edges in MOV-6, beside a removed block of PRIV-1/secret", edgesIn("MOV-6"), none},
			{bobHeld, "Edges in MOV-7, beside PRIV-1/secret#b7", edgesIn("MOV-7"), []string{movedBlock}},
			{aliceHeld, "Edges in MOV-7, beside PRIV-1/secret#b7", edgesIn("MOV-7"), none},
		})
	})
	t.Run("an outbound read", func(t *testing.T) {
		check(t, []read{
			{bobHeld, "Edges out of MOV-3/open#b1, citing the moved block beside a block of PRIV", edgesOut("MOV-3/open#b1"), none},
			{bobNotHeld, "Edges out of MOV-3/open#b2, citing the moved block beside a block reserved for alice", edgesOut("MOV-3/open#b2"), none},
			{bobHeld, "Edges out of MOV-3/open#b3, citing the moved block beside an address no document holds", edgesOut("MOV-3/open#b3"), none},
		})
	})
	t.Run("a block of a document reserved for alice", func(t *testing.T) {
		var reads []read
		for _, bob := range []reader{bobHeld, bobNotHeld} {
			reads = append(reads,
				read{bob, "resolveNodes of " + movedKeptBlock + " beside the moved block", resolve(movedKeptBlock, movedBlock), none},
				read{bob, "resolveNodes of " + movedKeptBlock + " alone", resolve(movedKeptBlock), none},
				read{bob, "Edges in MOV-8", edgesIn("MOV-8"), []string{movedBlock}},
			)
		}
		for _, alice := range []reader{aliceHeld, aliceNotHeld} {
			reads = append(reads,
				read{alice, "resolveNodes of " + movedKeptBlock + " beside the moved block", resolve(movedKeptBlock, movedBlock), []string{movedKeptBlock}},
				read{alice, "resolveNodes of " + movedKeptBlock + " alone", resolve(movedKeptBlock), []string{movedKeptBlock}},
				read{alice, "Edges in MOV-8", edgesIn("MOV-8"), []string{movedKeptBlock}},
			)
		}
		check(t, reads)
	})

	parentOf := func(node resolvedNode) string {
		if node.Parent == nil {
			return "none"
		}
		return node.Parent.Kind + " " + node.Parent.ID
	}
	for _, pair := range []struct {
		name          string
		kind          string
		first, second string
		other         string
		bobs          []reader
	}{
		{"two lenses, the second on a block of PRIV", graphstore.KindLens, movedPrivateLens, movedPrivateLensOther, movedPrivateBlock,
			[]reader{bobHeld}},
		{"two risks, the second on a block of PRIV", graphstore.KindRisk, movedPrivateRisk, movedPrivateRiskOther, movedPrivateBlock,
			[]reader{bobHeld}},
		{"two lenses, the second on a block of a document reserved for alice", graphstore.KindLens, movedKeptLens, movedKeptLensOther, movedKeptBlock,
			[]reader{bobHeld, bobNotHeld}},
		{"two risks, the second on a block of a document reserved for alice", graphstore.KindRisk, movedKeptRisk, movedKeptRiskOther, movedKeptBlock,
			[]reader{bobHeld, bobNotHeld}},
	} {
		t.Run(pair.name, func(t *testing.T) {
			readers := []struct {
				reader
				first, second string
			}{{aliceHeld, "none", BlockNodeKind + " " + pair.other}}
			for _, bob := range pair.bobs {
				readers = append(readers, struct {
					reader
					first, second string
				}{bob, BlockNodeKind + " " + movedBlock, "none"})
			}
			for _, one := range readers {
				nodes := resolved(t, one.who, pair.kind, pair.first, pair.second)
				for _, want := range []struct{ id, parent string }{{pair.first, one.first}, {pair.second, one.second}} {
					node, found := nodes[[2]string{pair.kind, want.id}]
					if !found {
						t.Errorf("%s does not resolve the %s %s, which every reader may read", one.name, pair.kind, want.id)
						continue
					}
					if got := parentOf(node); got != want.parent {
						t.Errorf("%s reads the %s %s with parent %s, want %s", one.name, pair.kind, want.id, got, want.parent)
					}
				}
			}
		})
	}
}
