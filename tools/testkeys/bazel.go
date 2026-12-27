package main

import (
	"cmp"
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

// The case checker judges every public Go test after its binary (bazel/go/wrapper.sh). It is one package,
// so its BUILD.bazel says of what, and a file that joins it is hashed with no edit here.
var buildFiles = []string{"MODULE.bazel.lock", ".bazelrc", ".bazelversion", caseChecker + "/BUILD.bazel"}

const caseChecker = "bazel/casecap"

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
	sources, err := filepath.Glob(filepath.Join(dir, filepath.FromSlash(caseChecker), "*.go"))
	if err != nil {
		return nil, err
	}
	for _, file := range sources {
		if name := filepath.Base(file); !strings.HasSuffix(name, "_test.go") {
			if _, err := add(caseChecker + "/" + name); err != nil {
				return nil, err
			}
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

// What testkeys does with each attribute that Bazel writes of a rule, from the public test down to its
// binary and to the libraries in that: it reads a compiled one and compares it with the go command, puts
// a joined one into every key with its value, and leaves out an inert one for the reason beside it. An
// attribute in none of these leaves the binary no key and is named, and so is a compiled one with a value
// that is not among those of values. One that a rule does not set is not written: it has the default of
// the rule's class, and the files that decide the classes are in every key (buildInputs).
var (
	compiled = map[string]map[string]bool{
		"go_library":     {"srcs": true, "embed": true, "deps": true, "embedsrcs": true, "importpath": true, "gc_goopts": true},
		"go_test":        {"srcs": true, "embed": true, "deps": true, "embedsrcs": true, "gotags": true, "race": true, "gc_goopts": true},
		"go_test_binary": {"srcs": true, "embed": true, "deps": true, "embedsrcs": true, "gotags": true, "race": true, "gc_goopts": true},
	}
	values = map[string][]string{"race": {`"auto"`, `"off"`, `"on"`}, "gc_goopts": {""}}
	joined = map[string]bool{
		"args": true, "env": true, "env_inherit": true, "flaky": true, "local": true, "service": true, "services": true, "shard_count": true,
		"size": true, "srcs": true, "tags": true, "test": true, "timeout": true, "x_defs": true,
	}
	inert = map[string]string{
		"data":                   "which files a run can read, and no key shows what a test reads when it runs (README.md); made follows what a rule makes among them",
		"generator_function":     "the macro that wrote the rule, whose values the other attributes hold",
		"generator_location":     "the line of the BUILD file that calls that macro",
		"generator_name":         "the name that the BUILD file gives that macro",
		"name":                   "a part of the label, which each line of the rule starts with",
		"target_compatible_with": "the platforms Bazel may build the rule for, and it built the rule for this one",
		"testonly":               "which rules may depend on this one",
		"visibility":             "which packages may depend on this one",
	}
)

// bazelView is how Bazel builds one test binary. files, embeds and builds hold, by the import path
// of a package or ownPackage, the files Bazel compiles into it, those it can embed, and why the
// analysis cannot stand for the build of it. embedded are the import paths of the libraries that the
// test's own package is built from. named are files of the checkout whose content no analysis reads: those
// that the rules from the public test to its binary run or name, those that Bazel builds a named program
// from and, once mismatches has run, those that Bazel can embed and the go command does not list. modules
// says that such a program links a library of another module.
type bazelView struct {
	files    map[string]map[string]bool
	embeds   map[string]map[string]bool
	builds   map[string]string
	embedded []string
	named    []string
	modules  bool
	tags     []string
	settings []string
	race     bool
	shards   int
}

type queryAttribute struct {
	Name                string   `json:"name"`
	Type                string   `json:"type"`
	ExplicitlySpecified bool     `json:"explicitlySpecified"`
	StringValue         string   `json:"stringValue"`
	IntValue            *int     `json:"intValue"`
	StringListValue     []string `json:"stringListValue"`
	StringDictValue     []pair   `json:"stringDictValue"`
	LabelDictValue      []pair   `json:"labelKeyedStringDictValue"`
}

type pair struct {
	Key   string `json:"key"`
	Value string `json:"value"`
}

// readable are the types of attribute whose value Bazel writes into a field above. It writes one of
// another type into a field of its own, so that value would be in no line.
var readable = map[string]bool{
	"STRING": true, "LABEL": true, "OUTPUT": true, "BOOLEAN": true, "INTEGER": true, "STRING_LIST": true, "LABEL_LIST": true, "OUTPUT_LIST": true,
	"STRING_DICT": true, "LABEL_KEYED_STRING_DICT": true,
}

// value is the attribute's value on one line, and empty where Bazel writes none, as for an empty list.
func (a *queryAttribute) value() string {
	var pairs []string
	for _, d := range slices.Concat(a.StringDictValue, a.LabelDictValue) {
		pairs = append(pairs, d.Key+"="+d.Value)
	}
	switch {
	case len(pairs) > 0:
		return fmt.Sprintf("%q", pairs)
	case len(a.StringListValue) > 0:
		return fmt.Sprintf("%q", a.StringListValue)
	case a.StringValue != "":
		return strconv.Quote(a.StringValue)
	case a.IntValue != nil:
		return strconv.Itoa(*a.IntValue)
	}
	return ""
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

// keyed gives a line for each joined attribute of the rule, and names the first one that testkeys does
// not know. The rules of a module dependency need neither, since its version and MODULE.bazel decide them.
func (r *queryRule) keyed() (lines []string, unknown string) {
	if !strings.HasPrefix(r.label(), "//") {
		return nil, ""
	}
	for i := range r.Attribute {
		a := &r.Attribute[i]
		known, limited := values[a.Name]
		read := compiled[r.RuleClass][a.Name] && (!limited || slices.Contains(known, a.value()))
		switch {
		case !a.ExplicitlySpecified || read || inert[a.Name] != "":
		case joined[a.Name] && readable[a.Type]:
			lines = append(lines, strings.TrimSpace("rule "+r.label()+" "+a.Name+" "+a.value()))
		case unknown == "":
			unknown = fmt.Sprintf("Bazel builds %s with %s = %s, which testkeys does not model", r.label(), a.Name, cmp.Or(a.value(), `""`))
		}
	}
	return lines, unknown
}

// unordered says why the binary does not run what the go command builds from the same files: Bazel
// compiles them in another order, or stamps a value into them.
func (r *queryRule) unordered() string {
	if !strings.HasPrefix(r.label(), "//") {
		return ""
	}
	if !slices.IsSorted(r.srcs()) {
		return "Bazel compiles the files of " + r.label() + " in another order than the go command, and their order decides which initializer runs first"
	}
	if key := r.stamped(); key != "" {
		return fmt.Sprintf("Bazel stamps %s into %s from the workspace status, which testkeys does not read", key, r.label())
	}
	return ""
}

// stamped is the first link-time value of the rule that holds a value of the workspace status.
func (r *queryRule) stamped() string {
	for _, d := range r.attr("x_defs").StringDictValue {
		if strings.Contains(d.Value, "{") {
			return d.Key
		}
	}
	return ""
}

// whole gives a line for each attribute that the rule sets and that is not inert, and names the first one
// whose value testkeys cannot read: the rule makes a program that the test runs, or a part of one, and no
// analysis reads what an attribute changes in it.
func (r *queryRule) whole() (lines []string, unknown string) {
	lines = []string{"built " + r.label() + " is a " + r.RuleClass}
	for i := range r.Attribute {
		switch a := &r.Attribute[i]; {
		case !a.ExplicitlySpecified || inert[a.Name] != "":
		case readable[a.Type]:
			lines = append(lines, strings.TrimSpace("built "+r.label()+" "+a.Name+" "+a.value()))
		case unknown == "":
			unknown = fmt.Sprintf("the test runs what %s makes, and testkeys does not read its %s, a %s", r.label(), a.Name, a.Type)
		}
	}
	return lines, unknown
}

// contents are the lines that put the named files into every key, such as the script that sets up a
// test's tools, its own case caps and the sources of a program that it runs, each by what it holds.
func (v *bazelView) contents(root string) ([]string, error) {
	named := slices.Clone(v.named)
	if v.modules {
		files, err := golist.ModuleFiles(root)
		if err != nil {
			return nil, fmt.Errorf("the versions of the modules in a program that the test runs: %w", err)
		}
		named = append(named, files...)
	}
	var out []string
	for _, name := range slices.Compact(slices.Sorted(slices.Values(named))) {
		b, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(name)))
		if err != nil {
			return nil, fmt.Errorf("a file that the rules of the test take: %w", err)
		}
		out = append(out, "file "+name+" "+store.Key(string(b)))
	}
	return out, nil
}

// viewOf is how Bazel builds and runs a test binary: the rule of the test, the libraries it embeds,
// every library linked into it, and the rules that run it, from the public test on.
func viewOf(test *queryRule, embedded, libraries, runners []*queryRule) *bazelView {
	v := &bazelView{files: map[string]map[string]bool{}, embeds: map[string]map[string]bool{}, builds: map[string]string{}}
	add := func(key string, r *queryRule) {
		lines, unknown := r.keyed()
		v.settings = append(v.settings, lines...)
		v.builds[key] = cmp.Or(v.builds[key], r.unread, unknown)
	}
	build := func(key string, r *queryRule) {
		if v.files[key] == nil {
			v.files[key], v.embeds[key] = map[string]bool{}, map[string]bool{}
		}
		for _, f := range r.srcs() {
			v.files[key][f] = true
		}
		for _, label := range r.attr("embedsrcs").StringListValue {
			if pkg, name, _ := strings.Cut(strings.TrimPrefix(label, "@@"), ":"); strings.HasPrefix(pkg, "//") {
				v.embeds[key][path.Join(pkg[2:], name)] = true
			}
		}
		add(key, r)
		v.builds[key] = cmp.Or(v.builds[key], r.unordered())
	}
	for _, r := range libraries {
		build(r.attr("importpath").StringValue, r)
	}
	build(ownPackage, test)
	for _, r := range embedded {
		build(ownPackage, r)
		v.embedded = append(v.embedded, r.attr("importpath").StringValue)
	}
	for _, r := range runners {
		add(ownPackage, r)
		v.settings = append(v.settings, "rule "+r.label()+" is a "+r.RuleClass)
	}
	v.tags = test.attr("gotags").StringListValue
	v.race = test.attr("race").StringValue == "on"
	maps.DeleteFunc(v.builds, func(_, reason string) bool { return reason == "" })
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

// mismatches says, for each package that Bazel builds from other files than the go command lists or in a
// way that the analysis does not read, what differs.
func (v *bazelView) mismatches(root string, bin *golist.Binary) map[string]string {
	listed, embeds := map[string]map[string]bool{}, map[string]map[string]bool{}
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
		if listed[key] == nil {
			listed[key], embeds[key] = map[string]bool{}, map[string]bool{}
		}
		name := func(f string) string {
			if rel, err := filepath.Rel(root, f); err == nil && p.Own {
				return filepath.ToSlash(rel)
			}
			return filepath.Base(f)
		}
		for _, f := range append(slices.Clone(p.GoFiles), p.Others...) {
			listed[key][name(f)] = true
		}
		for _, f := range p.Ignored {
			ignored[file(key, name(filepath.Join(p.Dir, f)))] = true
		}
		if p.Own {
			for _, f := range p.Embeds {
				embeds[key][name(filepath.Join(p.Dir, filepath.FromSlash(f)))] = true
			}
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
		extra := slices.DeleteFunc(without(bazel, files), func(f string) bool { return ignored[file(key, f)] })
		missing, unembedded, unlisted := without(files, bazel), without(embeds[key], v.embeds[key]), without(v.embeds[key], embeds[key])
		absent := slices.IndexFunc(unlisted, func(f string) bool {
			info, err := os.Stat(filepath.Join(root, filepath.FromSlash(f)))
			return err != nil || !info.Mode().IsRegular()
		})
		// A rule can offer more files than the build embeds, such as those of a source that the race detector
		// leaves out, so what the go command does not list is no mismatch where the checkout holds it.
		if absent < 0 {
			v.named = append(v.named, unlisted...)
		}
		renamed := slices.IndexFunc(v.embedded, func(as string) bool {
			return key == ownPackage && !slices.ContainsFunc(bin.Tests, func(p *golist.Package) bool { return p.Path == as || p.Path == as+"_test" })
		})
		switch {
		case len(missing) > 0:
			out[key] = fmt.Sprintf("Bazel does not compile %s of %s", strings.Join(missing, ", "), key)
		case len(extra) > 0:
			out[key] = fmt.Sprintf("Bazel compiles %s into %s, which the go command does not list", strings.Join(extra, ", "), key)
		case len(unembedded) > 0:
			out[key] = fmt.Sprintf("Bazel does not embed %s into %s, and the go command does", strings.Join(unembedded, ", "), key)
		case absent >= 0:
			out[key] = fmt.Sprintf("Bazel embeds %s into %s, which is no file of the checkout", unlisted[absent], key)
		case renamed >= 0:
			out[key] = fmt.Sprintf("Bazel compiles %s as %q, and the go command as %s", key, v.embedded[renamed], bin.Tests[0].Path)
		}
	}
	return out
}

// without are the files that one of these holds and other does not.
func without(one, other map[string]bool) []string {
	return slices.DeleteFunc(slices.Sorted(maps.Keys(one)), func(f string) bool { return other[f] })
}

func (v *bazelView) mark(bin *golist.Binary, differ map[string]string) {
	for _, p := range bin.Packages {
		if reason := differ[keyOf(bin, p)]; reason != "" && p.Unknown == "" {
			p.Unknown = reason
		}
	}
}
