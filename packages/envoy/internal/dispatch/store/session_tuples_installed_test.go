package store

import (
	"fmt"
	"testing"
)

// TestTheMigrationsMarkASessionOfManyTuples: the other tests of these marks install the functions of the registry over
// those of the migrations, so they pass where no migration brings the step.
func TestTheMigrationsMarkASessionOfManyTuples(t *testing.T) {
	t.Parallel()
	for _, before := range []bool{false, true} {
		t.Run(fmt.Sprintf("before the marks %t", before), func(t *testing.T) {
			t.Parallel()
			database := openTestStore(t)
			setSessionHistory(t, database, "-infinity")
			plant(t, database, "projects", map[string]any{"key": "ALPHA"})
			if before {
				classes := beforeSessionTuples(RowSecurityClasses)
				var installed []string
				for name, table := range classes {
					if table.installed() {
						installed = append(installed, name)
					}
				}
				sql, err := classes.propagateSQL("agent_sessions", installed)
				if err != nil {
					t.Fatal(err)
				}
				changeRow(t, database, sql)
			}
			sessionTupleSeed(t, database, "many", 201, 0, 0)
			sessionTupleUse(t, database, "many", "ALPHA")
			if marked := sessionTupleMarked(t, database, "many"); marked == before {
				t.Fatalf("a session of 201 tuples has a mark: %t, want %t", marked, !before)
			}
		})
	}
}
