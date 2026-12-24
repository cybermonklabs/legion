package capabilitycensus

import (
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	pg_query "github.com/pganalyze/pg_query_go/v6"
	pgquery "github.com/wasilibs/go-pgquery"
	"google.golang.org/protobuf/reflect/protoreflect"

	"github.com/sjawhar/envoy/internal/lint/keyedwrite"
)

type sqlRead struct {
	calls, unproven, names, locking []string
	unread                          string
	statementRead
}

type statementRead struct {
	reads, readOnly bool
	control, locks  []string
}

func (read sqlRead) takes() bool {
	return len(read.control) > 0 || len(read.locks) > 0 || len(read.locking) > 0
}

func (read sqlRead) effects() []string {
	effects := slices.Concat(read.control, read.locks, read.locking)
	slices.Sort(effects)
	return effects
}

func (read sqlRead) unprovenCalls() []string {
	return slices.DeleteFunc(slices.Clone(read.unproven), lockingFunction)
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
	type candidate struct {
		name, schema string
		at           int32
		proven       bool
	}
	var candidates []candidate
	for index, token := range tokens {
		switch token.GetToken() {
		case pg_query.Token_SQL_COMMENT:
			return sqlRead{unread: "which holds a line comment whose end its collapsed text no longer holds"}
		case pg_query.Token_ASCII_40:
			name, unread := calledName(text, tokens[:index])
			if unread != "" {
				return sqlRead{unread: "which holds " + strconv.Quote(unread) + " before a parenthesis, a token the census reads neither as a function's name nor as no name"}
			}
			if schema, at, calls, proven := provenCall(text, tokens, index, functions); name != "" && calls {
				candidates = append(candidates, candidate{name: name, schema: schema, at: at, proven: proven})
			}
		}
		if name := tokenName(text, token); (token.GetToken() == pg_query.Token_IDENT || token.GetKeywordKind() == pg_query.KeywordKind_UNRESERVED_KEYWORD) &&
			!slices.Contains(read.names, name) {
			read.names = append(read.names, name)
		}
	}
	if slices.ContainsFunc(candidates, func(each candidate) bool { return !each.proven }) {
		if called, parsed := functionCalls(text); parsed {
			candidates = slices.DeleteFunc(candidates, func(each candidate) bool { return !called[each.at] })
		}
	}
	for _, each := range candidates {
		read.calls = append(read.calls, each.name)
		if lockingFunction(each.name) {
			read.locking = append(read.locking, strings.TrimPrefix(each.schema+"."+each.name, "."))
		}
		if !each.proven && !slices.Contains(read.unproven, each.name) {
			read.unproven = append(read.unproven, each.name)
		}
	}
	read.reads, read.readOnly = true, true
	start := 0
	for index := 0; index <= len(tokens); index++ {
		if index < len(tokens) && tokens[index].GetToken() != pg_query.Token_ASCII_59 {
			continue
		}
		each := statementReads(text, tokens[start:index])
		read.reads, read.readOnly = read.reads && each.reads, read.readOnly && each.readOnly
		read.control, read.locks = append(read.control, each.control...), append(read.locks, each.locks...)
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

func statementReads(text string, tokens []*pg_query.ScanToken) statementRead {
	tokens = slices.DeleteFunc(slices.Clone(tokens), func(token *pg_query.ScanToken) bool { return token.GetToken() == pg_query.Token_C_COMMENT })
	if len(tokens) == 0 {
		return statementRead{reads: true, readOnly: true}
	}
	kinds := make([]pg_query.Token, len(tokens))
	for index, token := range tokens {
		kinds[index] = token.GetToken()
	}
	words := func(from, count int) string {
		spelled := make([]string, count)
		for index, token := range tokens[from : from+count] {
			spelled[index] = strings.ToLower(text[token.GetStart():token.GetEnd()])
		}
		return strings.Join(spelled, " ")
	}
	var read statementRead
	pair := slices.IndexFunc(controlPairs, func(pair []pg_query.Token) bool { return startsWith(kinds, pair) })
	switch {
	case slices.Contains(controlKeywords, kinds[0]):
		read.control = []string{words(0, 1)}
	case pair >= 0:
		read.control = []string{words(0, len(controlPairs[pair]))}
	case slices.Contains(lockKeywords, kinds[0]):
		read.locks = []string{words(0, 1)}
	}
	alone := len(read.control) > 0 || len(read.locks) > 0
	writes, into := false, false
	for index := 0; index < len(kinds); index++ {
		if clause := slices.IndexFunc(lockClauses, func(clause []pg_query.Token) bool { return startsWith(kinds[index:], clause) }); clause >= 0 {
			read.locks = append(read.locks, words(index, len(lockClauses[clause])))
			index += len(lockClauses[clause]) - 1
			continue
		}
		writes = writes || slices.Contains(writeKeywords, kinds[index])
		into = into || kinds[index] == pg_query.Token_INTO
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
	case alone:
		read.reads = true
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
	{pg_query.Token_GROUP_P, pg_query.Token_BY}, {pg_query.Token_PARTITION, pg_query.Token_BY},
	{pg_query.Token_IDENT, pg_query.Token_JOIN}, {pg_query.Token_UIDENT, pg_query.Token_JOIN}, {pg_query.Token_LEFT, pg_query.Token_JOIN},
	{pg_query.Token_RIGHT, pg_query.Token_JOIN}, {pg_query.Token_FULL, pg_query.Token_JOIN}, {pg_query.Token_INNER_P, pg_query.Token_JOIN},
	{pg_query.Token_CROSS, pg_query.Token_JOIN}, {pg_query.Token_NATURAL, pg_query.Token_JOIN}, {pg_query.Token_OUTER_P, pg_query.Token_JOIN},
	{pg_query.Token_IDENT, pg_query.Token_SET}, {pg_query.Token_UIDENT, pg_query.Token_SET}, {pg_query.Token_UPDATE, pg_query.Token_SET}}

func provenCall(text string, tokens []*pg_query.ScanToken, open int, functions []string) (schema string, at int32, calls, proven bool) {
	last := previousToken(tokens, open)
	if last < 0 {
		return "", 0, false, false
	}
	name, before := tokens[last], previousToken(tokens, last)
	at = name.GetStart()
	if before >= 0 && tokens[before].GetToken() == pg_query.Token_ASCII_46 {
		owner := previousToken(tokens, before)
		if owner < 0 {
			return "", at, true, false
		}
		schema, at, before = tokenName(text, tokens[owner]), tokens[owner].GetStart(), previousToken(tokens, owner)
	}
	switch kind := name.GetKeywordKind(); {
	case schema == "" && name.GetToken() != pg_query.Token_IDENT && (kind == pg_query.KeywordKind_RESERVED_KEYWORD || kind == pg_query.KeywordKind_COL_NAME_KEYWORD):
		return "", at, false, false
	case before >= 0 && slices.Contains(namesNoCall, tokens[before].GetToken()):
		return "", at, false, false
	case schema == "" && before >= 0 && slices.Contains(grammarPairs, [2]pg_query.Token{tokens[before].GetToken(), name.GetToken()}):
		return "", at, false, false
	case schema == "" && commonTableColumns(tokens, last, open):
		return "", at, false, false
	case schema == "" && name.GetToken() == pg_query.Token_MATERIALIZED && before >= 0 && tokens[before].GetToken() == pg_query.Token_NOT:
		if as := previousToken(tokens, before); as >= 0 && tokens[as].GetToken() == pg_query.Token_AS {
			return "", at, false, false
		}
	}
	called := tokenName(text, name)
	_, builtin := readOnlyBuiltins[called]
	return schema, at, true, builtin && (schema == "" || schema == "pg_catalog") || slices.Contains(functions, called) && (schema == "" || schema == "public")
}

func functionCalls(text string) (called map[int32]bool, parsed bool) {
	defer func() {
		if recover() != nil {
			called, parsed = nil, false
		}
	}()
	tree, err := pgquery.Parse(text)
	if err != nil {
		return nil, false
	}
	called = map[int32]bool{}
	var visit func(message protoreflect.Message)
	visit = func(message protoreflect.Message) {
		if call, ok := message.Interface().(*pg_query.FuncCall); ok {
			called[call.GetLocation()] = true
		}
		message.Range(func(field protoreflect.FieldDescriptor, value protoreflect.Value) bool {
			switch {
			case field.IsList() && field.Message() != nil:
				for index := range value.List().Len() {
					visit(value.List().Get(index).Message())
				}
			case !field.IsMap() && field.Message() != nil:
				visit(value.Message())
			}
			return true
		})
	}
	visit(tree.ProtoReflect())
	return called, true
}

func commonTableColumns(tokens []*pg_query.ScanToken, name, open int) bool {
	is := tokenIs(tokens)
	after := nextToken(tokens, matchingParenthesis(tokens, open))
	if !is(after, pg_query.Token_AS) {
		return false
	}
	negated := false
	if after = nextToken(tokens, after); is(after, pg_query.Token_NOT) {
		if after = nextToken(tokens, after); !is(after, pg_query.Token_MATERIALIZED) {
			return false
		}
		negated = true
	}
	if is(after, pg_query.Token_MATERIALIZED) {
		after = nextToken(tokens, after)
	}
	if !is(after, pg_query.Token_ASCII_40) {
		return false
	}
	if body := nextToken(tokens, after); negated || is(body, pg_query.Token_SELECT, pg_query.Token_WITH, pg_query.Token_TABLE, pg_query.Token_ASCII_40) ||
		is(body, pg_query.Token_VALUES) && is(nextToken(tokens, body), pg_query.Token_ASCII_40) ||
		is(body, pg_query.Token_INSERT, pg_query.Token_MERGE) && is(nextToken(tokens, body), pg_query.Token_INTO) ||
		is(body, pg_query.Token_DELETE_P) && is(nextToken(tokens, body), pg_query.Token_FROM) {
		return true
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
