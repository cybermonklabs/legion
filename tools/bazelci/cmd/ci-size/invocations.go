package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path"
	"regexp"
	"strconv"
	"strings"

	"github.com/sjawhar/legion/tools/bazelci/ciruns"
)

// --invocations: each test-runner invocation that a step of a pull-request or merge-group workflow
// makes, and each that a test rule of ci-graph.sh's graph makes where it reaches
// //packages/dispatch:e2e_data, each read through the scripts it runs in their run order.

// listInvocations prints the invocations; it gives exit status 1 for a partial graph alone.
func listInvocations(g *ciruns.Graph, t tree, graphFile string, out *printer) (int, error) {
	if _, ok := t.(*gitTree); !ok {
		return 0, refuse("--invocations reads the tree of a git work tree, and this directory is none")
	}
	graph, err := chooseGraph(g, graphFile)
	if err != nil {
		return 0, err
	}
	printInvocations(out, append(stepInvocations(g), graph.targetInvocations(g)...))
	if graph != nil && graph.pattern != "//..." && graph.pattern != "none" {
		out.printf("PARTIAL-GRAPH\t%s\n", graph.pattern)
		return 1, nil
	}
	return 0, nil
}

var actionFile = regexp.MustCompile(`/action\.ya?ml$`)

// stepInvocations walks the steps of the workflows that run on pull requests and merge groups and
// of the workflows and actions they run, then each shell file under .github/ that a step names and
// their text did not run.
func stepInvocations(g *ciruns.Graph) []ciruns.Invocation {
	code, runs := map[string]bool{}, map[string]string{}
	for _, wf := range g.Workflows {
		if !g.IsPR(wf) {
			continue
		}
		code[wf] = true
		for f, src := range g.Runs(wf) {
			if _, ok := runs[f]; !ok {
				runs[f] = src
			}
		}
	}
	for f := range runs {
		if strings.HasPrefix(f, ".github/workflows/") && (strings.HasSuffix(f, ".yaml") || strings.HasSuffix(f, ".yml")) || actionFile.MatchString(f) {
			code[f] = true
		}
	}
	w := ciruns.NewWalk(g)
	for _, src := range sortedMap(code) {
		w.Steps(src)
	}
	for _, f := range sortedMap(runs) {
		if strings.HasPrefix(f, ".github/") && w.IsShell(f) && !w.Followed(f) {
			w.Add(f, "run by a step ("+runs[f]+")")
		}
	}
	return w.Invocations
}

func printInvocations(out *printer, invs []ciruns.Invocation) {
	seen := map[string]bool{}
	for _, inv := range invs {
		var env []string
		for _, k := range sortedMap(inv.Env) {
			env = append(env, k+"="+ciruns.Quote(inv.Env[k]))
		}
		var args []string
		for _, a := range inv.Args {
			args = append(args, ciruns.Quote(a))
		}
		key := fmt.Sprintf("%s\t%s\t%s\t%s\t%s\t%s", inv.Runner, inv.Where, inv.Cwd, strings.Join(env, " "), strings.Join(args, " "), inv.Files)
		// The same run, met both as a wrapper's command and through the wrapper's own text, is one
		// invocation; the first reason found stands.
		if !seen[key] {
			seen[key] = true
			tag := "invocation"
			switch {
			case inv.Review:
				tag = "REVIEW"
			case inv.NotFollowed:
				tag = "not-followed"
			}
			out.printf("%s\t%s\t%s\n", tag, key, inv.Why)
		}
	}
}

// targetInvocations follows the command of each test rule of the dump that reaches
// //packages/dispatch:e2e_data through its data, deps and filegroups' srcs. Each target has a walk of
// its own: the walk reads one script a bounded number of times, and every target runs the same
// wrapper scripts.
func (rg *ruleGraph) targetInvocations(g *ciruns.Graph) []ciruns.Invocation {
	if rg == nil {
		return nil
	}
	const data = "//packages/dispatch:e2e_data"
	reaches := map[string]bool{data: true}
	var queue = []string{data}
	for len(queue) > 0 {
		l := queue[0]
		queue = queue[1:]
		for _, d := range rg.dependents[l] {
			if !reaches[d] && strings.HasPrefix(d, "//") {
				reaches[d] = true
				queue = append(queue, d)
			}
		}
	}
	var out []ciruns.Invocation
	for _, name := range sortedMap(reaches) {
		r := rg.rules[name]
		if r == nil || !strings.HasSuffix(r.class, "_test") {
			continue
		}
		argv, dir := rg.testCommand(r)
		if len(argv) == 0 {
			continue
		}
		tw := ciruns.NewWalk(g)
		tw.Command(argv, dir, r.dict("env"), name, "test target "+name)
		out = append(out, tw.Invocations...)
	}
	return out
}

// testCommand is the command a test rule runs and its working directory: its first srcs file with
// its args, split into words and expanded as Bazel does; with-tools.sh's LEGION_WRAPPED_TEST and
// deadline.sh's program in their place; and checkout.sh's command run from its --in directory,
// and runner.sh's from its directory, since each runs its command in a tree that it makes or
// finds from the runfiles, which the walk cannot read.
func (rg *ruleGraph) testCommand(r *rule) ([]string, string) {
	pkg := pkgOf(r.name)
	srcs := r.list("srcs")
	if len(srcs) == 0 {
		return nil, ""
	}
	program := rg.runfile(pkg, srcs[0])
	var args []string
	for _, a := range r.list("args") {
		for _, w := range argWords(a) {
			args = append(args, rg.expand(pkg, w))
		}
	}
	if w := r.dict("env")["LEGION_WRAPPED_TEST"]; program == "bazel/tools/with-tools.sh" && w != "" {
		program = rg.expand(pkg, w)
	}
	if program == "bazel/sh/deadline.sh" && len(args) >= 2 {
		program, args = args[1], args[2:]
	}
	if program == "bazel/bun/runner.sh" {
		// <bun> <workspaces> <directory> [<option>...] -- <command>...
		if len(args) < 3 {
			return nil, ""
		}
		dir := path.Clean(args[2])
		if dir == "." {
			dir = ""
		}
		for i, a := range args[3:] {
			if a == "--" {
				return args[3+i+1:], dir
			}
		}
		return nil, ""
	}
	if program != "bazel/sh/checkout.sh" {
		return append([]string{program}, args...), ""
	}
	dir := ""
	if len(args) >= 2 && args[0] == "--in" {
		if dir = path.Clean(args[1]); dir == "." {
			dir = ""
		}
		args = args[2:]
	}
	if len(args) > 0 && args[0] == "--" {
		args = args[1:]
	}
	return args, dir
}

var makeVariable = regexp.MustCompile(`\$\$|\$\((rootpath|rlocationpath|location|execpath) ([^)]+)\)`)

// expand reads an attribute value as Bazel expands it: $$ is $, and a location form is its label's
// file, kept as written for a label of another repository.
func (rg *ruleGraph) expand(pkg, v string) string {
	return makeVariable.ReplaceAllStringFunc(v, func(m string) string {
		if m == "$$" {
			return "$"
		}
		if f := rg.runfile(pkg, makeVariable.FindStringSubmatch(m)[2]); f != "" {
			return f
		}
		return m
	})
}

// runfile is the file of the main repository that a label names as a runfile: an sh_binary's or
// sh_test's executable is its first srcs file. "" for a label of another repository.
func (rg *ruleGraph) runfile(pkg, l string) string {
	l = relLabel(pkg, strings.TrimSpace(l))
	if r := rg.rules[l]; r != nil && (r.class == "sh_binary" || r.class == "sh_test") {
		if srcs := r.list("srcs"); len(srcs) > 0 {
			return fileOf(relLabel(pkgOf(l), srcs[0]))
		}
	}
	return fileOf(l)
}

// shellWords splits a value into words as Bazel splits args (ShellUtils.tokenize): blanks separate
// words, quotes join them, a single quote keeps its text as written, and a backslash escapes the
// next character, inside double quotes only a " or a \.
func shellWords(s string) []string {
	var words []string
	var b strings.Builder
	word := false
	var quote byte
	for i := 0; i < len(s); i++ {
		ch := s[i]
		switch {
		case quote != 0 && ch == quote:
			quote = 0
		case quote == '"' && ch == '\\' && i+1 < len(s):
			i++
			if s[i] != '\\' && s[i] != '"' {
				b.WriteByte('\\')
			}
			b.WriteByte(s[i])
		case quote != 0:
			b.WriteByte(ch)
		case ch == '\'' || ch == '"':
			quote, word = ch, true
		case ch == ' ' || ch == '\t':
			if word {
				words = append(words, b.String())
				b.Reset()
				word = false
			}
		case ch == '\\' && i+1 < len(s):
			i++
			b.WriteByte(s[i])
			word = true
		default:
			b.WriteByte(ch)
			word = true
		}
	}
	if word {
		words = append(words, b.String())
	}
	return words
}

var placeholder = regexp.MustCompile("\x00[0-9]+\x00")

// argWords splits one args value into words as Bazel does, each location form whole and as
// written, so that a reader of the words can still take its label.
func argWords(v string) []string {
	var forms []string
	v = makeVariable.ReplaceAllStringFunc(v, func(m string) string {
		if m == "$$" {
			return m
		}
		forms = append(forms, m)
		return "\x00" + strconv.Itoa(len(forms)-1) + "\x00"
	})
	words := shellWords(v)
	for i, w := range words {
		words[i] = placeholder.ReplaceAllStringFunc(w, func(m string) string {
			n, _ := strconv.Atoi(m[1 : len(m)-1])
			return forms[n]
		})
	}
	return words
}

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
