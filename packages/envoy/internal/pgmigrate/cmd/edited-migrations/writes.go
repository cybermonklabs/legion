package main

import (
	"errors"
	"fmt"

	pg "github.com/pganalyze/pg_query_go/v6"
	"github.com/sjawhar/envoy/internal/dispatch/tables"
	"github.com/sjawhar/envoy/internal/dispatch/tables/sqltree"
	pgquery "github.com/wasilibs/go-pgquery"
	"google.golang.org/protobuf/reflect/protoreflect"
)

type relation struct{ catalog, schema, name string }

func relationOf(rel *pg.RangeVar) relation {
	schema := rel.GetSchemaname()
	if schema == "" {
		schema = "public"
	}
	return relation{rel.GetCatalogname(), schema, rel.GetRelname()}
}

func (r relation) String() string {
	return sqltree.RelationName(&pg.RangeVar{Catalogname: r.catalog, Schemaname: r.schema, Relname: r.name})
}

type writeReader struct {
	owner      string
	base, head map[string]tables.Record
	functions  map[string][]string
	created    map[relation]bool
}

func (w *writeReader) check(rel relation, records map[string]tables.Record, creates bool) error {
	if rel.name == "" {
		return fmt.Errorf("cannot read the statement's table target")
	}
	if rel.catalog == "" && rel.schema == "public" {
		if record, ok := records[rel.name]; ok {
			if record.Owner != w.owner {
				return fmt.Errorf("owner %q cannot write or alter table %q, owned by %q", w.owner, rel, record.Owner)
			}
			return nil
		}
	}
	if creates {
		if w.created == nil {
			w.created = map[relation]bool{}
		}
		w.created[rel] = true
		return nil
	}
	if !w.created[rel] {
		return fmt.Errorf("table %q has no owner record and is not created by this migration", rel)
	}
	return nil
}

func (w *writeReader) write(rel *pg.RangeVar) error {
	return w.check(relationOf(rel), w.head, false)
}

func (w *writeReader) readSQL(sql string) error {
	parsed, err := pgquery.Parse(sql)
	if err != nil {
		return fmt.Errorf("parse SQL: %w", err)
	}
	for _, stmt := range parsed.Stmts {
		if stmt.Stmt.GetDoStmt() != nil || stmt.Stmt.GetCreateFunctionStmt() != nil {
			end := len(sql)
			if stmt.StmtLen > 0 {
				end = int(stmt.StmtLocation + stmt.StmtLen)
			}
			if err := w.readBody(stmt.Stmt, sql[stmt.StmtLocation:end]); err != nil {
				return fmt.Errorf("cannot read SQL body: %w", err)
			}
			continue
		}
		if err := w.walk(stmt.Stmt.ProtoReflect()); err != nil {
			return err
		}
	}
	return nil
}

// Match statement targets rather than every RangeVar: a SELECT source or foreign-key
// reference is not a write. Recurse into expressions and CTEs for nested statements.
func (w *writeReader) walk(tree protoreflect.Message) error {
	return sqltree.Walk(tree, func(node protoreflect.Message) error { return w.checkNode(node.Interface()) })
}

func (w *writeReader) checkNode(node protoreflect.ProtoMessage) error {
	targets, readable := sqltree.WriteTargets(node)
	if !readable {
		return fmt.Errorf("%s", sqltree.TruncateCascade)
	}
	for _, target := range targets {
		if err := w.write(target); err != nil {
			return err
		}
	}
	switch n := node.(type) {
	case *pg.CreateStmt:
		if n.Partbound != nil { // CREATE TABLE ... PARTITION OF changes its parent too.
			for _, parent := range n.InhRelations {
				if err := w.write(parent.GetRangeVar()); err != nil {
					return err
				}
			}
		}
		return w.check(relationOf(n.Relation), w.head, true)
	case *pg.IntoClause:
		return w.check(relationOf(n.Rel), w.head, true)
	case *pg.ViewStmt:
		return w.check(relationOf(n.View), w.head, !n.Replace)
	case *pg.AlterTableStmt:
		if n.Objtype != pg.ObjectType_OBJECT_INDEX && n.Objtype != pg.ObjectType_OBJECT_TYPE {
			if err := w.write(n.Relation); err != nil {
				return err
			}
			for _, cmd := range n.Cmds {
				if part := cmd.GetAlterTableCmd().GetDef().GetPartitionCmd(); part != nil {
					if err := w.write(part.Name); err != nil {
						return err
					}
				}
			}
		}
	case *pg.IndexStmt:
		return w.write(n.Relation)
	case *pg.CreateTrigStmt:
		return w.write(n.Relation)
	case *pg.RuleStmt:
		return w.write(n.Relation)
	case *pg.CreatePolicyStmt:
		return w.write(n.Table)
	case *pg.AlterPolicyStmt:
		return w.write(n.Table)
	case *pg.RefreshMatViewStmt:
		return w.write(n.Relation)
	case *pg.RenameStmt:
		if n.Relation != nil && n.RenameType != pg.ObjectType_OBJECT_INDEX && n.RelationType != pg.ObjectType_OBJECT_TYPE {
			if tableObject(n.RenameType) {
				rel := relationOf(n.Relation)
				if err := w.check(rel, w.base, false); err != nil {
					return err
				}
				rel.name = n.Newname
				return w.check(rel, w.head, true)
			}
			return w.write(n.Relation)
		}
	case *pg.AlterObjectSchemaStmt:
		if tableObject(n.ObjectType) {
			rel := relationOf(n.Relation)
			if err := w.check(rel, w.base, false); err != nil {
				return err
			}
			rel.schema = n.Newschema
			return w.check(rel, w.head, true)
		}
	case *pg.DropStmt:
		member := tableMember(n.RemoveType)
		records := w.head
		if tableObject(n.RemoveType) {
			records = w.base
		}
		if tableObject(n.RemoveType) || member {
			for _, target := range n.Objects {
				if err := w.check(objectRelation(target, member), records, false); err != nil {
					return err
				}
			}
		}
	case *pg.CommentStmt:
		if tableObject(n.Objtype) || tableMember(n.Objtype) {
			return w.check(objectRelation(n.Object, tableMember(n.Objtype)), w.head, false)
		}
	case *pg.FuncCall:
		return w.call(n)
	case *pg.ExecuteStmt, *pg.CallStmt, *pg.DoStmt:
		return fmt.Errorf("cannot read the body executed by %T", n)
	}
	return nil
}

func (w *writeReader) call(fn *pg.FuncCall) error {
	name, ok := sqltree.CallName(fn)
	if !ok {
		return fmt.Errorf("unreadable SQL function name")
	}
	if name.MayBePublic() {
		if writes, known := w.functions[name.Name]; known {
			for _, table := range writes {
				if err := w.check(relation{schema: "public", name: table}, w.head, false); err != nil {
					return err
				}
			}
			return nil
		}
	}
	if !name.IsBuiltin() {
		return fmt.Errorf("unresolved SQL function %s", name)
	}
	return nil
}

func tableObject(kind pg.ObjectType) bool {
	switch kind {
	case pg.ObjectType_OBJECT_TABLE, pg.ObjectType_OBJECT_FOREIGN_TABLE,
		pg.ObjectType_OBJECT_VIEW, pg.ObjectType_OBJECT_MATVIEW:
		return true
	}
	return false
}

func tableMember(kind pg.ObjectType) bool {
	switch kind {
	case pg.ObjectType_OBJECT_COLUMN, pg.ObjectType_OBJECT_POLICY,
		pg.ObjectType_OBJECT_RULE, pg.ObjectType_OBJECT_TRIGGER,
		pg.ObjectType_OBJECT_TABCONSTRAINT:
		return true
	}
	return false
}

func objectRelation(node *pg.Node, member bool) relation {
	parts := node.GetList().GetItems()
	if member && len(parts) > 0 {
		parts = parts[:len(parts)-1]
	}
	rel := relation{schema: "public"}
	switch len(parts) {
	case 3:
		rel.catalog = parts[0].GetString_().GetSval()
		parts = parts[1:]
		fallthrough
	case 2:
		rel.schema = parts[0].GetString_().GetSval()
		parts = parts[1:]
		fallthrough
	case 1:
		rel.name = parts[0].GetString_().GetSval()
	}
	return rel
}

func (w *writeReader) readBody(stmt *pg.Node, source string) error {
	var language, body string
	var hasBody bool
	if fn := stmt.GetCreateFunctionStmt(); fn != nil {
		if fn.SqlBody != nil { // SQL-standard BEGIN ATOMIC or RETURN.
			return w.walk(fn.SqlBody.ProtoReflect())
		}
		language, body, hasBody = sqltree.FunctionBody(fn)
	} else {
		language = "plpgsql" // DO without a language uses PL/pgSQL.
		for _, option := range stmt.GetDoStmt().Args {
			if opt := option.GetDefElem(); opt.GetDefname() == "language" {
				language = opt.Arg.GetString_().GetSval()
			}
		}
	}
	switch language {
	case "sql":
		if !hasBody {
			return fmt.Errorf("expected a quoted SQL function body")
		}
		return w.readSQL(body)
	case "plpgsql":
		function, err := sqltree.ParsePLpgSQLFunction(source)
		if errors.Is(err, sqltree.ErrPLpgSQLFunction) {
			return fmt.Errorf("expected one PL/pgSQL body")
		}
		if err != nil {
			return err
		}
		return w.walkPLpgSQL(function)
	default:
		return fmt.Errorf("cannot read language %q", language)
	}
}

func (w *writeReader) walkPLpgSQL(node any) error {
	switch n := node.(type) {
	case []any:
		for _, value := range n {
			if err := w.walkPLpgSQL(value); err != nil {
				return err
			}
		}
	case map[string]any:
		for key, value := range n {
			switch key {
			case "PLpgSQL_stmt_dynexecute", "PLpgSQL_stmt_dynfors":
				return fmt.Errorf("dynamic EXECUTE has no statically readable SQL body")
			case "dynquery": // OPEN or RETURN QUERY EXECUTE.
				return fmt.Errorf("dynamic query has no statically readable SQL body")
			case "PLpgSQL_expr":
				expr, _ := value.(map[string]any)
				sql, ok := expr["query"].(string)
				if !ok {
					return fmt.Errorf("PL/pgSQL expression has no SQL text")
				}
				switch expr["parseMode"] {
				case sqltree.ParseStatement:
				case sqltree.ParseExpression:
					sql = "SELECT " + sql
				case sqltree.ParseAssignment1, sqltree.ParseAssignment2, sqltree.ParseAssignment3:
					left, right, err := sqltree.AssignmentParts(sql)
					if err != nil {
						return err
					}
					sql = "SELECT " + left + ", " + right
				default:
					return fmt.Errorf("unknown PL/pgSQL parse mode %v", expr["parseMode"])
				}
				if err := w.readSQL(sql); err != nil {
					return err
				}
			default:
				if err := w.walkPLpgSQL(value); err != nil {
					return err
				}
			}
		}
	}
	return nil
}
