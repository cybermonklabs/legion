package ciruns

import (
	"path"
	"regexp"
	"strings"
)

var interpreters = map[string]bool{"bash": true, "sh": true, "zsh": true, "python": true, "python3": true, "node": true,
	"deno": true, "tsx": true, "ts-node": true, "source": true, ".": true, "perl": true, "ruby": true}

var bunBuiltin = map[string]bool{"build": true, "install": true, "i": true, "add": true, "remove": true, "rm": true,
	"update": true, "link": true, "unlink": true, "pm": true, "x": true, "test": true, "run": true, "create": true,
	"init": true, "upgrade": true, "outdated": true, "publish": true, "patch": true, "repl": true, "exec": true}

var (
	lifecycleInstall = []string{"preinstall", "install", "postinstall", "prepare"}
	lifecyclePack    = []string{"prepack", "prepare", "postpack"}
	wrapped          = map[string]bool{"bun": true, "bunx": true, "npx": true, "npm": true, "yarn": true, "pnpm": true, "go": true}
	wrappedSub       = map[string]bool{"run": true, "test": true, "x": true, "exec": true, "playwright": true, "run-script": true, "t": true}
	pwCLI            = regexp.MustCompile(`(^|/)(@playwright/test|playwright(-core)?)/cli\.js$`)
	cwdOpt           = regexp.MustCompile(`^--(cwd|prefix|dir)=(.+)$`)
)

// positional splits a package runner's directory option from its other words.
func positional(args []string) (string, []string) {
	cwd := ""
	var rest []string
	for i := 0; i < len(args); i++ {
		if m := cwdOpt.FindStringSubmatch(args[i]); m != nil {
			cwd = m[2]
		} else if (args[i] == "--cwd" || args[i] == "--prefix" || args[i] == "--dir" || args[i] == "-C") && i+1 < len(args) {
			cwd = args[i+1]
			i++
		} else {
			rest = append(rest, args[i])
		}
	}
	return cwd, rest
}

func nonOptions(args []string) []string {
	var out []string
	for _, a := range args {
		if !strings.HasPrefix(a, "-") {
			out = append(out, a)
		}
	}
	return out
}

func index(list []string, x string) int {
	for i, y := range list {
		if y == x {
			return i
		}
	}
	return -1
}

// argv follows one command: the files it runs, the test runners it starts and the programs it
// builds and runs.
func (w *Walk) argv(argv []string, f frame, s *shell) {
	if w.collect != nil {
		w.scanArgv(argv, f)
		return
	}
	dirs := append([]string{f.cwd, ""}, f.ctx...)
	found := len(w.Invocations)
	files := w.argvRuns(argv, f, dirs, s, 0)
	w.addFiles(argv, files, f, dirs)
	if w.Decide && len(files) > 0 && wraps(argv) {
		guessed := len(w.Invocations)
		w.addFiles(argv, w.wrapperRuns(argv[1:], f, dirs, s, 0), f, dirs)
		w.readThrough(found, guessed)
	}
}

// addFiles walks each file a command runs, with the words after the file as its arguments.
func (w *Walk) addFiles(argv, files []string, f frame, dirs []string) {
	for _, file := range files {
		at := len(argv) - 1
		for i, a := range argv {
			if w.resolveIn(a, dirs, f) == file {
				at = i
				break
			}
		}
		w.add(file, f, append([]string(nil), argv[at+1:]...))
	}
}

// readThrough drops each run of Invocations[guessed:], found in a command's arguments, that
// Invocations[found:guessed], the walk of the command and its own files, already holds with the
// values the decided reading gives it there. A run that walk does not give, as when a Python
// wrapper starts its arguments, stands.
func (w *Walk) readThrough(found, guessed int) {
	made := map[string]bool{}
	for _, inv := range w.Invocations[found:guessed] {
		made[inv.Runner+"\x00"+strings.Join(inv.Args, "\x00")] = true
	}
	kept := guessed
	for _, inv := range w.Invocations[guessed:] {
		if !made[inv.Runner+"\x00"+strings.Join(inv.Args, "\x00")] {
			w.Invocations[kept] = inv
			kept++
		}
	}
	w.Invocations = w.Invocations[:kept]
}

// wraps says whether a command's arguments may hold a runner that it starts: any command but a
// package runner, an interpreter, docker run, and the runners and printers that argvRuns reads.
func wraps(argv []string) bool {
	switch argv[0] {
	case "bun", "bunx", "npx", "npm", "yarn", "pnpm", "uv", "go", "xargs", "gotestsum", "playwright", "echo", "printf":
		return false
	case "docker":
		return len(argv) < 2 || argv[1] != "run"
	}
	return !interpreters[argv[0]]
}

// resolveIn is resolve, with a path inside a checkout that a step of the job made read against
// that checkout.
func (w *Walk) resolveIn(tok string, dirs []string, f frame) string {
	if f.job != nil {
		t := strings.TrimPrefix(strings.Trim(tok, `'"`), "./")
		for dir, ok := range f.job.checkouts {
			if strings.HasPrefix(t, dir+"/") {
				if ok != "" {
					return ""
				}
				return w.resolve(t[len(dir)+1:], []string{""})
			}
		}
	}
	return w.resolve(tok, dirs)
}

// foreign says whether a path lies inside a checkout or a clone of other code, and why.
func (w *Walk) foreign(tok string, f frame) string {
	if f.job == nil {
		return ""
	}
	t := strings.TrimPrefix(strings.Trim(tok, `'"`), "./")
	for dir, why := range f.job.checkouts {
		if why != "" && (strings.HasPrefix(t, dir+"/") || t == dir) {
			return why
		}
	}
	return ""
}

func (w *Walk) argvRuns(argv []string, f frame, dirs []string, s *shell, depth int) []string {
	cmd, args := argv[0], argv[1:]
	var got []string
	if why := w.foreign(cmd, f); why != "" {
		w.unresolved(f, cmd, why)
		return nil
	}
	if p := w.builtRun(cmd, f); p != nil {
		w.program(*p, f)
	}
	if strings.Contains(cmd, "/") {
		if file := w.resolveIn(cmd, dirs, f); file != "" && w.Runnable(file) {
			got = append(got, file)
		} else if file == "" && w.builtFromVariable(cmd) && hasExt(cmd, scriptExt) {
			got = append(got, w.variablePath(cmd, dirs, f, "a command's script path holds a variable", "")...)
		}
	}
	cluster := shellCluster(cmd, args)
	if (cmd == "bash" || cmd == "sh") && index(args, "-c") >= 0 && index(args, "-c")+1 < len(args) {
		w.code("bash", args[index(args, "-c")+1], f, "")
	} else if cluster >= 0 && cluster+1 < len(args) {
		w.code("bash", args[cluster+1], f, "-c")
	}
	inline := -1
	for i, a := range args {
		if a == "-" || a == "-c" || a == "-e" || a == "--eval" || a == "-m" || i == cluster {
			inline = i
			break
		}
	}
	head := args
	if inline >= 0 {
		head = args[:inline]
	}
	words := nonOptions(head)
	if cmd == "node" {
		var preloads []string
		words, preloads = nodeWords(head)
		for _, p := range preloads {
			if file := w.resolveIn(p, dirs, f); file != "" {
				got = append(got, file)
			}
		}
	}
	if interpreters[cmd] && len(words) > 0 {
		if why := w.foreign(words[0], f); why != "" {
			w.unresolved(f, words[0], why)
		} else if file := w.resolveIn(words[0], dirs, f); file != "" {
			got = append(got, file)
		} else if body, ok := s.files[words[0]]; ok {
			s.fed([]string{cmd}, body, f)
		} else if w.builtFromVariable(words[0]) {
			got = append(got, w.variablePath(words[0], dirs, f, "an interpreter's script path holds a variable", cmd)...)
		}
	}
	if inline >= 0 && inline+1 < len(args) && cmd != "bash" && cmd != "sh" && (pythons[cmd] || cmd == "node" || cmd == "bun") && (args[inline] == "-c" || args[inline] == "-e" || args[inline] == "--eval") {
		w.code(cmd, args[inline+1], f, "-c")
	}
	if cmd == "docker" && len(args) > 0 && args[0] == "run" {
		inner, wd := dockerCommand(args[1:])
		if len(inner) > 0 {
			here := f.cwd
			if wd != "" && !strings.HasPrefix(wd, "/") {
				here = norm("", wd)
			}
			g := f
			g.cwd = here
			got = append(got, w.argvRuns(inner, g, append([]string{here, ""}, dirs[2:]...), s, depth+1)...)
		}
		return got
	}
	if (cmd == "node" || cmd == "bun") && len(words) > 1 && pwCLI.MatchString(words[0]) && words[1] == "test" {
		rest := args[index(args, words[0])+1:]
		w.playwright(rest[index(rest, "test")+1:], f.cwd, f, argv)
		return got
	}
	switch {
	case cmd == "playwright" && len(words) > 0 && words[0] == "test":
		w.playwright(args[index(args, "test")+1:], f.cwd, f, argv)
	case (cmd == "bunx" || cmd == "npx") && len(args) > 1 && args[0] == "playwright" && args[1] == "test":
		w.playwright(args[2:], f.cwd, f, argv)
	case cmd == "gotestsum":
		got = append(got, w.gotestsum(args, f.cwd, f, argv, s)...)
	case cmd == "xargs":
		for _, a := range args {
			if a == "bun" || a == "bunx" || a == "npx" || a == "go" || a == "gotestsum" || a == "playwright" {
				w.unresolvedInvocation(a, f, f.cwd, argv, "xargs reads the runner's arguments from its input")
				break
			}
		}
	case cmd == "bazel":
		w.bazel(args, f)
	case cmd == "git" && len(args) > 0 && args[0] == "clone" && f.job != nil:
		if _, words := splitFlags(args[1:], cloneValued, nil); len(words) > 0 {
			dest := strings.TrimSuffix(path.Base(strings.TrimRight(words[0], "/")), ".git")
			if len(words) > 1 {
				dest = words[1]
			}
			f.job.checkouts[strings.TrimPrefix(strings.Trim(dest, `'"`), "./")] = "a clone of another repository, which the count cannot read"
		}
	case (cmd == "cp" || cmd == "install" || cmd == "mv") && len(args) >= 2 && f.job != nil:
		ops := nonOptions(args)
		if len(ops) == 2 {
			if p := w.builtRun(ops[0], f); p != nil {
				f.job.built[ops[1]] = *p
			}
		}
	}
	if cmd == "bun" || cmd == "bunx" || cmd == "npx" || cmd == "npm" || cmd == "yarn" || cmd == "pnpm" || cmd == "uv" || cmd == "go" {
		copt, rest := positional(args)
		here := f.cwd
		if copt != "" {
			here = norm(f.cwd, copt)
		}
		if here == "." {
			here = ""
		}
		words := nonOptions(rest)
		sub := ""
		if len(words) > 0 {
			sub = words[0]
		}
		pdir, ok := w.packageDir(here)
		switch {
		case cmd == "bun":
			switch {
			case sub == "run" && len(words) > 1:
				if file := w.resolve(words[1], []string{here, ""}); file != "" {
					got = append(got, file)
				} else {
					w.packageScript(pdir, ok, words[1], f.why+": bun run "+words[1], f, scriptArgs(rest, words[1]))
				}
			case sub == "test":
				w.bunTest(rest[index(rest, "test")+1:], here, f, argv)
			case sub == "x" && len(words) > 2 && words[1] == "playwright" && words[2] == "test":
				w.playwright(rest[index(rest, "playwright")+2:], here, f, argv)
			case (sub == "install" || sub == "i") && len(words) == 1:
				for _, n := range lifecycleInstall {
					w.packageScript(pdir, ok, n, f.why+": bun install", f, nil)
				}
			case sub == "pm" && len(words) > 1 && words[1] == "pack":
				for _, n := range lifecyclePack {
					w.packageScript(pdir, ok, n, f.why+": bun pm pack", f, nil)
				}
			case sub != "" && !bunBuiltin[sub]:
				if file := w.resolve(sub, []string{here, ""}); file != "" {
					got = append(got, file)
				} else if _, has := w.scripts(pdir)[sub]; ok && has {
					w.packageScript(pdir, ok, sub, f.why+": bun "+sub, f, scriptArgs(rest, sub))
				}
			}
		case cmd == "npm" || cmd == "pnpm" || cmd == "yarn":
			switch {
			case (sub == "run" || sub == "run-script") && len(words) > 1:
				extra := rest[index(rest, words[1])+1:]
				if len(extra) > 0 && extra[0] == "--" {
					extra = extra[1:]
				}
				w.packageScript(pdir, ok, words[1], f.why+": "+cmd+" run "+words[1], f, extra)
			case sub == "test" || sub == "t" || sub == "start":
				name := sub
				if sub == "t" {
					name = "test"
				}
				w.packageScript(pdir, ok, name, f.why+": "+cmd+" "+sub, f, nil)
			case (sub == "ci" || sub == "install" || sub == "i") && len(words) == 1:
				for _, n := range lifecycleInstall {
					w.packageScript(pdir, ok, n, f.why+": "+cmd+" "+sub, f, nil)
				}
			case sub == "pack":
				for _, n := range lifecyclePack {
					w.packageScript(pdir, ok, n, f.why+": "+cmd+" pack", f, nil)
				}
			case cmd != "npm" && sub != "" && ok:
				if _, has := w.scripts(pdir)[sub]; has {
					w.packageScript(pdir, ok, sub, f.why+": "+cmd+" "+sub, f, nil)
				}
			}
		case cmd == "uv" && sub == "run" && len(words) > 1:
			if file := w.resolve(words[1], []string{here, ""}); file != "" {
				got = append(got, file)
			}
		case cmd == "go" && sub == "run":
			got = append(got, w.goRun(rest[index(rest, "run")+1:], here, f)...)
		case cmd == "go" && sub == "build":
			w.goBuild(rest[index(rest, "build")+1:], here, f)
		case cmd == "go" && sub == "test":
			w.goTest(rest[index(rest, "test")+1:], here, f, argv, "go test")
		}
	} else if depth < 3 && wraps(argv) && (!w.Decide || depth != 0 || len(got) == 0) {
		// A decided walk reads the command's own files first; argv reads these words after them.
		got = append(got, w.wrapperRuns(args, f, dirs, s, depth)...)
	}
	return got
}

// wrapperRuns reads a command's arguments for a runner or a shell's -c code that it starts.
func (w *Walk) wrapperRuns(args []string, f frame, dirs []string, s *shell, depth int) []string {
	for i := 0; i+1 < len(args); i++ {
		if wrapped[args[i]] && wrappedSub[args[i+1]] {
			return w.argvRuns(args[i:], f, dirs, s, depth+1)
		}
		if shells[args[i]] && (args[i+1] == "-c" || shellCluster(args[i], args[i+1:]) == 0) && i+2 < len(args) {
			w.code("bash", args[i+2], f.with("-c", ""), "")
			return nil
		}
	}
	return nil
}

// shellCluster is the index of a word of a shell's arguments that joins its one-letter options
// with c, as -ec, which the shell reads as -e -c; -1 where there is none.
func shellCluster(cmd string, args []string) int {
	if !shells[cmd] {
		return -1
	}
	for i, a := range args {
		if len(a) > 2 && a[0] == '-' && strings.Contains(a, "c") && strings.Trim(a[1:], "abcefhiklmnprstuvxBCEHPT") == "" {
			return i
		}
		if !strings.HasPrefix(a, "-") {
			break
		}
	}
	return -1
}

// nodeValued are node's options whose value is a file node loads before the script.
var nodeValued = map[string]bool{"-r": true, "--require": true, "--import": true, "--loader": true, "--experimental-loader": true}

// nodeWords splits node's words before its inline code into the operands, the script first, and
// the files that its options load before the script; options end at the script.
func nodeWords(head []string) (words, preloads []string) {
	for i := 0; i < len(head); i++ {
		a := head[i]
		name, value, eq := strings.Cut(a, "=")
		switch {
		case !strings.HasPrefix(a, "-"):
			words = append(words, a)
		case len(words) > 0:
		case nodeValued[name] && eq:
			preloads = append(preloads, value)
		case nodeValued[a] && i+1 < len(head):
			i++
			preloads = append(preloads, head[i])
		}
	}
	return words, preloads
}

// scriptArgs gives the words after a package script's name that bun passes to the script: bun
// drops one -- right after the name.
func scriptArgs(rest []string, name string) []string {
	extra := rest[index(rest, name)+1:]
	if len(extra) > 0 && extra[0] == "--" {
		return extra[1:]
	}
	return extra
}

// code follows code given to a shell or an interpreter on its command line.
func (w *Walk) code(interp, text string, f frame, rule string) {
	if strings.Contains(text, "$") && variable.FindString(strings.TrimSpace(text)) == strings.TrimSpace(text) {
		w.unresolved(f, interp+" -c "+text, "code held in a variable the count cannot resolve")
		return
	}
	if rule != "" {
		f = f.with(rule, "")
	}
	if pythons[interp] {
		w.python("", text, f, nil)
		return
	}
	if interp == "node" || interp == "bun" {
		w.jsCode(text, f)
		return
	}
	if interp == "bash" || interp == "sh" {
		g := f
		g.ctx = nil
		w.Text(text, g)
	}
}

// dockerCommand gives the command that `docker run <args>` runs in its container and the
// container's working directory: the words after the image. A word before the image that is only a
// variable is a list of options.
func dockerCommand(args []string) ([]string, string) {
	valued := map[string]bool{"-v": true, "--volume": true, "-w": true, "--workdir": true, "-e": true, "--env": true,
		"--env-file": true, "-u": true, "--user": true, "--cpus": true, "-m": true, "--memory": true, "--memory-swap": true,
		"--network": true, "--net": true, "--ipc": true, "--name": true, "--entrypoint": true, "--mount": true,
		"--platform": true, "--add-host": true, "-p": true, "--publish": true, "-l": true, "--label": true,
		"--shm-size": true, "--gpus": true, "--tmpfs": true, "--cap-add": true, "--cap-drop": true,
		"--security-opt": true, "--ulimit": true, "--pull": true, "--pid": true, "--hostname": true, "-h": true,
		"--device": true, "--group-add": true, "--restart": true, "--log-driver": true, "--stop-timeout": true, "--cidfile": true}
	wd := ""
	for i := 0; i < len(args); i++ {
		a := args[i]
		if strings.HasPrefix(a, "-") {
			if name, v, eq := strings.Cut(a, "="); eq {
				if name == "-w" || name == "--workdir" {
					wd = v
				}
			} else if valued[a] && i+1 < len(args) {
				if a == "-w" || a == "--workdir" {
					wd = args[i+1]
				}
				i++
			}
			continue
		}
		if t := strings.Trim(a, `'"`); variable.FindString(t) == t && t != "" {
			continue
		}
		return args[i+1:], wd
	}
	return nil, wd
}

// bazel reads a Bazel command: a run of a label is a program, and a build of a label leaves a
// program that a later command may run.
func (w *Walk) bazel(args []string, f frame) {
	i := 0
	for i < len(args) && strings.HasPrefix(args[i], "-") {
		i++
	}
	if i >= len(args) {
		return
	}
	sub := args[i]
	var targets []string
	for _, a := range args[i+1:] {
		if a == "--" {
			break
		}
		if !strings.HasPrefix(a, "-") {
			targets = append(targets, a)
		}
	}
	switch sub {
	case "run":
		if len(targets) > 0 {
			w.program(Program{Kind: "bazel", Target: targets[0], Cwd: f.cwd}, f)
		}
	case "build":
		if f.job != nil {
			for _, t := range targets {
				f.job.built["bazel-build:"+t] = Program{Kind: "bazel", Target: t, Cwd: f.cwd}
			}
		}
	}
}

// builtRun is the program a command word runs where a step of the job built it.
func (w *Walk) builtRun(word string, f frame) *Program {
	if m := builtRe.FindStringSubmatch(word); m != nil {
		return &Program{Kind: m[1], Target: m[2], Cwd: f.cwd}
	}
	if f.job == nil {
		return nil
	}
	if p, ok := f.job.built[word]; ok {
		return &p
	}
	if p, ok := f.job.built[norm(f.cwd, word)]; ok {
		return &p
	}
	return nil
}

func (w *Walk) program(p Program, f frame) {
	p.Where, p.Why = f.where, f.why
	if f.rule != "" {
		p.Why = f.reason()
	}
	w.Programs = append(w.Programs, p)
}

// goPackage reads a Go package argument as a directory of the tree, "" for one outside it.
func (w *Walk) goPackage(arg, here string) string {
	if arg == "." || strings.HasPrefix(arg, "./") || strings.HasPrefix(arg, "../") {
		return dotted(norm(here, arg))
	}
	best, bestDir := "", ""
	for dir, mod := range w.goMods {
		if (arg == mod || strings.HasPrefix(arg, mod+"/")) && len(mod) > len(best) {
			best, bestDir = mod, dir
		}
	}
	if best == "" {
		return ""
	}
	return dotted(join(bestDir, strings.TrimPrefix(strings.TrimPrefix(arg, best), "/")))
}

var goValued = map[string]bool{"-run": true, "-skip": true, "-tags": true, "-timeout": true, "-p": true, "-parallel": true,
	"-count": true, "-exec": true, "-coverprofile": true, "-cpu": true, "-bench": true, "-benchtime": true, "-o": true,
	"-C": true, "-ldflags": true, "-gcflags": true, "-asmflags": true, "-mod": true, "-modfile": true, "-covermode": true,
	"-coverpkg": true, "-shuffle": true, "-outputdir": true, "-memprofile": true, "-cpuprofile": true,
	"-blockprofile": true, "-mutexprofile": true, "-trace": true, "-fuzz": true, "-fuzztime": true, "-list": true,
	"-vet": true, "-pkgdir": true, "-overlay": true, "-toolexec": true, "-benchmem": true}

var cloneValued = map[string]bool{"--depth": true, "-b": true, "--branch": true, "-o": true, "--origin": true,
	"--reference": true, "--reference-if-able": true, "--filter": true, "-j": true, "--jobs": true, "-c": true,
	"--config": true, "--template": true, "-u": true, "--upload-pack": true, "--separate-git-dir": true,
	"--shallow-since": true, "--shallow-exclude": true, "--server-option": true, "--bundle-uri": true}

func (w *Walk) goRun(args []string, here string, f frame) []string {
	vals, words := splitFlags(args, goValued, nil)
	if c := vals["-C"]; len(c) > 0 {
		here = norm(here, c[len(c)-1])
	}
	if len(words) == 0 {
		return nil
	}
	if strings.HasSuffix(words[0], ".go") {
		var got []string
		for _, word := range words {
			if file := w.resolve(word, []string{here, ""}); file != "" && strings.HasSuffix(file, ".go") {
				got = append(got, file)
			}
		}
		return got
	}
	if dir := w.goPackage(words[0], here); dir != "" {
		w.program(Program{Kind: "go", Target: dir, Cwd: here}, f)
	}
	return nil
}

func (w *Walk) goBuild(args []string, here string, f frame) {
	vals, words := splitFlags(args, goValued, nil)
	if c := vals["-C"]; len(c) > 0 {
		here = norm(here, c[len(c)-1])
	}
	if len(words) != 1 || f.job == nil || strings.Contains(words[0], "...") {
		return
	}
	dir := w.goPackage(words[0], here)
	if dir == "" {
		return
	}
	out := join(here, path.Base(dir))
	if dir == "." {
		out = join(here, path.Base(w.goMods[""]))
	}
	if o := vals["-o"]; len(o) > 0 {
		if o[len(o)-1] == "/dev/null" {
			return
		}
		out = norm(here, o[len(o)-1])
	}
	f.job.built[out] = Program{Kind: "go", Target: dir, Cwd: here}
}
