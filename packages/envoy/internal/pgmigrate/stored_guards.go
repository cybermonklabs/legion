package pgmigrate

import (
	"encoding/binary"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"
)

// PostgreSQL stores a trigger's WHEN condition (pg_trigger.tgqual) and a column's default
// (pg_attrdef.adbin) as a pg_node_tree: the text nodeToString writes of the analyzed expression,
// {NODE :field value :field value …}, with a list in ( ), a NULL pointer or an empty list as <>, a
// bitmapset as (b …), booleans as true and false, and a Datum as its length and then its bytes,
// [ b0 b1 … ], each a signed decimal. storedGuardOf and storedDefaultOf read that text for the
// forms the guard proof evaluates, into the insertGuard and guardValue nonFiringInsert takes:
// each node field by field, in the order PostgreSQL 18 writes its fields, every field checked.
// Any other node, field, field order, value, type, operator, collation or Datum encoding is
// refused with what it was (storedRefusal). It is a reader of those forms alone, not a parser of
// PostgreSQL's node text, and it infers no representation. The built-in oids it compares with
// (the types boolean, text and text[], the default collation a text constant holds, and text's
// = and <> operators and their functions) are pinned in pg_catalog, and any other oid in
// those positions is refused. A VAR's attnum, type and collation, and a comparison's input
// collation, are instead resolved against the table's columns as guardColumnsQuery read them in
// the same snapshot: a column of any deterministic collation is taken, where the VAR and the
// comparison hold that column's own collation.

// The oids the supported stored forms name, each pinned in pg_catalog.
const (
	storedBoolType         = 16   // boolean
	storedTextType         = 25   // text
	storedTextArrayType    = 1009 // text[]
	storedDefaultCollation = 100  // "default", the collation of text's constants
	storedTextEqual        = 98   // =(text, text)
	storedTextEqualCall    = 67   // texteq, its function
	storedTextUnequal      = 531  // <>(text, text)
	storedTextUnequalCall  = 157  // textne, its function
)

// A trigger's WHEN condition reads OLD as range table entry 1 and NEW as entry 2
// (PRS2_OLD_VARNO and PRS2_NEW_VARNO).
const (
	storedOldVarno = 1
	storedNewVarno = 2
)

// storedReason is the class of what a stored expression holds that the reader does not take.
type storedReason uint8

const (
	// storedUnreadable: the text is not the node text nodeToString writes, or it ends early.
	storedUnreadable storedReason = iota + 1
	// storedNode: a node the proof does not evaluate, or a node where another kind belongs.
	storedNode
	// storedField: a field that is unknown, missing or out of its order, or a location other
	// than the -1 a stored expression writes.
	storedField
	// storedOperator: an operator, a boolean operator or a test other than text's = and <>,
	// IN and NOT IN over text, AND, OR, NOT, IS NULL and IS NOT NULL.
	storedOperator
	// storedType: a type or type modifier other than plain text's, or boolean's for a result.
	storedType
	// storedCollation: a collation that is not the one the column, the comparison or a text
	// constant holds, or one that is not deterministic.
	storedCollation
	// storedColumn: a reference that is not a bare, non-generated NEW column of the table.
	storedColumn
	// storedDatum: a constant whose Datum is not a whole, uncompressed text varlena of its length.
	storedDatum
	// storedText: a text constant whose bytes are not valid UTF-8, or hold a NUL byte.
	storedText
)

// storedRefusal is why the reader refuses a stored expression: the class of what it holds and
// the words a refusal prints after the trigger's name.
type storedRefusal struct {
	reason storedReason
	detail string
}

// storedNodes reads one stored expression token by token and keeps its first refusal. columns
// are the table's, as guardColumnsQuery read them in the census's snapshot, which a VAR's attnum
// is resolved against.
type storedNodes struct {
	text    string
	at      int
	columns []guardColumn
	refused *storedRefusal
}

// storedGuardOf reads a trigger's stored WHEN condition (tgqual) as the insertGuard evaluate
// takes, with columns the table's (guardColumnsQuery): a BOOLEXPR of AND, OR or NOT; an OPEXPR of
// text = or <> with a NEW column on its left and a text constant on its right; a
// SCALARARRAYOPEXPR of IN (= ANY with useOr) or NOT IN (<> ALL without) of a NEW column and an
// ARRAY[…] of text constants, which evaluate reads as = and not in over its constants; and a
// NULLTEST of IS NULL or IS NOT NULL of a NEW column. The whole expression is read before any
// row is evaluated, so no unsupported branch can disappear through boolean short-circuiting.
func storedGuardOf(qual string, columns []guardColumn) (insertGuard, *storedRefusal) {
	s := &storedNodes{text: qual, columns: columns}
	if guard, ok := s.guard(); ok && s.end() {
		return guard, nil
	}
	return insertGuard{}, s.refused
}

// storedDefaultOf reads a column's stored default (adbin) as the value an insert that leaves the
// column out gives it. Only a non-null text constant is a known value; an absent pg_attrdef row
// supplies SQL NULL in defaultOf. Any other node (a call, a cast or a SQL value function among
// them) refuses, since the census executes no stored code.
func storedDefaultOf(stored string) (guardValue, *storedRefusal) {
	s := &storedNodes{text: stored}
	kind, ok := s.open()
	if !ok {
		return guardValue{}, s.refused
	}
	if kind != "CONST" {
		s.refuse(storedNode, "the default is a %s node, not a text constant", kind)
		return guardValue{}, s.refused
	}
	if value, ok := s.constant(); ok && s.end() {
		if value.null {
			s.refuse(storedDatum, "a present default is a NULL constant, not a non-null text constant")
			return guardValue{}, s.refused
		}
		return value, nil
	}
	return guardValue{}, s.refused
}

// token is the next token of the text, "" at its end: one of { } ( ), or the bytes up to the
// next space or the next of those four.
func (s *storedNodes) token() string {
	for s.at < len(s.text) && s.text[s.at] == ' ' {
		s.at++
	}
	start := s.at
	for ; s.at < len(s.text); s.at++ {
		switch s.text[s.at] {
		case '{', '}', '(', ')':
			if s.at == start {
				s.at++
			}
			return s.text[start:s.at]
		case ' ':
			return s.text[start:s.at]
		}
	}
	return s.text[start:s.at]
}

// peek is the next token, which the next token call reads again.
func (s *storedNodes) peek() string {
	at := s.at
	token := s.token()
	s.at = at
	return token
}

// refuse keeps the first refusal of the read and answers false.
func (s *storedNodes) refuse(reason storedReason, format string, args ...any) bool {
	if s.refused == nil {
		s.refused = &storedRefusal{reason: reason, detail: fmt.Sprintf(format, args...)}
	}
	return false
}

// unexpected refuses token, read where want belongs: the text ends there, or holds something else.
func (s *storedNodes) unexpected(token, want string) bool {
	if token == "" {
		return s.refuse(storedUnreadable, "the stored text ends where %s belongs", want)
	}
	return s.refuse(storedUnreadable, "the stored text holds %.40q where %s belongs", token, want)
}

// expect reads the token want.
func (s *storedNodes) expect(want string) bool {
	if token := s.token(); token != want {
		return s.unexpected(token, want)
	}
	return true
}

// open reads the start of a node, { and its name, and answers the name.
func (s *storedNodes) open() (string, bool) {
	if !s.expect("{") {
		return "", false
	}
	kind := s.token()
	if kind == "" || strings.Trim(kind, "ABCDEFGHIJKLMNOPQRSTUVWXYZ_") != "" {
		return "", s.unexpected(kind, "the name of a node")
	}
	return kind, true
}

// close reads the end of a kind node, after the last of its fields.
func (s *storedNodes) close(kind string) bool {
	switch token := s.token(); {
	case token == "}":
		return true
	case strings.HasPrefix(token, ":"):
		return s.refuse(storedField, "a %s node holds the field %.40s after its last field", kind, token[1:])
	default:
		return s.unexpected(token, "the end of a "+kind+" node")
	}
}

// end reads the end of the text, after its one node.
func (s *storedNodes) end() bool {
	if token := s.token(); token != "" {
		return s.unexpected(token, "the end of the stored text")
	}
	return true
}

// field reads the name of a kind node's next field, which must be name.
func (s *storedNodes) field(kind, name string) bool {
	switch token := s.token(); {
	case len(token) == len(name)+1 && token[0] == ':' && token[1:] == name:
		return true
	case strings.HasPrefix(token, ":"):
		return s.refuse(storedField, "a %s node holds the field %.40s where its field %s belongs", kind, token[1:], name)
	default:
		return s.unexpected(token, "the field "+name+" of a "+kind+" node")
	}
}

// integer reads a kind node's field name as an integer, in the decimal nodeToString writes.
func (s *storedNodes) integer(kind, name string) (int64, bool) {
	if !s.field(kind, name) {
		return 0, false
	}
	token := s.token()
	value, err := strconv.ParseInt(token, 10, 64)
	if err != nil || !storedDecimal(token) {
		return 0, s.unexpected(token, "the integer of the field "+name+" of a "+kind+" node")
	}
	return value, true
}

// storedDecimal admits only the canonical signed decimals nodeToString writes.
func storedDecimal(token string) bool {
	if token == "0" {
		return true
	}
	if strings.HasPrefix(token, "-") {
		token = token[1:]
	}
	if len(token) == 0 || token[0] < '1' || token[0] > '9' {
		return false
	}
	for i := 1; i < len(token); i++ {
		if token[i] < '0' || token[i] > '9' {
			return false
		}
	}
	return true
}

// boolean reads a kind node's field name as true or false.
func (s *storedNodes) boolean(kind, name string) (bool, bool) {
	if !s.field(kind, name) {
		return false, false
	}
	switch token := s.token(); token {
	case "true":
		return true, true
	case "false":
		return false, true
	default:
		return false, s.unexpected(token, "the boolean of the field "+name+" of a "+kind+" node")
	}
}

// is reads a kind node's integer field name, which must be want; any other value refuses as reason.
func (s *storedNodes) is(kind, name string, want int64, reason storedReason) bool {
	value, ok := s.integer(kind, name)
	if ok && value != want {
		return s.refuse(reason, "a %s node's %s is %d, where the census reads only %d", kind, name, value, want)
	}
	return ok
}

// isFalse reads a kind node's boolean field name, which must be false; true refuses as reason.
func (s *storedNodes) isFalse(kind, name string, reason storedReason) bool {
	value, ok := s.boolean(kind, name)
	if ok && value {
		return s.refuse(reason, "a %s node's %s is true, where the census reads only false", kind, name)
	}
	return ok
}

// located reads a kind node's location, which a stored expression writes as -1, and then the
// node's end: the location is the last field of every node the reader takes but CONST.
func (s *storedNodes) located(kind string) bool {
	return s.is(kind, "location", -1, storedField) && s.close(kind)
}

// listEnd reads the end of a kind node's list field name, which holds no further element.
func (s *storedNodes) listEnd(kind, name string) bool {
	switch token := s.token(); token {
	case ")":
		return true
	case "{":
		return s.refuse(storedNode, "a %s node's %s holds more elements than the census reads", kind, name)
	default:
		return s.unexpected(token, "the end of the "+name+" of a "+kind+" node")
	}
}

// guard reads one node of a guard: a BOOLEXPR, an OPEXPR, a SCALARARRAYOPEXPR or a NULLTEST.
func (s *storedNodes) guard() (insertGuard, bool) {
	kind, ok := s.open()
	if !ok {
		return insertGuard{}, false
	}
	switch kind {
	case "BOOLEXPR":
		return s.boolExpr()
	case "OPEXPR":
		return s.opExpr()
	case "SCALARARRAYOPEXPR":
		return s.arrayOpExpr()
	case "NULLTEST":
		return s.nullTest()
	}
	return insertGuard{}, s.refuse(storedNode, "it holds a %s node, which the census does not evaluate", kind)
}

// boolExpr reads the fields of a BOOLEXPR: an AND or an OR of two guards or more, or a NOT of one.
func (s *storedNodes) boolExpr() (insertGuard, bool) {
	const kind = "BOOLEXPR"
	var guard insertGuard
	if !s.field(kind, "boolop") {
		return guard, false
	}
	switch op := s.token(); op {
	case "and", "or", "not":
		guard.op = op
	case "":
		return guard, s.unexpected(op, "the boolop of a BOOLEXPR node")
	default:
		return guard, s.refuse(storedOperator, "a BOOLEXPR node's boolop is %.40q, not and, or or not", op)
	}
	if !s.field(kind, "args") || !s.expect("(") {
		return guard, false
	}
	for s.peek() != ")" {
		arg, ok := s.guard()
		if !ok {
			return guard, false
		}
		guard.args = append(guard.args, arg)
	}
	s.token()
	if guard.op == "not" && len(guard.args) != 1 || guard.op != "not" && len(guard.args) < 2 {
		return guard, s.refuse(storedNode, "a BOOLEXPR node's %s holds %d arguments", guard.op, len(guard.args))
	}
	return guard, s.located(kind)
}

// opExpr reads the fields of an OPEXPR: text = or <>, by the operator and the function
// pg_catalog pins, of a NEW column on the left and a text constant on the right, under the
// column's own collation.
func (s *storedNodes) opExpr() (insertGuard, bool) {
	const kind = "OPEXPR"
	var guard insertGuard
	opno, ok := s.integer(kind, "opno")
	if !ok {
		return guard, false
	}
	call, ok := s.integer(kind, "opfuncid")
	if !ok {
		return guard, false
	}
	switch {
	case opno == storedTextEqual && call == storedTextEqualCall:
		guard.op = "="
	case opno == storedTextUnequal && call == storedTextUnequalCall:
		guard.op = "<>"
	default:
		return guard, s.refuse(storedOperator, "it compares by the operator %d (function %d), not by text = (98) or <> (531)", opno, call)
	}
	if !s.is(kind, "opresulttype", storedBoolType, storedType) || !s.isFalse(kind, "opretset", storedOperator) ||
		!s.is(kind, "opcollid", 0, storedCollation) {
		return guard, false
	}
	input, ok := s.integer(kind, "inputcollid")
	if !ok || !s.field(kind, "args") || !s.expect("(") {
		return guard, false
	}
	column, collation, ok := s.column()
	if !ok {
		return guard, false
	}
	value, ok := s.textConstant(kind)
	if !ok || !s.listEnd(kind, "args") {
		return guard, false
	}
	if input != collation {
		return guard, s.refuse(storedCollation, "it compares %s under the collation %d, not the column's %d", column, input, collation)
	}
	guard.column, guard.values = column, []guardValue{value}
	return guard, s.located(kind)
}

// arrayOpExpr reads the fields of a SCALARARRAYOPEXPR: IN, which PostgreSQL stores as text = ANY
// with useOr, or NOT IN, stored as text <> ALL without it, with no hashed or negated function, of
// a NEW column and an ARRAY[…] of text constants, under the column's own collation.
func (s *storedNodes) arrayOpExpr() (insertGuard, bool) {
	const kind = "SCALARARRAYOPEXPR"
	var guard insertGuard
	opno, ok := s.integer(kind, "opno")
	if !ok {
		return guard, false
	}
	call, ok := s.integer(kind, "opfuncid")
	if !ok || !s.is(kind, "hashfuncid", 0, storedOperator) || !s.is(kind, "negfuncid", 0, storedOperator) {
		return guard, false
	}
	or, ok := s.boolean(kind, "useOr")
	if !ok {
		return guard, false
	}
	switch {
	case opno == storedTextEqual && call == storedTextEqualCall && or:
		guard.op = "="
	case opno == storedTextUnequal && call == storedTextUnequalCall && !or:
		guard.op = "not in"
	default:
		return guard, s.refuse(storedOperator, "it compares with an array by the operator %d (function %d, useOr %t), not by text IN or NOT IN", opno, call, or)
	}
	input, ok := s.integer(kind, "inputcollid")
	if !ok || !s.field(kind, "args") || !s.expect("(") {
		return guard, false
	}
	column, collation, ok := s.column()
	if !ok {
		return guard, false
	}
	values, ok := s.array()
	if !ok || !s.listEnd(kind, "args") {
		return guard, false
	}
	if input != collation {
		return guard, s.refuse(storedCollation, "it compares %s under the collation %d, not the column's %d", column, input, collation)
	}
	guard.column, guard.values = column, values
	return guard, s.located(kind)
}

// nullTest reads the fields of a NULLTEST: IS NULL (0) or IS NOT NULL (1) of a NEW column.
func (s *storedNodes) nullTest() (insertGuard, bool) {
	const kind = "NULLTEST"
	var guard insertGuard
	if !s.field(kind, "arg") {
		return guard, false
	}
	column, _, ok := s.column()
	if !ok {
		return guard, false
	}
	test, ok := s.integer(kind, "nulltesttype")
	switch {
	case !ok:
		return guard, false
	case test == 0:
		guard.op = "null"
	case test == 1:
		guard.op = "not null"
	default:
		return guard, s.refuse(storedOperator, "its null test is of the type %d, not IS NULL (0) or IS NOT NULL (1)", test)
	}
	if !s.isFalse(kind, "argisrow", storedOperator) {
		return guard, false
	}
	guard.column = column
	return guard, s.located(kind)
}

// column reads a VAR that is a bare NEW column, and answers the column's name and collation. The
// VAR must name NEW at its own level, with no outer join nulling it, and an attnum of a column
// the census read in its snapshot: of plain pg_catalog.text with no type modifier (so no domain),
// the collation the VAR holds and a deterministic one, and not generated.
func (s *storedNodes) column() (string, int64, bool) {
	const kind = "VAR"
	node, ok := s.open()
	if !ok {
		return "", 0, false
	}
	if node != kind {
		return "", 0, s.refuse(storedNode, "it reads a %s node where the census reads only a NEW column", node)
	}
	varno, ok := s.integer(kind, "varno")
	switch {
	case !ok:
		return "", 0, false
	case varno == storedOldVarno:
		return "", 0, s.refuse(storedColumn, "it reads OLD, which an insert has none of")
	case varno != storedNewVarno:
		return "", 0, s.refuse(storedColumn, "it reads the range table entry %d, not NEW", varno)
	}
	attnum, ok := s.integer(kind, "varattno")
	if !ok {
		return "", 0, false
	}
	at := slices.IndexFunc(s.columns, func(column guardColumn) bool { return int64(column.attnum) == attnum })
	if attnum < 1 || at < 0 {
		return "", 0, s.refuse(storedColumn, "it reads the attribute %d, which is no column of the table in the census's snapshot", attnum)
	}
	column := s.columns[at]
	typ, ok := s.integer(kind, "vartype")
	if !ok {
		return "", 0, false
	}
	typmod, ok := s.integer(kind, "vartypmod")
	if !ok {
		return "", 0, false
	}
	if typ != storedTextType || typmod != -1 || column.typ != storedTextType || column.typmod != -1 {
		return "", 0, s.refuse(storedType, "it reads %s, which is not plain text", column.name)
	}
	collation, ok := s.integer(kind, "varcollid")
	switch {
	case !ok:
		return "", 0, false
	case collation != int64(column.collation):
		return "", 0, s.refuse(storedCollation, "it reads %s under the collation %d, not the column's %d", column.name, collation, column.collation)
	case !column.deterministic:
		return "", 0, s.refuse(storedCollation, "it reads %s, whose collation is not deterministic", column.name)
	case column.generated != "":
		return "", 0, s.refuse(storedColumn, "it reads %s, a generated column", column.name)
	}
	if !s.field(kind, "varnullingrels") || !s.expect("(") || !s.expect("b") {
		return "", 0, false
	}
	switch token := s.token(); token {
	case ")":
	case "":
		return "", 0, s.unexpected(token, "the end of a VAR node's varnullingrels")
	default:
		return "", 0, s.refuse(storedColumn, "it reads %s as nulled by an outer join (varnullingrels)", column.name)
	}
	if !s.is(kind, "varlevelsup", 0, storedColumn) || !s.is(kind, "varreturningtype", 0, storedColumn) ||
		!s.is(kind, "varnosyn", varno, storedColumn) || !s.is(kind, "varattnosyn", attnum, storedColumn) || !s.located(kind) {
		return "", 0, false
	}
	return column.name, collation, true
}

// array reads the ARRAYEXPR an IN or a NOT IN compares with: a one-dimensional ARRAY[…] of
// text, under the default collation, of one text constant or more.
func (s *storedNodes) array() ([]guardValue, bool) {
	const kind = "ARRAYEXPR"
	node, ok := s.open()
	if !ok {
		return nil, false
	}
	if node != kind {
		return nil, s.refuse(storedNode, "it compares with a %s node, not an ARRAY[…] of text constants", node)
	}
	if !s.is(kind, "array_typeid", storedTextArrayType, storedType) ||
		!s.is(kind, "array_collid", storedDefaultCollation, storedCollation) ||
		!s.is(kind, "element_typeid", storedTextType, storedType) || !s.field(kind, "elements") {
		return nil, false
	}
	switch token := s.token(); token {
	case "(":
	case "<>":
		return nil, s.refuse(storedNode, "it compares with an empty ARRAY[]")
	default:
		return nil, s.unexpected(token, "the elements of an ARRAYEXPR node")
	}
	var values []guardValue
	for s.peek() != ")" {
		value, ok := s.textConstant(kind)
		if !ok {
			return nil, false
		}
		values = append(values, value)
	}
	s.token()
	if len(values) == 0 {
		return nil, s.refuse(storedNode, "it compares with an empty ARRAY[]")
	}
	if !s.isFalse(kind, "multidims", storedNode) || !s.is(kind, "list_start", -1, storedField) ||
		!s.is(kind, "list_end", -1, storedField) || !s.located(kind) {
		return nil, false
	}
	return values, true
}

// textConstant reads the CONST node a kind node compares a column with.
func (s *storedNodes) textConstant(kind string) (guardValue, bool) {
	node, ok := s.open()
	if !ok {
		return guardValue{}, false
	}
	if node != "CONST" {
		return guardValue{}, s.refuse(storedNode, "a %s node compares with a %s node, not a text constant", kind, node)
	}
	return s.constant()
}

// constant reads the fields of a CONST, after its name, as SQL NULL or a text value: of type
// text with no modifier, the default collation, a length of -1 and not by value, and a Datum
// that is a whole, uncompressed varlena of valid UTF-8 (datum).
func (s *storedNodes) constant() (guardValue, bool) {
	const kind = "CONST"
	if !s.is(kind, "consttype", storedTextType, storedType) || !s.is(kind, "consttypmod", -1, storedType) ||
		!s.is(kind, "constcollid", storedDefaultCollation, storedCollation) || !s.is(kind, "constlen", -1, storedType) ||
		!s.isFalse(kind, "constbyval", storedType) {
		return guardValue{}, false
	}
	null, ok := s.boolean(kind, "constisnull")
	if !ok || !s.is(kind, "location", -1, storedField) || !s.field(kind, "constvalue") {
		return guardValue{}, false
	}
	if null {
		switch token := s.token(); token {
		case "<>":
			return guardValue{null: true}, s.close(kind)
		case "":
			return guardValue{}, s.unexpected(token, "the value of a null constant")
		default:
			return guardValue{}, s.refuse(storedDatum, "a null constant holds a Datum")
		}
	}
	text, ok := s.datum()
	return guardValue{text: text}, ok && s.close(kind)
}

// datum reads a text constant's Datum as nodeToString writes it, its length and then each of
// its bytes as a signed decimal, [ b0 b1 … ], and answers its text. The bytes must be as many as
// the length, and begin with the 4-byte varlena header an analyzed constant holds, which is the
// length shifted left by two on this little-endian layout: a 1-byte header, a compressed or an
// external value and any other header are refused. The text after it must be valid UTF-8, the
// database's encoding (installedInsertTriggersQuery reads it), with no NUL byte, as no text holds.
func (s *storedNodes) datum() (string, bool) {
	token := s.token()
	length, err := strconv.ParseUint(token, 10, 32)
	if err != nil || !storedDecimal(token) {
		return "", s.unexpected(token, "the length of a constant's Datum")
	}
	if !s.expect("[") {
		return "", false
	}
	var header [4]byte
	var payload strings.Builder
	var count uint64
	for {
		token := s.token()
		if token == "]" {
			break
		}
		b, err := strconv.ParseInt(token, 10, 8)
		if err != nil || !storedDecimal(token) {
			return "", s.unexpected(token, "a byte of a constant's Datum")
		}
		if count < 4 {
			header[count] = byte(b)
			if count == 3 {
				if length < 4 || length >= 1<<30 || binary.LittleEndian.Uint32(header[:]) != uint32(length)<<2 {
					return "", s.refuse(storedDatum, "a constant's Datum of %d bytes does not begin with the 4-byte uncompressed varlena header of that length", length)
				}
				payload.Grow(int(min(length-4, uint64(len(s.text)-s.at)/2)))
			}
		} else {
			payload.WriteByte(byte(b))
		}
		count++
	}
	if count != length || count < 4 {
		return "", s.refuse(storedDatum, "a constant's Datum holds %d bytes, not its length of %d with a 4-byte header", count, length)
	}
	text := payload.String()
	if !utf8.ValidString(text) || strings.IndexByte(text, 0) >= 0 {
		return "", s.refuse(storedText, "a text constant holds bytes that are not valid UTF-8 text")
	}
	return text, true
}
