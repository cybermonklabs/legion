package pgmigrate

import (
	"fmt"
	"slices"
	"strings"
)

type plBody struct {
	r          *statementReader
	sql        string
	toks       []sqlToken
	at         int
	skip       map[int]bool
	cursors    map[string]bool
	executes   map[int]bool
	excised    map[int]int
	scopes     []map[string]bool
	controls   bool
	nonControl bool
}

var plTerminators = map[string]bool{"end": true, "elsif": true, "elseif": true, "else": true, "when": true, "exception": true}

var plSimple = map[string]bool{
	"exit": true, "continue": true, "raise": true, "assert": true, "get": true, "fetch": true, "move": true,
}

var integerTypes = map[string]bool{"smallint": true, "integer": true, "int": true, "bigint": true}

var plReserved = wordSet(`all begin by case declare else end execute for foreach from if in into loop not null or
	strict then to using when while`)

func (r *statementReader) readPlpgsql(body string) error {
	_, err := r.readPlpgsqlBody(body)
	return err
}

func (r *statementReader) readPlpgsqlBody(body string) (bool, error) {
	defer r.callScope()()
	tokens, err := significantTokens(body)
	if err != nil {
		return false, err
	}
	p := &plBody{r: r, sql: body, toks: tokens, skip: map[int]bool{}, cursors: map[string]bool{}, executes: map[int]bool{}}
	p.directives()
	if err := p.statements(); err != nil {
		return false, err
	}
	if p.at != len(p.toks) {
		return false, p.refusal("a statement")
	}
	for i := range p.toks {
		if p.word(i) == "execute" && !p.executes[i] {
			p.nonControl = true
			r.statements = append(r.statements, DynamicSQL{})
		}
	}
	r.collectCalls(body, tokens, p.skip, p.excised)
	r.settingCalls(body, tokens, p.skip, p.excised)
	r.settle(-1)
	return p.controls && !p.nonControl, nil
}

func (p *plBody) directives() {
	for p.punct(p.at, "#") && p.at+2 < len(p.toks) {
		p.at += 3
	}
}

func (p *plBody) query(from, to int) {
	p.nonControl = true
	(&stmt{r: p.r, sql: p.sql, toks: p.toks[from:to], base: from, pl: true}).dml()
}

func (p *plBody) word(i int) string             { return wordAt(p.sql, p.toks, i) }
func (p *plBody) punct(i int, mark string) bool { return punctAt(p.sql, p.toks, i, mark) }

func (p *plBody) is(i int, words ...string) bool {
	for k, word := range words {
		if p.word(i+k) != word {
			return false
		}
	}
	return true
}

func (p *plBody) refusal(want string) error {
	found := "its end"
	if p.at < len(p.toks) {
		found = fmt.Sprintf("%q", p.sql[p.toks[p.at].start:p.toks[p.at].end])
	}
	return fmt.Errorf("the reader cannot follow the PL/pgSQL body whose first line is %q: it has %s where %s goes", firstLine(p.sql), found, want)
}

func (p *plBody) expect(words ...string) error {
	if !p.is(p.at, words...) {
		return p.refusal(strings.Join(words, " "))
	}
	p.at += len(words)
	return nil
}

func (p *plBody) endOf(from int, words ...string) int {
	depth, cases := 0, 0
	for i := from; i < len(p.toks); i++ {
		switch {
		case p.punct(i, "("), p.punct(i, "["):
			depth++
		case p.punct(i, ")"), p.punct(i, "]"):
			depth--
		case depth != 0:
		case p.punct(i, ";"):
			return i
		case p.word(i) == "case":
			cases++
		case p.word(i) == "end" && cases > 0:
			cases--
		case cases == 0 && slices.Contains(words, p.word(i)):
			return i
		}
	}
	return len(p.toks)
}

func (p *plBody) until(words ...string) error {
	end := p.endOf(p.at, words...)
	if end == len(p.toks) || !slices.Contains(words, p.word(end)) {
		p.at = end
		return p.refusal(strings.Join(words, " or "))
	}
	p.at = end
	return nil
}

func (p *plBody) skipStatement() {
	p.at = p.endOf(p.at) + 1
}

func (p *plBody) statements() error {
	for p.at < len(p.toks) && !plTerminators[p.word(p.at)] {
		if err := p.statement(); err != nil {
			return err
		}
	}
	return nil
}

func (p *plBody) statement() error {
	defer p.r.reading(p.r.statementAt(p.toks[p.at].start))()
	if p.punct(p.at, "<<") {
		if p.at+2 >= len(p.toks) || !isNamePart(p.toks[p.at+1].kind) || !p.punct(p.at+2, ">>") {
			return p.refusal("a block label")
		}
		p.at += 3
		if p.at >= len(p.toks) || plTerminators[p.word(p.at)] {
			return p.refusal("a labelled statement")
		}
	}
	head := p.word(p.at)
	switch {
	case p.punct(p.at, ";"):
		p.at++
	case head == "declare":
		p.controls = true
		return p.block(p.declarations())
	case head == "begin":
		p.controls = true
		return p.block(nil)
	case head == "if":
		p.controls = true
		return p.ifStatement()
	case head == "case":
		p.controls = true
		return p.caseStatement()
	case head == "loop":
		p.controls = true
		p.at++
		return p.loopBody()
	case head == "while", head == "foreach":
		p.controls = true
		p.at++
		if err := p.until("loop"); err != nil {
			return err
		}
		p.at++
		return p.loopBody()
	case head == "for":
		p.controls = true
		return p.forStatement()
	case head == "return" && p.is(p.at+1, "query"):
		p.at += 2
		if p.is(p.at, "execute") {
			if err := p.execute("using"); err != nil {
				return err
			}
		} else {
			p.query(p.at, p.endOf(p.at))
		}
		p.skipStatement()
	case head == "perform":
		p.nonControl = true
		p.r.statements = append(p.r.statements, DML{})
		p.skipStatement()
	case head == "execute":
		if err := p.execute("into", "using"); err != nil {
			return err
		}
		p.skipStatement()
	case head == "open":
		p.controls = true
		return p.open()
	case p.assignment():
		p.controls = true
		p.skipStatement()
	case head == "null", head == "commit", head == "rollback", head == "close":
		p.simpleControl()
	case head == "return", plSimple[head]:
		p.controls = true
		p.skipStatement()
	default:
		return p.sqlStatement()
	}
	return nil
}

func (p *plBody) simpleControl() {
	from, end := p.at, p.endOf(p.at)
	i := from + 1
	switch p.word(from) {
	case "commit", "rollback":
		if p.is(i, "and") {
			i++
			if p.is(i, "no") {
				i++
			}
			if p.is(i, "chain") {
				i++
			} else {
				i = -1
			}
		}
	case "close":
		if i < end && identifierAt(p.sql, p.toks, i) != "" {
			i++
		} else {
			i = -1
		}
	}
	if i != end || !p.punct(end, ";") {
		p.nonControl = true
		(&stmt{r: p.r, sql: p.sql, toks: p.toks[from:end], base: from, pl: true}).unclassified()
	} else {
		p.controls = true
	}
	p.at = end + 1
}

func (p *plBody) declarations() map[string]bool {
	declared := map[string]bool{}
	for p.at < len(p.toks) && !p.is(p.at, "begin") {
		switch {
		case p.is(p.at, "declare"), p.punct(p.at, ";"):
			p.at++
			continue
		case p.punct(p.at, "<<"):
			for p.at < len(p.toks) && !p.punct(p.at, ">>") {
				p.at++
			}
			p.at++
			continue
		}
		end := p.endOf(p.at)
		for k := p.at + 1; k < end && k < p.at+5; k++ {
			if w := p.word(k); w == "cursor" || w == "refcursor" {
				p.cursors[p.r.nameAt(p.sql, p.toks, p.at).name.Name] = true
			}
		}
		if name := identifierAt(p.sql, p.toks, p.at); name != "" {
			i := p.at + 1
			if p.is(i, "constant") {
				i++
			}
			declared[name] = integerTypes[p.word(i)] &&
				(p.punct(i+1, ";") || p.punct(i+1, ":=") || p.punct(i+1, "=") || p.is(i+1, "default") || p.is(i+1, "not"))
		}
		p.at = end + 1
	}
	return declared
}

func (p *plBody) block(declared map[string]bool) error {
	if err := p.expect("begin"); err != nil {
		return err
	}
	defer p.enter(declared)()
	from := len(p.r.statements)
	if err := p.statements(); err != nil {
		return err
	}
	if p.is(p.at, "exception") {
		p.at++
		for p.is(p.at, "when") {
			p.at++
			if err := p.until("then"); err != nil {
				return err
			}
			p.at++
			if err := p.statements(); err != nil {
				return err
			}
		}
		p.r.handled = append(p.r.handled, statementRange{from: from, to: len(p.r.statements)})
	}
	return p.end()
}

func (p *plBody) enter(declared map[string]bool) (leave func()) {
	p.scopes = append(p.scopes, declared)
	return func() { p.scopes = p.scopes[:len(p.scopes)-1] }
}

func (p *plBody) variable(name string) (declared, integer bool) {
	if name == "sqlstate" || name == "sqlerrm" {
		return true, false
	}
	for k := len(p.scopes) - 1; k >= 0; k-- {
		if integer, ok := p.scopes[k][name]; ok {
			return true, integer
		}
	}
	return name == "found", false
}

func (p *plBody) end(words ...string) error {
	if err := p.expect(append([]string{"end"}, words...)...); err != nil {
		return err
	}
	if p.at < len(p.toks) && isNamePart(p.toks[p.at].kind) {
		p.at++
	}
	if p.punct(p.at, ";") {
		p.at++
	}
	return nil
}

func (p *plBody) ifStatement() error {
	for first := true; first || p.is(p.at, "elsif") || p.is(p.at, "elseif"); first = false {
		p.at++
		if err := p.until("then"); err != nil {
			return err
		}
		p.at++
		if err := p.statements(); err != nil {
			return err
		}
	}
	if p.is(p.at, "else") {
		p.at++
		if err := p.statements(); err != nil {
			return err
		}
	}
	return p.end("if")
}

func (p *plBody) caseStatement() error {
	p.at++
	if !p.is(p.at, "when") {
		if err := p.until("when"); err != nil {
			return err
		}
	}
	for p.is(p.at, "when") {
		p.at++
		if err := p.until("then"); err != nil {
			return err
		}
		p.at++
		if err := p.statements(); err != nil {
			return err
		}
	}
	if p.is(p.at, "else") {
		p.at++
		if err := p.statements(); err != nil {
			return err
		}
	}
	return p.end("case")
}

func (p *plBody) loopBody() error {
	if err := p.statements(); err != nil {
		return err
	}
	return p.end("loop")
}

func (p *plBody) forStatement() error {
	p.at++
	target := p.at
	if err := p.until("in"); err != nil {
		return err
	}
	p.at++
	start := p.at
	if p.is(start, "execute") {
		if err := p.execute("using", "loop"); err != nil {
			return err
		}
	}
	if err := p.until("loop"); err != nil {
		return err
	}
	dynamic := p.is(start, "execute")
	declares := !dynamic && (p.is(start, "reverse") || p.cursorLoop(start, p.at))
	if !dynamic && !declares {
		for i, depth := start, 0; i < p.at; i++ {
			switch {
			case p.punct(i, "("), p.punct(i, "["):
				depth++
			case p.punct(i, ")"), p.punct(i, "]"):
				depth--
			case depth == 0 && p.punct(i, ".."):
				declares = true
			}
		}
		if !declares {
			p.query(start, p.at)
		}
	}
	var declared map[string]bool
	if declares {
		declared = map[string]bool{identifierAt(p.sql, p.toks, target): false}
	}
	defer p.enter(declared)()
	p.at++
	return p.loopBody()
}

func (p *plBody) cursorLoop(start, end int) bool {
	if start >= end || p.toks[start].kind != sqlWord || !p.cursors[p.r.nameAt(p.sql, p.toks, start).name.Name] {
		return false
	}
	return start+1 == end || p.punct(start+1, "(") && closingIndex(p.sql, p.toks, start+1) == end-1
}

func (p *plBody) execute(stops ...string) error {
	p.nonControl = true
	p.executes[p.at] = true
	p.at++
	end := p.endOf(p.at, stops...)
	using := p.word(p.endOf(end, "using", "loop")) == "using"
	if err := p.r.dynamic(p.sql, p.toks[p.at:end], p.variable, using); err != nil {
		return err
	}
	p.at = end
	return nil
}

func (p *plBody) open() error {
	p.at += 2
	if p.is(p.at, "no") {
		p.at++
	}
	if p.is(p.at, "scroll") {
		p.at++
	}
	if p.is(p.at, "for") {
		p.at++
		if p.is(p.at, "execute") {
			if err := p.execute("using"); err != nil {
				return err
			}
		} else {
			p.query(p.at, p.endOf(p.at))
		}
	}
	p.skipStatement()
	return nil
}

func (p *plBody) assignment() bool {
	i := p.at
	if i >= len(p.toks) || !isNamePart(p.toks[i].kind) {
		return false
	}
	for i++; ; {
		switch {
		case p.punct(i, ".") && i+1 < len(p.toks) && isNamePart(p.toks[i+1].kind):
			i += 2
		case p.punct(i, "["):
			i = closingIndex(p.sql, p.toks, i) + 1
		default:
			return p.punct(i, ":=") || p.punct(i, "=")
		}
	}
}

func (p *plBody) sqlStatement() error {
	p.nonControl = true
	from := p.at
	to, complete := statementEnd(p.sql, p.toks, from)
	s := &stmt{r: p.r, sql: p.sql, toks: p.toks[from:to], base: from}
	s.headerSkips(p.skip)
	trigger := s.word(0) == "create" && s.find(1, "trigger") >= 0
	privilege := s.word(0) == "grant" || s.word(0) == "revoke" || s.is(0, "alter", "default")
	for i := range s.toks {
		if s.is(i, "execute") && (privilege || trigger && (s.is(i+1, "function") || s.is(i+1, "procedure"))) {
			p.executes[from+i] = true
		}
	}
	p.at = to + 1
	if !complete {
		s.unclassified()
		return nil
	}
	canonical, ok := p.withoutInto(s)
	if !ok {
		s.unclassified()
		return nil
	}
	return canonical.classify()
}

func (p *plBody) withoutInto(s *stmt) (*stmt, bool) {
	if s.is(0, "import") || s.is(0, "call") || s.is(0, "do") {
		return s, true
	}
	into, end := -1, -1
	for i := 0; i < len(s.toks); i++ {
		if !s.clause(i, "into") || (s.is(i-1, "insert") || s.is(i-1, "merge")) && !s.punct(i-2, ".") {
			continue
		}
		if into >= 0 {
			return s, false
		}
		if into, end = i, s.intoTargets(i+1); end < 0 {
			return s, false
		}
		i = end - 1
	}
	if into < 0 {
		return s, true
	}
	start, stop := s.toks[into].start, s.toks[end-1].end
	if next := s.base + end; next < len(p.toks) {
		stop = p.toks[next].start
	}
	if p.excised == nil {
		p.excised = make(map[int]int)
	}
	p.excised[s.base+into] = s.base + end
	sql := p.sql[:start] + strings.Repeat(" ", stop-start) + p.sql[stop:]
	return &stmt{r: s.r, sql: sql, toks: slices.Concat(s.toks[:into], s.toks[end:]), base: s.base}, true
}

func (s *stmt) intoTargets(i int) int {
	if s.is(i, "strict") {
		i++
	}
	for {
		if i >= len(s.toks) || s.toks[i].kind != sqlParam && (!isNamePart(s.toks[i].kind) || plReserved[s.word(i)]) {
			return -1
		}
		i++
		for s.punct(i, ".") && i+1 < len(s.toks) && isNamePart(s.toks[i+1].kind) && !plReserved[s.word(i+1)] {
			i += 2
		}
		if !s.punct(i, ",") {
			return i
		}
		i++
	}
}
