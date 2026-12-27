// Package sqltree contains the PostgreSQL parse tree operations used by the SQL checks.
package sqltree

import (
	"fmt"
	"strings"

	pg "github.com/pganalyze/pg_query_go/v6"
	pgquery "github.com/wasilibs/go-pgquery"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
)

// RelationName omits the public schema unless the name also specifies a catalog.
func RelationName(rel *pg.RangeVar) string {
	if rel.Catalogname != "" {
		return rel.Catalogname + "." + rel.Schemaname + "." + rel.Relname
	}
	if rel.Schemaname != "" && rel.Schemaname != "public" {
		return rel.Schemaname + "." + rel.Relname
	}
	return rel.Relname
}

const TruncateCascade = "TRUNCATE CASCADE has no statically readable write targets"

// WriteTargets returns the explicit targets of DML, COPY FROM and TRUNCATE, in
// statement order. A nil element is a missing target; other statement types
// have none. The second result is false if TRUNCATE CASCADE can write more tables.
func WriteTargets(node proto.Message) ([]*pg.RangeVar, bool) {
	switch n := node.(type) {
	case *pg.InsertStmt:
		return []*pg.RangeVar{n.Relation}, true
	case *pg.UpdateStmt:
		return []*pg.RangeVar{n.Relation}, true
	case *pg.DeleteStmt:
		return []*pg.RangeVar{n.Relation}, true
	case *pg.MergeStmt:
		return []*pg.RangeVar{n.Relation}, true
	case *pg.CopyStmt:
		if n.IsFrom {
			return []*pg.RangeVar{n.Relation}, true
		}
	case *pg.TruncateStmt:
		targets := make([]*pg.RangeVar, len(n.Relations))
		for i, target := range n.Relations {
			targets[i] = target.GetRangeVar()
		}
		return targets, n.Behavior != pg.DropBehavior_DROP_CASCADE
	}
	return nil, true
}

// CheckDropBehavior refuses PostgreSQL's cascading drop behavior, not foreign-key actions.
func CheckDropBehavior(tree protoreflect.Message) error {
	field := tree.Descriptor().Fields().ByName("behavior")
	if field != nil && field.Kind() == protoreflect.EnumKind &&
		field.Enum().FullName() == pg.DropBehavior_DROP_CASCADE.Descriptor().FullName() &&
		tree.Get(field).Enum() == pg.DropBehavior_DROP_CASCADE.Number() {
		return fmt.Errorf("a drop with cascade is not allowed: name each object")
	}
	return nil
}

// Walk visits each populated message, including nested statements and expressions.
func Walk(tree protoreflect.Message, visit func(protoreflect.Message) error) error {
	if err := visit(tree); err != nil {
		return err
	}
	return WalkChildren(tree, "", func(child protoreflect.Message) error { return Walk(child, visit) })
}

// StatementKind identifies statement messages while walking queries and expressions.
func StatementKind(node proto.Message) string {
	name := string(node.ProtoReflect().Descriptor().Name())
	if name != "RawStmt" && strings.HasSuffix(name, "Stmt") {
		return name
	}
	return ""
}

// IsStoredStatement reports whether a statement has a rule in stored SQL bodies.
func IsStoredStatement(node proto.Message) bool {
	switch node.(type) {
	case *pg.SelectStmt, *pg.ReturnStmt, *pg.VariableSetStmt, *pg.VariableShowStmt,
		*pg.NotifyStmt, *pg.LockStmt, *pg.InsertStmt, *pg.UpdateStmt, *pg.DeleteStmt,
		*pg.MergeStmt, *pg.CopyStmt, *pg.TruncateStmt:
		return true
	}
	return false
}

// CheckStoredStatement refuses unruled statement kinds, not expression nodes.
func CheckStoredStatement(node proto.Message) error {
	if stmt, ok := node.(*pg.SelectStmt); ok && stmt.IntoClause != nil {
		return fmt.Errorf("SELECT INTO has no rule in a stored body")
	}
	if kind := StatementKind(node); kind != "" && !IsStoredStatement(node) {
		return fmt.Errorf("statement kind %s has no rule in a stored body", kind)
	}
	return nil
}

// WalkChildren visits only the immediate populated messages. skip is an optional
// field name whose traversal the caller handles separately (such as a WITH clause).
func WalkChildren(tree protoreflect.Message, skip protoreflect.Name, visit func(protoreflect.Message) error) error {
	var err error
	tree.Range(func(field protoreflect.FieldDescriptor, value protoreflect.Value) bool {
		if field.Message() == nil || field.Name() == skip {
			return true
		}
		if field.IsList() {
			list := value.List()
			for i := range list.Len() {
				if err = visit(list.Get(i).Message()); err != nil {
					return false
				}
			}
		} else {
			err = visit(value.Message())
		}
		return err == nil
	})
	return err
}

// FunctionName is a caller's unqualified or schema-qualified SQL name.
type FunctionName struct{ Schema, Name string }

// CallName splits the function's name without resolving overloads or search path.
func CallName(fn *pg.FuncCall) (FunctionName, bool) {
	var name FunctionName
	switch len(fn.Funcname) {
	case 1:
		name.Name = fn.Funcname[0].GetString_().GetSval()
		return name, name.Name != ""
	case 2:
		name.Schema = fn.Funcname[0].GetString_().GetSval()
		name.Name = fn.Funcname[1].GetString_().GetSval()
		return name, name.Schema != "" && name.Name != ""
	}
	return name, false
}

func (n FunctionName) String() string {
	if n.Schema == "" {
		return n.Name
	}
	return n.Schema + "." + n.Name
}

// ResolveFunction finds the caller's public function that a call of name runs. A call of any other
// name is of a function of PostgreSQL's own, which writes no table but where ObjectCall names its
// index or sequence. PostgreSQL searches pg_catalog first, so such a name is never the public one.
func ResolveFunction[T any](name FunctionName, public map[string]T) (T, bool) {
	if name.Schema != "" && name.Schema != "public" || ObjectCall(name) != pg.ObjectType_OBJECT_TYPE_UNDEFINED {
		var none T
		return none, false
	}
	fn, ok := public[name.Name]
	return fn, ok
}

// ReadsText reports a function of PostgreSQL that runs SQL from its argument, or reads the tables
// that its argument names.
func ReadsText(name string) bool {
	if name == "ts_stat" || name == "ts_rewrite" || strings.HasPrefix(name, "dblink") {
		return true
	}
	for _, source := range []string{"query", "cursor", "table", "schema", "database"} {
		if strings.HasPrefix(name, source+"_to_xml") {
			return true
		}
	}
	return false
}

// ObjectCall is the kind of the one index or sequence that a function of PostgreSQL's own writes.
func ObjectCall(name FunctionName) pg.ObjectType {
	if name.Schema != "" && name.Schema != "pg_catalog" {
		return pg.ObjectType_OBJECT_TYPE_UNDEFINED
	}
	switch name.Name {
	case "nextval", "setval":
		return pg.ObjectType_OBJECT_SEQUENCE
	case "brin_summarize_new_values", "brin_desummarize_range", "gin_clean_pending_list":
		return pg.ObjectType_OBJECT_INDEX
	}
	return pg.ObjectType_OBJECT_TYPE_UNDEFINED
}

// RelationArgument reads a static regclass name, not a computed string or OID.
func RelationArgument(fn *pg.FuncCall) *pg.RangeVar {
	if len(fn.Args) == 0 {
		return nil
	}
	arg := fn.Args[0]
	if cast := arg.GetTypeCast(); cast != nil {
		arg = cast.Arg
	}
	value := arg.GetAConst().GetSval()
	if value == nil {
		return nil
	}
	parsed, err := pgquery.Parse("ALTER SEQUENCE " + value.Sval + " RESTART")
	if err != nil || len(parsed.Stmts) != 1 {
		return nil
	}
	seq := parsed.Stmts[0].Stmt.GetAlterSeqStmt()
	if seq == nil || len(seq.Options) != 1 || seq.Options[0].GetDefElem().GetDefname() != "restart" {
		return nil
	}
	return seq.Sequence
}
