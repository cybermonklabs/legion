package store

import (
	"flag"
	"os"
	"testing"
)

var updateKeyConstraints = flag.Bool("update-key-constraints", false, "write the migrations that add and validate the constraints on stored keys")

func TestTheKeyConstraintMigrationsMatchTheirGenerator(t *testing.T) {
	for _, migration := range []struct {
		name, header string
		render       func() (string, error)
	}{
		{"20261229110001_row_security_key_constraints.up.sql", `
-- Adds what holds the stored keys: on each keyed table a check that a row has all of its keys, and beside each
-- foreign key to an issue a second one that holds the copied project to the issue's. NOT VALID reads no stored
-- row, so each table is locked only for a moment.
`, RowSecurityClasses.constraintsSQL},
		{"20261229110002_row_security_key_constraints_validated.up.sql", `
-- Reads each keyed table once for each constraint that the migration before this one added. Reads and writes of the
-- table go on beside it.
set local statement_timeout = '30min';
`, RowSecurityClasses.validationsSQL},
	} {
		rendered, err := migration.render()
		if err != nil {
			t.Fatal(err)
		}
		path, want := "migrations/"+migration.name, "-- "+migration.name+"\n--"+migration.header+rendered
		if *updateKeyConstraints {
			if err := os.WriteFile(path, []byte(want), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		held, err := os.ReadFile(path)
		if err != nil || string(held) != want {
			t.Errorf("%s differs from its generator (%v); write it with -run %s -update-key-constraints", path, err, t.Name())
		}
	}
}
