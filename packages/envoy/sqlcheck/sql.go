package sqlcheck

import (
	"fmt"
	"regexp"
	"slices"
	"strings"

	pg "github.com/pganalyze/pg_query_go/v6"
	"github.com/sjawhar/envoy/internal/dispatch/tables/sqltree"
	pgquery "github.com/wasilibs/go-pgquery"
	"google.golang.org/protobuf/reflect/protoreflect"
)

type sqlDetails struct {
	statements    []string
	parseErr      error
	standalone    bool
	readOnly      bool
	reads, writes []string
	unreadable    string
	firstTable    string
	firstOffset   int32
}

func parseSQL(text string, functions map[string][]string, list bool) *sqlDetails {
	d := &sqlDetails{firstOffset: -1}
	tree, err := pgquery.Parse(text)
	if err != nil {
		d.parseErr = err
		return d
	}
	if len(tree.Stmts) == 0 {
		return d
	}
	d.standalone = standaloneSQL(tree.Stmts[0].Stmt)
	d.readOnly = true
	for _, stmt := range tree.Stmts {
		if list {
			start, end := int(stmt.StmtLocation), len(text)
			if stmt.StmtLen > 0 {
				end = start + int(stmt.StmtLen)
			}
			d.statements = append(d.statements, strings.TrimSpace(text[start:end]))
		}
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

// These are the DML verbs below (SELECT also has VALUES, TABLE and WITH
// forms), the CREATE/ALTER/DROP families (including RENAME under ALTER),
// and the remaining DDL verbs (including REVOKE in the GRANT families).
// Only the parser decides whether a matching constant is a statement.
var standaloneKeyword = regexp.MustCompile(`(?i)\b(select|values|table|with|insert|update|delete|merge|copy|truncate|create|alter|drop|comment|security|grant|revoke|reindex|refresh|import)\b`)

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
	// The protobuf variant, not a prefix of the SQL text, identifies the
	// PostgreSQL DDL node. PostgreSQL shares some nodes across DDL verbs.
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

// Visit populated fields so writes and function calls are seen in all
// expressions, even in writable CTEs and subqueries of a read statement.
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
	if name.MayBePublic() {
		if writes, exists := functions[name.Name]; exists {
			for _, table := range writes {
				d.recordWrite(table, fn.Location)
			}
			return
		}
	}
	if !name.IsBuiltin() {
		d.opaque(fmt.Sprintf("unresolved SQL function %s", name))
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
