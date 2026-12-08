// Package pins reads the pins of the tools that the worker image and a CI job both use, from the
// one place each lives: a row of .github/ci-tools.yaml, or go.work's `go` line with
// MODULE.bazel.lock's Go SDK for Go, and .bun-version for Bun. It makes the worker image's build
// arguments from them (BuildArgs, which `bazel-pins build-args` prints), and lists each ARG
// default of packages/daemon/docker/worker.Dockerfile that still holds such a pin (Inventory).
package pins

import "strings"

// Row is one row of .github/ci-tools.yaml: a `  - name: <name>` line and the indented
// `key: value` lines under it.
//
// ParseRows reads the rows line by line, as bazel/bun/repositories.bzl's _tool_row and
// .github/scripts/check-ci-tools.sh's line_rows do, so bun_toolchain, the repository rule that
// reads the bun rows with _tool_row, bazel-pins, and that gate's rule 6, which holds each row's
// YAML reading to line_rows', take a row the same way.
// testdata/rows.yaml and testdata/rows.golden.json are the one golden the three readers are held
// to: TestRowsGolden here, //bazel/bun:tool_row_test, and a case of
// .github/scripts/check-ci-tools.test.sh.
type Row struct {
	// Name is the text after `- name:`.
	Name string
	// Line is the line of the `- name:` line, from 1.
	Line int
	// Fields holds every field of the row but name, as _tool_row returns them: the value stripped
	// of white space, then of double quotes. .github/scripts/check-ci-tools.sh's rule 6 refuses a
	// row value that YAML, which .github/scripts/ci-tools.sh reads a row with, reads as other text.
	Fields map[string]string
}

// rowStart begins a row: _tool_row matches this text at the start of a line, and nothing else.
const rowStart = "  - name: "

// ParseRows returns every row of text, in order.
//
// A row runs from its `- name:` line to the next one, or to the next non-empty line that does
// not start with a space (a top-level key such as `no_second_source:`). Inside it, a line read as
// a field starts with four spaces, is no comment, and holds a colon: the key is the text before
// the first colon, the value the text after it.
func ParseRows(text string) []Row {
	var rows []Row
	open := false
	for number, line := range strings.Split(text, "\n") {
		line = strings.TrimSuffix(line, "\r")
		if strings.HasPrefix(line, rowStart) {
			rows = append(rows, Row{
				Name:   strings.TrimSpace(line[len(rowStart):]),
				Line:   number + 1,
				Fields: map[string]string{},
			})
			open = true
			continue
		}
		if !open {
			continue
		}
		if line != "" && !strings.HasPrefix(line, " ") {
			open = false
			continue
		}
		stripped := strings.TrimSpace(line)
		if !strings.HasPrefix(line, "    ") || strings.HasPrefix(stripped, "#") || !strings.Contains(stripped, ":") {
			continue
		}
		key, value, _ := strings.Cut(stripped, ":")
		rows[len(rows)-1].Fields[strings.TrimSpace(key)] = strings.Trim(strings.TrimSpace(value), `"`)
	}
	return rows
}

// RowNamed returns the first of rows named name, as _tool_row does, and false when no row has that
// name.
func RowNamed(rows []Row, name string) (Row, bool) {
	for _, row := range rows {
		if row.Name == name {
			return row, true
		}
	}
	return Row{}, false
}
