package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/sjawhar/legion/tools/bazelci/ciruns"
)

// ruleGraph is ci-graph.sh's graph file: the tree record and the RULE lines of the shared query.
type ruleGraph struct {
	pattern    string
	rules      map[string]*rule
	dependents map[string][]string
}

type rule struct {
	name, class string
	attrs       map[string]json.RawMessage
	inputs      []string
}

type attribute struct {
	StringValue     string   `json:"stringValue"`
	StringListValue []string `json:"stringListValue"`
	StringDictValue []struct {
		Key   string `json:"key"`
		Value string `json:"value"`
	} `json:"stringDictValue"`
}

func (r *rule) list(name string) []string {
	var a attribute
	if raw, ok := r.attrs[name]; ok && json.Unmarshal(raw, &a) == nil {
		if a.StringListValue != nil {
			return a.StringListValue
		}
		if a.StringValue != "" {
			return []string{a.StringValue}
		}
	}
	return nil
}

func (r *rule) dict(name string) map[string]string {
	out := map[string]string{}
	var a attribute
	if raw, ok := r.attrs[name]; ok && json.Unmarshal(raw, &a) == nil {
		for _, kv := range a.StringDictValue {
			out[kv.Key] = kv.Value
		}
	}
	return out
}

// chooseGraph reads --graph, else $CI_SIZE_GRAPH in a tree that holds MODULE.bazel; nil where the
// tree has no MODULE.bazel and no --graph.
func chooseGraph(g *ciruns.Graph, given string) (*ruleGraph, error) {
	if given == "" && g.Tracked["MODULE.bazel"] {
		given = os.Getenv("CI_SIZE_GRAPH")
		if given == "" {
			return nil, refuse("this tree holds MODULE.bazel and no graph is given: run .github/scripts/ci-graph.sh and pass its file with --graph or CI_SIZE_GRAPH")
		}
	}
	if given == "" {
		return nil, nil
	}
	return loadGraph(given)
}

func loadGraph(file string) (*ruleGraph, error) {
	data, err := os.ReadFile(file)
	if err != nil {
		return nil, refuse("the graph file: %v", err)
	}
	tree, err := treeID()
	if err != nil {
		return nil, err
	}
	scan := bufio.NewScanner(bytes.NewReader(data))
	scan.Buffer(make([]byte, 1<<20), 64<<20)
	rg := &ruleGraph{rules: map[string]*rule{}, dependents: map[string][]string{}}
	first := true
	for scan.Scan() {
		line := strings.TrimSpace(scan.Text())
		if line == "" {
			continue
		}
		var rec struct {
			Type    string `json:"type"`
			Tree    string `json:"tree"`
			Pattern string `json:"pattern"`
			Rule    struct {
				Name       string `json:"name"`
				RuleClass  string `json:"ruleClass"`
				Attribute  []json.RawMessage
				RuleInput  []string `json:"ruleInput"`
				RuleOutput []string `json:"ruleOutput"`
			} `json:"rule"`
		}
		if err := json.Unmarshal([]byte(line), &rec); err != nil {
			return nil, refuse("the graph file %s holds a line that is no JSON record: %v", file, err)
		}
		if first {
			first = false
			switch {
			case rec.Type != "TREE":
				return nil, refuse("the graph file %s starts with no tree record: ci-graph.sh writes one first", file)
			case rec.Tree == "":
				return nil, refuse("the graph file %s has a tree record that names no tree", file)
			case rec.Tree != tree:
				return nil, refuse("the graph file %s is of tree %s, not of this checkout's tree %s", file, rec.Tree, tree)
			}
			rg.pattern = rec.Pattern
			continue
		}
		if rec.Type != "RULE" {
			continue
		}
		if rg.pattern == "none" {
			return nil, refuse("the graph file %s says its dump is empty (pattern none) and holds rules", file)
		}
		r := &rule{name: label(rec.Rule.Name), class: rec.Rule.RuleClass, attrs: map[string]json.RawMessage{}}
		for _, raw := range rec.Rule.Attribute {
			var a struct {
				Name string `json:"name"`
			}
			if json.Unmarshal(raw, &a) == nil {
				r.attrs[a.Name] = raw
			}
		}
		for _, in := range rec.Rule.RuleInput {
			r.inputs = append(r.inputs, label(in))
			rg.dependents[label(in)] = append(rg.dependents[label(in)], r.name)
		}
		rg.rules[r.name] = r
	}
	if err := scan.Err(); err != nil {
		return nil, err
	}
	if first {
		return nil, refuse("the graph file %s is empty: it holds no tree record", file)
	}
	return rg, nil
}

// label writes a label in the dump's form: the main repository's @@ prefix stripped and //pkg as
// //pkg:<last component>.
func label(l string) string {
	l = strings.TrimPrefix(l, "@@//")
	if strings.HasPrefix(l, "@//") {
		l = l[1:]
	}
	if !strings.HasPrefix(l, "//") && !strings.HasPrefix(l, "@") {
		l = "//" + l
	}
	if strings.HasPrefix(l, "//") && !strings.Contains(l, ":") {
		l += ":" + path.Base(l)
	}
	return l
}

// fileOf is the repository path of a source label of the main repository, "" for any other.
func fileOf(l string) string {
	if !strings.HasPrefix(l, "//") {
		return ""
	}
	pkg, name, _ := strings.Cut(l[2:], ":")
	if pkg == "" {
		return name
	}
	return pkg + "/" + name
}

// sources gives the tracked files a rule holds: the source labels of its inputs, with the
// filegroups among them expanded.
func (rg *ruleGraph) sources(g *ciruns.Graph, r *rule, seen map[string]bool) []string {
	var out []string
	for _, in := range r.inputs {
		if seen[in] {
			continue
		}
		seen[in] = true
		if sub, ok := rg.rules[in]; ok {
			if sub.class == "filegroup" {
				out = append(out, rg.sources(g, sub, seen)...)
			}
			continue
		}
		if f := fileOf(in); f != "" && g.Tracked[f] {
			out = append(out, f)
		}
	}
	return out
}

var goRules = map[string]bool{"go_binary": true, "go_library": true, "go_test": true}

// shared runner labels, as the test macros name them.
func isRunner(l string) bool {
	f := fileOf(l)
	for _, r := range sharedRunners {
		if f == r {
			return true
		}
	}
	return false
}

// testOwn reads the test rules of the dump: each rule's own test files (an sh_test's script, a
// go_test's _test.go srcs, the script a harness runs, the program a Bun target's command runs, the
// modules python-unittest.sh runs), the Go test files a harness runs with go test from its data,
// and each step_test's command.
type testOwn struct {
	files     map[string]bool
	goTests   map[string]bool
	stepTests []stepTest
}

type stepTest struct {
	label, dir string
	argv       []string
	env        map[string]string
}

var rootpath = regexp.MustCompile(`\$\((rootpath|rlocationpath|location|execpath) ([^)]+)\)`)

func (rg *ruleGraph) tests(g *ciruns.Graph) testOwn {
	own := testOwn{files: map[string]bool{}, goTests: map[string]bool{}}
	if rg == nil {
		return own
	}
	var visit func(name string, r *rule, args []string, env map[string]string, depth int)
	visit = func(name string, r *rule, args []string, env map[string]string, depth int) {
		pkg := pkgOf(r.name)
		srcs := r.list("srcs")
		switch {
		case depth > 4:
			return
		case r.class == "go_test":
			for _, s := range srcs {
				if f := fileOf(relLabel(pkg, s)); strings.HasSuffix(f, "_test.go") {
					own.files[f] = true
					own.goTests[f] = true
				}
			}
			return
		case r.class == "service_test":
			if t := r.list("test"); len(t) == 1 {
				if inner, ok := rg.rules[relLabel(pkg, t[0])]; ok {
					visit(name, inner, args, env, depth+1)
				}
			}
			return
		case len(srcs) != 1:
			for _, s := range srcs {
				own.files[fileOf(relLabel(pkg, s))] = true
			}
			return
		}
		runner := relLabel(pkg, srcs[0])
		for range 2 {
			wrapped := ""
			if strings.HasSuffix(runner, ":deadline.sh") && len(args) >= 2 {
				if m := rootpath.FindStringSubmatch(args[1]); m != nil {
					wrapped, args = m[2], args[2:]
				}
			} else if w := env["LEGION_WRAPPED_TEST"]; strings.HasSuffix(runner, ":with-tools.sh") && w != "" {
				if m := rootpath.FindStringSubmatch(w); m != nil {
					wrapped = m[2]
				}
			}
			if wrapped == "" {
				break
			}
			runner = relLabel(pkg, wrapped)
			if inner, ok := rg.rules[runner]; ok {
				visit(name, inner, args, env, depth+1)
				return
			}
		}
		if !isRunner(runner) {
			own.files[fileOf(runner)] = true
			return
		}
		for len(args) >= 2 && (args[0] == "--parts" || args[0] == "--deadline") {
			args = args[2:]
		}
		if len(args) == 0 {
			return
		}
		if args[0] == "--in" && len(args) >= 3 && args[2] == "--" {
			var argv []string
			for _, a := range args[3:] {
				argv = append(argv, strings.ReplaceAll(a, "$$", "$"))
			}
			own.stepTests = append(own.stepTests, stepTest{label: name, dir: args[1], argv: argv, env: env})
			return
		}
		switch fileOf(runner) {
		case "bazel/bun/runner.sh":
			// runner.sh <bun> <install, or -> <directory> [option...] -- <command...>
			if at := slices.Index(args, "--"); at >= 3 {
				if f := commandProgram(g, args[2], args[at+1:]); f != "" {
					own.files[f] = true
				}
			}
			return
		case "bazel/sh/python-unittest.sh":
			// python-unittest.sh <directory> <module>...
			for _, m := range args[1:] {
				own.files[path.Join(args[0], strings.ReplaceAll(m, ".", "/")+".py")] = true
			}
			return
		}
		first := args[0]
		if path.Base(first) == "with-legion-base.sh" && len(args) >= 3 {
			first = args[2]
		}
		own.files[first] = true
		if g.Tracked[first] && strings.Contains(g.Text(first), "go test") {
			for _, d := range r.list("data") {
				if f := fileOf(relLabel(pkg, d)); strings.HasSuffix(f, "_test.go") {
					own.goTests[f] = true
				}
			}
		}
	}
	for _, name := range sortedMap(rg.rules) {
		if r := rg.rules[name]; strings.HasSuffix(r.class, "_test") {
			var args []string
			for _, a := range r.list("args") {
				args = append(args, argWords(a)...)
			}
			visit(name, r, args, r.dict("env"), 0)
		}
	}
	return own
}

// commandProgram is the repository file a command run from dir runs as its program: its first word,
// or the first operand of bash, sh, bun, node or python3, where that names a tracked file. "" for
// anything else, such as `bun test` or `bun run <script>`.
func commandProgram(g *ciruns.Graph, dir string, argv []string) string {
	if len(argv) == 0 {
		return ""
	}
	word := argv[0]
	switch word {
	case "bash", "sh", "bun", "node", "python3":
		word = ""
		for _, a := range argv[1:] {
			if !strings.HasPrefix(a, "-") {
				word = a
				break
			}
		}
	}
	if f := path.Join(dir, word); word != "" && g.Tracked[f] {
		return f
	}
	return ""
}

func pkgOf(l string) string {
	pkg, _, _ := strings.Cut(strings.TrimPrefix(l, "//"), ":")
	return pkg
}

// relLabel reads a label as its rule's package names it: ":x" and "x" are of that package.
func relLabel(pkg, l string) string {
	switch {
	case strings.HasPrefix(l, ":"):
		return "//" + pkg + l
	case strings.HasPrefix(l, "//"), strings.HasPrefix(l, "@"):
		return label(l)
	}
	return "//" + pkg + ":" + l
}

// resolve finds a step's program in the dump: a label, or a Go package directory through the
// importpath of its go_binary or go_library rule. "" where the dump lacks it.
func (rg *ruleGraph) resolve(g *ciruns.Graph, p ciruns.Program, mods map[string]string) string {
	if p.Kind == "bazel" {
		l := label(p.Target)
		if _, ok := rg.rules[l]; ok {
			return l
		}
		return ""
	}
	ip := importPath(p.Target, mods)
	if ip == "" {
		return ""
	}
	var lib string
	for _, name := range sortedMap(rg.rules) {
		r := rg.rules[name]
		if len(r.list("importpath")) == 1 && r.list("importpath")[0] == ip {
			if r.class == "go_binary" {
				return name
			}
			lib = name
		}
	}
	for _, name := range rg.dependents[lib] {
		if rg.rules[name] != nil && rg.rules[name].class == "go_binary" {
			return name
		}
	}
	return ""
}

func importPath(dir string, mods map[string]string) string {
	if dir == "." {
		dir = ""
	}
	best := ""
	for d := range mods {
		if (d == "" || dir == d || strings.HasPrefix(dir, d+"/")) && len(d) >= len(best) {
			if best == "" || len(d) > len(best) {
				best = d
			}
		}
	}
	mod, ok := mods[best]
	if !ok {
		return ""
	}
	rel := strings.TrimPrefix(strings.TrimPrefix(dir, best), "/")
	if rel == "" {
		return mod
	}
	return mod + "/" + rel
}

func goMods(g *ciruns.Graph) map[string]string {
	out := map[string]string{}
	for _, f := range g.Files {
		if path.Base(f) == "go.mod" {
			for _, line := range strings.Split(g.Text(f), "\n") {
				if rest, ok := strings.CutPrefix(strings.TrimSpace(line), "module "); ok {
					d := path.Dir(f)
					if d == "." {
						d = ""
					}
					out[d] = strings.TrimSpace(rest)
				}
			}
		}
	}
	return out
}

// goClosure gives the go_library rules a Go rule reaches through its inputs.
func (rg *ruleGraph) goClosure(start string) map[string]bool {
	seen := map[string]bool{start: true}
	queue := []string{start}
	for len(queue) > 0 {
		r := rg.rules[queue[0]]
		queue = queue[1:]
		if r == nil {
			continue
		}
		for _, in := range r.inputs {
			if sub, ok := rg.rules[in]; ok && sub.class == "go_library" && !seen[in] {
				seen[in] = true
				queue = append(queue, in)
			}
		}
	}
	return seen
}

// ciOnly gives the go_library rules of the CI closure that no Go rule outside it reaches: neither a
// test rule, a test-only helper nor a program that runs only as a Bazel test target reaches.
func (rg *ruleGraph) ciOnly(ci []string, stepRun map[string]bool) map[string]bool {
	closure := map[string]bool{}
	for _, b := range ci {
		for l := range rg.goClosure(b) {
			closure[l] = true
		}
	}
	testProgram := func(name string) bool {
		if stepRun[name] || strings.HasPrefix(fileOf(name), ".github/") {
			return false
		}
		tests := 0
		for _, d := range rg.dependents[name] {
			if dr := rg.rules[d]; dr != nil {
				if !strings.HasSuffix(dr.class, "_test") {
					return false
				}
				tests++
			}
		}
		return tests > 0
	}
	helper := map[string]bool{}
	for changed := true; changed; {
		changed = false
		for name, r := range rg.rules {
			if r.class != "go_library" || closure[name] || helper[name] {
				continue
			}
			only := true
			for _, d := range rg.dependents[name] {
				dr := rg.rules[d]
				if dr != nil && goRules[dr.class] && dr.class != "go_test" && !helper[d] && (dr.class != "go_binary" || !testProgram(d)) {
					only = false
				}
			}
			if only {
				helper[name] = true
				changed = true
			}
		}
	}
	product := map[string]bool{}
	var queue []string
	for name, r := range rg.rules {
		if closure[name] || !goRules[r.class] || r.class == "go_test" || helper[name] || r.class == "go_binary" && testProgram(name) {
			continue
		}
		for _, in := range r.inputs {
			if closure[in] && !product[in] {
				product[in] = true
				queue = append(queue, in)
			}
		}
	}
	for len(queue) > 0 {
		r := rg.rules[queue[0]]
		queue = queue[1:]
		for _, in := range r.inputs {
			if closure[in] && !product[in] {
				product[in] = true
				queue = append(queue, in)
			}
		}
	}
	out := map[string]bool{}
	for l := range closure {
		if r := rg.rules[l]; r != nil && r.class == "go_library" && !product[l] {
			out[l] = true
		}
	}
	return out
}

// programFiles gives a resolved program's counted files: for a Go program, the sources, embedded
// files and data of its go_binary and its CI-only libraries; for another, its sources and
// main-repository runfiles; for an alias whose actual is a select that the query flattened, the
// external labels it reaches.
func (rg *ruleGraph) programFiles(g *ciruns.Graph, name string, ciOnly map[string]bool) (files []string, external []string) {
	r := rg.rules[name]
	if r.class == "alias" {
		if actual := r.list("actual"); len(actual) == 1 {
			if _, ok := rg.rules[relLabel(pkgOf(name), actual[0])]; ok {
				return rg.programFiles(g, relLabel(pkgOf(name), actual[0]), ciOnly)
			}
		}
		for _, in := range r.inputs {
			if strings.HasPrefix(in, "//") {
				if _, ok := rg.rules[in]; ok {
					return rg.programFiles(g, in, ciOnly)
				}
			} else {
				external = append(external, in)
			}
		}
		return nil, external
	}
	seen := map[string]bool{}
	files = rg.sources(g, r, seen)
	if r.class == "go_binary" {
		for l := range rg.goClosure(name) {
			if ciOnly[l] {
				files = append(files, rg.sources(g, rg.rules[l], seen)...)
			}
		}
	}
	return dedupe(files), nil
}

// goListPackage is what `go list -deps -json` says of one package.
type goListPackage struct {
	Dir            string
	ImportPath     string
	Name           string
	Module         *struct{ Path, Dir string }
	GoFiles        []string
	CgoFiles       []string
	EmbedFiles     []string
	IgnoredGoFiles []string
	Imports        []string
	Deps           []string
	Standard       bool
}

// goList runs `go list -deps -json` of patterns in a directory of the working tree.
func goList(root, dir string, patterns ...string) ([]goListPackage, error) {
	cmd := exec.Command("go", append([]string{"list", "-e", "-deps", "-json"}, patterns...)...)
	cmd.Dir = filepath.Join(root, dir)
	cmd.Env = append(gitEnv(), "GOWORK=off", "GOFLAGS=-mod=mod")
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("go list -deps -json %s in %s: %v: %s", strings.Join(patterns, " "), dir, err, strings.TrimSpace(stderr.String()))
	}
	var pkgs []goListPackage
	dec := json.NewDecoder(bytes.NewReader(out))
	for dec.More() {
		var p goListPackage
		if err := dec.Decode(&p); err != nil {
			return nil, err
		}
		pkgs = append(pkgs, p)
	}
	return pkgs, nil
}

// goListFiles is a package's counted files as a go_library's srcs would hold them: its Go files,
// its embedded files, and those of its ignored files that a constraint holds for some platform.
func goListFiles(root string, p goListPackage, tags []string) []string {
	var out []string
	rel := func(name string) string {
		r, _ := filepath.Rel(root, filepath.Join(p.Dir, name))
		return filepath.ToSlash(r)
	}
	for _, f := range append(append(append([]string(nil), p.GoFiles...), p.CgoFiles...), p.EmbedFiles...) {
		out = append(out, rel(f))
	}
	for _, f := range p.IgnoredGoFiles {
		if !strings.HasSuffix(f, "_test.go") && heldOnSomePlatform(filepath.Join(p.Dir, f), tags) {
			out = append(out, rel(f))
		}
	}
	return out
}
