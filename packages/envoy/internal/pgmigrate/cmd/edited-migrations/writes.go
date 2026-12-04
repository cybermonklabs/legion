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
	owner                        string
	base, head                   map[string]tables.Record
	functions                    map[string][]string
	baseFunctions, headFunctions map[string]string
	created                      map[relation]bool
	createdFunctions             map[relation]bool
	history, objects             objectTables
}

func (w *writeReader) check(rel relation, records map[string]tables.Record, creates bool) error {
	if rel.name == "" {
		return fmt.Errorf("cannot read the statement's table target")
	}
	if owner := w.tableOwner(rel, records); owner != "" {
		return w.checkOwner("write or alter", "table", rel, owner)
	}
	if creates {
		if w.created == nil {
			w.created = map[relation]bool{}
		}
		w.created[rel] = true
		return nil
	}
	return fmt.Errorf("table %q has no owner record and is not created by this migration", rel)
}

func (w *writeReader) tableOwner(rel relation, records map[string]tables.Record) string {
	if owner := recordOwner(rel, records); owner != "" {
		return owner
	}
	if w.created[rel] {
		return w.owner
	}
	return ""
}

func recordOwner(rel relation, records map[string]tables.Record) string {
	if rel.catalog == "" && rel.schema == "public" {
		return records[rel.name].Owner
	}
	return ""
}

func (w *writeReader) checkOwner(action, kind string, object relation, owner string) error {
	if owner == "" || object.name == "" {
		return fmt.Errorf("cannot attribute %s %s %q to one owner", action, kind, object)
	}
	if owner != w.owner {
		return fmt.Errorf("owner %q cannot %s %s %q, owned by %q; put it in a migration of its own whose `-- owner:` line names %s", w.owner, action, kind, object, owner, owner)
	}
	return nil
}

func (w *writeReader) tableChange(action, kind string, object, table relation) error {
	return w.checkTableOwner(action, kind, object, table, w.tableOwner(table, w.head))
}

func (w *writeReader) checkTableOwner(action, kind string, object, table relation, owner string) error {
	err := w.checkOwner(action, kind, object, owner)
	if err != nil && table.name != "" && object != table {
		return fmt.Errorf("%w (on table %q)", err, table)
	}
	return err
}

func objectKind(kind pg.ObjectType) string {
	switch kind {
	case indexObject:
		return "index"
	case sequenceObject:
		return "sequence"
	case pg.ObjectType_OBJECT_MATVIEW:
		return "materialized view"
	default:
		return "table"
	}
}

func (w *writeReader) objectChange(action string, kind pg.ObjectType, object relation) error {
	key := tableObjectName{kind, object}
	table, historical := w.history[key]
	if historical {
		owner := recordOwner(table, w.head)
		if owner == "" {
			owner = recordOwner(table, w.base)
		}
		if err := w.checkOwner(action, objectKind(kind), object, owner); err != nil {
			return err
		}
	}
	if local, known := w.objects[key]; known {
		if historical {
			if local == table {
				return nil
			}
			return w.checkOwner(action, objectKind(kind), object, "")
		}
		return w.tableChange(action, objectKind(kind), object, local)
	}
	if historical {
		return nil
	}
	return w.checkOwner(action, objectKind(kind), object, "")
}

func (w *writeReader) functionOwner(name relation) string {
	if name.catalog == "" && name.schema == "public" {
		if owner := w.baseFunctions[name.name]; owner != "" {
			return owner
		}
		if owner := w.headFunctions[name.name]; owner != "" {
			return owner
		}
	}
	if w.createdFunctions[name] {
		return w.owner
	}
	return ""
}

func (w *writeReader) triggerChange(action string, trigger, table, function relation, records map[string]tables.Record) error {
	owner := w.tableOwner(table, records)
	if owner == w.owner || w.functionOwner(function) == w.owner {
		return nil
	}
	return w.checkTableOwner(action, "trigger", trigger, table, owner)
}

func (w *writeReader) dropTrigger(target *pg.Node) error {
	table, trigger := memberTarget(target)
	var function relation
	records := w.base
	if table.catalog == "" && table.schema == "public" {
		if _, ok := records[table.name]; !ok {
			records = w.head
		}
		record := records[table.name]
		for _, t := range record.Triggers {
			if t.Name == trigger.name {
				function = relation{schema: "public", name: t.Function}
				break
			}
		}
	}
	return w.triggerChange("drop", trigger, table, function, records)
}

func (w *writeReader) write(rel *pg.RangeVar) error {
	return w.check(relationOf(rel), w.head, false)
}

func (w *writeReader) readSQL(sql string) error {
	parsed, err := pgquery.Parse(sql)
	if err != nil {
		return fmt.Errorf("parse SQL: %w", err)
	}
	return w.readParsedSQL(sql, parsed)
}

func (w *writeReader) readParsedSQL(sql string, parsed *pg.ParseResult) error {
	for _, stmt := range parsed.Stmts {
		if fn := stmt.Stmt.GetCreateFunctionStmt(); fn != nil {
			if err := w.checkNode(fn); err != nil {
				return err
			}
		}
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
		if n.Objtype == indexObject {
			if err := w.objectChange("alter", indexObject, relationOf(n.Relation)); err != nil {
				return err
			}
		} else if n.Objtype != pg.ObjectType_OBJECT_TYPE {
			for _, cmd := range n.Cmds {
				switch cmd.GetAlterTableCmd().GetSubtype() {
				case pg.AlterTableType_AT_EnableRowSecurity, pg.AlterTableType_AT_DisableRowSecurity,
					pg.AlterTableType_AT_ForceRowSecurity, pg.AlterTableType_AT_NoForceRowSecurity:
					table := relationOf(n.Relation)
					if err := w.tableChange("alter row-level security on", "table", table, table); err != nil {
						return err
					}
				}
			}
			if err := w.write(n.Relation); err != nil {
				return err
			}
		}
		for _, cmd := range n.Cmds {
			if part := cmd.GetAlterTableCmd().GetDef().GetPartitionCmd(); part != nil {
				if n.Objtype == indexObject {
					if err := w.objectChange("attach partition to", indexObject, relationOf(part.Name)); err != nil {
						return err
					}
				} else if err := w.write(part.Name); err != nil {
					return err
				}
			}
		}
	case *pg.IndexStmt:
		table := relationOf(n.Relation)
		index := relation{catalog: table.catalog, schema: table.schema, name: n.Idxname}
		if index.name == "" {
			return w.tableChange("create index on", "table", table, table)
		}
		if err := w.tableChange("create", "index", index, table); err != nil {
			return err
		}
		if n.IfNotExists {
			if _, known := w.history[tableObjectName{indexObject, index}]; known {
				return w.objectChange("create", indexObject, index)
			}
		}
	case *pg.CreateSeqStmt:
		return w.objectChange("create", sequenceObject, relationOf(n.Sequence))
	case *pg.AlterSeqStmt:
		name := relationOf(n.Sequence)
		if err := w.objectChange("alter", sequenceObject, name); err != nil {
			return err
		}
		if table := ownedBy(n.Options); table.name != "" {
			return w.tableChange("alter ownership of", "sequence", name, table)
		}
	case *pg.CreateFunctionStmt:
		name := qualifiedName(n.Funcname)
		owner := w.functionOwner(name)
		if owner == "" {
			if w.createdFunctions == nil {
				w.createdFunctions = make(map[relation]bool)
			}
			w.createdFunctions[name] = true
			owner = w.owner
		}
		action := "create"
		if n.Replace {
			action = "create or replace"
		}
		return w.checkOwner(action, "function", name, owner)
	case *pg.AlterFunctionStmt:
		return w.functionChange("alter", n.Func)
	case *pg.CreateTrigStmt:
		return w.triggerChange("create", relation{name: n.Trigname}, relationOf(n.Relation), qualifiedName(n.Funcname), w.head)
	case *pg.RuleStmt:
		return w.write(n.Relation)
	case *pg.CreatePolicyStmt:
		return w.tableChange("create", "policy", relation{name: n.PolicyName}, relationOf(n.Table))
	case *pg.AlterPolicyStmt:
		return w.tableChange("alter", "policy", relation{name: n.PolicyName}, relationOf(n.Table))
	case *pg.RefreshMatViewStmt:
		return w.write(n.Relation)
	case *pg.GrantStmt:
		return w.grant(n)
	case *pg.AlterTableMoveAllStmt:
		return fmt.Errorf("cannot attribute ALTER %s ALL IN TABLESPACE %q to one owner", objectKind(n.Objtype), n.OrigTablespacename)
	case *pg.ReindexStmt:
		name := relationOf(n.Relation)
		switch n.Kind {
		case pg.ReindexObjectType_REINDEX_OBJECT_INDEX:
			return w.objectChange("reindex", indexObject, name)
		case pg.ReindexObjectType_REINDEX_OBJECT_TABLE:
			return w.tableChange("reindex", "table", name, name)
		default:
			return fmt.Errorf("cannot attribute REINDEX of %q to one owner", n.Name)
		}
	case *pg.ClusterStmt:
		table := relationOf(n.Relation)
		return w.tableChange("cluster", "table", table, table)
	case *pg.RenameStmt:
		if n.RenameType == indexObject || n.RenameType == sequenceObject {
			return w.objectChange("rename", n.RenameType, relationOf(n.Relation))
		}
		if functionObject(n.RenameType) {
			return w.namedChange("rename", n.RenameType, n.Object)
		}
		if n.RenameType == pg.ObjectType_OBJECT_POLICY {
			return w.tableChange("rename", "policy", relation{name: n.Subname}, relationOf(n.Relation))
		}
		if n.Relation != nil && n.RelationType != pg.ObjectType_OBJECT_TYPE {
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
		return w.alterObject("set schema of", n.ObjectType, n.Relation, n.Object)
	case *pg.AlterOwnerStmt:
		return w.alterObject("alter owner of", n.ObjectType, n.Relation, n.Object)
	case *pg.AlterObjectDependsStmt:
		return w.alterObject("alter extension dependency of", n.ObjectType, n.Relation, n.Object)
	case *pg.AlterExtensionContentsStmt:
		return w.namedChange("alter extension membership of", n.Objtype, n.Object)
	case *pg.DropStmt:
		for _, target := range n.Objects {
			var err error
			switch {
			case tableObject(n.RemoveType):
				err = w.check(objectRelation(target, false), w.base, false)
			case n.RemoveType == pg.ObjectType_OBJECT_TRIGGER:
				err = w.dropTrigger(target)
			default:
				err = w.namedChange("drop", n.RemoveType, target)
			}
			if err != nil {
				return err
			}
		}
	case *pg.CommentStmt:
		return w.namedChange("comment on", n.Objtype, n.Object)
	case *pg.SecLabelStmt:
		return w.namedChange("set security label on", n.Objtype, n.Object)
	case *pg.FuncCall:
		return w.call(n)
	case *pg.ExecuteStmt, *pg.CallStmt, *pg.DoStmt:
		return fmt.Errorf("cannot read the body executed by %T", n)
	}
	return nil
}

func (w *writeReader) alterObject(action string, kind pg.ObjectType, target *pg.RangeVar, object *pg.Node) error {
	if target != nil {
		name := relationOf(target)
		switch {
		case kind == indexObject || kind == sequenceObject:
			return w.objectChange(action, kind, name)
		case tableObject(kind):
			return w.tableChange(action, "table", name, name)
		}
	}
	return w.namedChange(action, kind, object)
}

func (w *writeReader) namedChange(action string, kind pg.ObjectType, target *pg.Node) error {
	switch {
	case kind == indexObject || kind == sequenceObject:
		return w.objectChange(action, kind, objectRelation(target, false))
	case functionObject(kind):
		return w.functionChange(action, target.GetObjectWithArgs())
	case tableObject(kind):
		name := objectRelation(target, false)
		return w.tableChange(action, "table", name, name)
	case kind == pg.ObjectType_OBJECT_POLICY:
		table, policy := memberTarget(target)
		return w.tableChange(action, "policy", policy, table)
	case tableMember(kind):
		table := objectRelation(target, true)
		return w.tableChange(action, "table", table, table)
	}
	return nil
}

func (w *writeReader) functionChange(action string, target *pg.ObjectWithArgs) error {
	name := qualifiedName(target.GetObjname())
	return w.checkOwner(action, "function", name, w.functionOwner(name))
}

func (w *writeReader) grant(n *pg.GrantStmt) error {
	kind := n.Objtype
	if !tableObject(kind) && kind != sequenceObject && !functionObject(kind) {
		return nil
	}
	action := "grant on"
	if !n.IsGrant {
		action = "revoke on"
	}
	for _, target := range n.Objects {
		if n.Targtype != pg.GrantTargetType_ACL_TARGET_OBJECT {
			return fmt.Errorf("cannot attribute %s all objects in schema %q to one owner", action, target.GetString_().GetSval())
		}
		if rel := target.GetRangeVar(); rel != nil {
			if err := w.alterObject(action, kind, rel, nil); err != nil {
				return err
			}
		} else if err := w.namedChange(action, kind, target); err != nil {
			return err
		}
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
	if name.Name == "setval" && (name.Schema == "" || name.Schema == "pg_catalog") {
		return w.setSequence(fn)
	}
	if !name.IsBuiltin() {
		return fmt.Errorf("unresolved SQL function %s", name)
	}
	return nil
}

func (w *writeReader) setSequence(fn *pg.FuncCall) error {
	if len(fn.Args) > 0 {
		arg := fn.Args[0]
		if cast := arg.GetTypeCast(); cast != nil {
			arg = cast.Arg
		}
		if value := arg.GetAConst().GetSval(); value != nil {
			parsed, err := pgquery.Parse("ALTER SEQUENCE " + value.Sval + " RESTART")
			if err == nil && len(parsed.Stmts) == 1 {
				seq := parsed.Stmts[0].Stmt.GetAlterSeqStmt()
				if seq != nil && len(seq.Options) == 1 && seq.Options[0].GetDefElem().GetDefname() == "restart" {
					return w.objectChange("setval on", sequenceObject, relationOf(seq.Sequence))
				}
			}
		}
	}
	return fmt.Errorf("cannot attribute setval sequence argument to one owner")
}

func functionObject(kind pg.ObjectType) bool {
	switch kind {
	case pg.ObjectType_OBJECT_FUNCTION, pg.ObjectType_OBJECT_PROCEDURE, pg.ObjectType_OBJECT_ROUTINE:
		return true
	}
	return false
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
	return qualifiedName(parts)
}

func memberTarget(node *pg.Node) (relation, relation) {
	parts := node.GetList().GetItems()
	if len(parts) == 0 {
		return relation{}, relation{}
	}
	return qualifiedName(parts[:len(parts)-1]), relation{name: parts[len(parts)-1].GetString_().GetSval()}
}

func qualifiedName(parts []*pg.Node) relation {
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
