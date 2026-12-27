package pgmigrate

import (
	"fmt"
	"slices"
	"strings"
)

type statementReader struct {
	statements    []Statement
	calls         []RelationName
	executedCalls []RelationName
	retainedCalls []RelationName
	retained      map[uint64]bool
	declarations  map[uint64]bool
	objects       map[uint64]bool
	procedural    map[uint64]bool
	projections   map[uint64]bool
	unread        map[uint64]bool
	nextToken     uint64
	functionDepth int
	dormant       []statementRange
	template      bool
	claims        []*templateOrigin
	templates     []statementRange
	nameTemplates []statementRange
	valued        []statementRange
	usings        []statementRange
	bodies        []statementRange
	functions     []statementRange
	handled       []statementRange
	at            []int
	current       int
	offset        int
}

type statementRange struct{ from, to int }

func within(ranges []statementRange, i int) bool {
	return slices.ContainsFunc(ranges, func(t statementRange) bool { return t.from <= i && i < t.to })
}

func (r *statementReader) body(function bool, offset int, read func() error) error {
	from := len(r.statements)
	r.settle(r.current)
	outer := r.offset
	r.offset = offset
	err := read()
	r.settle(-1)
	r.offset = outer
	held := statementRange{from: from, to: len(r.statements)}
	r.bodies = append(r.bodies, held)
	if function {
		r.functions = append(r.functions, held)
	}
	return err
}

func (r *statementReader) identify(tokens []sqlToken) {
	for i := range tokens {
		if tokens[i].id == 0 {
			r.nextToken++
			tokens[i].id = r.nextToken
			tokens[i].sourceStart = tokens[i].start
		}
	}
}

func (r *statementReader) declaration(tokens []sqlToken) (done func()) {
	if r.declarations == nil {
		r.declarations = make(map[uint64]bool)
	}
	for _, token := range tokens {
		r.declarations[token.id] = true
	}
	from := len(r.statements)
	r.functionDepth++
	return func() {
		r.functionDepth--
		r.dormant = append(r.dormant, statementRange{from: from, to: len(r.statements)})
	}
}

func (r *statementReader) templated(i int) bool { return within(r.templates, i) }

func (r *statementReader) statementAt(start int) int {
	switch {
	case r.template:
		return r.current
	case r.offset < 0:
		return -1
	}
	return r.offset + start
}

func (r *statementReader) reading(at int) (done func()) {
	r.settle(r.current)
	outer := r.current
	r.current = at
	return func() {
		r.settle(r.current)
		r.current = outer
	}
}

func (r *statementReader) settle(at int) {
	for len(r.at) < len(r.statements) {
		r.at = append(r.at, at)
	}
}

func (r *statementReader) bodyOffset(sql string, token sqlToken) int {
	if r.template || r.offset < 0 || token.kind != sqlDollarString {
		return -1
	}
	return r.offset + token.sourceStart + strings.IndexByte(sql[token.start+1:token.end], '$') + 2
}

func significantTokens(text string) ([]sqlToken, error) {
	tokens, err := lexedTokens(text)
	if err != nil {
		return nil, err
	}
	return unicodeNames(text, tokens)
}

func lexedTokens(text string) ([]sqlToken, error) {
	read := readingOf(text, true)
	if read.failure >= 0 {
		return nil, fmt.Errorf("PostgreSQL's lexer refuses the text at byte %d, whose line begins %q", read.failure, firstLine(text[read.failure:]))
	}
	var tokens []sqlToken
	for _, token := range read.tokens {
		if token.kind != sqlSpace && token.kind != sqlComment {
			tokens = append(tokens, token)
		}
	}
	return tokens, nil
}

func (r *statementReader) readSQL(text string) error {
	tokens, err := significantTokens(text)
	if err != nil {
		return err
	}
	return r.readTokens(text, tokens)
}

func (r *statementReader) callScope() (done func()) {
	outer := r.retained
	r.retained = nil
	return func() { r.retained = outer }
}

func (r *statementReader) readTokens(text string, tokens []sqlToken) error {
	defer r.callScope()()
	r.identify(tokens)
	skip := map[uint64]bool{}
	for from := 0; from < len(tokens); {
		to, complete := statementEnd(text, tokens, from)
		if to > from {
			s := &stmt{r: r, sql: text, toks: tokens[from:to]}
			s.headerSkips(skip)
			done := r.reading(r.statementAt(tokens[from].start))
			var err error
			if complete {
				err = s.classify()
			} else {
				s.unclassified()
			}
			done()
			if err != nil {
				return err
			}
		}
		from = to + 1
	}
	r.collectCalls(text, tokens, skip)
	r.settingCalls(text, tokens, skip)
	r.settle(-1)
	return nil
}

func (r *statementReader) readTemplate(text string, origins []templateOrigin, values, using bool) error {
	from := len(r.statements)
	defer func() {
		held := statementRange{from: from, to: len(r.statements)}
		r.templates = append(r.templates, held)
		if slices.ContainsFunc(origins, func(origin templateOrigin) bool { return origin.kind == 'I' }) {
			r.nameTemplates = append(r.nameTemplates, held)
		}
		if values {
			r.valued = append(r.valued, held)
		}
		if using {
			r.usings = append(r.usings, held)
		}
	}()
	tokens, err := significantTokens(text)
	if err != nil {
		r.statements = append(r.statements, DynamicSQL{why: dynamicUnlexed})
		return nil
	}
	for i, origin := 0, 0; i < len(tokens) && origin < len(origins); {
		switch {
		case tokens[i].end <= origins[origin].start:
			i++
		case origins[origin].end <= tokens[i].start:
			origin++
		default:
			tokens[i].origin = &origins[origin]
			i++
		}
	}
	outer, claimed := r.template, len(r.claims)
	r.template = true
	err = r.readTokens(text, tokens)
	r.template, r.claims = outer, r.claims[:claimed]
	return err
}

func (r *statementReader) dynamic(sql string, tokens []sqlToken, argument func(i int) plDatum, using bool) error {
	switch {
	case len(tokens) == 1 && isStringLiteral(tokens[0].kind):
		r.statements = append(r.statements, DynamicSQL{why: dynamicLiteral})
		return nil
	case len(tokens) >= 4 && wordAt(sql, tokens, 0) == "format" && punctAt(sql, tokens, 1, "(") &&
		closingIndex(sql, tokens, 1) == len(tokens)-1 && (punctAt(sql, tokens, 3, ",") || len(tokens) == 4):
		value, ok := literalValue(sql, tokens[2])
		if !ok {
			break
		}
		arguments := (&stmt{sql: sql, toks: tokens}).items(4, len(tokens)-1)
		integerArgument := func(k int) bool {
			if k >= len(arguments) {
				return false
			}
			a := arguments[k]
			return a.to == a.from+1 && isNamePart(tokens[a.from].kind) && argument(a.from).integer
		}
		if text, origins, ok := renderTemplate(value, templatePlaceholder, integerArgument); ok {
			return r.readTemplate(text, origins, valueArguments(sql, tokens, arguments, argument), using)
		}
		if st, ok := placeholderConstraint(value); ok {
			r.statements = append(r.statements, st)
			return nil
		}
		r.statements = append(r.statements, DynamicSQL{why: dynamicTemplate})
		return nil
	}
	r.statements = append(r.statements, DynamicSQL{})
	return nil
}

func valueArguments(sql string, tokens []sqlToken, arguments []span, argument func(i int) plDatum) bool {
	for _, a := range arguments {
		if a.to != a.from+1 {
			return false
		}
		token := tokens[a.from]
		switch token.kind {
		case sqlWord, sqlQuotedIdentifier:
			if argument(a.from).kind == plMissing {
				return false
			}
		case sqlString:
			if quote := strings.TrimPrefix(strings.TrimPrefix(sql[token.start:token.end], "E"), "e"); quote[0] != '\'' {
				return false
			}
		case sqlDollarString, sqlNumber:
		default:
			return false
		}
	}
	return true
}

func placeholderConstraint(format string) (PlaceholderConstraint, bool) {
	text, origins, ok := renderTemplate(format, templatePlaceholder, nil)
	if !ok {
		return PlaceholderConstraint{}, false
	}
	r := statementReader{}
	if err := r.readTemplate(text, origins, false, false); err != nil || len(r.statements) != 1 {
		return PlaceholderConstraint{}, false
	}
	st, ok := r.statements[0].(PlaceholderConstraint)
	return st, ok
}

func renderTemplate(format string, name func(placeholder string) string, integer func(argument int) bool) (string, []templateOrigin, bool) {
	if strings.ContainsAny(format, `'"\`) {
		return "", nil, false
	}
	space := func(c byte) bool { return c == ' ' || c == '\t' || c == '\n' || c == '\r' }
	var b strings.Builder
	var origins []templateOrigin
	argument := 0
	for i := 0; i < len(format); i++ {
		if format[i] != '%' {
			b.WriteByte(format[i])
			continue
		}
		if i+1 == len(format) {
			return "", nil, false
		}
		c := format[i+1]
		if c == '%' {
			b.WriteByte('%')
			i++
			continue
		}
		if c != 'I' && c != 'L' && c != 's' || i == 0 ||
			!space(format[i-1]) && strings.IndexByte("(,.", format[i-1]) < 0 ||
			i+2 < len(format) && !space(format[i+2]) && strings.IndexByte("),.", format[i+2]) < 0 {
			return "", nil, false
		}
		origin := templateOrigin{kind: c, start: b.Len()}
		switch {
		case c != 's' || integer == nil:
			b.WriteString(name(format[i : i+2]))
		case integer(argument):
			origin.integer = true
			b.WriteByte('0')
		default:
			return "", nil, false
		}
		origin.end = b.Len()
		origins = append(origins, origin)
		argument++
		i++
	}
	text := b.String()
	for _, token := range readingOf(text, true).tokens {
		if token.kind == sqlComment || token.kind == sqlDollarString {
			return "", nil, false
		}
	}
	return text, origins, true
}

func backslashBeforeQuote(text string) bool {
	if !strings.Contains(text, `\'`) {
		return false
	}
	for _, token := range readingOf(text, true).tokens {
		literal := text[token.start:token.end]
		if token.kind == sqlString && literal[0] != 'e' && literal[0] != 'E' && strings.Contains(literal, `\'`) {
			return true
		}
	}
	return false
}

func templatePlaceholder(placeholder string) string { return "\"\x01" + placeholder[1:] + "\"" }

func literalValue(sql string, token sqlToken) (string, bool) {
	text := sql[token.start:token.end]
	switch token.kind {
	case sqlDollarString:
		open := strings.IndexByte(text[1:], '$') + 2
		return text[open : len(text)-open], true
	case sqlString:
		if text[0] == 'e' || text[0] == 'E' {
			if strings.IndexByte(text, '\\') >= 0 {
				return "", false
			}
			text = text[1:]
		}
		if text[0] != '\'' {
			return "", false
		}
		var b strings.Builder
		for i := 1; i < len(text); i++ {
			if text[i] != '\'' {
				b.WriteByte(text[i])
				continue
			}
			if i+1 < len(text) && text[i+1] == '\'' {
				b.WriteByte('\'')
				i++
				continue
			}
			n := matchWhitespaceWithNewline(text, i+1)
			if n < 0 || i+1+n >= len(text) || text[i+1+n] != '\'' {
				break
			}
			i += n + 1
		}
		return b.String(), true
	}
	return "", false
}

func isStringLiteral(kind sqlTokenKind) bool {
	return kind == sqlString || kind == sqlDollarString || kind == sqlUnicodeEscape
}

func (s *stmt) stringLiteralEnd(i int) (int, bool) {
	if i >= len(s.toks) || !isStringLiteral(s.toks[i].kind) {
		return i, false
	}
	next := i + 1
	if s.toks[i].kind != sqlUnicodeEscape || !s.is(next, "uescape") {
		return next, true
	}
	if next+1 >= len(s.toks) || !simpleString(s.sql, s.toks[next+1]) {
		return next, false
	}
	value, decoded := literalValue(s.sql, s.toks[next+1])
	return next + 2, !decoded || unicodeEscapeCharacter(value)
}

func simpleString(sql string, token sqlToken) bool {
	switch token.kind {
	case sqlDollarString:
		return true
	case sqlString:
		return strings.IndexByte("'eE", sql[token.start]) >= 0
	}
	return false
}

func statementEnd(sql string, tokens []sqlToken, from int) (int, bool) {
	i := from + 1
	if wordAt(sql, tokens, i) == "or" && wordAt(sql, tokens, i+1) == "replace" {
		i += 2
	}
	if wordAt(sql, tokens, from) == "create" && (wordAt(sql, tokens, i) == "function" || wordAt(sql, tokens, i) == "procedure") {
		routine := tokens[from:]
		first := 0
		for first < len(routine) && !punctAt(sql, routine, first, ";") {
			first++
		}
		named, err := unicodeNames(sql, routine[:first])
		if err != nil {
			return from + first, false
		}
		folded := len(named) != first || len(named) > 0 && &named[0] != &routine[0]
		if folded {
			routine = append(named, routine[first:]...)
		}
		s := stmt{r: &statementReader{}, sql: sql, toks: routine}
		header, complete := s.functionHeader(i + 1 - from)
		if !folded {
			return from + header.end, complete
		}
		if header.end == len(routine) {
			return len(tokens), complete
		}
		at, _ := slices.BinarySearchFunc(tokens[from:], routine[header.end].start, func(token sqlToken, start int) int {
			return token.start - start
		})
		return from + at, complete
	}
	for i := from; i < len(tokens); i++ {
		if punctAt(sql, tokens, i, ";") {
			return i, true
		}
	}
	return len(tokens), true
}

func wordAt(sql string, tokens []sqlToken, i int) string {
	if i < 0 || i >= len(tokens) || tokens[i].kind != sqlWord {
		return ""
	}
	return downcaseIdentifier(sql[tokens[i].start:tokens[i].end])
}

func punctAt(sql string, tokens []sqlToken, i int, mark string) bool {
	return i >= 0 && i < len(tokens) && tokens[i].kind == sqlOther && sql[tokens[i].start:tokens[i].end] == mark
}

func closingIndex(sql string, tokens []sqlToken, i int) int {
	depth := 0
	for j := i; j < len(tokens); j++ {
		switch {
		case punctAt(sql, tokens, j, "("), punctAt(sql, tokens, j, "["):
			depth++
		case punctAt(sql, tokens, j, ")"), punctAt(sql, tokens, j, "]"):
			depth--
			if depth == 0 {
				return j
			}
		}
	}
	return len(tokens)
}

func isNamePart(kind sqlTokenKind) bool { return kind == sqlWord || kind == sqlQuotedIdentifier }

type nameRef struct {
	name         RelationName
	parts        []string
	placeholders []string
	from, to     int
	ok           bool
}

func (r *statementReader) placeholderAt(tokens []sqlToken, i int) string {
	if !r.template || i < 0 || i >= len(tokens) || tokens[i].origin == nil {
		return ""
	}
	return "%" + string(tokens[i].origin.kind)
}

func (r *statementReader) nameAt(sql string, tokens []sqlToken, i int) nameRef {
	n := nameRef{from: i, to: i}
	for j := i; j < len(tokens) && isNamePart(tokens[j].kind); {
		token := tokens[j]
		part := token.identifier
		if token.kind == sqlWord {
			part = downcaseIdentifier(sql[token.start:token.end])
		}
		n.parts = append(n.parts, truncateIdentifier(part))
		placeholder := r.placeholderAt(tokens, j)
		if placeholder != "" && n.placeholders == nil {
			n.placeholders = make([]string, len(n.parts)-1, len(n.parts)+1)
		}
		if n.placeholders != nil {
			n.placeholders = append(n.placeholders, placeholder)
		}
		n.to = j + 1
		if !punctAt(sql, tokens, j+1, ".") || j+2 >= len(tokens) || !isNamePart(tokens[j+2].kind) {
			break
		}
		j += 2
	}
	if len(n.parts) == 0 {
		return n
	}
	n.ok = true
	n.name = nameOfParts(n.parts, n.placeholders)
	return n
}

func nameOfParts(parts, placeholders []string) RelationName {
	if len(parts) == 0 {
		return RelationName{}
	}
	last := len(parts) - 1
	if k := slices.IndexFunc(placeholders, func(p string) bool { return p != "" }); k >= 0 {
		n := RelationName{Placeholder: placeholders[k]}
		if last > 0 {
			switch {
			case placeholders[last-1] != "":
				n.SchemaPlaceholder = placeholders[last-1]
				if placeholders[last] == "" {
					n.Name = parts[last]
				}
			case parts[last-1] != "public":
				n.Schema = parts[last-1]
			}
		}
		return n
	}
	n := RelationName{Name: parts[last]}
	if last > 0 && parts[last-1] != "public" {
		n.Schema = parts[last-1]
	}
	return n
}

var reservedKeywords = map[string]bool{}

func init() {
	for _, word := range strings.Fields(`all analyse analyze and any array as asc asymmetric both case cast check
		collate column constraint create current_catalog current_date current_role current_time
		current_timestamp current_user default deferrable desc distinct do else end except false fetch for
		foreign from grant group having in initially intersect into lateral leading limit localtime
		localtimestamp not null offset on only or order placing primary references returning select
		session_user some symmetric system_user table then to trailing true union unique user using
		variadic when where window with`) {
		reservedKeywords[word] = true
	}
}

func (r *statementReader) collectCalls(sql string, tokens []sqlToken, skip map[uint64]bool) {
	for i := 0; i < len(tokens); {
		if !isNamePart(tokens[i].kind) {
			i++
			continue
		}
		n := r.nameAt(sql, tokens, i)
		if punctAt(sql, tokens, i-1, ".") {
			receiver := i - 2
			datum := receiver >= 0 && r.procedural[tokens[receiver].id]
			selected := receiver >= 0 && (punctAt(sql, tokens, receiver, ")") || punctAt(sql, tokens, receiver, "]") ||
				tokens[receiver].kind == sqlParam)
			if !datum && !punctAt(sql, tokens, n.to, "(") {
				for k, part := range n.parts {
					at := i + 2*k
					if (r.projections[tokens[at].id] || selected && r.unread[tokens[at].id]) &&
						(n.placeholders == nil || n.placeholders[k] == "") {
						r.call(tokens[at].id, RelationName{Name: part})
					}
				}
			}
			i = n.to
			continue
		}
		switch {
		case skip[tokens[i].id]:
		case punctAt(sql, tokens, n.to, "("):
			ignored := r.objects[tokens[i].id] ||
				len(n.parts) == 1 && (reservedName(sql, tokens, i) || wordAt(sql, tokens, i) == "values")
			if !ignored {
				r.call(tokens[i].id, n.name)
			}
		case r.fieldProjection(sql, tokens, n):
			r.call(tokens[i].id, RelationName{Name: n.parts[len(n.parts)-1]})
		}
		i = n.to
	}
}

func (r *statementReader) call(id uint64, name RelationName) {
	r.calls = append(r.calls, name)
	if r.functionDepth == 0 && !r.declarations[id] {
		if r.retained[id] {
			r.retainedCalls = append(r.retainedCalls, name)
		} else {
			r.executedCalls = append(r.executedCalls, name)
		}
	}
}

func (r *statementReader) fieldProjection(sql string, tokens []sqlToken, n nameRef) bool {
	last := len(n.parts) - 1
	switch {
	case last < 1, n.placeholders != nil && n.placeholders[last] != "", r.procedural[tokens[n.from].id]:
		return false
	case r.projections[tokens[n.from].id]:
		return true
	case punctAt(sql, tokens, n.to, "."), punctAt(sql, tokens, n.to, "%"), punctAt(sql, tokens, n.from-1, "::"):
		return false
	case n.to < len(tokens) && isStringLiteral(tokens[n.to].kind):
		return false
	}
	return r.unread[tokens[n.from].id]
}

func markToken(marked *map[uint64]bool, id uint64) {
	if *marked == nil {
		*marked = make(map[uint64]bool)
	}
	(*marked)[id] = true
}

func (r *statementReader) settingCalls(sql string, tokens []sqlToken, skip map[uint64]bool) {
	for i := 0; i < len(tokens); {
		if !isNamePart(tokens[i].kind) || punctAt(sql, tokens, i-1, ".") {
			i++
			continue
		}
		n := r.nameAt(sql, tokens, i)
		open := n.to
		if n.name.Name == "set_config" && punctAt(sql, tokens, open, "(") && !skip[tokens[i].id] {
			first, setting := open+1, eitherSetting
			if first+1 < len(tokens) && (punctAt(sql, tokens, first+1, ",") || punctAt(sql, tokens, first+1, ")")) {
				if value, ok := plainStringValue(sql[tokens[first].start:tokens[first].end]); ok && tokens[first].kind == sqlString {
					setting = strings.ToLower(value)
				}
			}
			refusal := settingRefusal("a set_config", setting)
			changesRole := setting == "role" || setting == "session_authorization"
			if refusal.why != "" || changesRole {
				r.statements = append(r.statements, NoTable{Head: "set_config", ChangesRole: changesRole, refusal: refusal})
			}
		}
		i = n.to
	}
}

func plainStringValue(literal string) (string, bool) {
	if len(literal) < 2 || literal[0] != '\'' || literal[len(literal)-1] != '\'' {
		return "", false
	}
	inner := literal[1 : len(literal)-1]
	if strings.Contains(strings.ReplaceAll(inner, "''", ""), "'") {
		return "", false
	}
	return strings.ReplaceAll(inner, "''", "'"), true
}
