package main

import (
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"go/format"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

// busDir is package bus's directory, from the repository's root; sourceFile is the file the split
// reads, and keeps each declaration the table names for it or names for no file.
const (
	busDir     = "packages/envoy/internal/bus"
	sourceFile = "nats.go"
)

//go:embed split.json
var splitJSON []byte

// A table is split.json: each file of package bus the split writes, with the keys of the
// declarations it takes.
type table map[string][]string

var fileName = regexp.MustCompile(`^[a-z0-9_]+\.go$`)

func readTable(data []byte) (table, error) {
	var t table
	if err := json.Unmarshal(data, &t); err != nil {
		return nil, fmt.Errorf("read the table: %w", err)
	}
	files := map[string]string{}
	for file, keys := range t {
		if !fileName.MatchString(file) || strings.HasSuffix(file, "_test.go") {
			return nil, fmt.Errorf("the table names %q, which is no file name of a package's source", file)
		}
		for _, key := range keys {
			if other, ok := files[key]; ok {
				return nil, fmt.Errorf("the table names %s for both %s and %s", key, other, file)
			}
			files[key] = file
		}
	}
	return t, nil
}

// fileOf is the file the table names for each key.
func (t table) fileOf() map[string]string {
	files := map[string]string{}
	for file, keys := range t {
		for _, key := range keys {
			files[key] = file
		}
	}
	return files
}

// split splits the nats.go of package bus in the repository at root as t says, writes the srcs of
// the package's BUILD.bazel, and prints each declaration t names no file for and each key nats.go
// lacks. It writes into no file that exists but nats.go and BUILD.bazel.
func split(root string, t table, stdout io.Writer) error {
	dir := filepath.Join(root, filepath.FromSlash(busDir))
	src, err := os.ReadFile(filepath.Join(dir, sourceFile))
	if err != nil {
		return err
	}
	files, lines, err := splitSource(src, t)
	if err != nil {
		return err
	}
	for name := range files {
		if name == sourceFile {
			continue
		}
		if _, err := os.Lstat(filepath.Join(dir, name)); !errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("%s/%s exists, and the split writes no file that exists but %s", busDir, name, sourceFile)
		}
	}
	build, err := os.ReadFile(filepath.Join(dir, "BUILD.bazel"))
	if err != nil {
		return err
	}
	held, err := readSrcs(build)
	if err != nil {
		return fmt.Errorf("%s/BUILD.bazel: %w", busDir, err)
	}
	srcs, err := librarySrcs(dir, held)
	if err != nil {
		return err
	}
	for name := range files {
		if !slices.Contains(srcs, name) {
			srcs = append(srcs, name)
		}
	}
	slices.SortFunc(srcs, gazelleCompare)
	build, err = writeSrcs(build, srcs)
	if err != nil {
		return fmt.Errorf("%s/BUILD.bazel: %w", busDir, err)
	}
	for _, name := range slices.Sorted(maps.Keys(files)) {
		if err := os.WriteFile(filepath.Join(dir, name), files[name], 0o644); err != nil {
			return err
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "BUILD.bazel"), build, 0o644); err != nil {
		return err
	}
	for _, line := range lines {
		fmt.Fprintln(stdout, line)
	}
	return nil
}

// splitSource is the split of one nats.go: the text of each file it writes, nats.go always among
// them, and its lines: "unassigned <key>" for each declaration t names no file for, which stays in
// nats.go, then "absent <key>" for each key of t that nats.go lacks.
func splitSource(src []byte, t table) (map[string][]byte, []string, error) {
	g, err := parseGo(sourceFile, src)
	if err != nil {
		return nil, nil, err
	}
	uses, err := g.importUses()
	if err != nil {
		return nil, nil, fmt.Errorf("%s: %w", sourceFile, err)
	}
	fileOf := t.fileOf()
	var lines []string
	assigned := map[string][]int{sourceFile: nil}
	present := map[string]bool{}
	for i, d := range g.declarations {
		present[d.key] = true
		file, ok := fileOf[d.key]
		if !ok {
			file = sourceFile
			lines = append(lines, "unassigned "+d.key)
		}
		assigned[file] = append(assigned[file], i)
	}
	for _, file := range slices.Sorted(maps.Keys(t)) {
		for _, key := range t[file] {
			if !present[key] {
				lines = append(lines, "absent "+key)
			}
		}
	}
	files := map[string][]byte{}
	for file, indexes := range assigned {
		var b strings.Builder
		used := map[int]bool{}
		if file == sourceFile {
			b.WriteString(g.header)
			for i, imp := range g.imports {
				used[i] = imp.name == "_"
			}
		} else {
			b.WriteString("package " + g.file.Name.Name + "\n")
		}
		for _, d := range indexes {
			maps.Copy(used, uses[d])
		}
		writeImports(&b, g.imports, used)
		for n, d := range indexes {
			if n > 0 && indexes[n-1] == d-1 {
				b.Write(src[g.declarations[d-1].end:g.declarations[d].start])
			} else {
				b.WriteString("\n")
			}
			b.WriteString(g.declarations[d].text)
		}
		if file == sourceFile {
			b.WriteString(g.trailer)
		}
		text, err := format.Source([]byte(b.String()))
		if err != nil {
			return nil, nil, fmt.Errorf("format %s: %w", file, err)
		}
		files[file] = text
	}
	return files, lines, nil
}

// writeImports writes the imports of used in one block, each group of the source's that holds one
// a group of its own.
func writeImports(b *strings.Builder, imports []importSpec, used map[int]bool) {
	group := -1
	for i, imp := range imports {
		if !used[i] {
			continue
		}
		if group < 0 {
			b.WriteString("\nimport (\n")
		} else if imp.group != group {
			b.WriteString("\n")
		}
		group = imp.group
		b.WriteString("\t" + imp.text)
	}
	if group >= 0 {
		b.WriteString(")\n")
	}
}

// librarySrcs are the files Gazelle puts in the srcs of dir's go_library, in its order: each Go
// file but a test and a file the go command ignores. A file with a build constraint keeps its place
// in held, the srcs Gazelle last wrote, since whether Gazelle takes it depends on the tags its
// directives set (the repository's `# gazelle:build_tags`): a //go:build capture file is in no
// target, a //go:build !race one is.
func librarySrcs(dir string, held []string) ([]string, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var srcs []string
	for _, e := range entries {
		name := e.Name()
		if !e.Type().IsRegular() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") ||
			strings.HasPrefix(name, ".") || strings.HasPrefix(name, "_") {
			continue
		}
		src, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			return nil, err
		}
		expr, err := buildConstraint(src)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", name, err)
		}
		if expr == nil || slices.Contains(held, name) {
			srcs = append(srcs, name)
		}
	}
	slices.SortFunc(srcs, gazelleCompare)
	return srcs, nil
}

// gazelleCompare orders two file names as Gazelle orders a srcs list (bazel-gazelle's
// rule.sortExprLabels, from buildtools' string list sort): by the parts each splits into at "."
// and ":", part by part, then by the number of parts, then by the whole name. So kv.go comes before
// kv-legacy.go, which a byte order puts first.
func gazelleCompare(a, b string) int {
	pa := strings.Split(strings.ReplaceAll(a, ":", "."), ".")
	pb := strings.Split(strings.ReplaceAll(b, ":", "."), ".")
	for k := 0; k < len(pa) && k < len(pb); k++ {
		if c := strings.Compare(pa[k], pb[k]); c != 0 {
			return c
		}
	}
	if len(pa) != len(pb) {
		return len(pa) - len(pb)
	}
	return strings.Compare(a, b)
}

var srcsList = regexp.MustCompile(`^\s*("[^"\n]*"\s*,\s*)*("[^"\n]*"\s*)?$`)

// srcsSpan is where the names of the srcs of build's one go_library stand in it.
func srcsSpan(build string) (int, int, error) {
	const rule, attr = "\ngo_library(\n", "\n    srcs = ["
	if strings.Count(build, rule) != 1 {
		return 0, 0, errors.New("it holds no one go_library")
	}
	lib := strings.Index(build, rule)
	end := strings.Index(build[lib:], "\n)\n")
	if end < 0 {
		return 0, 0, errors.New("its go_library has no end")
	}
	at := strings.Index(build[lib:lib+end], attr)
	if at < 0 {
		return 0, 0, errors.New("its go_library has no srcs list")
	}
	open := lib + at + len(attr)
	closing := strings.Index(build[open:], "]")
	if closing < 0 || !srcsList.MatchString(build[open:open+closing]) || !strings.HasPrefix(build[open+closing:], "],\n") {
		return 0, 0, errors.New("its go_library's srcs is not a list of names")
	}
	return open, open + closing, nil
}

// readSrcs are the srcs of build's one go_library.
func readSrcs(build []byte) ([]string, error) {
	open, closing, err := srcsSpan(string(build))
	if err != nil {
		return nil, err
	}
	var srcs []string
	for _, field := range strings.Split(string(build[open:closing]), ",") {
		if field = strings.TrimSpace(field); field != "" {
			srcs = append(srcs, strings.Trim(field, `"`))
		}
	}
	return srcs, nil
}

// writeSrcs replaces the srcs of build's one go_library with srcs, laid out as Gazelle lays out a
// list: a single name on the attribute's line, more one to a line.
func writeSrcs(build []byte, srcs []string) ([]byte, error) {
	text := string(build)
	open, closing, err := srcsSpan(text)
	if err != nil {
		return nil, err
	}
	var b strings.Builder
	b.WriteString(text[:open])
	if len(srcs) == 1 {
		fmt.Fprintf(&b, "%q", srcs[0])
	} else {
		b.WriteString("\n")
		for _, src := range srcs {
			fmt.Fprintf(&b, "        %q,\n", src)
		}
		b.WriteString("    ")
	}
	b.WriteString(text[closing:])
	return []byte(b.String()), nil
}
