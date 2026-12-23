package capabilitycensus

import (
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	pg_query "github.com/pganalyze/pg_query_go/v6"
	pgquery "github.com/wasilibs/go-pgquery"
	"google.golang.org/protobuf/reflect/protoreflect"

	"github.com/sjawhar/envoy/internal/lint/internal/sqltext"
	"github.com/sjawhar/envoy/internal/lint/keyedwrite"
)

func (w *writesWalk) judgeStatements() {
	for _, statement := range w.statements {
		for _, reading := range w.readings(statement) {
			w.judgeStatement(statement, reading)
		}
	}
}

type reading struct {
	fn    *node
	at    place
	onTx  bool
	text  string
	known bool
	texts []string
}

func (w *writesWalk) readings(statement writeStatement) []reading {
	type state struct {
		fn, named *node
		recv, sql int
		text      string
		known     bool
		texts     string
		at        place
	}
	var out []reading
	end := func(s state) {
		var texts []string
		if s.texts != "" {
			texts = strings.Split(s.texts, "\n")
		}
		out = append(out, reading{fn: s.named, at: s.at, onTx: s.recv == onTx, text: s.text, known: s.known && s.sql < 0, texts: texts})
	}
	seen := map[state]bool{}
	queue := []state{{fn: statement.fn, named: statement.fn, recv: statement.recv, sql: statement.sql, text: statement.text, known: statement.known,
		texts: strings.Join(statement.texts, "\n"), at: statement.at}}
	for len(queue) > 0 {
		s := queue[0]
		queue = queue[1:]
		if seen[s] {
			continue
		}
		seen[s] = true
		if s.recv < 0 && s.sql < 0 {
			end(s)
			continue
		}
		sites := w.sites[s.fn]
		if len(sites) == 0 {
			if s.recv >= 0 {
				s.recv = onOther
			}
			end(s)
			continue
		}
		for _, site := range sites {
			next := s
			next.fn = site.caller
			if site.passed {
				if next.recv >= 0 {
					next.recv = onOther
				}
				end(next)
				continue
			}
			if s.recv >= 0 {
				switch arg, ok := w.arg(site, s.recv); {
				case !ok:
					next.recv = onOther
				case arg.tx:
					next.recv = onTx
				case arg.param >= 0:
					next.recv = arg.param
				default:
					next.recv = onOther
				}
			}
			if s.sql >= 0 {
				arg, ok := w.arg(site, s.sql)
				next.named, next.at = site.caller, site.at
				switch {
				case !ok:
					next.sql, next.text, next.known, next.texts = -1, "", false, ""
				case arg.param >= 0:
					next.sql = arg.param
				default:
					next.sql, next.text, next.known, next.texts = -1, arg.text, arg.known, strings.Join(arg.texts, "\n")
				}
			}
			queue = append(queue, next)
		}
	}
	return out
}

func (w *writesWalk) judgeStatement(statement writeStatement, at reading) {
	switch statement.kind {
	case sendsBatch:
		return
	case begins:
		if !statement.admitted && !w.admits(statement, at, "", nil) {
			w.report(at.fn, at.at, "it begins a transaction beside the capability route's own read-only one, whose commit can write", "read on the check's transaction")
		}
		return
	case commits:
		if !w.admits(statement, at, "", nil) {
			w.report(at.fn, at.at, "it commits a transaction, which on the check's transaction would end its read-only mode and anywhere else writes",
				"the capability route ends its transaction with a rollback alone")
		}
		return
	case rollsBack:
		if !at.onTx && !w.admits(statement, at, "", nil) {
			w.report(at.fn, at.at, "it rolls back a transaction other than the check's read-only one, which the capability route alone begins",
				"read on the check's transaction")
		}
		return
	case copies:
		if w.mode.holds() {
			w.items[at.fn.name+" writes copy"]++
			return
		}
		where := "off the check's read-only transaction"
		if at.onTx {
			where = "on the check's read-only transaction, which still lets it copy into a temporary table, and the census does not read the table it names"
		}
		w.report(at.fn, at.at, "it copies rows into a table "+where, "the capability route writes nothing, so move the copy out of the judge's path")
		return
	}
	switch {
	case at.known:
		w.judgeText(statement, at, uncommented(at.text))
	case len(at.texts) > 0:
		for _, text := range at.texts {
			w.judgeText(statement, at, uncommented(text))
		}
	case w.mode.holds():
		w.items[at.fn.name+writesUnread]++
	default:
		w.unread(statement, at)
	}
}

func (w *writesWalk) judgeText(statement writeStatement, at reading, text string) {
	if w.mode.holds() {
		read, relations := w.readSQL(text), w.relations(text)
		switch {
		case runtimeTable(at.fn, text), relations.unnamed, read.unread != "":
			w.items[at.fn.name+writesUnread]++
		case relations.parsed:
			for _, table := range relations.writes {
				w.items[at.fn.name+" writes "+table]++
			}
		case keyedwrite.Writes(text) || scannedWrite(text):
			w.items[at.fn.name+writesUnread]++
		}
		return
	}
	w.judgeRead(statement, at, strconv.Quote(text), text, w.readSQL(text))
}

const (
	unprovenFault  = "which the census cannot show changes nothing outside the statement's transaction, as a call such as pg_current_xact_id's or setseed's does"
	unprovenAdvice = "the capability route changes nothing, so call only a built-in readOnlyBuiltins names, with why it changes nothing, or a function " +
		"of readOnlyFunctions, which the census proves from the migrations"
)

func (w *writesWalk) judgeRead(statement writeStatement, at reading, what, text string, read sqlRead) bool {
	fault, advice := "", ""
	switch {
	case read.control:
		if !w.admits(statement, at, "", nil) {
			fault, advice = "it sends "+what+", which begins or ends a transaction", "a commit would end the check's read-only mode, and the capability route "+
				"begins and ends its own transaction alone"
		}
	case read.locks || slices.ContainsFunc(read.calls, lockingFunction):
		if !w.admitsTaking(statement, at, text) {
			fault, advice = "it sends "+what+", which takes a lock, notifies, moves a sequence or sets the session, as a read-only transaction still lets it",
				"a judge takes no lock and changes nothing another transaction sees"
		}
	case read.unread != "":
		if !w.admits(statement, at, "", nil) {
			fault, advice = "it sends "+what+", "+read.unread+", so the census cannot tell the functions it calls, which can take a lock or write on any transaction",
				"send SQL the scanner reads, with block comments alone"
		}
	case len(read.unproven) > 0:
		if !w.admits(statement, at, "", nil) {
			fault, advice = "it sends "+what+", which calls "+strings.Join(read.unproven, ", ")+", "+unprovenFault, unprovenAdvice
		}
	case at.onTx:
		if !read.readOnly && !w.admits(statement, at, "", nil) {
			fault, advice = "it sends "+what+", which is neither a read nor DDL, so the check's read-only transaction can run it", "a write reaches "+
				"a temporary table, which a name with no schema can be, and a set, a prepare or a listen changes what the check's later statements read or outlives "+
				"the check on its connection: send only reads there"
		}
	case keyedwrite.Writes(text):
		relations := w.relations(text)
		if runtimeTable(at.fn, text) || relations.table == "" || !w.admits(statement, at, relations.table, relations.columns) {
			fault, advice = "it sends "+what+", a write off the check's read-only transaction", "the capability route writes nothing, so read on the check's "+
				"transaction, or move the write out of the judge's path; only the caller resolution's writes Census.Resolution names pass, reached from the handler alone"
		}
	case read.reads:
	default:
		fault, advice = "it sends "+what+", which is neither a read nor a write the census reads", "the capability route reads alone"
	}
	if fault != "" {
		w.report(at.fn, at.at, fault, advice)
	}
	return fault != ""
}

func (w *writesWalk) admitsTaking(statement writeStatement, at reading, text string) bool {
	if !keyedwrite.Writes(text) {
		return w.admits(statement, at, "", nil)
	}
	relations := w.relations(text)
	return !runtimeTable(at.fn, text) && relations.table != "" && w.admits(statement, at, relations.table, relations.columns)
}

type sqlRead struct {
	calls, unproven, names []string
	unread                 string
	statementRead
}

type statementRead struct {
	reads, readOnly, control, locks bool
}

func (read sqlRead) takes() bool {
	return read.control || read.locks || slices.ContainsFunc(read.calls, lockingFunction)
}

func (w *writesWalk) readSQL(text string) sqlRead {
	read, ok := w.scanned[text]
	if !ok {
		read = scanSQL(text, w.table.ReadFunctions)
		w.scanned[text] = read
	}
	return w.throughViews(read)
}

func (w *writesWalk) throughViews(read sqlRead) sqlRead {
	var through []string
	for _, name := range read.names {
		for _, call := range w.table.Views[name] {
			through = append(through, call+" (through the view "+name+")")
		}
	}
	if len(through) > 0 {
		read.unproven = append(slices.Clone(read.unproven), through...)
	}
	return read
}

func scanSQL(text string, functions []string) (read sqlRead) {
	const unscanned = "which Postgres's scanner does not read"
	if !utf8.ValidString(text) {
		return sqlRead{unread: unscanned}
	}
	defer func() {
		if recover() != nil {
			read = sqlRead{unread: unscanned}
		}
	}()
	scanned, err := pgquery.Scan(text)
	if err != nil {
		return sqlRead{unread: unscanned}
	}
	tokens := scanned.GetTokens()
	for index, token := range tokens {
		switch token.GetToken() {
		case pg_query.Token_SQL_COMMENT:
			return sqlRead{unread: "which holds a line comment whose end its collapsed text no longer holds"}
		case pg_query.Token_ASCII_40:
			name, unread := calledName(text, tokens[:index])
			if unread != "" {
				return sqlRead{unread: "which holds " + strconv.Quote(unread) + " before a parenthesis, a token the census reads neither as a function's name nor as no name"}
			}
			if calls, proven := provenCall(text, tokens, index, functions); name != "" && calls {
				read.calls = append(read.calls, name)
				if !proven && !slices.Contains(read.unproven, name) {
					read.unproven = append(read.unproven, name)
				}
			}
		}
		if name := tokenName(text, token); (token.GetToken() == pg_query.Token_IDENT || token.GetKeywordKind() == pg_query.KeywordKind_UNRESERVED_KEYWORD) &&
			!slices.Contains(read.names, name) {
			read.names = append(read.names, name)
		}
	}
	read.reads, read.readOnly = true, true
	start := 0
	for index := 0; index <= len(tokens); index++ {
		if index < len(tokens) && tokens[index].GetToken() != pg_query.Token_ASCII_59 {
			continue
		}
		each := statementReads(tokens[start:index])
		read.reads, read.readOnly = read.reads && each.reads, read.readOnly && each.readOnly
		read.control, read.locks = read.control || each.control, read.locks || each.locks
		start = index + 1
	}
	return read
}

var (
	readKeywords  = []pg_query.Token{pg_query.Token_SELECT, pg_query.Token_WITH, pg_query.Token_VALUES, pg_query.Token_TABLE}
	writeKeywords = []pg_query.Token{pg_query.Token_INSERT, pg_query.Token_UPDATE, pg_query.Token_DELETE_P, pg_query.Token_MERGE, pg_query.Token_COPY}
	ddlKeywords   = []pg_query.Token{pg_query.Token_CREATE, pg_query.Token_ALTER, pg_query.Token_DROP, pg_query.Token_COMMENT, pg_query.Token_GRANT, pg_query.Token_REVOKE,
		pg_query.Token_TRUNCATE}
	controlKeywords = []pg_query.Token{pg_query.Token_BEGIN_P, pg_query.Token_START, pg_query.Token_COMMIT, pg_query.Token_END_P, pg_query.Token_ROLLBACK,
		pg_query.Token_ABORT_P, pg_query.Token_SAVEPOINT, pg_query.Token_RELEASE}
	controlPairs = [][]pg_query.Token{{pg_query.Token_PREPARE, pg_query.Token_TRANSACTION}, {pg_query.Token_SET, pg_query.Token_TRANSACTION}}
	lockKeywords = []pg_query.Token{pg_query.Token_LOCK_P, pg_query.Token_NOTIFY}
	lockClauses  = [][]pg_query.Token{{pg_query.Token_FOR, pg_query.Token_UPDATE}, {pg_query.Token_FOR, pg_query.Token_NO, pg_query.Token_KEY, pg_query.Token_UPDATE},
		{pg_query.Token_FOR, pg_query.Token_SHARE}, {pg_query.Token_FOR, pg_query.Token_KEY, pg_query.Token_SHARE}}
)

func statementReads(tokens []*pg_query.ScanToken) statementRead {
	var kinds []pg_query.Token
	for _, token := range tokens {
		if kind := token.GetToken(); kind != pg_query.Token_C_COMMENT {
			kinds = append(kinds, kind)
		}
	}
	if len(kinds) == 0 {
		return statementRead{reads: true, readOnly: true}
	}
	read := statementRead{
		control: slices.Contains(controlKeywords, kinds[0]) || slices.ContainsFunc(controlPairs, func(pair []pg_query.Token) bool { return startsWith(kinds, pair) }),
		locks:   slices.Contains(lockKeywords, kinds[0]),
	}
	writes, into := false, false
	for index, kind := range kinds {
		writes = writes || slices.Contains(writeKeywords, kind)
		into = into || kind == pg_query.Token_INTO
		read.locks = read.locks || slices.ContainsFunc(lockClauses, func(clause []pg_query.Token) bool { return startsWith(kinds[index:], clause) })
	}
	first := pg_query.Token_NUL
	if at := slices.IndexFunc(kinds, func(kind pg_query.Token) bool { return kind != pg_query.Token_ASCII_40 }); at >= 0 {
		first = kinds[at]
	}
	switch {
	case (slices.Contains(readKeywords, first) || first == pg_query.Token_PARAM) && !writes:
		read.reads, read.readOnly = !into, true
	case slices.Contains(ddlKeywords, first):
		read.readOnly = true
	}
	return read
}

func startsWith(kinds, prefix []pg_query.Token) bool {
	return len(kinds) >= len(prefix) && slices.Equal(kinds[:len(prefix)], prefix)
}

func calledName(text string, tokens []*pg_query.ScanToken) (name, unread string) {
	last := len(tokens) - 1
	for last >= 0 && tokens[last].GetToken() == pg_query.Token_C_COMMENT {
		last--
	}
	switch {
	case last < 0 || slices.Contains(callsNothing, tokens[last].GetToken()):
		return "", ""
	case tokens[last].GetToken() == pg_query.Token_IDENT || tokens[last].GetKeywordKind() != pg_query.KeywordKind_NO_KEYWORD:
		return tokenName(text, tokens[last]), ""
	}
	return "", text[tokens[last].GetStart():tokens[last].GetEnd()]
}

var callsNothing = []pg_query.Token{
	pg_query.Token_ICONST, pg_query.Token_FCONST, pg_query.Token_SCONST, pg_query.Token_USCONST, pg_query.Token_BCONST, pg_query.Token_XCONST,
	pg_query.Token_Op, pg_query.Token_TYPECAST, pg_query.Token_DOT_DOT, pg_query.Token_COLON_EQUALS, pg_query.Token_EQUALS_GREATER, pg_query.Token_LESS_EQUALS,
	pg_query.Token_GREATER_EQUALS, pg_query.Token_NOT_EQUALS, pg_query.Token_ASCII_37, pg_query.Token_ASCII_42, pg_query.Token_ASCII_43, pg_query.Token_ASCII_45,
	pg_query.Token_ASCII_47, pg_query.Token_ASCII_60, pg_query.Token_ASCII_61, pg_query.Token_ASCII_62, pg_query.Token_ASCII_94,
	pg_query.Token_ASCII_40, pg_query.Token_ASCII_41, pg_query.Token_ASCII_44,
}

var namesNoCall = []pg_query.Token{pg_query.Token_AS, pg_query.Token_TYPECAST, pg_query.Token_ASCII_41, pg_query.Token_ORDINALITY, pg_query.Token_INTO,
	pg_query.Token_TABLE, pg_query.Token_COPY, pg_query.Token_ONLY, pg_query.Token_WITH, pg_query.Token_RECURSIVE}

var grammarPairs = [][2]pg_query.Token{{pg_query.Token_ON, pg_query.Token_CONFLICT}, {pg_query.Token_ORDER, pg_query.Token_BY},
	{pg_query.Token_GROUP_P, pg_query.Token_BY}, {pg_query.Token_PARTITION, pg_query.Token_BY}}

func provenCall(text string, tokens []*pg_query.ScanToken, open int, functions []string) (calls, proven bool) {
	at := previousToken(tokens, open)
	if at < 0 {
		return false, false
	}
	name, schema, before := tokens[at], "", previousToken(tokens, at)
	if before >= 0 && tokens[before].GetToken() == pg_query.Token_ASCII_46 {
		owner := previousToken(tokens, before)
		if owner < 0 {
			return true, false
		}
		schema, before = tokenName(text, tokens[owner]), previousToken(tokens, owner)
	}
	switch kind := name.GetKeywordKind(); {
	case schema == "" && name.GetToken() != pg_query.Token_IDENT && (kind == pg_query.KeywordKind_RESERVED_KEYWORD || kind == pg_query.KeywordKind_COL_NAME_KEYWORD):
		return false, false
	case before >= 0 && slices.Contains(namesNoCall, tokens[before].GetToken()):
		return false, false
	case schema == "" && before >= 0 && slices.Contains(grammarPairs, [2]pg_query.Token{tokens[before].GetToken(), name.GetToken()}):
		return false, false
	case schema == "" && commonTableColumns(tokens, at, open):
		return false, false
	case schema == "" && name.GetToken() == pg_query.Token_MATERIALIZED && before >= 0 && tokens[before].GetToken() == pg_query.Token_NOT:
		if as := previousToken(tokens, before); as >= 0 && tokens[as].GetToken() == pg_query.Token_AS {
			return false, false
		}
	}
	called := tokenName(text, name)
	_, builtin := readOnlyBuiltins[called]
	return true, builtin && (schema == "" || schema == "pg_catalog") || slices.Contains(functions, called) && (schema == "" || schema == "public")
}

func commonTableColumns(tokens []*pg_query.ScanToken, name, open int) bool {
	is := tokenIs(tokens)
	after := nextToken(tokens, matchingParenthesis(tokens, open))
	if !is(after, pg_query.Token_AS) {
		return false
	}
	if after = nextToken(tokens, after); is(after, pg_query.Token_NOT) {
		if after = nextToken(tokens, after); !is(after, pg_query.Token_MATERIALIZED) {
			return false
		}
	}
	if is(after, pg_query.Token_MATERIALIZED) {
		after = nextToken(tokens, after)
	}
	if !is(after, pg_query.Token_ASCII_40) {
		return false
	}
	for at := previousToken(tokens, name); ; at = previousToken(tokens, at) {
		switch {
		case is(at, pg_query.Token_WITH, pg_query.Token_RECURSIVE):
			return true
		case !is(at, pg_query.Token_ASCII_44):
			return false
		}
		if at = previousToken(tokens, at); !is(at, pg_query.Token_ASCII_41) {
			return false
		}
		at = previousToken(tokens, matchingParenthesis(tokens, at))
		if is(at, pg_query.Token_MATERIALIZED) {
			if at = previousToken(tokens, at); is(at, pg_query.Token_NOT) {
				at = previousToken(tokens, at)
			}
		}
		if !is(at, pg_query.Token_AS) {
			return false
		}
		if at = previousToken(tokens, at); is(at, pg_query.Token_ASCII_41) {
			at = previousToken(tokens, matchingParenthesis(tokens, at))
		}
		if at < 0 || tokens[at].GetToken() != pg_query.Token_IDENT && tokens[at].GetKeywordKind() == pg_query.KeywordKind_NO_KEYWORD {
			return false
		}
	}
}

func matchingParenthesis(tokens []*pg_query.ScanToken, at int) int {
	step, depth := 1, 0
	if tokens[at].GetToken() == pg_query.Token_ASCII_41 {
		step = -1
	}
	for ; at >= 0 && at < len(tokens); at += step {
		switch tokens[at].GetToken() {
		case pg_query.Token_ASCII_40:
			depth += step
		case pg_query.Token_ASCII_41:
			depth -= step
		}
		if depth == 0 {
			return at
		}
	}
	return at
}

func nextToken(tokens []*pg_query.ScanToken, after int) int {
	at := after + 1
	for at < len(tokens) && tokens[at].GetToken() == pg_query.Token_C_COMMENT {
		at++
	}
	return at
}

func previousToken(tokens []*pg_query.ScanToken, before int) int {
	at := before - 1
	for at >= 0 && tokens[at].GetToken() == pg_query.Token_C_COMMENT {
		at--
	}
	return at
}

func tokenIs(tokens []*pg_query.ScanToken) func(at int, kinds ...pg_query.Token) bool {
	return func(at int, kinds ...pg_query.Token) bool {
		return at >= 0 && at < len(tokens) && slices.Contains(kinds, tokens[at].GetToken())
	}
}

func tokenName(text string, token *pg_query.ScanToken) string {
	word := text[token.GetStart():token.GetEnd()]
	if unquoted, quoted := strings.CutPrefix(word, `"`); quoted {
		return strings.ReplaceAll(strings.TrimSuffix(unquoted, `"`), `""`, `"`)
	}
	return word
}

func lockingFunction(name string) bool {
	return slices.Contains(lockingFunctions, name)
}

type sqlRelations struct {
	parsed, unnamed bool
	writes, reads   []string
	table           string
	columns         []string
}

func (w *writesWalk) relations(text string) sqlRelations {
	read, ok := w.c.written.parsed[text]
	if !ok {
		read = relationsOf(text)
		w.c.written.parsed[text] = read
	}
	return read
}

func relationsOf(text string) (read sqlRelations) {
	if !utf8.ValidString(text) {
		return sqlRelations{}
	}
	defer func() {
		if recover() != nil {
			read = sqlRelations{}
		}
	}()
	tree, err := pgquery.Parse(text)
	if err != nil {
		return sqlRelations{}
	}
	read.parsed = true
	write := func(relation *pg_query.RangeVar) {
		if relation.GetRelname() == "" {
			read.unnamed = true
			return
		}
		name := relationName(relation)
		if !slices.Contains(read.writes, name) {
			read.writes = append(read.writes, name)
		}
		if !slices.Contains(read.reads, name) {
			read.reads = append(read.reads, name)
		}
	}
	var visit func(message protoreflect.Message, hiding []string)
	visit = func(message protoreflect.Message, hiding []string) {
		switch x := message.Interface().(type) {
		case *pg_query.RangeVar:
			if name := relationName(x); (x.GetSchemaname() != "" || !slices.Contains(hiding, x.GetRelname())) && !slices.Contains(read.reads, name) {
				read.reads = append(read.reads, name)
			}
		case *pg_query.InsertStmt:
			write(x.GetRelation())
		case *pg_query.UpdateStmt:
			write(x.GetRelation())
		case *pg_query.DeleteStmt:
			write(x.GetRelation())
		case *pg_query.MergeStmt:
			write(x.GetRelation())
		case *pg_query.TruncateStmt:
			for _, relation := range x.GetRelations() {
				write(relation.GetRangeVar())
			}
		case *pg_query.CopyStmt:
			if x.GetIsFrom() {
				write(x.GetRelation())
			}
		case *pg_query.IntoClause:
			write(x.GetRel())
		case *pg_query.FuncCall:
			names := x.GetFuncname()
			if len(names) == 0 {
				break
			}
			if call := names[len(names)-1].GetString_().GetSval(); slices.Contains(keyedwrite.WritingSQLFunctions, call) && !slices.Contains(read.writes, call+"()") {
				read.writes = append(read.writes, call+"()")
			}
		}
		inner := hiding
		with := message.Descriptor().Fields().ByName("with_clause")
		if with != nil && message.Has(with) {
			clause := message.Get(with).Message().Interface().(*pg_query.WithClause)
			var names []string
			for _, each := range clause.GetCtes() {
				names = append(names, each.GetCommonTableExpr().GetCtename())
			}
			for index, each := range clause.GetCtes() {
				seen := names[:index]
				if clause.GetRecursive() {
					seen = names
				}
				visit(each.GetCommonTableExpr().ProtoReflect(), slices.Concat(hiding, seen))
			}
			inner = slices.Concat(hiding, names)
		}
		message.Range(func(field protoreflect.FieldDescriptor, value protoreflect.Value) bool {
			switch {
			case field == with:
			case field.IsList() && field.Message() != nil:
				for index := range value.List().Len() {
					visit(value.List().Get(index).Message(), inner)
				}
			case !field.IsMap() && field.Message() != nil:
				visit(value.Message(), inner)
			}
			return true
		})
	}
	visit(tree.ProtoReflect(), nil)
	read.table, read.columns = loneWrite(tree, read)
	return read
}

func relationName(relation *pg_query.RangeVar) string {
	return tableName(relation.GetSchemaname(), relation.GetRelname())
}

func tableName(schema, name string) string {
	if schema == "" || schema == "public" {
		return name
	}
	return schema + "." + name
}

func resolutionTable(write ResolutionWrite) string {
	if schema, name, qualified := strings.Cut(write.Table, "."); qualified {
		return tableName(schema, name)
	}
	return write.Table
}

func loneWrite(tree *pg_query.ParseResult, read sqlRelations) (string, []string) {
	if len(tree.GetStmts()) != 1 || read.unnamed || len(read.writes) != 1 {
		return "", nil
	}
	statement := tree.GetStmts()[0].GetStmt()
	if with := statement.GetSelectStmt().GetWithClause(); with != nil {
		var writes []*pg_query.Node
		for _, each := range with.GetCtes() {
			query := each.GetCommonTableExpr().GetCtequery()
			if query.GetInsertStmt() != nil || query.GetUpdateStmt() != nil || query.GetDeleteStmt() != nil || query.GetMergeStmt() != nil {
				writes = append(writes, query)
			}
		}
		if len(writes) != 1 {
			return "", nil
		}
		statement = writes[0]
	}
	var targets []*pg_query.Node
	switch {
	case statement.GetInsertStmt() != nil:
		insert := statement.GetInsertStmt()
		targets = append(slices.Clone(insert.GetCols()), insert.GetOnConflictClause().GetTargetList()...)
	case statement.GetUpdateStmt() != nil:
		targets = statement.GetUpdateStmt().GetTargetList()
	default:
		return "", nil
	}
	columns := make([]string, 0, len(targets))
	for _, target := range targets {
		columns = append(columns, target.GetResTarget().GetName())
	}
	slices.Sort(columns)
	return read.writes[0], slices.Compact(columns)
}

func scannedWrite(text string) (writes bool) {
	defer func() {
		if recover() != nil {
			writes = false
		}
	}()
	scanned, err := pgquery.Scan(text)
	if err != nil {
		return false
	}
	return slices.ContainsFunc(scanned.GetTokens(), func(token *pg_query.ScanToken) bool {
		return slices.Contains(writeKeywords, token.GetToken()) || token.GetToken() == pg_query.Token_TRUNCATE
	})
}

var postgresMajors = []string{"16", "17", "18"}

var readOnlyBuiltins = map[string]string{
	"array_agg":                 "an aggregate: its rows' values gathered into one array",
	"array_remove":              "its array argument less each element equal to its second argument",
	"bool_or":                   "an aggregate: whether any of its rows' values is true",
	"btrim":                     "its text argument less the longest run of the given characters, or of spaces, at its start and its end",
	"cardinality":               "the count of an array's elements, computed from the array alone",
	"count":                     "an aggregate: the count of its rows, or of its argument's non-null values",
	"json_agg":                  "an aggregate: its rows' values gathered into one json array",
	"json_build_object":         "a json object of its arguments' keys and values",
	"jsonb_agg":                 "an aggregate: its rows' values gathered into one jsonb array",
	"jsonb_array_elements":      "the rows of a jsonb array's elements",
	"jsonb_array_elements_text": "the rows of a jsonb array's elements, as text",
	"jsonb_build_array":         "a jsonb array of its arguments",
	"jsonb_build_object":        "a jsonb object of its arguments' keys and values",
	"jsonb_path_exists":         "whether a jsonb path matches its jsonb argument",
	"jsonb_path_query_array":    "the items a jsonb path matches in its jsonb argument, as an array",
	"lag":                       "a window function: a value of an earlier row of its window",
	"length": "the length of its argument, computed from it alone: a text's characters, a byte or a bit string's bytes or bits, a geometric " +
		"value's length, a tsvector's lexemes",
	"lower":         "its text argument in lower case",
	"make_interval": "an interval of its arguments' parts",
	"max":           "an aggregate: the greatest of its rows' values",
	"min":           "an aggregate: the least of its rows' values",
	"now":           "the start time of the statement's transaction, which it reads",
	"pg_input_is_valid": "whether its text argument is valid input for the type its second argument names, read by that type's input function in " +
		"its soft-error mode: a built-in type's or an extension's (migrationExtensions), each of which computes from the text, or a domain's, " +
		"whose check the migrations hold to what provenCall proves (TestViewCallsAreTheMigrations)",
	"row_number":  "a window function: its row's number in its window",
	"split_part":  "the field of its text argument between the occurrences of a delimiter the count names",
	"starts_with": "whether its first text argument starts with its second",
	"strpos":      "the position of a substring in its text argument, or zero",
	"substr":      "the part of its text or byte string argument from a start, for a count",
	"to_char":     "its time stamp, interval or number argument as text by its format argument, read with the session's locale settings",
	"to_jsonb":    "its argument as jsonb",
	"unnest":      "the rows of its array arguments' elements",
}

var viewCalls = map[string][]string{"graph_edges": {}, "merge_window_current_file_lists": {}}

var readOnlyFunctions = []string{
	"artifact_version_search", "backlink_ask_of_part", "block_pointer_targets", "block_ref_listed", "check_states_issue_repo", "decisions_documents",
	"issue_embedding_spec", "issue_embedding_text", "meaning_vectors_owner", "meaning_vectors_partition_name", "merge_bot_claimed_issue",
	"merge_bot_linked_issue", "owner_lock_fleet_read", "pull_request_head_in_repo", "search_coverage_issue_inputs", "search_items_bm25_config",
	"session_clause_visible", "user_threads_login",
}

func runtimeTable(fn *node, text string) bool {
	if fn == nil || fn.fn == nil {
		return false
	}
	for _, write := range fn.fn.Function.RuntimeWrites {
		rest, _, _ := strings.Cut(write.Rest, "{")
		if strings.Contains(text, sqltext.Collapse(write.Verb+" "+rest)) {
			return true
		}
	}
	return false
}

func (w *writesWalk) admits(statement writeStatement, at reading, table string, columns []string) bool {
	if w.mode.holds() {
		return false
	}
	for index, entry := range w.table.Resolution {
		if entry.Site != statement.key || resolutionTable(entry) != table || !slices.Equal(entry.Columns, columns) {
			continue
		}
		if w.judged[statement.fn] || w.judged[at.fn] {
			w.resolved[index] = w.resolved[index] || w.fromHandler(at.fn, map[*node]bool{})
			return false
		}
		w.resolved[index] = true
		return true
	}
	return false
}

func (w *writesWalk) fromHandler(n *node, seen map[*node]bool) bool {
	if !w.judged[n] {
		return w.reached[n]
	}
	if seen[n] || n == w.c.apiNode(judgeStepName) || slices.Contains(w.judges, n) || slices.Contains(w.reads, n) {
		return false
	}
	seen[n] = true
	return slices.ContainsFunc(w.sites[n], func(site writeSite) bool { return w.fromHandler(site.caller, seen) })
}

func (entry ResolutionWrite) writes() string {
	if entry.Table == "" {
		return "nothing"
	}
	return entry.Table + " (" + strings.Join(entry.Columns, ", ") + ")"
}

func uncommented(text string) string {
	text = strings.TrimSpace(text)
	for strings.HasPrefix(text, "/*") {
		end := commentEnd(text)
		if end < 0 {
			break
		}
		text = strings.TrimSpace(text[end:])
	}
	return text
}

func commentEnd(text string) int {
	depth := 0
	for index := 0; index+1 < len(text); index++ {
		switch text[index : index+2] {
		case "/*":
			depth++
			index++
		case "*/":
			depth--
			index++
			if depth == 0 {
				return index + 1
			}
		}
	}
	return -1
}
