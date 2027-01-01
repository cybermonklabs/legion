//go:build testhooks

package store

import (
	"context"
	"slices"
	"testing"

	"github.com/jackc/pgerrcode"
	"github.com/sjawhar/envoy/internal/explaintest"
)

func TestAForeignKeyCanNameAnIssueWithItsProjectOnceTheIndexStands(t *testing.T) {
	t.Parallel()
	const version = 20261230193500
	const reference = `alter table project_copies add constraint project_copies_issue_fkey
		foreign key (issue_key, project_key) references issues (key, project_key)`
	for _, size := range []struct {
		name  string
		above int64
		owed  []string
	}{
		{"issues above the bound, whose index the background job builds", 1, []string{"public.issues_project_and_key"}},
		{"issues at the bound, whose index the migration builds", 0, []string{}},
	} {
		t.Run(size.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			store := openMigratedTestStore(t, versionBefore(t, version))
			const issue = `insert into issues (key, project_key, number, title, created_by, rank)
				select 'KEPT-' || n, 'KEPT', n, 'Issue ' || n, '{"kind":"user","id":"alice"}', lpad(n::text, 6, '0') from generate_series($1::int, $2::int) n`
			execFixture(t, ctx, store, "seed the projects", `insert into projects (key, name, default_assignee) values ('KEPT', 'Kept', 'alice'), ('OTHER', 'Other', 'alice')`)
			execFixture(t, ctx, store, "keep the table's size", `alter table issues set (autovacuum_enabled = false)`)
			execFixture(t, ctx, store, "fill issues", issue, 1, 2000)
			execFixture(t, ctx, store, "make a table that copies an issue's project", `create table project_copies (issue_key text, project_key text)`)
			bytes, err := tableBytes(ctx, store.Pool, "issues")
			if err != nil {
				t.Fatal(err)
			}
			store.largeTableBytes = bytes - size.above
			if err := store.MigrateThrough(ctx, version); err != nil {
				t.Fatalf("migrate through %d: %v", version, err)
			}
			if owed := owedNames(t, store); !slices.Equal(owed, size.owed) {
				t.Fatalf("with issues of %d bytes and a bound of %d the run owes %q, want %q", bytes, store.largeTableBytes, owed, size.owed)
			}
			if len(size.owed) != 0 {
				if _, err := store.Pool.Exec(ctx, reference); !ReadSQLState(err).Is(pgerrcode.InvalidForeignKey) {
					t.Errorf("while the index is owed the foreign key answers %v, want SQLSTATE %s", err, pgerrcode.InvalidForeignKey)
				}
				execFixture(t, ctx, store, "write an issue while the index is owed", issue, 2001, 2001)
				if failed := buildOwedSet(t, store); len(failed) != 0 {
					t.Fatalf("the job's builds failed: %v", failed)
				}
			}
			execFixture(t, ctx, store, "add the foreign key", reference)
			execFixture(t, ctx, store, "analyze issues", `analyze issues`)
			read := explaintest.AnalyzedPlanUnder(t, ctx, store.Pool, `select title from issues where key = 'KEPT-1'`, nil)
			if index := explaintest.Nodes(t, read)[0].Index; index != "issues_pkey" {
				t.Errorf("a read of an issue by its key goes through %q, want issues_pkey", index)
			}
			execFixture(t, ctx, store, "copy an issue's own project", `insert into project_copies values ('KEPT-1', 'KEPT')`)
			if _, err := store.Pool.Exec(ctx, `insert into project_copies values ('KEPT-2', 'OTHER')`); !ReadSQLState(err).Is(pgerrcode.ForeignKeyViolation) {
				t.Errorf("a copy of another project answers %v, want SQLSTATE %s", err, pgerrcode.ForeignKeyViolation)
			}
		})
	}
}
