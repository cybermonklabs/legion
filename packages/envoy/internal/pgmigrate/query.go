package pgmigrate

import (
	"slices"
	"strings"
)

// stmt is one SQL statement the reader classifies: its significant tokens, the index base of the
// first in its text's tokens, and whether a PL/pgSQL body holds it, where a SELECT's INTO names
// variables, not a table.
type stmt struct {
	r    *statementReader
	sql  string
	toks []sqlToken
	base int
	pl   bool
}

// span is the tokens from up to to of a stmt.
type span struct{ from, to int }

func (s *stmt) word(i int) string             { return wordAt(s.sql, s.toks, i) }
func (s *stmt) punct(i int, mark string) bool { return punctAt(s.sql, s.toks, i, mark) }
func (s *stmt) closing(i int) int             { return closingIndex(s.sql, s.toks, i) }
func (s *stmt) name(i int) nameRef            { return s.r.nameAt(s.sql, s.toks, i) }
func (s *stmt) all() []span                   { return []span{{0, len(s.toks)}} }
func (r nameRef) span() span                  { return span{r.from, r.to} }

// is says whether the tokens from i are the unquoted words words.
func (s *stmt) is(i int, words ...string) bool {
	for k, word := range words {
		if s.word(i+k) != word {
			return false
		}
	}
	return true
}

// find is the index of the first token from from, outside parentheses and brackets, from which
// the unquoted words words begin, or -1.
func (s *stmt) find(from int, words ...string) int {
	depth := 0
	for i := from; i < len(s.toks); i++ {
		switch {
		case s.punct(i, "("), s.punct(i, "["):
			depth++
		case s.punct(i, ")"), s.punct(i, "]"):
			depth--
		case depth == 0 && s.is(i, words...):
			return i
		}
	}
	return -1
}

// items splits the tokens from up to to at each comma outside parentheses and brackets.
func (s *stmt) items(from, to int) []span {
	var items []span
	depth, start := 0, from
	for i := from; i < to; i++ {
		switch {
		case s.punct(i, "("), s.punct(i, "["):
			depth++
		case s.punct(i, ")"), s.punct(i, "]"):
			depth--
		case depth == 0 && s.punct(i, ","):
			items = append(items, span{start, i})
			start = i + 1
		}
	}
	if start < to {
		items = append(items, span{start, to})
	}
	return items
}

// words is the lower-case text of the first three tokens from from up to to, for an error.
func (s *stmt) words(from, to int) string {
	var words []string
	for i := from; i < to && i < from+3; i++ {
		words = append(words, strings.ToLower(s.sql[s.toks[i].start:s.toks[i].end]))
	}
	return strings.Join(words, " ")
}

// head is the statement's first words, lower case.
func (s *stmt) head() string { return s.words(0, min(2, len(s.toks))) }

// single is the one identifier at i, as Postgres reads it, or "".
func (s *stmt) single(i int) string { return identifierAt(s.sql, s.toks, i) }

// identifierAt is the one identifier tokens[i] is, as Postgres reads it, or "".
func identifierAt(sql string, tokens []sqlToken, i int) string {
	if i >= len(tokens) || !isNamePart(tokens[i].kind) {
		return ""
	}
	if tokens[i].kind == sqlQuotedIdentifier {
		return truncateIdentifier(tokens[i].identifier)
	}
	return truncateIdentifier(downcaseIdentifier(sql[tokens[i].start:tokens[i].end]))
}

// judged says whether a placeholder of st's statement decides what the guard or CI judges, so
// that one anywhere but the names st's kind keeps makes it DynamicSQL.
func judged(st Statement) bool {
	switch st.(type) {
	case DML, TableStatement, Truncate, NoTable, CreateType, DynamicSQL:
		return false
	}
	return true
}

// emit adds st, read from the tokens of scope. In a template, a statement of a judged kind with a
// placeholder in scope outside the names allowed is DynamicSQL.
func (s *stmt) emit(st Statement, scope []span, allowed ...span) {
	if s.r.template && judged(st) {
		for _, sp := range scope {
			for i := sp.from; i < sp.to; i++ {
				if s.r.placeholderAt(s.toks, i) != "" && !slices.ContainsFunc(allowed, func(a span) bool { return a.from <= i && i < a.to }) {
					st = DynamicSQL{}
				}
			}
		}
	}
	s.r.statements = append(s.r.statements, st)
}

// operandWords are the words that are no reserved keyword and after which an operand stands: the
// right side of like, ilike, similar to, escape, between, overlaps and at time zone.
var operandWords = wordSet("like ilike similar escape between overlaps zone")

// juxtaposed says whether the token at i stands right after an operand, with no operator or
// keyword between: after a ) or a ], a literal, a parameter, a quoted name, or a word that is no
// reserved keyword and no word of operandWords. Only a column's type, an index element's
// operator class or collation, or a clause's word (include, filter, over) stands there, and no
// operand: a typed literal's type or a call.
func (s *stmt) juxtaposed(i int) bool {
	if i < 1 {
		return false
	}
	switch prev := s.toks[i-1]; prev.kind {
	case sqlString, sqlDollarString, sqlUnicodeEscape, sqlNumber, sqlParam, sqlQuotedIdentifier:
		return true
	case sqlWord:
		word := s.word(i - 1)
		return !reservedKeywords[word] && !operandWords[word]
	}
	return s.punct(i-1, ")") || s.punct(i-1, "]")
}

func (s *stmt) unclassified() { s.emit(Unclassified{Head: s.head()}, s.all()) }
func (s *stmt) noTable()      { s.emit(NoTable{Head: s.head()}, s.all()) }

// headerSkips adds to skip the name of the function a create function or procedure defines, and of
// each function, procedure or routine a drop, alter, comment, grant, revoke or security label
// names, which no statement calls.
func (s *stmt) headerSkips(skip map[int]bool) {
	switch s.word(0) {
	case "create":
		i := 1
		if s.is(i, "or", "replace") {
			i += 2
		}
		if s.is(i, "function") || s.is(i, "procedure") {
			skip[s.base+i+1] = true
		}
	case "drop", "alter", "comment", "grant", "revoke", "security":
		for i := range s.toks {
			if !s.is(i, "function") && !s.is(i, "procedure") && !s.is(i, "routine") {
				continue
			}
			j := i + 1
			if s.is(j, "if", "exists") {
				j += 2
			}
			for j < len(s.toks) && isNamePart(s.toks[j].kind) {
				n := s.name(j)
				if !s.punct(n.to, "(") {
					break
				}
				skip[s.base+j] = true
				j = s.closing(n.to) + 1
				if !s.punct(j, ",") {
					break
				}
				j++
			}
		}
	}
}

func (s *stmt) classify() error {
	// format's %I writes an unreserved keyword unquoted, so a placeholder after the head word may
	// stand for the kind of object the statement is about.
	if s.r.template && slices.Contains([]string{"create", "alter", "drop", "reindex"}, s.word(0)) && s.r.placeholderAt(s.toks, 1) != "" {
		s.r.statements = append(s.r.statements, DynamicSQL{why: dynamicKeyword})
		return nil
	}
	switch s.word(0) {
	case "select", "insert", "update", "delete", "merge", "values", "with", "table", "call":
		s.dml()
	case "create":
		return s.create()
	case "alter":
		s.alter()
	case "drop":
		s.drop()
	case "do":
		return s.do()
	case "truncate":
		s.truncate()
	case "reindex":
		s.reindex()
	case "cluster":
		s.cluster()
	case "lock":
		s.lock()
	case "analyze", "analyse":
		s.analyze()
	case "comment":
		s.comment()
	case "grant", "revoke":
		s.grant()
	case "set", "reset":
		s.setting()
	default:
		if s.punct(0, "(") {
			s.dml()
			return nil
		}
		s.unclassified()
	}
	return nil
}

// setting reads a set or a reset: a set [session | local] of a guarded setting (set schema
// among them), a reset of one or a reset all is a NoTable with that refusal.
func (s *stmt) setting() {
	how, i := "a "+s.word(0), 1
	if s.word(0) == "set" && (s.is(i, "local") || s.is(i, "session") && !s.is(i+1, "authorization") && !s.is(i+1, "characteristics")) {
		how += " " + s.word(i)
		i++
	}
	setting := s.settingAt(i)
	switch {
	case s.word(0) == "set" && s.is(i, "schema"):
		setting = "search_path"
	case s.word(0) == "reset" && s.is(i, "all"):
		how, setting = "a reset all", eitherSetting
	}
	s.emit(NoTable{Head: s.head(), refusal: settingRefusal(how, setting)}, s.all())
}

// settingAt is the name of the setting at i, lower case as PostgreSQL reads a setting's name, or
// eitherSetting where a template's placeholder stands for it or the name is not one plain unquoted
// identifier, but for plpgsql.variable_conflict written as two: a quoted name or another qualified
// one can spell a guarded setting the reader would not match.
func (s *stmt) settingAt(i int) string {
	switch {
	case s.r.placeholderAt(s.toks, i) != "" || i >= len(s.toks) || s.toks[i].kind != sqlWord:
		return eitherSetting
	case s.is(i, "plpgsql") && s.punct(i+1, ".") && s.is(i+2, "variable_conflict") && !s.punct(i+3, "."):
		return variableConflict
	case s.punct(i+1, "."):
		return eitherSetting
	}
	return strings.ToLower(s.single(i))
}

// settingsChange is the refusal of an alter role's or an alter database's subcommand from i, how
// being its words: a set or a reset of a guarded setting, a reset all, or a placeholder where the
// subcommand's word or its setting's name goes; else "".
func (s *stmt) settingsChange(how string, i int) string {
	switch {
	case s.r.placeholderAt(s.toks, i) != "":
		return settingRefusal(how, eitherSetting)
	case s.is(i, "reset", "all"):
		return settingRefusal(how+" … reset all", eitherSetting)
	case s.is(i, "set"), s.is(i, "reset"):
		return settingRefusal(how+" … "+s.word(i), s.settingAt(i+1))
	}
	return ""
}

// alterRole reads an alter role, user or group: a role's statement, refused where it sets or
// resets a guarded setting, for every database or one.
func (s *stmt) alterRole() {
	role := s.name(2)
	if !role.ok {
		s.unclassified()
		return
	}
	i := role.to
	if s.is(i, "in", "database") {
		i += 3
	}
	s.emit(NoTable{Head: s.head(), role: true, refusal: s.settingsChange("an alter role", i)}, s.all())
}

// alterDatabase reads an alter database, refused where it sets or resets a guarded setting.
func (s *stmt) alterDatabase() {
	database := s.name(2)
	if !database.ok {
		s.unclassified()
		return
	}
	s.emit(NoTable{Head: s.head(), refusal: s.settingsChange("an alter database", database.to)}, s.all())
}

// dml reads a statement whose head is a query's or a row write's: a top-level select … into is a
// CreateTable of its into's table, every other a DML.
func (s *stmt) dml() {
	q := s.readQuery(0, len(s.toks))
	if q.into.ok {
		table := q.into.name
		s.emit(CreateTable{Table: table, Temporary: q.intoTemporary || table.Schema == "pg_temp"}, s.all(), q.into.span())
		return
	}
	st := DML{Writes: q.writes, Conflicts: q.conflicts}
	if q.conflictPlaceholder {
		st.refusal = conflictRefusal
	}
	s.emit(st, s.all())
}

// queryRead is what readQuery reads of a statement's query or row write: each relation it writes,
// each insert's on conflict, and a top-level select's into.
type queryRead struct {
	writes              []RelationName
	conflicts           []Conflict
	into                nameRef
	intoTemporary       bool
	conflictPlaceholder bool // a template's insert whose on conflict table, target or constraint a placeholder stands for
}

// readQuery reads the query or row write from a up to b (DML.Writes).
func (s *stmt) readQuery(a, b int) *queryRead {
	q := &queryRead{}
	s.query(q, a, b, true)
	return q
}

// startsQuery says whether a query begins at i: a select, a values, a table or a with, or one in
// parentheses.
func (s *stmt) startsQuery(i int) bool {
	switch {
	case s.is(i, "select"), s.is(i, "values"), s.is(i, "table"), s.is(i, "with"):
		return true
	case s.punct(i, "("):
		return s.startsQuery(i + 1)
	}
	return false
}

// query reads the query or row write from a up to b. top says it is the statement's own.
func (s *stmt) query(q *queryRead, a, b int, top bool) {
	i := a
	if s.is(i, "with") {
		i = s.withList(q, i+1, b)
	}
	head, target := i, RelationName{}
	write := func(at int) int {
		if s.is(at, "only") {
			at++
		}
		n := s.name(at)
		if !n.ok {
			return at
		}
		target = n.name
		q.writes = append(q.writes, target)
		if at = n.to; s.punct(at, "*") {
			at++
		}
		return at
	}
	switch {
	case s.is(head, "insert", "into"):
		i = s.insertQuery(q, write(head+2), b)
	case s.is(head, "delete", "from"), s.is(head, "merge", "into"):
		i = write(head + 2)
	case s.is(head, "update"):
		i = write(head + 1)
	}
	s.clauses(q, i, b, s.word(head), target, top)
}

// insertQuery reads, from i after an insert's table, its alias, its column list and its
// overriding clause, then the with list its query may open with (PostgreSQL's insert_rest), and
// gives where the query's own head stands.
func (s *stmt) insertQuery(q *queryRead, i, b int) int {
	if s.is(i, "as") {
		i += 2
	}
	if s.punct(i, "(") && !s.startsQuery(i) {
		i = s.closing(i) + 1
	}
	if s.is(i, "overriding") {
		i += 3
	}
	if s.is(i, "with") {
		i = s.withList(q, i+1, b)
	}
	return i
}

// withList reads a with list from i, after its with, and gives where it ends, or b where it is not
// one.
func (s *stmt) withList(q *queryRead, i, b int) int {
	if s.is(i, "recursive") {
		i++
	}
	for {
		n := s.name(i)
		if !n.ok || len(n.parts) != 1 {
			return b
		}
		if i = n.to; s.punct(i, "(") {
			i = s.closing(i) + 1
		}
		if !s.is(i, "as") {
			return b
		}
		i++
		if s.is(i, "not", "materialized") {
			i += 2
		} else if s.is(i, "materialized") {
			i++
		}
		if !s.punct(i, "(") {
			return b
		}
		end := s.closing(i)
		s.query(q, i+1, end, false)
		if i = end + 1; !s.punct(i, ",") {
			return i
		}
		i++
	}
}

// clauses reads the rest of a query from i up to b, whose head is head: each parenthesised query
// in it, a top-level select's into, and an insert's on conflict, of target.
func (s *stmt) clauses(q *queryRead, i, b int, head string, target RelationName, top bool) {
	for i < b {
		switch {
		case s.punct(i, "("):
			end := s.closing(i)
			s.parenthesised(q, i, end)
			i = end + 1
		case s.is(i, "into") && head == "select" && top && !s.pl && !q.into.ok:
			i = s.selectInto(q, i+1)
		case s.is(i, "on", "conflict") && head == "insert":
			if s.r.template && target.Placeholder != "" {
				q.conflictPlaceholder = true
			}
			from := i + 2
			for i = from; i < b && !s.is(i, "do"); i++ {
				if s.r.template && s.r.placeholderAt(s.toks, i) != "" {
					q.conflictPlaceholder = true
				}
			}
			conflict := Conflict{Table: target}
			if i > from {
				conflict.Target = s.sql[s.toks[from].start:s.toks[i-1].end]
			}
			q.conflicts = append(q.conflicts, conflict)
		default:
			i++
		}
	}
}

// parenthesised reads the parentheses from open to end: a query, or an expression whose
// parenthesised queries it reads.
func (s *stmt) parenthesised(q *queryRead, open, end int) {
	if s.startsQuery(open + 1) {
		s.query(q, open+1, end, false)
		return
	}
	s.expression(q, open+1, end)
}

// expression reads each parenthesised query of the expression from a up to b.
func (s *stmt) expression(q *queryRead, a, b int) {
	for i := a; i < b; i++ {
		if s.punct(i, "(") {
			end := s.closing(i)
			s.parenthesised(q, i, end)
			i = end
		}
	}
}

// selectInto reads a top-level select's into [temporary | temp | unlogged] [table] name from i.
func (s *stmt) selectInto(q *queryRead, i int) int {
	for s.is(i, "temporary") || s.is(i, "temp") || s.is(i, "unlogged") || s.is(i, "local") || s.is(i, "global") {
		q.intoTemporary = q.intoTemporary || s.is(i, "temporary") || s.is(i, "temp")
		i++
	}
	if s.is(i, "table") {
		i++
	}
	if q.into = s.name(i); !q.into.ok {
		return i
	}
	return q.into.to
}

// names reads the comma-separated names from i, after an optional if exists, each perhaps
// followed by an argument list or a column list.
func (s *stmt) names(i int) []nameRef {
	if s.is(i, "if", "exists") {
		i += 2
	}
	var names []nameRef
	for {
		n := s.name(i)
		if !n.ok {
			return names
		}
		names = append(names, n)
		i = n.to
		if s.punct(i, "(") {
			i = s.closing(i) + 1
		}
		if !s.punct(i, ",") {
			return names
		}
		i++
	}
}

// dropOthers are the drop object words of a NoTable that keeps no names (DropOther).
var dropOthers = []string{
	"rule", "cast", "operator", "collation", "conversion", "statistics", "text", "access", "event", "foreign",
	"server", "publication", "transform", "language", "procedural",
}

func (s *stmt) drop() {
	switch {
	case s.is(1, "index"):
		i := 2
		if s.is(i, "concurrently") {
			i++
		}
		st := IndexDropStatement{}
		var allowed []span
		for _, n := range s.names(i) {
			st.Indexes = append(st.Indexes, n.name)
			allowed = append(allowed, n.span())
		}
		s.emit(st, s.all(), allowed...)
		return
	case s.is(1, "trigger"):
		s.onTable(TableDropTrigger, 2)
		return
	case s.is(1, "policy"):
		s.onTable(TablePolicy, 2)
		return
	case s.is(1, "domain"):
		for _, n := range s.names(2) {
			s.emit(AlterDomain{Domain: n.name}, s.all())
		}
		return
	}
	for words, kind := range dropKinds {
		if fields := strings.Fields(words); s.is(1, fields...) {
			st := NoTable{Head: s.head(), DropKind: kind}
			for _, n := range s.names(1 + len(fields)) {
				st.Dropped = append(st.Dropped, n.name)
			}
			s.emit(st, s.all())
			return
		}
	}
	if slices.Contains(dropOthers, s.word(1)) {
		s.emit(NoTable{Head: s.head(), DropKind: DropOther}, s.all())
		return
	}
	s.unclassified()
}

// do reads a do block: its body, written as a string literal the reader decodes, in language
// plpgsql or sql, as a body's; any other, and a body a plain string of which holds a backslash
// right before a quote (backslashBeforeQuote), is DynamicSQL. Only a PL/pgSQL body in a dollar
// quote places its statements (bodyOffset), since the runner writes a measure in PL/pgSQL.
func (s *stmt) do() error {
	language, body := "plpgsql", -1
	for i := 1; i < len(s.toks); i++ {
		switch {
		case s.is(i, "language") && i+1 < len(s.toks):
			language = s.languageAt(i + 1)
			i++
		case body < 0 && (s.toks[i].kind == sqlString || s.toks[i].kind == sqlDollarString || s.toks[i].kind == sqlUnicodeEscape):
			body = i
		default:
			s.r.statements = append(s.r.statements, DynamicSQL{})
			return nil
		}
	}
	if body < 0 {
		s.r.statements = append(s.r.statements, DynamicSQL{})
		return nil
	}
	value, ok := literalValue(s.sql, s.toks[body])
	offset := -1
	if language == "plpgsql" {
		offset = s.r.bodyOffset(s.sql, s.toks[body])
	}
	return s.r.body(false, offset, func() error {
		switch {
		case language != "plpgsql" && language != "sql":
			s.r.statements = append(s.r.statements, DynamicSQL{why: dynamicLanguage})
		case !ok:
			s.r.statements = append(s.r.statements, DynamicSQL{why: dynamicEscape})
		case backslashBeforeQuote(value):
			s.r.statements = append(s.r.statements, DynamicSQL{why: dynamicBackslash})
		case language == "plpgsql":
			return s.r.readPlpgsql(value)
		default:
			return s.r.readSQL(value)
		}
		return nil
	})
}

// eachTable reads the comma-separated tables from i of a truncate or a lock, each perhaps after
// only or followed by *.
func (s *stmt) eachTable(i int, read func(nameRef)) {
	for {
		if s.is(i, "only") {
			i++
		}
		n := s.name(i)
		if !n.ok {
			return
		}
		read(n)
		i = n.to
		if s.punct(i, "*") {
			i++
		}
		if !s.punct(i, ",") {
			return
		}
		i++
	}
}

func (s *stmt) truncate() {
	i := 1
	if s.is(i, "table") {
		i++
	}
	s.eachTable(i, func(n nameRef) { s.emit(Truncate{Table: n.name}, s.all()) })
}

func (s *stmt) lock() {
	i := 1
	if s.is(i, "table") {
		i++
	}
	s.eachTable(i, func(n nameRef) { s.emit(TableStatement{Kind: TableLock, Table: n.name}, s.all()) })
}

func (s *stmt) reindex() {
	i := 1
	if s.punct(i, "(") {
		i = s.closing(i) + 1
	}
	kind := s.word(i)
	i++
	if s.is(i, "concurrently") {
		i++
	}
	n := s.name(i)
	switch {
	case n.ok && kind == "table":
		s.emit(ReindexTable{Table: n.name}, s.all(), n.span())
	case n.ok && kind == "index":
		s.emit(ReindexIndex{Index: n.name}, s.all(), n.span())
	default:
		s.unclassified()
	}
}

func (s *stmt) cluster() {
	i := 1
	if s.punct(i, "(") {
		i = s.closing(i) + 1
	} else if s.is(i, "verbose") {
		i++
	}
	table := s.name(i)
	if !table.ok {
		s.unclassified()
		return
	}
	var index RelationName
	switch {
	case s.is(table.to, "on"):
		index, table = table.name, s.name(table.to+1)
	case s.is(table.to, "using"):
		index = s.name(table.to + 1).name
	}
	s.emit(ClusterTable{Table: table.name, Index: index}, s.all(), table.span())
}

func (s *stmt) analyze() {
	i := 1
	if s.punct(i, "(") {
		i = s.closing(i) + 1
	} else if s.is(i, "verbose") {
		i++
	}
	if i >= len(s.toks) {
		s.emit(TableStatement{Kind: TableAnalyze}, s.all())
		return
	}
	for _, n := range s.names(i) {
		s.emit(TableStatement{Kind: TableAnalyze, Table: n.name}, s.all())
	}
}

func (s *stmt) comment() {
	st := TableStatement{Kind: TableComment}
	switch {
	case s.is(1, "on", "table"):
		st.Table = s.name(3).name
	case s.is(1, "on", "column"):
		if n := s.name(3); len(n.parts) > 1 {
			st.Table, st.Column = nameOfParts(n.parts[:len(n.parts)-1], n.name.Placeholder), n.parts[len(n.parts)-1]
		}
	}
	s.emit(st, s.all())
}

// grantObjects are the words after a grant's on that name objects other than tables.
var grantObjects = map[string]bool{
	"sequence": true, "database": true, "domain": true, "foreign": true, "function": true, "procedure": true,
	"routine": true, "language": true, "large": true, "parameter": true, "schema": true, "tablespace": true,
	"type": true, "all": true,
}

func (s *stmt) grant() {
	kind := TableGrant
	if s.is(0, "revoke") {
		kind = TableRevoke
	}
	on := s.find(1, "on")
	if on < 0 {
		s.emit(NoTable{Head: s.head(), role: true}, s.all())
		return
	}
	i := on + 1
	switch {
	case s.is(i, "table"):
		i++
	case grantObjects[s.word(i)]:
		s.emit(TableStatement{Kind: kind}, s.all())
		return
	}
	for _, n := range s.names(i) {
		s.emit(TableStatement{Kind: kind, Table: n.name}, s.all())
	}
}
