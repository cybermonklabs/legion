package ciruns

import (
	"encoding/json"
	"path"
	"regexp"
	"sort"
	"strings"
)

// Hole stands for a GitHub expression or a command substitution whose value the text does not
// fix.
const Hole = "__HOLE__"

// Reached says why a file runs: Why by the rules of the reference count, else New, the rule that
// only this count follows (function, -c, heredoc, import, subprocess) with the chain of files
// that reached it.
type Reached struct {
	Why string
	New string
}

// Reason is the reason a file is listed with.
func (r *Reached) Reason() string {
	if r.Why != "" {
		return r.Why
	}
	return r.New
}

// Unresolved is a path that a command builds from a variable, or code that the count cannot read:
// in a step or a package script it fails the count; inside a script or a program it is not
// followed.
type Unresolved struct {
	Why, Path, Reason string
}

// InStep says whether the path is in a step's own text or a package script it runs.
func (u Unresolved) InStep() bool { return strings.HasPrefix(u.Why, "a step of") }

// Invocation is one test runner's run, with the files it selects described. NotFollowed marks a
// run of a decided walk whose selection holds a value the walk cannot read.
type Invocation struct {
	Runner, Where, Cwd string
	Env                map[string]string
	Args               []string
	Files, Why         string
	NotFollowed        bool
}

// Program is a compiled program that a step runs: a Bazel label (Kind "bazel") or a Go package
// directory (Kind "go"), with the working directory it was named from.
type Program struct {
	Kind, Target, Cwd, Where, Why string
}

// Job is what one job's steps leave for its later steps: programs that a step built, and the
// directories that a checkout or a clone filled.
type Job struct {
	built     map[string]Program
	checkouts map[string]string
	envSet    map[string]bool
}

// NewJob starts a job's state.
func NewJob() *Job {
	return &Job{built: map[string]Program{}, checkouts: map[string]string{}, envSet: map[string]bool{}}
}

// Walk follows what the commands of steps run.
type Walk struct {
	g           *Graph
	Found       map[string]*Reached
	Unresolved  map[Unresolved]bool
	Invocations []Invocation
	Selected    map[string]bool
	Programs    []Program
	// Python holds each Python file that runs as a program, with the search path it ran with.
	Python map[string]bool
	// Imported holds each tracked module of a Python, JavaScript or TypeScript program's import
	// closure.
	Imported map[string]bool
	// Listed are the variables that a listed third-party action sets for its own tools: a path
	// under one names no file unless the workflow also sets the variable.
	Listed   map[string]bool
	seen     map[string]bool
	walks    map[string]int
	pkgCache map[string]map[string]string
	goMods   map[string]string
	goTests  map[string][]string
	patterns map[string]*regexp.Regexp
	// collect, set only in the importer scan, takes the code that a shell file gives an
	// interpreter, and no file is followed.
	collect *[]inlineCode
	scanner *Walk
	// Decide reads shell text in its run order (decide.go), for the walks that list invocations; the
	// count's walk reads every branch.
	Decide bool
}

// NewWalk starts a walk over the graph's tree.
func NewWalk(g *Graph, listed map[string]bool) *Walk {
	w := &Walk{g: g, Found: map[string]*Reached{}, Unresolved: map[Unresolved]bool{}, Selected: map[string]bool{},
		Python: map[string]bool{}, Imported: map[string]bool{}, Listed: listed, seen: map[string]bool{}, walks: map[string]int{},
		pkgCache: map[string]map[string]string{}, goMods: map[string]string{}, goTests: map[string][]string{},
		patterns: map[string]*regexp.Regexp{}}
	modRe := regexp.MustCompile(`(?m)^module\s+(\S+)`)
	for _, f := range g.Files {
		if path.Base(f) == "go.mod" {
			if m := modRe.FindStringSubmatch(g.Text(f)); m != nil {
				w.goMods[dirOf(f)] = m[1]
			}
		}
		if strings.HasSuffix(f, "_test.go") {
			w.goTests[dirOf(f)] = append(w.goTests[dirOf(f)], f)
		}
	}
	return w
}

// frame is where a piece of text runs.
type frame struct {
	cwd   string
	ctx   []string
	why   string
	rule  string
	chain []string
	env   map[string]string
	args  []string
	self  string
	where string
	job   *Job
	depth int
	// ref is the reference count's reading of the command being followed, where the rule is
	// "variable".
	ref *refWords
}

// refWords are a command's words as the reference count reads them, those that hold a variable
// it does not read, with the directories that a path resolves against.
type refWords struct {
	words, dirs []string
}

func (f frame) here() string {
	if len(f.ctx) > 0 {
		return f.ctx[0]
	}
	return ""
}

func (f frame) with(rule string, file string) frame {
	f.rule = rule
	if file != "" {
		f.chain = append(append([]string(nil), f.chain...), path.Base(file))
	}
	return f
}

// frameFor is the frame a file runs in: under the rule "variable", a file that the reference
// count's wildcard rule reads the command's words as naming runs by the reference's rules.
func (w *Walk) frameFor(file string, f frame) frame {
	if f.rule == "variable" && f.ref != nil && w.namedByReference(f.ref, file) {
		f.rule = ""
	}
	f.ref = nil
	return f
}

func (w *Walk) namedByReference(r *refWords, file string) bool {
	for _, tok := range r.words {
		if !strings.Contains(tok, "$") && !strings.Contains(tok, Hole) {
			if w.resolve(tok, r.dirs) == file {
				return true
			}
			continue
		}
		rx := w.pattern(tok)
		if rx == nil {
			continue
		}
		for _, d := range r.dirs {
			switch {
			case d == "" && rx.MatchString(file):
				return true
			case d != "" && strings.HasPrefix(file, d+"/") && rx.MatchString(file[len(d)+1:]):
				return true
			}
		}
	}
	return false
}

func (f frame) reason() string {
	return f.rule + ": " + strings.Join(f.chain, " → ")
}

func dirOf(p string) string {
	if d := path.Dir(p); d != "." {
		return d
	}
	return ""
}

func join(dir, p string) string {
	if dir == "" {
		return path.Clean(p)
	}
	return path.Clean(dir + "/" + p)
}

// norm reads a path word against a directory, "" for an absolute path or one above the root.
func norm(dir, tok string) string {
	tok = strings.Trim(tok, `'"`)
	if strings.HasPrefix(tok, "/") || tok == "" {
		return ""
	}
	p := join(dir, tok)
	if p == ".." || strings.HasPrefix(p, "../") {
		return ""
	}
	return p
}

func (w *Walk) resolve(tok string, dirs []string) string {
	for _, d := range dirs {
		if p := norm(d, tok); p != "" && w.g.Tracked[p] {
			return p
		}
	}
	return ""
}

var scriptExt = []string{".sh", ".bash", ".py", ".jq", ".js", ".mjs", ".cjs", ".ts", ".tsx", ".awk"}

func hasExt(p string, exts []string) bool {
	for _, e := range exts {
		if strings.HasSuffix(p, e) {
			return true
		}
	}
	return false
}

func (w *Walk) firstLine(p string) string {
	t := w.g.Text(p)
	if len(t) > 200 {
		t = t[:200]
	}
	line, _, _ := strings.Cut(t, "\n")
	return line
}

// Runnable says whether a file can run by itself: a script extension, a #! line or mode 100755.
func (w *Walk) Runnable(p string) bool {
	return hasExt(p, scriptExt) || strings.HasPrefix(w.firstLine(p), "#!") || w.g.Modes[p] == "100755"
}

var shellLine = regexp.MustCompile(`\b(ba)?sh\b`)

// IsShell says whether a file is a shell script: a .sh or .bash name, or a #! line that names a
// shell.
func (w *Walk) IsShell(p string) bool {
	first := w.firstLine(p)
	return hasExt(p, []string{".sh", ".bash"}) || strings.HasPrefix(first, "#!") && shellLine.MatchString(first)
}

func (w *Walk) isPython(p string) bool {
	first := w.firstLine(p)
	return strings.HasSuffix(p, ".py") || strings.HasPrefix(first, "#!") && strings.Contains(first, "python")
}

func (w *Walk) packageDir(d string) (string, bool) {
	for {
		if w.g.Tracked[join(d, "package.json")] {
			return d, true
		}
		if d == "" {
			return "", false
		}
		d = dirOf(d)
	}
}

func (w *Walk) scripts(d string) map[string]string {
	if s, ok := w.pkgCache[d]; ok {
		return s
	}
	var pkg struct {
		Scripts map[string]any `json:"scripts"`
	}
	_ = json.Unmarshal([]byte(w.g.Text(join(d, "package.json"))), &pkg)
	out := map[string]string{}
	for k, v := range pkg.Scripts {
		if s, ok := v.(string); ok {
			out[k] = s
		}
	}
	w.pkgCache[d] = out
	return out
}

func (w *Walk) unresolved(f frame, p, reason string) {
	w.Unresolved[Unresolved{Why: f.why, Path: p, Reason: reason}] = true
}

var ghTest = regexp.MustCompile(`(\.test\.|_test\.|/testdata/|/fixtures?/)`)

// record records that a file runs, with the reason of the frame that runs it.
func (w *Walk) record(file string, f frame) bool {
	f = w.frameFor(file, f)
	if strings.Contains(file, "/node_modules/") {
		return false
	}
	r := w.Found[file]
	if r == nil {
		r = &Reached{}
		w.Found[file] = r
	}
	if f.rule == "" && r.Why == "" {
		r.Why = f.why
	} else if f.rule != "" && r.New == "" {
		r.New = f.reason()
	}
	return true
}

// add records that a file runs and follows it: a shell script in the caller's working directory,
// with the caller's environment and the arguments the caller gave it, and a Python, JavaScript or
// TypeScript program through its imports and the scripts it starts.
func (w *Walk) add(file string, f frame, args []string) {
	f = w.frameFor(file, f)
	if !w.record(file, f) {
		return
	}
	if strings.HasPrefix(file, ".github/") && ghTest.MatchString(file) {
		return
	}
	newRule := ""
	if f.rule != "" {
		newRule = "new"
	}
	key := strings.Join(append([]string{"script", file, f.cwd, newRule}, args...), "\x00")
	if w.seen[key] || w.walks[file+"\x00"+newRule] >= 8 {
		return
	}
	switch {
	case w.IsShell(file):
		w.seen[key] = true
		w.walks[file+"\x00"+newRule]++
		d := dirOf(file)
		pd, _ := w.packageDir(d)
		g := f
		g.ctx = []string{d, pd}
		g.why = "run by " + file
		g.chain = append(append([]string(nil), f.chain...), path.Base(file))
		g.args = args
		g.self = file
		w.Text(w.g.Text(file), g)
	case w.isPython(file):
		w.seen[key] = true
		w.walks[file+"\x00"+newRule]++
		w.python(file, w.g.Text(file), f, args)
	case IsJS(file):
		w.seen[key] = true
		w.walks[file+"\x00"+newRule]++
		w.javascript(file, f)
	}
}

func (w *Walk) packageScript(pdir string, ok bool, name, why string, f frame, extra []string) {
	if !ok {
		return
	}
	scripts := w.scripts(pdir)
	for _, n := range []string{"pre" + name, name, "post" + name} {
		body, has := scripts[n]
		key := "pkg\x00" + pdir + "\x00" + n
		if n == name {
			key += "\x00" + strings.Join(extra, "\x00")
		}
		if !has || w.seen[key] {
			continue
		}
		w.seen[key] = true
		if n == name && len(extra) > 0 {
			var q []string
			for _, a := range extra {
				q = append(q, Quote(a))
			}
			body += " " + strings.Join(q, " ")
		}
		dot := pdir
		if dot == "" {
			dot = "."
		}
		g := f
		g.cwd = pdir
		g.ctx = []string{pdir}
		g.why = why + " -> " + dot + "/package.json scripts." + n
		w.Text(body, g)
	}
}

// Quote writes a word for a shell, bare where it needs no quotes, and on one line: a newline or a
// tab is written in the $'...' form.
func Quote(s string) string {
	if s != "" && !strings.ContainsAny(s, " \t\n'\"\\$`|&;<>(){}*?[]#~") {
		return s
	}
	if strings.ContainsAny(s, "\n\t") {
		return "$'" + ansiC.Replace(s) + "'"
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

var ansiC = strings.NewReplacer(`\`, `\\`, `'`, `\'`, "\n", `\n`, "\t", `\t`)

var variable = regexp.MustCompile(`\$\{[^}]*\}|\$[A-Za-z_][A-Za-z0-9_]*|` + Hole)

// outside are the prefixes of a path outside the checkout: the runner's temporary directory, its
// tool cache and a home directory.
var outside = []string{"$RUNNER_TEMP", "${RUNNER_TEMP}", "$HOME", "${HOME}", "$TMPDIR", "${TMPDIR}", "/tmp/", "$RUNNER_TOOL_CACHE", "${RUNNER_TOOL_CACHE}", "~/"}

func isOutside(tok string) bool {
	tok = strings.Trim(tok, `'"`)
	for _, p := range outside {
		if strings.HasPrefix(tok, p) {
			return true
		}
	}
	return false
}

func (w *Walk) builtFromVariable(tok string) bool {
	return (strings.Contains(tok, "$") || strings.Contains(tok, Hole)) && !isOutside(tok) && !w.listedPath(tok)
}

// listedPath says whether a path lies under a variable that a listed third-party action sets for
// its own tools.
func (w *Walk) listedPath(tok string) bool {
	tok = strings.Trim(tok, `'"`)
	for name := range w.Listed {
		if strings.HasPrefix(tok, "$"+name) || strings.HasPrefix(tok, "${"+name+"}") {
			return true
		}
	}
	return false
}

// variablePath gives the tracked files that a path with variables can name, by wildcard; one
// that names none is unresolved.
func (w *Walk) variablePath(tok string, dirs []string, f frame, reason, cmd string) []string {
	tok = strings.Trim(tok, `'"`)
	hits := map[string]bool{}
	if rx := w.pattern(tok); rx != nil {
		seenDir := map[string]bool{}
		for _, d := range dirs {
			if seenDir[d] {
				continue
			}
			seenDir[d] = true
			for _, file := range w.g.Files {
				rel := ""
				switch {
				case d == "":
					rel = file
				case strings.HasPrefix(file, d+"/"):
					rel = file[len(d)+1:]
				default:
					continue
				}
				if rx.MatchString(rel) && !strings.Contains(file, "/node_modules/") {
					hits[file] = true
				}
			}
		}
	}
	if len(hits) == 0 {
		w.unresolved(f, strings.TrimSpace(cmd+" "+tok), reason)
	}
	return sortedSet(hits)
}

// pattern reads a path with variables as the paths it can name: each variable is a wildcard, a
// leading one any directory; nil for a path with no literal file name.
func (w *Walk) pattern(tok string) *regexp.Regexp {
	if rx, ok := w.patterns[tok]; ok {
		return rx
	}
	segs := strings.Split(tok, "/")
	last := segs[len(segs)-1]
	if last == "" || variable.FindString(last) == last {
		w.patterns[tok] = nil
		return nil
	}
	var b strings.Builder
	b.WriteString("^")
	for i, seg := range segs {
		if i == 0 && variable.FindString(seg) == seg {
			b.WriteString("(?:.*/)?")
			continue
		}
		lits := variable.Split(seg, -1)
		for j, l := range lits {
			if j > 0 {
				b.WriteString("[^/]*")
			}
			b.WriteString(regexp.QuoteMeta(l))
		}
		if i < len(segs)-1 {
			b.WriteString("/")
		}
	}
	b.WriteString("$")
	rx := regexp.MustCompile(b.String())
	w.patterns[tok] = rx
	return rx
}

func sortedSet(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
