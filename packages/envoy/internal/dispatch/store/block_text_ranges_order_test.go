package store

import (
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"
)

func blockTextSchema(t *testing.T, s *Store) []string {
	t.Helper()
	rows, err := s.Pool.Query(t.Context(), `
		with relations as (
			select c.oid, c.relname from pg_class c
			where c.relnamespace = 'public'::regnamespace and c.relkind in ('r', 'v')
				and (c.relname like 'document\_block\_text%' or c.relname in ('document_block_history', 'document_block_versions')))
		select fact from (
			select format('column %s.%s %s %s %s %s', r.relname, a.attname, format_type(a.atttypid, a.atttypmod),
				a.attnotnull, pg_get_expr(d.adbin, d.adrelid), a.attacl) as fact
			from relations r join pg_attribute a on a.attrelid = r.oid and a.attnum > 0 and not a.attisdropped
			left join pg_attrdef d on d.adrelid = a.attrelid and d.adnum = a.attnum
			union all
			select format('constraint %s.%s %s %s', r.relname, c.conname, pg_get_constraintdef(c.oid), c.convalidated)
			from relations r join pg_constraint c on c.conrelid = r.oid
			union all
			select format('trigger %s.%s %s %s', r.relname, g.tgname, pg_get_triggerdef(g.oid), g.tgenabled)
			from relations r join pg_trigger g on g.tgrelid = r.oid and not g.tgisinternal
			union all
			select format('policy %s.%s %s %s', r.relname, p.polname, pg_get_expr(p.polqual, p.polrelid), pg_get_expr(p.polwithcheck, p.polrelid))
			from relations r join pg_policy p on p.polrelid = r.oid
			union all
			select format('view %s %s', r.relname, pg_get_viewdef(r.oid)) from relations r join pg_class c using (oid) where c.relkind = 'v'
			union all
			select format('comment %s %s', r.relname, obj_description(r.oid, 'pg_class')) from relations r
			union all
			select format('function %s %s %s', p.oid::regprocedure, p.proacl, pg_get_functiondef(p.oid))
			from pg_proc p where p.pronamespace = 'public'::regnamespace and p.proname like 'document\_block\_%'
		) facts order by fact`)
	if err != nil {
		t.Fatal(err)
	}
	facts, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	return facts
}

// A new database runs these migrations in the order of their numbers, and a database that served the release before them
// runs them after the row security ones, whose numbers are higher.
func TestTheBlockTextMigrationsGiveOneSchemaBeforeAndAfterRowSecurity(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	own := []int{blockTextRename, 20261229071434, 20261229071435, 20261229071436, 20261229110500}
	var others []int
	for _, migration := range shippedMigrations(t) {
		if !slices.Contains(own, migration.Version) {
			others = append(others, migration.Version)
		}
	}
	late := openEmptyTestStore(t)
	if _, err := late.MigrateVersions(ctx, nil, others); err != nil {
		t.Fatalf("migrate all but the block text migrations: %v", err)
	}
	artifact := blockRangeDocument(t, late, "original")
	const save = `insert into document_block_text_store (artifact_id, block_id, version, kept_text) values ($1, $2, 1, $2)`
	execFixture(t, ctx, late, "save a block before the block text migrations", save, artifact, "before")
	if err := late.Migrate(ctx); err != nil {
		t.Fatalf("run the block text migrations last: %v", err)
	}
	execFixture(t, ctx, late, "save a block after them", save, artifact, "after")

	inOrder := openTestStore(t)
	got, want := blockTextSchema(t, late), blockTextSchema(t, inOrder)
	if len(want) == 0 {
		t.Fatal("the schema holds nothing of the block texts, so nothing is compared")
	}
	for _, fact := range got {
		if !slices.Contains(want, fact) {
			t.Errorf("only the database that ran them last holds: %s", fact)
		}
	}
	for _, fact := range want {
		if !slices.Contains(got, fact) {
			t.Errorf("only the database that ran them in order holds: %s", fact)
		}
	}

	inOrderArtifact := blockRangeDocument(t, inOrder, "original")
	execFixture(t, ctx, inOrder, "save a block", save, inOrderArtifact, "after")
	for _, saved := range []struct {
		store           *Store
		artifact, block string
	}{{late, artifact, "before"}, {late, artifact, "after"}, {inOrder, inOrderArtifact, "after"}} {
		var project *string
		var text string
		if err := saved.store.Pool.QueryRow(ctx, `select t.project_key, h.text from document_block_texts t
			join document_block_history h using (artifact_id, block_id, version)
			where t.artifact_id = $1 and t.block_id = $2`, saved.artifact, saved.block).Scan(&project, &text); err != nil {
			t.Fatal(err)
		}
		if project == nil || *project != "RANGE" || text != saved.block {
			t.Errorf("the block saved %s them reads project %v and text %q, want RANGE and %q", saved.block, project, text, saved.block)
		}
	}
}
