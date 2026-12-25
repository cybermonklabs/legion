package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"github.com/sjawhar/legion/tools/testkeys/internal/golist"
)

var unmodelledAttrs = map[string]string{
	"race": "auto", "msan": "auto", "pure": "auto", "static": "auto", "linkmode": "auto",
	"gc_goopts": "", "gc_linkopts": "", "cgo": "false", "cdeps": "", "copts": "", "cppopts": "", "cxxopts": "", "clinkopts": "",
}

type bazelView struct {
	files    map[string]map[string]bool
	builds   map[string]string
	testPath string
	tags     []string
	xdefs    []string
}

type queryAttribute struct {
	Name                string   `json:"name"`
	ExplicitlySpecified bool     `json:"explicitlySpecified"`
	StringValue         string   `json:"stringValue"`
	BooleanValue        bool     `json:"booleanValue"`
	StringListValue     []string `json:"stringListValue"`
	StringDictValue     []struct {
		Key   string `json:"key"`
		Value string `json:"value"`
	} `json:"stringDictValue"`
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

func (r *queryRule) srcs() []string {
	var out []string
	for _, label := range r.attr("srcs").StringListValue {
		_, name, _ := strings.Cut(label, ":")
		out = append(out, path.Base(name))
	}
	return out
}

func (r *queryRule) unmodelled() string {
	for _, a := range r.Attribute {
		def, ok := unmodelledAttrs[a.Name]
		if !ok || !a.ExplicitlySpecified {
			continue
		}
		value := a.StringValue
		switch {
		case len(a.StringListValue) > 0:
			value = strings.Join(a.StringListValue, " ")
		case a.Name == "cgo":
			value = fmt.Sprint(a.BooleanValue)
		}
		if value != def {
			return fmt.Sprintf("Bazel builds %s with %s = %q, which testkeys does not model", strings.TrimPrefix(r.Name, "@@"), a.Name, value)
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

func readBazelQuery(file, label string) (*bazelView, error) {
	f, err := os.Open(file)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	byName := map[string]*queryRule{}
	var tests []*queryRule
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 64<<20)
	for sc.Scan() {
		var target struct {
			Rule *queryRule `json:"rule"`
		}
		if err := json.Unmarshal(sc.Bytes(), &target); err != nil {
			return nil, fmt.Errorf("%s: %w", file, err)
		}
		if r := target.Rule; r != nil && strings.HasPrefix(r.RuleClass, "go_") {
			byName[strings.TrimPrefix(r.Name, "@@")] = r
			if strings.Contains(r.RuleClass, "go_test") {
				tests = append(tests, r)
			}
		}
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	v := &bazelView{files: map[string]map[string]bool{}, builds: map[string]string{}}
	add := func(key string, r *queryRule, files []string) {
		if v.files[key] == nil {
			v.files[key] = map[string]bool{}
		}
		for _, f := range files {
			v.files[key][f] = true
		}
		if reason := r.unmodelled(); reason != "" && v.builds[key] == "" {
			v.builds[key] = reason
		}
	}
	for _, r := range byName {
		if r.RuleClass == "go_library" {
			add(r.attr("importpath").StringValue, r, r.srcs())
			v.xdefs = append(v.xdefs, r.xdefs()...)
		}
	}
	pkg, _, _ := strings.Cut(label, ":")
	for _, t := range tests {
		if !strings.HasPrefix(strings.TrimPrefix(t.Name, "@@"), pkg+":") {
			continue
		}
		if v.testPath != "" {
			return nil, fmt.Errorf("%s holds more than one Go test binary in %s", file, label)
		}
		files := t.srcs()
		testPath := t.attr("importpath").StringValue
		for _, e := range t.attr("embed").StringListValue {
			if lib := byName[strings.TrimPrefix(e, "@@")]; lib != nil {
				files = append(files, lib.srcs()...)
				testPath = lib.attr("importpath").StringValue
			}
		}
		v.testPath = testPath
		add(v.key(testPath, true), t, files)
		v.tags = t.attr("gotags").StringListValue
		v.xdefs = append(v.xdefs, t.xdefs()...)
	}
	if v.testPath == "" {
		return nil, fmt.Errorf("%s holds no Go test binary of %s", file, label)
	}
	sort.Strings(v.xdefs)
	return v, nil
}

func (v *bazelView) key(path string, test bool) string {
	if test && (path == v.testPath || path == v.testPath+"_test") {
		return v.testPath + " [test]"
	}
	return path
}

func (v *bazelView) keyOf(p *golist.Package) string {
	return v.key(p.Path, p.ID != p.Path && p.Path == v.testPath || p.Path == v.testPath+"_test")
}

func (v *bazelView) mismatches(bin *golist.Binary) map[string]string {
	listed := map[string][]string{}
	ignored := map[string][]string{}
	for _, p := range bin.Packages {
		if p.Std {
			continue
		}
		key := v.keyOf(p)
		for _, f := range append(slices.Clone(p.GoFiles), p.Others...) {
			listed[key] = append(listed[key], filepath.Base(f))
		}
		ignored[key] = append(ignored[key], p.Ignored...)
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
		switch {
		case len(missing) > 0:
			out[key] = fmt.Sprintf("Bazel does not compile %s of %s", strings.Join(missing, ", "), key)
		case len(extra) > 0:
			out[key] = fmt.Sprintf("Bazel compiles %s into %s, which the go command does not list", strings.Join(extra, ", "), key)
		case v.builds[key] != "":
			out[key] = v.builds[key]
		}
	}
	return out
}

func (v *bazelView) mark(bin *golist.Binary, differ map[string]string) {
	for _, p := range bin.Packages {
		if reason := differ[v.keyOf(p)]; reason != "" && p.Unknown == "" {
			p.Unknown = reason
		}
	}
}
