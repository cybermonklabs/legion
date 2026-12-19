package ciruns

import (
	"path"
	"strings"
)

// The Python reader: a scanner at the level of tokens, which skips strings and comments and joins
// bracketed and backslash-continued lines, so a multi-line `from x import (...)` reads whole.

type pyTok struct {
	kind byte // n name, s string, o operator, d number
	text string
}

type pyLine struct {
	indent int
	toks   []pyTok
}

func pyLines(src string) []pyLine {
	var lines []pyLine
	var cur []pyTok
	depth, indent, atStart := 0, 0, true
	flush := func() {
		if len(cur) > 0 {
			lines = append(lines, pyLine{indent, cur})
		}
		cur, atStart, indent = nil, true, 0
	}
	for i := 0; i < len(src); {
		c := src[i]
		switch {
		case c == '\n':
			i++
			if depth == 0 {
				flush()
			}
		case c == '\\' && i+1 < len(src) && src[i+1] == '\n':
			i += 2
		case c == ' ' || c == '\t' || c == '\r':
			if atStart && len(cur) == 0 {
				indent++
			}
			i++
		case c == '#':
			for i < len(src) && src[i] != '\n' {
				i++
			}
		case isNameStart(c):
			j := i
			for j < len(src) && (isNameStart(src[j]) || src[j] >= '0' && src[j] <= '9') {
				j++
			}
			word := src[i:j]
			if j < len(src) && (src[j] == '"' || src[j] == '\'') && len(word) <= 2 && strings.Trim(strings.ToLower(word), "rbfu") == "" {
				val, end := pyString(src, j)
				cur = append(cur, pyTok{'s', val})
				i = end
			} else {
				cur = append(cur, pyTok{'n', word})
				i = j
			}
			atStart = false
		case c == '"' || c == '\'':
			val, end := pyString(src, i)
			cur = append(cur, pyTok{'s', val})
			i = end
			atStart = false
		case c >= '0' && c <= '9':
			j := i
			for j < len(src) && (src[j] >= '0' && src[j] <= '9' || src[j] == '.' || src[j] == '_') {
				j++
			}
			cur = append(cur, pyTok{'d', src[i:j]})
			i = j
			atStart = false
		default:
			switch c {
			case '(', '[', '{':
				depth++
			case ')', ']', '}':
				if depth > 0 {
					depth--
				}
			}
			if c == ';' && depth == 0 {
				saved := indent
				flush()
				indent, atStart = saved, false
			} else {
				cur = append(cur, pyTok{'o', string(c)})
				atStart = false
			}
			i++
		}
	}
	flush()
	return lines
}

func isNameStart(c byte) bool {
	return c == '_' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z'
}

func pyString(src string, i int) (string, int) {
	q := src[i]
	if strings.HasPrefix(src[i:], strings.Repeat(string(q), 3)) {
		end := strings.Index(src[i+3:], strings.Repeat(string(q), 3))
		if end < 0 {
			return src[i+3:], len(src)
		}
		return src[i+3 : i+3+end], i + 6 + end
	}
	var b strings.Builder
	j := i + 1
	for j < len(src) && src[j] != q && src[j] != '\n' {
		if src[j] == '\\' && j+1 < len(src) {
			j++
		}
		b.WriteByte(src[j])
		j++
	}
	return b.String(), j + 1
}

// pyModule is what one Python file says about its imports and the programs it starts.
type pyModule struct {
	imports  []pyImport
	paths    []pyPath
	unread   []string
	computed []string
	starts   [][]string
}

type pyImport struct {
	level int
	name  string
	names []string
}

type pyPath struct {
	first bool
	dirs  []string
}

// readPython reads a file's imports, its sys.path entries (evaluated against the file's own path
// and the working directory), its computed imports and the literal commands it passes to
// subprocess, exec or spawn.
func readPython(src, file, cwd string) pyModule {
	var m pyModule
	bound := map[string]string{}
	for _, line := range pyLines(src) {
		t := line.toks
		text := func() string {
			var parts []string
			for _, x := range t {
				parts = append(parts, x.text)
			}
			return strings.Join(parts, "")
		}
		switch {
		case t[0].text == "import" && t[0].kind == 'n':
			for _, item := range splitOn(t[1:], ",") {
				if name := dotted2(item); name != "" {
					m.imports = append(m.imports, pyImport{name: name})
				}
			}
		case t[0].text == "from" && t[0].kind == 'n':
			at := indexTok(t, "import")
			if at < 0 {
				continue
			}
			level := 0
			for _, x := range t[1:at] {
				if x.text == "." {
					level++
				}
			}
			names := t[at+1:]
			if len(names) > 0 && names[0].text == "(" {
				names = inner(names)
			}
			var list []string
			for _, item := range splitOn(names, ",") {
				if len(item) > 0 && item[0].kind == 'n' {
					list = append(list, item[0].text)
				}
			}
			m.imports = append(m.imports, pyImport{level: level, name: dotted2(t[1:at]), names: list})
		}
		joined := text()
		switch {
		case strings.HasPrefix(joined, "sys.path.insert(") || strings.HasPrefix(joined, "sys.path.append(") ||
			strings.HasPrefix(joined, "sys.path.extend(") || strings.HasPrefix(joined, "sys.path[:0]=") ||
			strings.HasPrefix(joined, "sys.path[0:0]="):
			args := t[5:]
			first := strings.HasPrefix(joined, "sys.path.insert(") || strings.Contains(joined, "[:0]") || strings.Contains(joined, "[0:0]")
			if strings.HasPrefix(joined, "sys.path.insert(") {
				parts := splitOn(inner(args), ",")
				if len(parts) == 2 {
					args = parts[1]
				}
			} else if strings.HasPrefix(joined, "sys.path.append(") || strings.HasPrefix(joined, "sys.path.extend(") {
				args = inner(args)
			} else {
				args = t[indexTok(t, "=")+1:]
			}
			var dirs []string
			ok := true
			elems := [][]pyTok{args}
			if len(args) > 0 && args[0].text == "[" {
				elems = splitOn(inner(args), ",")
			}
			for _, e := range elems {
				if v, good := pyPathExpr(e, file, cwd, bound); good {
					dirs = append(dirs, v)
				} else {
					ok = false
				}
			}
			if ok {
				m.paths = append(m.paths, pyPath{first: first, dirs: dirs})
			} else {
				m.unread = append(m.unread, joined)
			}
		case line.indent == 0 && len(t) > 2 && t[0].kind == 'n' && t[1].text == "=" && t[2].text != "=":
			if v, good := pyPathExpr(t[2:], file, cwd, bound); good {
				bound[t[0].text] = v
			}
		}
		for i := 0; i+2 < len(t); i++ {
			name := t[i].text
			call := t[i+1].text == "(" || t[i+1].text == "." && i+3 < len(t) && t[i+3].text == "("
			if !call || t[i].kind != 'n' {
				continue
			}
			fn := name
			argsAt := i + 2
			if t[i+1].text == "." {
				fn = name + "." + t[i+2].text
				argsAt = i + 4
			}
			switch {
			case fn == "importlib.import_module" || fn == "__import__":
				if argsAt < len(t) && (t[argsAt].kind != 's' || argsAt+1 < len(t) && t[argsAt+1].text != ")" && t[argsAt+1].text != ",") {
					m.computed = append(m.computed, joined)
				} else if argsAt < len(t) {
					m.imports = append(m.imports, pyImport{name: t[argsAt].text})
				}
			case strings.HasPrefix(fn, "subprocess.") || strings.HasPrefix(fn, "os.exec") || strings.HasPrefix(fn, "os.spawn"):
				if argsAt < len(t) && t[argsAt].text == "[" {
					var argv []string
					for _, e := range splitOn(inner(t[argsAt:]), ",") {
						if len(e) == 1 && e[0].kind == 's' {
							argv = append(argv, e[0].text)
						} else {
							break
						}
					}
					if len(argv) > 0 {
						m.starts = append(m.starts, argv)
					}
				} else if argsAt < len(t) && t[argsAt].kind == 's' && strings.HasPrefix(fn, "os.") {
					m.starts = append(m.starts, []string{t[argsAt].text})
				}
			}
		}
	}
	return m
}

func indexTok(t []pyTok, text string) int {
	for i, x := range t {
		if x.text == text {
			return i
		}
	}
	return -1
}

// inner is what the bracket that opens t holds.
func inner(t []pyTok) []pyTok {
	if len(t) == 0 {
		return nil
	}
	depth := 0
	for i, x := range t {
		switch x.text {
		case "(", "[", "{":
			depth++
		case ")", "]", "}":
			depth--
			if depth == 0 {
				return t[1:i]
			}
		}
	}
	return t[1:]
}

// splitOn splits tokens on a separator outside brackets.
func splitOn(t []pyTok, sep string) [][]pyTok {
	var out [][]pyTok
	depth, start := 0, 0
	for i, x := range t {
		switch {
		case x.kind == 'o' && (x.text == "(" || x.text == "[" || x.text == "{"):
			depth++
		case x.kind == 'o' && (x.text == ")" || x.text == "]" || x.text == "}"):
			depth--
		case x.kind == 'o' && x.text == sep && depth == 0:
			out = append(out, t[start:i])
			start = i + 1
		}
	}
	if start < len(t) {
		out = append(out, t[start:])
	}
	return out
}

// dotted2 reads `a.b.c [as d]` as "a.b.c".
func dotted2(t []pyTok) string {
	var b strings.Builder
	for _, x := range t {
		if x.text == "as" && x.kind == 'n' {
			break
		}
		if x.kind == 'n' || x.text == "." {
			b.WriteString(x.text)
		}
	}
	return strings.Trim(b.String(), ".")
}

// pyPathExpr evaluates a path in the forms the count reads: a string literal, Path(__file__) with
// .resolve(), .parent, .parents[n], / "x" and str(), and a module-level name bound to one of
// these. The value is a directory of the tree, from its root.
func pyPathExpr(t []pyTok, file, cwd string, bound map[string]string) (string, bool) {
	if len(t) >= 3 && t[0].text == "str" && t[1].text == "(" {
		return pyPathExpr(inner(t[1:]), file, cwd, bound)
	}
	var cur string
	i := 0
	switch {
	case len(t) == 0:
		return "", false
	case t[0].kind == 's':
		v := norm(cwd, t[0].text)
		if v == "" && t[0].text != "." {
			return "", false
		}
		cur, i = dotted(v), 1
	case (t[0].text == "Path" || t[0].text == "pathlib" && len(t) > 2 && t[2].text == "Path") && file != "":
		if t[0].text == "pathlib" {
			t = t[2:]
		}
		args := inner(t[1:])
		if len(args) != 1 || args[0].text != "__file__" {
			return "", false
		}
		cur, i = file, len(args)+3
	case t[0].kind == 'n':
		v, ok := bound[t[0].text]
		if !ok {
			return "", false
		}
		cur, i = v, 1
	default:
		return "", false
	}
	for i < len(t) {
		switch {
		case t[i].text == "." && i+1 < len(t) && (t[i+1].text == "resolve" || t[i+1].text == "absolute") && i+3 < len(t) && t[i+2].text == "(" && t[i+3].text == ")":
			i += 4
		case t[i].text == "." && i+1 < len(t) && t[i+1].text == "parent":
			cur = dotted(dirOf(cur))
			i += 2
		case t[i].text == "." && i+4 < len(t) && t[i+1].text == "parents" && t[i+2].text == "[" && t[i+3].kind == 'd' && t[i+4].text == "]":
			for n := 0; n <= int(t[i+3].text[0]-'0'); n++ {
				cur = dotted(dirOf(cur))
			}
			i += 5
		case t[i].text == "/" && i+1 < len(t) && t[i+1].kind == 's':
			cur = dotted(join(cur, t[i+1].text))
			i += 2
		default:
			return "", false
		}
	}
	return cur, true
}

// python follows a Python program: the tracked modules of its import closure, which run with it,
// and the literal commands it starts. file is "" for code given on a command line or in a heredoc,
// which runs with the working directory first on its path. A form it cannot read inside a program
// file is that file's, so it is not followed rather than failing the step.
func (w *Walk) python(file, src string, f frame, args []string) {
	if file == "" && w.collect != nil {
		*w.collect = append(*w.collect, inlineCode{"python", src, f.cwd, f.env})
		return
	}
	base := []string{f.cwd}
	if file != "" {
		w.Python[file] = true
		base = []string{dirOf(file)}
	}
	search, unread := pySearch(base, f)
	if unread != "" {
		w.unresolved(f, unread, "an import path the count cannot read")
	}
	g := f
	if file != "" {
		g.chain = append(append([]string(nil), f.chain...), path.Base(file))
	}
	queue := []pyItem{{file, src, g}}
	done := map[string]bool{file: true}
	for len(queue) > 0 {
		item := queue[0]
		queue = queue[1:]
		at := item.f
		if item.file != "" {
			at.why = "run by " + item.file
		}
		mod := readPython(item.src, item.file, f.cwd)
		for _, u := range mod.unread {
			w.unresolved(at, u, "an import path the count cannot read")
		}
		for _, c := range mod.computed {
			w.unresolved(at, c, "a computed import")
		}
		search = withPaths(search, mod.paths)
		for _, imp := range mod.imports {
			for _, m := range w.pyResolve(imp, item.file, search) {
				if done[m] {
					continue
				}
				done[m] = true
				h := item.f.with("import", "")
				w.record(m, h)
				w.Imported[m] = true
				queue = append(queue, pyItem{m, w.g.Text(m), h.with("import", m)})
			}
		}
		for _, argv := range mod.starts {
			h := item.f.with("subprocess", "")
			h.why = at.why
			w.argv(argv, h, &shell{w: w, f: h, files: map[string]string{}})
		}
	}
	_ = args
}

// pySearch gives the search path of Python code: base, then each PYTHONPATH entry of the
// command's environment, read against its working directory, with the value of PYTHONPATH where an
// entry holds a variable the text does not fix.
func pySearch(base []string, f frame) (search []string, unread string) {
	search = base
	pp, ok := f.env["PYTHONPATH"]
	if !ok {
		return search, ""
	}
	for _, entry := range strings.Split(pp, ":") {
		switch {
		case entry == "":
		case strings.Contains(entry, "$") || strings.Contains(entry, Hole):
			unread = "PYTHONPATH=" + pp
		default:
			if d := norm(f.cwd, entry); d != "" {
				search = append(search, d)
			}
		}
	}
	return search, unread
}

// withPaths adds a module's sys.path entries to a search path, an insert at its front.
func withPaths(search []string, paths []pyPath) []string {
	for _, p := range paths {
		if p.first {
			search = append(append([]string(nil), p.dirs...), search...)
		} else {
			search = append(search, p.dirs...)
		}
	}
	return search
}

type pyItem struct {
	file, src string
	f         frame
}

// pyResolve gives the tracked files an import runs: the module and the __init__.py of each package
// on its way, from the first directory of the search path that holds its top package.
func (w *Walk) pyResolve(imp pyImport, file string, search []string) []string {
	if imp.level > 0 {
		base := dirOf(file)
		for i := 1; i < imp.level; i++ {
			base = dirOf(base)
		}
		search = []string{base}
	}
	var names []string
	if imp.name != "" {
		names = append(names, imp.name)
	}
	for _, n := range imp.names {
		if imp.name == "" {
			names = append(names, n)
		} else {
			names = append(names, imp.name+"."+n)
		}
	}
	var out []string
	for _, name := range names {
		parts := strings.Split(name, ".")
		for _, d := range search {
			if !w.g.Tracked[join(d, parts[0]+".py")] && !w.g.Dirs[join(d, parts[0])] {
				continue
			}
			for i := range parts {
				stem := join(d, strings.Join(parts[:i+1], "/"))
				if w.g.Tracked[stem+".py"] {
					out = append(out, stem+".py")
				} else if w.g.Tracked[stem+"/__init__.py"] {
					out = append(out, stem+"/__init__.py")
				}
			}
			break
		}
	}
	return out
}

// PythonImports reads a tracked Python file's imports as files of the tree, from its own
// directory and the sys.path entries it sets, with the working directory its root: the edges of
// the importer scan. unread holds each search path it could not evaluate, which leaves where its
// imports resolve unknown, and computed each import whose module it computes.
func (w *Walk) PythonImports(file, src string) (imports, unread, computed []string) {
	return w.pyImports(src, file, "", []string{dirOf(file)})
}

func (w *Walk) pyImports(src, file, cwd string, search []string) (imports, unread, computed []string) {
	mod := readPython(src, file, cwd)
	search = withPaths(search, mod.paths)
	for _, imp := range mod.imports {
		imports = append(imports, w.pyResolve(imp, file, search)...)
	}
	return imports, mod.unread, mod.computed
}
