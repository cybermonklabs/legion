package refs

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs/refstest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// seedMovedDocument writes project MOV with issues MOV-1 and MOV-2 and two documents of MOV-1,
// moved and stays, each of three blocks b1 to b3 whose node ids are the document's ref_key then,
// '#' and the block id; each block mentions MOV-1 from a block_refs row that names no node. It then
// moves MOV-1/moved to MOV-2, which rewrites its ref_key to MOV-2/moved (the artifacts_ref_key
// trigger, migration 0071) and leaves its blocks' node ids and links as they were written. It fails
// t unless the move rewrote the ref_key.
func seedMovedDocument(t *testing.T, pool *store.Pool) {
	t.Helper()
	ctx := context.Background()
	seedInOneTransaction(t, ctx, pool, "moved document", []struct{ what, statement string }{
		{"create the project", `insert into projects (key, name, default_assignee) values ('MOV', 'MOV', 'alice')`},
		{"create the issues", `
			insert into issues (key, project_key, number, title, created_by, rank)
			select 'MOV-' || n, 'MOV', n, 'Issue ' || n, '{"kind":"user","id":"alice"}', 'U'
			from generate_series(1, 2) n`},
		{"create the documents", `
			insert into artifacts (id, issue_key, project_key, slug, name, kind, created_by)
			select md5('mov-doc-' || slug)::uuid, 'MOV-1', 'MOV', slug, slug, 'doc', '{"kind":"user","id":"alice"}'
			from unnest(array['moved', 'stays']) slug`},
		{"version the documents", `
			insert into artifact_versions (artifact_id, number, authors)
			select id, 1, '[{"kind":"user","id":"alice"}]' from artifacts where project_key = 'MOV'`},
		{"write the blocks", `
			insert into document_blocks (artifact_id, block_id, node_id, type, text_sha256, excerpt, changed_version, changed_at)
			select a.id, 'b' || b, a.ref_key || '#b' || b, 'paragraph', 'sha', 'Block ' || b, 1, now()
			from artifacts a cross join generate_series(1, 3) b where a.project_key = 'MOV'`},
		{"link MOV-1 from every block", `
			insert into block_refs (artifact_id, block_id, from_node, to_kind, to_id, kind, created_version)
			select a.id, 'b' || b, a.ref_key || '#b' || b, 'issue', 'MOV-1', 'mentions', 1
			from artifacts a cross join generate_series(1, 3) b where a.project_key = 'MOV'`},
		{"move a document", `update artifacts set issue_key = 'MOV-2' where project_key = 'MOV' and slug = 'moved'`},
	})
	var refKey string
	if err := pool.QueryRow(ctx, `select ref_key from artifacts where project_key = 'MOV' and slug = 'moved'`).Scan(&refKey); err != nil {
		t.Fatalf("read the moved document's ref_key: %v", err)
	}
	if refKey != "MOV-2/moved" {
		t.Fatalf("the moved document's ref_key is %q, want MOV-2/moved: the fixture moved nothing", refKey)
	}
}

// TestTheBlockLoaderAnswersAsMainOnceADocumentMoves holds loadBlockNodes to main's answer for the
// blocks of a document that moved (seedMovedDocument). Main reads one block by its node id alone,
// and two or more by their node ids held to the documents whose ref_key is the part of an id before
// its '#' (blockNodesByIDs): a block whose node id names its document's old ref_key answers alone,
// and answers in a list only where the list also names the document's new ref_key. The answers
// below are main 2847aebb64af's, written out.
func TestTheBlockLoaderAnswersAsMainOnceADocumentMoves(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	seedMovedDocument(t, database.Pool)
	// Documents no row holds, each named by one id, so a list holds a block or two of each of
	// many documents, the shape a list of links has.
	strangers := func(n int) []string {
		ids := make([]string, 0, n)
		for index := range n {
			ids = append(ids, fmt.Sprintf("GONE-%d/doc#b1", index))
		}
		return ids
	}
	blocksOf := func(document string, n int) []string {
		ids := make([]string, 0, n)
		for index := range n {
			ids = append(ids, fmt.Sprintf("%s#b%d", document, index+1))
		}
		return ids
	}
	for _, read := range []struct {
		name string
		ids  []string
		want []string
	}{
		{"one block of the moved document, by its node id", []string{"MOV-1/moved#b1"}, []string{"MOV-1/moved#b1"}},
		{"a block of each document", []string{"MOV-1/moved#b1", "MOV-1/stays#b1"}, []string{"MOV-1/stays#b1"}},
		{"a block of the moved document, and its new ref_key named", []string{"MOV-1/moved#b1", "MOV-2/moved#b1"}, []string{"MOV-1/moved#b1"}},
		{"eight blocks of each document", append(blocksOf("MOV-1/moved", 8), blocksOf("MOV-1/stays", 8)...), []string{"MOV-1/stays#b1", "MOV-1/stays#b2", "MOV-1/stays#b3"}},
		{"a block of each of 120 documents, more than blockNodesKeptPlan", append([]string{"MOV-1/moved#b1", "MOV-1/stays#b1"}, strangers(118)...), []string{"MOV-1/stays#b1"}},
	} {
		t.Run(read.name, func(t *testing.T) {
			nodes := map[[2]string]resolvedNode{}
			if err := loadBlockNodes(ctx, database.Pool, model.Actor{}, BlockNodeKind, false, read.ids, nodes); err != nil {
				t.Fatalf("load %d blocks: %v", len(read.ids), err)
			}
			got := make([]string, 0, len(nodes))
			for key := range nodes {
				got = append(got, key[1])
			}
			slices.Sort(got)
			if !slices.Equal(got, read.want) {
				t.Errorf("loadBlockNodes over %d ids answered %v, want %v, as main answers them", len(read.ids), got, read.want)
			}
		})
	}
}

// The graph read's in read of an issue (refs.Edges, which the route GET /api/v1/references?to=
// reads through) names its blocks through main 2847aebb64af's block loader as through this
// build's: for every reader of closureReaders, the edge rows of MOV-1 (seedMovedDocument), whose
// links come from the blocks of a document that moved and of one that did not, resolve to the
// same nodes, compared as JSON, through nodeRegistry and through nodeRegistry with main's block
// loader in place of this build's (main2847aebbBlocks, which sends main's frozen block statements,
// refstest.Main2847aebbClosure). In the issue-references read (Closure), the block_refs arm names
// a link from a document block by its document, so a moved-document block is not itself resolved
// through that arm. This edge read resolves the block itself.
//
// It is not vacuous: the rows name a block of the moved document, which main's loader drops,
// since the list names the document's old ref_key alone, and a block of the other, which it
// answers.
func TestTheEdgeReadResolvesBlocksAsMain2847aebb(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	seedMovedDocument(t, database.Pool)
	frozen := refstest.Main2847aebbClosure(t)
	mainsRegistry := maps.Clone(nodeRegistry)
	blocks := mainsRegistry[BlockNodeKind]
	blocks.load = func(ctx context.Context, q store.Queryer, who model.Actor, _ string, _ bool, ids []string, nodes map[[2]string]resolvedNode) error {
		return main2847aebbBlocks(ctx, q, frozen, who, ids, nodes)
	}
	mainsRegistry[BlockNodeKind] = blocks
	for _, who := range closureReaders {
		rows, err := readEdgeRows(ctx, database.Pool, who, Query{Direction: "in", Kind: "issue", ID: "MOV-1"})
		if err != nil {
			t.Fatalf("read MOV-1's edges for %s: %v", closureReaderName(who), err)
		}
		named := map[string]bool{}
		for _, row := range rows {
			if row.otherKind == BlockNodeKind {
				named[row.otherID] = true
			}
		}
		if !named["MOV-1/moved#b1"] || !named["MOV-1/stays#b1"] {
			t.Fatalf("MOV-1's edge rows for %s name the blocks %v, not a block of each document, so the read holds no block of a moved document to resolve", closureReaderName(who), named)
		}
		head, err := resolveNodes(ctx, database.Pool, who, false, rows)
		if err != nil {
			t.Fatalf("resolve MOV-1's edges for %s: %v", closureReaderName(who), err)
		}
		mains, err := resolveNodesWith(ctx, database.Pool, who, false, rows, mainsRegistry)
		if err != nil {
			t.Fatalf("resolve MOV-1's edges for %s through main's loaders: %v", closureReaderName(who), err)
		}
		if _, found := mains[[2]string{BlockNodeKind, "MOV-1/moved#b1"}]; found {
			t.Fatalf("main's block loader answers a block of the moved document for %s, so this read cannot tell the two loaders apart", closureReaderName(who))
		}
		if _, found := mains[[2]string{BlockNodeKind, "MOV-1/stays#b1"}]; !found {
			t.Fatalf("main's block loader answers no block of the document that stayed for %s, so the comparison holds no block", closureReaderName(who))
		}
		if got, want := resolvedNodesJSON(t, head), resolvedNodesJSON(t, mains); got != want {
			t.Errorf("MOV-1's edges for %s name other nodes than main's loaders name:\nthis build: %s\nmain:       %s", closureReaderName(who), got, want)
		}
	}
}

// resolvedNodesJSON is nodes as JSON, each node with the text its loader read and the sum of that
// text, in the order of their keys.
func resolvedNodesJSON(t *testing.T, nodes map[[2]string]resolvedNode) string {
	t.Helper()
	type entry struct {
		Key  [2]string       `json:"key"`
		Node model.GraphNode `json:"node"`
		Text string          `json:"text"`
		Sum  string          `json:"sum"`
	}
	keys := make([][2]string, 0, len(nodes))
	for key := range nodes {
		keys = append(keys, key)
	}
	slices.SortFunc(keys, func(left, right [2]string) int {
		if left[0] != right[0] {
			return strings.Compare(left[0], right[0])
		}
		return strings.Compare(left[1], right[1])
	})
	entries := make([]entry, 0, len(keys))
	for _, key := range keys {
		entries = append(entries, entry{Key: key, Node: nodes[key].GraphNode, Text: nodes[key].text, Sum: nodes[key].textSum})
	}
	encoded, err := json.Marshal(entries)
	if err != nil {
		t.Fatal(err)
	}
	return string(encoded)
}
