package main

import (
	"encoding/json"
	"fmt"

	pg "github.com/pganalyze/pg_query_go/v6"
	"github.com/sjawhar/envoy/internal/dispatch/tables"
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
	if r.catalog != "" {
		return r.catalog + "." + r.schema + "." + r.name
	}
	if r.schema != "public" {
		return r.schema + "." + r.name
	}
	return r.name
}

type writeReader struct {
	owner   string
	records map[string]tables.Record
	created map[relation]bool
}

func (w *writeReader) check(rel relation, creates bool) error {
	if rel.name == "" {
		return fmt.Errorf("cannot read the statement's table target")
	}
	if rel.catalog == "" && rel.schema == "public" {
		if record, ok := w.records[rel.name]; ok {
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
	return w.check(relationOf(rel), false)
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
	if err := w.checkNode(tree.Interface()); err != nil {
		return err
	}
	var err error
	tree.Range(func(field protoreflect.FieldDescriptor, value protoreflect.Value) bool {
		if field.Message() == nil {
			return true
		}
		if field.IsList() {
			list := value.List()
			for i := range list.Len() {
				if err = w.walk(list.Get(i).Message()); err != nil {
					return false
				}
			}
		} else {
			err = w.walk(value.Message())
		}
		return err == nil
	})
	return err
}

func (w *writeReader) checkNode(node protoreflect.ProtoMessage) error {
	switch n := node.(type) {
	case *pg.InsertStmt:
		return w.write(n.Relation)
	case *pg.UpdateStmt:
		return w.write(n.Relation)
	case *pg.DeleteStmt:
		return w.write(n.Relation)
	case *pg.MergeStmt:
		return w.write(n.Relation)
	case *pg.CopyStmt:
		if n.IsFrom {
			return w.write(n.Relation)
		}
	case *pg.TruncateStmt:
		for _, target := range n.Relations {
			if err := w.write(target.GetRangeVar()); err != nil {
				return err
			}
		}
	case *pg.CreateStmt:
		if n.Partbound != nil { // CREATE TABLE ... PARTITION OF changes its parent too.
			for _, parent := range n.InhRelations {
				if err := w.write(parent.GetRangeVar()); err != nil {
					return err
				}
			}
		}
		return w.check(relationOf(n.Relation), true)
	case *pg.IntoClause:
		return w.check(relationOf(n.Rel), true)
	case *pg.ViewStmt:
		return w.check(relationOf(n.View), !n.Replace)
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
			if err := w.write(n.Relation); err != nil {
				return err
			}
			if tableObject(n.RenameType) {
				rel := relationOf(n.Relation)
				rel.name = n.Newname
				return w.check(rel, true)
			}
		}
	case *pg.AlterObjectSchemaStmt:
		if tableObject(n.ObjectType) {
			if err := w.write(n.Relation); err != nil {
				return err
			}
			rel := relationOf(n.Relation)
			rel.schema = n.Newschema
			return w.check(rel, true)
		}
	case *pg.DropStmt:
		if tableObject(n.RemoveType) || tableMember(n.RemoveType) {
			for _, target := range n.Objects {
				if err := w.writeObject(target, tableMember(n.RemoveType)); err != nil {
					return err
				}
			}
		}
	case *pg.CommentStmt:
		if tableObject(n.Objtype) || tableMember(n.Objtype) {
			return w.writeObject(n.Object, tableMember(n.Objtype))
		}
	case *pg.ExecuteStmt, *pg.CallStmt, *pg.DoStmt:
		return fmt.Errorf("cannot read the body executed by %T", n)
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

func (w *writeReader) writeObject(node *pg.Node, member bool) error {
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
	return w.check(rel, false)
}

func (w *writeReader) readBody(stmt *pg.Node, source string) error {
	var language, body string
	var hasBody bool
	if fn := stmt.GetCreateFunctionStmt(); fn != nil {
		if fn.SqlBody != nil { // SQL-standard BEGIN ATOMIC or RETURN.
			return w.walk(fn.SqlBody.ProtoReflect())
		}
		language = "sql"
		for _, option := range fn.Options {
			opt := option.GetDefElem()
			switch opt.GetDefname() {
			case "language":
				language = opt.Arg.GetString_().GetSval()
			case "as":
				items := opt.Arg.GetList().GetItems()
				if len(items) == 1 {
					body = items[0].GetString_().GetSval()
					hasBody = items[0].GetString_() != nil
				}
			}
		}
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
		parsed, err := pgquery.ParsePlPgSqlToJSON(source)
		if err != nil {
			return err
		}
		var tree []struct {
			Function map[string]any `json:"PLpgSQL_function"`
		}
		if err := json.Unmarshal([]byte(parsed), &tree); err != nil {
			return err
		}
		if len(tree) != 1 || len(tree[0].Function) == 0 {
			return fmt.Errorf("expected one PL/pgSQL body")
		}
		return w.walkPLpgSQL(tree[0].Function)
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
				case float64(0): // RAW_PARSE_DEFAULT: a SQL statement, including DML.
					if err := w.readSQL(sql); err != nil {
						return err
					}
				case float64(2), float64(3), float64(4), float64(5):
					// Expression and assignment modes cannot contain direct write statements.
				default:
					return fmt.Errorf("unknown PL/pgSQL parse mode %v", expr["parseMode"])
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
