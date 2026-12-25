package pgmigrate

import (
	"cmp"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	pg_query "github.com/pganalyze/pg_query_go/v6"
	pgquery "github.com/wasilibs/go-pgquery"
	"google.golang.org/protobuf/reflect/protoreflect"
)

var errNotUTF8 = errors.New("the text is not valid UTF-8")

var errParserPanicked = errors.New("the parser panicked")

var trappedLine atomic.Pointer[string]

type parserTrappedError struct{ first string }

func (e parserTrappedError) Error() string {
	return fmt.Sprintf("the parser trapped earlier in this process, on a text whose first line of SQL is %q", e.first)
}

func parseTree(sql string) (*pg_query.ParseResult, error) {
	return guardedParse(sql, func() (*pg_query.ParseResult, error) { return pgquery.Parse(sql) })
}

func guardedParse[T any](sql string, parse func() (T, error)) (result T, err error) {
	if first := trappedLine.Load(); first != nil {
		return result, parserTrappedError{first: *first}
	}
	if !utf8.ValidString(sql) {
		return result, errNotUTF8
	}
	defer func() {
		if recover() != nil {
			line := firstLine(sql)
			trappedLine.CompareAndSwap(nil, &line)
			var zero T
			result, err = zero, errParserPanicked
		}
	}()
	return parse()
}

func firstLine(sql string) string {
	chosen, _, _ := strings.Cut(sql, "\n")
	for rest := sql; ; {
		line, after, hasNL := strings.Cut(rest, "\n")
		trimmed := strings.TrimSpace(line)
		if trimmed != "" && !strings.HasPrefix(trimmed, "--") {
			chosen = line
			break
		}
		if !hasNL {
			break
		}
		rest = after
	}
	if len(chosen) <= 80 {
		return chosen
	}
	end := 80
	for end > 0 && !utf8.RuneStart(chosen[end]) {
		end--
	}
	return chosen[:end]
}

func statementsOf(sql string, tree *pg_query.ParseResult) ([]*pg_query.Node, bool) {
	statements := make([]*pg_query.Node, len(tree.GetStmts()))
	for i, s := range tree.GetStmts() {
		location := int(s.GetStmtLocation())
		end := len(sql)
		if s.GetStmtLen() > 0 {
			end = location + int(s.GetStmtLen())
		}
		if s.GetStmt().GetNode() == nil || location < 0 || location > end || end > len(sql) {
			return nil, false
		}
		statements[i] = s.GetStmt()
	}
	return statements, true
}

type statement struct {
	node    string
	tree    *pg_query.Node
	text    string
	names   treeNames
	namesOK bool
}

func parsedStatementsOf(sql string, tree *pg_query.ParseResult) ([]statement, bool) {
	statements := make([]statement, len(tree.GetStmts()))
	for i, s := range tree.GetStmts() {
		node, _, ok := nodeOf(s.GetStmt())
		location := int(s.GetStmtLocation())
		end := len(sql)
		if s.GetStmtLen() > 0 {
			end = location + int(s.GetStmtLen())
		}
		if !ok || location < 0 || location > end || end > len(sql) {
			return nil, false
		}
		statements[i] = statement{node: node, tree: s.GetStmt(), text: sql[location:end]}
	}
	return statements, true
}

func parseStatements(sql string) ([]statement, bool) {
	tree, err := parseTree(sql)
	if err != nil {
		return nil, false
	}
	statements, ok := parsedStatementsOf(sql, tree)
	if !ok {
		return nil, false
	}
	for i := range statements {
		statements[i].names, statements[i].namesOK = treeNamesOf(statements[i].tree)
	}
	return statements, true
}

func nodeOf(n *pg_query.Node) (kind string, m protoreflect.Message, ok bool) {
	if n == nil {
		return "", nil, false
	}
	rm := n.ProtoReflect()
	fd := rm.WhichOneof(rm.Descriptor().Oneofs().ByName("node"))
	if fd == nil {
		return "", nil, false
	}
	inner := rm.Get(fd).Message()
	return string(inner.Descriptor().Name()), inner, true
}

type fieldList struct {
	kind   string
	fields []string
}

func (l *fieldList) admits(m protoreflect.Message) bool {
	if m == nil || !m.IsValid() {
		return false
	}
	if string(m.Descriptor().Name()) != l.kind {
		return false
	}
	if len(m.GetUnknown()) > 0 {
		return false
	}
	fields := m.Descriptor().Fields()
	for i := range fields.Len() {
		if fd := fields.Get(i); m.Has(fd) && !slices.Contains(l.fields, fd.JSONName()) {
			return false
		}
	}
	return true
}

var (
	updateFields    = &fieldList{kind: "UpdateStmt", fields: []string{"relation", "targetList", "whereClause", "fromClause", "returningList", "withClause"}}
	setColumnFields = &fieldList{kind: "ResTarget", fields: []string{"name", "val", "location"}}
)

func names(parts []*pg_query.Node) pgx.Identifier {
	out := make(pgx.Identifier, len(parts))
	for i, part := range parts {
		out[i] = part.GetString_().GetSval()
	}
	return out
}

type rangeVar struct {
	Catalogname string
	Schemaname  string
	Relname     string
}

func rangeVarOf(r *pg_query.RangeVar) rangeVar {
	return rangeVar{Catalogname: r.GetCatalogname(), Schemaname: r.GetSchemaname(), Relname: r.GetRelname()}
}

type treeNames struct {
	relations []rangeVar
	setConfig bool
}

func treeNamesOf(n *pg_query.Node) (treeNames, bool) {
	_, m, ok := nodeOf(n)
	if !ok || len(n.ProtoReflect().GetUnknown()) > 0 {
		return treeNames{}, false
	}
	var found treeNames
	unknown := false
	walk(m, func(msg protoreflect.Message) {
		if len(msg.GetUnknown()) > 0 {
			unknown = true
		}
		switch node := msg.Interface().(type) {
		case *pg_query.RangeVar:
			relation := rangeVarOf(node)
			if !slices.Contains(found.relations, relation) {
				found.relations = append(found.relations, relation)
			}
		case *pg_query.FuncCall:
			found.setConfig = found.setConfig || callsSetConfig(node.GetFuncname())
		case *pg_query.CreateFunctionStmt:
			found.setConfig = found.setConfig || callsSetConfig(node.GetFuncname())
		case *pg_query.CreateTrigStmt:
			found.setConfig = found.setConfig || callsSetConfig(node.GetFuncname())
		case *pg_query.CreateEventTrigStmt:
			found.setConfig = found.setConfig || callsSetConfig(node.GetFuncname())
		}
	})
	if unknown {
		return treeNames{}, false
	}
	slices.SortFunc(found.relations, func(a, b rangeVar) int {
		return cmp.Or(strings.Compare(a.Catalogname, b.Catalogname), strings.Compare(a.Schemaname, b.Schemaname), strings.Compare(a.Relname, b.Relname))
	})
	return found, true
}

func callsSetConfig(funcname []*pg_query.Node) bool {
	if len(funcname) == 0 {
		return false
	}
	last := funcname[len(funcname)-1].GetString_().GetSval()
	return strings.ToLower(last) == "set_config"
}
