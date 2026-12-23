package pgmigrate

import (
	"fmt"
	"maps"
	"slices"
	"strings"
)

// plBody reads a PL/pgSQL body, statement by statement, as PL/pgSQL's grammar splits it: a
// statement's head is the body's first token or the token after a semicolon, or after begin, then,
// else, loop or a label, and never a then or an else inside a statement, which runs to its
// semicolon, nor inside an SQL case … end of a condition.
type plBody struct {
	r    *statementReader
	sql  string
	toks []sqlToken
	at   int
	skip map[int]bool
	// cursors holds the body's cursor variables, which a for loop over one reads no query of.
	cursors map[string]bool
	// executes holds each execute keyword the reader read: one that runs dynamic SQL, a trigger's
	// execute function and a grant's execute privilege.
	executes map[int]bool
	// scopes holds the names each enclosing block or for loop declares, innermost last, each true
	// where its declaration names an integer type (integerTypes).
	scopes []map[string]bool
	// conflict says a #variable_conflict directive opens the body, and measured holds each name
	// the body declares or assigns that bears the measure's prefix (measureRefusals).
	conflict bool
	measured map[string]bool
}

// plTerminators are the words that end a list of statements where a statement's head would go.
var plTerminators = map[string]bool{"end": true, "elsif": true, "elseif": true, "else": true, "when": true, "exception": true}

// plSimple are the heads of the PL/pgSQL statements that run no SQL statement: their expressions
// are read for calls alone.
var plSimple = map[string]bool{
	"exit": true, "continue": true, "raise": true, "assert": true, "get": true, "fetch": true, "move": true,
	"close": true, "null": true, "commit": true, "rollback": true,
}

// integerTypes are the keyword types a declaration names an integer by. A keyword always names
// pg_catalog's type, where a name such as int4 can name a type, a domain or a relation's row type
// of any schema, a temporary one included, whose text a %s writes as raw SQL.
var integerTypes = map[string]bool{"smallint": true, "integer": true, "int": true, "bigint": true}

func (r *statementReader) readPlpgsql(body string) error {
	tokens, err := significantTokens(body)
	if err != nil {
		return err
	}
	p := &plBody{r: r, sql: body, toks: tokens, skip: map[int]bool{}, cursors: map[string]bool{}, executes: map[int]bool{}, measured: map[string]bool{}}
	p.directives()
	if err := p.statements(); err != nil {
		return err
	}
	if p.at < len(p.toks) {
		return p.refusal("a statement")
	}
	for i := range p.toks {
		if p.word(i) == "execute" && !p.executes[i] {
			r.statements = append(r.statements, DynamicSQL{})
		}
	}
	r.collectCalls(body, tokens, p.skip)
	r.settingCalls(body, tokens, p.skip)
	p.measureRefusals()
	r.settle(-1)
	return nil
}

// directives reads the compiler options a body opens with (#option dump, #print_strict_params on |
// off, #variable_conflict error | use_variable | use_column), keeping whether a #variable_conflict
// stands among them.
func (p *plBody) directives() {
	for p.punct(p.at, "#") && p.at+2 < len(p.toks) {
		p.conflict = p.conflict || p.is(p.at+1, "variable_conflict")
		p.at += 3
	}
}

// measure keeps name, a name the body declares or assigns, where it bears the measure's prefix.
func (p *plBody) measure(name string) {
	if strings.HasPrefix(name, measurePrefix) {
		p.measured[name] = true
	}
}

// measureRefusals gives the NoTable that refuses the body's #variable_conflict directive and one
// for each name the body declares or assigns that bears the measure's prefix, in order, after the
// body's other statements (variableConflictRefusal, measureNameRefusal).
func (p *plBody) measureRefusals() {
	if p.conflict {
		p.r.statements = append(p.r.statements, NoTable{Head: "#variable_conflict", refusal: variableConflictRefusal, unplaced: true})
	}
	for _, name := range slices.Sorted(maps.Keys(p.measured)) {
		p.r.statements = append(p.r.statements, NoTable{Head: name, refusal: measureNameRefusal(name), unplaced: true})
	}
}

// query reads the static query from up to to of the body as the DML it is.
func (p *plBody) query(from, to int) {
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

// refusal is the error of a body whose structure has another token, or none, where want goes.
func (p *plBody) refusal(want string) error {
	found := "its end"
	if p.at < len(p.toks) {
		found = fmt.Sprintf("%q", p.sql[p.toks[p.at].start:p.toks[p.at].end])
	}
	return fmt.Errorf("the reader cannot follow the PL/pgSQL body whose first line is %q: it has %s where %s goes", firstLine(p.sql), found, want)
}

// expect reads the words words at the reader's token.
func (p *plBody) expect(words ...string) error {
	if !p.is(p.at, words...) {
		return p.refusal(strings.Join(words, " "))
	}
	p.at += len(words)
	return nil
}

// endOf is the index of the first token from from, outside parentheses, brackets and an SQL case …
// end, that is one of words or a semicolon, or len(p.toks).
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

// until moves the reader to the first of words that ends the expression it is at (endOf).
func (p *plBody) until(words ...string) error {
	end := p.endOf(p.at, words...)
	if end == len(p.toks) || !slices.Contains(words, p.word(end)) {
		p.at = end
		return p.refusal(strings.Join(words, " or "))
	}
	p.at = end
	return nil
}

// skipStatement moves the reader past the semicolon that ends its statement.
func (p *plBody) skipStatement() {
	p.at = p.endOf(p.at) + 1
}

// statements reads statements up to one of plTerminators or the body's end.
func (p *plBody) statements() error {
	for p.at < len(p.toks) && !plTerminators[p.word(p.at)] {
		if err := p.statement(); err != nil {
			return err
		}
	}
	return nil
}

// statement reads the statement at the reader's token, its label included, which belongs to the
// block or loop after it, so the statement's place (Placed.At) is the label's.
func (p *plBody) statement() error {
	defer p.r.reading(p.r.statementAt(p.toks[p.at].start))()
	if p.punct(p.at, "<<") {
		for p.at < len(p.toks) && !p.punct(p.at, ">>") {
			p.at++
		}
		p.at++
		if p.at >= len(p.toks) || plTerminators[p.word(p.at)] {
			return nil
		}
	}
	head := p.word(p.at)
	switch {
	case p.punct(p.at, ";"):
		p.at++
	case head == "declare":
		return p.block(p.declarations())
	case head == "begin":
		return p.block(nil)
	case head == "if":
		return p.ifStatement()
	case head == "case":
		return p.caseStatement()
	case head == "loop":
		p.at++
		return p.loopBody()
	case head == "while", head == "foreach":
		p.at++
		if err := p.until("loop"); err != nil {
			return err
		}
		p.at++
		return p.loopBody()
	case head == "for":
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
		p.r.statements = append(p.r.statements, DML{})
		p.skipStatement()
	case head == "execute":
		if err := p.execute("into", "using"); err != nil {
			return err
		}
		p.skipStatement()
	case head == "open":
		return p.open()
	case head == "return", plSimple[head]:
		p.skipStatement()
	case p.assignment():
		p.measure(identifierAt(p.sql, p.toks, p.at))
		p.skipStatement()
	default:
		return p.sqlStatement()
	}
	return nil
}

// declarations reads a declare section up to its begin, keeping each cursor variable's name, and
// gives each name it declares, true where its declaration names an integer type: one of
// integerTypes after an optional constant, followed by ;, :=, =, default or not, which leaves out
// an array, a %type and a qualified type name.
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
			p.measure(name)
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

// block reads a begin … [exception when … then …] end [label]: its statements and each handler's,
// with the names its declare section declared in scope, each kept as a handled block's statement
// where the block has an exception clause.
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

// enter makes declared the innermost scope until the func it returns runs.
func (p *plBody) enter(declared map[string]bool) (leave func()) {
	p.scopes = append(p.scopes, declared)
	return func() { p.scopes = p.scopes[:len(p.scopes)-1] }
}

// variable says whether name is a variable where the reader is, one the innermost enclosing block
// or for loop that declares name declares, or found, and whether that declaration names an integer
// type. sqlstate and sqlerrm are no integers, since an exception handler declares them as text.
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

// end reads an end, then the words after it, an optional label and the semicolon, which the body's
// last statement may leave out.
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

// loopBody reads a loop's statements and its end loop [label].
func (p *plBody) loopBody() error {
	if err := p.statements(); err != nil {
		return err
	}
	return p.end("loop")
}

// forStatement reads a for loop: over execute's SQL, over an integer range (reverse, or ..), which
// reads no query, over a cursor variable, or over a static query, which is DML. A loop over a range
// or a cursor declares its variable for its body, and the reader reads that variable as no integer
// variable: it reads an integer type only in a declare section.
func (p *plBody) forStatement() error {
	p.at++
	target := p.at
	if err := p.until("in"); err != nil {
		return err
	}
	for k := target; k < p.at; k++ {
		p.measure(identifierAt(p.sql, p.toks, k))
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

// cursorLoop says whether the tokens from start up to end name a cursor variable, with its
// arguments.
func (p *plBody) cursorLoop(start, end int) bool {
	if start >= end || p.toks[start].kind != sqlWord || !p.cursors[p.r.nameAt(p.sql, p.toks, start).name.Name] {
		return false
	}
	return start+1 == end || p.punct(start+1, "(") && closingIndex(p.sql, p.toks, start+1) == end-1
}

// execute reads the execute at the reader's token and its SQL expression, which ends at one of
// stops or the statement's semicolon, and leaves the reader there.
func (p *plBody) execute(stops ...string) error {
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

// open reads open c [[no] scroll] for <query | execute …>, or the open of a bound cursor.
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

// assignment says whether the reader's statement assigns to a variable, a field or an element:
// its target followed by := or =.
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

// sqlStatement reads an SQL statement of the body, which runs to its semicolon, a begin atomic
// body's kept whole.
func (p *plBody) sqlStatement() error {
	from := p.at
	to := statementEnd(p.sql, p.toks, from)
	s := &stmt{r: p.r, sql: p.sql, toks: p.toks[from:to], base: from, pl: true}
	s.headerSkips(p.skip)
	trigger := s.word(0) == "create" && s.find(1, "trigger") >= 0
	privilege := s.word(0) == "grant" || s.word(0) == "revoke" || s.is(0, "alter", "default")
	for i := range s.toks {
		if s.is(i, "execute") && (privilege || trigger && (s.is(i+1, "function") || s.is(i+1, "procedure"))) {
			p.executes[from+i] = true
		}
	}
	p.at = to + 1
	return s.classify()
}
