package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/legion/tools/bazelci/repositoryinputs"
)

// The Bazel graph is one dump of `bazel query 'deps(<required targets>)'
// --output=streamed_jsonproto`: one JSON blaze_query.Target a line (RULE, SOURCE_FILE,
// GENERATED_FILE, PACKAGE_GROUP or ENVIRONMENT_GROUP). A rule's ruleInput lists every label its
// attributes name, data, tools and implicit dependencies included, so a target's transitive
// ruleInput closure holds every file its actions can read: its sources, its data, and each
// aggregate it holds (a filegroup such as //:tree, and the files under it).

type nodeKind uint8

const (
	kindRule nodeKind = iota + 1
	kindSource
	kindGenerated
	kindOther
)

type node struct {
	label string
	kind  nodeKind
	class string
	tags  []string
	// local is a rule's local = True, which runs its actions outside Bazel's sandbox as the local
	// tag does.
	local bool
	// inputs are the labels the node depends on: a rule's ruleInput, a generated file's
	// generating rule.
	inputs []string
	deps   []int32
	// file is the repository path the node stands for: a main-repository source file's own
	// path, or the BUILD file that declares a main-repository rule. A BUILD file is read as an
	// input of each rule it declares, since an edit there can change the rule's actions.
	file string
}

// Graph is a read dump.
type Graph struct {
	nodes   []node
	byLabel map[string]int32
	// packageRepositories and packageFiles hold, for each requested target, what the packages of
	// its closure load (`bazel query 'buildfiles(deps(<target>))'`): the external repositories, and
	// the main repository's BUILD and Starlark files, each a path of the workspace.
	packageRepositories map[int32][]string
	packageFiles        map[int32][]string
	// Rules, SourceFiles, GeneratedFiles and Others count the dump's targets by type.
	Rules, SourceFiles, GeneratedFiles, Others int
}

type queryTarget struct {
	Type string `json:"type"`
	Rule *struct {
		Name      string   `json:"name"`
		RuleClass string   `json:"ruleClass"`
		Location  string   `json:"location"`
		RuleInput []string `json:"ruleInput"`
		Attribute []struct {
			Name            string   `json:"name"`
			StringListValue []string `json:"stringListValue"`
			BooleanValue    bool     `json:"booleanValue"`
		} `json:"attribute"`
	} `json:"rule"`
	SourceFile *struct {
		Name string `json:"name"`
	} `json:"sourceFile"`
	GeneratedFile *struct {
		Name           string `json:"name"`
		GeneratingRule string `json:"generatingRule"`
	} `json:"generatedFile"`
	PackageGroup *struct {
		Name string `json:"name"`
	} `json:"packageGroup"`
	EnvironmentGroup *struct {
		Name string `json:"name"`
	} `json:"environmentGroup"`
}

// ReadGraph reads a streamed_jsonproto dump.
func ReadGraph(r io.Reader) (*Graph, error) {
	g := &Graph{byLabel: map[string]int32{}}
	dec := json.NewDecoder(r)
	for n := 0; ; n++ {
		var t queryTarget
		if err := dec.Decode(&t); err != nil {
			if errors.Is(err, io.EOF) {
				break
			}
			return nil, fmt.Errorf("target %d: %w", n, err)
		}
		var nd node
		switch {
		case t.Rule != nil:
			g.Rules++
			nd = node{label: mainLabel(t.Rule.Name), kind: kindRule, class: t.Rule.RuleClass, inputs: t.Rule.RuleInput}
			for _, a := range t.Rule.Attribute {
				switch a.Name {
				case "tags":
					nd.tags = a.StringListValue
				case "local":
					nd.local = a.BooleanValue
				}
			}
			if pkg, _, ok := mainPackage(nd.label); ok {
				file, _, _ := strings.Cut(t.Rule.Location, ":")
				if base := path.Base(file); strings.HasPrefix(base, "BUILD") {
					nd.file = path.Join(pkg, base)
				}
			}
		case t.SourceFile != nil:
			g.SourceFiles++
			nd = node{label: mainLabel(t.SourceFile.Name), kind: kindSource}
			if pkg, name, ok := mainPackage(nd.label); ok {
				nd.file = path.Join(pkg, name)
			}
		case t.GeneratedFile != nil:
			g.GeneratedFiles++
			nd = node{label: mainLabel(t.GeneratedFile.Name), kind: kindGenerated}
			if t.GeneratedFile.GeneratingRule != "" {
				nd.inputs = []string{t.GeneratedFile.GeneratingRule}
			}
		case t.PackageGroup != nil:
			g.Others++
			nd = node{label: mainLabel(t.PackageGroup.Name), kind: kindOther}
		case t.EnvironmentGroup != nil:
			g.Others++
			nd = node{label: mainLabel(t.EnvironmentGroup.Name), kind: kindOther}
		default:
			return nil, fmt.Errorf("target %d: type %q with no payload this reader knows", n, t.Type)
		}
		if _, dup := g.byLabel[nd.label]; dup {
			return nil, fmt.Errorf("target %d: %s a second time", n, nd.label)
		}
		g.byLabel[nd.label] = int32(len(g.nodes))
		g.nodes = append(g.nodes, nd)
	}
	for i := range g.nodes {
		nd := &g.nodes[i]
		for _, in := range nd.inputs {
			if j, ok := g.byLabel[mainLabel(in)]; ok {
				nd.deps = append(nd.deps, j)
			}
		}
		nd.inputs = nil
	}
	return g, nil
}

// mainLabel writes a main-repository label as //pkg:name, whichever form the dump gives.
func mainLabel(l string) string {
	for _, p := range []string{"@@//", "@//"} {
		if strings.HasPrefix(l, p) {
			return l[len(p)-2:]
		}
	}
	return l
}

// mainPackage splits a main-repository label into its package and name.
func mainPackage(l string) (pkg, name string, ok bool) {
	if !strings.HasPrefix(l, "//") {
		return "", "", false
	}
	pkg, name, ok = strings.Cut(l[2:], ":")
	if !ok {
		name = path.Base(pkg)
	}
	return pkg, name, true
}

// walk calls visit for each node of label's transitive closure, label's own node included.
func (g *Graph) walk(start int32, seen []uint32, stamp uint32, visit func(int32)) {
	stack := []int32{start}
	seen[start] = stamp
	for len(stack) > 0 {
		i := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		visit(i)
		for _, d := range g.nodes[i].deps {
			if seen[d] != stamp {
				seen[d] = stamp
				stack = append(stack, d)
			}
		}
	}
}

func (g *Graph) files(label string, repositories map[string]int32) ([]string, error) {
	i, ok := g.byLabel[mainLabel(label)]
	if !ok {
		return nil, fmt.Errorf("the graph holds no %s", label)
	}
	var files []string
	seen := make([]uint32, len(g.nodes))
	var visit func(int32)
	visit = func(j int32) {
		nd := &g.nodes[j]
		if nd.file != "" {
			files = append(files, nd.file)
		}
		if input, ok := repositoryInput(repositories, externalRepository(nd.label)); ok && seen[input] != 1 {
			g.walk(input, seen, 1, visit)
		}
		files = append(files, g.packageFiles[j]...)
		for _, repo := range g.packageRepositories[j] {
			if input, ok := repositoryInput(repositories, repo); ok && seen[input] != 1 {
				g.walk(input, seen, 1, visit)
			}
		}
	}
	g.walk(i, seen, 1, visit)
	slices.Sort(files)
	return slices.Compact(files), nil
}

func externalRepository(label string) string {
	if !strings.HasPrefix(label, "@") {
		return ""
	}
	repository, _, _ := strings.Cut(strings.TrimLeft(label, "@"), "//")
	return repository
}

// apparentName is the name MODULE.bazel gives the repository whose canonical name is name: a
// module's own repository is <module>+ ("rules_go+"), and one that a repository rule or a module
// extension makes is <owner>+<extension>+<name> ("+_repo_rules+postgresql",
// "gazelle++go_deps+com_github_x").
func apparentName(name string) string {
	name = strings.TrimSuffix(name, "+")
	return name[strings.LastIndexByte(name, '+')+1:]
}

func repositoryInput(repositories map[string]int32, name string) (int32, bool) {
	if input, ok := repositories[name]; ok {
		return input, true
	}
	input, ok := repositories[apparentName(name)]
	return input, ok
}

const repositoryInputsTag = "repository-inputs"

func (g *Graph) repositoryInputs(label string) (map[string]int32, bool, error) {
	root, ok := g.byLabel[mainLabel(label)]
	if !ok || !slices.Contains(g.nodes[root].tags, repositoryInputsTag) {
		return nil, false, nil
	}
	repositories := map[string]int32{}
	for _, child := range g.nodes[root].deps {
		tagged := false
		for _, tag := range g.nodes[child].tags {
			name, ok := strings.CutPrefix(tag, repositoryInputsTag+"=")
			if !ok {
				continue
			}
			if name == "" {
				return nil, true, fmt.Errorf("%s has an empty repository-input name", g.nodes[child].label)
			}
			if previous, exists := repositories[name]; exists && previous != child {
				return nil, true, fmt.Errorf("%s declares repository inputs twice", name)
			}
			repositories[name] = child
			tagged = true
		}
		if !tagged {
			return nil, true, fmt.Errorf("%s has no repository-input tag", g.nodes[child].label)
		}
	}
	if len(repositories) == 0 {
		return nil, true, fmt.Errorf("%s holds no repository-input declarations", label)
	}
	return repositories, true, nil
}

func (g *Graph) unmappedRepositoryInputs(targets []cievidence.FailedTarget, also []string, module repositoryinputs.Module) []string {
	var repositories map[string]int32
	var roots []string
	for _, label := range also {
		model, carrier, _ := g.repositoryInputs(wholeLabel(label))
		if carrier {
			repositories = model
		} else {
			roots = append(roots, label)
		}
	}
	for _, target := range targets {
		roots = append(roots, target.Label)
	}
	known := make(map[string]bool, len(module.RepoRules)+len(module.Overrides))
	for _, name := range module.RepoRules {
		known[name] = true
	}
	for name := range module.Overrides {
		known[name] = true
	}
	missing := map[string]bool{}
	check := func(name string) {
		if name == "" {
			return
		}
		if known[apparentName(name)] {
			if _, ok := repositoryInput(repositories, name); !ok {
				missing[name] = true
			}
		}
	}
	seen := make([]uint32, len(g.nodes))
	for _, label := range roots {
		if i, ok := g.byLabel[wholeLabel(label)]; ok && seen[i] == 0 {
			g.walk(i, seen, 1, func(j int32) {
				check(externalRepository(g.nodes[j].label))
				for _, name := range g.packageRepositories[j] {
					check(name)
				}
			})
		}
	}
	var reasons []string
	for name := range missing {
		reasons = append(reasons, fmt.Sprintf("repository %s has no repository-input carrier mapping", name))
	}
	slices.Sort(reasons)
	return reasons
}

// queryGraph reads the graph of the labels (`bazel query 'deps(...)'`) and, for each label but the
// repository-input carrier, what the packages of its closure load: `bazel query
// 'buildfiles(deps(<label>))'`, the BUILD files and the Starlark files they load, directly or
// through other Starlark files. A Starlark file reaches a target only through these loads, so a
// target's inputs hold its own and no other package's. Each label is asked alone while the
// queries have taken less than budget; past it the labels left are asked together, and each takes
// the union, which holds each one's own loads and some of the others'.
func queryGraph(ctx context.Context, bazel string, startup, flags []string, workspace string, labels []string, stderr io.Writer, budget time.Duration) (*Graph, error) {
	set, err := querySet(labels)
	if err != nil {
		return nil, err
	}
	query := graphQuery{ctx: ctx, bazel: bazel, startup: startup, flags: flags, workspace: workspace, stderr: stderr}
	graph, err := query.read("deps(" + set + ")")
	if err != nil {
		return nil, err
	}
	graph.packageRepositories = map[int32][]string{}
	graph.packageFiles = map[int32][]string{}
	var asked []string
	for _, label := range labels {
		i, ok := graph.byLabel[wholeLabel(label)]
		if !ok || slices.Contains(graph.nodes[i].tags, repositoryInputsTag) || slices.ContainsFunc(asked, func(l string) bool { return wholeLabel(l) == wholeLabel(label) }) {
			continue
		}
		asked = append(asked, label)
	}
	started := time.Now()
	for len(asked) > 0 {
		group := asked[:1]
		if time.Since(started) >= budget {
			group = asked
		}
		queried := time.Now()
		files, repositories, err := query.buildFiles(group)
		if err != nil {
			return nil, err
		}
		fmt.Fprintf(stderr, "failed-targets: read the loads of %d target(s) in %s: %s\n", len(group), time.Since(queried).Round(10*time.Millisecond), strings.Join(group, " "))
		for _, label := range group {
			i := graph.byLabel[wholeLabel(label)]
			graph.packageFiles[i], graph.packageRepositories[i] = files, repositories
		}
		asked = asked[len(group):]
	}
	return graph, nil
}

// buildFiles asks `bazel query 'buildfiles(deps(<labels>))'`: the main repository's BUILD and
// Starlark files the packages of the labels' closure load, as workspace paths, and the external
// repositories whose files they load, each sorted.
func (q graphQuery) buildFiles(labels []string) ([]string, []string, error) {
	set, err := querySet(labels)
	if err != nil {
		return nil, nil, err
	}
	what := strings.Join(labels, ", ")
	graph, err := q.read("buildfiles(deps(" + set + "))")
	if err != nil {
		return nil, nil, fmt.Errorf("the build files of %s do not read: %w", what, err)
	}
	if len(graph.nodes) == 0 {
		return nil, nil, fmt.Errorf("the build files of %s name no file", what)
	}
	var files, repositories []string
	for _, file := range graph.nodes {
		if file.kind != kindSource {
			return nil, nil, fmt.Errorf("the build files of %s include a non-file target %s", what, file.label)
		}
		if repository := externalRepository(file.label); repository != "" {
			repositories = append(repositories, repository)
		} else if file.file != "" {
			files = append(files, file.file)
		}
	}
	slices.Sort(files)
	slices.Sort(repositories)
	return slices.Compact(files), slices.Compact(repositories), nil
}

func querySet(labels []string) (string, error) {
	words := make([]string, len(labels))
	for i, label := range labels {
		quote := `"`
		if strings.Contains(label, quote) {
			quote = "'"
			if strings.Contains(label, quote) {
				return "", fmt.Errorf("the label %s holds both quote characters, which the query cannot quote", label)
			}
		}
		words[i] = quote + label + quote
	}
	return "set(" + strings.Join(words, " ") + ")", nil
}

type graphQuery struct {
	ctx            context.Context
	bazel          string
	startup, flags []string
	workspace      string
	stderr         io.Writer
}

func (q graphQuery) read(expression string) (*Graph, error) {
	args := append(slices.Clip(q.startup), "query")
	args = append(args, q.flags...)
	args = append(args, "--output=streamed_jsonproto", expression)
	cmd := exec.CommandContext(q.ctx, q.bazel, args...)
	cmd.Dir = q.workspace
	cmd.Stderr = q.stderr
	out, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	graph, readErr := ReadGraph(out)
	if readErr != nil {
		_, _ = io.Copy(io.Discard, out)
	}
	if err := cmd.Wait(); err != nil {
		return nil, fmt.Errorf("%s query: %w", q.bazel, err)
	}
	return graph, readErr
}
