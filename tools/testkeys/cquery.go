package main

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// configured names a target in the configuration Bazel builds it in. A graph holds a rule once for
// each, and its selects can choose otherwise in each. A file of the source tree has none, so its
// Config is 0; a file that a rule makes has that rule's.
type configured struct {
	Label  string `json:"label"`
	Config int    `json:"configurationId"`
}

type configuredRule struct {
	queryRule
	Inputs   []configured `json:"configuredRuleInput"`
	config   int
	checksum string
}

// graph is what cquery says of a target and all that it depends on. options holds the build options
// of each configuration by name, without those that Bazel drops below a test.
type graph struct {
	file    string
	rules   map[configured]*configuredRule
	options map[int]map[string]string
}

// follow gives the rule that a label of r's attributes names, in the configuration r takes it in, and
// nil for a file of the source tree. Where the graph leaves that open it picks nothing and why says so.
func (g *graph) follow(r *configuredRule, label string) (rule *configuredRule, why string) {
	taken := map[configured]bool{}
	for _, in := range r.Inputs {
		if in.Label == label {
			taken[in] = true
		}
	}
	if len(taken) != 1 {
		return nil, fmt.Sprintf("cquery shows %s take %s in %d configurations, so nothing says which one is built", r.label(), label, len(taken))
	}
	for in := range taken {
		if rule = g.rules[in]; rule == nil && in.Config != 0 {
			why = fmt.Sprintf("%s takes %s, which is no file of the source tree and no rule that cquery shows", r.label(), label)
		}
	}
	return rule, why
}

// files are the files of the source tree that an attribute of r names, through the filegroups and
// aliases between them. why names the first label that leads to anything else.
func (g *graph) files(r *configuredRule, attr string) (files []string, why string) {
	for _, label := range r.attr(attr).labels() {
		in, open := g.follow(r, label)
		var held []string
		switch {
		case open != "":
		case in == nil:
			held = []string{label}
		case in.RuleClass == "alias":
			held, open = g.files(in, "actual")
		case in.RuleClass == "filegroup" && in.attr("output_group").StringValue == "":
			if held, open = g.files(in, "srcs"); len(held) == 0 {
				open = cmp.Or(open, fmt.Sprintf("%s takes the files of %s, which holds none", r.label(), label))
			}
		default:
			open = fmt.Sprintf("%s takes the files of %s, a %s, and cquery does not show which it makes", r.label(), label, in.RuleClass)
		}
		files, why = append(files, held...), cmp.Or(why, open)
	}
	return files, why
}

// library is the go_library that a label of r's attributes names, through the aliases between them.
func (g *graph) library(r *configuredRule, label string) (*configuredRule, string) {
	in, why := g.follow(r, label)
	for in != nil && in.RuleClass == "alias" {
		in, why = g.follow(in, in.attr("actual").StringValue)
	}
	if why == "" && (in == nil || in.RuleClass != "go_library") {
		why = fmt.Sprintf("%s links %s, which is no go_library, and testkeys does not read what it brings", r.label(), label)
	}
	return in, why
}

// closure is every library that the attributes named attrs lead to from the test, once each.
func (g *graph) closure(test *configuredRule, attrs ...string) []*configuredRule {
	var out []*configuredRule
	seen := map[*configuredRule]bool{}
	for queue := []*configuredRule{test}; len(queue) > 0; queue = queue[1:] {
		for _, attr := range attrs {
			for _, label := range queue[0].attr(attr).labels() {
				if lib, why := g.library(queue[0], label); why == "" && !seen[lib] {
					seen[lib] = true
					out, queue = append(out, lib), append(queue, lib)
				}
			}
		}
	}
	return out
}

const goConfig = "@@rules_go+//go/config:"

// The options that change below a test and not what Bazel compiles: rules_go keeps in these the value
// that a setting had before the test's rule changed it, and Bazel cuts the program that runs a test.
var bookkeeping = regexp.MustCompile(`^(@@rules_go\+//go/private/rules:original_\w+|run_under)$`)

// unexplained names an option of a configuration that the test's rule is built in, or a library of it,
// where neither the public test's configuration nor the race and gotags attributes of the rule explain
// it, or where it is a Starlark flag that testkeys does not know. A transition of another rule can set
// either, and no event of the command shows it.
func (g *graph) unexplained(root, test *configuredRule, config int) string {
	want, have := maps.Clone(g.options[root.config]), g.options[config]
	if len(want) == 0 || len(have) == 0 {
		return "options that cquery does not show"
	}
	set := map[string]string{}
	if test.attr("race").StringValue == "on" {
		set[goConfig+"race"] = "true"
	}
	if tags := test.attr("gotags").StringListValue; len(tags) > 0 {
		set[goConfig+"tags"] = `["` + strings.Join(slices.Compact(slices.Sorted(slices.Values(tags))), `", "`) + `"]`
	}
	maps.Copy(want, set)
	all := maps.Clone(want)
	maps.Copy(all, have)
	for _, name := range slices.Sorted(maps.Keys(all)) {
		flag := "--" + name + "=" + have[name]
		_, modelled := set[name]
		switch {
		case bookkeeping.MatchString(name):
		case want[name] != have[name]:
			return fmt.Sprintf("%s = %q, and the command and the test's rule give %q", name, have[name], want[name])
		case strings.Contains(name, "//") && !modelled && !harmlessFlags.MatchString(flag) && !linkFlags.MatchString(flag):
			return fmt.Sprintf("%s = %q, and testkeys does not know what it makes Bazel compile", name, have[name])
		}
	}
	return ""
}

// runners are the rules that can stand between a public Go test and its binary, each with the attribute
// that names the rule it runs, or none where it runs a script with its arguments.
var runners = map[string]string{"sh_binary": "", "sh_test": "", "service_test": "test", "service_test_binary": "test", "timed_service_test": "service"}

// launch is how a public test runs its Go test binary: the binary's rule, the rules from the public test
// down to the one that runs the binary, and how many public tests share the binary's tests out.
type launch struct {
	test    *configuredRule
	runners []*configuredRule
	shards  int
}

var expansion = regexp.MustCompile(`\$\((?:rootpath|rlocationpath|location|execpath)s? ([^@ )][^ )]*)\)`)

func absolute(pkg, label string) string {
	switch {
	case !strings.HasPrefix(label, "//"):
		return pkg + ":" + strings.TrimPrefix(label, ":")
	case !strings.Contains(label, ":"):
		return label + ":" + path.Base(label)
	}
	return label
}

// launched reads how the target root runs its binary. The macros of this repository wrap a Go test
// rule in a public test that names it in its arguments, and what follows the name is the binary's
// (bazel/go/wrapper.sh). A test with services runs a chain of rules, each with attributes of its own: a
// timed_service_test names the service rule, which starts the servers and names the rule that sets up
// the tools (bazel/go/test_pipeline.bzl). A part of another test shares that test's binary, so only
// these rules say what the part passes.
func (g *graph) launched(root *configuredRule) (*launch, error) {
	out := &launch{shards: 1}
	for r := root; ; {
		next, known := runners[r.RuleClass]
		if !known {
			return nil, fmt.Errorf("%s is a %s, and testkeys does not know how that runs a Go test binary", r.label(), r.RuleClass)
		}
		out.runners = append(out.runners, r)
		if next == "" {
			break
		}
		label := r.attr(next).StringValue
		rule, why := g.follow(r, label)
		if rule == nil {
			return nil, fmt.Errorf("the attribute %s = %q of %s leads to no rule that runs the test: %s", next, label, r.label(), cmp.Or(why, "it is a file"))
		}
		r = rule
	}
	args := root.attr("args").StringListValue
	pkg, _, _ := strings.Cut(root.Name, ":")
	for i, arg := range args {
		if arg == "--shard" && out.test == nil && i+2 < len(args) {
			n, err := strconv.Atoi(args[i+2])
			if err != nil {
				return nil, fmt.Errorf("the arguments of %s name %s shards", root.label(), args[i+2])
			}
			out.shards = n
		}
		m := expansion.FindStringSubmatch(arg)
		if m == nil || m[0] != arg {
			continue
		}
		rule, why := g.follow(root, absolute(pkg, m[1]))
		switch {
		case why != "":
			return nil, errors.New(why)
		case rule == nil || !rule.isTest():
		case out.test != nil:
			return nil, fmt.Errorf("the arguments of %s name more than one Go test binary, %s and %s", root.label(), out.test.label(), rule.label())
		default:
			out.test = rule
		}
	}
	if out.test == nil {
		return nil, fmt.Errorf("the arguments of %s name no Go test binary", root.label())
	}
	return out, nil
}

// named are the files of the checkout that a runner runs or that its arguments and environment name, and
// the rules that these name: programs and tools that the test runs, and one that checks its output.
func (g *graph) named(r *configuredRule) (files []string, rules []*configuredRule, why string) {
	labels, why := g.files(r, "srcs")
	texts := slices.Clone(r.attr("args").StringListValue)
	for _, d := range r.attr("env").StringDictValue {
		texts = append(texts, d.Value)
	}
	pkg, _, _ := strings.Cut(r.Name, ":")
	for _, m := range expansion.FindAllStringSubmatch(strings.Join(texts, "\n"), -1) {
		label, taken := absolute(pkg, m[1]), false
		for _, in := range r.Inputs {
			switch {
			case in.Label != label:
				continue
			case in.Config == 0:
				labels = append(labels, label)
			case g.rules[in] != nil:
				rules = append(rules, g.rules[in])
			default:
				why = cmp.Or(why, fmt.Sprintf("%s names %s, which a rule makes and cquery does not say which", r.label(), label))
			}
			taken = true
		}
		if !taken {
			why = cmp.Or(why, fmt.Sprintf("%s names %s, which cquery does not show it take", r.label(), label))
		}
	}
	for _, label := range labels {
		if name, ours := sourceFile(label); ours {
			files = append(files, name)
		}
	}
	return files, rules, why
}

// made are the rules that make the files an attribute leads to: a program among a test's data, which the
// test can run with no word of it in the arguments or the environment, or a file that Bazel writes. The
// files of the source tree among them are in no key, since a test reads those when it runs (README.md).
func (g *graph) made(r *configuredRule, attr string) (rules []*configuredRule, why string) {
	for _, label := range r.attr(attr).labels() {
		in, open := g.follow(r, label)
		from := []string{"srcs", "data"}
		switch {
		case in == nil:
			from = nil
		case in.RuleClass == "alias":
			from = []string{"actual"}
		case in.RuleClass != "filegroup" || in.attr("output_group").StringValue != "":
			from, rules = nil, append(rules, in)
		}
		why = cmp.Or(why, open)
		for _, name := range from {
			held, open := g.made(in, name)
			rules, why = append(rules, held...), cmp.Or(why, open)
		}
	}
	return rules, why
}

// sourceFile is the path in the checkout of a file of this repository.
func sourceFile(label string) (name string, ours bool) {
	name, ours = strings.CutPrefix(strings.TrimPrefix(label, "@@"), "//")
	dir, base, _ := strings.Cut(name, ":")
	return path.Join(dir, base), ours
}

// shown are the kinds of this repository's rules of which cquery shows every file of this repository that
// Bazel builds them from: each is at the end of an edge, or below bazel/go, which every key holds. Another
// kind can bring a script or a program of its own, and the output leaves that out (--noimplicit_deps).
var shown = map[string]bool{
	"alias": true, "config_setting": true, "filegroup": true, "string_flag": true, "sh_binary": true,
	"go_binary": true, "go_library": true, "go_test_binary": true, "go_srcs": true, "go_module_command": true,
	"go_sdk_tool": true, "go_sdk_command": true, "go_coverage_test_binary": true,
}

// built is what Bazel builds these rules from, along every edge: the attributes of each rule of this
// repository, and the files. The analysis of a test does not reach a program that the test starts, so any
// edit to one is an edit to the test. modules says that a Go library of another module is among them. whys
// says where the output does not show what a rule is built from.
func (g *graph) built(rules []*configuredRule) (lines, files []string, modules bool, whys []string) {
	seen := map[*configuredRule]bool{}
	for queue := rules; len(queue) > 0; queue = queue[1:] {
		r := queue[0]
		if seen[r] {
			continue
		}
		seen[r] = true
		if ours := strings.HasPrefix(r.label(), "//"); ours {
			said, unknown := r.whole()
			lines = append(lines, said...)
			if unknown != "" {
				whys = append(whys, unknown)
			}
			if !shown[r.RuleClass] {
				whys = append(whys, fmt.Sprintf("the test runs what %s makes, a %s, and testkeys does not know which files that kind of rule reads", r.label(), r.RuleClass))
			} else if key := r.stamped(); key != "" {
				whys = append(whys, fmt.Sprintf("Bazel stamps %s into %s from the workspace status, which testkeys does not read", key, r.label()))
			}
		} else if r.RuleClass == "go_library" {
			modules = true
		}
		for _, in := range r.Inputs {
			if rule := g.rules[in]; rule != nil {
				queue = append(queue, rule)
			} else if name, ours := sourceFile(in.Label); in.Config != 0 {
				whys = append(whys, fmt.Sprintf("the test runs what %s is a part of, which takes %s, and cquery does not say which rule makes that", r.label(), in.Label))
			} else if ours {
				files = append(files, name)
			}
		}
	}
	return lines, files, modules, whys
}

// readBazelCquery reads the output of
//
//	bazel cquery <the options of the bazel test command> --transitions=lite --output=jsonproto <expression>
//
// over the dependencies of the targets it is asked of. It is cquery and not query because query gives
// every branch of a select together, and every Go library of this repository chooses its sources by
// one. Only with --transitions does Bazel write the configuration in which a rule takes each of its
// dependencies.
func readBazelCquery(file string) (*graph, error) {
	f, err := os.Open(file)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var out struct {
		Results []struct {
			Target struct {
				Rule *configuredRule `json:"rule"`
			} `json:"target"`
			Config        int `json:"configurationId"`
			Configuration struct {
				Checksum string `json:"checksum"`
			} `json:"configuration"`
		} `json:"results"`
		Configurations []struct {
			ID        int `json:"id"`
			Fragments []struct {
				Name    string `json:"name"`
				Options []struct {
					Name  string `json:"name"`
					Value string `json:"value"`
				} `json:"options"`
			} `json:"fragmentOptions"`
		} `json:"configurations"`
	}
	if err := json.NewDecoder(f).Decode(&out); err != nil {
		return nil, fmt.Errorf("%s: %w", file, err)
	}
	g := &graph{file: file, rules: map[configured]*configuredRule{}, options: map[int]map[string]string{}}
	for _, c := range out.Configurations {
		g.options[c.ID] = map[string]string{}
		for _, fragment := range c.Fragments {
			if strings.HasSuffix(fragment.Name, ".TestConfiguration$TestOptions") {
				continue
			}
			for _, o := range fragment.Options {
				g.options[c.ID][o.Name] = o.Value
			}
		}
	}
	for _, result := range out.Results {
		if r := result.Target.Rule; r != nil {
			r.config, r.checksum = result.Config, result.Configuration.Checksum
			g.rules[configured{r.Name, r.config}] = r
		}
	}
	return g, nil
}

// viewOf reads how Bazel builds and runs the test binary of a target. ran is the checksum of the
// configuration that the target's test ran in, and empty where it did not run.
func (g *graph) viewOf(target, ran string) (*bazelView, error) {
	var roots []*configuredRule
	var held []string
	for _, r := range g.rules {
		if r.label() == target {
			held = append(held, r.checksum)
			if ran == "" || ran == r.checksum {
				roots = append(roots, r)
			}
		}
	}
	switch {
	case len(held) == 0:
		return nil, fmt.Errorf("%s does not hold %s", g.file, target)
	case len(roots) != 1:
		return nil, fmt.Errorf("%s holds %s in configuration %s, and the test ran in %s: run cquery with the options of the bazel test command",
			g.file, target, strings.Join(slices.Sorted(slices.Values(held)), " and "), cmp.Or(ran, "none"))
	case len(roots[0].Inputs) == 0:
		return nil, fmt.Errorf("%s does not say in which configuration %s takes its dependencies: run cquery with --transitions=lite", g.file, target)
	}
	run, err := g.launched(roots[0])
	if err != nil {
		return nil, fmt.Errorf("%s: %w", g.file, err)
	}
	return g.view(roots[0], run), nil
}

// view reads each rule that the binary is built from into the files its groups hold and, in unread,
// why testkeys cannot tell what Bazel makes of it.
func (g *graph) view(root *configuredRule, run *launch) *bazelView {
	unexplained := map[int]string{}
	read := func(r *configuredRule) *queryRule {
		if _, known := unexplained[r.config]; !known {
			unexplained[r.config] = g.unexplained(root, run.test, r.config)
		}
		out := r.queryRule
		out.Attribute = slices.Clone(r.Attribute)
		if option := unexplained[r.config]; option != "" {
			out.unread = "Bazel builds " + r.label() + " with " + option
		}
		for _, name := range []string{"embed", "deps"} {
			for _, label := range r.attr(name).labels() {
				_, why := g.library(r, label)
				out.unread = cmp.Or(out.unread, why)
			}
		}
		for _, name := range []string{"srcs", "embedsrcs"} {
			files, why := g.files(r, name)
			out.attr(name).StringListValue, out.unread = files, cmp.Or(out.unread, why)
		}
		return &out
	}
	var embedded, libraries, ran []*queryRule
	for _, r := range g.closure(run.test, "embed") {
		embedded = append(embedded, read(r))
	}
	for _, r := range g.closure(run.test, "embed", "deps") {
		libraries = append(libraries, read(r))
	}
	var named, whys []string
	var beside []*configuredRule
	for _, r := range run.runners {
		files, rules, why := g.named(r)
		out := r.queryRule
		out.unread = why
		ran, named, beside = append(ran, &out), append(named, files...), append(beside, rules...)
	}
	for _, r := range slices.Concat(run.runners, []*configuredRule{run.test}, g.closure(run.test, "embed", "deps")) {
		if strings.HasPrefix(r.label(), "//") {
			rules, why := g.made(r, "data")
			beside = append(beside, rules...)
			if why != "" {
				whys = append(whys, why)
			}
		}
	}
	beside = slices.DeleteFunc(beside, func(r *configuredRule) bool { return r == run.test || slices.Contains(run.runners, r) })
	v := viewOf(read(run.test), embedded, libraries, ran)
	lines, files, modules, open := g.built(beside)
	v.settings = slices.Compact(slices.Sorted(slices.Values(append(v.settings, lines...))))
	if whys = append(whys, open...); len(whys) > 0 && v.builds[ownPackage] == "" {
		v.builds[ownPackage] = slices.Min(whys)
	}
	v.named, v.modules, v.shards = append(named, files...), modules, run.shards
	return v
}
