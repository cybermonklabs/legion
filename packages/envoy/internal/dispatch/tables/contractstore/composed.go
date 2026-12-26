package contractstore

import (
	"fmt"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/tables/contractsource"
	"github.com/sjawhar/envoy/internal/dispatch/tables/sqltree"
)

// sqlList is the list of tables that one select, insert, update or delete names.
type sqlList struct {
	tables map[string]bool
	shown  bool
}

// sqlColumn is a name that an expression uses. An unqualified one belongs to the query of the list
// or to a query around it.
type sqlColumn struct {
	path, name string
	list       *sqlList
}

type sqlMode uint8

const (
	inExpression sqlMode = iota
	afterWord
	afterPath
	afterDot
	expectTable
	afterTable
	afterTableDot
	expectAlias
	afterAs
	afterAlias
	expectInto
	afterInto
	expectType
	afterType
	expectLabel
	expectDefinition
	afterDefinition
	expectBody
	afterBody
	inLock
	afterExplain
	expectRelation
	labeling
	skipping
	afterStatement
	extended
)

type sqlBegin uint8

const (
	begun sqlBegin = iota
	atStatement
	atGroup
)

// sqlState is what the text before a token decides about that token. Its outer state goes on once
// the parenthesis that is open closes.
type sqlState struct {
	mode                                     sqlMode
	begin                                    sqlBegin
	list, base, around                       *sqlList
	outer                                    *sqlState
	depth                                    int
	word, path, last, literal, target        string
	query, cast, call, tables, from, operand bool
	meets                                    bool
	// tables is a parenthesis that stands where a table does, and joined one that holds a list of
	// joined tables and not one query.
	joined bool
	// spliced is a place inside a statement that is read elsewhere, whose rest is still to come.
	spliced bool
}

type sqlStates map[sqlState]bool

type sqlRuleState struct {
	rule  int
	state sqlState
}

// composedReader collects the names of every text that a composition can hold, each in the place
// where the grammar of a statement puts it. It joins all branches, so it can only name too much.
type composedReader struct {
	sql     *composedSQL
	reached map[sqlRuleState]sqlStates
	visited map[sqlRuleState]bool
	grown   bool
	lists   map[*sqlItem]*sqlList
	within  map[*sqlList]map[*sqlList]bool
	outers  map[sqlState]*sqlState
	broken  bool
	tables  map[string]bool
	aliases map[string]map[string]bool
	columns map[sqlColumn]bool
	rows    map[string]bool
	stars   map[*sqlList]bool
	whole   map[string]bool
	natural bool
	dollar  bool
	spliced bool
	started bool
	steps   int
	err     error
}

// ComposedUses reports whether any text of the composition can use the table, or the column of it.
// It errs where this reader cannot place the text in the grammar of a statement.
func ComposedUses(rules contractsource.Composition, change Change) (bool, error) {
	return composedTexts{}.uses(rules, change)
}

func readComposed(rules contractsource.Composition) (*composedReader, error) {
	sql, err := lexComposed(rules)
	if err != nil {
		return nil, err
	}
	r := &composedReader{
		sql: sql, reached: map[sqlRuleState]sqlStates{}, lists: map[*sqlItem]*sqlList{}, within: map[*sqlList]map[*sqlList]bool{}, outers: map[sqlState]*sqlState{}, tables: map[string]bool{}, aliases: map[string]map[string]bool{},
		columns: map[sqlColumn]bool{}, rows: map[string]bool{}, stars: map[*sqlList]bool{}, whole: map[string]bool{},
	}
	for r.grown = true; r.grown && r.err == nil; {
		r.grown, r.visited = false, map[sqlRuleState]bool{}
		if ends := r.step(&sqlItem{kind: sqlEnd}, r.rule(1, sqlState{begin: atStatement})); len(ends) == 0 && !r.grown {
			r.unplaced("no form of composed SQL is a statement that PostgreSQL reads")
		}
	}
	return r, r.err
}

func (r *composedReader) unplaced(format string, arguments ...any) {
	if r.err == nil {
		r.err = unplacedError{message: fmt.Sprintf(format, arguments...), partial: !r.started}
	}
}

func (r *composedReader) refuse(format string, arguments ...any) {
	if r.err == nil {
		r.err = fmt.Errorf(format, arguments...)
	}
}

// list is the list of the query that the token starts inside another query's list.
func (r *composedReader) list(item *sqlItem, around *sqlList) *sqlList {
	list := r.lists[item]
	if list == nil {
		list = &sqlList{tables: map[string]bool{}}
		r.lists[item], r.within[list] = list, map[*sqlList]bool{}
	}
	if around != nil && around != list {
		r.within[list][around] = true
	}
	return list
}

// surrounded stands for whatever parenthesis is open around a balanced rule.
var surrounded = &sqlState{}

// rule reads a rule after a state. The text of a balanced rule reads the same in each parenthesis,
// so it is read once for all of them, and a rule that nests in itself has a finite reading.
func (r *composedReader) rule(rule int, state sqlState) sqlStates {
	if state.outer == nil || state.outer == surrounded || !r.sql.balanced[rule-1] {
		return r.read(rule, state)
	}
	outer, depth := state.outer, state.depth
	state.outer, state.depth = surrounded, 0
	ends := make(sqlStates, 1)
	for end := range r.read(rule, state) {
		end.outer, end.depth = outer, depth
		ends[end] = true
	}
	return ends
}

func (r *composedReader) read(rule int, state sqlState) sqlStates {
	key := sqlRuleState{rule, state}
	if r.reached[key] == nil {
		r.reached[key] = sqlStates{}
	}
	if !r.visited[key] {
		r.visited[key] = true
		for _, choice := range r.sql.choices[rule-1] {
			for end := range r.walk(choice, state) {
				if !r.reached[key][end] {
					r.reached[key][end], r.grown = true, true
				}
			}
		}
	}
	return r.reached[key]
}

func (r *composedReader) walk(items []*sqlItem, state sqlState) sqlStates {
	states := sqlStates{state: true}
	for _, item := range items {
		states = r.step(item, states)
	}
	return states
}

// step reads one token after each state. A state that PostgreSQL would answer with a syntax error
// has no successor, because no statement with that text runs.
func (r *composedReader) step(item *sqlItem, states sqlStates) sqlStates {
	next := sqlStates{}
	for state := range states {
		if r.steps++; r.steps > composedStepLimit {
			r.unplaced("composed SQL has too many forms for this check to read")
		}
		if r.err != nil {
			return next
		}
		switch item.kind {
		case sqlRule:
			for end := range r.rule(item.rule, state) {
				next[end] = true
			}
		case sqlStatement:
			for _, after := range r.elsewhere(state) {
				next[after] = true
			}
		case sqlWord, sqlName:
			for _, text := range item.texts {
				if text == "" {
					next[state] = true
				} else {
					after := r.word(item, text, state)
					after.meets = item.meets
					if !r.broken {
						next[after] = true
					}
					r.broken = false
				}
			}
		default:
			if item.kind == sqlNumber && item.meets && state.meets {
				r.joined(state)
				next[state] = true
				continue
			}
			state.meets = false
			if after, runs := r.other(item, state); runs {
				next[after] = true
			}
		}
	}
	return next
}

// unshown is the list of a query that is read elsewhere.
var unshown = &sqlList{}

// elsewhere reads a statement that this check reads at another place. Text can be put inside it where
// it starts, or in the list of queries that it defines, and there can name what the statement does.
func (r *composedReader) elsewhere(state sqlState) []sqlState {
	done := sqlState{mode: afterStatement, outer: state.outer, depth: state.depth, tables: state.tables}
	switch {
	case state.spliced && (state.mode == expectDefinition || state.mode == afterBody || state.begin == atStatement && state.mode == inExpression):
		return []sqlState{done}
	case state.begin == atGroup && state.outer != nil && (state.mode == inExpression || state.mode == expectTable):
		return []sqlState{done}
	case state.begin == atStatement && state.mode == inExpression && state.outer == nil:
		r.spliced = true
		start := state
		start.around, start.spliced = unshown, true
		return []sqlState{done, start, {mode: expectDefinition, query: true, around: unshown, spliced: true}}
	}
	return nil
}

// extend reads text after a statement that is read elsewhere. It can only stand between two parts of
// that statement, which another state reads, so the text must not end here.
func (r *composedReader) extend(state sqlState) sqlState {
	if state.outer != nil && state.mode == afterStatement {
		r.refuse(textGoesOn)
	}
	state.mode = extended
	return state
}

const textGoesOn = "composed SQL goes on after a statement that this check reads elsewhere"

// joined reads a parameter right after a name, as in id$1, which PostgreSQL reads as one name. The
// name is kept without its end, so any table or column whose name holds a $ can be it.
func (r *composedReader) joined(state sqlState) {
	if sqlKeywords[state.last] {
		r.refuse("composed SQL joins %q to a parameter", state.last)
	}
	r.dollar = true
}

// unplaced stands for a qualifier with more parts than PostgreSQL reads. No alias has its name, so
// it can be any table.
const unplaced = " "

// composedStepLimit bounds the reading of one composition, which refuses past it.
const composedStepLimit = 4000000

// joinedTables stands for each table that the statement names, as what an alias of a list of
// joined tables is bound to.
const joinedTables = "*"

var sqlQueryWords = map[string]bool{"select": true, "with": true, "insert": true, "update": true, "delete": true, "values": true}

// sqlStatements are the words, besides those of a query, with which PostgreSQL lets a statement start.
// A plain one names no table. A definition uses each table that it names, as a whole.
var sqlStatements, sqlPlainStatements, sqlDefinitions = map[string]bool{}, map[string]bool{}, map[string]bool{}

// sqlKeywords are the words that PostgreSQL lets no unquoted column, table or alias have, with the
// five others that decide the place of what follows them.
var sqlKeywords = map[string]bool{}

// sqlNeverTable are the words with which PostgreSQL lets nothing in a list of tables start.
var sqlNeverTable = map[string]bool{}

func init() {
	for _, word := range strings.Fields(`call copy declare do execute explain import load merge prepare reassign security table`) {
		sqlStatements[word] = true
	}
	for _, word := range strings.Fields(`abort begin checkpoint close commit deallocate discard end fetch listen move notify release reset rollback savepoint set show start unlisten`) {
		sqlStatements[word], sqlPlainStatements[word] = true, true
	}
	for _, word := range strings.Fields(`alter analyse analyze cluster comment create drop grant lock refresh reindex revoke truncate vacuum`) {
		sqlStatements[word], sqlDefinitions[word] = true, true
	}
	for _, word := range strings.Fields(`all analyse analyze and any as asc asymmetric both case check collate column constraint create default deferrable desc
		distinct do else end except false fetch for foreign from grant group having in initially intersect into leading limit not null offset on or
		order placing primary references returning some symmetric then to trailing true union unique using variadic when where window`) {
		sqlNeverTable[word] = true
	}
	for _, word := range strings.Fields(`all analyse analyze and any array as asc asymmetric both case cast check collate column constraint create
		current_catalog current_date current_role current_time current_timestamp current_user default deferrable desc distinct do else end except
		false fetch for foreign from grant group having in initially intersect into lateral leading limit localtime localtimestamp not null offset
		on only or order placing primary references returning select session_user some symmetric system_user table then to trailing true union
		unique user using variadic when where window with authorization binary collation concurrently cross current_schema freeze full ilike inner
		is isnull join left like natural notnull outer overlaps right similar tablesample verbose insert update delete set values`) {
		sqlKeywords[word] = true
	}
}

// settle finishes the name that the text before the next token left open.
func (r *composedReader) settle(state sqlState) sqlState {
	switch state.mode {
	case afterWord:
		r.columns[sqlColumn{name: state.word, list: state.list}] = true
		state.operand = true
	case afterPath:
		at := strings.LastIndex(state.path, ".")
		r.columns[sqlColumn{path: state.path[:at], name: state.path[at+1:]}] = true
		state.operand = true
	case afterTable:
		r.table(&state)
		r.bind(state.word, state.word)
	case expectAlias:
		r.bind(state.word, state.word)
	case afterInto:
		r.table(&state)
		r.whole[state.word] = true
	case afterType:
		r.whole[state.word] = true
		state.operand = true
	}
	state.mode, state.word, state.path = inExpression, "", ""
	return state
}

func (r *composedReader) bind(alias, table string) {
	if alias == "" || alias == joinedTables {
		return
	}
	if r.aliases[alias] == nil {
		r.aliases[alias] = map[string]bool{}
	}
	r.aliases[alias][table] = true
}

func (r *composedReader) table(state *sqlState) {
	r.tables[state.word] = true
	if state.list != nil {
		state.list.tables[state.word], state.list.shown = true, true
	}
}

// start decides what a statement or a group is, by its first word.
func (r *composedReader) start(state sqlState, query bool, found string) sqlState {
	if !query && state.begin == atStatement {
		r.unplaced("composed SQL starts a statement with %q, which this check does not read", found)
	}
	if query && state.target != "" {
		r.whole[state.target] = true
	}
	state.begin, state.query, state.target = begun, query, ""
	state.joined = state.joined && !query
	return state
}

func (r *composedReader) word(item *sqlItem, text string, state sqlState) sqlState {
	keyword := item.kind == sqlWord && sqlKeywords[text]
	if strings.ContainsRune(text, catalogName) && (state.mode != labeling || item.kind != sqlName) {
		r.refuse("composed SQL uses a name from the database outside a statement that changes or locks the relation")
	}
	switch state.mode {
	case labeling:
		r.whole[text] = true
		return state
	case skipping:
		return state
	case expectRelation:
		r.refuse("SQL function has unresolved relation dependencies")
		return state
	case afterStatement, extended:
		return r.extend(state)
	}
	unquoted := func(words ...string) bool {
		if item.kind != sqlWord {
			return false
		}
		for _, word := range words {
			if text == word {
				return true
			}
		}
		return false
	}
	if state.begin == atStatement && state.mode == inExpression && unquoted("explain") {
		state.mode = afterExplain
		return state
	}
	if state.mode == afterExplain {
		if unquoted("analyze", "verbose") {
			return state
		}
		state.mode = inExpression
	}
	if unquoted("insert", "update", "delete") && state.begin != atStatement && state.mode != afterBody && state.mode != inLock {
		keyword = text == "update" && (state.last == "do" || state.last == "for")
	}
	if state.begin != begun && (state.mode == inExpression || keyword) {
		query := keyword && sqlQueryWords[text]
		if state.begin == atStatement && !query && (item.kind != sqlWord || !sqlStatements[text]) {
			r.broken = true
			return state
		}
		r.started = r.started || state.begin == atStatement
		if state.begin == atStatement && state.outer == nil && sqlPlainStatements[text] {
			state.mode, state.begin = skipping, begun
			return state
		}
		if state.begin == atStatement && state.outer == nil && sqlDefinitions[text] {
			state.mode, state.begin = labeling, begun
			return state
		}
		if state.begin == atStatement || query {
			state.mode = inExpression
		}
		state = r.start(state, query, text)
	}
	switch state.mode {
	case afterDot:
		if strings.Count(state.path, ".") > 3 {
			state.path = unplaced
		}
		state.path += "." + text
		state.mode = afterPath
		return state
	case afterTableDot:
		if r.broken = strings.Count(state.word, ".") > 1; r.broken {
			return state
		}
		if state.word != "public" {
			text = state.word + "." + text
		}
		state.word, state.mode = text, afterTable
		if state.last == "into" {
			state.mode = afterInto
		}
		return state
	case expectTable:
		if unquoted("only", "lateral") {
			return state
		}
		if !keyword {
			state.word, state.mode, state.last = text, afterTable, " "
			return state
		}
		if r.broken = state.last != "using" && sqlNeverTable[text]; r.broken {
			return state
		}
		state.mode = inExpression
	case expectInto:
		if !keyword {
			state.word, state.mode = text, afterInto
			return state
		}
		r.refuse("composed SQL names no table after into")
		return state
	case afterInto:
		if unquoted("as") {
			r.table(&state)
			state.mode, state.last = afterAs, "into"
			return state
		}
	case afterTable, expectAlias:
		if state.mode == afterTable {
			r.table(&state)
			state.mode = expectAlias
		}
		switch {
		case unquoted("as"):
			state.mode = afterAs
			return state
		case unquoted("with", "ordinality"):
			return state
		case !keyword:
			r.bind(text, state.word)
			state.mode, state.joined = afterAlias, state.joined || state.tables && !state.query
			return state
		}
	case afterAs:
		r.bind(text, state.word)
		state.mode, state.joined = afterAlias, state.joined || state.tables && !state.query
		if state.last == "into" {
			state.mode = afterInto
		}
		return state
	case expectLabel:
		state.mode, state.operand = inExpression, true
		return state
	case expectType:
		if text == "regclass" {
			if state.literal == "" {
				r.refuse("composed SQL casts text that this check cannot read to a table")
			}
			r.relation(state.literal)
		}
		state.word, state.mode, state.literal = text, afterType, ""
		return state
	case expectDefinition:
		if r.broken = keyword && !unquoted("insert", "update", "delete", "set", "values"); r.broken {
			return state
		}
		if !unquoted("recursive") {
			state.mode = afterDefinition
		}
		return state
	case afterDefinition:
		if !unquoted("as") {
			r.broken = true
			return state
		}
		state.mode = expectBody
		return state
	case expectBody:
		r.broken = !unquoted("not", "materialized")
		return state
	case afterBody:
		if unquoted("search", "cycle") {
			r.unplaced("composed SQL follows a defined query with %q", text)
		}
		if r.broken = !keyword || !sqlQueryWords[text]; r.broken {
			return state
		}
	case inLock:
		if !keyword || unquoted("update", "for") {
			return state
		}
	}
	state = r.settle(state)
	last := state.last
	state.literal = ""
	if keyword {
		state.last, state.operand = text, false
		return r.keyword(item, text, last, state)
	}
	state.last = " "
	if last == "on" && state.base != nil && unquoted("conflict") {
		state.list, state.from = state.base, false
		return state
	}
	if last == "for" && unquoted("share", "no", "key") {
		state.mode = inLock
		return state
	}
	state.word, state.mode = text, afterWord
	return state
}

func (r *composedReader) keyword(item *sqlItem, text, last string, state sqlState) sqlState {
	switch text {
	case "with":
		if state.query && (last == "" || last == "into") {
			state.mode, state.last = expectDefinition, ""
		}
	case "select":
		state.list, state.from, state.query, state.joined = r.list(item, state.around), false, true, false
	case "insert", "delete":
		state.list, state.from = r.list(item, state.around), false
		state.base = state.list
	case "update":
		switch last {
		case "do":
		case "for":
			state.mode = inLock
		default:
			state.list, state.from, state.mode = r.list(item, state.around), false, expectTable
			state.base = state.list
		}
	case "into":
		state.mode = expectInto
	case "constraint":
		r.stars[state.list] = true
	case "table", "create", "grant":
		r.refuse("composed SQL uses %q, which this check does not read", text)
	case "from":
		if state.query && last != "distinct" {
			state.mode, state.from = expectTable, true
		}
	case "using":
		state.mode = expectTable
	case "join":
		state.mode, state.joined = expectTable, state.joined || state.tables && !state.query
	case "natural":
		r.natural = true
	case "as":
		state.mode = expectLabel
		if state.cast {
			state.mode = expectType
		}
	case "set", "values":
		r.columns[sqlColumn{name: text}] = true
		state.from = false
	case "returning":
		state.list, state.from = state.base, false
	case "union", "intersect", "except":
		state.from, state.joined = false, false
	case "for", "where", "group", "having", "window", "order", "limit", "offset", "fetch":
		state.from = false
	case "true", "false", "null", "default", "end", "current_timestamp", "current_date", "current_time", "current_user", "current_role", "session_user", "localtimestamp", "localtime":
		state.operand = true
	}
	return state
}

// other reads a token that is no word. It answers false for a certain syntax error.
func (r *composedReader) other(item *sqlItem, state sqlState) (sqlState, bool) {
	switch item.kind {
	case sqlOpen:
		return r.open(state)
	case sqlClose:
		return r.close(state)
	case sqlEnd:
		state, runs := r.end(state)
		return state, runs && state.outer == nil
	}
	mark := ""
	if item.kind == sqlMark {
		mark = item.texts[0]
	}
	if (state.mode == labeling || state.mode == skipping) && (mark != ";" || state.outer != nil) {
		if state.mode == labeling && item.kind == sqlLiteral {
			r.relation(item.texts[0])
		}
		return state, true
	}
	switch {
	case state.mode == extended || state.mode == afterStatement && (mark != ";" || state.outer != nil):
		return r.extend(state), true
	case state.mode == expectRelation:
		if item.kind != sqlLiteral || !item.exact {
			r.refuse("SQL function has unresolved relation dependencies")
		}
		r.relation(item.texts[0])
		state.mode, state.operand = inExpression, true
		return state, true
	case mark == "." && (state.mode == afterWord || state.mode == afterPath):
		if state.mode == afterWord {
			state.path = state.word
		}
		state.mode = afterDot
		return state, true
	case mark == "." && (state.mode == afterTable || state.mode == afterInto):
		if state.mode == afterInto {
			state.last = "into"
		}
		state.mode = afterTableDot
		return state, true
	case mark == "." && state.mode == afterType:
		state.mode = expectType
		return state, true
	case mark == "." && state.mode == inExpression && state.operand && state.last == " ":
		state.path, state.mode = "", afterDot
		return state, true
	case mark == "." && state.last != "1":
		r.refuse("composed SQL qualifies a name that this check cannot place")
		return state, true
	case mark == "*" && state.mode == afterDot:
		r.rows[state.path] = true
		state.mode, state.operand, state.path = inExpression, true, ""
		return state, true
	case mark == "*" && state.call && state.begin == atGroup:
		state.begin, state.operand = begun, true
		return state, true
	case mark == "," && state.mode == afterBody:
		state.mode = expectDefinition
		return state, true
	case state.mode == inLock && (mark == "," || mark == "."):
		return state, true
	case state.mode == expectTable && state.last == "using":
		state.mode = inExpression
	case state.mode == expectTable && mark != "," && mark != ";":
		r.refuse("composed SQL holds no name where a table stands")
		return state, true
	case unfinished(state):
		return state, false
	}
	if state.begin == atStatement && mark != ";" {
		return state, false
	}
	if state.begin != begun && mark != ";" {
		state = r.start(state, false, "")
	}
	literal := state.literal
	if item.kind == sqlLiteral && (state.mode == afterWord || state.mode == afterPath) {
		r.whole[strings.TrimPrefix(state.word+state.path, "public.")] = true
	}
	state = r.settle(state)
	state.last, state.literal = " ", ""
	switch {
	case item.kind == sqlLiteral:
		state.operand = true
		if item.exact {
			state.literal = item.texts[0]
		}
	case item.kind == sqlNumber:
		state.operand, state.last = true, "1"
	case mark == "::":
		state.mode, state.literal = expectType, literal
	case mark == "*" && !state.operand:
		r.stars[state.list] = true
		state.operand = true
	case mark == ",":
		state.operand = false
		if state.from {
			state.mode, state.joined = expectTable, state.joined || state.tables && !state.query
		}
	case mark == ";":
		if state.outer != nil {
			return state, false
		}
		state = sqlState{begin: atStatement}
	default:
		state.operand = mark == "]"
	}
	return state, true
}

// unfinished reports a state in which PostgreSQL reads only a name or a parenthesis next.
func unfinished(state sqlState) bool {
	switch state.mode {
	case afterDot, afterTableDot, expectInto, expectType, afterAs, expectDefinition, afterDefinition, expectBody, afterBody, afterExplain:
		return true
	case expectTable:
		return state.last != "using"
	}
	return false
}

func (r *composedReader) end(state sqlState) (sqlState, bool) {
	if unfinished(state) || state.mode == expectRelation {
		return state, false
	}
	if state.mode == extended && state.outer == nil {
		r.refuse(textGoesOn)
	}
	return r.settle(state), true
}

// composedDepthLimit bounds the parentheses that one form of the text opens.
const composedDepthLimit = 64

func (r *composedReader) open(state sqlState) (sqlState, bool) {
	inner := sqlState{begin: atGroup, list: state.list, around: state.list, depth: state.depth + 1}
	switch state.mode {
	case expectTable:
		if state.last == "using" {
			state.mode, state.last = inExpression, " "
			break
		}
		inner.mode, inner.from, inner.tables, inner.joined = expectTable, true, true, true
		if state.list != nil {
			state.list.shown = true
		}
		state.mode, state.word, state.last = expectAlias, "", " "
	case afterTable:
		r.function(&inner, state.word)
		if state.list != nil {
			state.list.shown = true
		}
		state.mode, state.word = expectAlias, ""
	case expectAlias, afterAs, afterAlias, afterDefinition:
		if state.word != "" {
			r.whole[state.word] = true
		}
		inner.mode, inner.begin = labeling, begun
		if state.mode != afterDefinition {
			state.mode, state.word = inExpression, ""
		}
	case afterInto:
		r.table(&state)
		r.bind(state.word, state.word)
		inner.target = state.word
		state.mode, state.word, state.last = inExpression, "", "into"
	case labeling, skipping, extended:
		inner.mode, inner.begin = state.mode, begun
	case afterStatement:
		state = r.extend(state)
		inner.mode, inner.begin = extended, begun
	case afterExplain:
		inner.mode, inner.begin = skipping, begun
		state.mode = inExpression
	case afterType:
		inner.mode, inner.begin = skipping, begun
	case expectBody:
		inner = sqlState{begin: atStatement, around: state.around, depth: inner.depth}
		state.mode, state.last = afterBody, ""
	case afterWord:
		r.function(&inner, state.word)
		state.mode, state.word, state.operand, state.last = inExpression, "", true, " "
	case afterPath:
		r.function(&inner, state.path[strings.LastIndex(state.path, ".")+1:])
		state.mode, state.path, state.operand, state.last = inExpression, "", true, " "
	case expectRelation:
		r.refuse("SQL function has unresolved relation dependencies")
	case expectInto, afterDot, afterTableDot, expectType, expectDefinition:
		return state, false
	default:
		if state.begin != begun || state.mode == afterBody {
			inner.begin, inner.target = max(state.begin, atStatement), state.target
			state.mode, state.begin, state.query, state.target, state.last, state.operand = inExpression, begun, true, "", " ", true
			break
		}
		state = r.settle(state)
		inner.cast = state.last == "cast"
		state.operand, state.last, state.literal = true, " ", ""
	}
	if inner.depth > composedDepthLimit {
		r.unplaced("composed SQL opens more than %d parentheses", composedDepthLimit)
	}
	if r.outers[state] == nil {
		outer := state
		r.outers[state] = &outer
	}
	inner.outer = r.outers[state]
	return inner, true
}

func (r *composedReader) close(state sqlState) (sqlState, bool) {
	inner, runs := r.end(state)
	if !runs || inner.outer == nil {
		return state, false
	}
	outer := *inner.outer
	if inner.tables && inner.joined {
		outer.word = joinedTables
	} else if inner.tables && !outer.query {
		outer.joined = false
	}
	return outer, true
}

// function reads the arguments of a call by what the function does with them.
func (r *composedReader) function(arguments *sqlState, name string) {
	if sqltree.ReadsText(name) {
		r.refuse("SQL function %s has unresolved query-text dependencies", name)
	}
	arguments.call = true
	if sqltree.ObjectCall(sqltree.FunctionName{Name: name}) != 0 {
		arguments.mode, arguments.begin = expectRelation, begun
	}
}

func (r *composedReader) relation(text string) {
	name := strings.ToLower(strings.Join(strings.Fields(strings.ReplaceAll(text, `"`, "")), ""))
	r.whole[strings.TrimPrefix(name, "public.")] = true
}

func (r *composedReader) uses(table, column string) bool {
	if holds(r.whole, table) || r.dollar && strings.Contains(table+column, "$") {
		return true
	}
	named := holds(r.tables, table)
	if !named && !r.spliced {
		return false
	}
	if named && (column == "" || r.natural || r.whole[joinedTables]) {
		return true
	}
	if column == "" {
		return false
	}
	for list := range r.stars {
		if list == nil || !list.shown || holds(list.tables, table) {
			return true
		}
	}
	for path := range r.rows {
		if r.qualifies(path, table) {
			return true
		}
	}
	for use := range r.columns {
		if use.path == "" {
			if use.name == "excluded" || use.name == "old" || use.name == "new" || sameSpelling(use.name, column) && r.reaches(use.list, table, map[*sqlList]bool{}) ||
				sameSpelling(use.name, table) || r.bound(use.name, table) {
				return true
			}
		} else if sameSpelling(use.name, column) && r.qualifies(use.path, table) {
			return true
		}
	}
	return false
}

// reaches reports whether an unqualified name in the query of the list can be a column of the table:
// the query names it, or a query around that one does, or the text does not show what it names.
func (r *composedReader) reaches(list *sqlList, table string, seen map[*sqlList]bool) bool {
	if list == nil || !list.shown || holds(list.tables, table) {
		return true
	}
	if seen[list] {
		return false
	}
	seen[list] = true
	for around := range r.within[list] {
		if r.reaches(around, table, seen) {
			return true
		}
	}
	return false
}

func (r *composedReader) bound(alias, table string) bool {
	for name, tables := range r.aliases {
		if sameSpelling(name, alias) && (tables[joinedTables] || holds(tables, table)) {
			return true
		}
	}
	return false
}

// qualifies reports whether a qualifier can be the table. One that the text binds to nothing can
// be each table that the text names.
func (r *composedReader) qualifies(path, table string) bool {
	path = strings.TrimPrefix(path, "public.")
	if sameSpelling(path, table) || r.bound(path, table) {
		return true
	}
	for name := range r.aliases {
		if sameSpelling(name, path) {
			return false
		}
	}
	return true
}

func holds(names map[string]bool, name string) bool {
	for candidate := range names {
		if sameSpelling(candidate, name) {
			return true
		}
	}
	return false
}

// sameSpelling compares two names, one of which can hold computed numbers.
func sameSpelling(left, right string) bool {
	if left == right {
		return true
	}
	if !strings.Contains(left+right, contractsource.TextNumber) {
		return false
	}
	return numberless(left) == numberless(right)
}

func numberless(name string) string {
	var text strings.Builder
	number := false
	for _, char := range name {
		digit := char == 1 || char >= '0' && char <= '9'
		if !digit {
			text.WriteRune(char)
		} else if !number {
			text.WriteByte(1)
		}
		number = digit
	}
	return text.String()
}
