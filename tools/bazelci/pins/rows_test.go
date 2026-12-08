package pins

import (
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

// ParseRows reads testdata/rows.yaml as rows.golden.json says, which is what
// //bazel/bun:tool_row_test holds bazel/bun/repositories.bzl's _tool_row to over the same two
// files, and a case of .github/scripts/check-ci-tools.test.sh holds that gate's line_rows to: the
// repository rules, bazel-pins and the gate's rule 6 read one row the same way.
func TestRowsGolden(t *testing.T) {
	rows, err := os.ReadFile(filepath.Join("testdata", "rows.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join("testdata", "rows.golden.json"))
	if err != nil {
		t.Fatal(err)
	}
	var golden map[string]map[string]string
	if err := json.Unmarshal(raw, &golden); err != nil {
		t.Fatal(err)
	}
	if len(golden) == 0 {
		t.Fatal("rows.golden.json names no row")
	}
	parsed := ParseRows(string(rows))
	for _, name := range slices.Sorted(maps.Keys(golden)) {
		want := golden[name]
		row, ok := RowNamed(parsed, name)
		got := row.Fields
		switch {
		case want == nil && ok:
			t.Errorf("row %s: read %v, and the golden reads no row of that name", name, got)
		case want != nil && !ok:
			t.Errorf("row %s: read no row, and the golden reads %v", name, want)
		case !maps.Equal(got, want):
			t.Errorf("row %s: read %v, and the golden reads %v", name, got, want)
		}
	}
}

// Every row of the fixture, in its order, each with the line of its `- name:`.
func TestParseRowsKeepsOrderAndLines(t *testing.T) {
	text := "tools:\n  - name: a\n    version: 1\n\n  - name: b\nother:\n  - name: c\n"
	var got []string
	var lines []int
	for _, row := range ParseRows(text) {
		got = append(got, row.Name)
		lines = append(lines, row.Line)
	}
	if !slices.Equal(got, []string{"a", "b", "c"}) || !slices.Equal(lines, []int{2, 5, 7}) {
		t.Errorf("ParseRows = %v at lines %v, want [a b c] at [2 5 7]", got, lines)
	}
}
