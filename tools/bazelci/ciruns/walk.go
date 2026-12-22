package ciruns

import (
	"encoding/json"
	"path"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// Hole stands for a GitHub expression or a command substitution whose value the text does not
// fix.
const Hole = "__HOLE__"

// Invocation is one test runner's run, with the files it selects described. NotFollowed marks a
// run whose selection holds a value the walk cannot read; Review marks text the walk does not
// read: inline code that an interpreter other than a shell runs, or shell text that does not parse.
type Invocation struct {
	Runner, Where, Cwd  string
	Env                 map[string]string
	Args                []string
	Files, Why          string
	NotFollowed, Review bool
}

// Walk follows what the commands of steps run, reading shell text in its run order (decide.go),
// and lists the test runners' invocations they make.
type Walk struct {
	g           *Graph
	Invocations []Invocation
	seen        map[string]bool
	walks       map[string]int
	pkgCache    map[string]map[string]string
	goMods      map[string]string
	goTests     map[string][]string
	patterns    map[string]*regexp.Regexp
}

// NewWalk starts a walk over the graph's tree.
func NewWalk(g *Graph) *Walk {
	w := &Walk{g: g, seen: map[string]bool{}, walks: map[string]int{}, pkgCache: map[string]map[string]string{},
		goMods: map[string]string{}, goTests: map[string][]string{}, patterns: map[string]*regexp.Regexp{}}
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

// frame is where a piece of text runs. file holds the text, and line is the file's line of the
// text's first line; in nested text, such as a -c string, a heredoc or a package script, line is
// that of the statement that holds it, and every statement reports it.
type frame struct {
	cwd    string
	ctx    []string
	why    string
	env    map[string]string
	args   []string
	self   string
	where  string
	depth  int
	file   string
	line   int
	nested bool
}

func (f frame) here() string {
	if len(f.ctx) > 0 {
		return f.ctx[0]
	}
	return ""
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

// runnable says whether a file can run by itself: a script extension, a #! line or mode 100755.
func (w *Walk) runnable(p string) bool {
	return hasExt(p, scriptExt) || strings.HasPrefix(w.firstLine(p), "#!") || w.g.Modes[p] == "100755"
}

var shellLine = regexp.MustCompile(`\b(ba)?sh\b`)

// IsShell says whether a file is a shell script: a .sh or .bash name, or a #! line that names a
// shell.
func (w *Walk) IsShell(p string) bool {
	first := w.firstLine(p)
	return hasExt(p, []string{".sh", ".bash"}) || strings.HasPrefix(first, "#!") && shellLine.MatchString(first)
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

var ghTest = regexp.MustCompile(`(\.test\.|_test\.|/testdata/|/fixtures?/)`)

// add follows a file that a command runs where it is a shell script: in the caller's working
// directory, with the caller's environment and the arguments the caller gave it. A test under
// .github/ is a test's own, and each script is read at most 8 times.
func (w *Walk) add(file string, f frame, args []string) {
	if strings.Contains(file, "/node_modules/") || strings.HasPrefix(file, ".github/") && ghTest.MatchString(file) || !w.IsShell(file) {
		return
	}
	key := strings.Join(append([]string{"script", file, f.cwd}, args...), "\x00")
	if w.seen[key] || w.walks[file] >= 8 {
		return
	}
	w.seen[key] = true
	w.walks[file]++
	d := dirOf(file)
	pd, _ := w.packageDir(d)
	g := f
	g.ctx = []string{d, pd}
	g.why = "run by " + file
	g.args = args
	g.self = file
	g.file, g.line, g.nested = file, 1, false
	w.Text(w.g.Text(file), g)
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
		g.file = join(pdir, "package.json")
		g.line, g.nested = lineOf(w.g.Text(g.file), `"`+n+`"`), true
		w.Text(body, g)
	}
}

// lineOf is the line of text on which needle first appears, 0 where it does not.
func lineOf(text, needle string) int {
	at := strings.Index(text, needle)
	if at < 0 {
		return 0
	}
	return strings.Count(text[:at], "\n") + 1
}

// review lists inline code that an interpreter other than a shell runs, which the walk does not
// read, with the file and line that hold it.
func (w *Walk) review(words []string, f frame, line int) {
	at := f.file
	if line > 0 {
		at += ":" + strconv.Itoa(line)
	}
	w.Invocations = append(w.Invocations, Invocation{Runner: words[0], Where: f.where, Cwd: dotted(f.cwd),
		Args: append([]string(nil), words...), Files: "inline code not followed: " + at, Why: f.why, Review: true})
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

func builtFromVariable(tok string) bool {
	return (strings.Contains(tok, "$") || strings.Contains(tok, Hole)) && !isOutside(tok)
}

// variablePath gives the tracked files that a path with variables can name, by wildcard.
func (w *Walk) variablePath(tok string, dirs []string) []string {
	tok = strings.Trim(tok, `'"`)
	rx := w.pattern(tok)
	if rx == nil {
		return nil
	}
	hits := map[string]bool{}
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
