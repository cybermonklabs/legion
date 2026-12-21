package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

// The relock entries live in one directory, one file for each lock of a shipped image, named
// <entry>.json. Each holds exactly four fields, every one present:
//
//   - lock_files: the lock files the relock rewrites, paths from the workspace's root; they hold
//     MODULE.bazel.lock, whose facts keep the snapshot's index digests.
//   - marker: the name that marks each line of MODULE.bazel that holds the entry's snapshot date: a
//     line of MODULE.bazel is marked for an entry when it ends with
//     ` # relock:<marker>[,<marker>...]`, a list of entry markers joined by `,` with no space,
//     that holds the entry's marker (module.go).
//   - rows: null, or the PGDG rows the entry moves: `file`, the file that holds them; `key`, the
//     directory under bazel/image/keys of the key both suites are signed with; `main`, the suite
//     the rows move from, and `archive`, the suite that keeps every build, whose `uri` is the base
//     of each row's URL, each a {uri, dist, component, architecture}; and `rows`, each row's
//     `name =` in the file mapped to its bound kind (rows.go).
//   - refresh: null, or the refresh step: `test`, a test label the relock workflow runs uncached,
//     and `outputs`, the paths under the test's package it regenerates, which the test writes at
//     the same path under its undeclared outputs.
const (
	entryDir   = "bazel/image/relock"
	keysDir    = "bazel/image/keys"
	debianKeys = keysDir + "/debian"
	mainLock   = "MODULE.bazel.lock"
)

type entry struct {
	name      string
	path      string
	LockFiles []string     `json:"lock_files"`
	Marker    string       `json:"marker"`
	Rows      *rowsSpec    `json:"rows"`
	Refresh   *refreshSpec `json:"refresh"`
}

type rowsSpec struct {
	File    string            `json:"file"`
	Key     string            `json:"key"`
	Main    suite             `json:"main"`
	Archive suite             `json:"archive"`
	Rows    map[string]string `json:"rows"`
}

type suite struct {
	URI          string `json:"uri"`
	Dist         string `json:"dist"`
	Component    string `json:"component"`
	Architecture string `json:"architecture"`
}

type refreshSpec struct {
	Test    string   `json:"test"`
	Outputs []string `json:"outputs"`
}

var (
	namePattern    = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]*$`)
	rowNamePattern = regexp.MustCompile(`^[a-z0-9_]+$`)
	pathPattern    = regexp.MustCompile(`^[A-Za-z0-9._+/-]+$`)
	labelPattern   = regexp.MustCompile(`^//([A-Za-z0-9._/-]*):([A-Za-z0-9._-]+)$`)
	uriPattern     = regexp.MustCompile(`^https://[A-Za-z0-9.-]+(/[A-Za-z0-9._~+-]+)*$`)
	suiteName      = regexp.MustCompile(`^[a-z0-9][a-z0-9.+_-]*$`)
	bounds         = map[string]bool{"major": true, "upstream": true, "newest": true}
)

// cleanPath reports whether p is a path relative to the workspace's root that names no parent,
// no `.` element and nothing outside the characters a repository path here uses.
func cleanPath(p string) bool {
	if !pathPattern.MatchString(p) || path.Clean(p) != p || path.IsAbs(p) || p == "." {
		return false
	}
	for _, element := range strings.Split(p, "/") {
		if element == ".." || element == ".git" {
			return false
		}
	}
	return true
}

// strictFields decodes one JSON object, refusing a field that is missing or one that is not
// among fields, then decodes it into v.
func strictFields(data []byte, what string, fields []string, v any) error {
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		return fmt.Errorf("%s is not a JSON object: %v", what, err)
	}
	if raw == nil {
		return fmt.Errorf("%s is null, not a JSON object", what)
	}
	known := map[string]bool{}
	for _, field := range fields {
		known[field] = true
		if _, ok := raw[field]; !ok {
			return fmt.Errorf("%s lacks the field %q", what, field)
		}
	}
	var unknown []string
	for field := range raw {
		if !known[field] {
			unknown = append(unknown, field)
		}
	}
	if len(unknown) > 0 {
		sort.Strings(unknown)
		return fmt.Errorf("%s holds the field %q, which no relock entry has", what, unknown[0])
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(v); err != nil {
		return fmt.Errorf("%s: %v", what, err)
	}
	return nil
}

func readEntry(root, rel string) (*entry, error) {
	dir, file := path.Split(rel)
	name := strings.TrimSuffix(file, ".json")
	if dir != entryDir+"/" || name == file || !namePattern.MatchString(name) {
		return nil, fmt.Errorf("the entry %s is not %s/<name>.json, a name of lower-case letters, digits, '_' and '-'", rel, entryDir)
	}
	data, err := os.ReadFile(filepath.Join(root, rel))
	if err != nil {
		return nil, fmt.Errorf("reading the entry %s: %w", rel, err)
	}
	e := &entry{name: name, path: rel}
	if err := strictFields(data, "the entry "+rel, []string{"lock_files", "marker", "rows", "refresh"}, e); err != nil {
		return nil, err
	}
	if err := e.check(data); err != nil {
		return nil, fmt.Errorf("the entry %s: %w", rel, err)
	}
	return e, nil
}

func (e *entry) check(data []byte) error {
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	if len(e.LockFiles) == 0 {
		return fmt.Errorf("lock_files names no lock file")
	}
	seen := map[string]bool{}
	for _, lock := range e.LockFiles {
		if !cleanPath(lock) {
			return fmt.Errorf("the lock file %q is not a clean path from the workspace's root", lock)
		}
		if seen[lock] {
			return fmt.Errorf("lock_files names %s twice", lock)
		}
		seen[lock] = true
	}
	if !seen[mainLock] {
		return fmt.Errorf("lock_files does not name %s, whose facts keep the snapshot's index digests", mainLock)
	}
	if !namePattern.MatchString(e.Marker) {
		return fmt.Errorf("the marker %q is not a name of lower-case letters, digits, '_' and '-'", e.Marker)
	}
	if e.Rows != nil {
		if err := strictFields(raw["rows"], "its rows", []string{"file", "key", "main", "archive", "rows"}, &rowsSpec{}); err != nil {
			return err
		}
		var parts map[string]json.RawMessage
		if err := json.Unmarshal(raw["rows"], &parts); err != nil {
			return err
		}
		for _, which := range []string{"main", "archive"} {
			if err := strictFields(parts[which], "its rows' "+which+" suite", []string{"uri", "dist", "component", "architecture"}, &suite{}); err != nil {
				return err
			}
		}
		if err := e.Rows.check(); err != nil {
			return err
		}
	}
	if e.Refresh != nil {
		if err := strictFields(raw["refresh"], "its refresh step", []string{"test", "outputs"}, &refreshSpec{}); err != nil {
			return err
		}
		if err := e.Refresh.check(); err != nil {
			return err
		}
	}
	return nil
}

func (r *rowsSpec) check() error {
	if !cleanPath(r.File) {
		return fmt.Errorf("the rows file %q is not a clean path from the workspace's root", r.File)
	}
	if dir, base := path.Split(r.Key); dir != keysDir+"/" || !namePattern.MatchString(base) {
		return fmt.Errorf("the rows key %q is not a directory %s/<name>", r.Key, keysDir)
	}
	for which, s := range map[string]suite{"main": r.Main, "archive": r.Archive} {
		if !uriPattern.MatchString(s.URI) {
			return fmt.Errorf("the %s suite's uri %q is not an https address with no trailing /", which, s.URI)
		}
		for field, value := range map[string]string{"dist": s.Dist, "component": s.Component, "architecture": s.Architecture} {
			if !suiteName.MatchString(value) {
				return fmt.Errorf("the %s suite's %s %q is not a name of lower-case letters, digits, '.', '+', '_' and '-'", which, field, value)
			}
		}
	}
	if r.Main.Architecture != r.Archive.Architecture {
		return fmt.Errorf("the main suite's architecture %s is not the archive suite's %s", r.Main.Architecture, r.Archive.Architecture)
	}
	if len(r.Rows) == 0 {
		return fmt.Errorf("its rows name no row")
	}
	for name, bound := range r.Rows {
		if !rowNamePattern.MatchString(name) {
			return fmt.Errorf("the row %q is not a name of lower-case letters, digits and '_'", name)
		}
		if !bounds[bound] {
			return fmt.Errorf("the row %s has the bound %q, not major, upstream or newest", name, bound)
		}
	}
	return nil
}

func (r *refreshSpec) check() error {
	m := labelPattern.FindStringSubmatch(r.Test)
	if m == nil || (m[1] != "" && !cleanPath(m[1])) {
		return fmt.Errorf("the refresh test %q is not a label //<package>:<name> of this repository", r.Test)
	}
	if len(r.Outputs) == 0 {
		return fmt.Errorf("the refresh step names no output path")
	}
	for _, out := range r.Outputs {
		if !cleanPath(out) || (m[1] != "" && !strings.HasPrefix(out, m[1]+"/")) {
			return fmt.Errorf("the refresh output %q is not a clean path under the test's package %s", out, m[1])
		}
	}
	return nil
}

// rowNames is the entry's rows, sorted.
func (r *rowsSpec) rowNames() []string {
	names := make([]string, 0, len(r.Rows))
	for name := range r.Rows {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}
