package contractstore

import (
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/tables/contractsource"
)

func TestSummaryUsesRefusesUnknownAndPreservesColumnPrecision(t *testing.T) {
	change := Change{Table: "entries", Column: "label", Kind: "dropped"}
	at := contractsource.Location{File: "read.go", Line: 12, Function: "example.com/old.read"}
	for _, row := range []struct {
		name string
		site contractsource.Site
		used, unknown bool
	}{
		{"other column", contractsource.Site{Location: at, Dependencies: []contractsource.Dependency{{Table: "entries", Columns: []string{"id"}}}}, false, false},
		{"used column", contractsource.Site{Location: at, Dependencies: []contractsource.Dependency{{Table: "entries", Columns: []string{"label"}}}}, true, false},
		{"whole row", contractsource.Site{Location: at, Dependencies: []contractsource.Dependency{{Table: "entries", AllColumns: true}}}, true, false},
		{"other table", contractsource.Site{Location: at, Dependencies: []contractsource.Dependency{{Table: "other", Columns: []string{"label"}}}}, false, false},
		{"unresolved SQL", contractsource.Site{Location: at, Unknown: []string{"SQL comes from a function parameter"}}, false, true},
		{"broker label is not an exclusion", contractsource.Site{Location: at, Origins: []string{"broker"}, Unknown: []string{"SQL comes from a function parameter"}}, false, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			uses, err := SummaryUses(contractsource.Manifest{Sites: []contractsource.Site{row.site}}, []Change{change})
			if row.unknown {
				if err == nil || !strings.Contains(err.Error(), "read.go") || !strings.Contains(err.Error(), "entries.label") {
					t.Fatalf("unknown site authorized contraction: uses=%v err=%v", uses, err)
				}
				return
			}
			if err != nil || (len(uses) > 0) != row.used {
				t.Fatalf("uses=%v err=%v; want used=%t", uses, err, row.used)
			}
		})
	}
}
