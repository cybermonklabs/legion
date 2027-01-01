//go:build testhooks

package store

import (
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/facts"
)

const statusCommentRows = "public.dispatch_status_comments()"

func openStatusCommentStore(t *testing.T) *Store {
	t.Helper()
	database := openTextSearchStore(t)
	if err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
		for _, statement := range []string{
			`alter table public.comments disable trigger user`,
			`update public.comments set author = '{"kind":"system","id":"parent-status-rule"}'`,
			`alter table public.comments enable trigger user`,
		} {
			if _, err := tx.Exec(t.Context(), statement); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("make every comment a status comment: %v", err)
	}
	return database
}

func TestTheStatusCommentFunctionGivesTheRowsItsPolicyAdmits(t *testing.T) {
	t.Parallel()
	database := openStatusCommentStore(t)
	comments := textSearchTables[1]
	for _, reader := range []struct {
		name   string
		viewer Viewer
		want   []string
	}{
		{"a full member of the private project", Viewer{Sees: []string{"SEEDA", "SEEDB"}, Person: "dave", Open: true}, []string{"hidden", "open", "unfilled"}},
		{"a full member outside it", Viewer{Sees: []string{"SEEDA"}, Person: "dave", Open: true}, []string{"open", "unfilled"}},
		{"a limited member", Viewer{Sees: []string{"SEEDA"}, Person: "dave"}, []string{"open"}},
		{"a session of the private project", Viewer{Sees: []string{"SEEDB"}, Session: "status-comment-session"}, []string{"hidden"}},
		{"no viewer", Viewer{}, nil},
	} {
		t.Run(reader.name, func(t *testing.T) {
			readAsTextSearcher(t, database, reader.viewer, func(tx pgx.Tx) {
				if got := comments.labels(t, tx, statusCommentRows); !slices.Equal(got, reader.want) {
					t.Errorf("the function gives %v, want %v", got, reader.want)
				}
				if got := comments.labels(t, tx, "(select id from public.comments)"); !slices.Equal(got, reader.want) {
					t.Errorf("the same comments under their policy give %v, want %v", got, reader.want)
				}
			})
		})
	}
}

func TestTheStatusCommentFunctionGivesDispatchsOwnBodiesAsWritten(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	facts.LoadHandWrittenRows(t, database.Pool)
	seedContentProjects(t, database)
	changeRow(t, database, `update projects set visibility = 'private' where key = 'SEEDB'`)
	const (
		kept    = "a7200000-0000-4000-8000-000000000001"
		deleted = "a7200000-0000-4000-8000-000000000002"
		person  = "a7200000-0000-4000-8000-000000000003"
		other   = "a7200000-0000-4000-8000-000000000004"
		body    = "Dispatch changed the issues below.\n\n- SEEDB-2 moved from `triage` to `done` (`include_children`)"
	)
	for _, comment := range []struct{ id, author string }{
		{kept, `{"kind":"system","id":"parent-status-rule"}`},
		{deleted, `{"kind":"system","id":"parent-status-rule"}`},
		{person, `{"kind":"user","id":"parent-status-rule"}`},
		{other, `{"kind":"system","id":"dispatch"}`},
	} {
		changeRow(t, database, `insert into comments (id, issue_key, author, body) values ($1::uuid, 'KEYCASE-1', $2::jsonb, $3)`, comment.id, comment.author, body)
	}
	changeRow(t, database, `update comments set deleted_at = now() where id = $1::uuid`, deleted)
	readAsTextSearcher(t, database, Viewer{Sees: []string{"SEEDA"}, Person: "dave", Open: true}, func(tx pgx.Tx) {
		rows, err := tx.Query(t.Context(), `select id::text || ' ' || body from `+statusCommentRows)
		if err != nil {
			t.Fatal(err)
		}
		got, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatal(err)
		}
		if want := []string{kept + " " + body}; !slices.Equal(got, want) {
			t.Errorf("the function gives %q, want %q", got, want)
		}
	})
}

func TestTheStatusCommentFunctionReadsItsPartialIndexAlone(t *testing.T) {
	t.Parallel()
	database := openStatusCommentStore(t)
	const others, few, index = 2000, 10, "comments_generated_status"
	comments := textSearchTables[1]
	comments.write(t, database, "other", "routine survey notes", "project_key = 'SEEDA'", []string{}, others)
	changeRow(t, database, "analyze public.comments")
	const statement = "select * from " + statusCommentRows
	if got := readsInside(t, database, statement, comments.name, index); got.whole != 0 || got.index != 1 || got.indexRows == 0 || got.indexRows > few {
		t.Errorf("the function's reads = %+v, want one scan of %s, no whole read and 1 to %d rows", got, index, few)
	}
	var definition string
	if err := database.Pool.QueryRow(t.Context(), `select pg_get_functiondef($1::text::regprocedure)`, statusCommentRows).Scan(&definition); err != nil {
		t.Fatal(err)
	}
	unindexed := strings.Replace(definition, "t.author->>'kind' = 'system'", "(t.author->>'kind') || '' = 'system'", 1)
	if unindexed == definition {
		t.Fatalf("the function does not compare the author's kind, so the control changes nothing:\n%s", definition)
	}
	if got := readsInside(t, database, statement, comments.name, index, unindexed); got.index != 0 || got.whole == 0 && got.indexRows < others {
		t.Errorf("the control, whose condition no index serves, = %+v, want no scan of %s and every row", got, index)
	}
}

func TestOnlyARequestAndTheOwnerRunTheStatusCommentFunction(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	var definer, stable, parallel, pinned, public, limited bool
	var result string
	var grantees []string
	if err := database.Pool.QueryRow(t.Context(), `select p.prosecdef, p.provolatile = 's', p.proparallel = 's',
		coalesce(p.proconfig = array['search_path=pg_catalog, public, pg_temp'], false),
		has_function_privilege('public'::name, p.oid, 'EXECUTE'), has_function_privilege($2::name, p.oid, 'EXECUTE'),
		pg_get_function_result(p.oid),
		array(select distinct granted.grantee::regrole::text from aclexplode(p.proacl) granted where granted.grantee <> p.proowner order by 1)
		from pg_catalog.pg_proc p where p.oid = $1::text::regprocedure`, statusCommentRows, LimitedReaderRole).
		Scan(&definer, &stable, &parallel, &pinned, &public, &limited, &result, &grantees); err != nil {
		t.Fatal(err)
	}
	if !definer || !stable || !parallel || !pinned || public || limited || !slices.Equal(grantees, []string{RequestRole, OpenRole}) {
		t.Errorf("owner-run %t, stable %t, parallel safe %t, pinned %t, PUBLIC %t, read login %t, granted to %v; want true, true, true, true, false, false and the two request roles alone",
			definer, stable, parallel, pinned, public, limited, grantees)
	}
	if want := "TABLE(id uuid, body text)"; result != want {
		t.Errorf("the function returns %s, want %s", result, want)
	}
}

func TestStatusCommentMigrationMatchesItsGenerator(t *testing.T) {
	up, err := RowSecurityStatusCommentsSQL(beforeDirectPosts(RowSecurityClasses))
	if err != nil {
		t.Fatal(err)
	}
	matchContentMigration(t, "migrations/20261229080518_status_comments.up.sql", up)
	matchContentMigration(t, "migrations/20261229080518_status_comments.down.sql", RowSecurityStatusCommentsDownSQL())
}
