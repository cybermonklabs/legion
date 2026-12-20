package ciruns

import (
	"regexp"
	"strings"
)

var interpreters = map[string]bool{"bash": true, "sh": true, "zsh": true, "python": true, "python3": true, "node": true,
	"deno": true, "tsx": true, "ts-node": true, "source": true, ".": true, "perl": true, "ruby": true}

// inlineFlags are, for each interpreter other than a shell, the options whose value is code it
// runs; the walk reads no such code, so each use is listed for review.
var inlineFlags = map[string]map[string]bool{
	"python": {"-c": true}, "python3": {"-c": true},
	"node": {"-e": true, "--eval": true, "-p": true, "--print": true},
	"bun":  {"-e": true, "--eval": true, "-p": true, "--print": true},
	"deno": {"eval": true}, "perl": {"-e": true, "-E": true}, "ruby": {"-e": true},
}

// interpreterValued are interpreters' options that take a value, which is no script operand.
var interpreterValued = map[string]bool{"-W": true, "-X": true, "-r": true, "--require": true, "--import": true,
	"--loader": true}

// inlineFlag is the index of the option of args that gives cmd its code, -1 where there is none: a
// script operand before it is the program, and the option after it is its argument.
func inlineFlag(cmd string, args []string) int {
	flags := inlineFlags[cmd]
	for i := 0; i < len(args); i++ {
		switch a := args[i]; {
		case flags[a]:
			if i+1 < len(args) {
				return i
			}
			return -1
		case interpreterValued[a]:
			i++
		case !strings.HasPrefix(a, "-"):
			return -1
		}
	}
	return -1
}

// stdinCode says whether an interpreter given args reads its code from its standard input: its
// first operand is -, or it has none. The words after a - operand are that code's arguments.
func stdinCode(args []string) bool {
	for i := 0; i < len(args); i++ {
		switch a := args[i]; {
		case a == "-":
			return true
		case a == "--":
			return i+1 == len(args) || args[i+1] == "-"
		case interpreterValued[a]:
			i++
		case !strings.HasPrefix(a, "-"):
			return false
		}
	}
	return true
}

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

// argv follows one command: the files it runs and the test runners it starts. A run that the
// command's own files make is read through their text first; a run found in its arguments stands
// only where that text does not make it.
func (w *Walk) argv(argv []string, f frame, s *shell) {
	dirs := append([]string{f.cwd, ""}, f.ctx...)
	found := len(w.Invocations)
	files := w.argvRuns(argv, f, dirs, s, 0)
	w.addFiles(argv, files, f, dirs)
	if len(files) > 0 && wraps(argv) {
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
			if w.resolve(a, dirs) == file {
				at = i
				break
			}
		}
		w.add(file, f, append([]string(nil), argv[at+1:]...))
	}
}

// readThrough drops each run of Invocations[guessed:], found in a command's arguments, that
// Invocations[found:guessed], the walk of the command and its own files, already holds. A run that
// walk does not give, as when a Python wrapper starts its arguments, stands.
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

func (w *Walk) argvRuns(argv []string, f frame, dirs []string, s *shell, depth int) []string {
	cmd, args := argv[0], argv[1:]
	var got []string
	if strings.Contains(cmd, "/") {
		if file := w.resolve(cmd, dirs); file != "" && w.runnable(file) {
			got = append(got, file)
		} else if file == "" && builtFromVariable(cmd) && hasExt(cmd, scriptExt) {
			got = append(got, w.variablePath(cmd, dirs)...)
		}
	}
	cluster := shellCluster(cmd, args)
	if (cmd == "bash" || cmd == "sh") && index(args, "-c") >= 0 && index(args, "-c")+1 < len(args) {
		w.code(args[index(args, "-c")+1], f, s)
	} else if cluster >= 0 && cluster+1 < len(args) {
		w.code(args[cluster+1], f, s)
	}
	if i := inlineFlag(cmd, args); i >= 0 {
		w.review(append([]string{cmd}, args[:i+1]...), f, s.line)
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
			if file := w.resolve(p, dirs); file != "" {
				got = append(got, file)
			}
		}
	}
	if interpreters[cmd] && len(words) > 0 {
		if file := w.resolve(words[0], dirs); file != "" {
			got = append(got, file)
		} else if body, ok := s.files[words[0]]; ok {
			s.fed([]string{cmd}, body, f)
		} else if builtFromVariable(words[0]) {
			got = append(got, w.variablePath(words[0], dirs)...)
		}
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
	}
	if cmd == "bun" || cmd == "bunx" || cmd == "npx" || cmd == "npm" || cmd == "yarn" || cmd == "pnpm" || cmd == "go" {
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
		case cmd == "go" && sub == "test":
			w.goTest(rest[index(rest, "test")+1:], here, f, argv, "go test")
		}
	} else if depth < 3 && wraps(argv) && (depth != 0 || len(got) == 0) {
		// argv reads these words after the command's own files.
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
			w.code(args[i+2], f, s)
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

// code follows a shell's -c code, read as a script is read, as nested text of the statement that
// holds it; code that is only a variable the text does not fix is printed as not followed.
func (w *Walk) code(text string, f frame, s *shell) {
	if t := strings.TrimSpace(text); strings.Contains(t, "$") && variable.FindString(t) == t {
		w.unresolvedInvocation("bash -c", f, f.cwd, []string{"bash", "-c", text}, "code held in a variable ci-size cannot resolve")
		return
	}
	g := f
	g.ctx = nil
	g.line, g.nested = s.line, true
	w.Text(text, g)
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
