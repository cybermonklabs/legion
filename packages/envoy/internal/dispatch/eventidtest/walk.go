package eventidtest

import (
	"encoding/json"
	"errors"
	"fmt"
)

// DynamicEvent describes SQL that the parser could not unfold, with its enclosing PL/pgSQL tree
// where available. Expr is the parsed expression of an EXECUTE command, not SQL text.
type DynamicEvent struct {
	Reason      string
	Query       string
	Expr        json.RawMessage
	Execute     bool
	PLpgSQLTree json.RawMessage
	Statement   string
	Location    int
}

// Visitor observes PostgreSQL nodes and accounts for unresolved SQL. SQLNode observes every
// node. SQLNodes registers additional observers by kind and is read-only during a walk.
// An error from a node observer or DynamicSQL stops the traversal and is returned unchanged
// by Walk. NestedSQL, where it is set, stands around the walk of each SQL text that a routine
// or a statement holds, and returns that walk's error unchanged. The walk visits the same
// nodes for the same text wherever the text stands, so a visitor that keeps what it read
// from a text needs no second walk of it.
type Visitor struct {
	SQLNode    func(kind string, body json.RawMessage, statement string, location int) error
	SQLNodes   map[string]func(body json.RawMessage) error
	DynamicSQL func(event DynamicEvent) error
	NestedSQL  func(sql string, walk func() error) error
}

// Walk parses sql with PostgreSQL's parser and visits each statement's tree, with the routine
// bodies, DO blocks, constant EXECUTE strings, EXECUTE statements of format() over integers
// (formatOfIntegers) or over string literals and the session's own names (formatOfSessionNames)
// and constant ts_stat and ts_rewrite queries it holds. Missing dynamic-SQL handling is an error,
// not evidence that an unread body is clear.
func Walk(sql string, visitor Visitor) error {
	return (*ParseCache)(nil).Walk(sql, visitor)
}

// ParseCache keeps successful parses of nested SQL and PL/pgSQL for a series of walks.
// Each walk still reads its own statements and calls its visitor at each occurrence.
// A zero ParseCache is ready to use. Use the cache from one goroutine at a time.
type ParseCache struct {
	sql, routines parsedTrees
	reference     treeReference
}

// Walk reads sql as Walk does, reusing immutable parse trees for nested text.
func (p *ParseCache) Walk(sql string, visitor Visitor) error {
	err := p.walkSQL(sql, &visitor, parseSQLJSON)
	var callback *visitorError
	if errors.As(err, &callback) {
		return callback.err
	}
	return err
}

type visitorError struct{ err error }

func (e *visitorError) Error() string { return e.err.Error() }
func (e *visitorError) Unwrap() error { return e.err }

func terminalWalkError(err error) bool {
	var callback *visitorError
	return isFatalParserError(err) || errors.As(err, &callback)
}

func (w *sqlWalker) unreadable(reason, query string, expression json.RawMessage, execute bool) error {
	event := DynamicEvent{
		Reason: reason, Query: query, Expr: expression, Execute: execute,
		PLpgSQLTree: w.plpgsqlTree, Statement: w.statement, Location: w.location,
	}
	if w.visitor.DynamicSQL == nil {
		return &visitorError{fmt.Errorf("unresolved %s: %s", reason, query)}
	}
	if err := w.visitor.DynamicSQL(event); err != nil {
		return &visitorError{err}
	}
	return nil
}

func (w *sqlWalker) visitNode(kind string, body json.RawMessage) error {
	if visit := w.visitor.SQLNode; visit != nil {
		if err := visit(kind, body, w.statement, w.location); err != nil {
			return &visitorError{err}
		}
	}
	if visit := w.visitor.SQLNodes[kind]; visit != nil {
		if err := visit(body); err != nil {
			return &visitorError{err}
		}
	}
	if read := w.sqlNodeReader(kind); read != nil {
		return read(body)
	}
	return nil
}

func (w *sqlWalker) sqlNodeReader(kind string) func(json.RawMessage) error {
	switch kind {
	case "DoStmt":
		return func(body json.RawMessage) error { return w.readRoutine(body, true) }
	case "CreateFunctionStmt":
		return func(body json.RawMessage) error { return w.readRoutine(body, false) }
	case "FuncCall":
		return w.readSQLFunction
	}
	return nil
}

func (w *sqlWalker) readSQLFunction(body json.RawMessage) error {
	fields, _ := objectFields(body)
	name, _ := functionName(fields["funcname"])
	switch name {
	case "ts_stat":
		return w.readQueryArgument(fields, 0, name)
	case "ts_rewrite":
		if args, _ := rawList(fields["args"]); len(args) != 3 {
			return w.readQueryArgument(fields, 1, name)
		}
	case "dblink", "dblink_exec", "dblink_send_query", "dblink_open",
		"query_to_xml", "query_to_xmlschema", "query_to_xml_and_xmlschema":
		return w.unreadable(name, "", nil, false)
	}
	return nil
}

// FormatCall returns a plain format(template, args...) call's template and argument nodes.
func FormatCall(expr json.RawMessage) (string, []json.RawMessage, bool) {
	return formatCall(expr)
}

// PlainStringConstant returns a plain A_Const string literal's value.
func PlainStringConstant(expr json.RawMessage) (string, bool) {
	return plainStringConstant(expr)
}

// ObjectFields decodes a JSON parse-tree object.
func ObjectFields(raw json.RawMessage) (map[string]json.RawMessage, bool) {
	return objectFields(raw)
}

// NamedNode unwraps a parse-tree node with the given name.
func NamedNode(raw json.RawMessage, name string) (json.RawMessage, bool) {
	return namedNode(raw, name)
}

// RawList decodes a JSON parse-tree array.
func RawList(raw json.RawMessage) ([]json.RawMessage, bool) {
	return rawList(raw)
}

// RawString decodes a JSON string field.
func RawString(raw json.RawMessage) string {
	return rawString(raw)
}

// RawStringValue reads a PostgreSQL String node's value.
func RawStringValue(raw json.RawMessage) string {
	return rawStringValue(raw)
}

// RelationFields reads a relation field with or without its RangeVar wrapper.
func RelationFields(raw json.RawMessage) (map[string]json.RawMessage, bool) {
	return relationFields(raw)
}
