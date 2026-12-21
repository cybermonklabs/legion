package store

import (
	"fmt"
	"io/fs"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store/graphmigrationtest"
	"github.com/sjawhar/envoy/internal/pgmigrate"
)

func TestGraphMigrationAccountingReaderFixturesNameEveryRequiredRule(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		file, rule  string
		first, last int
	}{
		{"20261217191053_refuse_transaction_controls.up.sql", "S1:", 3, 10},
		{"20261217191054_refuse_do_exception.up.sql", "S1:", 3, 3},
		{"20261217191055_refuse_function_exception.up.sql", "S1:", 3, 3},
		{"20261217191056_refuse_statistics_reset.up.sql", "S2:", 1, 4},
		{"20261217191057_refuse_track_count_settings.up.sql", "S2:", 1, 13},
		{"20261217191058_refuse_protocol_ddl.up.sql", "S3:", 1, 11},
		{"20261217191059_refuse_data_table_ddl.up.sql", "S3:", 3, 9},
		{"20261217191060_refuse_protocol_function_changes.up.sql", "S3:", 1, 6},
		{"20261217191061_refuse_raw_protocol_dml.up.sql", "S4:", 1, 5},
		{"20261217191064_refuse_plpgsql_transaction_controls.up.sql", "S1:", 3, 3},
		{"20261217191065_refuse_hidden_accounting_controls.up.sql", "S2:", 1, 2},
	} {
		t.Run(row.file, func(t *testing.T) {
			text, err := fs.ReadFile(graphMigrationFixtures, "testdata/graph_migration_census/"+row.file)
			if err != nil {
				t.Fatal(err)
			}
			got := graphmigrationtest.GraphMigrationRefusals(pgmigrate.Migration{Version: graphProtocolFoundation + 2, Name: row.file, SQL: string(text)}, graphProtocolFoundation, false, nil)
			joined := strings.Join(got, "; ")
			for statement := row.first; statement <= row.last; statement++ {
				want := fmt.Sprintf("statement %d: %s", statement, row.rule)
				if !strings.Contains(joined, want) {
					t.Errorf("%s did not name %s: %v", row.file, want, got)
				}
			}
			if strings.Contains(row.file, "exception") && !strings.Contains(joined, "PLpgSQL_exception_block") {
				t.Errorf("the PL/pgSQL parser's exception block was not read: %v", got)
			}
			if strings.Contains(row.file, "plpgsql_transaction") {
				for _, kind := range []string{"PLpgSQL_stmt_commit", "PLpgSQL_stmt_rollback"} {
					if !strings.Contains(joined, kind) {
						t.Errorf("the PL/pgSQL parser's %s was not read: %v", kind, got)
					}
				}
			}
		})
	}
	for _, file := range []string{
		"20261217191062_readable_accounting_words.up.sql",
		"20261217191063_readable_non_graph_exception.up.sql",
	} {
		text, err := fs.ReadFile(graphMigrationFixtures, "testdata/graph_migration_census/"+file)
		if err != nil {
			t.Fatal(err)
		}
		if got := graphmigrationtest.GraphMigrationRefusals(pgmigrate.Migration{Version: graphProtocolFoundation + 2, Name: file, SQL: string(text)}, graphProtocolFoundation, false, nil); len(got) != 0 {
			t.Errorf("source data/non-graph scope control %s refused: %v", file, got)
		}
	}
}
