package store

import (
	"flag"
	"fmt"
	"maps"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

var writeKeyCounts = flag.String("write-key-counts", "", "write the statements that count wrong stored keys to this file, for a run in production as the tables' owner")

// keyCountsSQL gives for each table with stored keys a statement that counts three kinds of rows: those that hold other
// keys than their parents give them or that the table's key check refuses; those that their last writer placed, and in
// another project than the one that the writer names; and those whose writer cannot be judged. All three are to be 0.
func keyCountsSQL(t *testing.T) map[string]string {
	t.Helper()
	statements := map[string]string{}
	for name, table := range RowSecurityClasses {
		if table.View || table.PartitionOf != "" || table.TargetOnly || !table.installed() {
			continue
		}
		metadata := rowSecurityMetadataOf(t, name)
		placement := metadata.Placement
		for _, part := range []string{metadata.Complete, metadata.ExpectedKeys, placement.WriterDecides, placement.WriterProject, placement.WriterProjectKnown, placement.RowProject} {
			if strings.TrimSpace(part) == "" {
				t.Fatalf("the keys of %s cannot be counted: %+v", name, metadata)
			}
		}
		statements[name] = fmt.Sprintf(`select
	count(*) filter (where (%s) is not true or source.writer_decides is false and %s),
	count(*) filter (where source.writer_decides and source.writer_known and source.writer_project is not null and source.row_project is distinct from source.writer_project),
	count(*) filter (where source.writer_decides is null or source.writer_decides and source.writer_known is not true)
from %s t
cross join lateral (select (%s)::boolean as writer_decides, (%s)::text as writer_project, (%s)::boolean as writer_known, (%s)::text as row_project offset 0) source`,
			metadata.Complete, rowSecurityExpectedKeyDifferenceSQL(metadata), pgx.Identifier{"public", name}.Sanitize(),
			placement.WriterDecides, placement.WriterProject, placement.WriterProjectKnown, placement.RowProject)
	}
	return statements
}

func TestTheKeyCountsNameEachTableThatHoldsAWrongKey(t *testing.T) {
	t.Parallel()
	const file = "50000000-0000-4000-8000-000000000001"
	// The rows that copied the right key from the comment differ from it once it holds a wrong one.
	copiesOfAComment := []string{"comment_block_state", "comment_list_marks", "user_threads"}
	statements := keyCountsSQL(t)
	if *writeKeyCounts != "" {
		var script strings.Builder
		script.WriteString("\\timing on\nset statement_timeout = 0;\n")
		for _, name := range slices.Sorted(maps.Keys(statements)) {
			fmt.Fprintf(&script, "\\echo %s\n%s;\n", name, statements[name])
		}
		if err := os.WriteFile(*writeKeyCounts, []byte(script.String()), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	database := openTestStore(t)
	seedContentProjects(t, database)
	for _, statement := range []string{
		`insert into comments (issue_key, author, body) values ('KEYCASE-1', '{"kind":"user","id":"carol"}', 'counted')`,
		`insert into issue_links (issue_key, target_key, kind) values ('KEYCASE-1', 'KEYCASE-2', 'blocked_by')`,
		`insert into artifacts (id, session_id, slug, name, kind, created_by) values ('` + file + `', 'ses', 'notes', 'notes.md', 'doc', '{"kind":"session","id":"ses"}')`,
		`insert into artifact_versions (artifact_id, number, markdown, authors) values ('` + file + `', 1, '# Notes', '[{"kind":"session","id":"ses","project":"SEEDB"}]')`,
	} {
		contentExec(t, database, statement)
	}
	wrong := func(tx pgx.Tx) map[string][3]int64 {
		t.Helper()
		found := map[string][3]int64{}
		for name, statement := range statements {
			var counts [3]int64
			if err := tx.QueryRow(t.Context(), statement).Scan(&counts[0], &counts[1], &counts[2]); err != nil {
				t.Fatalf("count the keys of %s: %v", name, err)
			}
			if counts != [3]int64{} {
				found[name] = counts
			}
		}
		return found
	}
	for _, fault := range []struct {
		name, table, change string
		want                [3]int64
		copies              []string
	}{
		{name: "no fault"},
		{"another project than the parent's", "comments", `update comments set project_key = 'SEEDB'`, [3]int64{1, 0, 0}, copiesOfAComment},
		{"no key", "comments", `update comments set project_key = null`, [3]int64{1, 0, 0}, copiesOfAComment},
		{"another second project than the target's", "issue_links", `update issue_links set target_project_key = 'ALPHA'`, [3]int64{1, 0, 0}, nil},
		{"another project than its last writer names", "artifact_versions", `update artifact_versions set project_key = 'SEEDA'`, [3]int64{0, 1, 0}, []string{"artifacts"}},
	} {
		tx, err := database.Pool.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		want := map[string][3]int64{}
		if fault.table != "" {
			want[fault.table] = fault.want
			for _, table := range fault.copies {
				want[table] = [3]int64{1, 0, 0}
			}
			for _, statement := range []string{
				`alter table ` + fault.table + ` drop constraint if exists ` + fault.table + `_row_security_key_check`,
				`set local session_replication_role = replica`, fault.change,
			} {
				if _, err := tx.Exec(t.Context(), statement); err != nil {
					t.Fatalf("%s: %s: %v", fault.name, statement, err)
				}
			}
		}
		if found := wrong(tx); !maps.Equal(found, want) {
			t.Errorf("%s: the counts find %v, want %v", fault.name, found, want)
		}
		if err := tx.Rollback(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
}
