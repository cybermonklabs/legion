// Package ciruns reads what the workflows of a repository tree run: the workflows, the workflows
// they call and the local actions they use, each parsed once, and the test runners that their
// steps start, through the scripts the steps run.
//
// A workflow runs (1) each workflow that one of its jobs calls, (2) each file of each local action
// that its step text uses, (3) each tracked file whose repository path its step text names and
// each file under .github/ whose file name it names as a whole word, (4) each file that a command
// of a step's `run` runs, through interpreters, package scripts, wrappers, shell functions, -c
// strings and heredocs, and (5) each file that such a file runs by the same rules. Graph.Runs
// gives items 1 to 3; a Walk follows items 4 and 5 to the test runners they start.
package ciruns

import (
	"path"
	"regexp"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"
)

// File is one tracked file: its path from the repository root and its git mode (100644, 100755,
// 120000).
type File struct {
	Path string
	Mode string
}

// Tree lists the tracked files of one tree and reads a file's bytes on demand.
type Tree interface {
	Files() []File
	Read(path string) ([]byte, error)
}

// Graph is the tree with its workflows and actions parsed once.
type Graph struct {
	tree    Tree
	Files   []string
	Tracked map[string]bool
	Modes   map[string]string
	Dirs    map[string]bool
	texts   map[string]string
	docs    map[string]map[string]any
	gh      []string
	byName  map[string][]string
	// Workflows are the files under .github/workflows/ that end .yaml or .yml.
	Workflows []string
}

var generic = map[string]bool{"BUILD": true, "BUILD.bazel": true, "action.yml": true, "action.yaml": true, "README.md": true}

// NewGraph indexes the tree's files.
func NewGraph(tree Tree) *Graph {
	g := &Graph{tree: tree, Tracked: map[string]bool{}, Modes: map[string]string{}, Dirs: map[string]bool{},
		texts: map[string]string{}, docs: map[string]map[string]any{}, byName: map[string][]string{}}
	for _, f := range tree.Files() {
		g.Files = append(g.Files, f.Path)
		g.Tracked[f.Path] = true
		g.Modes[f.Path] = f.Mode
		for d := path.Dir(f.Path); d != "." && !g.Dirs[d]; d = path.Dir(d) {
			g.Dirs[d] = true
		}
		if strings.HasPrefix(f.Path, ".github/") {
			g.gh = append(g.gh, f.Path)
			if strings.HasPrefix(f.Path, ".github/workflows/") {
				if strings.HasSuffix(f.Path, ".yaml") || strings.HasSuffix(f.Path, ".yml") {
					g.Workflows = append(g.Workflows, f.Path)
				}
			} else if base := path.Base(f.Path); !generic[base] {
				g.byName[base] = append(g.byName[base], f.Path)
			}
		}
	}
	sort.Strings(g.Files)
	sort.Strings(g.Workflows)
	return g
}

// Text is a tracked file's contents, "" when it cannot be read.
func (g *Graph) Text(p string) string {
	if t, ok := g.texts[p]; ok {
		return t
	}
	data, _ := g.tree.Read(p)
	g.texts[p] = string(data)
	return g.texts[p]
}

// Doc is a workflow's or an action's parsed YAML, empty when it does not parse.
func (g *Graph) Doc(p string) map[string]any {
	if d, ok := g.docs[p]; ok {
		return d
	}
	var d map[string]any
	if yaml.Unmarshal([]byte(g.Text(p)), &d) != nil || d == nil {
		d = map[string]any{}
	}
	g.docs[p] = d
	return d
}

// runLines gives, for each job of a workflow ("" for an action's steps), the file line on which
// each step's run text starts, by step index; 0 for a step with no run text.
func (g *Graph) runLines(p string) map[string][]int {
	out := map[string][]int{}
	var root yaml.Node
	if yaml.Unmarshal([]byte(g.Text(p)), &root) != nil || len(root.Content) == 0 {
		return out
	}
	steps := func(seq *yaml.Node) []int {
		if seq == nil || seq.Kind != yaml.SequenceNode {
			return nil
		}
		lines := make([]int, len(seq.Content))
		for i, step := range seq.Content {
			if run := mapValue(step, "run"); run != nil && run.Kind == yaml.ScalarNode {
				lines[i] = run.Line
				// A block scalar's text starts on the line after its | or >.
				if run.Style&(yaml.LiteralStyle|yaml.FoldedStyle) != 0 {
					lines[i]++
				}
			}
		}
		return lines
	}
	doc := root.Content[0]
	out[""] = steps(mapValue(mapValue(doc, "runs"), "steps"))
	if jobs := mapValue(doc, "jobs"); jobs != nil && jobs.Kind == yaml.MappingNode {
		for i := 0; i+1 < len(jobs.Content); i += 2 {
			out[jobs.Content[i].Value] = steps(mapValue(jobs.Content[i+1], "steps"))
		}
	}
	return out
}

func mapValue(n *yaml.Node, key string) *yaml.Node {
	if n == nil || n.Kind != yaml.MappingNode {
		return nil
	}
	for i := 0; i+1 < len(n.Content); i += 2 {
		if n.Content[i].Value == key {
			return n.Content[i+1]
		}
	}
	return nil
}

// Map and List read a YAML value as a mapping or a sequence, nil for anything else.
func Map(v any) map[string]any {
	m, _ := v.(map[string]any)
	return m
}

func List(v any) []any {
	l, _ := v.([]any)
	return l
}

// Str is a YAML scalar as a string ("" for a mapping, a sequence or null).
func Str(v any) string {
	switch v := v.(type) {
	case string:
		return v
	case bool, int, float64:
		return strings.TrimSpace(yamlScalar(v))
	}
	return ""
}

func yamlScalar(v any) string {
	out, _ := yaml.Marshal(v)
	return string(out)
}

// Events are the triggers of a workflow's `on:`.
func (g *Graph) Events(wf string) []string {
	var out []string
	switch on := g.Doc(wf)["on"].(type) {
	case string:
		out = []string{on}
	case []any:
		for _, e := range on {
			out = append(out, Str(e))
		}
	case map[string]any:
		out = append(out, orderedKeys(g.Text(wf), "on", on)...)
	}
	return out
}

// orderedKeys gives a mapping's keys in the file's order where the mapping is a top-level key of
// the text, else sorted.
func orderedKeys(text, key string, m map[string]any) []string {
	var node yaml.Node
	if yaml.Unmarshal([]byte(text), &node) == nil && len(node.Content) == 1 {
		top := node.Content[0]
		for i := 0; i+1 < len(top.Content); i += 2 {
			if top.Content[i].Value == key && top.Content[i+1].Kind == yaml.MappingNode {
				var keys []string
				for j := 0; j < len(top.Content[i+1].Content); j += 2 {
					keys = append(keys, top.Content[i+1].Content[j].Value)
				}
				return keys
			}
		}
	}
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// PREvents are the triggers that make a pull-request or merge-group workflow.
var PREvents = map[string]bool{"pull_request": true, "pull_request_target": true, "pull_request_review": true, "merge_group": true}

// IsPR says whether a workflow runs on a pull request or a merge group.
func (g *Graph) IsPR(wf string) bool {
	for _, e := range g.Events(wf) {
		if PREvents[e] {
			return true
		}
	}
	return false
}

func strings1(node any, out *[]string) {
	switch v := node.(type) {
	case string:
		*out = append(*out, v)
	case bool, int, float64:
		*out = append(*out, Str(v))
	case map[string]any:
		keys := make([]string, 0, len(v))
		for k := range v {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			strings1(v[k], out)
		}
	case []any:
		for _, x := range v {
			strings1(x, out)
		}
	}
}

var (
	wordRe   = regexp.MustCompile(`[A-Za-z0-9_.\-]+`)
	tokenRe  = regexp.MustCompile(`[A-Za-z0-9_.\-/]+`)
	actionRe = regexp.MustCompile(`\./([A-Za-z0-9_./\-]+)`)
	prefixes = []string{"./", "/", "GITHUB_WORKSPACE/", "github.workspace/"}
)

func stepText(steps any, out *[]string, defaultWD string) {
	for _, s := range List(steps) {
		step := Map(s)
		if step == nil {
			continue
		}
		for _, k := range []string{"uses", "run", "with", "env", "working-directory"} {
			strings1(step[k], out)
		}
		wd := Str(step["working-directory"])
		if wd == "" {
			wd = defaultWD
		}
		run, isRun := step["run"].(string)
		if wd != "" && isRun && !strings.Contains(wd, "${{") {
			var joined []string
			for _, t := range tokenRe.FindAllString(run, -1) {
				if !strings.HasPrefix(t, "/") {
					joined = append(joined, normpath(wd+"/"+t))
				}
			}
			*out = append(*out, strings.Join(joined, " "))
		}
	}
}

func (g *Graph) pathsIn(t string) []string {
	var got []string
	seen := map[string]bool{}
	for _, tok := range tokenRe.FindAllString(t, -1) {
		cand := tok
		for changed := true; changed; {
			changed = false
			for _, p := range prefixes {
				if strings.HasPrefix(cand, p) {
					cand, changed = cand[len(p):], true
				}
			}
		}
		if g.Tracked[cand] && !seen[cand] {
			seen[cand] = true
			got = append(got, cand)
		}
	}
	return got
}

// Runs gives each file that workflow root runs by items 1 to 3, with the workflow or action file
// whose text first named it.
func (g *Graph) Runs(root string) map[string]string {
	got := map[string]string{}
	queue := []string{root}
	actions := map[string]bool{}
	for len(queue) > 0 {
		w := queue[len(queue)-1]
		queue = queue[:len(queue)-1]
		var out []string
		called := map[string]bool{}
		d := g.Doc(w)
		isAction := strings.HasPrefix(w, ".github/actions/")
		if isAction {
			stepText(Map(d["runs"])["steps"], &out, "")
		} else {
			for _, name := range sortedKeys(Map(d["jobs"])) {
				job := Map(Map(d["jobs"])[name])
				if job == nil {
					continue
				}
				if u, ok := job["uses"].(string); ok && strings.HasPrefix(u, "./.github/workflows/") {
					called[strings.SplitN(u[2:], "@", 2)[0]] = true
				}
				strings1(job["with"], &out)
				strings1(job["env"], &out)
				stepText(job["steps"], &out, Str(Map(Map(job["defaults"])["run"])["working-directory"]))
			}
		}
		t := strings.Join(out, "\n")
		how := "step"
		if isAction {
			how = "action"
		}
		type hit struct{ path, how string }
		var found []hit
		for _, p := range g.pathsIn(t) {
			if !strings.HasPrefix(p, ".github/workflows/") {
				found = append(found, hit{p, how})
			}
		}
		for c := range called {
			if g.Tracked[c] {
				found = append(found, hit{c, "called"})
			}
		}
		words := map[string]bool{}
		for _, word := range wordRe.FindAllString(t, -1) {
			words[word] = true
		}
		for word := range words {
			for _, x := range g.byName[word] {
				found = append(found, hit{x, how})
			}
		}
		for _, m := range actionRe.FindAllStringSubmatch(t, -1) {
			dir := strings.TrimRight(m[1], "/")
			for _, a := range []string{"action.yml", "action.yaml"} {
				if g.Tracked[dir+"/"+a] {
					for _, x := range g.gh {
						if strings.HasPrefix(x, dir+"/") {
							found = append(found, hit{x, "uses-action"})
						}
					}
					if !actions[dir] {
						actions[dir] = true
						queue = append(queue, dir+"/"+a)
					}
				}
			}
		}
		sort.Slice(found, func(i, j int) bool {
			if found[i].path != found[j].path {
				return found[i].path < found[j].path
			}
			return found[i].how < found[j].how
		})
		for _, h := range found {
			if h.path == root {
				continue
			}
			if _, ok := got[h.path]; !ok {
				got[h.path] = w
				if h.how == "called" {
					queue = append(queue, h.path)
				}
			}
		}
	}
	return got
}

func sortedKeys(m map[string]any) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// normpath is Python's os.path.normpath for a relative path: "" and "." are ".", and a leading
// ".." stays.
func normpath(p string) string {
	if p == "" {
		return "."
	}
	return path.Clean(p)
}
