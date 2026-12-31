package rows

import (
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/asof"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
)

// A read at a past time finds what the tables held then under their names. A select that Now returns
// reads the present all the same, so binding it to the past leaves its plan as it was.
func TestNowReadsThePresentForEveryColumn(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	cut := asof.CutAt(time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC))
	plan := func(statement string) string {
		t.Helper()
		lines, err := database.Pool.Query(t.Context(), `explain (costs off) `+statement)
		if err != nil {
			t.Fatal(err)
		}
		read, err := pgx.CollectRows(lines, pgx.RowTo[string])
		if err != nil {
			t.Fatalf("explain %s: %v", statement, err)
		}
		return strings.Join(read, "\n")
	}
	changed := func(selected string) bool {
		t.Helper()
		statement := `select * from ` + selected + ` a`
		bound, err := asof.Bind(statement, cut)
		if err != nil {
			t.Fatal(err)
		}
		return plan(bound) != plan(statement)
	}
	for column := range definitions {
		if changed(Now(Judged(column))) {
			t.Errorf("Now leaves a table of %s to the past", column)
		}
		if !changed(Judged(column)) {
			t.Errorf("%s reads the present without Now", column)
		}
	}
}
