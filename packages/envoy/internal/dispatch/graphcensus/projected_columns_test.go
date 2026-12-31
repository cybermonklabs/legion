package graphcensus

import (
	"maps"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/graphcensus/censustest"
)

var projectedTables = slices.Sorted(maps.Keys(censustest.ProjectedColumns()))

var censusTableRead = regexp.MustCompile(`(?i)\b(?:from|join)\s+(?:only\s+)?(?:\w+\.)?(` + literalAlternation(projectedTables) +
	`)\b(?:\s+(?:as\s+)?([a-z_][a-z0-9_]*))?`)

func literalAlternation(words []string) string {
	quoted := make([]string, len(words))
	for index, word := range words {
		quoted[index] = regexp.QuoteMeta(word)
	}
	return strings.Join(quoted, "|")
}

var unaliasedTableWords = []string{
	"cross", "except", "fetch", "for", "full", "group", "having", "inner", "intersect", "join", "lateral",
	"left", "limit", "natural", "offset", "on", "order", "right", "union", "using", "where", "window",
}

func TestEveryColumnTheCensusComparesIsOneTheProjectionScanHolds(t *testing.T) {
	compared := map[string]map[string][]string{}
	statements := 0
	for _, held := range projections {
		for _, statement := range [...]string{held.rows, held.names, held.pastBound} {
			if statement == "" {
				continue
			}
			statements++
			for table, columns := range censusColumnsOf(t, held.name, statement) {
				if compared[table] == nil {
					compared[table] = map[string][]string{}
				}
				for _, column := range columns {
					if !slices.Contains(compared[table][column], held.name) {
						compared[table][column] = append(compared[table][column], held.name)
					}
				}
			}
		}
	}
	if statements == 0 {
		t.Fatal("no projection of the census has a row side statement, so no column the census compares was read")
	}
	if len(projectedTables) == 0 {
		t.Fatal("censustest.ProjectedColumns lists no table, so no table that projects the store is held to the census")
	}
	projected := censustest.ProjectedColumns()
	for _, table := range projectedTables {
		if len(compared[table]) == 0 {
			t.Errorf("the census's row sides read no column of %s, a table that projects the store: either the census no longer holds it against the store, or this reading of its statements broke", table)
			continue
		}
		columns := slices.Sorted(maps.Keys(compared[table]))
		for _, column := range columns {
			if _, listed := projected[table][column]; !listed {
				t.Errorf("the census compares %s.%s (the row side of %s), which censustest.ProjectedColumns does not list for %s: a column the census holds against the store is one the store states, so the guard that reads this list (internal/dispatch/api/tests/issues/projection_sql_guard_test.go) must refuse a migration or a stored function that updates it",
					table, column, strings.Join(compared[table][column], ", "), table)
			}
		}
		t.Logf("the census compares %s.%s", table, strings.Join(columns, ", "+table+"."))
	}
}

func censusColumnsOf(t *testing.T, kind, statement string) map[string][]string {
	t.Helper()
	aliases := map[string]string{}
	for _, read := range censusTableRead.FindAllStringSubmatch(statement, -1) {
		table, alias := strings.ToLower(read[1]), strings.ToLower(read[2])
		aliases[table] = table
		if alias == "" || slices.Contains(unaliasedTableWords, alias) {
			t.Errorf("the row side of %s reads %s under no alias, so this test cannot read which of its columns the census compares: give it one in the census's statement", kind, table)
			continue
		}
		if bound, taken := aliases[alias]; taken && bound != table {
			t.Errorf("the row side of %s gives %s and %s the one alias %s, so this test cannot read which of the two a column is of", kind, bound, table, alias)
		}
		aliases[alias] = table
	}
	columns := map[string][]string{}
	for _, alias := range slices.Sorted(maps.Keys(aliases)) {
		qualified := regexp.MustCompile(`(?i)\b` + regexp.QuoteMeta(alias) + `\.([a-z_][a-z0-9_]*)\b`)
		for _, column := range qualified.FindAllStringSubmatch(statement, -1) {
			columns[aliases[alias]] = append(columns[aliases[alias]], strings.ToLower(column[1]))
		}
	}
	return columns
}
