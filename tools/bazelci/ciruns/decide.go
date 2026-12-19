package ciruns

import (
	"regexp"
	"slices"
	"strconv"
	"strings"

	"mvdan.cc/sh/v3/syntax"
)

// The decided reading of shell text, for the walks that list test-runner invocations
// (Walk.Decide). It reads the forms that the browser targets' scripts use, in their run order: an
// assignment takes its value where the run reaches it, with the arguments of that point; a test of
// [ ], test or [[ ]] with =, ==, !=, -z, -n or -gt, a case and a || or && list take their one
// branch where the walk knows their words; a for loop over words the walk knows, and a while loop
// whose condition it knows, run once for each pass, with continue; printf '%s' | sed 's/…/…/',
// mktemp -d <template>, ${v//x/y}, $#, env -u, $'…', and an indexed array's a[i]=v, ${a[i]} and
// ${!a[@]} give their values; a run that a command's own script makes is read through that
// script's text, and a run found in the command's arguments stands only where that text does not
// make it. Any other form, and a form whose words the walk does not know, is read as the count
// reads it: each branch once, each variable with every value its assignments give. ${#v}, ${!v},
// an array an element assignment by key or past its end changed, a parameter left as written such
// as $2, and a $'…' escape other than \n, \t, \\ and \' are not read.

// result is a command's exit status, where the walk knows it.
type result struct{ ok, known bool }

var unknown result

func (s *shell) decided() bool { return s.w.Decide && s.abstract == 0 }

// pending says whether every assignment of a variable lies at or after the statement the run is at,
// so that the run has set none of them yet.
func (s *shell) pending(name string) bool {
	srcs := s.assigns[name]
	for _, src := range srcs {
		if src.pos < s.at {
			return false
		}
	}
	return len(srcs) > 0
}

// run walks one statement in run order and gives its status.
func (s *shell) run(st *syntax.Stmt) result {
	s.at = int(st.Pos().Offset())
	var r result
	switch c := st.Cmd.(type) {
	case *syntax.CallExpr:
		r = s.call(c, st)
	case *syntax.BinaryCmd:
		r = s.binary(c)
	case *syntax.Block:
		r = s.stmts(c.Stmts)
	case *syntax.IfClause:
		s.ifClause(c)
	case *syntax.CaseClause:
		s.caseClause(c)
	case *syntax.ForClause:
		s.forLoop(st, c)
	case *syntax.WhileClause:
		s.whileLoop(st, c)
	case *syntax.TestClause:
		r = s.testClause(c.X)
	case *syntax.DeclClause:
		s.declare(c)
	case *syntax.FuncDecl:
		s.abstract++
		s.stmt(c.Body)
		s.abstract--
	default:
		s.once(st)
	}
	if st.Negated && r.known {
		r.ok = !r.ok
	}
	return r
}

// once reads statements as the count reads them: every branch once, no variable of the run set,
// and each variable they assign, or a for loop takes, read with every value its assignments give.
func (s *shell) once(list ...*syntax.Stmt) {
	for _, st := range list {
		syntax.Walk(st, func(n syntax.Node) bool {
			switch n := n.(type) {
			case *syntax.Assign:
				if n.Name != nil {
					delete(s.vals, n.Name.Value)
				}
			case *syntax.WordIter:
				delete(s.vals, n.Name.Value)
			}
			return true
		})
	}
	s.memo = map[string]*value{}
	s.abstract++
	s.stmts(list)
	s.abstract--
	s.memo = map[string]*value{}
}

func (s *shell) binary(c *syntax.BinaryCmd) result {
	if c.Op != syntax.AndStmt && c.Op != syntax.OrStmt {
		s.stmt(c.X)
		s.stmt(c.Y)
		return unknown
	}
	x := s.stmt(c.X)
	switch {
	case s.ctl != "":
		return unknown
	case !x.known:
		s.once(c.Y)
		return unknown
	case x.ok == (c.Op == syntax.OrStmt):
		return x
	}
	return s.stmt(c.Y)
}

func (s *shell) ifClause(c *syntax.IfClause) {
	for cl := c; cl != nil; cl = cl.Else {
		if len(cl.Cond) == 0 {
			s.stmts(cl.Then)
			return
		}
		r := s.stmts(cl.Cond)
		switch {
		case s.ctl != "":
			return
		case !r.known:
			rest := append([]*syntax.Stmt(nil), cl.Then...)
			for e := cl.Else; e != nil; e = e.Else {
				rest = append(append(rest, e.Cond...), e.Then...)
			}
			s.once(rest...)
			return
		case r.ok:
			s.stmts(cl.Then)
			return
		}
	}
}

func (s *shell) caseClause(c *syntax.CaseClause) {
	word, known := s.value(c.Word)
	for i, item := range c.Items {
		matched, ok := false, known && item.Op == syntax.Break
		for _, p := range item.Patterns {
			if !ok || matched {
				break
			}
			matched, ok = s.match(p, word)
		}
		if !ok {
			var rest []*syntax.Stmt
			for _, it := range c.Items[i:] {
				rest = append(rest, it.Stmts...)
			}
			s.once(rest...)
			return
		}
		if matched {
			s.stmts(item.Stmts)
			return
		}
	}
}

// match reads a case pattern against a word: literal text, quoted text, * and ?. A pattern with
// another form, or a value the walk does not know, is not read.
func (s *shell) match(p *syntax.Word, word string) (matched, ok bool) {
	var b strings.Builder
	b.WriteString(`^(?s:`)
	for _, part := range p.Parts {
		switch part := part.(type) {
		case *syntax.Lit:
			for i := 0; i < len(part.Value); i++ {
				switch c := part.Value[i]; c {
				case '*':
					b.WriteString(`.*`)
				case '?':
					b.WriteString(`.`)
				case '[', '\\':
					return false, false
				default:
					b.WriteString(regexp.QuoteMeta(string(c)))
				}
			}
		case *syntax.SglQuoted, *syntax.DblQuoted:
			v := s.part(part)
			if !s.fixed(v) {
				return false, false
			}
			b.WriteString(regexp.QuoteMeta(v))
		default:
			return false, false
		}
	}
	b.WriteString(`)$`)
	return regexp.MustCompile(b.String()).MatchString(word), true
}

func (s *shell) forLoop(st *syntax.Stmt, c *syntax.ForClause) {
	it, ok := c.Loop.(*syntax.WordIter)
	if !ok || !it.InPos.IsValid() || runs(c.Do, "break") || globbed(it.Items) {
		s.once(st)
		return
	}
	vs := s.argVariants(it.Items)
	if len(vs) != 1 || len(vs[0]) > 256 || !s.allFixed(vs[0]) {
		s.once(st)
		return
	}
	s.loops++
	for _, item := range vs[0] {
		s.set(it.Name.Value, [][]string{{item}})
		s.stmts(c.Do)
		s.ctl = ""
	}
	s.loops--
}

func (s *shell) whileLoop(st *syntax.Stmt, c *syntax.WhileClause) {
	if c.Until || runs(c.Do, "break") {
		s.once(st)
		return
	}
	s.loops++
	defer func() { s.loops-- }()
	for pass := 0; pass < 64; pass++ {
		r := s.stmts(c.Cond)
		if !r.known {
			s.once(st)
			return
		}
		if !r.ok {
			return
		}
		s.stmts(c.Do)
		s.ctl = ""
	}
}

// runs says whether statements run the named builtin anywhere.
func runs(list []*syntax.Stmt, name string) bool {
	found := false
	for _, st := range list {
		syntax.Walk(st, func(n syntax.Node) bool {
			if c, ok := n.(*syntax.CallExpr); ok && len(c.Args) > 0 && c.Args[0].Lit() == name {
				found = true
			}
			return !found
		})
	}
	return found
}

// globbed says whether a word holds an unquoted *, ? or [, which the shell expands to file names.
func globbed(words []*syntax.Word) bool {
	for _, w := range words {
		for _, p := range w.Parts {
			if l, ok := p.(*syntax.Lit); ok && strings.ContainsAny(l.Value, "*?[") {
				return true
			}
		}
	}
	return false
}

// assign runs an assignment where the run reaches it, and gives each value of a scalar.
func (s *shell) assign(a *syntax.Assign) []string {
	if a.Name == nil {
		return nil
	}
	if a.Index != nil {
		s.setElement(a)
		return nil
	}
	if a.Array != nil && slices.ContainsFunc(a.Array.Elems, func(e *syntax.ArrayElem) bool { return e.Index != nil }) {
		s.unset(a.Name.Value)
		return nil
	}
	var alts []string
	var vals [][]string
	switch {
	case a.Array != nil:
		var words []*syntax.Word
		for _, e := range a.Array.Elems {
			if e.Value != nil {
				words = append(words, e.Value)
			}
		}
		vals = s.argVariants(words)
	case a.Value == nil:
		alts = []string{""}
	default:
		alts = s.wordVariants(a.Value)
	}
	for _, alt := range alts {
		vals = append(vals, []string{alt})
	}
	if a.Append {
		old := s.lookup(a.Name.Value)
		if old != nil {
			var joined [][]string
			for _, o := range old.variants {
				for _, v := range vals {
					if a.Array == nil && len(o) == 1 && len(v) == 1 {
						joined = append(joined, []string{o[0] + v[0]})
					} else {
						joined = append(joined, append(append([]string(nil), o...), v...))
					}
				}
			}
			vals = joined
		}
	}
	s.set(a.Name.Value, vals)
	return alts
}

func (s *shell) set(name string, vals [][]string) {
	if len(vals) > 16 {
		vals = vals[:16]
	}
	known := true
	for _, v := range vals {
		if !s.allFixed(v) {
			known = false
		}
	}
	s.vals[name] = &value{variants: dedupe(vals), known: known}
	s.memo = map[string]*value{}
}

// unset leaves a variable unread from here on.
func (s *shell) unset(name string) {
	s.vals[name] = &value{}
	s.memo = map[string]*value{}
}

// setElement runs a[i]=v: with i a number up to the length of an array the walk knows and v one
// value, it sets that element or appends it; any other, as an associative array's a[key]=v, leaves
// the array unread.
func (s *shell) setElement(a *syntax.Assign) {
	name := a.Name.Value
	elems, ok := s.elements(name)
	i, iok := s.index(a.Index)
	alts := []string{""}
	if a.Value != nil {
		alts = s.wordVariants(a.Value)
	}
	if !ok || !iok || a.Append || a.Array != nil || i < 0 || i > len(elems) || len(alts) != 1 {
		s.unset(name)
		return
	}
	next := append(append([]string(nil), elems[:i]...), alts[0])
	if i < len(elems) {
		next = append(next, elems[i+1:]...)
	}
	s.set(name, [][]string{next})
}

func (s *shell) declare(c *syntax.DeclClause) {
	for _, a := range c.Args {
		if a.Naked || a.Name == nil {
			continue
		}
		alts := s.assign(a)
		if c.Variant.Value == "export" && len(alts) > 0 {
			s.f.env = copyEnv(s.f.env)
			s.f.env[a.Name.Value] = alts[0]
		}
	}
}

// value is a word's one value, where the walk knows it.
func (s *shell) value(w *syntax.Word) (string, bool) {
	alts := s.wordVariants(w)
	if len(alts) != 1 || !s.fixed(alts[0]) {
		return "", false
	}
	return alts[0], true
}

// unread matches what a decided walk does not know in a value: a variable, a hole, or a parameter
// the walk left as written: a positional one such as $2, or $?, $$ or $!. The walk always reads $@,
// $* and $#, so where their text stays in a value it is literal text, as in a sed expression.
var unread = regexp.MustCompile(variable.String() + `|\$[0-9?$!]`)

// fixed says whether the walk knows a value.
func (s *shell) fixed(v string) bool {
	return !unread.MatchString(v)
}

func (s *shell) allFixed(vs []string) bool {
	for _, v := range vs {
		if !s.fixed(v) {
			return false
		}
	}
	return true
}

// test reads the words of [ ] and test.
func (s *shell) test(args []string) result {
	if !s.allFixed(args) {
		return unknown
	}
	switch {
	case len(args) == 2 && args[0] == "-z":
		return result{args[1] == "", true}
	case len(args) == 2 && args[0] == "-n":
		return result{args[1] != "", true}
	case len(args) == 3 && (args[1] == "=" || args[1] == "=="):
		return result{args[0] == args[2], true}
	case len(args) == 3 && args[1] == "!=":
		return result{args[0] != args[2], true}
	case len(args) == 3 && args[1] == "-gt":
		a, errA := strconv.Atoi(args[0])
		b, errB := strconv.Atoi(args[2])
		if errA == nil && errB == nil {
			return result{a > b, true}
		}
	}
	return unknown
}

// testClause reads [[ ]] with -z, -n, and ==, = or != against a word with no pattern character.
func (s *shell) testClause(x syntax.TestExpr) result {
	switch x := x.(type) {
	case *syntax.UnaryTest:
		w, ok := x.X.(*syntax.Word)
		switch {
		case ok && x.Op == syntax.TsEmpStr:
			return s.test([]string{"-z", s.word(w)})
		case ok && x.Op == syntax.TsNempStr:
			return s.test([]string{"-n", s.word(w)})
		}
	case *syntax.BinaryTest:
		l, lok := x.X.(*syntax.Word)
		r, rok := x.Y.(*syntax.Word)
		if !lok || !rok || globbed([]*syntax.Word{r}) {
			return unknown
		}
		switch x.Op {
		case syntax.TsMatch, syntax.TsMatchShort:
			return s.test([]string{s.word(l), "=", s.word(r)})
		case syntax.TsNoMatch:
			return s.test([]string{s.word(l), "!=", s.word(r)})
		}
	}
	return unknown
}

// unANSIC reads $'…' with \n, \t, \\ and \'; any other escape is not read.
func unANSIC(v string) string {
	var b strings.Builder
	for i := 0; i < len(v); i++ {
		if v[i] != '\\' {
			b.WriteByte(v[i])
			continue
		}
		if i+1 == len(v) {
			return Hole
		}
		i++
		switch v[i] {
		case 'n':
			b.WriteByte('\n')
		case 't':
			b.WriteByte('\t')
		case '\\', '\'':
			b.WriteByte(v[i])
		default:
			return Hole
		}
	}
	return b.String()
}

// decidedParam reads $#, ${v/x/y} and ${v//x/y} with a pattern of no pattern character, an indexed
// array's ${!a[@]} and its element ${a[i]}; ${#v}, ${!v} and an element the walk does not know are
// not read.
func (s *shell) decidedParam(p *syntax.ParamExp) (string, bool) {
	switch {
	case p.Excl && p.Index != nil && whole(p):
		if keys, ok := s.keys(p.Param.Value); ok {
			return strings.Join(keys, " "), true
		}
		return s.text(p), true
	case p.Length || p.Excl:
		return Hole, true
	case p.Index != nil && !whole(p):
		return s.element(p), true
	case p.Param != nil && p.Param.Value == "#":
		return strconv.Itoa(len(s.f.args)), true
	case p.Repl != nil:
		base := *p
		base.Repl = nil
		v := s.param(&base)
		from, to := s.word(p.Repl.Orig), s.word(p.Repl.With)
		if !s.fixed(v) || !s.fixed(from) || !s.fixed(to) || from == "" || globbed([]*syntax.Word{p.Repl.Orig}) ||
			strings.HasPrefix(from, "#") || strings.HasPrefix(from, "%") {
			return Hole, true
		}
		n := 1
		if p.Repl.All {
			n = -1
		}
		return strings.Replace(v, from, to, n), true
	}
	return "", false
}

// whole says whether an array read takes every element: ${a[@]} or ${a[*]}.
func whole(p *syntax.ParamExp) bool {
	w, ok := p.Index.(*syntax.Word)
	return ok && (w.Lit() == "@" || w.Lit() == "*")
}

// elements gives the elements of an array the walk knows; a variable the run has not set has none.
func (s *shell) elements(name string) ([]string, bool) {
	v := s.lookup(name)
	switch {
	case v == nil:
		return nil, true
	case !v.known || len(v.variants) != 1:
		return nil, false
	}
	return v.variants[0], true
}

// keys gives the indices of an array the walk knows.
func (s *shell) keys(name string) ([]string, bool) {
	elems, ok := s.elements(name)
	if !ok {
		return nil, false
	}
	keys := make([]string, len(elems))
	for i := range elems {
		keys[i] = strconv.Itoa(i)
	}
	return keys, true
}

// element reads ${a[i]} of an array the walk knows.
func (s *shell) element(p *syntax.ParamExp) string {
	elems, ok := s.elements(p.Param.Value)
	i, iok := s.index(p.Index)
	if !ok || !iok || p.Exp != nil || p.Repl != nil || p.Slice != nil {
		return s.text(p)
	}
	if i < 0 {
		i += len(elems)
	}
	if i < 0 || i >= len(elems) {
		return ""
	}
	return elems[i]
}

// index reads a subscript: a number, or a variable that holds one.
func (s *shell) index(x syntax.ArithmExpr) (int, bool) {
	w, ok := x.(*syntax.Word)
	if !ok {
		return 0, false
	}
	sub := s.word(w)
	if shellName.MatchString(sub) {
		v, set := s.single(sub)
		if !set {
			return 0, false
		}
		sub = v
	}
	i, err := strconv.Atoi(sub)
	return i, err == nil
}

// text is an expansion as the text writes it, the value of one the walk does not read.
func (s *shell) text(p *syntax.ParamExp) string {
	start, end := int(p.Pos().Offset()), int(p.End().Offset())
	if start < end && end <= len(s.src) {
		return s.src[start:end]
	}
	return Hole
}

var shellName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// decidedSubst reads mktemp -d <template>, a fresh directory the walk names by its template, and
// printf '%s' <word> | sed 's/<expression>/<replacement>/[g]'.
func (s *shell) decidedSubst(st *syntax.Stmt) (string, bool) {
	words := func(c syntax.Command) []string {
		call, ok := c.(*syntax.CallExpr)
		if !ok || len(call.Assigns) > 0 {
			return nil
		}
		var out []string
		for _, a := range call.Args {
			v, ok := s.value(a)
			if !ok {
				return nil
			}
			out = append(out, v)
		}
		return out
	}
	if argv := words(st.Cmd); len(argv) == 3 && argv[0] == "mktemp" && argv[1] == "-d" && strings.HasPrefix(argv[2], "/") {
		return argv[2], true
	}
	pipe, ok := st.Cmd.(*syntax.BinaryCmd)
	if !ok || pipe.Op != syntax.Pipe {
		return "", false
	}
	printf, sed := words(pipe.X.Cmd), words(pipe.Y.Cmd)
	if len(printf) != 3 || printf[0] != "printf" || printf[1] != "%s" || len(sed) != 2 || sed[0] != "sed" {
		return "", false
	}
	return sedSubstitute(sed[1], printf[2])
}

// sedSubstitute runs one sed s command whose expression holds literal characters and bracket
// expressions, and whose replacement holds &, \& and \\.
func sedSubstitute(script, input string) (string, bool) {
	if len(script) < 4 || script[0] != 's' {
		return "", false
	}
	delim := script[1]
	var parts []string
	var cur strings.Builder
	for i := 2; i < len(script); i++ {
		switch {
		case script[i] == '\\' && i+1 < len(script):
			cur.WriteByte(script[i])
			cur.WriteByte(script[i+1])
			i++
		case script[i] == delim:
			parts = append(parts, cur.String())
			cur.Reset()
		default:
			cur.WriteByte(script[i])
		}
	}
	parts = append(parts, cur.String())
	if len(parts) != 3 || parts[2] != "" && parts[2] != "g" {
		return "", false
	}
	expr, ok := sedExpression(parts[0])
	if !ok {
		return "", false
	}
	re, err := regexp.Compile(expr)
	if err != nil {
		return "", false
	}
	repl := parts[1]
	for i := 0; i < len(repl); i++ {
		if repl[i] == '\\' && (i+1 >= len(repl) || repl[i+1] != '&' && repl[i+1] != '\\') {
			return "", false
		}
		if repl[i] == '\\' {
			i++
		}
	}
	replace := func(m string) string {
		var b strings.Builder
		for i := 0; i < len(repl); i++ {
			switch {
			case repl[i] == '\\':
				i++
				b.WriteByte(repl[i])
			case repl[i] == '&':
				b.WriteString(m)
			default:
				b.WriteByte(repl[i])
			}
		}
		return b.String()
	}
	if parts[2] == "g" {
		return re.ReplaceAllStringFunc(input, replace), true
	}
	if loc := re.FindStringIndex(input); loc != nil {
		return input[:loc[0]] + replace(input[loc[0]:loc[1]]) + input[loc[1]:], true
	}
	return input, true
}

// sedExpression writes a basic regular expression of literal characters and bracket expressions
// as a Go one.
func sedExpression(e string) (string, bool) {
	var b strings.Builder
	for i := 0; i < len(e); i++ {
		c := e[i]
		switch {
		case c == '[':
			j := i + 1
			b.WriteByte('[')
			if j < len(e) && e[j] == '^' {
				b.WriteByte('^')
				j++
			}
			first := true
			for ; j < len(e) && (first || e[j] != ']'); j++ {
				if e[j] == '[' && j+1 < len(e) && (e[j+1] == ':' || e[j+1] == '.' || e[j+1] == '=') {
					return "", false
				}
				if e[j] == '-' && !first && j+1 < len(e) && e[j+1] != ']' {
					b.WriteByte('-')
				} else {
					b.WriteString(`\x{` + strconv.FormatInt(int64(e[j]), 16) + `}`)
				}
				first = false
			}
			if j >= len(e) {
				return "", false
			}
			b.WriteByte(']')
			i = j
		case strings.IndexByte(`.*^$\`, c) >= 0:
			return "", false
		default:
			b.WriteString(regexp.QuoteMeta(string(c)))
		}
	}
	return b.String(), true
}
