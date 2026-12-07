package main

//ci:reads packages/envoy/internal/dispatch/store/migrations/** The view owner test runs shipped view statements on the shipped migrations before them.

import (
	"context"
	"os"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/pgmigrate"
	pgquery "github.com/wasilibs/go-pgquery"
)

// Each shipped statement that creates or replaces graph_edges passes under graph, the owner its
// owner file names, and is refused under issues, naming the view and both owners. Each runs on the
// shipped migrations before its own, after its own migration's statements before it, which run as
// an admitted file.
func TestTheOwnerOfEveryShippedGraphEdgesViewChange(t *testing.T) {
	t.Parallel()
	records := loadTestRecords(t)
	migrations, err := pgmigrate.Load(os.DirFS("../../../../../.."), testDir)
	if err != nil {
		t.Fatal(err)
	}
	const statementFile = "20000000000002_view.up.sql"
	var names []string
	var fixtures []fixture
	var bases [][]pgmigrate.Migration
	for i, migration := range migrations {
		parsed, err := pgquery.Parse(migration.SQL)
		if err != nil {
			t.Fatalf("%s: %v", migration.Name, err)
		}
		for index, stmt := range parsed.Stmts {
			view := stmt.Stmt.GetViewStmt()
			if view == nil || view.View.GetRelname() != "graph_edges" || view.View.GetSchemaname() != "" && view.View.GetSchemaname() != "public" {
				continue
			}
			if len(bases) == 0 || len(bases[len(bases)-1]) != i {
				bases = append(bases, migrations[:i])
			}
			// The statements' own comments stay behind: a replaces line names the shipped file.
			var earlier []string
			for _, before := range parsed.Stmts[:index] {
				earlier = append(earlier, pgmigrate.WithoutComments(statementSource(before, migration.SQL))+";")
			}
			for _, owner := range []string{"graph", "issues"} {
				files := map[string]string{statementFile: "-- owner: " + owner + "\n" + pgmigrate.WithoutComments(statementSource(stmt, migration.SQL)) + ";"}
				admitted := map[string]bool{}
				if len(earlier) > 0 {
					files[testFile], admitted[testFile] = strings.Join(earlier, "\n"), true
				}
				names = append(names, migration.Name+" under "+owner)
				fixtures = append(fixtures, fixture{base: migrations[:i], baseRecords: records, headRecords: records, files: files, admitted: admitted})
			}
		}
	}
	if len(fixtures) == 0 {
		t.Fatal("no shipped graph_edges view statements")
	}
	// Each base is a prefix of the next: built in order, each template is built from the one before.
	for _, base := range bases {
		if _, err := scratch.template(context.Background(), base); err != nil {
			t.Fatal(err)
		}
	}
	for i, result := range checkEach(t, fixtures) {
		t.Run(names[i], func(t *testing.T) {
			var refusal string
			for _, err := range result.refusals {
				refusal += err.Error()
			}
			if strings.HasSuffix(names[i], "under graph") {
				if refusal != "" {
					t.Errorf("refused under graph: %s", refusal)
				}
			} else if !strings.Contains(refusal, statementFile+`: owner "issues" cannot`) || !strings.Contains(refusal, `view "graph_edges", owned by "graph"`) {
				t.Errorf("under issues: got %q, want a refusal naming graph_edges and both owners", refusal)
			}
		})
	}
	t.Logf("judged %d shipped graph_edges view statements under graph and issues, on %d bases", len(fixtures)/2, len(bases))
}
