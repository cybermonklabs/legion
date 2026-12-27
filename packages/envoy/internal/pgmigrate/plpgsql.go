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
	skip       map[uint64]bool
	executes   map[int]bool
	prepared   []plPrepared
	owned      map[uint64]bool
	scopes     []plScope
	label      string
	controls   bool
	nonControl bool
}

type plDatumKind uint8

const (
	plMissing plDatumKind = iota
	plUnknown
	plScalar
	plRecord
)

type plDatum struct {
	kind     plDatumKind
	integer  bool
	constant bool
	cursor   bool
}

type plScope struct {
	label string
	names map[string]plDatum
}

type plPrepared struct {
	from, to int
	sql      *stmt
}

var plTerminators = map[string]bool{"end": true, "elsif": true, "elseif": true, "else": true, "when": true, "exception": true}

var plSimple = map[string]bool{
	"exit": true, "continue": true, "raise": true, "assert": true, "get": true, "fetch": true, "move": true,
}

var integerTypes = map[string]bool{"smallint": true, "integer": true, "int": true, "bigint": true}

var plReserved = wordSet(`all begin by case declare else end execute for foreach from if in into loop not null or
	strict then to using when while`)

func (r *statementReader) readPlpgsqlBody(body string) (bool, error) {
	return r.readPlpgsqlContext(body, routineContext{})
}

func (r *statementReader) readPlpgsqlContext(body string, context routineContext) (bool, error) {
	defer r.callScope()()
	tokens, err := lexedTokens(body)
	if err != nil {
		return false, err
	}
	r.identify(tokens)
	p := &plBody{r: r, sql: body, toks: tokens, skip: map[uint64]bool{}, executes: map[int]bool{}}
	p.scopes = append(p.scopes, context.scope())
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
	if err := p.calls(); err != nil {
		return false, err
	}
	r.settle(-1)
	return p.controls && !p.nonControl, nil
}

func (p *plBody) directives() {
	for p.punct(p.at, "#") && p.at+2 < len(p.toks) {
		p.at += 3
	}
}

func (p *plBody) query(from, to int) error {
	p.nonControl = true
	s := &stmt{r: p.r, sql: p.sql, toks: p.toks[from:to], pl: true}
	if err := s.decodeNames(); err != nil {
		return err
	}
	p.prepared = append(p.prepared, plPrepared{from: from, to: to, sql: s})
	s.dml()
	return nil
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
	p.references(p.at, end)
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
	outerLabel := p.label
	p.label = ""
	defer func() { p.label = outerLabel }()
	defer p.r.reading(p.r.statementAt(p.toks[p.at].start))()
	if p.punct(p.at, "<<") {
		if p.at+2 >= len(p.toks) || !isNamePart(p.toks[p.at+1].kind) || !p.punct(p.at+2, ">>") {
			return p.refusal("a block label")
		}
		p.label = identifierAt(p.sql, p.toks, p.at+1)
		p.at += 3
		if p.at >= len(p.toks) || plTerminators[p.word(p.at)] {
			return p.refusal("a labelled statement")
		}
	}
	p.references(p.at, p.endOf(p.at))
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
		start := p.at
		if err := p.until("loop"); err != nil {
			return err
		}
		if head == "while" {
			p.expressions(start, p.at)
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
			if err := p.query(p.at, p.endOf(p.at)); err != nil {
				return err
			}
		}
		p.skipStatement()
	case head == "perform":
		p.nonControl = true
		p.r.statements = append(p.r.statements, DML{})
		p.perform(p.at, p.endOf(p.at))
		p.skipStatement()
	case head == "execute":
		if err := p.execute("into", "using"); err != nil {
			return err
		}
		p.skipStatement()
	case head == "open":
		p.controls = true
		return p.open()
	case p.assignment() >= 0:
		p.controls = true
		value := p.assignment() + 1
		p.own(p.at, value)
		p.expressions(value, p.endOf(p.at))
		p.skipStatement()
	case head == "null", head == "commit", head == "rollback", head == "close":
		p.simpleControl()
	case head == "return":
		p.controls = true
		from := p.at + 1
		if p.is(from, "next") {
			from++
		}
		p.expressions(from, p.endOf(p.at))
		p.skipStatement()
	case plSimple[head]:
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
		(&stmt{r: p.r, sql: p.sql, toks: p.toks[from:end], pl: true}).unclassified()
	} else {
		p.controls = true
	}
	p.at = end + 1
}

func (p *plBody) declarations() map[string]plDatum {
	declared := map[string]plDatum{}
	leave := p.enter(p.label, declared)
	defer leave()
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
		name := identifierAt(p.sql, p.toks, p.at)
		i := p.at + 1
		p.references(i, end)
		constant := p.is(i, "constant")
		if constant {
			i++
		}
		datum := plDatum{kind: plUnknown, constant: constant}
		switch {
		case p.is(i, "alias", "for") && i+2 < end:
			stream := plSQLStream{p: p, s: &stmt{r: p.r, sql: p.sql, toks: p.toks[:end]}, at: i + 2}
			if target := stream.next(true, false); target.to == end {
				datum = target.datum
			}
			p.own(p.at, end)
		case p.is(i, "cursor") || p.is(i, "scroll", "cursor") || p.is(i, "no", "scroll", "cursor") || p.is(i, "refcursor"):
			datum = plDatum{kind: plScalar, constant: constant, cursor: true}
			query := p.endOf(i, "for", "is")
			p.own(p.at, min(query+1, end))
			p.readSpan(query+1, end, func(s *stmt) bool { return s.readQuery(0, len(s.toks)).failure == queryOK })
		default:
			datum = p.declarationType(i, end)
			datum.constant = constant
			value := p.declarationValue(i, end)
			p.own(p.at, min(value+1, end))
			p.expressions(value+1, end)
		}
		if name != "" {
			declared[name] = datum
		}
		p.at = end + 1
	}
	return declared
}

func (p *plBody) declarationValue(from, end int) int {
	for i, depth := from, 0; i < end; i++ {
		switch {
		case p.punct(i, "("), p.punct(i, "["):
			depth++
		case p.punct(i, ")"), p.punct(i, "]"):
			depth--
		case depth == 0 && (p.is(i, "default") || p.punct(i, ":=") || p.punct(i, "=")):
			return i
		}
	}
	return end
}

func (p *plBody) own(from, to int) {
	for _, token := range p.toks[from:min(to, len(p.toks))] {
		markToken(&p.owned, token.id)
	}
}

func (p *plBody) readSpan(from, to int, read func(*stmt) bool) {
	if from >= to {
		return
	}
	tokens, err := unicodeNames(p.sql, p.toks[from:to])
	if err == nil && read(&stmt{r: p.r, sql: p.sql, toks: tokens, pl: true}) {
		p.own(from, to)
		return
	}
	for _, token := range p.toks[from:to] {
		markToken(&p.r.unread, token.id)
	}
}

func (p *plBody) expressions(from, to int) {
	p.readSpan(from, to, func(s *stmt) bool {
		q := &queryRead{}
		for _, item := range s.items(0, len(s.toks)) {
			if s.qualification(q, item.from, item.to) != item.to {
				return false
			}
		}
		return q.failure == queryOK
	})
}

func (p *plBody) perform(from, to int) {
	p.readSpan(from, to, func(s *stmt) bool {
		q, b := &queryRead{}, len(s.toks)
		i := s.outputList(q, 0, b)
		if s.is(i, "from") {
			i = s.tableList(q, i+1, b)
		}
		return s.sourceClauses(q, i, b) == b && q.failure == queryOK
	})
}

func (p *plBody) block(declared map[string]plDatum) error {
	if err := p.expect("begin"); err != nil {
		return err
	}
	defer p.enter(p.label, declared)()
	from := len(p.r.statements)
	if err := p.statements(); err != nil {
		return err
	}
	if p.is(p.at, "exception") {
		p.at++
		scope := &p.scopes[len(p.scopes)-1]
		if scope.names == nil {
			scope.names = map[string]plDatum{}
		}
		scope.names["sqlstate"] = plDatum{kind: plScalar, constant: true}
		scope.names["sqlerrm"] = plDatum{kind: plScalar, constant: true}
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

func (p *plBody) enter(label string, declared map[string]plDatum) (leave func()) {
	p.scopes = append(p.scopes, plScope{label: label, names: declared})
	return func() { p.scopes = p.scopes[:len(p.scopes)-1] }
}

func (p *plBody) argument(tokens []sqlToken, i int) plDatum {
	s := &stmt{sql: p.sql, toks: tokens}
	if !s.relationIdentifier(i) {
		return plDatum{}
	}
	datum, _ := p.resolve([]string{s.single(i)})
	return datum
}

func (p *plBody) resolve(parts []string) (datum plDatum, whole bool) {
	if len(parts) == 0 {
		return plDatum{}, false
	}
	field := func(of plDatum) plDatum { return plDatum{kind: plScalar, constant: of.constant} }
	candidate := plDatum{}
	for k := len(p.scopes) - 1; k >= 0; k-- {
		scope := p.scopes[k]
		if found, ok := scope.names[parts[0]]; ok {
			if len(parts) == 1 {
				return found, true
			}
			switch found.kind {
			case plRecord:
				if candidate.kind != plMissing {
					return plDatum{}, false
				}
				return field(found), false
			case plUnknown:
				if candidate.kind != plMissing {
					return plDatum{}, false
				}
				candidate = field(found)
			}
		}
		if len(parts) > 1 && scope.label == parts[0] {
			if found, ok := scope.names[parts[1]]; ok {
				if candidate.kind != plMissing {
					return plDatum{}, false
				}
				if len(parts) == 2 {
					return found, true
				}
				switch found.kind {
				case plRecord:
					return field(found), false
				case plUnknown:
					candidate = field(found)
				}
			}
		}
	}
	return candidate, false
}

func (p *plBody) references(from, to int) {
	stream := plSQLStream{p: p, s: &stmt{r: p.r, sql: p.sql, toks: p.toks[:to]}, at: from}
	for stream.at < to {
		at := stream.at
		token := stream.next(true, false)
		if token.to > at+1 && token.datum.kind != plMissing && !p.punct(at-1, ".") {
			p.procedural(p.toks[at])
		}
	}
}

func (p *plBody) intoTargets(s *stmt, i int) {
	stream := plSQLStream{p: p, s: s, at: i}
	token := stream.next(true, false)
	if token.keyword == "strict" {
		token = stream.next(true, false)
	}
	for token.from < len(s.toks) && token.keyword == "" && (isNamePart(s.toks[token.from].kind) || s.toks[token.from].kind == sqlParam) {
		p.procedural(s.toks[token.from])
		if !s.punct(token.to, ",") {
			return
		}
		stream.at = token.to + 1
		token = stream.next(true, false)
	}
}

func (p *plBody) procedural(token sqlToken) {
	markToken(&p.r.procedural, token.id)
}

func plTypeKind(typ pgType) plDatumKind {
	if typ.dimensions > 0 {
		return plScalar
	}
	if len(typ.parts) == 0 || typ.pct {
		return plUnknown
	}
	if (typ.schema() == "" || typ.schema() == "pg_catalog") && typ.name() == "record" {
		return plRecord
	}
	if (typ.schema() == "" || typ.schema() == "pg_catalog") && strings.HasPrefix(typ.name(), "any") {
		return plUnknown
	}
	if typ.catalog() || typ.schema() == "" && catalogTypeNames[typ.name()] {
		if strings.HasPrefix(typ.name(), "pg_") {
			return plUnknown
		}
		return plScalar
	}
	return plUnknown
}

func (p *plBody) declarationType(from, end int) plDatum {
	to := from
scan:
	for depth := 0; to < end; to++ {
		switch {
		case p.punct(to, "("), p.punct(to, "["):
			depth++
		case p.punct(to, ")"), p.punct(to, "]"):
			depth--
		case depth == 0 && (p.is(to, "collate") || p.is(to, "not") || p.is(to, "default") || p.punct(to, "=") || p.punct(to, ":=")):
			break scan
		}
	}
	unknown := plDatum{kind: plUnknown}
	if to == from {
		return unknown
	}
	stream := plSQLStream{p: p, s: &stmt{r: p.r, sql: p.sql, toks: p.toks[:to]}, at: from}
	named := p.toks[from].kind == sqlParam || isNamePart(p.toks[from].kind) && !plReserved[p.word(from)]
	if source := stream.next(true, false); named && p.punct(source.to, "%") {
		copied := unknown
		switch {
		case p.is(source.to+1, "type"):
			if source.whole && source.datum.kind != plMissing {
				copied = plDatum{kind: source.datum.kind}
			}
		case p.is(source.to+1, "rowtype"):
			copied = plDatum{kind: plRecord}
		default:
			return unknown
		}
		i := source.to + 2
		for p.punct(i, "[") || p.is(i, "array") {
			copied = plDatum{kind: plScalar}
			if p.is(i, "array") {
				i++
				if !p.punct(i, "[") {
					continue
				}
			}
			i = closingIndex(p.sql, p.toks, i) + 1
		}
		if i != to {
			return unknown
		}
		return copied
	}
	fragment, err := unicodeNames(p.sql, p.toks[from:to])
	if err != nil {
		return unknown
	}
	s := stmt{r: p.r, sql: p.sql, toks: fragment}
	typ, next, ok := s.typeAt(0)
	if !ok || next != len(fragment) {
		return unknown
	}
	return plDatum{kind: plTypeKind(typ), integer: integerKeyword(p.sql, fragment)}
}

func integerKeyword(sql string, tokens []sqlToken) bool {
	return len(tokens) == 1 && tokens[0].kind == sqlWord && integerTypes[wordAt(sql, tokens, 0)]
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
		start := p.at
		if err := p.until("then"); err != nil {
			return err
		}
		p.expressions(start, p.at)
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
		start := p.at
		if err := p.until("when"); err != nil {
			return err
		}
		p.expressions(start, p.at)
	}
	for p.is(p.at, "when") {
		p.at++
		start := p.at
		if err := p.until("then"); err != nil {
			return err
		}
		p.expressions(start, p.at)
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
	cursor := !dynamic && p.cursorLoop(start, p.at)
	declares := !dynamic && (p.is(start, "reverse") || cursor)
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
			if err := p.query(start, p.at); err != nil {
				return err
			}
		}
	}
	var declared map[string]plDatum
	if declares {
		kind := plScalar
		if cursor {
			kind = plRecord
		}
		declared = map[string]plDatum{identifierAt(p.sql, p.toks, target): {kind: kind}}
	}
	defer p.enter(p.label, declared)()
	p.at++
	return p.loopBody()
}

func (p *plBody) cursorLoop(start, end int) bool {
	if start >= end {
		return false
	}
	stream := plSQLStream{p: p, s: &stmt{r: p.r, sql: p.sql, toks: p.toks[:end]}, at: start}
	source := stream.next(true, false)
	if !source.whole || !source.datum.cursor {
		return false
	}
	return source.to == end || p.punct(source.to, "(") && closingIndex(p.sql, p.toks, source.to) == end-1
}

func (p *plBody) execute(stops ...string) error {
	p.nonControl = true
	p.executes[p.at] = true
	p.at++
	end := p.endOf(p.at, stops...)
	using := p.word(p.endOf(end, "using", "loop")) == "using"
	tokens, err := unicodeNames(p.sql, p.toks[p.at:end])
	if err != nil {
		return err
	}
	p.prepared = append(p.prepared, plPrepared{from: p.at, to: end, sql: &stmt{r: p.r, sql: p.sql, toks: tokens}})
	p.expressions(p.at, end)
	argument := func(i int) plDatum { return p.argument(tokens, i) }
	if err := p.r.dynamic(p.sql, tokens, argument, using); err != nil {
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
			if err := p.query(p.at, p.endOf(p.at)); err != nil {
				return err
			}
		}
	}
	p.skipStatement()
	return nil
}

func (p *plBody) assignment() int {
	i := p.at
	if i >= len(p.toks) || !isNamePart(p.toks[i].kind) {
		return -1
	}
	for i++; ; {
		switch {
		case p.punct(i, ".") && i+1 < len(p.toks) && isNamePart(p.toks[i+1].kind):
			i += 2
		case p.punct(i, "["):
			i = closingIndex(p.sql, p.toks, i) + 1
		case p.punct(i, ":="), p.punct(i, "="):
			return i
		default:
			return -1
		}
	}
}

func (p *plBody) sqlStatement() error {
	p.nonControl = true
	from := p.at
	to, complete := statementEnd(p.sql, p.toks, from)
	s := &stmt{r: p.r, sql: p.sql, toks: p.toks[from:to]}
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
	canonical, ok := p.prepareSQL(s)
	if err := canonical.decodeNames(); err != nil {
		return err
	}
	p.prepared = append(p.prepared, plPrepared{from: from, to: to, sql: canonical})
	canonical.headerSkips(p.skip)
	if !ok {
		s.unclassified()
		return nil
	}
	return canonical.classify()
}

var plUnreserved = wordSet("insert merge import")

type plToken struct {
	from, to int
	keyword  string
	datum    plDatum
	whole    bool
}

type plSQLStream struct {
	p       *plBody
	s       *stmt
	at      int
	pending *plToken
}

func (stream *plSQLStream) next(normal, initial bool) plToken {
	if stream.pending != nil {
		token := *stream.pending
		stream.pending = nil
		return token
	}
	i := stream.at
	token := plToken{from: i, to: min(i+1, len(stream.s.toks))}
	if i >= len(stream.s.toks) {
		return token
	}
	s := stream.s
	if isNamePart(s.toks[i].kind) && !plReserved[s.word(i)] || s.toks[i].kind == sqlParam {
		var parts [3]string
		count, end := 0, i
		for {
			part := s.single(end)
			if s.toks[end].kind == sqlParam {
				part = s.sql[s.toks[end].start:s.toks[end].end]
			}
			parts[count] = part
			count++
			end++
			if count == len(parts) || !s.punct(end, ".") || end+1 >= len(s.toks) ||
				!isNamePart(s.toks[end+1].kind) || plReserved[s.word(end+1)] {
				break
			}
			end++
		}
		token.to = end
		if normal && !initial || count > 1 {
			token.datum, token.whole = stream.p.resolve(parts[:count])
		}
		if count == 1 && token.datum.kind == plMissing && s.toks[i].kind == sqlWord && plUnreserved[s.word(i)] {
			token.keyword = s.word(i)
		}
	} else {
		token.keyword = s.word(i)
	}
	stream.at = token.to
	return token
}

func (stream *plSQLStream) target() (int, bool) {
	token := stream.next(true, false)
	if token.keyword == "strict" {
		token = stream.next(true, false)
	}
	count := 0
	for {
		if token.datum.kind == plMissing || token.datum.constant {
			return token.to, false
		}
		count++
		end, kind := token.to, token.datum.kind
		next := stream.next(true, false)
		if !stream.s.punct(next.from, ",") {
			stream.pending = &next
			return end, count == 1 || kind == plScalar
		}
		if kind != plScalar || count >= 1024 {
			return end, false
		}
		token = stream.next(true, false)
		if token.datum.kind != plScalar {
			return token.to, false
		}
	}
}

func (p *plBody) prepareSQL(s *stmt) (*stmt, bool) {
	if s.is(0, "call") || s.is(0, "do") {
		return s, true
	}
	stream := plSQLStream{p: p, s: s}
	first := stream.next(true, true)
	if first.keyword != "insert" && first.keyword != "merge" && first.keyword != "import" {
		next := stream.next(true, false)
		stream.pending = &next
	}
	into, end := -1, -1
	previous := first
	for {
		token := stream.next(false, false)
		if token.from >= len(s.toks) {
			break
		}
		if token.keyword == "into" && previous.keyword != "insert" && previous.keyword != "merge" && first.keyword != "import" {
			p.intoTargets(s, token.to)
			if into >= 0 {
				return s, false
			}
			var ok bool
			into = token.from
			if end, ok = stream.target(); !ok {
				return s, false
			}
		}
		previous = token
	}
	if into < 0 {
		return s, true
	}
	return s.withoutTokens(into, end), true
}

func (s *stmt) withoutTokens(from, to int) *stmt {
	start, stop := s.toks[0].start, s.toks[len(s.toks)-1].end
	cut, resume := s.toks[from].start, stop
	if to < len(s.toks) {
		resume = s.toks[to].start
	}
	text := s.sql[start:cut] + " " + s.sql[resume:stop]
	tokens := make([]sqlToken, 0, len(s.toks)-(to-from))
	for i, token := range s.toks {
		switch {
		case i < from:
			token.start -= start
			token.end -= start
		case i < to:
			continue
		default:
			token.start += cut - start + 1 - resume
			token.end += cut - start + 1 - resume
		}
		tokens = append(tokens, token)
	}
	return &stmt{r: s.r, sql: text, toks: tokens, pl: s.pl}
}

func (s *stmt) decodeNames() error {
	tokens, err := unicodeNames(s.sql, s.toks)
	if err == nil {
		s.toks = tokens
	}
	return err
}

func (p *plBody) calls() error {
	visit := func(sql string, tokens []sqlToken) {
		p.r.collectCalls(sql, tokens, p.skip)
		p.r.settingCalls(sql, tokens, p.skip)
	}
	gap := func(from, to int) error {
		for _, token := range p.toks[from:to] {
			if !p.owned[token.id] {
				markToken(&p.r.unread, token.id)
			}
		}
		tokens, err := unicodeNames(p.sql, p.toks[from:to])
		if err == nil {
			visit(p.sql, tokens)
		}
		return err
	}
	from := 0
	for _, prepared := range p.prepared {
		if err := gap(from, prepared.from); err != nil {
			return err
		}
		visit(prepared.sql.sql, prepared.sql.toks)
		from = prepared.to
	}
	return gap(from, len(p.toks))
}
