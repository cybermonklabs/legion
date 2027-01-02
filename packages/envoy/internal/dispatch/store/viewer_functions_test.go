package store

import (
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"
)

const immutableViewerReadersSQL = `with recursive body as materialized (
	select p.oid, p.proname::text as name, p.provolatile, p.prosrc || coalesce(pg_get_function_sqlbody(p.oid), '') as text
	from pg_catalog.pg_proc p
	where p.pronamespace = 'public'::regnamespace and p.prokind = 'f'
		and p.proname <> all ('{dispatch_reads_table_planned,dispatch_search_items_policy,dispatch_search_items_statement}')
		and not exists (select from pg_catalog.pg_depend d where d.classid = 'pg_proc'::regclass and d.objid = p.oid and d.deptype = 'e')
), reads (oid, name, provolatile) as (
	select oid, name, provolatile from body
	where strpos(text, 'current_setting(''dispatch.') > 0 or strpos(lower(text), 'current_user') > 0
	union
	select body.oid, body.name, body.provolatile from reads join body on strpos(body.text, reads.name || '(') > 0
)
select distinct name from reads where provolatile = 'i'`

// TestNoFunctionThatReadsTheViewerIsImmutable: PostgreSQL works out an immutable function once and keeps the answer in the
// plan. A plan that serves several requests would then judge the rows of one viewer for the next. Two of the functions left
// out return the text of a statement that names the viewer, and ask nothing. The third, dispatch_reads_table_planned, stands
// only in rules that ask the same again when the statement runs.
func TestNoFunctionThatReadsTheViewerIsImmutable(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	for _, state := range []struct {
		name, change string
		want         []string
	}{
		{"as released", ``, nil},
		{"with one that reads a setting", `alter function public.dispatch_viewer_open() immutable`, []string{"dispatch_viewer_open"}},
		{"with one that asks another function", `create function public.probe_viewer() returns boolean language sql immutable as 'select public.dispatch_viewer_open()'`, []string{"probe_viewer"}},
	} {
		t.Run(state.name, func(t *testing.T) {
			tx, err := database.Pool.Begin(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(t.Context())
			if state.change != "" {
				if _, err := tx.Exec(t.Context(), state.change); err != nil {
					t.Fatal(err)
				}
			}
			rows, err := tx.Query(t.Context(), immutableViewerReadersSQL)
			if err != nil {
				t.Fatal(err)
			}
			immutable, err := pgx.CollectRows(rows, pgx.RowTo[string])
			if err != nil {
				t.Fatal(err)
			}
			slices.Sort(immutable)
			if !slices.Equal(immutable, state.want) {
				t.Errorf("the immutable functions that read the viewer are %q, want %q", immutable, state.want)
			}
		})
	}
}
