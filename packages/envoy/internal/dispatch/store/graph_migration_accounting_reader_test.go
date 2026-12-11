package store

import (
	"fmt"
	"io/fs"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

func TestGraphMigrationAccountingReaderFixturesNameEveryRequiredRule(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		file, rule  string
		first, last int
	}{
		{"20261211191053_refuse_transaction_controls.up.sql", "S1:", 3, 10},
		{"20261211191054_refuse_do_exception.up.sql", "S1:", 3, 3},
		{"20261211191055_refuse_function_exception.up.sql", "S1:", 3, 3},
		{"20261211191056_refuse_statistics_reset.up.sql", "S2:", 1, 4},
		{"20261211191057_refuse_track_count_settings.up.sql", "S2:", 1, 13},
		{"20261211191058_refuse_protocol_ddl.up.sql", "S3:", 1, 11},
		{"20261211191059_refuse_data_table_ddl.up.sql", "S3:", 3, 9},
		{"20261211191060_refuse_protocol_function_changes.up.sql", "S3:", 1, 6},
		{"20261211191061_refuse_raw_protocol_dml.up.sql", "S4:", 1, 5},
		{"20261211191064_refuse_plpgsql_transaction_controls.up.sql", "S1:", 3, 3},
		{"20261211191065_refuse_hidden_accounting_controls.up.sql", "S2:", 1, 2},
	} {
		t.Run(row.file, func(t *testing.T) {
			text, err := fs.ReadFile(graphMigrationFixtures, "testdata/graph_migration_census/"+row.file)
			if err != nil {
				t.Fatal(err)
			}
			got := pgmigrate.GraphMigrationRefusals(pgmigrate.Migration{Version: 20261211190000, Name: row.file, SQL: string(text)}, graphProtocolFoundation, false)
			for statement := row.first; statement <= row.last; statement++ {
				want := fmt.Sprintf("statement %d: %s", statement, row.rule)
				if !strings.Contains(strings.Join(got, "; "), want) {
					t.Errorf("%s did not name %s: %v", row.file, want, got)
				}
			}
			if strings.Contains(row.file, "exception") && !strings.Contains(strings.Join(got, "; "), "PLpgSQL_exception_block") {
				t.Errorf("the PL/pgSQL parser's exception block was not read: %v", got)
			}
			if strings.Contains(row.file, "plpgsql_transaction") {
				for _, kind := range []string{"PLpgSQL_stmt_commit", "PLpgSQL_stmt_rollback"} {
					if !strings.Contains(strings.Join(got, "; "), kind) {
						t.Errorf("the PL/pgSQL parser's %s was not read: %v", kind, got)
					}
				}
			}
		})
	}
	for _, file := range []string{
		"20261211191062_readable_accounting_words.up.sql",
		"20261211191063_readable_non_graph_exception.up.sql",
	} {
		text, err := fs.ReadFile(graphMigrationFixtures, "testdata/graph_migration_census/"+file)
		if err != nil {
			t.Fatal(err)
		}
		if got := pgmigrate.GraphMigrationRefusals(pgmigrate.Migration{Version: 20261211190000, Name: file, SQL: string(text)}, graphProtocolFoundation, false); len(got) != 0 {
			t.Errorf("source data/non-graph scope control %s refused: %v", file, got)
		}
	}
}
