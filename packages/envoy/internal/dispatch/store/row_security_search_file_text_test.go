//go:build testhooks

package store

import (
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

// TestSearchFindsAnUploadedFileByItsText: a file whose text is read is a document of the search as a written one is, and
// only for a reader of its project.
func TestSearchFindsAnUploadedFileByItsText(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	seedContentProjects(t, database)
	changeRow(t, database, `update projects set visibility = 'private' where key = 'SEEDB'`)
	for _, document := range []struct{ label, issue, project, kind, state string }{
		{"a document", "KEYCASE-1", "SEEDA", "doc", ""},
		{"a document without its search row", "KEYCASE-1", "SEEDA", "doc", "none"},
		{"a file", "KEYCASE-1", "SEEDA", "file", "text"},
		{"a file to be read", "KEYCASE-1", "SEEDA", "file", "pending"},
		{"a file without text", "KEYCASE-1", "SEEDA", "file", "not_text"},
		{"a file of the private project", "KEYCASE-2", "SEEDB", "file", "text"},
	} {
		changeRow(t, database, `insert into artifacts (id, issue_key, project_key, slug, name, kind, created_by, ref_key)
			values (md5($1)::uuid, $2, $3, md5($1), $1, $4, '{"kind":"user","id":"carol"}', $2 || '/' || md5($1))`,
			document.label, document.issue, document.project, document.kind)
		switch {
		case document.kind == "file":
			changeRow(t, database, `insert into file_text (artifact_id, number, state, text)
				values (md5($1)::uuid, 1, $2, case $2 when 'text' then 'astrolabium' end)`, document.label, document.state)
		case document.state == "":
			changeRow(t, database, `insert into document_search (artifact_id, number, created_at, search)
				values (md5($1)::uuid, 1, now(), to_tsvector('english', 'astrolabium'))`, document.label)
		}
		changeRow(t, database, `insert into search_items (kind, id, project_key, issue_key, author, written_at, node_kind, node_id, name, text, search)
			values ('document', md5($1)::uuid::text, $2, $3, '{"kind":"user","id":"carol"}', now(), 'artifact', md5($1)::uuid::text, $1, $4, to_tsvector('english', $4))`,
			document.label, document.project, document.issue, "astrolabium "+strings.Repeat("padding ", 1000))
	}
	var items, fingerprint string
	if err := database.Pool.QueryRow(t.Context(), `select array(select ctid from search_items where kind = 'document')::text,
		(select min(stamp) from search_items_bm25_terms)`).Scan(&items, &fingerprint); err != nil {
		t.Fatal(err)
	}
	reads := map[string]string{
		"dispatch_search_items":       `public.dispatch_search_items('condition', '', to_tsquery('english', 'astrolabium'), null, null, null, null, null, null, '', 10, null, null, null)`,
		"dispatch_search_items_terms": `public.dispatch_search_items_terms('` + items + `'::tid[], '` + fingerprint + `', null)`,
	}
	for function, read := range reads {
		for _, reader := range []struct {
			name   string
			viewer Viewer
			want   []string
		}{
			{"a member of the private project", Viewer{Sees: []string{"SEEDA", "SEEDB"}, Person: "carol", Open: true}, []string{"a document", "a file", "a file of the private project"}},
			{"a full member outside it", Viewer{Sees: []string{"SEEDA"}, Person: "carol", Open: true}, []string{"a document", "a file"}},
		} {
			t.Run(function+"/"+reader.name, func(t *testing.T) {
				var names []string
				if err := database.Pool.QueryRow(t.Context(), "select array_agg(name) from search_items").Scan(&names); err != nil {
					t.Fatal(err)
				}
				readAsTextSearcher(t, database, reader.viewer, func(tx pgx.Tx) {
					rows, err := tx.Query(t.Context(), `select label from unnest($1::text[]) label
						where md5(label)::uuid::text in (select found.id from `+read+` found) order by label`, names)
					if err != nil {
						t.Fatal(err)
					}
					found, err := pgx.CollectRows(rows, pgx.RowTo[string])
					if err != nil {
						t.Fatal(err)
					}
					if !slices.Equal(found, reader.want) {
						t.Errorf("the documents found by their text are %q, want %q", found, reader.want)
					}
				})
			})
		}
	}
}
