package ciruns

import (
	"path"
	"strings"
)

// The calls that esbuild's OnResolve never sees, read from the source at the level of tokens: an
// import() or require() of a computed path, and the literal commands a program passes to spawn,
// execFile or exec.

type jsTok struct {
	kind       byte // n name, s literal string, x template with substitutions, r regex, d number, o operator
	text       string
	start, end int
}

var jsRegexAfter = map[string]bool{"return": true, "typeof": true, "instanceof": true, "in": true, "of": true,
	"new": true, "delete": true, "void": true, "throw": true, "case": true, "do": true, "else": true,
	"yield": true, "await": true}

func jsTokens(src string) []jsTok {
	var out []jsTok
	regexOK := func() bool {
		if len(out) == 0 {
			return true
		}
		p := out[len(out)-1]
		switch p.kind {
		case 'n':
			return jsRegexAfter[p.text]
		case 'o':
			return p.text != ")" && p.text != "]"
		}
		return false
	}
	i := 0
	if strings.HasPrefix(src, "#!") {
		i = strings.IndexByte(src, '\n') + 1
		if i == 0 {
			return nil
		}
	}
	for i < len(src) {
		c := src[i]
		start := i
		switch {
		case c == ' ' || c == '\t' || c == '\n' || c == '\r':
			i++
		case strings.HasPrefix(src[i:], "//"):
			for i < len(src) && src[i] != '\n' {
				i++
			}
		case strings.HasPrefix(src[i:], "/*"):
			if end := strings.Index(src[i+2:], "*/"); end >= 0 {
				i += end + 4
			} else {
				i = len(src)
			}
		case c == '"' || c == '\'':
			val, end := jsString(src, i)
			out = append(out, jsTok{'s', val, start, end})
			i = end
		case c == '`':
			val, end, subst := jsTemplate(src, i)
			kind := byte('s')
			if subst {
				kind = 'x'
			}
			out = append(out, jsTok{kind, val, start, end})
			i = end
		case c == '/' && regexOK():
			end := jsRegex(src, i)
			if end < 0 {
				out = append(out, jsTok{'o', "/", start, i + 1})
				i++
			} else {
				out = append(out, jsTok{'r', src[i:end], start, end})
				i = end
			}
		case isNameStart(c) || c == '$' || c >= 0x80:
			for i < len(src) && (isNameStart(src[i]) || src[i] == '$' || src[i] >= 0x80 || src[i] >= '0' && src[i] <= '9') {
				i++
			}
			out = append(out, jsTok{'n', src[start:i], start, i})
		case c >= '0' && c <= '9':
			for i < len(src) && (isNameStart(src[i]) || src[i] >= '0' && src[i] <= '9' || src[i] == '.') {
				i++
			}
			out = append(out, jsTok{'d', src[start:i], start, i})
		default:
			i++
			out = append(out, jsTok{'o', string(c), start, i})
		}
	}
	return out
}

func jsString(src string, i int) (string, int) {
	q := src[i]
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

// jsTemplate reads a template literal; one with a ${...} substitution is no literal path.
func jsTemplate(src string, i int) (string, int, bool) {
	subst := false
	for j := i + 1; j < len(src); j++ {
		switch {
		case src[j] == '\\':
			j++
		case src[j] == '`':
			return src[i+1 : j], j + 1, subst
		case strings.HasPrefix(src[j:], "${"):
			subst = true
			j = jsSkipExpr(src, j+2) - 1
		}
	}
	return src[i+1:], len(src), subst
}

// jsSkipExpr gives the index after the } that closes a template's substitution.
func jsSkipExpr(src string, i int) int {
	for depth := 0; i < len(src); i++ {
		switch c := src[i]; {
		case c == '"' || c == '\'':
			_, end := jsString(src, i)
			i = end - 1
		case c == '`':
			_, end, _ := jsTemplate(src, i)
			i = end - 1
		case c == '{':
			depth++
		case c == '}':
			if depth == 0 {
				return i + 1
			}
			depth--
		}
	}
	return len(src)
}

func jsRegex(src string, i int) int {
	class := false
	for j := i + 1; j < len(src); j++ {
		switch src[j] {
		case '\\':
			j++
		case '[':
			class = true
		case ']':
			class = false
		case '\n':
			return -1
		case '/':
			if !class {
				j++
				for j < len(src) && isNameStart(src[j]) {
					j++
				}
				return j
			}
		}
	}
	return -1
}

// jsArgs splits the arguments of the call whose ( is at t[open], and gives the index of its ).
func jsArgs(t []jsTok, open int) ([][]jsTok, int) {
	var args [][]jsTok
	depth, start := 0, open+1
	for i := open; i < len(t); i++ {
		if t[i].kind != 'o' {
			continue
		}
		switch t[i].text {
		case "(", "[", "{":
			depth++
		case ")", "]", "}":
			depth--
			if depth == 0 {
				if i > start {
					args = append(args, t[start:i])
				}
				return args, i
			}
		case ",":
			if depth == 1 {
				args = append(args, t[start:i])
				start = i + 1
			}
		}
	}
	return args, len(t) - 1
}

// jsStrings gives the leading string literals of an array literal's elements.
func jsStrings(arg []jsTok) []string {
	if len(arg) < 2 || arg[0].text != "[" {
		return nil
	}
	elems, _ := jsArgs(arg, 0)
	var out []string
	for _, e := range elems {
		if len(e) != 1 || e[0].kind != 's' {
			break
		}
		out = append(out, e[0].text)
	}
	return out
}

var jsSpawns = map[string]bool{"spawn": true, "spawnSync": true, "execFile": true, "execFileSync": true}

func jsCalls(src string, jf *jsFile) {
	t := jsTokens(src)
	// A require that the code defines itself, such as an assertion helper, imports nothing; one that
	// createRequire (node:module) makes is a real require.
	ownRequire := false
	for i := 0; i+1 < len(t); i++ {
		if t[i+1].text != "require" {
			continue
		}
		switch t[i].text {
		case "function":
			ownRequire = true
		case "const", "let", "var":
			ownRequire = ownRequire || !createdRequire(t[i+2:])
		}
	}
	for i := 0; i+1 < len(t); i++ {
		if t[i].kind != 'n' || t[i+1].text != "(" {
			continue
		}
		prev := ""
		if i > 0 {
			prev = t[i-1].text
		}
		name := t[i].text
		if prev == "function" || (name == "require" || name == "exec" || name == "import") && prev == "." {
			continue
		}
		args, closing := jsArgs(t, i+1)
		literal := len(args) > 0 && len(args[0]) == 1 && args[0][0].kind == 's'
		switch {
		case name == "import" || name == "require" && !ownRequire:
			if !literal {
				form := strings.Join(strings.Fields(src[t[i].start:t[closing].end]), " ")
				jf.problems = append(jf.problems, jsProblem{form, "a computed import"})
			}
		case jsSpawns[name] && literal:
			argv := []string{args[0][0].text}
			if len(args) > 1 {
				argv = append(argv, jsStrings(args[1])...)
			}
			jf.starts = append(jf.starts, argv)
		case jsSpawns[name] && len(args) > 0:
			if argv := jsStrings(args[0]); len(argv) > 0 {
				jf.starts = append(jf.starts, argv)
			}
		case (name == "exec" || name == "execSync") && literal:
			jf.shells = append(jf.shells, args[0][0].text)
		}
	}
}

// createdRequire says whether the tokens after `const require` bind it to a createRequire call:
// `= createRequire(` or `= module.createRequire(`.
func createdRequire(t []jsTok) bool {
	if len(t) == 0 || t[0].text != "=" {
		return false
	}
	i := 1
	for i+1 < len(t) && t[i].kind == 'n' && t[i+1].text == "." {
		i += 2
	}
	return i+1 < len(t) && t[i].text == "createRequire" && t[i+1].text == "("
}

// TestConfigLoads gives each tracked file that a Playwright config of the tree loads by name rather
// than by import, such as a reporter given as `new URL("./x.ts", import.meta.url)`: each string
// literal of the config that reads, from the config's directory, as a tracked JavaScript or
// TypeScript file. With the configs themselves, these files load only in test runs.
func (g *Graph) TestConfigLoads() (configs, loads map[string]bool) {
	configs, loads = map[string]bool{}, map[string]bool{}
	for _, f := range g.Files {
		base := path.Base(f)
		if !IsJS(f) || !strings.Contains(base, ".config.") || strings.Contains(f, "/node_modules/") {
			continue
		}
		src := g.Text(f)
		if !strings.Contains(src, "@playwright/test") {
			continue
		}
		configs[f] = true
		for _, t := range jsTokens(src) {
			if t.kind != 's' || !strings.HasPrefix(t.text, "./") && !strings.HasPrefix(t.text, "../") {
				continue
			}
			for _, ext := range append([]string{""}, jsExt...) {
				if p := norm(dirOf(f), t.text+ext); p != "" && g.Tracked[p] && IsJS(p) {
					loads[p] = true
					break
				}
			}
		}
	}
	return configs, loads
}
