package sqlsites

import (
	"regexp"
	"slices"
	"strings"

	pg "github.com/pganalyze/pg_query_go/v6"
	"github.com/sjawhar/envoy/internal/dispatch/tables/sqltree"
	pgquery "github.com/wasilibs/go-pgquery"
	"google.golang.org/protobuf/reflect/protoreflect"
)

type sqlDetails struct {
	parseErr      error
	standalone    bool
	readOnly      bool
	reads, writes []string
	unreadable    string
	firstTable    string
	firstOffset   int32
}

func parseSQL(text string, functions map[string][]string) *sqlDetails {
	d := &sqlDetails{firstOffset: -1}
	tree, err := pgquery.Parse(text)
	if err != nil {
		d.parseErr = err
		return d
	}
	if len(tree.Stmts) == 0 {
		return d
	}
	d.standalone = standaloneSQL(tree.Stmts[0].Stmt) || statementCase.MatchString(text) && surelySQL.MatchString(text)
	d.readOnly = true
	for _, stmt := range tree.Stmts {
		switch n := stmt.Stmt.Node.(type) {
		case *pg.Node_SelectStmt:
			d.readOnly = d.readOnly && n.SelectStmt.IntoClause == nil && len(n.SelectStmt.LockingClause) == 0
		case *pg.Node_CopyStmt:
			d.readOnly = d.readOnly && !n.CopyStmt.IsFrom && n.CopyStmt.Filename == ""
		default:
			d.readOnly = false
		}
		d.walk(stmt.Stmt.ProtoReflect(), nil, functions)
	}
	slices.Sort(d.writes)
	return d
}

var standaloneKeyword = regexp.MustCompile(`(?i)\b(select|values|table|with|insert|update|delete|merge|copy|truncate|create|alter|drop|comment|security|grant|revoke|reindex|refresh|import|lock|vacuum|analyze|do|call|explain)\b`)

const statementLead = `^[\s(]*(?:--[^\n]*\n\s*|/\*(?:[^*]|\*[^/])*\*/\s*)*`

var (
	statementCase = regexp.MustCompile(statementLead + `(?:[a-z]+|[A-Z]+)\b`)
	surelySQL     = regexp.MustCompile(`(?is)` + statementLead + `(?:` + strings.Join([]string{
		`select\b.*\bfrom\b`,
		`insert\s+into\s`,
		`delete\s+from\b`,
		`update\s+(?:only\s+)?["\w%{][\w".%}]*(?:\s+(?:as\s+)?\w+)?\s+set(?:\s*$|\b.*=)`,
		`merge\s+into\s.*\busing\b`,
		`with\s+(?:recursive\s+)?["\w%{}]+\s*(?:\([^)]*\))?\s+as\s+(?:(?:not\s+)?materialized\s+)?\(`,
		`lock\s+table\s`,
		`(?:vacuum|analyze)\s*(?:\(|\w+\s*\()`,
		`do\s+\$`,
		`call\s+[\w".]+\s*\(`,
		`explain\s+(?:\(|(?:analyze|select|insert|update|delete|with)\s)`,
	}, "|") + `)`)
	perhapsSQL = regexp.MustCompile(`(?is)` + statementLead + `(?:` + strings.Join([]string{
		`select\b.*[(,'*|]`,
		`merge\s+into\s`,
		`values\s*\(`,
		`copy\s+["\w(].*\b(?:from|to)\s`,
		`truncate\s`,
		`(?:create|alter|drop)\s+(?:or\s+replace\s+)?(?:(?:unique|temp|temporary|unlogged|materialized)\s+)?(?:table|index|view|function|trigger|sequence|type|domain|schema|database)\s`,
	}, "|") + `)`)
	textHole     = regexp.MustCompile(`\$?%(?:\[\d+\])?[-+# 0]*\d*(?:\.\d+)?[a-zA-Z]|\{\{[^{}]*\}\}|\{[\w.]+\}`)
	relationName = regexp.MustCompile(`(?i)\b(?:from|join|into|update|table|truncate|copy|on)\s+(?:only\s+)?(?:public\.)?"?(\w+)`)
)

func opensStatement(text string) bool {
	errorFormat, otherDialect := strings.Contains(text, "%w"), strings.Contains(text, "`")
	if errorFormat || otherDialect || !statementCase.MatchString(text) {
		return false
	}
	if surelySQL.MatchString(text) {
		return true
	}
	start := text
	if hole := textHole.FindStringIndex(text); hole != nil {
		start = text[:hole[0]]
	}
	if !perhapsSQL.MatchString(start) {
		return false
	}
	_, err := pgquery.Parse(start)
	return err == nil || strings.Contains(err.Error(), "at end of input") || strings.Contains(err.Error(), "unterminated")
}

func standaloneSQL(stmt *pg.Node) bool {
	switch stmt.Node.(type) {
	case *pg.Node_SelectStmt, *pg.Node_InsertStmt, *pg.Node_UpdateStmt, *pg.Node_DeleteStmt,
		*pg.Node_MergeStmt, *pg.Node_CopyStmt, *pg.Node_TruncateStmt:
		return true
	}
	message := stmt.ProtoReflect()
	field := message.WhichOneof(message.Descriptor().Oneofs().ByName("node"))
	if field == nil {
		return false
	}
	name := string(field.Name())
	if strings.HasPrefix(name, "create_") || strings.HasPrefix(name, "alter_") ||
		strings.HasPrefix(name, "drop_") || strings.HasPrefix(name, "createdb_") ||
		strings.HasPrefix(name, "alterdb_") || strings.HasPrefix(name, "dropdb_") {
		return true
	}
	switch name {
	case "rename_stmt", "index_stmt", "view_stmt", "rule_stmt", "define_stmt", "comment_stmt",
		"sec_label_stmt", "grant_stmt", "grant_role_stmt", "reindex_stmt", "refresh_mat_view_stmt",
		"import_foreign_schema_stmt", "composite_type_stmt":
		return true
	}
	return false
}

func (d *sqlDetails) walk(tree protoreflect.Message, ctes []string, functions map[string][]string) error {
	node := tree.Interface()
	if stmt, ok := node.(interface{ GetWithClause() *pg.WithClause }); ok {
		if with := stmt.GetWithClause(); with != nil {
			if with.Recursive {
				for _, def := range with.Ctes {
					ctes = append(ctes, def.GetCommonTableExpr().Ctename)
				}
			}
			for _, def := range with.Ctes {
				d.walk(def.ProtoReflect(), ctes, functions)
				if !with.Recursive {
					ctes = append(ctes, def.GetCommonTableExpr().Ctename)
				}
			}
		}
	}
	targets, readable := sqltree.WriteTargets(node)
	if !readable {
		d.opaque(sqltree.TruncateCascade)
	}
	for _, rel := range targets {
		if rel == nil {
			if _, copyFrom := node.(*pg.CopyStmt); copyFrom {
				d.opaque("COPY FROM has no table target")
			}
			continue
		}
		d.write(rel)
	}
	switch n := node.(type) {
	case *pg.RangeVar:
		if n.Schemaname != "" || n.Catalogname != "" || !slices.Contains(ctes, n.Relname) {
			name := sqltree.RelationName(n)
			d.reads = addName(d.reads, name)
			d.table(name, n.Location)
		}
	case *pg.IntoClause:
		d.write(n.Rel)
	case *pg.CreateStmt:
		d.write(n.Relation)
	case *pg.AlterTableStmt:
		d.write(n.Relation)
	case *pg.IndexStmt:
		d.write(n.Relation)
	case *pg.RenameStmt:
		d.write(n.Relation)
	case *pg.CreateTrigStmt:
		d.write(n.Relation)
	case *pg.RuleStmt:
		d.write(n.Relation)
	case *pg.RefreshMatViewStmt:
		d.write(n.Relation)
	case *pg.ViewStmt:
		d.write(n.View)
	case *pg.DropStmt:
		switch n.RemoveType {
		case pg.ObjectType_OBJECT_TABLE, pg.ObjectType_OBJECT_FOREIGN_TABLE, pg.ObjectType_OBJECT_VIEW,
			pg.ObjectType_OBJECT_MATVIEW:
			for _, obj := range n.Objects {
				if name, ok := sqlName(obj.GetList().GetItems()); ok {
					d.recordWrite(tableName(name), -1)
				} else {
					d.opaque("DROP has an unreadable table target")
				}
			}
		}
	case *pg.FuncCall:
		d.call(n, functions)
	case *pg.ExecuteStmt:
		d.opaque("SQL EXECUTE refers to a prepared statement whose writes cannot be read here")
	case *pg.DoStmt:
		d.opaque("SQL DO has a body whose writes cannot be read here")
	}
	return sqltree.WalkChildren(tree, "with_clause", func(child protoreflect.Message) error {
		return d.walk(child, ctes, functions)
	})
}

func (d *sqlDetails) call(fn *pg.FuncCall, functions map[string][]string) {
	name, ok := sqltree.CallName(fn)
	if !ok {
		d.opaque("unreadable SQL function name")
		return
	}
	writes, _ := sqltree.ResolveFunction(name, functions)
	for _, table := range writes {
		d.recordWrite(table, fn.Location)
	}
}

func sqlName(nodes []*pg.Node) ([]string, bool) {
	if len(nodes) < 1 || len(nodes) > 3 {
		return nil, false
	}
	names := make([]string, 0, len(nodes))
	for _, item := range nodes {
		s := item.GetString_().GetSval()
		if s == "" {
			return nil, false
		}
		names = append(names, s)
	}
	return names, true
}

func tableName(parts []string) string {
	if len(parts) == 2 && parts[0] == "public" {
		return parts[1]
	}
	return strings.Join(parts, ".")
}

func (d *sqlDetails) write(rel *pg.RangeVar) {
	if rel != nil {
		d.recordWrite(sqltree.RelationName(rel), rel.Location)
	}
}

func (d *sqlDetails) recordWrite(name string, offset int32) {
	d.writes = addName(d.writes, name)
	d.table(name, offset)
}

func (d *sqlDetails) opaque(reason string) {
	if d.unreadable == "" {
		d.unreadable = reason
	}
}

func (d *sqlDetails) table(name string, offset int32) {
	if d.firstTable == "" || offset >= 0 && (d.firstOffset < 0 || offset < d.firstOffset) {
		d.firstTable, d.firstOffset = name, offset
	}
}

func addName(names []string, name string) []string {
	if !slices.Contains(names, name) {
		names = append(names, name)
	}
	return names
}
