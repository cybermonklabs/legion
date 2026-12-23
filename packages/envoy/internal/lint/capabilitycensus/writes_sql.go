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

// How the walk of the writes judges a statement by its SQL: each reading of it, its receiver and
// its SQL followed up the calls that place them (readings), the functions Postgres's scanner reads
// it as calling (readSQL), a text built at run time that only Census.BuiltReads passes (unread),
// and a write Census.Resolution admits (admits).

// judgeStatements judges each statement the walk reached, on each path that places it.
func (w *writesWalk) judgeStatements() {
	for _, statement := range w.statements {
		for _, reading := range w.readings(statement) {
			w.judgeStatement(statement, reading)
		}
	}
}

// reading is one path's reading of a statement: the function and the place its SQL is named at,
// whether it is sent on the route's transaction, and its SQL, or each constant it may hold.
type reading struct {
	fn    *node
	at    place
	onTx  bool
	text  string
	known bool
	texts []string
}

// readings is each reading of statement: its receiver and its SQL, where they are parameters of
// its function, followed up each reached call of the function, a parameter of the caller further
// up; a parameter no reached call places is sent off the transaction, and SQL no call places is
// unread.
func (w *writesWalk) readings(statement writeStatement) []reading {
	// texts is the constants the SQL may hold, one to a line, so the state stays comparable: a
	// collapsed text holds no line end.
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

// judgeStatement judges one reading of statement.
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

// judgeText judges text, one SQL a reading of statement sends. Beneath a stop, a text Postgres's
// scanner and parser both read is an item of each relation it writes; a text the scanner does not
// read, a write whose relation the parse does not name or whose table its code builds at run time,
// and a text the parser does not read that holds a write's keyword, an item of a write the census
// cannot read.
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

// unprovenFault and unprovenAdvice end the report of a statement that calls what provenCall cannot
// prove.
const (
	unprovenFault  = "which the census cannot show changes nothing outside the statement's transaction, as a call such as pg_current_xact_id's or setseed's does"
	unprovenAdvice = "the capability route changes nothing, so call only a built-in readOnlyBuiltins names, with why it changes nothing, or a function " +
		"of readOnlyFunctions, which the census proves from the migrations"
)

// judgeRead judges text, one SQL a reading of statement sends, which read reads and what names,
// and reports whether it reported it.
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

// admitsTaking reports whether Census.Resolution admits statement, whose text takes a lock,
// notifies, moves a sequence or sets the session, on this reading: as an entry of no table where
// the text writes nothing, and where it writes, only as the entry of the one table it writes and
// the columns it writes there (loneWrite), whose statement takes the lock with its write.
func (w *writesWalk) admitsTaking(statement writeStatement, at reading, text string) bool {
	if !keyedwrite.Writes(text) {
		return w.admits(statement, at, "", nil)
	}
	relations := w.relations(text)
	return !runtimeTable(at.fn, text) && relations.table != "" && w.admits(statement, at, relations.table, relations.columns)
}

// sqlRead is what Postgres's scanner reads of a statement's text: the name of each function the
// text calls (calledName), at each parenthesis provenCall reads as a call, each of those it calls
// that provenCall cannot show changes nothing outside the statement's transaction (unproven), why
// the census cannot read those, "" where it can, each name the text holds, an identifier or a
// keyword no grammar reserves, once (names), and what it reads of the text's statements, each as
// statementReads reads it: whether each only reads, whether a read-only transaction runs each as a
// read or refuses it, and whether any begins or ends a transaction, or takes a lock or notifies.
type sqlRead struct {
	calls, unproven, names []string
	unread                 string
	statementRead
}

// statementRead is what statementReads reads of one statement.
type statementRead struct {
	reads, readOnly, control, locks bool
}

// takes reports whether read begins or ends a transaction, takes a lock, notifies, or calls a
// function of lockingFunctions.
func (read sqlRead) takes() bool {
	return read.control || read.locks || slices.ContainsFunc(read.calls, lockingFunction)
}

// readSQL reads text, a statement's collapsed text, with Postgres's scanner, once for each text,
// and adds the calls of each view it names (throughViews). The scanner reads it token by token,
// where the parser reads whole statements: the text is the fold's (sqltext.Result.Text), which
// stands each part built at run time by the string literals within it, so the parser cannot read
// many a statement whose every token the scanner reads. The census cannot read the functions of a
// text the scanner does not read, nor of one that holds a line comment: the collapsed text no
// longer holds the line end that ends it, so the comment runs on over what follows it.
func (w *writesWalk) readSQL(text string) sqlRead {
	read, ok := w.scanned[text]
	if !ok {
		read = scanSQL(text, w.table.ReadFunctions)
		w.scanned[text] = read
	}
	return w.throughViews(read)
}

// throughViews is read with each call of each view it names that provenCall cannot prove
// (Census.Views): a statement that reads a view runs the view's calls, which its text does not
// show. A name is read as the view's wherever the text holds it, in any schema and as a column's
// too.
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

// scanSQL is what Postgres's scanner reads of text (sqlRead), each call of a function of
// functions (Census.ReadFunctions) read as proven.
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

// The first keyword of a statement that only reads, of one that writes a table, of DDL, of one
// that begins or ends a transaction or a part of one (or one of controlPairs), and of one that
// takes a lock or notifies; and lockClauses, a select's locking clauses.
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

// statementReads reads one statement, its tokens, past the block comments it holds. reads is
// whether it only reads, a select, a with, a values or a table, past the parentheses it starts
// with, that holds no write's keyword and no into, with which a select creates the table it names;
// readOnly is whether a read-only transaction runs it as a read or refuses it whatever it names, as
// Postgres refuses DDL and a select into there, of a temporary table too. Postgres runs a write
// there where its table is temporary, which a name with no schema is once the session has made
// one, so a write is neither, and nor is any other statement, such as a set, a prepare or a
// listen. A statement that starts with a parameter, and holds no write's keyword, reads as a
// select does: Postgres runs no such statement, and in a built text it is one a part built at run
// time begins, which the statement's entry of Census.BuiltReads names, with why that part reads.
// control is whether it begins or ends a transaction or a part of one, and locks whether it takes
// a lock or notifies: a lock or a notify, or a select's locking clause anywhere in it.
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

// startsWith reports whether kinds starts with prefix.
func startsWith(kinds, prefix []pg_query.Token) bool {
	return len(kinds) >= len(prefix) && slices.Equal(kinds[:len(prefix)], prefix)
}

// calledName is the name of the function a parenthesis after tokens, tokens of text, calls, as
// Postgres reads a call: the identifier, quoted or not, or the keyword before it, with only block
// comments between, any schema's name coming before that one. It is "" where nothing stands there,
// or a token that names no function (callsNothing); unread is the text of any other token there,
// which the census reads neither as a name nor as no name, such as a Unicode-escaped identifier,
// whose escapes it does not decode.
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

// callsNothing are the tokens that name no function where a parenthesis follows them: a constant,
// an operator, a parenthesis and a comma.
var callsNothing = []pg_query.Token{
	pg_query.Token_ICONST, pg_query.Token_FCONST, pg_query.Token_SCONST, pg_query.Token_USCONST, pg_query.Token_BCONST, pg_query.Token_XCONST,
	pg_query.Token_Op, pg_query.Token_TYPECAST, pg_query.Token_DOT_DOT, pg_query.Token_COLON_EQUALS, pg_query.Token_EQUALS_GREATER, pg_query.Token_LESS_EQUALS,
	pg_query.Token_GREATER_EQUALS, pg_query.Token_NOT_EQUALS, pg_query.Token_ASCII_37, pg_query.Token_ASCII_42, pg_query.Token_ASCII_43, pg_query.Token_ASCII_45,
	pg_query.Token_ASCII_47, pg_query.Token_ASCII_60, pg_query.Token_ASCII_61, pg_query.Token_ASCII_62, pg_query.Token_ASCII_94,
	pg_query.Token_ASCII_40, pg_query.Token_ASCII_41, pg_query.Token_ASCII_44,
}

// namesNoCall are the tokens before a name, past its schema's, after which a parenthesis is no
// call's: an alias's, a type's or a table's column or modifier list (as, ::, a from item's closing
// parenthesis, with ordinality, into, table, copy, only), a common table expression's (with,
// recursive), and a clause after an aggregate (a closing parenthesis before filter or over).
var namesNoCall = []pg_query.Token{pg_query.Token_AS, pg_query.Token_TYPECAST, pg_query.Token_ASCII_41, pg_query.Token_ORDINALITY, pg_query.Token_INTO,
	pg_query.Token_TABLE, pg_query.Token_COPY, pg_query.Token_ONLY, pg_query.Token_WITH, pg_query.Token_RECURSIVE}

// grammarPairs are the keywords that, after the keyword before them, are a clause of Postgres's
// grammar before a parenthesis, no call: on conflict, and order, group and partition by.
var grammarPairs = [][2]pg_query.Token{{pg_query.Token_ON, pg_query.Token_CONFLICT}, {pg_query.Token_ORDER, pg_query.Token_BY},
	{pg_query.Token_GROUP_P, pg_query.Token_BY}, {pg_query.Token_PARTITION, pg_query.Token_BY}}

// provenCall reads the parenthesis tokens[open], of text. calls is whether it calls a function: it
// calls none where nothing comes before it, where the name before it is a keyword Postgres's
// grammar reads there itself (a reserved or a column-name keyword, unquoted and with no schema,
// which no function can be named, or the second of grammarPairs), follows a token of namesNoCall,
// or names a common table expression whose column list the parenthesis opens
// (commonTableColumns), or where the parenthesis opens a common table expression's query after as
// not materialized, where not before a call of a function named materialized cannot follow as.
// proven is whether the function it calls is a built-in of readOnlyBuiltins, by its name alone or
// in pg_catalog, or a function of functions (Census.ReadFunctions), by its name alone or in
// public. Any other function the migrations create is neither, though it can write nothing, since
// one can still take a lock or notify (priority_members_lock, the *_notify functions).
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

// commonTableColumns reports whether tokens[name], before the parenthesis tokens[open], names a
// common table expression of a with list, past its first, whose column list that parenthesis
// opens: the list closes before as, [not] materialized and the parenthesis of its query, and a
// comma comes before the name, after the query of the list's common table expression before it,
// and so on back to the with or the recursive that starts the list. A call can close before as
// and a parenthesis too, a function's in a from list with its column definitions, so the name's
// place in a with list is what tells them apart; a list whose query a search or a cycle clause
// follows is read as no such list. The first's name follows with or recursive (namesNoCall).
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

// matchingParenthesis is the index of the parenthesis of tokens that closes the one tokens[at]
// opens, or opens the one it closes; len(tokens) where none does, which no token follows, and -1
// where none does before it.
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

// nextToken is the index of the first token of tokens after after that is no block comment,
// len(tokens) where there is none.
func nextToken(tokens []*pg_query.ScanToken, after int) int {
	at := after + 1
	for at < len(tokens) && tokens[at].GetToken() == pg_query.Token_C_COMMENT {
		at++
	}
	return at
}

// previousToken is the index of the last token of tokens before before that is no block
// comment, -1 where there is none.
func previousToken(tokens []*pg_query.ScanToken, before int) int {
	at := before - 1
	for at >= 0 && tokens[at].GetToken() == pg_query.Token_C_COMMENT {
		at--
	}
	return at
}

// tokenIs tests tokens: whether the token at an index is one of kinds, false where tokens holds
// none there.
func tokenIs(tokens []*pg_query.ScanToken) func(at int, kinds ...pg_query.Token) bool {
	return func(at int, kinds ...pg_query.Token) bool {
		return at >= 0 && at < len(tokens) && slices.Contains(kinds, tokens[at].GetToken())
	}
}

// tokenName is the name token, an identifier or a keyword of text, names: a quoted identifier's
// within its quotes.
func tokenName(text string, token *pg_query.ScanToken) string {
	word := text[token.GetStart():token.GetEnd()]
	if unquoted, quoted := strings.CutPrefix(word, `"`); quoted {
		return strings.ReplaceAll(strings.TrimSuffix(unquoted, `"`), `""`, `"`)
	}
	return word
}

// lockingFunction reports whether name is a function of lockingFunctions.
func lockingFunction(name string) bool {
	return slices.Contains(lockingFunctions, name)
}

// sqlRelations is what Postgres's parser reads of the relations a statement's text writes and
// reads (relationsOf). parsed is whether the parser reads the text. writes is each relation an
// insert, an update, a delete, a merge, a truncate, a copy from and a select into (a create table
// as among them) writes, as relationName names it, and each writing SQL function the text calls
// ("<name>()"); unnamed is whether such a write names no relation. reads is each relation the text
// names (a RangeVar), a write's own among them, but where a common table expression stands for the
// name: one with no schema, within the with that defines it, past the expressions before it in a
// list that is not recursive. table and columns are the one table a lone insert or update that
// writes nothing else writes, the statement itself or the one expression of its select's with
// that writes, and the columns it writes, sorted, as the trace test of package api reads them; ""
// for any other text.
type sqlRelations struct {
	parsed, unnamed bool
	writes, reads   []string
	table           string
	columns         []string
}

// relations is what Postgres's parser reads of text, a statement's collapsed text, once for each
// text under the checker (relationsOf).
func (w *writesWalk) relations(text string) sqlRelations {
	read, ok := w.c.written.parsed[text]
	if !ok {
		read = relationsOf(text)
		w.c.written.parsed[text] = read
	}
	return read
}

// relationsOf reads text with Postgres's parser, from its typed tree (sqlRelations).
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
		// Postgres reads a write's relation as a table, whatever common table expression holds its name.
		if !slices.Contains(read.reads, name) {
			read.reads = append(read.reads, name)
		}
	}
	// hiding is the name of each common table expression the with lists around message define.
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

// relationName is relation's name as the census names a table (tableName).
func relationName(relation *pg_query.RangeVar) string {
	return tableName(relation.GetSchemaname(), relation.GetRelname())
}

// tableName is the table name in schema as the census names a table: with its schema before it,
// but the schema public. Census.Resolution's tables are read by the same rule (resolutionTable).
func tableName(schema, name string) string {
	if schema == "" || schema == "public" {
		return name
	}
	return schema + "." + name
}

// resolutionTable is the table of write, an entry of Census.Resolution, as the census names a
// table (tableName), where the entry names its schema before it.
func resolutionTable(write ResolutionWrite) string {
	if schema, name, qualified := strings.Cut(write.Table, "."); qualified {
		return tableName(schema, name)
	}
	return write.Table
}

// loneWrite is the table read's one write writes and the columns it writes, sorted, where tree is
// one insert, with the columns it lists and those its on conflict's update sets, or one update,
// with those it sets, or one select whose with holds such an insert or update as its one
// expression that writes; "" for any other tree.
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

// scannedWrite reports whether Postgres's scanner reads in text, whose parse the census cannot
// read, a keyword of a statement that writes a table (writeKeywords, truncate); an update of a
// locking clause or an on conflict among them, which it cannot tell apart without the parse.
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

// postgresMajors are the major versions of Postgres whose documentation each entry of
// readOnlyBuiltins was read against: each the Dispatch server's database can run
// (TestEachBuiltinIsReadForThePostgresDispatchRuns).
var postgresMajors = []string{"16", "17", "18"}

// readOnlyBuiltins are the built-in functions a statement the capability route sends may call,
// each with why it changes nothing outside the statement: it computes its result from its
// arguments, its rows or the transaction's start alone, so Postgres runs it in a read-only
// transaction, assigns that transaction no id, and leaves no state of the session or the cluster
// behind. Each was read against the documentation of each major of postgresMajors.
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

// viewCalls are the views the migrations create (Census.Views), each with each call of its query,
// and of each view it reads, that provenCall cannot prove, none where it makes none, as the latest
// migration to define it leaves it (TestViewCallsAreTheMigrations).
var viewCalls = map[string][]string{"graph_edges": {}, "merge_window_current_file_lists": {}}

// readOnlyFunctions are the functions the migrations create that the census proves change
// nothing outside the statement that calls them (Census.ReadFunctions), sorted: each definition
// of the name the migrations leave is written in SQL with no SET clause, its body's every
// statement only reads, takes no lock and calls only what provenCall proves, these functions
// included, and no function Postgres or an extension the migrations create defines has its name,
// which a call by the name alone could resolve to (TestViewCallsAreTheMigrations).
var readOnlyFunctions = []string{
	"artifact_version_search", "backlink_ask_of_part", "block_pointer_targets", "block_ref_listed", "check_states_issue_repo", "decisions_documents",
	"issue_embedding_spec", "issue_embedding_text", "meaning_vectors_owner", "meaning_vectors_partition_name", "merge_bot_claimed_issue",
	"merge_bot_linked_issue", "owner_lock_fleet_read", "pull_request_head_in_repo", "search_coverage_issue_inputs", "search_items_bm25_config",
	"session_clause_visible", "user_threads_login",
}

// runtimeTable reports whether text, a statement fn's code sends, writes a table that code builds
// at run time (program.Function.RuntimeWrites): the fold reads a part that has no text as nothing,
// so the word after such a table (an update's alias, a delete's where) would read as the table.
// A write is matched by its verb and the text after its table up to the first part built at run
// time.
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

// admits reports whether Census.Resolution admits statement on this reading: its site is an
// entry's, which the walk from the handler reaches and no judge's does, and what it writes is the
// entry's table, as resolutionTable names it and the parse names table, and columns, or nothing
// for an entry of no table.
func (w *writesWalk) admits(statement writeStatement, at reading, table string, columns []string) bool {
	if w.mode.holds() {
		return false
	}
	for index, entry := range w.table.Resolution {
		if entry.Site != statement.key || resolutionTable(entry) != table || !slices.Equal(entry.Columns, columns) {
			continue
		}
		if w.judged[statement.fn] || w.judged[at.fn] {
			// The judge's reach reports the statement; the entry is still the resolution's own
			// where the handler's walk reaches it too.
			w.resolved[index] = w.resolved[index] || w.fromHandler(at.fn, map[*node]bool{})
			return false
		}
		w.resolved[index] = true
		return true
	}
	return false
}

// fromHandler reports whether the walk from the handler reaches n other than through judgeStep, a
// judge or a body read, where the judges' walks begin. Those walks run first and the handler's
// enters no function they reached, so a function a judge reached is the handler's too where a call
// of it is in a function the handler's own walk reaches.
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

// uncommented is text less the block comments it starts with. Only those are cut: no string
// literal can be open at the start of a statement, so a comment there runs to its own end, the
// comments nested in it included, as Postgres reads it. A comment anywhere else stays, and so
// does a line comment, whose end the collapsed text no longer holds.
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

// commentEnd is the index just past the end of the block comment text starts with, -1 where it
// does not end.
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
