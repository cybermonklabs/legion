//go:build ignore

package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
)

var tsImportForms = []struct {
	find *regexp.Regexp
	call bool
}{
	{regexp.MustCompile("(?s)\\b(?:import|export)\\b[^'\"`;]*?\\bfrom\\s*['\"]"), false},
	{regexp.MustCompile("\\bimport\\s*['\"]"), false},
	{regexp.MustCompile("\\b(?:import|require)\\s*\\(\\s*['\"`]"), true},
}

var (
	tsQuoted     = regexp.MustCompile(`^['"]([^'"\n]+)['"]`)
	tsQuotedCall = regexp.MustCompile(`^['"]([^'"\n]+)['"]\s*\)`)
	tsTemplate   = regexp.MustCompile("^`([^`\\n]+)`")
)

var tsBeforeExpression = map[string]bool{
	"await": true, "case": true, "delete": true, "do": true, "else": true, "in": true, "instanceof": true,
	"new": true, "of": true, "return": true, "throw": true, "typeof": true, "void": true, "yield": true,
}

type tsText struct {
	blanked   []byte
	code      []byte
	starts    map[int]bool
	strings   []tsString
	ambiguous []int
}

const tsAmbiguity = "a / there reads as division or as the start of a regular expression, and the two readings find different imports"

func tsRead(src []byte) (tsText, []tsSpec, int) {
	text := lexTypeScript(src, -1)
	specs := tsImports(text)
	for _, at := range text.ambiguous {
		if !slices.Equal(specs, tsImports(lexTypeScript(src, at))) {
			return text, nil, 1 + bytes.Count(src[:at], []byte("\n"))
		}
	}
	return text, specs, 0
}

type tsString struct {
	value string
	line  int
}

func lexTypeScript(src []byte, flip int) tsText {
	out, code := slices.Clone(src), slices.Clone(src)
	starts := map[int]bool{}
	var found []tsString
	line := 1
	braces := 0
	var templates []int
	regexOK, ambiguous := true, false
	var open []int
	blank := func(from, to int) {
		for i := from; i < to; i++ {
			if out[i] == '\n' {
				line++
			} else {
				out[i], code[i] = ' ', ' '
			}
		}
	}
	blankCode := func(from, to int) {
		for i := from; i < to; i++ {
			if code[i] != '\n' {
				code[i] = ' '
			}
		}
	}
	quoted := func(i int) (int, string, bool) {
		quote := src[i]
		var b strings.Builder
		for j := i + 1; j < len(src); j++ {
			switch c := src[j]; {
			case c == '\\' && j+1 < len(src):
				if src[j+1] == '\n' {
					line++
				}
				b.WriteByte(src[j+1])
				j++
			case c == quote:
				return j + 1, b.String(), true
			case c == '\n':
				return j, b.String(), false
			default:
				b.WriteByte(c)
			}
		}
		return len(src), b.String(), false
	}
	template := func(i int) (next int, value string, closed, substitution bool) {
		var b strings.Builder
		for j := i; j < len(src); j++ {
			switch c := src[j]; {
			case c == '\\' && j+1 < len(src):
				if src[j+1] == '\n' {
					line++
				}
				b.WriteByte(src[j+1])
				j++
			case c == '`':
				return j + 1, b.String(), true, false
			case c == '$' && j+1 < len(src) && src[j+1] == '{':
				return j + 2, b.String(), false, true
			default:
				if c == '\n' {
					line++
				}
				b.WriteByte(c)
			}
		}
		return len(src), b.String(), false, false
	}
	text := func(from, next int, closed bool) {
		if closed {
			blankCode(from, next-1)
		} else {
			blankCode(from, next-2)
		}
	}
	for i := 0; i < len(src); {
		c := src[i]
		switch {
		case c == '\n':
			line++
			i++
		case c == ' ' || c == '\t' || c == '\r':
			i++
		case c == '/' && i+1 < len(src) && src[i+1] == '/':
			end := i
			for end < len(src) && src[end] != '\n' {
				end++
			}
			blank(i, end)
			i = end
		case c == '/' && i+1 < len(src) && src[i+1] == '*':
			end := i + 2
			for end+1 < len(src) && (src[end] != '*' || src[end+1] != '/') {
				end++
			}
			end = min(end+2, len(src))
			blank(i, end)
			i = end
		case c == '/':
			asRegex := regexOK
			body, end, closes := 0, 0, false
			if regexOK || ambiguous {
				body, end, closes = tsRegexEnd(src, i)
			}
			if ambiguous && closes {
				open = append(open, i)
				if i == flip {
					asRegex = !asRegex
				}
			}
			if asRegex && closes {
				blankCode(i+1, body)
				i, regexOK = end, false
			} else {
				i, regexOK = i+1, true
			}
			ambiguous = false
		case c == '\'' || c == '"':
			start := line
			next, value, closed := quoted(i)
			if !closed {
				line = start
				i, regexOK, ambiguous = i+1, true, false
				break
			}
			starts[i] = true
			found = append(found, tsString{value: value, line: start})
			blankCode(i+1, next-1)
			i, regexOK, ambiguous = next, false, false
		case c == '`':
			start := line
			next, value, closed, substitution := template(i + 1)
			if !closed && !substitution {
				line = start
				i, regexOK, ambiguous = i+1, true, false
				break
			}
			starts[i] = true
			if closed {
				found = append(found, tsString{value: value, line: start})
			}
			text(i+1, next, closed)
			if substitution {
				templates = append(templates, braces)
				braces++
			}
			i, regexOK, ambiguous = next, substitution, false
		case c == '{':
			braces++
			i, regexOK, ambiguous = i+1, true, false
		case c == '}':
			braces--
			i, regexOK, ambiguous = i+1, true, true
			if n := len(templates); n > 0 && templates[n-1] == braces {
				templates = templates[:n-1]
				resume := line
				next, _, closed, substitution := template(i)
				if !closed && !substitution {
					line = resume
					break
				}
				text(i, next, closed)
				if substitution {
					templates = append(templates, braces)
					braces++
				}
				i, regexOK, ambiguous = next, substitution, false
			}
		case c == ')':
			i, regexOK, ambiguous = i+1, false, true
		case c == ']':
			i, regexOK, ambiguous = i+1, false, false
		case tsWordByte(c):
			end := i + 1
			for end < len(src) && tsWordByte(src[end]) {
				end++
			}
			regexOK, ambiguous = tsBeforeExpression[string(src[i:end])], false
			i = end
		case (c == '+' || c == '-') && i+1 < len(src) && src[i+1] == c:
			i, regexOK, ambiguous = i+2, true, true
		default:
			i, regexOK, ambiguous = i+1, true, false
		}
	}
	return tsText{blanked: out, code: code, starts: starts, strings: found, ambiguous: open}
}

func tsWordByte(c byte) bool {
	return c == '_' || c == '$' || c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= 0x80
}

func tsRegexEnd(src []byte, i int) (int, int, bool) {
	class := false
	for j := i + 1; j < len(src); j++ {
		switch src[j] {
		case '\n':
			return 0, 0, false
		case '\\':
			if j+1 < len(src) && src[j+1] == '\n' {
				return 0, 0, false
			}
			j++
		case '[':
			class = true
		case ']':
			class = false
		case '/':
			if !class {
				end := j + 1
				for end < len(src) && tsWordByte(src[end]) {
					end++
				}
				return j, end, true
			}
		}
	}
	return 0, 0, false
}

type tsSpec struct {
	spec string
	line int
}

func tsImports(text tsText) []tsSpec {
	seen := map[int]bool{}
	var specs []tsSpec
	for _, form := range tsImportForms {
		for _, at := range form.find.FindAllIndex(text.code, -1) {
			quote := at[1] - 1
			if seen[quote] || !text.starts[quote] {
				continue
			}
			literal := tsQuoted
			switch {
			case text.blanked[quote] == '`':
				literal = tsTemplate
			case form.call:
				literal = tsQuotedCall
			}
			m := literal.FindSubmatchIndex(text.blanked[quote:])
			if m == nil {
				continue
			}
			seen[quote] = true
			specs = append(specs, tsSpec{spec: string(text.blanked[quote+m[2] : quote+m[3]]), line: 1 + strings.Count(string(text.blanked[:quote]), "\n")})
		}
	}
	sort.Slice(specs, func(a, b int) bool {
		if specs[a].line != specs[b].line {
			return specs[a].line < specs[b].line
		}
		return specs[a].spec < specs[b].spec
	})
	return specs
}

func isTypeScript(file string) bool {
	switch path.Ext(file) {
	case ".ts", ".tsx", ".mts", ".cts":
		return true
	}
	return false
}

func (r *runner) tsEdges(present []string) []edge {
	packages, problems := r.workspacePackages()
	var edges []edge
	for _, file := range present {
		if !isTypeScript(file) {
			continue
		}
		src, err := os.ReadFile(filepath.Join(r.headTree, filepath.FromSlash(file)))
		if err != nil {
			edges = append(edges, unresolvedEdge("ts", file, "", 0, fmt.Sprintf("cannot read the file: %v", err)))
			continue
		}
		before := map[string]bool{}
		if old, oldPath, ok := r.baseSource(file); ok {
			_, specs, ambiguous := tsRead(old)
			if ambiguous > 0 {
				edges = append(edges, unresolvedEdge("ts", file, "", 0, fmt.Sprintf("the base's %s:%d: %s", oldPath, ambiguous, tsAmbiguity)))
				continue
			}
			for _, spec := range specs {
				before[tsModule(oldPath, spec.spec)] = true
			}
		}
		_, specs, ambiguous := tsRead(src)
		if ambiguous > 0 {
			edges = append(edges, unresolvedEdge("ts", file, "", ambiguous, tsAmbiguity))
			continue
		}
		for _, spec := range specs {
			e := edge{Kind: "ts", From: end{Path: file}, Spec: spec.spec, Line: spec.line, Changed: !before[tsModule(file, spec.spec)]}
			r.resolveTS(&e, packages, problems)
			edges = append(edges, e)
		}
	}
	return edges
}

func tsSpecifier(spec string) string {
	spec, _, _ = strings.Cut(spec, "?")
	if at := strings.Index(spec, "#"); at > 0 {
		spec = spec[:at]
	}
	return spec
}

func tsModule(file, spec string) string {
	spec = tsSpecifier(spec)
	if isRelative(spec) {
		return path.Join(path.Dir(file), spec)
	}
	return spec
}

func isRelative(spec string) bool {
	return strings.HasPrefix(spec, "./") || strings.HasPrefix(spec, "../") || spec == "." || spec == ".."
}

type workspacePackage struct {
	dir     string
	exports json.RawMessage
}

func (r *runner) workspacePackages() (map[string]workspacePackage, map[string]string) {
	packages := map[string]workspacePackage{}
	dirs := map[string][]string{}
	problems := map[string]string{}
	for _, file := range r.tree.packageJSONs {
		data, err := os.ReadFile(filepath.Join(r.headTree, filepath.FromSlash(file)))
		if err != nil {
			continue
		}
		var manifest struct {
			Name    string          `json:"name"`
			Exports json.RawMessage `json:"exports"`
		}
		if json.Unmarshal(data, &manifest) != nil || manifest.Name == "" {
			continue
		}
		dirs[manifest.Name] = append(dirs[manifest.Name], path.Dir(file))
		packages[manifest.Name] = workspacePackage{dir: path.Dir(file), exports: manifest.Exports}
	}
	for name, each := range dirs {
		if len(each) > 1 {
			delete(packages, name)
			problems[name] = fmt.Sprintf("package.json files of %s all carry the name %s", strings.Join(each, ", "), name)
		}
	}
	return packages, problems
}

func tsCandidates(p string) []string {
	candidates := []string{p}
	for _, ext := range []string{".ts", ".tsx", ".d.ts", ".mts", ".cts", ".js", ".mjs", ".cjs", ".json"} {
		candidates = append(candidates, p+ext)
	}
	for js, ts := range map[string]string{".js": ".ts", ".mjs": ".mts", ".cjs": ".cts", ".jsx": ".tsx"} {
		if strings.HasSuffix(p, js) {
			candidates = append(candidates, strings.TrimSuffix(p, js)+ts, strings.TrimSuffix(p, js)+".tsx")
		}
	}
	for _, index := range []string{"index.ts", "index.tsx", "index.js"} {
		candidates = append(candidates, p+"/"+index)
	}
	return candidates
}

func (r *runner) firstFile(candidates []string) (string, bool) {
	for _, candidate := range candidates {
		if r.exists(candidate) {
			return candidate, true
		}
	}
	return "", false
}

func (r *runner) resolveTS(e *edge, packages map[string]workspacePackage, problems map[string]string) {
	spec := tsSpecifier(e.Spec)
	if strings.Contains(spec, "${") {
		e.To, e.Scope, e.Problem = end{Path: spec}, scopeUnknown, "a template literal whose module part is not static text"
		return
	}
	switch {
	case isRelative(spec):
		target := path.Join(path.Dir(e.From.Path), spec)
		if strings.HasPrefix(target, "../") || target == ".." {
			e.To, e.Scope, e.Problem = end{Path: spec}, scopeUnknown, "the specifier leaves the repository"
			return
		}
		if file, ok := r.firstFile(tsCandidates(target)); ok {
			e.To, e.Scope = end{Path: file}, scopeRepo
			return
		}
		e.To, e.Scope, e.Problem = end{Path: target}, scopeUnknown, "no file of the head tree is the module it names"
		return
	case strings.HasPrefix(spec, "node:") || strings.HasPrefix(spec, "bun:") || spec == "bun":
		e.To, e.Scope = end{Path: spec}, scopeBuiltin
		return
	case strings.HasPrefix(spec, "/"):
		e.To, e.Scope, e.Problem = end{Path: spec}, scopeUnknown, "an absolute specifier names no file of the repository"
		return
	}
	name, subpath := spec, ""
	parts := strings.SplitN(spec, "/", 3)
	if strings.HasPrefix(spec, "@") && len(parts) >= 2 {
		name = parts[0] + "/" + parts[1]
		if len(parts) == 3 {
			subpath = parts[2]
		}
	} else if first, rest, ok := strings.Cut(spec, "/"); ok {
		name, subpath = first, rest
	}
	pkg, ok := packages[name]
	switch {
	case !ok && problems[name] != "":
		e.To, e.Scope, e.Problem = end{Path: spec}, scopeUnknown, problems[name]
	case !ok && (strings.HasPrefix(name, "@legion/") || strings.HasPrefix(name, "@sjawhar/")):
		e.To, e.Scope, e.Problem = end{Path: spec}, scopeUnknown, "no package.json of the head tree carries the name "+name
	case !ok:
		e.To, e.Scope = end{Path: name}, scopePackage
	case subpath == "":
		e.To, e.Scope = end{Path: pkg.dir}, scopeRepo
	default:
		if target, ok := exportTarget(pkg.exports, "./"+subpath); ok {
			if file, ok := r.firstFile(tsCandidates(path.Join(pkg.dir, target))); ok {
				e.To, e.Scope = end{Path: file}, scopeRepo
				return
			}
		}
		if file, ok := r.firstFile(tsCandidates(path.Join(pkg.dir, subpath))); ok {
			e.To, e.Scope = end{Path: file}, scopeRepo
			return
		}
		e.To, e.Scope, e.Problem = end{Path: path.Join(pkg.dir, subpath)}, scopeUnknown, "no file of the head tree is the subpath of "+name+" it names"
	}
}

func exportTarget(raw json.RawMessage, subpath string) (string, bool) {
	var exports map[string]json.RawMessage
	if len(raw) == 0 || json.Unmarshal(raw, &exports) != nil {
		return "", false
	}
	if value, ok := exports[subpath]; ok {
		return conditionTarget(value)
	}
	keys := make([]string, 0, len(exports))
	for key := range exports {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		prefix, suffix, ok := strings.Cut(key, "*")
		if !ok || !strings.HasPrefix(subpath, prefix) || !strings.HasSuffix(subpath, suffix) || len(subpath) < len(prefix)+len(suffix) {
			continue
		}
		star := subpath[len(prefix) : len(subpath)-len(suffix)]
		if target, ok := conditionTarget(exports[key]); ok {
			return strings.ReplaceAll(target, "*", star), true
		}
	}
	return "", false
}

func conditionTarget(raw json.RawMessage) (string, bool) {
	var target string
	if json.Unmarshal(raw, &target) == nil {
		return target, true
	}
	var conditions map[string]json.RawMessage
	if json.Unmarshal(raw, &conditions) != nil {
		return "", false
	}
	for _, condition := range []string{"bun", "import", "types", "default", "require", "node"} {
		if value, ok := conditions[condition]; ok {
			if target, ok := conditionTarget(value); ok {
				return target, true
			}
		}
	}
	return "", false
}
