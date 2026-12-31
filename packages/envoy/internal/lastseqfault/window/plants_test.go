package window

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

const root = "../../../../.."

type ledgerLine struct {
	plant, control, test, row string
}

func readLedger(t *testing.T, path string) []ledgerLine {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")
	if len(lines) < 2 || lines[0] != "plant\tcontrol\ttest\trow" {
		t.Fatalf("%s does not begin with its header line, plant, control, test and row parted by tabs", path)
	}
	var ledger []ledgerLine
	for i, line := range lines[1:] {
		fields := strings.Split(line, "\t")
		if len(fields) != 4 || slices.ContainsFunc(fields, func(f string) bool { return strings.TrimSpace(f) == "" }) {
			t.Fatalf("%s line %d does not give a plant, a control, a test and a row: %q", path, i+2, line)
		}
		ledger = append(ledger, ledgerLine{fields[0], fields[1], fields[2], fields[3]})
	}
	return ledger
}

func testLiterals(t *testing.T, dirs ...string) map[string][]string {
	t.Helper()
	var paths []string
	for _, dir := range dirs {
		found, err := filepath.Glob(filepath.Join(dir, "*_test.go"))
		if err != nil {
			t.Fatal(err)
		}
		paths = append(paths, found...)
	}
	literals := map[string][]string{}
	for _, path := range paths {
		file, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}
		for _, decl := range file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Body == nil || !strings.HasPrefix(fn.Name.Name, "Test") {
				continue
			}
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				if lit, ok := n.(*ast.BasicLit); ok && lit.Kind == token.STRING {
					if s, err := strconv.Unquote(lit.Value); err == nil {
						literals[fn.Name.Name] = append(literals[fn.Name.Name], s)
					}
				}
				return true
			})
		}
	}
	return literals
}

func checkLedger(t *testing.T, ledger []ledgerLine, tests map[string][]string, scriptName, script string) {
	t.Helper()
	seen := map[ledgerLine]bool{}
	for _, l := range ledger {
		if seen[l] {
			t.Errorf("the ledger gives %q twice", l.plant)
		}
		seen[l] = true
		held := strings.Count(script, "\ncheck \""+l.row)
		if l.test != scriptName {
			held = 0
			for _, s := range tests[l.test] {
				if strings.HasPrefix(s, l.row) {
					held++
				}
			}
		}
		if held != 1 {
			t.Errorf("%s (control: %s) names the row %q of %s, which %d rows begin with; one must", l.plant, l.control, l.row, l.test, held)
		}
	}
}

// Each plant of part 5 of storage-v-fault-merge-group that this package's tests, cmd/secondbuild's
// or forced-order.test.sh hold has a line in testdata/plants/ledger.tsv naming the plant and its
// control by the check's words, and its test and row, by a prefix of the row's name, so a tester
// maps each plant to its row by name. This test reads the names alone: it fails a line whose row
// no test names, or two do, and shows neither that a row runs nor that its control fails it.
func TestThePlantsLedgerNamesTheRowOfEachPlant(t *testing.T) {
	t.Parallel()
	script, err := os.ReadFile(filepath.Join(root, "packages/envoy/scripts/forced-order.test.sh"))
	if err != nil {
		t.Fatal(err)
	}
	checkLedger(t, readLedger(t, "testdata/plants/ledger.tsv"), testLiterals(t, ".", "cmd/secondbuild"), "forced-order.test.sh", string(script))
}

// Internal/lastseqfault's ledger, its testdata/plants/ledger.tsv, does the same for the plants that
// package's tests hold.
func TestTheLastSeqFaultPlantsLedgerNamesTheRowOfEachPlant(t *testing.T) {
	t.Parallel()
	checkLedger(t, readLedger(t, "../testdata/plants/ledger.tsv"), testLiterals(t, ".."), "", "")
}
