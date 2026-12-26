package main

import (
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"strings"
)

// configured names a target in one configuration. A graph holds a target once for each
// configuration Bazel builds it in, and its selects can choose otherwise in each.
type configured struct {
	label  string
	config int
}

type configuredRule struct {
	queryRule
	Inputs []struct {
		Label  string `json:"label"`
		Config int    `json:"configurationId"`
	} `json:"configuredRuleInput"`
}

// graph is what cquery says of a target and all that it depends on.
type graph map[configured]*configuredRule

// input is the rule that a label of r's attributes names, in the configuration r takes it in, and
// nil where the graph holds no rule of that label, as for a file.
func (g graph) input(r *configuredRule, label string) *configuredRule {
	for _, in := range r.Inputs {
		if in.Label == label {
			if rule := g[configured{label, in.Config}]; rule != nil {
				return rule
			}
		}
	}
	return nil
}

// files are the labels of the files that an attribute of r names, through the filegroups between
// them. A label that leads to no file of the checkout stays as it is, so that a caller which
// compares the files with the checkout's names it: one of any other rule, of a group that takes
// another rule's output group, and of a group that shows no files.
func (g graph) files(r *configuredRule, attr string) []string {
	var out []string
	for _, label := range r.attr(attr).StringListValue {
		held := []string{label}
		if in := g.input(r, label); in != nil && in.RuleClass == "filegroup" && in.attr("output_group").StringValue == "" {
			if inside := g.files(in, "srcs"); len(inside) > 0 {
				held = inside
			}
		}
		out = append(out, held...)
	}
	return out
}

// testBinary is the one Go test rule that a public test target runs, through the rules of the
// target's own package.
func (g graph) testBinary(root *configuredRule, target string) (*configuredRule, error) {
	pkg, _, _ := strings.Cut(target, ":")
	var found []*configuredRule
	seen := map[*configuredRule]bool{}
	for queue := []*configuredRule{root}; len(queue) > 0; queue = queue[1:] {
		r := queue[0]
		if seen[r] || !strings.HasPrefix(r.label(), pkg+":") {
			continue
		}
		seen[r] = true
		if r.isTest() {
			found = append(found, r)
			continue
		}
		for _, in := range r.Inputs {
			if rule := g[configured{in.Label, in.Config}]; rule != nil {
				queue = append(queue, rule)
			}
		}
	}
	switch len(found) {
	case 1:
		return found[0], nil
	case 0:
		return nil, fmt.Errorf("holds no Go test binary of %s", target)
	}
	return nil, fmt.Errorf("holds more than one Go test binary of %s: %s and %s", target, found[0].Name, found[1].Name)
}

// linked are the rule of a test binary with the files its groups hold in place of the groups, the
// libraries it embeds, and every library linked into it, those among them.
func (g graph) linked(test *configuredRule) (*queryRule, []*queryRule, []*queryRule) {
	read := func(r *configuredRule) *queryRule {
		out := r.queryRule
		out.Attribute = slices.Clone(r.Attribute)
		for _, name := range []string{"srcs", "embedsrcs"} {
			if attr := out.attr(name); attr.Name != "" {
				attr.StringListValue = g.files(r, name)
			}
		}
		return &out
	}
	type reached struct {
		rule     *configuredRule
		embedded bool
	}
	var embedded, libraries []*queryRule
	seen := map[*configuredRule]bool{test: true}
	for queue := []reached{{test, true}}; len(queue) > 0; queue = queue[1:] {
		at := queue[0]
		if at.rule.RuleClass == "go_library" {
			lib := read(at.rule)
			libraries = append(libraries, lib)
			if at.embedded {
				embedded = append(embedded, lib)
			}
		}
		// An embedded library is reached first by the edge that embeds it, since a queue takes the
		// edges of the test itself before those of its libraries.
		for _, name := range []string{"embed", "deps", "actual"} {
			attr := at.rule.attr(name)
			for _, label := range append(slices.Clone(attr.StringListValue), attr.StringValue) {
				if in := g.input(at.rule, label); in != nil && !seen[in] {
					seen[in] = true
					queue = append(queue, reached{in, at.embedded && name != "deps"})
				}
			}
		}
	}
	return read(test), embedded, libraries
}

// readBazelCquery reads how Bazel builds the test binary of a target, from the output of
//
//	bazel cquery <the options of the bazel test command> --output=jsonproto <expression>
//
// over the target's dependencies. It is cquery and not query because query gives every branch of a
// select together, and every Go library of this repository chooses its sources by one.
func readBazelCquery(file, target string) (*bazelView, error) {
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
			Config int `json:"configurationId"`
		} `json:"results"`
	}
	if err := json.NewDecoder(f).Decode(&out); err != nil {
		return nil, fmt.Errorf("%s: %w", file, err)
	}
	g := graph{}
	var roots []configured
	for _, result := range out.Results {
		if r := result.Target.Rule; r != nil {
			at := configured{r.Name, result.Config}
			g[at] = r
			if r.label() == target {
				roots = append(roots, at)
			}
		}
	}
	switch len(roots) {
	case 0:
		return nil, fmt.Errorf("%s does not hold %s", file, target)
	case 1:
	default:
		return nil, fmt.Errorf("%s holds %s in %d configurations, and nothing says which one ran", file, target, len(roots))
	}
	test, err := g.testBinary(g[roots[0]], target)
	if err != nil {
		return nil, fmt.Errorf("%s %w", file, err)
	}
	return viewOf(g.linked(test)), nil
}
