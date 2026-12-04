// Package sqltree contains the PostgreSQL parse tree operations used by the SQL checks.
package sqltree

import (
	"strings"

	pg "github.com/pganalyze/pg_query_go/v6"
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

// MayBePublic reports whether Dispatch's public functions can resolve this name.
func (n FunctionName) MayBePublic() bool { return n.Schema == "" || n.Schema == "public" }

// CallKind distinguishes recorded functions, builtins and the two unreadable cases.
type CallKind uint8

const (
	CallUnreadable CallKind = iota
	CallUnresolved
	CallRecorded
	CallBuiltin
)

// ResolveCall looks up a public or unqualified name in the owner functions' write
// map before consulting the builtin inventory. A recorded function may write no tables.
func ResolveCall(fn *pg.FuncCall, functions map[string][]string) (FunctionName, []string, CallKind, Builtin) {
	name, ok := CallName(fn)
	if !ok {
		return name, nil, CallUnreadable, Builtin{}
	}
	if name.MayBePublic() {
		if writes, known := functions[name.Name]; known {
			return name, writes, CallRecorded, Builtin{}
		}
	}
	kind, builtin := ResolveNamedCall(name, false, LookupBuiltin)
	return name, nil, kind, builtin
}

// ResolveNamedCall resolves a name already extracted from SQL, with the
// caller's function inventory and built-in catalog.
func ResolveNamedCall(name FunctionName, recorded bool, lookup func(FunctionName) (Builtin, bool)) (CallKind, Builtin) {
	if recorded && name.MayBePublic() {
		return CallRecorded, Builtin{}
	}
	if builtin, ok := lookup(name); ok {
		return CallBuiltin, builtin
	}
	return CallUnresolved, Builtin{}
}
