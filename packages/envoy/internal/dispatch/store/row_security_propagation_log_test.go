package store

import (
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"
)

const (
	citingFile     = "98000000-0000-4000-8000-000000000001"
	citedFile      = "98000000-0000-4000-8000-000000000002"
	firstTwinFile  = "98000000-0000-4000-8000-000000000003"
	secondTwinFile = "98000000-0000-4000-8000-000000000004"
)

func seedLinkedFiles(t *testing.T, database *Store) {
	t.Helper()
	for _, project := range []string{"ALPHA", "BETA"} {
		plant(t, database, "projects", map[string]any{"key": project})
	}
	const author = `{"kind":"user","id":"carol","project":"ALPHA"}`
	block := func(file string) string { return "agent/conversation/" + file + "#b1" }
	for _, file := range []string{citingFile, citedFile, firstTwinFile, secondTwinFile} {
		changeRow(t, database, `insert into artifacts (id, session_id, slug, name, kind, created_by)
			values ($1::uuid, 'conversation', $1::uuid::text, 'File', 'file', $2)`, file, author)
		changeRow(t, database, `insert into artifact_versions (artifact_id, number, authors) values ($1, 1, jsonb_build_array($2::jsonb))`, file, author)
		for kind, id := range map[string]string{"artifact": file, "block": block(file)} {
			changeRow(t, database, `insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event)
				values ($1::text, $2, $1::text, 'project', 'live', now(), '{"kind":"user","id":"carol"}', 0)`, kind, id)
		}
	}
	for index, link := range []struct{ from, to string }{
		{citingFile, citedFile}, {firstTwinFile, secondTwinFile}, {secondTwinFile, firstTwinFile},
	} {
		changeRow(t, database, `insert into refs (from_kind, from_id, to_kind, to_id) values ('artifact', $1, 'artifact', $2)`, link.from, link.to)
		changeRow(t, database, `insert into block_refs (artifact_id, block_id, from_node, to_kind, to_id, created_version) values ($1, 'b1', $2, 'artifact', $3, 1)`,
			link.from, block(link.from), link.to)
		changeRow(t, database, `insert into graph_tuples (seq, from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
			values ($1, 'block', $2, 'mentions', 'artifact', $3, now(), '{"kind":"user","id":"carol"}', 0)`, 980000001+index, block(link.from), link.to)
	}
}

const logPropagatedRows = `create table propagation_locks (seq bigint generated always as identity, held text not null);
create function propagation_lock_log() returns trigger language plpgsql as $$
declare called text;
begin
  get diagnostics called = pg_context;
  if pg_trigger_depth() = 1 or strpos(called, '_row_security_propagate()') > 0 then
    insert into propagation_locks (held) select tg_table_name || ' ' || string_agg(to_jsonb(old) ->> named.attribute, ' ' order by named.place)
      from unnest(tg_argv) with ordinality named(attribute, place);
  end if;
  return new;
end $$;
do $$
declare keyed record;
begin
  for keyed in
    select c.relname, (select string_agg(quote_literal(a.attname), ', ' order by k.place)
      from unnest(i.indkey::smallint[]) with ordinality k(attnum, place) join pg_attribute a on a.attrelid = c.oid and a.attnum = k.attnum) as columns
    from pg_class c join pg_index i on i.indrelid = c.oid and i.indisprimary
    where c.relnamespace = 'public'::regnamespace and c.relkind = 'r'
      and exists (select from pg_trigger g where g.tgrelid = c.oid and g.tgname = 'zz_row_security_stamp')
  loop
    execute format('create trigger aaa_propagation_lock_log before update on public.%I for each row execute function propagation_lock_log(%s)', keyed.relname, keyed.columns);
  end loop;
end $$`

func TestTwoEditsThatShareALinkTakeItsRowsInOneOrder(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	installPropagation(t, database, graphPropagationClasses(), graphRowSecurityTables...)
	seedLinkedFiles(t, database)
	changeRow(t, database, logPropagatedRows)

	const byAnother = `{"kind":"user","id":"carol","project":"BETA"}`
	taken := func(t *testing.T, file string) []string {
		t.Helper()
		tx, err := database.Pool.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(t.Context())
		if tag, err := tx.Exec(t.Context(), `insert into artifact_versions (artifact_id, number, authors)
			values ($1, 2, jsonb_build_array($2::jsonb))`, file, byAnother); err != nil || tag.RowsAffected() != 1 {
			t.Fatalf("a new version of %s wrote %d rows (%v), want 1", file, tag.RowsAffected(), err)
		}
		rows, err := tx.Query(t.Context(), `select held from propagation_locks group by held order by min(seq)`)
		if err != nil {
			t.Fatal(err)
		}
		held, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatal(err)
		}
		return held
	}
	for _, pair := range []struct{ name, first, second string }{
		{"a file and the file that it cites", citingFile, citedFile},
		{"two files that cite each other", firstTwinFile, secondTwinFile},
	} {
		t.Run(pair.name, func(t *testing.T) {
			first, second := taken(t, pair.first), taken(t, pair.second)
			shared := slices.DeleteFunc(slices.Clone(first), func(row string) bool { return !slices.Contains(second, row) })
			if len(shared) < 3 {
				t.Fatalf("the two edits share the rows %q, want at least the link's three\nfirst: %q\nsecond: %q", shared, first, second)
			}
			for index, before := range shared {
				for _, after := range shared[index+1:] {
					if slices.Index(second, after) < slices.Index(second, before) {
						t.Errorf("one edit takes %q and then %q, and the other takes them in the opposite order", before, after)
					}
				}
			}
			if t.Failed() {
				t.Logf("first: %q\nsecond: %q", first, second)
			}
		})
	}
}
