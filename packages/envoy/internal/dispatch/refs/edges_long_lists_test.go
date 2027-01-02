package refs

import (
	"fmt"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs/refstest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestEdgesIntoAnIssueAndOutOfADocumentAnswerOneAndThousands(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pool := storetest.Open(t).Pool
	const many, blocks = 4000, 40
	seedInOneTransaction(t, ctx, pool, "lists of edges", []struct{ what, statement string }{
		{"create the project", `insert into projects (key, name, default_assignee) values ('LIST', 'LIST', 'alice')`},
		{"create the issues", `
			insert into issues (key, project_key, number, title, created_by, rank)
			select 'LIST-' || n, 'LIST', n, 'Issue ' || n, '{"kind":"user","id":"alice"}', 'U' from generate_series(1, 3) n`},
		{"switch off what each comment and each link written sets off", `
			alter table comments disable trigger user; alter table refs disable trigger user; alter table block_refs disable trigger user`},
		{"create the comments", fmt.Sprintf(`
			insert into comments (id, issue_key, author, body)
			select md5('list-' || n)::uuid, 'LIST-3', '{"kind":"user","id":"alice"}', 'Comment ' || n from generate_series(1, %d) n`, many)},
		{"cite LIST-1 once and LIST-2 from each comment", fmt.Sprintf(`
			insert into refs (from_kind, from_id, to_kind, to_id, kind)
			select 'comment', md5('list-1')::uuid::text, 'issue', 'LIST-1', 'mentions'
			union all
			select 'comment', md5('list-' || n)::uuid::text, 'issue', 'LIST-2', 'mentions' from generate_series(1, %d) n`, many)},
		{"create the documents", `
			insert into artifacts (id, issue_key, project_key, slug, name, kind, created_by)
			select md5('list-' || name)::uuid, 'LIST-3', 'LIST', name, name, 'doc', '{"kind":"user","id":"alice"}'
			from (values ('short'), ('long')) d (name)`},
		{"list the blocks", fmt.Sprintf(`
			create temporary table list_blocks on commit drop as
			select a.id as artifact_id, a.slug, n, 'b' || n as block_id, a.ref_key || '#b' || n as node_id
			from artifacts a cross join generate_series(1, %d) n where a.issue_key = 'LIST-3' and (a.slug = 'long' or n = 1)`, blocks)},
		{"store the blocks' nodes", `
			insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event)
			select 'block', node_id, 'block', 'project', 'live', now(), '{"kind":"user","id":"alice"}', 0 from list_blocks`},
		{"index the blocks", `
			insert into document_blocks (artifact_id, block_id, node_id, type, text_sha256, excerpt, changed_version, changed_at, node_kind, node_address)
			select artifact_id, block_id, node_id, 'paragraph', 'sha', 'excerpt', 1, now(), 'block', node_id from list_blocks`},
		{"cite one comment from the short document and each from the long one", fmt.Sprintf(`
			insert into block_refs (artifact_id, block_id, from_node, to_kind, to_id, kind, created_version, node_kind, node_address)
			select b.artifact_id, b.block_id, b.node_id, 'comment', md5('list-' || cited)::uuid::text, 'mentions', 1, 'block', b.node_id
			from list_blocks b join generate_series(1, %d) cited on b.n = 1 + cited %% %d and (b.slug = 'long' or cited = %[2]d)`, many, blocks)},
	})
	refstest.CopyTextLinks(t, ctx, pool)
	if _, err := pool.Exec(ctx, `analyze`); err != nil {
		t.Fatal(err)
	}
	comments := func(from, to int) (ids []string) {
		t.Helper()
		rows, err := pool.Query(ctx, `select md5('list-' || n)::uuid::text from generate_series($1::int, $2::int) n order by 1`, from, to)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				t.Fatal(err)
			}
			ids = append(ids, id)
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		return ids
	}
	for _, read := range []struct {
		name  string
		query Query
		want  []string
	}{
		{"into an issue that one comment cites", Query{Direction: "in", Kind: "issue", ID: "LIST-1"}, comments(1, 1)},
		{"into an issue that every comment cites", Query{Direction: "in", Kind: "issue", ID: "LIST-2"}, comments(1, many)},
		{"into an issue that nothing cites", Query{Direction: "in", Kind: "issue", ID: "LIST-4"}, nil},
		{"out of a document that cites one comment", Query{Direction: "out", Kind: "artifact", ID: "short"}, comments(blocks, blocks)},
		{"out of a document that cites every comment", Query{Direction: "out", Kind: "artifact", ID: "long"}, comments(1, many)},
	} {
		t.Run(read.name, func(t *testing.T) {
			if read.query.Kind == "artifact" {
				if err := pool.QueryRow(ctx, `select id::text from artifacts where issue_key = 'LIST-3' and slug = $1`, read.query.ID).Scan(&read.query.ID); err != nil {
					t.Fatal(err)
				}
			}
			edges, err := Edges(ctx, pool, model.ServerReader, read.query)
			if err != nil {
				t.Fatal(err)
			}
			var got []string
			for index, edge := range edges {
				if edge.Node.Kind == "comment" && edge.Kind == "mentions" {
					got = append(got, edge.Node.ID)
				}
				if index > 0 && edge.CreatedAt.After(edges[index-1].CreatedAt) {
					t.Fatalf("edge %d is newer than the one before it", index)
				}
			}
			slices.Sort(got)
			if !slices.Equal(got, read.want) {
				t.Fatalf("the read answers %d comments, want the %d that were written", len(got), len(read.want))
			}
		})
	}
}
