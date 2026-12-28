package refs

import (
	"context"
	"fmt"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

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

func TestTheBlockLoaderAnswersAsMainOnceADocumentMoves(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	seedMovedDocument(t, database.Pool)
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
			if err := loadBlockNodes(ctx, database.Pool, model.Actor{}, BlockNodeKind, false, allScopes, read.ids, nodes); err != nil {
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

func TestTheEdgeReadResolvesBlocksAsMainC38ec898(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	seedMovedDocument(t, database.Pool)
	for _, who := range loaderReaders {
		rows, err := readEdgeRows(ctx, database.Pool, who, Query{Direction: "in", Kind: "issue", ID: "MOV-1"})
		if err != nil {
			t.Fatalf("read MOV-1's edges for %q: %v", who.ID, err)
		}
		mains := requireMainsNodes(t, ctx, database.Pool, who, false, rows, "MOV-1's edges")
		for id, answered := range map[string]bool{"MOV-1/moved#b1": false, "MOV-1/stays#b1": true} {
			if !slices.ContainsFunc(rows, func(row edgeRow) bool { return row.otherKind == BlockNodeKind && row.otherID == id }) {
				t.Fatalf("no edge into MOV-1 for %q is from %s, so the read resolves no such block", who.ID, id)
			}
			if _, found := mains[[2]string{BlockNodeKind, id}]; found != answered {
				t.Fatalf("main's block loader answers %s for %q: %v, want %v, so the comparison cannot tell a moved document's block from one that stayed", id, who.ID, found, answered)
			}
		}
	}
}
