package servicedurables

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// architectureDoc is packages/envoy/docs/architecture.md, from this package's directory.
var architectureDoc = filepath.Join("..", "docs", "architecture.md")

// The markers around docs/architecture.md's table of the service durables' values.
const (
	valuesBegin = "<!-- service-durable-values:start -->"
	valuesEnd   = "<!-- service-durable-values:end -->"
)

// docsValues is the table between the markers of doc: the backquoted value of the first cell of
// each row below its separator line, in the table's order.
func docsValues(t *testing.T, doc string) []string {
	t.Helper()
	_, rest, begun := strings.Cut(doc, valuesBegin)
	table, _, ended := strings.Cut(rest, valuesEnd)
	if !begun || !ended {
		t.Fatalf("%s holds no table between %s and %s", architectureDoc, valuesBegin, valuesEnd)
	}
	var listed []string
	below := false
	for line := range strings.Lines(table) {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "|") {
			continue
		}
		if !below {
			below = strings.HasPrefix(line, "| ---")
			continue
		}
		cell, isValue := strings.CutPrefix(line, "| `")
		value, _, closed := strings.Cut(cell, "`")
		if !isValue || !closed {
			t.Fatalf("the docs table's row %q names no value in backquotes in its first cell", line)
		}
		listed = append(listed, value)
	}
	if !below {
		t.Fatalf("the table between %s and %s in %s has no separator line", valuesBegin, valuesEnd, architectureDoc)
	}
	return listed
}

// The table docs/architecture.md's "Service durables" holds between its markers is Values, row for
// row in the same order: a value on one side alone, a value listed twice, or a change of order
// fails, naming both lists. Each value the table names has its kind of count in the row, so a
// value the code adds without its row in the docs fails here.
func TestTheServiceDurableValuesAreTheDocsList(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile(architectureDoc)
	if err != nil {
		t.Fatalf("read %s: %v", architectureDoc, err)
	}
	if listed, values := docsValues(t, string(raw)), Values(); !slices.Equal(listed, values) {
		t.Fatalf("the service durable values of %s are %v, and the code's (Values) are %v", architectureDoc, listed, values)
	}
}
