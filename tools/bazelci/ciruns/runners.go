package ciruns

import (
	"fmt"
	"path"
	"regexp"
	"strings"
)

// The test runners: the files a runner selects from its arguments are the product's tests, which
// the count leaves out, and each run is an invocation.

var (
	bunTestFile = regexp.MustCompile(`(\.|_)(test|spec)\.(c|m)?[jt]sx?$`)
	bunValued   = map[string]bool{"--timeout": true, "--preload": true, "-t": true, "--test-name-pattern": true,
		"--reporter": true, "--reporter-outfile": true, "--coverage-reporter": true, "--coverage-dir": true,
		"--rerun-each": true, "--path-ignore-patterns": true, "--max-concurrency": true, "--seed": true,
		"--retry": true, "--parallel": true}
	gotestsumValued = map[string]bool{"--format": true, "-f": true, "--jsonfile": true, "--junitfile": true,
		"--rerun-fails": true, "--packages": true, "--junitfile-testsuite-name": true,
		"--junitfile-testcase-classname": true, "--post-run-command": true, "--hide-summary": true,
		"--format-icons": true, "--rerun-fails-report": true, "--rerun-fails-max-failures": true, "--watch": true}
	pwValued = map[string]bool{"-c": true, "--config": true, "--project": true, "-g": true, "--grep": true,
		"--grep-invert": true, "--shard": true, "-j": true, "--workers": true, "--reporter": true, "--retries": true,
		"--timeout": true, "--repeat-each": true, "--max-failures": true, "--output": true, "--trace": true,
		"--tsconfig": true, "--global-timeout": true, "--ui-port": true, "--ui-host": true}
	pwTestDir   = regexp.MustCompile(`(?m)^  testDir:\s*["']([^"']+)["']`)
	pwTestMatch = regexp.MustCompile(`(?m)^  testMatch:\s*(/.*/[a-z]*|["'][^"']+["'])\s*,?\s*$`)
	pwDefault   = regexp.MustCompile(`\.(spec|test)\.(c|m)?[jt]sx?$`)
)

// splitFlags gives a runner's flag values and its positional words; words after a stop word are
// dropped.
func splitFlags(args []string, valued map[string]bool, stop map[string]bool) (map[string][]string, []string) {
	vals := map[string][]string{}
	var words []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		if stop[a] {
			break
		}
		if strings.HasPrefix(a, "-") {
			name, v, eq := strings.Cut(a, "=")
			switch {
			case eq:
				vals[name] = append(vals[name], v)
			case valued[name] && i+1 < len(args):
				vals[name] = append(vals[name], args[i+1])
				i++
			default:
				vals[name] = append(vals[name], "")
			}
		} else {
			words = append(words, a)
		}
	}
	return vals, words
}

func under(d, f string) bool {
	return d == "" || f == d || strings.HasPrefix(f, d+"/")
}

// holds says whether a word holds a value the walk cannot read: in a decided walk a variable name
// or a parameter after a $ or a hole, else any $ or hole.
func (w *Walk) holds(words []string) bool {
	for _, x := range words {
		if w.Decide && unread.MatchString(x) || !w.Decide && (strings.Contains(x, Hole) || strings.Contains(x, "$")) {
			return true
		}
	}
	return false
}

var envKept = regexp.MustCompile(`^(DISPATCH_E2E|PLAYWRIGHT|CI)`)

func (w *Walk) invocation(runner, cwd string, f frame, argv []string, files string) {
	env := map[string]string{}
	for k, v := range f.env {
		if envKept.MatchString(k) {
			env[k] = v
		}
	}
	w.Invocations = append(w.Invocations, Invocation{Runner: runner, Where: f.where, Cwd: dotted(cwd), Env: env,
		Args: append([]string(nil), argv...), Files: files, Why: f.why})
}

// unresolvedInvocation lists a run whose selection the walk cannot read; a decided walk marks it not
// followed.
func (w *Walk) unresolvedInvocation(runner string, f frame, cwd string, argv []string, reason string) {
	g := f
	g.env = nil
	w.invocation(runner, cwd, g, argv, "selection not read: "+reason)
	w.Invocations[len(w.Invocations)-1].NotFollowed = w.Decide
}

func (w *Walk) bunTest(args []string, here string, f frame, argv []string) {
	vals, words := splitFlags(args, bunValued, nil)
	if w.holds(words) {
		w.unresolvedInvocation("bun test", f, here, argv, "a path filter is a variable or a substitution")
		return
	}
	var pool []string
	for _, file := range w.g.Files {
		if under(here, file) && bunTestFile.MatchString(file) && !strings.Contains(file, "/node_modules/") {
			pool = append(pool, file)
		}
	}
	sel := map[string]bool{}
	for _, word := range words {
		p := norm(here, word)
		switch {
		case p != "" && w.g.Tracked[p]:
			sel[p] = true
		case p != "" && w.g.Dirs[p]:
			for _, file := range pool {
				if strings.HasPrefix(file, p+"/") {
					sel[file] = true
				}
			}
		default:
			s := strings.TrimPrefix(word, "./")
			for _, file := range pool {
				if strings.Contains(file, s) {
					sel[file] = true
				}
			}
		}
	}
	if len(words) == 0 {
		for _, file := range pool {
			sel[file] = true
		}
	}
	for _, g := range vals["--path-ignore-patterns"] {
		for file := range sel {
			rel := strings.TrimPrefix(strings.TrimPrefix(file, here), "/")
			if m, _ := path.Match(g, file); m {
				delete(sel, file)
			} else if m, _ := path.Match(g, rel); m {
				delete(sel, file)
			}
		}
	}
	w.invocation("bun test", here, f, argv, fmt.Sprintf("%d test files", len(sel)))
	for file := range sel {
		w.Selected[file] = true
	}
}

// goDirs gives the package directories that <base>/... matches: no testdata, vendor, _ or .
// directory, and no directory of another module.
func (w *Walk) goDirs(base string) []string {
	modOf := func(d string) string {
		for {
			if _, ok := w.goMods[d]; ok || d == "" {
				return d
			}
			d = dirOf(d)
		}
	}
	mod := modOf(base)
	var out []string
	for d := range w.goTests {
		if !under(base, d) {
			continue
		}
		rel := strings.Trim(strings.TrimPrefix(d, base), "/")
		skip := false
		for _, c := range strings.Split(rel, "/") {
			if c == "testdata" || c == "vendor" || strings.HasPrefix(c, "_") || strings.HasPrefix(c, ".") {
				skip = true
			}
		}
		if !skip && modOf(d) == mod {
			out = append(out, d)
		}
	}
	return out
}

func (w *Walk) goTest(args []string, here string, f frame, argv []string, runner string) {
	vals, words := splitFlags(args, goValued, map[string]bool{"-args": true})
	if c := vals["-C"]; len(c) > 0 {
		here = norm(here, c[len(c)-1])
	}
	if w.holds(words) {
		w.unresolvedInvocation(runner, f, here, argv, "a package argument is a variable or a substitution")
		return
	}
	if len(words) == 0 {
		words = []string{"."}
	}
	dirs := map[string]bool{}
	for _, word := range words {
		switch {
		case word == "..." || strings.HasSuffix(word, "/..."):
			base := strings.TrimSuffix(strings.TrimSuffix(word, "..."), "/")
			if base == "" {
				base = "."
			}
			b := w.goPackage(base, here)
			if b == "." {
				b = ""
			}
			for _, d := range w.goDirs(b) {
				dirs[d] = true
			}
		case strings.HasPrefix(word, "."):
			b := norm(here, word)
			if b == "." {
				b = ""
			}
			dirs[b] = true
		case strings.HasSuffix(word, ".go"):
			if q := norm(here, word); w.g.Tracked[q] {
				dirs[dirOf(q)] = true
			}
		default:
			if d := w.goPackage(word, here); d != "" {
				if d == "." {
					d = ""
				}
				dirs[d] = true
			}
		}
	}
	n := 0
	for d := range dirs {
		for _, file := range w.goTests[d] {
			w.Selected[file] = true
			n++
		}
	}
	w.invocation(runner, here, f, argv, fmt.Sprintf("%d test files in %d packages", n, len(dirs)))
	// The packages are read; which of their tests run is not, where a selecting value is unread.
	w.Invocations[len(w.Invocations)-1].NotFollowed = w.Decide && (w.holds(vals["-run"]) || w.holds(vals["-skip"]) || w.holds(vals["-tags"]))
}

func (w *Walk) gotestsum(args []string, here string, f frame, argv []string, s *shell) []string {
	if index(args, "--version") >= 0 || index(args, "--help") >= 0 {
		return nil
	}
	dash := index(args, "--")
	if index(args, "--raw-command") >= 0 && dash >= 0 {
		cmd := args[dash+1:]
		if len(cmd) == 0 || w.holds(cmd[:1]) {
			w.unresolvedInvocation("gotestsum", f, here, argv, "its raw command is a variable")
			return nil
		}
		return w.argvRuns(cmd, f, []string{here, ""}, s, 1)
	}
	head, tail := args, []string(nil)
	if dash >= 0 {
		head, tail = args[:dash], args[dash+1:]
	}
	vals, _ := splitFlags(head, gotestsumValued, nil)
	pk := strings.Fields(strings.Join(vals["--packages"], " "))
	target := append(tail, pk...)
	if len(target) == 0 {
		target = []string{"./..."}
	}
	w.goTest(target, here, f, argv, "gotestsum")
	return nil
}

func (w *Walk) playwright(args []string, here string, f frame, argv []string) {
	vals, words := splitFlags(args, pwValued, nil)
	cfg := append(vals["-c"], vals["--config"]...)
	c := ""
	if len(cfg) > 0 {
		c = w.resolve(cfg[len(cfg)-1], []string{here, ""})
	} else {
		for _, e := range []string{"ts", "js", "mjs", "cjs"} {
			if p := norm(here, "playwright.config."+e); w.g.Tracked[p] {
				c = p
				break
			}
		}
	}
	if c == "" || w.holds(words) || w.holds(cfg) || w.Decide && w.holds(args) {
		w.unresolvedInvocation("playwright test", f, here, argv, "no config file, or a variable argument")
		return
	}
	t := w.g.Text(c)
	body := t
	if i := strings.Index(t, "defineConfig("); i >= 0 {
		body = t[i:]
	}
	tdir := dirOf(c)
	if m := pwTestDir.FindStringSubmatch(body); m != nil {
		tdir = norm(dirOf(c), m[1])
	}
	match := pwDefault.MatchString
	if m := pwTestMatch.FindStringSubmatch(body); m != nil {
		if strings.HasPrefix(m[1], "/") {
			rx, err := regexp.Compile(m[1][1:strings.LastIndex(m[1], "/")])
			if err == nil {
				match = rx.MatchString
			}
		} else {
			glob := m[1][1 : len(m[1])-1]
			parts := strings.Split(glob, "/")
			match = func(file string) bool { ok, _ := path.Match(parts[len(parts)-1], path.Base(file)); return ok }
		}
	}
	sel := map[string]bool{}
	for _, file := range w.g.Files {
		if under(tdir, file) && match(file) && !strings.Contains(file, "/node_modules/") {
			sel[file] = true
		}
	}
	if len(words) > 0 {
		keep := map[string]bool{}
		for _, word := range words {
			if p := norm(here, word); p != "" && (w.g.Tracked[p] || w.g.Dirs[p]) {
				for file := range sel {
					if under(p, file) {
						keep[file] = true
					}
				}
				continue
			}
			rx, err := regexp.Compile(word)
			if err != nil {
				rx = regexp.MustCompile(regexp.QuoteMeta(word))
			}
			for file := range sel {
				if rx.MatchString(file) {
					keep[file] = true
				}
			}
		}
		sel = keep
	}
	w.invocation("playwright test", here, f, argv, fmt.Sprintf("%d spec files, config %s", len(sel), c))
	for file := range sel {
		w.Selected[file] = true
	}
}
