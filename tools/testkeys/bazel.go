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

type bazelView struct {
	files    map[string]map[string]bool
	testPath string
	tags     []string
	xdefs    []string
}

type queryAttribute struct {
	Name            string   `json:"name"`
	StringValue     string   `json:"stringValue"`
	StringListValue []string `json:"stringListValue"`
	StringDictValue []struct {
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
	v := &bazelView{files: map[string]map[string]bool{}}
	add := func(importpath string, files []string) {
		if v.files[importpath] == nil {
			v.files[importpath] = map[string]bool{}
		}
		for _, f := range files {
			v.files[importpath][f] = true
		}
	}
	for _, r := range byName {
		if r.RuleClass == "go_library" {
			add(r.attr("importpath").StringValue, r.srcs())
		}
	}
	pkg, _, _ := strings.Cut(label, ":")
	for _, t := range tests {
		if !strings.HasPrefix(strings.TrimPrefix(t.Name, "@@"), pkg+":") {
			continue
		}
		files := t.srcs()
		testPath := t.attr("importpath").StringValue
		for _, e := range t.attr("embed").StringListValue {
			if lib := byName[strings.TrimPrefix(e, "@@")]; lib != nil {
				files = append(files, lib.srcs()...)
				testPath = lib.attr("importpath").StringValue
			}
		}
		if v.testPath != "" {
			return nil, fmt.Errorf("%s holds more than one Go test binary in %s", file, label)
		}
		v.testPath = testPath
		add(testPath+" [test]", files)
		v.tags = t.attr("gotags").StringListValue
		for _, d := range t.attr("x_defs").StringDictValue {
			v.xdefs = append(v.xdefs, "x_def "+d.Key+"="+d.Value)
		}
		sort.Strings(v.xdefs)
	}
	if v.testPath == "" {
		return nil, fmt.Errorf("%s holds no Go test binary of %s", file, label)
	}
	return v, nil
}

func (v *bazelView) mismatches(bin *golist.Binary) map[string]string {
	listed := map[string][]string{}
	ignored := map[string][]string{}
	for _, p := range bin.Packages {
		if p.Std {
			continue
		}
		key := p.Path
		if p.Path == v.testPath+"_test" || p.Path == v.testPath && p.ID != p.Path {
			key = v.testPath + " [test]"
		}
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
		}
	}
	return out
}

func (v *bazelView) mark(bin *golist.Binary, differ map[string]string) {
	for _, p := range bin.Packages {
		key := p.Path
		if p.Path == v.testPath+"_test" || p.Path == v.testPath && p.ID != p.Path {
			key = v.testPath + " [test]"
		}
		if reason := differ[key]; reason != "" && p.Unknown == "" {
			p.Unknown = reason
		}
	}
}
