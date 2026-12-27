//go:build ignore

package main

import (
	"fmt"
	"io"
	"maps"
	"os"
	"path"
	"slices"
	"strings"
)

const (
	sharedPath  = "packages/contracts/src/dispatch-tools.ts"
	partDir     = "packages/contracts/src/dispatch-tools/"
	helpersPath = partDir + "shared.ts"
	sharedFrom  = "./shared"
	frameName   = "dispatchToolSpecs"
	marker      = "//carry:part "
	toolIndent  = "  "
	toolSuffix  = " as const satisfies DispatchToolSpec;\n}\n"
)

type record struct{ path, content string }

type table map[string]string

func (t table) path(name string) string {
	if part, ok := t[name]; ok {
		return partDir + part
	}
	return partDir + name + ".ts"
}

func run(command string, transform func(string, table) (string, error)) {
	fail := func(err error) {
		fmt.Fprintf(os.Stderr, "%s: %v\n", command, err)
		os.Exit(1)
	}
	if len(os.Args) != 2 {
		fail(fmt.Errorf("usage: go run %s.go common.go <table>", command))
	}
	t, err := readTable(os.Args[1])
	if err != nil {
		fail(err)
	}
	input, err := io.ReadAll(os.Stdin)
	if err != nil {
		fail(err)
	}
	output, err := transform(string(input), t)
	if err != nil {
		fail(err)
	}
	if _, err := io.WriteString(os.Stdout, output); err != nil {
		fail(err)
	}
}

func readTable(file string) (table, error) {
	data, err := os.ReadFile(file)
	if err != nil {
		return nil, err
	}
	t := table{}
	for i, line := range strings.Split(string(data), "\n") {
		fields := strings.Fields(line)
		if len(fields) == 0 || strings.HasPrefix(fields[0], "#") {
			continue
		}
		if len(fields) != 2 || !strings.HasSuffix(fields[0], ".ts") ||
			!identifier(strings.TrimSuffix(fields[0], ".ts")) || !identifier(fields[1]) {
			return nil, fmt.Errorf("table line %d: expected a TypeScript file name and source start", i+1)
		}
		if _, exists := t[fields[1]]; exists {
			return nil, fmt.Errorf("table line %d: duplicate start %s", i+1, fields[1])
		}
		t[fields[1]] = fields[0]
	}
	if t[frameName] != "catalogue.ts" {
		return nil, fmt.Errorf("table must name catalogue.ts for %s", frameName)
	}
	return t, nil
}

func lineStart(src string, at int) int { return strings.LastIndexByte(src[:at], '\n') + 1 }

func lineEnd(src string, at int) int {
	if next := strings.IndexByte(src[at:], '\n'); next >= 0 {
		return at + next + 1
	}
	return len(src)
}

func sourceLine(src string, at int) int { return strings.Count(src[:at], "\n") + 1 }

func horizontal(s string) bool { return strings.Trim(s, " \t") == "" }

func idStart(b byte) bool {
	return b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z' || b == '_' || b == '$'
}
func digit(b byte) bool  { return b >= '0' && b <= '9' }
func idByte(b byte) bool { return idStart(b) || digit(b) }

func identifier(s string) bool {
	if s == "" || !idStart(s[0]) {
		return false
	}
	for i := 1; i < len(s); i++ {
		if !idByte(s[i]) {
			return false
		}
	}
	return true
}

type token struct {
	text       string
	start, end int
	mate       int
	parent     int
	kind       byte
}

type tokens []token

func (t tokens) text(i int) string {
	if i < 0 || i >= len(t) {
		return ""
	}
	return t[i].text
}

func (t tokens) next(i int) int { return max(i, t[i].mate) + 1 }

func (t tokens) fields(start, end int) [][2]int {
	var result [][2]int
	for start < end {
		stop := start
		for stop < end && t[stop].text != "," {
			stop = t.next(stop)
		}
		result = append(result, [2]int{start, stop})
		start = stop + 1
	}
	return result
}

type scanner struct {
	src string
	pos int
	out tokens
}

func scan(src string) (tokens, error) {
	s := scanner{src: src}
	if err := s.code(0, -1); err != nil {
		return nil, err
	}
	return s.out, nil
}

func (s *scanner) emit(start, parent int, kind byte) int {
	at := len(s.out)
	s.out = append(s.out, token{s.src[start:s.pos], start, s.pos, -1, parent, kind})
	return at
}

func (s *scanner) problem(at int, message string) error {
	return fmt.Errorf("line %d: %s", sourceLine(s.src, at), message)
}

func (s *scanner) code(close byte, parent int) error {
	for s.pos < len(s.src) {
		start := s.pos
		rest := s.src[start:]
		c := rest[0]
		s.pos++
		switch {
		case c == close:
			s.out[parent].mate = s.emit(start, parent, 0)
			return nil
		case c == ' ' || c == '\t' || c == '\r' || c == '\n':
		case strings.HasPrefix(rest, "//"):
			s.pos = lineEnd(s.src, start)
		case strings.HasPrefix(rest, "/*"):
			end := strings.Index(rest[2:], "*/")
			if end < 0 {
				return s.problem(start, "unterminated block comment")
			}
			s.pos = start + end + 4
		case c == '\'' || c == '"':
			if !s.quoted(c) {
				return s.problem(start, "unterminated string")
			}
			s.emit(start, parent, 's')
		case c == '`':
			if err := s.template(s.emit(start, parent, 0)); err != nil {
				return err
			}
		case c == '/' && s.startsRegexp():
			if !s.regexp() {
				return s.problem(start, "unterminated regular expression")
			}
			s.emit(start, parent, 'r')
		case c == '{' || c == '[' || c == '(':
			end := map[byte]byte{'{': '}', '[': ']', '(': ')'}[c]
			if err := s.code(end, s.emit(start, parent, 0)); err != nil {
				return err
			}
		case c == '}' || c == ']' || c == ')':
			return s.problem(start, "unmatched "+string(c))
		case idStart(c) || digit(c):
			for s.pos < len(s.src) && idByte(s.src[s.pos]) {
				s.pos++
			}
			kind := byte('n')
			if idStart(c) {
				kind = 'i'
			}
			s.emit(start, parent, kind)
		default:
			for _, op := range []string{"...", "=>", "?.", "??", "||", "&&"} {
				if strings.HasPrefix(rest, op) {
					s.pos = start + len(op)
					break
				}
			}
			s.emit(start, parent, 0)
		}
	}
	if close != 0 {
		return s.problem(s.out[parent].start, "missing "+string(close))
	}
	return nil
}

func (s *scanner) quoted(quote byte) bool {
	for s.pos < len(s.src) {
		c := s.src[s.pos]
		s.pos++
		switch c {
		case quote:
			return true
		case '\\':
			s.pos++
		case '\n':
			return false
		}
	}
	return false
}

func (s *scanner) template(open int) error {
	start := s.pos
	for s.pos < len(s.src) {
		at := s.pos
		switch {
		case s.src[at] == '\\':
			s.pos += 2
		case s.src[at] == '`':
			s.emit(start, open, 't')
			s.pos++
			s.out[open].mate = s.emit(at, open, 0)
			return nil
		case strings.HasPrefix(s.src[at:], "${"):
			s.emit(start, open, 't')
			s.pos += 2
			if err := s.code('}', s.emit(at, open, 0)); err != nil {
				return err
			}
			start = s.pos
		default:
			s.pos++
		}
	}
	return s.problem(s.out[open].start, "unterminated template literal")
}

func (s *scanner) startsRegexp() bool {
	switch s.out.text(len(s.out) - 1) {
	case "", "=", "(", "[", "{", "${", ",", ":", "?", "=>", "return", "!", "&&", "||", "??", ";":
		return true
	}
	return false
}

func (s *scanner) regexp() bool {
	class := false
	for s.pos < len(s.src) {
		c := s.src[s.pos]
		s.pos++
		switch c {
		case '[':
			class = true
		case ']':
			class = false
		case '\n':
			return false
		case '\\':
			s.pos++
		case '/':
			if !class {
				for s.pos < len(s.src) && idByte(s.src[s.pos]) {
					s.pos++
				}
				return true
			}
		}
	}
	return false
}

func reindent(body, from, to string) (string, error) {
	if from == to {
		return body, nil
	}
	t, err := scan(body)
	if err != nil {
		return "", err
	}
	var result strings.Builder
	for at, i := 0, 0; at < len(body); {
		end := lineEnd(body, at)
		line := body[at:end]
		for i < len(t) && t[i].end <= at {
			i++
		}
		insideLiteral := i < len(t) && t[i].start <= at && (t[i].kind == 't' || t[i].kind == 's' && t[i].start < at)
		if at != 0 && !insideLiteral && strings.TrimSpace(line) != "" {
			var ok bool
			line, ok = strings.CutPrefix(line, from)
			if !ok {
				return "", fmt.Errorf("line %d: indentation does not start with %q", sourceLine(body, at), from)
			}
			result.WriteString(to)
		}
		result.WriteString(line)
		at = end
	}
	return result.String(), nil
}

type frame struct {
	start, end  int
	open, close int
	builder     string
}

func findFrame(src string, t tokens) (frame, bool) {
	builderAt := -1
	for i := 0; i < len(t); i = t.next(i) {
		if t.text(i) == "const" && t.text(i+2) == "=" && t.text(i+3) == "(" &&
			t.text(i+4) == ")" && t.text(i+5) == "=>" && t.text(i+6) == "[" {
			builderAt = i
		}
		if t.text(i) != "export" || t.text(i+1) != "const" || t.text(i+2) != frameName {
			continue
		}
		if t.text(i+3) != "=" {
			break
		}
		start, open, end := i, i+4, statementEnd(t, i+4)
		builder := ""
		switch t.text(open) {
		case "byOrderThenName":
			if t.text(open+1) == "(" {
				open += 2
			}
		case "lazyToolSpecs":
			if t.text(open+1) != "(" || t.text(open+2) != "(" || t.text(open+3) != ")" || t.text(open+4) != "=>" {
				return frame{}, false
			}
			open += 5
		case "lazyList":
			if builderAt < 0 || statementEnd(t, builderAt+3) != i-1 ||
				t.text(open+1) != "(" || t.text(open+3) != "," ||
				t.text(open+4) != t.text(builderAt+1) || t.text(open+5) != ")" {
				return frame{}, false
			}
			start, open, builder = builderAt, builderAt+6, t.text(builderAt+1)
		}
		if end >= len(t) || t.text(open) != "[" || t[open].mate >= end {
			break
		}
		line := lineStart(src, t[start].start)
		if !horizontal(src[line:t[start].start]) {
			break
		}
		return frame{line, lineEnd(src, t[end].end), open, t[open].mate, builder}, true
	}
	return frame{}, false
}

func statementEnd(t tokens, i int) int {
	for i < len(t) && t.text(i) != ";" {
		i = t.next(i)
	}
	return i
}

type entry struct {
	path, name, indent string
	start, end         int
}

func arrayEntries(src string, t tokens, f frame, registry table, split bool) ([]entry, error) {
	var entries []entry
	seen := map[string]bool{}
	paths := map[string]bool{registry.path(frameName): true, sharedPath: true, helpersPath: true}
	for _, el := range t.fields(f.open+1, f.close) {
		i, stop := el[0], el[1]
		if t.text(i) == "..." {
			continue
		}
		var name string
		if split {
			if t.text(i) != "{" || t[i].mate+1 != stop {
				return nil, fmt.Errorf("line %d: array element is not an object with a name: member", sourceLine(src, t[i].start))
			}
			for _, member := range t.fields(i+1, t[i].mate) {
				at := member[0]
				if (t[at].text == "name" || t[at].text == `"name"` || t[at].text == "'name'") && t.text(at+1) == ":" {
					if name != "" || member[1] != at+3 || t[at+2].kind != 's' || !identifier(unquote(t[at+2])) || languageWord(unquote(t[at+2])) {
						return nil, fmt.Errorf("line %d: cannot resolve tool name from name: member", sourceLine(src, t[at].start))
					}
					name = unquote(t[at+2])
				}
			}
			if name == "" {
				return nil, fmt.Errorf("line %d: array element has no name: member", sourceLine(src, t[i].start))
			}
		} else {
			if stop != i+3 || t[i].kind != 'i' || t.text(i+1) != "(" || t.text(i+2) != ")" {
				return nil, fmt.Errorf("catalogue line %d: expected a tool builder call", sourceLine(src, t[i].start))
			}
			name = t[i].text
		}
		p := registry.path(name)
		if seen[name] {
			return nil, fmt.Errorf("line %d: duplicate tool name %q", sourceLine(src, t[i].start), name)
		}
		if paths[p] {
			return nil, fmt.Errorf("line %d: destination %s would be written twice", sourceLine(src, t[i].start), p)
		}
		seen[name], paths[p] = true, true
		start, end := t[i].start, t[stop-1].end
		indent := src[lineStart(src, start):start]
		if !horizontal(indent) || lineEnd(src, end) > f.end || lineStart(src, start) <= f.start || lineEnd(src, end) == f.end {
			return nil, fmt.Errorf("line %d: %s must occupy its own lines inside the array", sourceLine(src, start), name)
		}
		entries = append(entries, entry{p, name, indent, start, end})
	}
	return entries, nil
}

func unquote(t token) string { return t.text[1 : len(t.text)-1] }

type binding struct {
	from, imported string
	typeOnly       bool
}

type bindings map[string]binding

func sourceBindings(t tokens, f frame) (bindings, error) {
	decls := bindings{}
	for i := 0; i < len(t); i = t.next(i) {
		if t[i].start >= f.start && t[i].start < f.end {
			continue
		}
		switch t[i].text {
		case "import":
			if err := importedBindings(t, i, decls); err != nil {
				return nil, err
			}
		case "const", "let", "var", "function", "class", "interface", "type", "enum":
			if t.text(i-1) != "import" && t.text(i-1) != "as" && identifier(t.text(i+1)) {
				name := t[i+1].text
				decls[name] = binding{sharedFrom, name, t[i].text == "type" || t[i].text == "interface"}
			}
		}
	}
	return decls, nil
}

func importedBindings(t tokens, i int, decls bindings) error {
	start := i + 1
	if start >= len(t) || t[start].kind == 's' {
		return nil
	}
	typeOnly := t.text(start) == "type"
	if typeOnly {
		start++
	}
	if t.text(start) != "{" || t.text(t[start].mate+1) != "from" || t.text(t[start].mate+2) == "" || t[t[start].mate+2].kind != 's' {
		return fmt.Errorf("unsupported import near %q", t.text(start))
	}
	module := unquote(t[t[start].mate+2])
	if strings.HasPrefix(module, "./") || strings.HasPrefix(module, "../") {
		module = "../" + strings.TrimPrefix(module, "./")
	}
	for _, item := range t.fields(start+1, t[start].mate) {
		first, end := item[0], item[1]
		isType := typeOnly || t.text(first) == "type" && end > first+1
		if !typeOnly && isType {
			first++
		}
		imported, local := t.text(first), t.text(first)
		if t.text(first+1) == "as" && end == first+3 {
			local = t.text(first + 2)
		} else if end != first+1 {
			return fmt.Errorf("unsupported import binding for %q from %s", imported, module)
		}
		decls[local] = binding{module, imported, isType}
	}
	return nil
}

const languageWords = " as async await break case catch const continue debugger default delete do else export extends false finally for from function get if in instanceof interface keyof let new null of readonly return satisfies set static super switch this throw true try type typeof undefined var void while yield unknown any boolean never number object string symbol bigint "
const globalNames = " Array BigInt Boolean Date Error JSON Map Math Number Object Promise Record RegExp Readonly ReadonlyArray Partial Pick Omit Required NonNullable Set String Symbol Uint8Array URL WeakMap WeakSet console decodeURIComponent encodeURIComponent globalThis Infinity NaN parseInt parseFloat "

func languageWord(name string) bool { return strings.Contains(languageWords, " "+name+" ") }

type scope struct{ start, end int }

func addPattern(t tokens, from, to int, within scope, locals map[string][]scope) {
	if from >= to {
		return
	}
	if t.text(from) == "..." {
		from++
	}
	switch t.text(from) {
	case "{", "[":
		for _, field := range t.fields(from+1, t[from].mate) {
			a, b := field[0], field[1]
			if t.text(a+1) == ":" {
				a += 2
			}
			addPattern(t, a, b, within, locals)
		}
	default:
		if from < to && t[from].kind == 'i' {
			name := t[from].text
			locals[name] = append(locals[name], within)
		}
	}
}

func memberStart(t tokens, i int) bool {
	before := i - 1
	if t.text(before) == "readonly" {
		before--
	}
	return t.text(t[i].parent) == "{" && (t.text(before) == "{" || t.text(before) == "," || t.text(before) == ";")
}

func localBindings(t tokens) (map[string][]scope, map[int]bool) {
	locals := map[string][]scope{}
	methods := map[int]bool{}
	for i, tok := range t {
		switch tok.text {
		case "const", "let", "var":
			if tok.parent >= 0 && (t.text(i-1) == "{" || t.text(i-1) == ";" || t.text(i-1) == "(" || t.text(i-1) == "}" || t.text(i+1) == "{") {
				addPattern(t, i+1, t[tok.parent].mate, scope{tok.parent, t[tok.parent].mate}, locals)
			}
		case "(":
			next := tok.mate + 1
			method := i > 0 && t[i-1].kind == 'i' && memberStart(t, i-1) && t.text(next) == "{"
			if !method && t.text(next) != "=>" {
				continue
			}
			body := next
			if method {
				methods[i-1] = true
			} else {
				body++
			}
			within := scope{i, expressionEnd(t, body)}
			for _, param := range t.fields(i+1, tok.mate) {
				addPattern(t, param[0], param[1], within, locals)
			}
		case "=>":
			if i > 0 && t[i-1].kind == 'i' {
				addPattern(t, i-1, i, scope{i - 1, expressionEnd(t, i+1)}, locals)
			}
		}
	}
	return locals, methods
}

func expressionEnd(t tokens, i int) int {
	if t.text(i) == "{" {
		return t.next(i)
	}
	for i < len(t) {
		switch t[i].text {
		case ",", ";", "}", "]", ")":
			return i
		}
		i = t.next(i)
	}
	return i
}

func references(src string, t tokens, decls bindings, ignored ...string) (bindings, error) {
	locals, methods := localBindings(t)
	used := bindings{}
	for i, tok := range t {
		name := tok.text
		if tok.kind != 'i' || slices.Contains(ignored, name) || methods[i] || t.text(i-1) == "." || t.text(i-1) == "?." ||
			memberStart(t, i) && (t.text(i+1) == ":" || t.text(i+1) == "?" && t.text(i+2) == ":") ||
			slices.ContainsFunc(locals[name], func(s scope) bool { return i >= s.start && i < s.end }) {
			continue
		}
		if b, ok := decls[name]; ok {
			used[name] = b
		} else if !languageWord(name) && !strings.Contains(globalNames, " "+name+" ") {
			return nil, fmt.Errorf("line %d: unresolved name %s", sourceLine(src, tok.start), name)
		}
	}
	return used, nil
}

func importHeader(used bindings) string {
	byModule := map[string][]string{}
	for _, local := range slices.Sorted(maps.Keys(used)) {
		b := used[local]
		item := b.imported
		if item != local {
			item += " as " + local
		}
		if b.typeOnly {
			item = "type " + item
		}
		byModule[b.from] = append(byModule[b.from], item)
	}
	var out strings.Builder
	for _, module := range slices.Sorted(maps.Keys(byModule)) {
		items := byModule[module]
		lead := "import "
		if !slices.ContainsFunc(items, func(s string) bool { return !strings.HasPrefix(s, "type ") }) {
			lead = "import type "
			for i := range items {
				items[i] = strings.TrimPrefix(items[i], "type ")
			}
		}
		line := fmt.Sprintf("%s{ %s } from %q;\n", lead, strings.Join(items, ", "), module)
		if len(line) <= 101 {
			out.WriteString(line)
			continue
		}
		out.WriteString(lead + "{\n")
		for _, item := range items {
			fmt.Fprintf(&out, "  %s,\n", item)
		}
		fmt.Fprintf(&out, "} from %q;\n", module)
	}
	if out.Len() != 0 {
		out.WriteByte('\n')
	}
	return out.String()
}

func toolPrefix(name string) string {
	return "export function " + name + "() {\n" + toolIndent + "return "
}

func toolSpecifier(p string) string { return "./" + strings.TrimSuffix(path.Base(p), ".ts") }

type runPiece struct{ path, marker, text string }

func framePieces(src string, f frame, entries []entry, replacements []string, catalogue string) []runPiece {
	var pieces []runPiece
	cursor := f.start
	for i, e := range entries {
		lo, hi := lineStart(src, e.start), lineEnd(src, e.end)
		if cursor < lo {
			pieces = append(pieces, runPiece{catalogue, marker + catalogue, src[cursor:lo]})
		}
		text := src[lo:e.start] + replacements[i] + src[e.end:hi]
		pieces = append(pieces, runPiece{e.path, e.indent + marker + e.path, text})
		cursor = hi
	}
	if cursor < f.end {
		pieces = append(pieces, runPiece{catalogue, marker + catalogue, src[cursor:f.end]})
	}
	return pieces
}

func splitFiles(src string, registry table) ([]record, error) {
	if strings.ContainsRune(src, '\x00') {
		return nil, fmt.Errorf("input contains a NUL byte")
	}
	t, err := scan(src)
	if err != nil {
		return nil, err
	}
	f, ok := findFrame(src, t)
	catalogue := registry.path(frameName)
	if !ok {
		if slices.Contains(strings.Split(src, "\n"), marker+catalogue) {
			return []record{{sharedPath, src}}, nil
		}
		return nil, fmt.Errorf("cannot find the %s array declaration", frameName)
	}
	entries, err := arrayEntries(src, t, f, registry, true)
	if err != nil {
		return nil, err
	}
	decls, err := sourceBindings(t, f)
	if err != nil {
		return nil, err
	}
	if spec, ok := decls["DispatchToolSpec"]; !ok || !spec.typeOnly {
		return nil, fmt.Errorf("cannot resolve the DispatchToolSpec type")
	}
	var files []record
	var names []string
	for _, e := range entries {
		body, err := reindent(src[e.start:e.end], e.indent, toolIndent)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", e.name, err)
		}
		tokens, err := scan(body)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", e.name, err)
		}
		used, err := references(body, tokens, decls)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", e.name, err)
		}
		used["DispatchToolSpec"] = decls["DispatchToolSpec"]
		files = append(files, record{e.path, importHeader(used) + toolPrefix(e.name) + body + toolSuffix})
		names = append(names, e.name+"()")
	}
	pieces := framePieces(src, f, entries, names, catalogue)
	var body, skeleton strings.Builder
	helpers := src[:f.start]
	skeleton.WriteString(marker + helpersPath + "\n")
	for _, piece := range pieces {
		body.WriteString(piece.text)
		skeleton.WriteString(piece.marker + "\n")
	}
	if tail := src[f.end:]; tail != "" {
		helpers += marker + catalogue + "\n" + tail
		skeleton.WriteString(marker + helpersPath + "\n")
	}
	catalogueSrc := body.String()
	frameTokens, err := scan(catalogueSrc)
	if err != nil {
		return nil, err
	}
	for _, e := range entries {
		if _, conflicts := decls[e.name]; conflicts {
			return nil, fmt.Errorf("tool name %s conflicts with a source binding in the catalogue", e.name)
		}
		decls[e.name] = binding{toolSpecifier(e.path), e.name, false}
	}
	imports, err := references(catalogueSrc, frameTokens, decls, frameName, f.builder)
	if err != nil {
		return nil, fmt.Errorf("catalogue: %w", err)
	}
	files = append(files,
		record{helpersPath, helpers},
		record{catalogue, importHeader(imports) + catalogueSrc},
		record{sharedPath, skeleton.String()},
	)
	return files, nil
}
