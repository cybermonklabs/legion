package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"slices"
	"strings"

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
	nodes               []node
	byLabel             map[string]int32
	packageRepositories map[int32][]string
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

// ReadGraphFile reads the dump at path.
func ReadGraphFile(path string) (*Graph, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	g, err := ReadGraph(f)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return g, nil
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
				if a.Name == "tags" {
					nd.tags = a.StringListValue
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

// Rule says the graph holds label as a rule, and returns its class and tags.
func (g *Graph) Rule(label string) (class string, tags []string, ok bool) {
	i, found := g.byLabel[mainLabel(label)]
	if !found || g.nodes[i].kind != kindRule {
		return "", nil, false
	}
	return g.nodes[i].class, g.nodes[i].tags, true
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

// Files returns the repository files label reads, sorted.
func (g *Graph) Files(label string) ([]string, error) {
	return g.files(label, nil)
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

func repositoryInput(repositories map[string]int32, name string) (int32, bool) {
	if input, ok := repositories[name]; ok {
		return input, true
	}
	if i := strings.LastIndexByte(name, '+'); i >= 0 {
		input, ok := repositories[name[i+1:]]
		return input, ok
	}
	return 0, false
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

func (g *Graph) unmappedRepositoryInputs(targets []failedTarget, also []string, module repositoryinputs.Module) []string {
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
		apparent := name
		if i := strings.LastIndexByte(name, '+'); i >= 0 {
			apparent = name[i+1:]
		}
		if known[apparent] {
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

var (
	globalNames = []string{"MODULE.bazel", "MODULE.bazel.lock", "REPO.bazel", "WORKSPACE", "WORKSPACE.bazel", "WORKSPACE.bzlmod",
		".bazelversion", ".bazelrc", ".bazelignore", "go.work", "go.work.sum", "go.mod", "go.sum"}
	globalSuffixes = []string{".bzl"}
)

// Files such as module configuration and Starlark rule definitions can change every action.
func globalFile(p string) bool {
	return repositoryinputs.GlobalFile(p)
}

// readIndex says which requested targets read each repository file.
type readIndex struct {
	targets []string
	byFile  map[string][]int32
}

// index builds the read index of the requested targets, each a rule of the graph.
func (g *Graph) index(targets []string) (*readIndex, error) {
	return g.indexLabels(targets, nil)
}

// indexLabels is index over the requested targets, each a rule of the graph, and then the extra
// labels (the build spawns' targets): an extra label the graph does not hold as a rule reads no
// file of it, and only a global file changes its key.
func (g *Graph) indexLabels(targets, extra []string) (*readIndex, error) {
	all := append(slices.Clip(targets), extra...)
	x := &readIndex{targets: all, byFile: map[string][]int32{}}
	seen := make([]uint32, len(g.nodes))
	for t, label := range all {
		i, ok := g.byLabel[mainLabel(label)]
		if !ok || g.nodes[i].kind != kindRule {
			if t < len(targets) {
				return nil, fmt.Errorf("the graph holds no rule %s: dump deps() of every required target", label)
			}
			continue
		}
		g.walk(i, seen, uint32(t+1), func(j int32) {
			if f := g.nodes[j].file; f != "" {
				x.byFile[f] = append(x.byFile[f], int32(t))
			}
		})
	}
	return x, nil
}

// readers returns the requested targets that read path, and whether path is a global file
// that every requested target reads.
func (x *readIndex) readers(p string) (targets []int32, global bool) {
	if globalFile(p) {
		return nil, true
	}
	return x.byFile[p], false
}

// reach returns the requested targets a change to the given files reaches, sorted.
func (x *readIndex) reach(files []string) []string {
	hit := make([]bool, len(x.targets))
	for _, f := range files {
		ts, global := x.readers(f)
		if global {
			for i := range hit {
				hit[i] = true
			}
		}
		for _, t := range ts {
			hit[t] = true
		}
	}
	var out []string
	for i, h := range hit {
		if h {
			out = append(out, x.targets[i])
		}
	}
	slices.Sort(out)
	return out
}

// aggregates finds the aggregate each target holds: the filegroup in its closure (the target
// excluded) that holds the most repository source files. It keeps each filegroup's count.
type aggregates struct {
	g             *Graph
	counts        map[int32]int
	seen, inner   []uint32
	stamp, istamp uint32
}

func (g *Graph) aggregates() *aggregates {
	return &aggregates{g: g, counts: map[int32]int{}, seen: make([]uint32, len(g.nodes)), inner: make([]uint32, len(g.nodes))}
}

// of returns label's aggregate and its count of files; "" where label holds no filegroup that
// holds a file.
func (a *aggregates) of(label string) (string, int) {
	g := a.g
	i, ok := g.byLabel[mainLabel(label)]
	if !ok {
		return "", 0
	}
	best, bestN := "", 0
	a.stamp++
	g.walk(i, a.seen, a.stamp, func(j int32) {
		if j == i || g.nodes[j].kind != kindRule || g.nodes[j].class != "filegroup" {
			return
		}
		n, ok := a.counts[j]
		if !ok {
			a.istamp++
			g.walk(j, a.inner, a.istamp, func(k int32) {
				if g.nodes[k].kind == kindSource && g.nodes[k].file != "" {
					n++
				}
			})
			a.counts[j] = n
		}
		if n > bestN || n == bestN && n > 0 && g.nodes[j].label < best {
			best, bestN = g.nodes[j].label, n
		}
	})
	return best, bestN
}
