package pgmigrate

import (
	"fmt"
	"slices"
	"strings"
)

// statementReader reads texts into statements and the names they call.
type statementReader struct {
	statements []Statement
	calls      []RelationName
	// template is set while the reader reads the SQL of a format template, whose placeholders it
	// wrote as quoted names (templatePlaceholder).
	template bool
	// templates holds the statements each execute's format template gave, nameTemplates those of
	// each template that holds a %I, valued those of each template whose format call's arguments are
	// each a variable or a literal (valueArguments), usings those of each template whose execute
	// has a using clause, bodies those each do body or body of a function or procedure the text
	// defines gave, functions those of a function's or procedure's body alone, and handled those of
	// each PL/pgSQL block with an exception clause.
	templates     []statementRange
	nameTemplates []statementRange
	valued        []statementRange
	usings        []statementRange
	bodies        []statementRange
	functions     []statementRange
	handled       []statementRange
	// at holds the Placed.At of each statement the reader has placed (settle), current the At of
	// the statement it reads now, and offset where the text it reads starts in the text it read
	// first, or -1 where no offset of that text maps there.
	at      []int
	current int
	offset  int
}

// statementRange is the statements from up to to of a reader.
type statementRange struct{ from, to int }

// within says whether the reader's statement i is one of ranges'.
func within(ranges []statementRange, i int) bool {
	return slices.ContainsFunc(ranges, func(t statementRange) bool { return t.from <= i && i < t.to })
}

// body reads a body with read, keeping the statements it gives as a body's, and as a function's
// or procedure's where function is set; offset is where the body starts in the text the reader
// read first, or -1 (bodyOffset). A statement the body gives with no statement of its own, such as
// the DynamicSQL of a body the reader does not read, stands at no statement's place.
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

// templated says whether a format template gave the reader's statement i.
func (r *statementReader) templated(i int) bool { return within(r.templates, i) }

// statementAt is the Placed.At of a statement whose first token starts at start in the text the
// reader reads: a template's statement runs at the statement of its execute.
func (r *statementReader) statementAt(start int) int {
	switch {
	case r.template:
		return r.current
	case r.offset < 0:
		return -1
	}
	return r.offset + start
}

// reading makes at the At of the statements the reader gives until the func it returns runs,
// which places them there; each statement it gave before keeps the At it was given under.
func (r *statementReader) reading(at int) (done func()) {
	r.settle(r.current)
	outer := r.current
	r.current = at
	return func() {
		r.settle(r.current)
		r.current = outer
	}
}

// settle places at each statement the reader has given and not placed.
func (r *statementReader) settle(at int) {
	for len(r.at) < len(r.statements) {
		r.at = append(r.at, at)
	}
}

// bodyOffset is where the PL/pgSQL body that token, a do's literal in sql, holds starts in the
// text the reader read first, or -1. Only a dollar quote holds its body as written: a '…' or E'…'
// literal's doubled quotes and escapes move each offset of its value, so the runner could not
// write a measure into it at a statement's place.
func (r *statementReader) bodyOffset(sql string, token sqlToken) int {
	if r.template || r.offset < 0 || token.kind != sqlDollarString {
		return -1
	}
	return r.offset + token.start + strings.IndexByte(sql[token.start+1:token.end], '$') + 2
}

// significantTokens is text's tokens but space and comments, as PostgreSQL's parser takes them with
// standard_conforming_strings on: each U&"…" name, with its uescape, one quoted identifier of the
// name it decodes (unicodeNames). A text the lexer refuses, and a U&"…" name the parser refuses, is
// an error.
func significantTokens(text string) ([]sqlToken, error) {
	tokens, err := lexedTokens(text)
	if err != nil {
		return nil, err
	}
	return unicodeNames(text, tokens)
}

// lexedTokens is text's tokens but space and comments, as PostgreSQL's lexer reads it with
// standard_conforming_strings on; a text the lexer refuses is an error.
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

// TokenKind is the kind of a Token.
type TokenKind int

const (
	TokenWord             TokenKind = iota + 1 // a keyword or an unquoted identifier
	TokenQuotedIdentifier                      // "…", or U&"…" with the uescape '…' that may follow it
	TokenLiteral                               // '…', E'…', B'…', X'…', N'…', $$…$$ or $tag$…$tag$
	TokenUnicodeEscape                         // U&'…', whose escapes the reader does not decode
	TokenNumber
	TokenParam // $1
	TokenOther // punctuation, an operator, or any other byte
)

// Token is one token of a text as the statement reader takes it (SignificantTokens): its kind, its
// text as written and, for a word or a quoted identifier, the name PostgreSQL reads, as the reader
// reads a name's part: a word downcased, a quoted name with each doubled quote one and a U&"…"
// name decoded, each cut to 63 bytes.
type Token struct {
	Kind  TokenKind
	Text  string
	Value string
}

// SignificantTokens is sql's tokens but space and comments, as the statement reader takes them
// (significantTokens): PostgreSQL 18's scan.l with standard_conforming_strings on, each U&"…" name
// decoded as its parser decodes it. A text the lexer refuses, and a U&"…" name the parser refuses,
// is an error.
func SignificantTokens(sql string) ([]Token, error) {
	read, err := significantTokens(sql)
	if err != nil {
		return nil, err
	}
	tokens := make([]Token, len(read))
	for i, t := range read {
		token := Token{Kind: TokenOther, Text: sql[t.start:t.end]}
		switch t.kind {
		case sqlWord:
			token.Kind, token.Value = TokenWord, truncateIdentifier(downcaseIdentifier(token.Text))
		case sqlQuotedIdentifier:
			token.Kind, token.Value = TokenQuotedIdentifier, truncateIdentifier(t.identifier)
		case sqlString, sqlDollarString:
			token.Kind = TokenLiteral
		case sqlUnicodeEscape:
			token.Kind = TokenUnicodeEscape
		case sqlNumber:
			token.Kind = TokenNumber
		case sqlParam:
			token.Kind = TokenParam
		}
		tokens[i] = token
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

// readTokens reads each statement of text, whose significant tokens are tokens, and then the
// names text calls. A set_config's statement (settingCalls) stands at no statement's place.
func (r *statementReader) readTokens(text string, tokens []sqlToken) error {
	skip := map[int]bool{}
	for from := 0; from < len(tokens); {
		to := statementEnd(text, tokens, from)
		if to > from {
			s := &stmt{r: r, sql: text, toks: tokens[from:to], base: from}
			s.headerSkips(skip)
			done := r.reading(r.statementAt(tokens[from].start))
			err := s.classify()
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

// readTemplate reads the SQL a format template gives, its placeholders written as quoted names
// (templatePlaceholder), keeping the statements it gives as a template's, as a valued template's
// where values is set, and as one whose execute has a using clause where using is set. SQL the
// lexer refuses is DynamicSQL.
func (r *statementReader) readTemplate(text string, values, using bool) error {
	from := len(r.statements)
	defer func() {
		held := statementRange{from: from, to: len(r.statements)}
		r.templates = append(r.templates, held)
		if strings.Contains(text, templatePlaceholder("%I")) {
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
	outer := r.template
	r.template = true
	err = r.readTokens(text, tokens)
	r.template = outer
	return err
}

// dynamic reads the SQL expression of an execute, whose tokens are tokens: format of a string
// literal as a template, or as the PlaceholderConstraint it is (placeholderConstraint), anything
// else, a string literal among it, as DynamicSQL, since its SQL is read only when it runs, with
// the settings of that moment. variable says whether a name is a variable an enclosing block or
// loop declares where the execute stands, and whether it declares it with an integer type
// (plBody.variable), and using that the execute has a using clause.
func (r *statementReader) dynamic(sql string, tokens []sqlToken, variable func(name string) (declared, integer bool), using bool) error {
	switch {
	case len(tokens) == 1 && (tokens[0].kind == sqlString || tokens[0].kind == sqlDollarString || tokens[0].kind == sqlUnicodeEscape):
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
			if a.to != a.from+1 || !isNamePart(tokens[a.from].kind) {
				return false
			}
			_, integer := variable(identifierAt(sql, tokens, a.from))
			return integer
		}
		if text, ok := formatTemplate(value, templatePlaceholder, integerArgument); ok {
			return r.readTemplate(text, valueArguments(sql, tokens, arguments, variable), using)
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

// valueArguments says whether each of arguments, a format call's after its template, is a
// variable or a literal: a single name an enclosing block or loop declares (variable), or a single
// string or number constant, with no type name, `::`, cast or collate. Any other argument can call
// a function, as a.f calls f(a), a typed constant its type's input function and a domain's check,
// and a bare word such as current_user is a function, so the execute runs it between the runner's
// measure and its statement.
func valueArguments(sql string, tokens []sqlToken, arguments []span, variable func(name string) (declared, integer bool)) bool {
	for _, a := range arguments {
		if a.to != a.from+1 {
			return false
		}
		token := tokens[a.from]
		switch token.kind {
		case sqlWord, sqlQuotedIdentifier:
			if declared, _ := variable(identifierAt(sql, tokens, a.from)); !declared {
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

// placeholderConstraint reads format, a template formatTemplate refuses, with each %s a name as a
// %I is, and gives the PlaceholderConstraint it reads where that is the template's one statement:
// a %s may stand for any SQL, so the reader takes nothing else from such a template.
func placeholderConstraint(format string) (PlaceholderConstraint, bool) {
	text, ok := formatTemplate(format, templatePlaceholder, nil)
	if !ok {
		return PlaceholderConstraint{}, false
	}
	r := statementReader{template: true}
	if err := r.readSQL(text); err != nil || len(r.statements) != 1 {
		return PlaceholderConstraint{}, false
	}
	st, ok := r.statements[0].(PlaceholderConstraint)
	return st, ok
}

// formatTemplate is format, the literal template of a format call, with each %I or %L replaced by
// name(placeholder), each %s whose argument integer says is an integer variable by the number 0
// (where integer is nil, each %s as a %I is), and each %% by a %. integer is asked with the index
// of the %s's argument after the template, each placeholder taking the next one. ok is false
// unless the template has the one shape the reader reads as PostgreSQL will: it holds no quote of
// either kind, no backslash, no comment and no dollar quote, and each placeholder is a plain %I,
// %L or such a %s that stands between a space, a (, a , or a . and a space, a ), a ,, a . or the
// template's end. A %s of any other value inserts raw SQL, a placeholder with a position, a flag or
// a width (%1$I, %-s, %*s) or a lone % can stand for anything, and a placeholder beside a quote or
// an identifier's character, or a negative integer after a -, can join or end a token of the
// template, so the reader reads no other template.
func formatTemplate(format string, name func(placeholder string) string, integer func(argument int) bool) (string, bool) {
	if strings.ContainsAny(format, `'"\`) {
		return "", false
	}
	space := func(c byte) bool { return c == ' ' || c == '\t' || c == '\n' || c == '\r' }
	var b strings.Builder
	argument := 0
	for i := 0; i < len(format); i++ {
		if format[i] != '%' {
			b.WriteByte(format[i])
			continue
		}
		if i+1 == len(format) {
			return "", false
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
			return "", false
		}
		switch {
		case c != 's' || integer == nil:
			b.WriteString(name(format[i : i+2]))
		case integer(argument):
			b.WriteByte('0')
		default:
			return "", false
		}
		argument++
		i++
	}
	text := b.String()
	for _, token := range readingOf(text, true).tokens {
		if token.kind == sqlComment || token.kind == sqlDollarString {
			return "", false
		}
	}
	return text, true
}

// backslashBeforeQuote says whether text, read with standard_conforming_strings on, holds a plain
// string (neither E'…' nor a dollar quote) with a backslash right before a quote. PostgreSQL reads
// a body or an execute string when it runs, with the standard_conforming_strings of that moment,
// which a statement of the migration can turn off, and then such a backslash ends the string at
// another place.
func backslashBeforeQuote(text string) bool {
	// A literal that holds a backslash before a quote is part of text, so text holds one too.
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

// templatePlaceholder is the quoted name the reader writes for a placeholder: a byte no migration's
// name holds, then the placeholder's letter.
func templatePlaceholder(placeholder string) string { return "\"\x01" + placeholder[1:] + "\"" }

// literalValue is the value of a string literal token: a dollar quote's body, or a plain or E'…'
// literal holding no backslash, each doubled quote one quote and a literal continued on the next
// line joined to it. ok is false for any other token, a U&'…', an E'…' holding a backslash and a
// B'…', X'…' or N'…' among them, whose escapes the reader does not decode.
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
			next := strings.IndexByte(text[i+1:], '\'')
			if next < 0 {
				break
			}
			i += next + 1
		}
		return b.String(), true
	}
	return "", false
}

// statementEnd is the index of the semicolon that ends the statement of tokens starting at from,
// or len(tokens): the first semicolon but one inside the begin atomic … end body of a create
// function or procedure, whose end the reader finds by counting each case … end inside it.
func statementEnd(sql string, tokens []sqlToken, from int) int {
	i := from + 1
	if wordAt(sql, tokens, i) == "or" && wordAt(sql, tokens, i+1) == "replace" {
		i += 2
	}
	defines := wordAt(sql, tokens, from) == "create" && (wordAt(sql, tokens, i) == "function" || wordAt(sql, tokens, i) == "procedure")
	atomic := 0
	for i := from; i < len(tokens); i++ {
		switch {
		case atomic > 0:
			switch wordAt(sql, tokens, i) {
			case "case":
				atomic++
			case "end":
				atomic--
			}
		case defines && wordAt(sql, tokens, i) == "begin" && wordAt(sql, tokens, i+1) == "atomic":
			atomic = 1
			i++
		case punctAt(sql, tokens, i, ";"):
			return i
		}
	}
	return len(tokens)
}

// wordAt is the unquoted word tokens[i] is, lower case, or "".
func wordAt(sql string, tokens []sqlToken, i int) string {
	if i < 0 || i >= len(tokens) || tokens[i].kind != sqlWord {
		return ""
	}
	return downcaseIdentifier(sql[tokens[i].start:tokens[i].end])
}

// punctAt says whether tokens[i] is the punctuation or operator mark.
func punctAt(sql string, tokens []sqlToken, i int, mark string) bool {
	return i >= 0 && i < len(tokens) && tokens[i].kind == sqlOther && sql[tokens[i].start:tokens[i].end] == mark
}

// closingIndex is the index of the ) or ] that closes the ( or [ at i, or len(tokens).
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

// nameRef is a qualified name the reader read: the name, the value of each part, and the tokens it
// spans.
type nameRef struct {
	name     RelationName
	parts    []string
	from, to int
	ok       bool
}

// placeholderAt is the placeholder tokens[i] stands for in a template, or "".
func (r *statementReader) placeholderAt(tokens []sqlToken, i int) string {
	if !r.template || i < 0 || i >= len(tokens) || tokens[i].kind != sqlQuotedIdentifier {
		return ""
	}
	switch tokens[i].identifier {
	case "\x01I":
		return "%I"
	case "\x01L":
		return "%L"
	case "\x01s":
		return "%s"
	}
	return ""
}

// nameAt reads the qualified name at tokens[i], each part as Postgres reads an identifier: a word
// downcased, a quoted name as written, each cut to 63 bytes. A name of three parts keeps the last
// two, a schema written public reads as empty, and a name a placeholder stands in is that
// placeholder alone.
func (r *statementReader) nameAt(sql string, tokens []sqlToken, i int) nameRef {
	n := nameRef{from: i, to: i}
	placeholder := ""
	for j := i; j < len(tokens) && isNamePart(tokens[j].kind); {
		token := tokens[j]
		part := token.identifier
		if token.kind == sqlWord {
			part = downcaseIdentifier(sql[token.start:token.end])
		}
		if p := r.placeholderAt(tokens, j); p != "" && placeholder == "" {
			placeholder = p
		}
		n.parts = append(n.parts, truncateIdentifier(part))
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
	n.name = nameOfParts(n.parts, placeholder)
	return n
}

// nameOfParts is the RelationName of a name's parts.
func nameOfParts(parts []string, placeholder string) RelationName {
	if placeholder != "" {
		return RelationName{Placeholder: placeholder}
	}
	if len(parts) == 0 {
		return RelationName{}
	}
	n := RelationName{Name: parts[len(parts)-1]}
	if len(parts) > 1 {
		n.Schema = parts[len(parts)-2]
	}
	if n.Schema == "public" {
		n.Schema = ""
	}
	return n
}

// reservedKeywords are the words PostgreSQL 18 reserves (pg_get_keywords() catcode R): none is a
// function's name unquoted, so none followed by "(" is a call.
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

// relationWords are the words after which a placeholder followed by "(" names a relation, not a
// function.
var relationWords = map[string]bool{"on": true, "only": true, "exists": true, "into": true, "table": true, "references": true, "update": true}

// collectCalls adds each name text, whose significant tokens are tokens, calls
// (ReadStatementsAndCalls), but the names at the indexes skip holds.
func (r *statementReader) collectCalls(sql string, tokens []sqlToken, skip map[int]bool) {
	for i := 0; i < len(tokens); {
		if !isNamePart(tokens[i].kind) || punctAt(sql, tokens, i-1, ".") {
			i++
			continue
		}
		n := r.nameAt(sql, tokens, i)
		if punctAt(sql, tokens, n.to, "(") && !skip[i] {
			switch {
			case n.name.Placeholder != "":
				if !relationWords[wordAt(sql, tokens, i-1)] {
					r.calls = append(r.calls, n.name)
				}
			case len(n.parts) == 1 && tokens[i].kind == sqlWord && reservedKeywords[n.parts[0]]:
			default:
				r.calls = append(r.calls, n.name)
			}
		}
		i = n.to
	}
}

// settingCalls adds, for each call of set_config in text, whose significant tokens are tokens, but
// the names at the indexes skip holds, whose first argument is a guarded setting's name or other
// than one plain single-quoted string constant, a NoTable that changes that setting, or any: it may
// run in any read, a default, a check or a PL/pgSQL expression, so the reader gives it a statement
// of its own. An E'…', a U&'…', a dollar quote or joined constants can spell a guarded name the
// reader would not match, so they count as any setting.
func (r *statementReader) settingCalls(sql string, tokens []sqlToken, skip map[int]bool) {
	for i := 0; i < len(tokens); {
		if !isNamePart(tokens[i].kind) || punctAt(sql, tokens, i-1, ".") {
			i++
			continue
		}
		n := r.nameAt(sql, tokens, i)
		if n.name.Name == "set_config" && punctAt(sql, tokens, n.to, "(") && !skip[i] {
			first, setting := n.to+1, eitherSetting
			if first+1 < len(tokens) && (punctAt(sql, tokens, first+1, ",") || punctAt(sql, tokens, first+1, ")")) {
				if value, ok := plainStringValue(sql[tokens[first].start:tokens[first].end]); ok && tokens[first].kind == sqlString {
					setting = strings.ToLower(value)
				}
			}
			if refusal := settingRefusal("a set_config", setting); refusal != "" {
				r.statements = append(r.statements, NoTable{Head: "set_config", refusal: refusal, unplaced: true})
			}
		}
		i = n.to
	}
}

// plainStringValue is the value of literal, a string constant's text, where it is one plain
// single-quoted constant: no E'…', U&'…' or dollar quote, and not two constants joined across a
// line, each doubled quote one quote.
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
