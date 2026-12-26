package main

import (
	"cmp"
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
	"strconv"
	"strings"

	"github.com/sjawhar/legion/tools/testkeys/internal/golist"
	"github.com/sjawhar/legion/tools/testkeys/internal/store"
)

// The case checker judges every public Go test after its binary (bazel/go/wrapper.sh).
var buildFiles = []string{"MODULE.bazel.lock", ".bazelrc", ".bazelversion", "bazel/casecap/check.go"}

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
	shards   int
}

type queryAttribute struct {
	Name                string   `json:"name"`
	ExplicitlySpecified bool     `json:"explicitlySpecified"`
	StringValue         string   `json:"stringValue"`
	IntValue            int      `json:"intValue"`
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
	unread    string
}

func (r *queryRule) attr(name string) *queryAttribute {
	for i := range r.Attribute {
		if r.Attribute[i].Name == name {
			return &r.Attribute[i]
		}
	}
	return &queryAttribute{}
}

func (a *queryAttribute) labels() []string {
	if a.StringValue == "" {
		return a.StringListValue
	}
	return []string{a.StringValue}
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
	if r.unread != "" || !strings.HasPrefix(r.label(), "//") {
		return r.unread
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

// wrapperEnv is what every public Go test sets for bazel/go/wrapper.sh where it has nothing of its own
// to say, and usualRun what its rule says of the run. Both are left out of the settings, so what a test
// adds to them, or sets otherwise, is what moves its keys.
var wrapperEnv = regexp.MustCompile(`^(GO_TEST_RUN_FROM_BAZEL=1|LEGION_CASE_CAPS=default|LEGION_CASE_CAP_TARGET=.*|LEGION_CASE_CAP_CHECK=\$\(rlocationpath //bazel/casecap:check\)|LEGION_GO_TARGET_ARG_COUNT=\d+)$`)

var usualRun = map[string]bool{"size small": true, "srcs //bazel/go:wrapper.sh": true, "tags go-case-cap": true}

// notOfTheRun are the attributes of a public test that say nothing of how it runs, or that are read
// elsewhere. What a test reads through data is in no key, as README.md says.
var notOfTheRun = map[string]bool{
	"name": true, "args": true, "env": true, "data": true, "deps": true, "service": true, "test": true, "visibility": true, "testonly": true,
	"target_compatible_with": true, "generator_function": true, "generator_location": true, "generator_name": true,
}

var ownCaps = regexp.MustCompile(`^test env LEGION_CASE_CAPS=\$\(rlocationpath //([^ :)]*):([^ )]+)\)$`)

// caps are the case caps that a public test names in place of the default, by the content of their
// file: the case checker judges the test by them.
func (v *bazelView) caps(root string) ([]string, error) {
	var out []string
	for _, line := range v.settings {
		if m := ownCaps.FindStringSubmatch(line); m != nil {
			name := path.Join(m[1], m[2])
			b, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(name)))
			if err != nil {
				return nil, fmt.Errorf("the case caps of the test: %w", err)
			}
			out = append(out, "case caps "+name+" "+store.Key(string(b)))
		}
	}
	return out, nil
}

func (r *queryRule) ranAs() []string {
	var out []string
	for _, a := range r.Attribute {
		if !a.ExplicitlySpecified || a.empty || notOfTheRun[a.Name] {
			continue
		}
		values := slices.Clone(a.StringListValue)
		for _, d := range a.StringDictValue {
			values = append(values, d.Key+"="+d.Value)
		}
		if len(values) == 0 {
			values = []string{cmp.Or(a.StringValue, strconv.Itoa(a.IntValue))}
		}
		for _, value := range values {
			if line := a.Name + " " + value; !usualRun[line] {
				out = append(out, "public test "+line)
			}
		}
	}
	return out
}

// viewOf is how Bazel builds and runs a test binary: the rule of the test, the libraries it embeds,
// every library linked into it, and how its public test runs it.
func viewOf(test *queryRule, embedded, libraries []*queryRule, run *launch) *bazelView {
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
	for i, arg := range run.args {
		v.settings = append(v.settings, fmt.Sprintf("argument %d %s", i, arg))
	}
	for i, arg := range run.runner {
		v.settings = append(v.settings, fmt.Sprintf("runner argument %d %s", i, arg))
	}
	for _, r := range run.envs {
		for _, d := range r.attr("env").StringDictValue {
			if pair := d.Key + "=" + d.Value; !wrapperEnv.MatchString(pair) {
				v.settings = append(v.settings, "test env "+pair)
			}
		}
	}
	for _, r := range run.public {
		v.settings = append(v.settings, r.ranAs()...)
	}
	v.shards = run.shards
	sort.Strings(v.settings)
	v.settings = slices.Compact(v.settings)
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
	// The go command lists a test file that this build leaves out with the package under test, also
	// where all the binary's tests are in the external test package, so our own files go by path.
	ignored := map[string]bool{}
	file := func(key, name string) string {
		if strings.Contains(name, "/") {
			return name
		}
		return key + " " + name
	}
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
			ignored[file(key, name(filepath.Join(p.Dir, f)))] = true
		}
	}
	out := map[string]string{}
	for key, files := range listed {
		bazel, ok := v.files[key]
		if !ok {
			out[key] = "Bazel builds no package " + key
			continue
		}
		if v.builds[key] != "" {
			out[key] = v.builds[key]
			continue
		}
		var missing, extra []string
		for _, f := range files {
			if !bazel[f] {
				missing = append(missing, f)
			}
		}
		for f := range bazel {
			if !slices.Contains(files, f) && !ignored[file(key, f)] {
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
		case len(missing) > 0:
			out[key] = fmt.Sprintf("Bazel does not compile %s of %s", strings.Join(missing, ", "), key)
		case len(extra) > 0:
			out[key] = fmt.Sprintf("Bazel compiles %s into %s, which the go command does not list", strings.Join(extra, ", "), key)
		case generated >= 0:
			out[key] = fmt.Sprintf("Bazel embeds %s into %s, which is no file of the checkout", v.embeds[key][generated], key)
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
