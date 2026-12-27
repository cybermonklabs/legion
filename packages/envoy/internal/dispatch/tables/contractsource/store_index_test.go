package contractsource

import (
	"path/filepath"
	"slices"
	"sync"
	"testing"

	"golang.org/x/tools/go/ssa"
)

var storeIndexFixture = sync.OnceValues(func() (*Program, error) {
	root := filepath.Join(fixtureRoot, "storeindex")
	if err := writeFixtureFiles(root, map[string]string{
		"go.mod": "module example.com/storeindex\n\ngo 1.27\n",
		"main.go": `package main
type queryAlias = string
type distinctQuery string
type aliasedHolder struct{ sql string }
type distinctHolder struct{ sql distinctQuery }

func writeAliasedIndex(values []queryAlias, index int) {
	values[index] = "select label from entries"
}

func readAliasedField() string {
	var h aliasedHolder
	h.sql = "select id from entries"
	return h.sql
}

func readDistinctField() string {
	var h distinctHolder
	h.sql = "select id from entries"
	return string(h.sql)
}

func main() {}
`,
	}); err != nil {
		return nil, err
	}
	return loadFixtureProgram(root, "./...")
})

func TestIndexedStoresPreserveUnknownTypeAliasWrites(t *testing.T) {
	program, err := storeIndexFixture()
	if err != nil {
		t.Fatal(err)
	}
	inventory, err := BuildInventory(program)
	if err != nil {
		t.Fatal(err)
	}
	flow, err := newValueFlow(program, inventory)
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct {
		function string
		known    bool
	}{
		{"readAliasedField", false},
		{"readDistinctField", true},
	} {
		t.Run(row.function, func(t *testing.T) {
			fn := program.Packages[0].Func(row.function)
			if fn == nil {
				t.Fatal("fixture function is absent")
			}
			for _, block := range fn.Blocks {
				for _, instruction := range block.Instrs {
					returned, ok := instruction.(*ssa.Return)
					if !ok {
						continue
					}
					texts, known := flow.texts(returned.Results[0], map[ssa.Value]bool{})
					if known != row.known {
						t.Fatalf("inferred SQL = %q, known=%t; want known=%t", texts, known, row.known)
					}
					if known && !slices.Equal(texts, []string{"select id from entries"}) {
						t.Fatalf("distinct-type field lost its constant SQL: %q", texts)
					}
					return
				}
			}
			t.Fatal("fixture return is absent")
		})
	}
}
