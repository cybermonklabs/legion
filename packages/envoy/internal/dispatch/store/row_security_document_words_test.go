//go:build testhooks

package store

import (
	"context"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"
)

func TestTheWordsOfDocumentsAreShownAsTheirDocumentsAre(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := openTestStore(t)
	seedContentProjects(t, database)
	documents := textSearchTables[slices.IndexFunc(textSearchTables, func(table textSearchTable) bool { return table.name == "document_search" })]
	for number, protection := range []textSearchProtection{
		{label: "hidden", home: "project_key = 'SEEDB'"},
		{label: "open", home: "project_key = 'SEEDA'"},
		{label: "owned", home: "project_key = null, owner = 'person:carol', parties = '{person:carol}'"},
		{label: "unfilled", home: "project_key = null"},
	} {
		documents.write(t, database, protection.label, "astrolabium notes", protection.home, nil, 1)
		asReplica(t, database, `with named as (
			  update document_search set words_no = $2, words_version = number where artifact_id = md5($1::text || 1)::uuid returning words_no, search)
			insert into document_words (word, no, places) select u.lexeme, n.words_no, array_to_string(u.positions, ',') from named n cross join lateral unnest(n.search) u`, protection.label, number+1)
	}
	const rows, table = `dispatch_document_words('{astrolabium}')`, `(select artifact_id from document_search where search @@ 'astrolabium')`
	labels := func(tx pgx.Tx, keys string) []string {
		t.Helper()
		found, err := tx.Query(ctx, `select label from unnest('{hidden,open,owned,unfilled}'::text[]) label where md5(label || 1)::uuid in (select artifact_id from `+keys+` d) order by label`)
		if err != nil {
			t.Fatal(err)
		}
		labels, err := pgx.CollectRows(found, pgx.RowTo[string])
		if err != nil {
			t.Fatal(err)
		}
		return labels
	}
	every := []string{"hidden", "open", "owned", "unfilled"}
	for _, private := range []bool{true, false} {
		changeRow(t, database, `update projects set visibility = case when $1 then 'private' else 'public' end where key = 'SEEDB'`, private)
		for _, reader := range []struct {
			name, role string
			viewer     *Viewer
			want       []string
		}{
			{"the owner of the tables", "", nil, every},
			{"a request that works as dispatch_open", OpenRole, &Viewer{}, every},
			{"a full member of the private project", RequestRole, &Viewer{Sees: []string{"SEEDA", "SEEDB"}, Person: "dave", Open: true}, every},
			{"a full member outside it", RequestRole, &Viewer{Sees: []string{"SEEDA"}, Person: "dave", Open: true}, []string{"open", "owned", "unfilled"}},
			{"a reader with a list of projects", RequestRole, &Viewer{Sees: []string{"SEEDA"}}, []string{"open"}},
			{"a party of a document without a project", RequestRole, &Viewer{Sees: []string{"SEEDA"}, Person: "carol"}, []string{"open", "owned"}},
			{"a party with no project", RequestRole, &Viewer{Person: "carol"}, []string{"owned"}},
			{"a reader without settings", RequestRole, nil, nil},
		} {
			if !private && reader.viewer != nil && reader.viewer.Open {
				reader.want = every
			}
			tx, err := database.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if reader.viewer != nil {
				if err := SetViewer(ctx, tx, *reader.viewer); err != nil {
					t.Fatal(err)
				}
			}
			if reader.role != "" {
				if _, err := tx.Exec(ctx, `set local role `+reader.role); err != nil {
					t.Fatal(err)
				}
			}
			if got := labels(tx, rows); !slices.Equal(got, reader.want) {
				t.Errorf("%s, with a private project %t, finds the documents %v by their rows, want %v", reader.name, private, got, reader.want)
			}
			if got := labels(tx, table); !slices.Equal(got, reader.want) {
				t.Errorf("%s, with a private project %t, finds the documents %v in document_search, want %v", reader.name, private, got, reader.want)
			}
			if err := tx.Rollback(context.WithoutCancel(ctx)); err != nil {
				t.Fatal(err)
			}
		}
	}
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if _, err := tx.Exec(ctx, `set local role `+RequestRole); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `select from document_words`); err == nil {
		t.Error("a request reads document_words without the function")
	}
}
