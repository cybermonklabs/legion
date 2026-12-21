package ciruns

import (
	"fmt"
	"path"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"mvdan.cc/sh/v3/syntax"
)

// An expression may span lines, as GitHub's reader takes it.
var ghExpr = regexp.MustCompile(`(?s)\$\{\{.*?\}\}`)

// span is an expression that held lines newlines, put on one line ending at offset at of the
// text with holes.
type span struct{ at, lines int }

// stepText follows the `run:` text of a step, run in frame f. GitHub puts each expression's value
// in that text before the shell reads it, so each expression becomes one word on one line; spans
// keeps the lines it took, so a line read after it is the file's. A script's text is the shell's
// as it is: GitHub reads no expression there.
func (w *Walk) stepText(t string, f frame) {
	here := f.here()
	if here == "" {
		here = "."
	}
	var b strings.Builder
	var spans []span
	last := 0
	for _, m := range ghExpr.FindAllStringIndex(t, -1) {
		b.WriteString(t[last:m[0]])
		switch strings.TrimSpace(t[m[0]+3 : m[1]-2]) {
		case "github.workspace":
			b.WriteString(".")
		case "github.action_path":
			b.WriteString(here)
		default:
			b.WriteString(Hole)
		}
		if n := strings.Count(t[m[0]:m[1]], "\n"); n > 0 {
			spans = append(spans, span{at: b.Len(), lines: n})
		}
		last = m[1]
	}
	b.WriteString(t[last:])
	w.text(b.String(), spans, f)
}

// Text follows the commands of shell text, run in frame f.
func (w *Walk) Text(t string, f frame) {
	w.text(t, nil, f)
}

func (w *Walk) text(t string, spans []span, f frame) {
	s := &shell{w: w, f: f, src: t, spans: spans, funcs: map[string]*syntax.Stmt{}, called: map[string]bool{},
		assigns: map[string][]source{}, memo: map[string]*value{}, files: map[string]string{}, vals: map[string]*value{}}
	file, err := syntax.NewParser(syntax.Variant(syntax.LangBash)).Parse(strings.NewReader(t), "")
	if err != nil {
		w.unparsed(f, s, err)
		return
	}
	if s.f.env == nil {
		s.f.env = map[string]string{}
	}
	s.prepass(file)
	s.stmts(file.Stmts)
	s.uncalled()
}

// uncalled reads the body of each function that no call of the text reached, such as a trap's
// handler or one that another file calls, with no arguments. No call binds what such a body runs,
// and a runner with no argument would select every file, so each run it starts is listed as not
// followed.
func (s *shell) uncalled() {
	names := make([]string, 0, len(s.funcs))
	for name := range s.funcs {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		if s.called[name] {
			continue
		}
		s.called[name] = true
		from := len(s.w.Invocations)
		saved, at := s.f, s.at
		s.f.args = nil
		s.f.depth++
		s.abstract++
		s.stmt(s.funcs[name])
		s.abstract--
		s.f, s.at = saved, at
		for i := from; i < len(s.w.Invocations); i++ {
			if inv := &s.w.Invocations[i]; !inv.Review && !inv.NotFollowed {
				inv.NotFollowed = true
				inv.Env = map[string]string{}
				inv.Files = "selection not read: the body of " + name + "(), which no call in its text reaches"
			}
		}
	}
}

// unparsed lists shell text that does not parse, which the walk cannot follow, with the file and
// line of the parser's stop and its reason, so that the text is not passed over unseen.
func (w *Walk) unparsed(f frame, s *shell, err error) {
	line := f.line
	var pos syntax.Pos
	switch e := err.(type) {
	case syntax.ParseError:
		pos = e.Pos
	case syntax.LangError:
		pos = e.Pos
	}
	if pos.IsValid() {
		line = s.fileLine(pos)
	}
	at := f.file
	if line > 0 {
		at += ":" + strconv.Itoa(line)
	}
	_, why, _ := strings.Cut(err.Error(), ": ")
	w.Invocations = append(w.Invocations, Invocation{Runner: "bash", Where: f.where, Cwd: dotted(f.cwd),
		Args: []string{"bash"}, Files: "shell text not followed: " + at + ": " + why, Why: f.why, Review: true})
}

// source is one place that sets a variable, at offset pos of the text.
type source struct {
	word   *syntax.Word
	array  *syntax.ArrayExpr
	text   *string
	items  []*syntax.Word
	elem   *syntax.Word
	loop   string
	append bool
	split  bool
	pos    int
}

// value is what a variable holds: each literal it can hold (one list of words a variant), and
// whether every source was read.
type value struct {
	variants [][]string
	known    bool
	busy     bool
}

type shell struct {
	w       *Walk
	f       frame
	src     string
	funcs   map[string]*syntax.Stmt
	called  map[string]bool // each function whose body a call of the text has read
	assigns map[string][]source
	memo    map[string]*value
	files   map[string]string
	quiet   bool
	// looped holds each array append inside a for loop over words, which the loop's own source
	// reads one item at a time.
	looped map[*syntax.Assign]bool
	// vals holds each variable's value from the assignment the run last reached (decide.go); at is
	// the offset of the statement it runs. abstract counts the constructs it reads every branch
	// of, loops the loops it runs pass by pass, and ctl is "continue" while a pass ends early.
	vals     map[string]*value
	at       int
	abstract int
	loops    int
	ctl      string
	// line is the file line of the simple command being read.
	line int
	// spans are the expressions of a step's text that held newlines (stepText).
	spans []span
}

// lineOf is the file line of a statement of the text.
func (s *shell) lineOf(st *syntax.Stmt) int {
	if st == nil {
		return s.f.line
	}
	return s.fileLine(st.Pos())
}

// fileLine is the file line of a position of the text: in nested text, the line of the statement
// that holds it.
func (s *shell) fileLine(p syntax.Pos) int {
	if s.f.nested || s.f.line == 0 {
		return s.f.line
	}
	line := s.f.line + int(p.Line()) - 1
	for _, sp := range s.spans {
		if uint(sp.at) <= p.Offset() {
			line += sp.lines
		}
	}
	return line
}

func (s *shell) prepass(file *syntax.File) {
	syntax.Walk(file, func(n syntax.Node) bool {
		switch n := n.(type) {
		case *syntax.FuncDecl:
			if n.Name != nil {
				s.funcs[n.Name.Value] = n.Body
			}
		case *syntax.ForClause:
			if it, ok := n.Loop.(*syntax.WordIter); ok {
				s.assigns[it.Name.Value] = append(s.assigns[it.Name.Value], source{items: it.Items, split: true, pos: int(n.Pos().Offset())})
				syntax.Walk(&syntax.File{Stmts: n.Do}, func(m syntax.Node) bool {
					if a, ok := m.(*syntax.Assign); ok && a.Append && a.Array != nil {
						if s.looped == nil {
							s.looped = map[*syntax.Assign]bool{}
						}
						s.looped[a] = true
						for _, e := range a.Array.Elems {
							s.assigns[a.Name.Value] = append(s.assigns[a.Name.Value], source{items: it.Items, elem: e.Value, loop: it.Name.Value, append: true, split: true, pos: int(a.Pos().Offset())})
						}
					}
					return true
				})
			}
		case *syntax.Stmt:
			s.prepassStmt(n)
		case *syntax.DeclClause:
			for _, a := range n.Args {
				s.addAssign(a)
			}
		}
		return true
	})
}

func (s *shell) addAssign(a *syntax.Assign) {
	if a.Name == nil || s.looped[a] || a.Naked && a.Value == nil && a.Array == nil {
		return
	}
	name := a.Name.Value
	pos := int(a.Pos().Offset())
	if a.Array != nil {
		s.assigns[name] = append(s.assigns[name], source{array: a.Array, append: a.Append, pos: pos})
		return
	}
	if a.Value == nil {
		empty := ""
		s.assigns[name] = append(s.assigns[name], source{text: &empty, pos: pos})
		return
	}
	s.assigns[name] = append(s.assigns[name], source{word: a.Value, append: a.Append, pos: pos})
}

func (s *shell) prepassStmt(st *syntax.Stmt) {
	call, ok := st.Cmd.(*syntax.CallExpr)
	if !ok {
		return
	}
	if len(call.Args) == 0 {
		for _, a := range call.Assigns {
			s.addAssign(a)
		}
		return
	}
	if call.Args[0].Lit() != "read" {
		return
	}
	var names []string
	array := false
	for i := 1; i < len(call.Args); i++ {
		word := call.Args[i].Lit()
		switch {
		case word == "-a":
			array = true
		case word == "-d" || word == "-p" || word == "-n" || word == "-t" || word == "-u":
			i++
		case strings.HasPrefix(word, "-"):
		default:
			names = append(names, word)
		}
	}
	if len(names) != 1 {
		return
	}
	pos := int(st.Pos().Offset())
	for _, r := range st.Redirs {
		switch r.Op {
		case syntax.Hdoc, syntax.DashHdoc:
			body := s.hdocBody(r)
			s.assigns[names[0]] = append(s.assigns[names[0]], source{text: &body, pos: pos})
		case syntax.WordHdoc:
			s.assigns[names[0]] = append(s.assigns[names[0]], source{word: r.Word, split: array, pos: pos})
		}
	}
}

func (s *shell) slice(w *syntax.Word) string {
	if w == nil {
		return ""
	}
	start, end := w.Pos().Offset(), w.End().Offset()
	if int(end) > len(s.src) || start > end {
		return ""
	}
	return s.src[start:end]
}

// hdocBody is a here-document's text as the command reads it: under an unquoted delimiter the
// shell reads a backslash before $, `, \ and a newline as a quote.
func (s *shell) hdocBody(r *syntax.Redirect) string {
	body := s.slice(r.Hdoc)
	if r.Word != nil && len(r.Word.Parts) == 1 {
		if lit, ok := r.Word.Parts[0].(*syntax.Lit); ok && !strings.Contains(lit.Value, `\`) {
			return unescape(body, "$`\\\n")
		}
	}
	return body
}

// unescape reads a literal's backslashes as the shell does: outside quotes before any character,
// and in double quotes or an unquoted here-document only before the characters of special. A
// backslash before a newline joins the lines.
func unescape(v, special string) string {
	if !strings.Contains(v, `\`) {
		return v
	}
	var b strings.Builder
	for i := 0; i < len(v); i++ {
		if v[i] == '\\' && i+1 < len(v) && (special == "" || strings.IndexByte(special, v[i+1]) >= 0) {
			i++
			if v[i] != '\n' {
				b.WriteByte(v[i])
			}
			continue
		}
		b.WriteByte(v[i])
	}
	return b.String()
}

// literal says whether a value names a fixed string: one the walk knows, or a path outside the
// checkout. A $ that starts no variable or parameter is a character.
func (s *shell) literal(v string) bool {
	return s.fixed(v) || isOutside(v)
}

// lookup reads a variable the text sets: its variants, and whether every source was read. It reads
// the value the run's last assignment gave, and a variable whose every assignment comes later in
// the text as not set; in a construct whose every branch it reads, every value its assignments
// give.
func (s *shell) lookup(name string) *value {
	if v, ok := s.vals[name]; ok {
		return v
	}
	if s.abstract == 0 && s.pending(name) {
		return nil
	}
	if v, ok := s.memo[name]; ok {
		if v.busy {
			return &value{}
		}
		return v
	}
	srcs, ok := s.assigns[name]
	if !ok {
		return nil
	}
	v := &value{busy: true}
	s.memo[name] = v
	quiet := s.quiet
	s.quiet = true
	variants := [][]string{nil}
	known := true
	for _, src := range srcs {
		var vals [][]string
		switch {
		case src.text != nil:
			vals = [][]string{{*src.text}}
		case src.array != nil:
			var words []string
			for _, e := range src.array.Elems {
				words = append(words, s.fields(e.Value)...)
			}
			vals = [][]string{words}
		case src.elem != nil:
			for _, items := range s.itemVariants(src.items) {
				var words []string
				for _, item := range items {
					words = append(words, s.withVar(src.loop, item, func() string { return s.word(src.elem) }))
				}
				vals = append(vals, words)
			}
		case src.items != nil:
			for _, items := range s.itemVariants(src.items) {
				for _, item := range items {
					vals = append(vals, []string{item})
				}
			}
		default:
			text := s.word(src.word)
			if src.split {
				vals = [][]string{strings.Fields(text)}
			} else {
				vals = [][]string{{text}}
			}
		}
		for _, val := range vals {
			for _, x := range val {
				if !s.literal(x) {
					known = false
				}
			}
		}
		if src.append {
			var next [][]string
			for _, old := range variants {
				for _, val := range vals {
					next = append(next, append(append([]string(nil), old...), val...))
				}
			}
			variants = next
		} else if len(variants) == 1 && variants[0] == nil {
			variants = vals
		} else {
			variants = append(variants, vals...)
		}
		if len(variants) > 16 {
			variants = variants[:16]
		}
	}
	s.quiet = quiet
	v.busy = false
	v.variants = dedupe(variants)
	v.known = known
	return v
}

func dedupe(vs [][]string) [][]string {
	seen := map[string]bool{}
	var out [][]string
	for _, v := range vs {
		key := strings.Join(v, "\x00")
		if !seen[key] {
			seen[key] = true
			out = append(out, v)
		}
	}
	return out
}

func (s *shell) itemVariants(items []*syntax.Word) [][]string {
	out := [][]string{nil}
	for _, it := range items {
		var next [][]string
		for _, alt := range s.wordVariants(it) {
			for _, prev := range out {
				next = append(next, append(append([]string(nil), prev...), strings.Fields(alt)...))
			}
		}
		out = next
	}
	return out
}

func (s *shell) withVar(name, val string, fn func() string) string {
	saved, had := s.vals[name]
	s.vals[name] = &value{variants: [][]string{{val}}, known: s.literal(val)}
	out := fn()
	if had {
		s.vals[name] = saved
	} else {
		delete(s.vals, name)
	}
	return out
}

// single is a variable's one literal value.
func (s *shell) single(name string) (string, bool) {
	v := s.lookup(name)
	if v == nil || !v.known || len(v.variants) != 1 || len(v.variants[0]) != 1 {
		return "", false
	}
	return v.variants[0][0], true
}

func (s *shell) envValue(name string) (string, bool) {
	if v, ok := s.f.env[name]; ok && s.literal(v) && !strings.Contains(v, "${{") {
		return v, true
	}
	return "", false
}

// param reads a parameter expansion; one that the text does not fix stays as $NAME.
func (s *shell) param(p *syntax.ParamExp) string {
	if p.Param == nil {
		return Hole
	}
	if v, ok := s.decidedParam(p); ok {
		return v
	}
	name := p.Param.Value
	raw := "$" + name
	if !p.Short {
		raw = "${" + name + "}"
	}
	val, ok := "", false
	switch {
	case len(name) == 1 && name[0] >= '1' && name[0] <= '9':
		if i := int(name[0] - '0'); i <= len(s.f.args) {
			val, ok = s.f.args[i-1], true
		}
	case name == "@" || name == "*":
		val, ok = strings.Join(s.f.args, " "), true
	case name == "0" || name == "BASH_SOURCE":
		val, ok = s.f.self, s.f.self != ""
	case name == "GITHUB_WORKSPACE":
		val, ok = ".", true
	case name == "GITHUB_ACTION_PATH":
		val, ok = s.f.here(), true
		if val == "" {
			val = "."
		}
	default:
		v := s.lookup(name)
		switch {
		case v == nil:
			val, ok = s.envValue(name)
		case len(v.variants) == 1 && (v.known || len(v.variants[0]) == 1 && !strings.Contains(v.variants[0][0], Hole)):
			val, ok = strings.Join(v.variants[0], " "), true
		}
	}
	if p.Exp != nil {
		switch p.Exp.Op {
		case syntax.DefaultUnset, syntax.DefaultUnsetOrNull:
			_, set := s.f.env[name]
			if !ok && s.lookup(name) == nil && !set || ok && val == "" && p.Exp.Op == syntax.DefaultUnsetOrNull {
				return s.word(p.Exp.Word)
			}
			if !ok {
				// A set variable whose value the walk does not know can be empty, so which side
				// the expansion takes is not known: it stays as written, its default with it.
				return s.text(p)
			}
		case syntax.AlternateUnset, syntax.AlternateUnsetOrNull:
			if _, set := s.f.env[name]; ok || set {
				return s.word(p.Exp.Word)
			}
			return ""
		case syntax.RemSmallSuffix, syntax.RemLargeSuffix:
			if ok && s.word(p.Exp.Word) == "/*" {
				return path.Dir(val)
			}
			return raw
		default:
			return raw
		}
	}
	if !ok {
		return raw
	}
	return val
}

// word reads a word as one string.
func (s *shell) word(w *syntax.Word) string {
	if w == nil {
		return ""
	}
	var b strings.Builder
	for _, part := range w.Parts {
		b.WriteString(s.part(part))
	}
	return b.String()
}

func (s *shell) part(part syntax.WordPart) string {
	switch p := part.(type) {
	case *syntax.Lit:
		return unescape(p.Value, "")
	case *syntax.SglQuoted:
		if p.Dollar {
			return unANSIC(p.Value)
		}
		return p.Value
	case *syntax.DblQuoted:
		var b strings.Builder
		for _, q := range p.Parts {
			if lit, ok := q.(*syntax.Lit); ok {
				b.WriteString(unescape(lit.Value, "$`\"\\\n"))
				continue
			}
			b.WriteString(s.part(q))
		}
		return b.String()
	case *syntax.ParamExp:
		return s.param(p)
	case *syntax.CmdSubst:
		return s.subst(p)
	}
	return Hole
}

// wordVariants reads a word once for each value of a variable that the text sets more than once.
func (s *shell) wordVariants(w *syntax.Word) []string {
	var multi string
	syntax.Walk(w, func(n syntax.Node) bool {
		if p, ok := n.(*syntax.ParamExp); ok && p.Param != nil && multi == "" {
			if v := s.lookup(p.Param.Value); v != nil && v.known && len(v.variants) > 1 {
				multi = p.Param.Value
			}
		}
		return true
	})
	if multi == "" {
		return []string{s.word(w)}
	}
	var out []string
	for _, variant := range s.lookup(multi).variants {
		out = append(out, s.withVar(multi, strings.Join(variant, " "), func() string { return s.word(w) }))
	}
	return out
}

// fields reads a command word as the words it gives: "$@" gives the arguments, an array's
// "${a[@]}" its elements, and an unquoted expansion the fields it splits into.
func (s *shell) fields(w *syntax.Word) []string {
	if len(w.Parts) == 1 {
		p := w.Parts[0]
		if dq, ok := p.(*syntax.DblQuoted); ok && len(dq.Parts) == 1 {
			p = dq.Parts[0]
		}
		if pe, ok := p.(*syntax.ParamExp); ok && pe.Param != nil {
			name := pe.Param.Value
			if name == "@" || name == "*" {
				return append([]string(nil), s.f.args...)
			}
			if pe.Index != nil && pe.Excl && whole(pe) {
				if keys, ok := s.keys(name); ok {
					return keys
				}
			}
			if s.allElements(pe) {
				if v := s.lookup(name); v != nil && v.known && len(v.variants) == 1 {
					return append([]string(nil), v.variants[0]...)
				}
			}
		}
	}
	return s.split(w, s.word(w))
}

// split gives the fields of a word's value: a word with no quotes that holds an expansion splits
// on blanks and newlines, as the shell splits it; any other word is one field.
func (s *shell) split(w *syntax.Word, v string) []string {
	expands := false
	for _, p := range w.Parts {
		switch p.(type) {
		case *syntax.SglQuoted, *syntax.DblQuoted:
			return []string{v}
		case *syntax.ParamExp, *syntax.CmdSubst:
			expands = true
		}
	}
	if !expands {
		return []string{v}
	}
	return strings.Fields(v)
}

// arrayVariants gives the elements of each value of an array that a lone "${a[@]}" expands, where
// the text sets the array more than one way; nil for any other word.
func (s *shell) arrayVariants(w *syntax.Word) [][]string {
	if len(w.Parts) != 1 {
		return nil
	}
	p := w.Parts[0]
	if dq, ok := p.(*syntax.DblQuoted); ok && len(dq.Parts) == 1 {
		p = dq.Parts[0]
	}
	if pe, ok := p.(*syntax.ParamExp); ok && pe.Param != nil && s.allElements(pe) {
		if v := s.lookup(pe.Param.Value); v != nil && v.known && len(v.variants) > 1 {
			return v.variants
		}
	}
	return nil
}

// allElements says whether an expansion of an array gives every element: ${a[@]} and ${a[*]} do,
// and an element, the indices and the length are read apart.
func (s *shell) allElements(pe *syntax.ParamExp) bool {
	return pe.Index != nil && whole(pe) && !pe.Excl && !pe.Length
}

// subst reads a command substitution: the script's directory, a directory it changes to, or the
// repository's root; any other one runs and is a hole.
func (s *shell) subst(cs *syntax.CmdSubst) string {
	if v, ok := s.substValue(cs.Stmts); ok {
		return v
	}
	if !s.quiet {
		cwd := s.f.cwd
		s.abstract++
		s.stmts(cs.Stmts)
		s.abstract--
		s.f.cwd = cwd
	}
	return Hole
}

func (s *shell) substValue(stmts []*syntax.Stmt) (string, bool) {
	if len(stmts) == 1 {
		if v, ok := s.decidedSubst(stmts[0]); ok {
			return v, true
		}
	}
	var calls [][]*syntax.Word
	for _, st := range stmts {
		switch c := st.Cmd.(type) {
		case *syntax.CallExpr:
			calls = append(calls, c.Args)
		case *syntax.BinaryCmd:
			x, okx := c.X.Cmd.(*syntax.CallExpr)
			y, oky := c.Y.Cmd.(*syntax.CallExpr)
			if !okx || !oky || c.Op != syntax.AndStmt {
				return "", false
			}
			calls = append(calls, x.Args, y.Args)
		default:
			return "", false
		}
	}
	words := func(args []*syntax.Word) []string {
		var out []string
		for _, a := range args {
			if lit := s.word(a); lit != "--" {
				out = append(out, lit)
			}
		}
		return out
	}
	for _, c := range calls {
		for _, a := range words(c) {
			if strings.Contains(a, Hole) {
				return "", false
			}
		}
	}
	if len(calls) == 2 {
		first, second := words(calls[0]), words(calls[1])
		if len(first) == 2 && first[0] == "cd" && len(second) >= 1 && second[0] == "pwd" {
			if strings.Contains(first[1], "$") {
				return "", false
			}
			return path.Clean(first[1]), true
		}
		return "", false
	}
	if len(calls) != 1 {
		return "", false
	}
	argv := words(calls[0])
	switch {
	case len(argv) == 2 && argv[0] == "dirname" && !strings.Contains(argv[1], "$"):
		return dotted(dirOf(path.Clean(argv[1]))), true
	case len(argv) == 1 && argv[0] == "pwd":
		return dotted(s.f.cwd), true
	case len(argv) == 3 && argv[0] == "git" && argv[1] == "rev-parse" && argv[2] == "--show-toplevel":
		return ".", true
	}
	return "", false
}

func dotted(d string) string {
	if d == "" {
		return "."
	}
	return d
}
func (s *shell) stmts(list []*syntax.Stmt) result {
	r := unknown
	for _, st := range list {
		if s.ctl != "" {
			return unknown
		}
		r = s.stmt(st)
	}
	return r
}

func (s *shell) stmt(st *syntax.Stmt) result {
	if s.ctl != "" {
		return unknown
	}
	if s.decided() {
		return s.run(st)
	}
	switch c := st.Cmd.(type) {
	case *syntax.CallExpr:
		s.call(c, st)
	case *syntax.BinaryCmd:
		s.stmt(c.X)
		s.stmt(c.Y)
	case *syntax.Block:
		s.stmts(c.Stmts)
	case *syntax.Subshell:
		cwd := s.f.cwd
		s.stmts(c.Stmts)
		s.f.cwd = cwd
	case *syntax.IfClause:
		for cl := c; cl != nil; cl = cl.Else {
			s.stmts(cl.Cond)
			s.stmts(cl.Then)
		}
	case *syntax.WhileClause:
		args := s.f.args
		s.stmts(c.Cond)
		s.stmts(c.Do)
		if stop, ok := shiftsUntil(c); ok {
			s.f.args = nil
			if i := index(args, stop); i >= 0 {
				s.f.args = args[i:]
			}
		}
	case *syntax.ForClause:
		s.stmts(c.Do)
	case *syntax.CaseClause:
		for _, item := range c.Items {
			s.stmts(item.Stmts)
		}
	case *syntax.FuncDecl:
		// command reads the body where a call reaches it, with that call's arguments.
	case *syntax.TimeClause:
		if c.Stmt != nil {
			s.stmt(c.Stmt)
		}
	case *syntax.DeclClause:
		for _, a := range c.Args {
			if a.Value != nil {
				v := s.word(a.Value)
				if c.Variant.Value == "export" && a.Name != nil {
					s.f.env = copyEnv(s.f.env)
					s.f.env[a.Name.Value] = v
				}
			}
		}
	}
	return unknown
}

// shiftsUntil reads an option loop, `while [ "$1" != STOP ]; do …; shift …; done` (the test may
// stand beside others joined by &&, such as [ "$#" -gt 0 ]): the loop ends with the positional
// arguments starting at STOP, which the walk, reading the body once, cannot count.
func shiftsUntil(c *syntax.WhileClause) (string, bool) {
	if c.Until || len(c.Cond) != 1 {
		return "", false
	}
	shifts := false
	syntax.Walk(&syntax.File{Stmts: c.Do}, func(n syntax.Node) bool {
		if call, ok := n.(*syntax.CallExpr); ok && len(call.Args) > 0 && call.Args[0].Lit() == "shift" {
			shifts = true
		}
		return !shifts
	})
	if !shifts {
		return "", false
	}
	var tests []syntax.Command
	var leaves func(st *syntax.Stmt)
	leaves = func(st *syntax.Stmt) {
		if b, ok := st.Cmd.(*syntax.BinaryCmd); ok && b.Op == syntax.AndStmt {
			leaves(b.X)
			leaves(b.Y)
			return
		}
		tests = append(tests, st.Cmd)
	}
	leaves(c.Cond[0])
	for _, t := range tests {
		var x, y syntax.TestExpr
		switch t := t.(type) {
		case *syntax.CallExpr:
			a := t.Args
			if len(a) == 5 && a[0].Lit() == "[" && a[2].Lit() == "!=" && a[4].Lit() == "]" || len(a) == 4 && a[0].Lit() == "test" && a[2].Lit() == "!=" {
				x, y = a[1], a[3]
			}
		case *syntax.TestClause:
			if b, ok := t.X.(*syntax.BinaryTest); ok && b.Op == syntax.TsNoMatch {
				x, y = b.X, b.Y
			}
		}
		xw, _ := x.(*syntax.Word)
		yw, _ := y.(*syntax.Word)
		if xw == nil || yw == nil || !firstArg(xw) {
			continue
		}
		if stop, ok := literalWord(yw); ok {
			return stop, true
		}
	}
	return "", false
}

// firstArg says whether a word is $1 alone: bare, quoted, or ${1:-} or ${1-} with no default.
func firstArg(w *syntax.Word) bool {
	if len(w.Parts) != 1 {
		return false
	}
	p := w.Parts[0]
	if dq, ok := p.(*syntax.DblQuoted); ok && len(dq.Parts) == 1 {
		p = dq.Parts[0]
	}
	pe, ok := p.(*syntax.ParamExp)
	if !ok || pe.Param == nil || pe.Param.Value != "1" || pe.Index != nil || pe.Slice != nil || pe.Repl != nil || pe.Length || pe.Excl {
		return false
	}
	if pe.Exp == nil {
		return true
	}
	return (pe.Exp.Op == syntax.DefaultUnset || pe.Exp.Op == syntax.DefaultUnsetOrNull) && (pe.Exp.Word == nil || len(pe.Exp.Word.Parts) == 0)
}

// literalWord is the text of a word that holds no expansion, quoted or not.
func literalWord(w *syntax.Word) (string, bool) {
	var b strings.Builder
	for _, p := range w.Parts {
		switch p := p.(type) {
		case *syntax.Lit:
			b.WriteString(p.Value)
		case *syntax.SglQuoted:
			b.WriteString(p.Value)
		case *syntax.DblQuoted:
			for _, q := range p.Parts {
				lit, ok := q.(*syntax.Lit)
				if !ok {
					return "", false
				}
				b.WriteString(lit.Value)
			}
		default:
			return "", false
		}
	}
	return b.String(), true
}

func copyEnv(env map[string]string) map[string]string {
	out := make(map[string]string, len(env)+1)
	for k, v := range env {
		out[k] = v
	}
	return out
}

// heredoc is the body of a here-document fed to a statement.
func (s *shell) heredoc(st *syntax.Stmt) (string, bool) {
	if st == nil {
		return "", false
	}
	for _, r := range st.Redirs {
		if r.Op == syntax.Hdoc || r.Op == syntax.DashHdoc {
			return s.hdocBody(r), true
		}
	}
	return "", false
}

func (s *shell) call(c *syntax.CallExpr, st *syntax.Stmt) result {
	if len(c.Args) == 0 {
		for _, a := range c.Assigns {
			switch {
			case s.decided():
				s.assign(a)
			case a.Value != nil:
				s.word(a.Value)
			}
		}
		return unknown
	}
	env := s.f.env
	if len(c.Assigns) > 0 {
		env = copyEnv(env)
		for _, a := range c.Assigns {
			if a.Name != nil && a.Value != nil {
				env[a.Name.Value] = s.word(a.Value)
			}
		}
	}
	variants := s.argVariants(c.Args)
	r := unknown
	for i, argv := range variants {
		x := s.command(argv, env, st)
		if i == 0 {
			r = x
		} else if x != r {
			r = unknown
		}
	}
	return r
}

// argVariants reads command words once for each value of a variable that the text sets more than
// once.
func (s *shell) argVariants(args []*syntax.Word) [][]string {
	variants := [][]string{nil}
	for _, a := range args {
		var next [][]string
		alts := s.wordVariants(a)
		elems := s.arrayVariants(a)
		for _, prev := range variants {
			for i, alt := range alts {
				words := s.fields(a)
				switch {
				case elems != nil:
					words = elems[i]
				case len(alts) > 1 || i > 0:
					words = s.split(a, alt)
				}
				next = append(next, append(append([]string(nil), prev...), words...))
			}
		}
		variants = next
		if len(variants) > 16 {
			variants = variants[:16]
		}
	}
	return dedupe(variants)
}

var skipWords = map[string]bool{"!": true, "time": true, "exec": true, "command": true, "env": true, "sudo": true,
	"nohup": true, "builtin": true, "eval": true, "setsid": true}

var assignWord = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*=`)

// command follows one simple command.
func (s *shell) command(argv []string, env map[string]string, st *syntax.Stmt) result {
	s.line = s.lineOf(st)
	if len(argv) > 1 && (argv[0] == "which" || argv[0] == "type" || argv[0] == "hash" || argv[0] == "command" && (argv[1] == "-v" || argv[1] == "-V")) {
		return unknown
	}
	for len(argv) > 0 {
		switch {
		case skipWords[argv[0]]:
			isEnv := argv[0] == "env"
			argv = argv[1:]
			for len(argv) > 0 && strings.HasPrefix(argv[0], "-") {
				if argv[0] == "-u" || argv[0] == "--unset" {
					if isEnv && s.decided() && len(argv) > 1 {
						env = copyEnv(env)
						delete(env, argv[1])
					}
					argv = argv[1:]
				}
				argv = argv[1:]
			}
			continue
		case assignWord.MatchString(argv[0]):
			env = copyEnv(env)
			k, v, _ := strings.Cut(argv[0], "=")
			env[k] = v
			argv = argv[1:]
			continue
		case argv[0] == "nice":
			argv = argv[1:]
			if len(argv) > 1 && argv[0] == "-n" {
				argv = argv[2:]
			}
			continue
		case argv[0] == "timeout":
			argv = argv[1:]
			for len(argv) > 0 && strings.HasPrefix(argv[0], "-") {
				if argv[0] == "-k" || argv[0] == "-s" || argv[0] == "--kill-after" || argv[0] == "--signal" {
					argv = argv[1:]
				}
				if len(argv) > 0 {
					argv = argv[1:]
				}
			}
			if len(argv) > 0 {
				argv = argv[1:]
			}
			continue
		}
		break
	}
	if len(argv) == 0 {
		return unknown
	}
	if s.decided() {
		switch argv[0] {
		case "[":
			if argv[len(argv)-1] == "]" {
				return s.test(argv[1 : len(argv)-1])
			}
			return unknown
		case "test":
			return s.test(argv[1:])
		case "continue":
			if s.loops > 0 {
				s.ctl = "continue"
			}
			return unknown
		}
	}
	switch argv[0] {
	case "shift":
		n := 1
		if len(argv) > 1 {
			if v, err := strconv.Atoi(argv[1]); err == nil {
				n = v
			}
		}
		if n > len(s.f.args) {
			n = len(s.f.args)
		}
		s.f.args = s.f.args[n:]
		s.memo = map[string]*value{}
		return unknown
	case "cd":
		if len(argv) > 1 {
			target := argv[1]
			if target == "--" && len(argv) > 2 {
				target = argv[2]
			}
			if d := norm(s.f.cwd, target); d != "" && s.w.g.Dirs[d] || target == "." {
				s.f.cwd = d
			} else if norm(s.f.cwd, target) == "." {
				s.f.cwd = ""
			}
		}
		return unknown
	case "cat", "tee":
		if body, ok := s.heredoc(st); ok {
			for _, r := range st.Redirs {
				if r.Op == syntax.RdrOut || r.Op == syntax.AppOut {
					s.files[s.word(r.Word)] = body
				}
			}
			if argv[0] == "tee" && len(argv) > 1 {
				s.files[argv[len(argv)-1]] = body
			}
		}
		return unknown
	}
	if body, ok := s.funcs[argv[0]]; ok && s.f.depth < 4 {
		s.called[argv[0]] = true
		if key := s.callKey(argv, env, body); !s.w.seen[key] {
			s.w.seen[key] = true
			saved, at := s.f, s.at
			s.f.args = argv[1:]
			s.f.env = env
			s.f.depth++
			s.stmt(body)
			s.f, s.at = saved, at
		}
		return unknown
	}
	f := s.f
	f.env = env
	if body, ok := s.heredoc(st); ok {
		s.fed(argv, body, f)
	}
	if body, ok := s.files[argvPath(argv)]; ok {
		s.fed(argv[:1], body, f)
	}
	s.w.argv(argv, f, s)
	return unknown
}

// callKey is the state that a call's body reads: the function's file, the directory, the
// arguments, the environment and the value of each variable the body names. Calls of one state
// read the body alike, so the walk reads it once for them.
func (s *shell) callKey(argv []string, env map[string]string, body *syntax.Stmt) string {
	vars := make([]string, 0, len(env))
	for k, v := range env {
		vars = append(vars, k+"="+v)
	}
	sort.Strings(vars)
	var reads []string
	syntax.Walk(body, func(n syntax.Node) bool {
		if p, ok := n.(*syntax.ParamExp); ok && p.Param != nil {
			if v := s.lookup(p.Param.Value); v != nil {
				reads = append(reads, p.Param.Value+"="+fmt.Sprint(v.known, v.variants))
			}
		}
		return true
	})
	sort.Strings(reads)
	return strings.Join([]string{"func", s.f.self, s.f.cwd, strings.Join(argv, "\x00"), strings.Join(vars, "\x00"), strings.Join(reads, "\x00")}, "\x00\x00")
}

func argvPath(argv []string) string {
	for _, a := range argv[1:] {
		if !strings.HasPrefix(a, "-") {
			return a
		}
	}
	return ""
}

var shells = map[string]bool{"bash": true, "sh": true, "zsh": true}

// fed follows a here-document, or a file that the same text wrote from one, that a shell reads,
// and lists one that another interpreter reads as its code.
func (s *shell) fed(argv []string, body string, f frame) {
	switch {
	case shells[argv[0]]:
		g := f
		g.line, g.nested = s.line, true
		s.w.Text(body, g)
	case inlineFlags[argv[0]] != nil && stdinCode(argv[1:]):
		s.w.review(argv, f, s.line)
	}
}
