package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"

	"github.com/sjawhar/legion/tools/testkeys/internal/golist"
	"github.com/sjawhar/legion/tools/testkeys/internal/store"
)

var buildFiles = []string{"MODULE.bazel.lock", ".bazelrc", ".bazelversion"}

var buildDirs = []string{"patches", "bazel/patches", "bazel/go", "bazel/sh"}

var buildRoots = []string{"MODULE.bazel", "bazel/go/defs.bzl"}

var loadPattern = regexp.MustCompile(`(?:load|include)\(\s*"(//[^"]*|:[^"]*)"`)

func buildInputs(dir string) ([]string, error) {
	hashes := map[string]string{}
	add := func(name string) (string, error) {
		b, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(name)))
		if errors.Is(err, os.ErrNotExist) {
			return "", nil
		}
		hashes[name] = store.Key(string(b))
		return string(b), err
	}
	for _, name := range buildFiles {
		if _, err := add(name); err != nil {
			return nil, err
		}
	}
	for _, top := range buildDirs {
		err := filepath.WalkDir(filepath.Join(dir, filepath.FromSlash(top)), func(p string, d fs.DirEntry, err error) error {
			if errors.Is(err, os.ErrNotExist) {
				return nil
			}
			if err != nil || d.IsDir() {
				return err
			}
			rel, err := filepath.Rel(dir, p)
			if err == nil {
				_, err = add(filepath.ToSlash(rel))
			}
			return err
		})
		if err != nil {
			return nil, err
		}
	}
	seen := map[string]bool{}
	for queue := slices.Clone(buildRoots); len(queue) > 0; queue = queue[1:] {
		if seen[queue[0]] {
			continue
		}
		seen[queue[0]] = true
		body, err := add(queue[0])
		if err != nil {
			return nil, err
		}
		for _, m := range loadPattern.FindAllStringSubmatch(body, -1) {
			pkg, name, _ := strings.Cut(strings.TrimPrefix(m[1], "//"), ":")
			if strings.HasPrefix(m[1], ":") {
				pkg = path.Dir(queue[0])
			}
			if file := path.Join(pkg, name); strings.HasPrefix(file, "bazel/") {
				queue = append(queue, file)
			}
		}
	}
	var out []string
	for _, name := range slices.Sorted(maps.Keys(hashes)) {
		out = append(out, "input "+name+" "+hashes[name])
	}
	return out, nil
}

var modelledAttrs = map[string]bool{
	"name": true, "srcs": true, "importpath": true, "embed": true, "deps": true, "embedsrcs": true, "gotags": true, "x_defs": true, "cgo": true,
	"data": true, "env": true, "args": true, "tags": true, "testonly": true, "visibility": true, "target_compatible_with": true,
	"generator_function": true, "generator_location": true, "generator_name": true,
}

// bazelView is how Bazel builds one test binary. files, embeds and builds hold, by the import path
// of a package or ownPackage, the files Bazel compiles into it, those it embeds, and why the
// analysis cannot stand for the build of it.
type bazelView struct {
	files    map[string]map[string]bool
	embeds   map[string][]string
	builds   map[string]string
	tags     []string
	settings []string
	race     bool
}

type queryAttribute struct {
	Name                string   `json:"name"`
	ExplicitlySpecified bool     `json:"explicitlySpecified"`
	StringValue         string   `json:"stringValue"`
	StringListValue     []string `json:"stringListValue"`
	StringDictValue     []struct {
		Key   string `json:"key"`
		Value string `json:"value"`
	} `json:"stringDictValue"`
	empty bool
}

func (a *queryAttribute) UnmarshalJSON(b []byte) error {
	type plain queryAttribute
	if err := json.Unmarshal(b, (*plain)(a)); err != nil {
		return err
	}
	var all map[string]any
	if err := json.Unmarshal(b, &all); err != nil {
		return err
	}
	kind, _ := all["type"].(string)
	value, isString := all["stringValue"]
	for _, name := range []string{"name", "type", "explicitlySpecified", "nodep"} {
		delete(all, name)
	}
	collection := strings.Contains(kind, "LIST") || strings.Contains(kind, "DICT")
	a.empty = isString && (value == "" || value == "auto") || collection && len(all) == 0
	return nil
}

type queryRule struct {
	Name      string           `json:"name"`
	RuleClass string           `json:"ruleClass"`
	Attribute []queryAttribute `json:"attribute"`
}

func (r *queryRule) attr(name string) *queryAttribute {
	for i := range r.Attribute {
		if r.Attribute[i].Name == name {
			return &r.Attribute[i]
		}
	}
	return &queryAttribute{}
}

func (r *queryRule) label() string {
	return strings.TrimPrefix(r.Name, "@@")
}

func (r *queryRule) srcs() []string {
	var out []string
	for _, label := range r.attr("srcs").StringListValue {
		pkg, name, _ := strings.Cut(strings.TrimPrefix(label, "@@"), ":")
		if dir, ok := strings.CutPrefix(pkg, "//"); ok {
			out = append(out, path.Join(dir, name))
		} else {
			out = append(out, path.Base(name))
		}
	}
	return out
}

func (r *queryRule) isTest() bool {
	return strings.Contains(r.RuleClass, "go_test")
}

func (r *queryRule) unmodelled() string {
	if !strings.HasPrefix(r.label(), "//") {
		return ""
	}
	for _, a := range r.Attribute {
		modelled := modelledAttrs[a.Name] && (a.Name != "gotags" || r.RuleClass != "go_library") ||
			a.Name == "race" && r.isTest() && (a.StringValue == "on" || a.StringValue == "off")
		if a.ExplicitlySpecified && !modelled && !a.empty {
			return fmt.Sprintf("Bazel builds %s with %s = %q, which testkeys does not model", r.label(), a.Name, a.StringValue+strings.Join(a.StringListValue, " "))
		}
	}
	if !slices.IsSorted(r.srcs()) {
		return "Bazel compiles the files of " + r.label() + " in another order than the go command, and their order decides which initializer runs first"
	}
	for _, d := range r.attr("x_defs").StringDictValue {
		if strings.Contains(d.Value, "{") {
			return fmt.Sprintf("Bazel stamps %s into %s from the workspace status, which testkeys does not read", d.Key, r.label())
		}
	}
	return ""
}

func (r *queryRule) xdefs() []string {
	var out []string
	for _, d := range r.attr("x_defs").StringDictValue {
		out = append(out, "x_def "+d.Key+"="+d.Value)
	}
	return out
}

// viewOf is how Bazel builds a test binary: the rule of the test, the libraries it embeds, and
// every library linked into it.
func viewOf(test *queryRule, embedded, libraries []*queryRule) *bazelView {
	v := &bazelView{files: map[string]map[string]bool{}, embeds: map[string][]string{}, builds: map[string]string{}}
	add := func(key string, r *queryRule) {
		if v.files[key] == nil {
			v.files[key] = map[string]bool{}
		}
		for _, f := range r.srcs() {
			v.files[key][f] = true
		}
		for _, label := range r.attr("embedsrcs").StringListValue {
			if pkg, name, _ := strings.Cut(strings.TrimPrefix(label, "@@"), ":"); strings.HasPrefix(pkg, "//") {
				v.embeds[key] = append(v.embeds[key], path.Join(pkg[2:], name))
			}
		}
		if reason := r.unmodelled(); reason != "" && v.builds[key] == "" {
			v.builds[key] = reason
		}
	}
	for _, r := range libraries {
		add(r.attr("importpath").StringValue, r)
		v.settings = append(v.settings, r.xdefs()...)
	}
	for _, r := range append([]*queryRule{test}, embedded...) {
		add(ownPackage, r)
	}
	v.tags = test.attr("gotags").StringListValue
	v.race = test.attr("race").StringValue == "on"
	v.settings = append(v.settings, test.xdefs()...)
	for i, arg := range test.attr("args").StringListValue {
		v.settings = append(v.settings, fmt.Sprintf("argument %d %s", i, arg))
	}
	for _, d := range test.attr("env").StringDictValue {
		v.settings = append(v.settings, "test env "+d.Key+"="+d.Value)
	}
	sort.Strings(v.settings)
	return v
}

// ownPackage is the key of the packages that hold the binary's own tests: the package under test
// with its test files, and its external test package. A Go test rule need not name their path, so
// which they are is the go command's word.
const ownPackage = "the test's own package"

func keyOf(bin *golist.Binary, p *golist.Package) string {
	if slices.Contains(bin.Tests, p) {
		return ownPackage
	}
	return p.Path
}

func (v *bazelView) mismatches(root string, bin *golist.Binary) map[string]string {
	listed := map[string][]string{}
	ignored := map[string][]string{}
	for _, p := range bin.Packages {
		if p.Std {
			continue
		}
		key := keyOf(bin, p)
		name := func(f string) string {
			if rel, err := filepath.Rel(root, f); err == nil && p.Own {
				return filepath.ToSlash(rel)
			}
			return filepath.Base(f)
		}
		for _, f := range append(slices.Clone(p.GoFiles), p.Others...) {
			listed[key] = append(listed[key], name(f))
		}
		for _, f := range p.Ignored {
			ignored[key] = append(ignored[key], name(filepath.Join(p.Dir, f)))
		}
	}
	out := map[string]string{}
	for key, files := range listed {
		bazel, ok := v.files[key]
		if !ok {
			out[key] = "Bazel builds no package " + key
			continue
		}
		var missing, extra []string
		for _, f := range files {
			if !bazel[f] {
				missing = append(missing, f)
			}
		}
		for f := range bazel {
			if !slices.Contains(files, f) && !slices.Contains(ignored[key], f) {
				extra = append(extra, f)
			}
		}
		sort.Strings(missing)
		sort.Strings(extra)
		generated := slices.IndexFunc(v.embeds[key], func(f string) bool {
			info, err := os.Stat(filepath.Join(root, filepath.FromSlash(f)))
			return err != nil || !info.Mode().IsRegular()
		})
		switch {
		case len(missing) > 0 && len(extra) > 0:
			out[key] = fmt.Sprintf("Bazel does not compile %s of %s, and compiles %s into it, which the go command does not list", strings.Join(missing, ", "), key, strings.Join(extra, ", "))
		case len(missing) > 0:
			out[key] = fmt.Sprintf("Bazel does not compile %s of %s", strings.Join(missing, ", "), key)
		case len(extra) > 0:
			out[key] = fmt.Sprintf("Bazel compiles %s into %s, which the go command does not list", strings.Join(extra, ", "), key)
		case generated >= 0:
			out[key] = fmt.Sprintf("Bazel embeds %s into %s, which is no file of the checkout", v.embeds[key][generated], key)
		case v.builds[key] != "":
			out[key] = v.builds[key]
		}
	}
	return out
}

func (v *bazelView) mark(bin *golist.Binary, differ map[string]string) {
	for _, p := range bin.Packages {
		if reason := differ[keyOf(bin, p)]; reason != "" && p.Unknown == "" {
			p.Unknown = reason
		}
	}
}
