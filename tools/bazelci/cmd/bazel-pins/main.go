// Command bazel-pins reads the repository's tool pins.
//
//	bazel-pins build-args [-root <the repository's root>]
//	bazel-pins rows-changed --base <path> --head <path> --prefix <prefix>
//
// build-args reads .github/ci-tools.yaml, go.work, MODULE.bazel.lock and .bun-version under the
// root (the working directory by default) and prints one --build-arg NAME=value line per pin.
// tools/bazelci/pins says which value each argument takes. The worker image's workflow and
// Bazel target pass the lines to their build commands.
//
// rows-changed exits 0 only when both manifests are readable, valid YAML and hold identical
// nonempty selections of rows whose names start with prefix, including their raw row bodies.
// A changed or uncertain selection exits 1; a usage error exits 2.
package main

import (
	"bytes"
	"flag"
	"fmt"
	"io"
	"maps"
	"os"
	"slices"
	"strings"

	"github.com/cybermonklabs/legion/tools/bazelci/pins"

	"gopkg.in/yaml.v3"
)

const usage = "usage: bazel-pins build-args [-root <the repository's root>]\n" +
	"       bazel-pins rows-changed --base <path> --head <path> --prefix <prefix>"

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, stdout, stderr io.Writer) int {
	if len(args) > 0 && args[0] == "rows-changed" {
		return rowsChanged(args[1:], stderr)
	}
	if len(args) == 0 || args[0] != "build-args" {
		fmt.Fprintln(stderr, usage)
		return 2
	}
	flags := flag.NewFlagSet("bazel-pins build-args", flag.ContinueOnError)
	flags.SetOutput(stderr)
	root := flags.String("root", ".", "the repository's root, which holds the files the pins are read from")
	if err := flags.Parse(args[1:]); err != nil {
		fmt.Fprintln(stderr, usage)
		return 2
	}
	if flags.NArg() != 0 {
		fmt.Fprintln(stderr, usage)
		return 2
	}
	in, err := pins.ReadInputs(*root)
	if err != nil {
		fmt.Fprintf(stderr, "bazel-pins: %v\n", err)
		return 1
	}
	buildArgs, err := pins.BuildArgs(in)
	if err != nil {
		fmt.Fprintf(stderr, "bazel-pins: %v\n", err)
		return 1
	}
	for _, arg := range buildArgs {
		fmt.Fprintln(stdout, arg)
	}
	return 0
}

func rowsChanged(args []string, stderr io.Writer) int {
	flags := flag.NewFlagSet("bazel-pins rows-changed", flag.ContinueOnError)
	flags.SetOutput(stderr)
	base := flags.String("base", "", "the base manifest")
	head := flags.String("head", "", "the head manifest")
	prefix := flags.String("prefix", "", "the row name prefix")
	if err := flags.Parse(args); err != nil {
		return 2
	}
	if flags.NArg() != 0 || *base == "" || *head == "" || *prefix == "" {
		fmt.Fprintln(stderr, usage)
		return 2
	}
	before, baseErr := selectedRows(*base, *prefix)
	after, headErr := selectedRows(*head, *prefix)
	if baseErr != nil || headErr != nil {
		for _, err := range []error{baseErr, headErr} {
			if err != nil {
				fmt.Fprintf(stderr, "bazel-pins: %v\n", err)
			}
		}
		return 1
	}
	if !slices.EqualFunc(before, after, func(a, b selectedRow) bool {
		return a.name == b.name && maps.Equal(a.fields, b.fields) && slices.Equal(a.body, b.body)
	}) {
		return 1
	}
	return 0
}

type selectedRow struct {
	name   string
	fields map[string]string
	body   []string
}

func selectedRows(path, prefix string) ([]selectedRow, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	// ParseRows is deliberately permissive. Validate the complete YAML document first, then
	// retain raw selected lines too: ignored fields or overwritten duplicate values cannot hide.
	decoder := yaml.NewDecoder(bytes.NewReader(raw))
	var document map[string]any
	if err := decoder.Decode(&document); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	var extra any
	if err := decoder.Decode(&extra); err != io.EOF {
		return nil, fmt.Errorf("%s: expected one YAML document", path)
	}
	text := string(raw)
	lines := strings.Split(text, "\n")
	rows := pins.ParseRows(text)
	var selected []selectedRow
	for i, row := range rows {
		if !strings.HasPrefix(row.Name, prefix) {
			continue
		}
		end := len(lines)
		if i+1 < len(rows) {
			end = rows[i+1].Line - 1
		}
		body := []string{lines[row.Line-1]}
		for _, line := range lines[row.Line:end] {
			stripped := strings.TrimSpace(line)
			if stripped == "" || strings.HasPrefix(stripped, "#") {
				continue
			}
			if !strings.HasPrefix(line, " ") {
				break
			}
			// A selected row must use the flat fields that ParseRows reads. Valid YAML
			// outside that subset is uncertain even when both copies are identical.
			key, _, found := strings.Cut(stripped, ":")
			if !strings.HasPrefix(line, "    ") || len(line) <= 4 ||
				line[4] == ' ' || line[4] == '\t' || !found || strings.TrimSpace(key) == "" {
				return nil, fmt.Errorf("%s: unparsed field under row %s", path, row.Name)
			}
			body = append(body, line)
		}
		selected = append(selected, selectedRow{name: row.Name, fields: row.Fields, body: body})
	}
	if len(selected) == 0 {
		return nil, fmt.Errorf("%s: no rows with prefix %q", path, prefix)
	}
	return selected, nil
}
