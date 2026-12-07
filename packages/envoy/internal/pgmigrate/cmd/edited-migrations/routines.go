package main

import (
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"
	pg "github.com/pganalyze/pg_query_go/v6"
	"github.com/sjawhar/envoy/internal/dispatch/tables/catalogstore"
	"github.com/sjawhar/envoy/internal/dispatch/tables/sqltree"
	pgquery "github.com/wasilibs/go-pgquery"
	"google.golang.org/protobuf/reflect/protoreflect"
)

// typeText is arg as to_regprocedure reads an argument type: its qualified name and its array
// bounds, without its typmods, which a function's identity does not hold. It is "" for a type the
// statement names through a column (%TYPE).
func typeText(arg *pg.TypeName) string {
	if arg.GetPctType() {
		return ""
	}
	var parts []string
	for _, part := range arg.GetNames() {
		parts = append(parts, part.GetString_().GetSval())
	}
	if len(parts) == 0 {
		return ""
	}
	return pgx.Identifier(parts).Sanitize() + strings.Repeat("[]", len(arg.GetArrayBounds()))
}

// createArguments returns the input argument types of the function that fn creates.
func createArguments(fn *pg.CreateFunctionStmt) []string {
	args := []string{}
	for _, node := range fn.Parameters {
		arg := node.GetFunctionParameter()
		switch arg.GetMode() {
		case pg.FunctionParameterMode_FUNC_PARAM_OUT, pg.FunctionParameterMode_FUNC_PARAM_TABLE:
			continue
		}
		args = append(args, typeText(arg.GetArgType()))
	}
	return args
}

// argumentTypes returns the input argument types of the function that target names, or nil where it
// names none, or names one through a column.
func argumentTypes(target *pg.ObjectWithArgs) *[]string {
	if target.GetArgsUnspecified() {
		return nil
	}
	args := []string{}
	for _, arg := range target.GetObjargs() {
		text := typeText(arg.GetTypeName())
		if text == "" {
			return nil
		}
		args = append(args, text)
	}
	return &args
}

// functionRename returns the function that a rename of a function names, its new name, and the input
// argument types that the statement names.
func functionRename(n *pg.RenameStmt) (from, to relation, args *[]string) {
	target := n.Object.GetObjectWithArgs()
	from = qualifiedName(target.GetObjname())
	return from, inSchema(from, n.Newname), argumentTypes(target)
}

// functionMove returns the function that a schema change of a function names, its new name, and the
// input argument types that the statement names.
func functionMove(n *pg.AlterObjectSchemaStmt) (from, to relation, args *[]string) {
	target := n.Object.GetObjectWithArgs()
	from = qualifiedName(target.GetObjname())
	to = from
	to.schema = n.Newschema
	return from, to, argumentTypes(target)
}

// addDefinedFunctions adds to defined the name of each public function that a statement of sql, or
// of a DO block in it, creates or replaces, renames a function to or moves into public.
func addDefinedFunctions(defined map[string]bool, parsed *pg.ParseResult, sql string) {
	for _, stmt := range parsed.Stmts {
		var name relation
		switch n := stmt.Stmt.Node.(type) {
		case *pg.Node_CreateFunctionStmt:
			name = qualifiedName(n.CreateFunctionStmt.Funcname)
		case *pg.Node_RenameStmt:
			if functionObject(n.RenameStmt.RenameType) {
				_, name, _ = functionRename(n.RenameStmt)
			}
		case *pg.Node_AlterObjectSchemaStmt:
			if functionObject(n.AlterObjectSchemaStmt.ObjectType) {
				_, name, _ = functionMove(n.AlterObjectSchemaStmt)
			}
		case *pg.Node_DoStmt:
			// A block that cannot be read is refused in its own migration, unless the pull request
			// admits that migration.
			_ = catalogstore.WalkBody(stmt.Stmt, statementSource(stmt, sql), func(body string) error {
				if tree, err := pgquery.Parse(body); err == nil {
					addDefinedFunctions(defined, tree, body)
				}
				return nil
			}, func(protoreflect.Message) error { return nil })
		}
		if name.catalog == "" && (name.schema == "" || name.schema == "public") && name.name != "" {
			defined[name.name] = true
		}
	}
}

// deferredCall is a call of a body the file stores, which the end of the file reads (checkDeferred):
// under the search_path the body's function sets, where it sets one.
type deferredCall struct {
	name       sqltree.FunctionName
	searchPath string
}

func (w *writeReader) deferCall(name sqltree.FunctionName) {
	w.deferredCalls = append(w.deferredCalls, deferredCall{name: name, searchPath: w.bodyPath})
}

// checkDeferred reads each call of a body the file stores, once the file's statements have run. A
// call of a public function that an added file after this one defines is refused: when the stored
// body runs, the call may reach that later body, which the check cannot read here.
func (w *writeReader) checkDeferred() error {
	for _, call := range w.deferredCalls {
		if call.name.MayBePublic() && w.later[call.name.Name] {
			return fmt.Errorf("cannot read the effects of function %s: an added migration of this pull request defines it", call.name)
		}
		read := func() error {
			routines, err := w.catalog.functions(call.name)
			if err != nil {
				return err
			}
			if len(routines) > 0 {
				return w.readRoutines(call.name, routines, true)
			}
			if builtin, ok := sqltree.LookupBuiltin(call.name); ok {
				_, err := sqltree.BuiltinCallRule(builtin)
				return err
			}
			return fmt.Errorf("unresolved SQL function %s", call.name)
		}
		var err error
		if call.searchPath != "" {
			err = w.catalog.under(call.searchPath, read)
		} else {
			err = read()
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// readRoutines judges the body of each function a call of name reaches, by the rules a statement of
// the file is judged by: the call passes where every object the bodies change is the file owner's.
// Each body's names resolve under the search_path its function sets, else the caller's. A refusal
// names the function the file calls where wrap is set, as it is for every call but one a body the
// check reads makes.
func (w *writeReader) readRoutines(name sqltree.FunctionName, routines []routine, wrap bool) error {
	for _, r := range routines {
		if w.read[r.oid] {
			continue
		}
		if w.read == nil {
			w.read = map[uint32]bool{}
		}
		w.read[r.oid] = true
		if r.language != "sql" && r.language != "plpgsql" {
			return fmt.Errorf("cannot read the effects of function %s: its body is in language %s", name, r.language)
		}
		definition, err := w.catalog.definition(r)
		if err != nil {
			return err
		}
		read := func() error {
			parsed, err := pgquery.Parse(definition)
			if err != nil {
				return err
			}
			if len(parsed.Stmts) != 1 || parsed.Stmts[0].Stmt.GetCreateFunctionStmt() == nil {
				return fmt.Errorf("expected one CREATE FUNCTION")
			}
			return w.readBody(parsed.Stmts[0].Stmt, definition, calledBody, "")
		}
		if r.searchPath != "" {
			err = w.catalog.under(r.searchPath, read)
		} else {
			err = read()
		}
		if err != nil && wrap {
			return fmt.Errorf("%w (through function %s)", err, name)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// functionSearchPath is the search_path a function's own SET option gives its body, or "" where it
// sets none or takes the session's (FROM CURRENT).
func functionSearchPath(fn *pg.CreateFunctionStmt) string {
	for _, option := range fn.Options {
		set := option.GetDefElem().GetArg().GetVariableSetStmt()
		if option.GetDefElem().GetDefname() != "set" || set.GetName() != "search_path" || set.GetKind() != pg.VariableSetKind_VAR_SET_VALUE {
			continue
		}
		var schemas []string
		for _, arg := range set.GetArgs() {
			if value := arg.GetAConst().GetSval(); value != nil {
				schemas = append(schemas, pgx.Identifier{value.GetSval()}.Sanitize())
			}
		}
		return strings.Join(schemas, ", ")
	}
	return ""
}

// readBody reads the body of a function, or of a DO block, in mode: its statements, each fragment of
// PL/pgSQL, and, for a function, its parameters' defaults. Where its function sets a search_path
// (searchPath), its names resolve under it. A body whose names the check cannot resolve before it
// runs is refused (checkBodyOrder).
func (w *writeReader) readBody(stmt *pg.Node, source string, mode sqlMode, searchPath string) error {
	if err := checkBodyOrder(stmt, source); err != nil {
		return w.report(stmt, fmt.Errorf("cannot read SQL body: %w", err))
	}
	outer := w.bodyPath
	if mode == storedBody {
		w.bodyPath = searchPath
	}
	defer func() { w.bodyPath = outer }()
	read := func() error {
		return catalogstore.WalkBody(stmt, source,
			func(body string) error { return w.readSQL(body, mode) },
			func(body protoreflect.Message) error { return w.walk(body, mode) })
	}
	var err error
	if searchPath != "" {
		err = w.catalog.under(searchPath, read)
	} else {
		err = read()
	}
	if err != nil {
		return w.report(stmt, fmt.Errorf("cannot read SQL body: %w", err))
	}
	return nil
}

// checkBodyOrder refuses a body whose names the check cannot resolve before the body runs: one that
// changes search_path (SET, RESET or set_config) and runs another command, one that renames, moves
// or drops a relation that another of its commands names, and one that calls a function that it
// defines itself. The check reads every name of a body before the body runs, and does not track the
// order of a body's commands.
func checkBodyOrder(stmt *pg.Node, source string) error {
	type command struct {
		pathChange bool
		changed    []string // Relations a rename, a move or a drop changes, by their old and new names.
		defined    []string // Functions it defines.
		names      []string // Relations it names.
		calls      []string // Functions it calls.
	}
	var commands []command
	collect := func(tree protoreflect.Message) {
		var c command
		_ = sqltree.Walk(tree, func(m protoreflect.Message) error {
			switch n := m.Interface().(type) {
			case *pg.VariableSetStmt:
				if n.Name == "search_path" || n.Kind == pg.VariableSetKind_VAR_RESET_ALL {
					c.pathChange = true
				}
			case *pg.FuncCall:
				name, _ := sqltree.CallName(n)
				c.calls = append(c.calls, name.Name)
				if name.Name == "set_config" && name.MayBePublic() {
					if len(n.Args) == 0 || n.Args[0].GetAConst().GetSval().GetSval() == "search_path" || n.Args[0].GetAConst() == nil {
						c.pathChange = true
					}
				}
				if target := sqltree.RelationArgument(n); target != nil {
					c.names = append(c.names, target.Relname)
				}
			case *pg.RangeVar:
				c.names = append(c.names, n.Relname)
			case *pg.RenameStmt:
				if tableObject(n.RenameType) || n.RenameType == indexObject || n.RenameType == sequenceObject {
					c.changed = append(c.changed, n.GetRelation().GetRelname(), n.Newname)
				}
			case *pg.AlterObjectSchemaStmt:
				if tableObject(n.ObjectType) || n.ObjectType == indexObject || n.ObjectType == sequenceObject {
					c.changed = append(c.changed, n.GetRelation().GetRelname())
				}
			case *pg.DropStmt:
				if tableObject(n.RemoveType) || n.RemoveType == indexObject || n.RemoveType == sequenceObject {
					for _, target := range n.Objects {
						c.changed = append(c.changed, objectRelation(target, false).name)
					}
				}
			case *pg.CreateFunctionStmt:
				c.defined = append(c.defined, qualifiedName(n.Funcname).name)
			}
			return nil
		})
		commands = append(commands, c)
	}
	err := catalogstore.WalkBody(stmt, source, func(body string) error {
		parsed, err := pgquery.Parse(body)
		if err != nil {
			return nil // The walk that reads the body refuses it.
		}
		for _, raw := range parsed.Stmts {
			collect(raw.Stmt.ProtoReflect())
		}
		return nil
	}, func(tree protoreflect.Message) error {
		// A function's parameters, return type and options are not commands of its body.
		if node, ok := tree.Interface().(*pg.Node); ok {
			switch node.Node.(type) {
			case *pg.Node_DefElem, *pg.Node_FunctionParameter, *pg.Node_String_, *pg.Node_TypeName:
				return nil
			}
		}
		if _, ok := tree.Interface().(*pg.TypeName); ok {
			return nil
		}
		for _, item := range bodyStatements(tree) {
			collect(item)
		}
		return nil
	})
	if err != nil {
		return nil // The walk that reads the body refuses it.
	}
	for i, c := range commands {
		for j, other := range commands {
			if i == j {
				continue
			}
			if c.pathChange {
				return fmt.Errorf("it changes search_path and runs another command, and the check resolves the body's names before it runs")
			}
			for _, name := range c.changed {
				if name != "" && contains(other.names, name) {
					return fmt.Errorf("it renames, moves or drops relation %q, which another of its commands names, and the check resolves the body's names before it runs", name)
				}
			}
			for _, name := range c.defined {
				if contains(other.calls, name) {
					return fmt.Errorf("cannot read the effects of function %s: the body defines it before it calls it", name)
				}
			}
		}
	}
	return nil
}

// bodyStatements is each statement of a SQL-standard body (BEGIN ATOMIC … END or RETURN), which
// PostgreSQL holds as a list of statements, or the tree itself.
func bodyStatements(tree protoreflect.Message) []protoreflect.Message {
	node, ok := tree.Interface().(*pg.Node)
	if !ok {
		return []protoreflect.Message{tree}
	}
	list := node.GetList()
	if list == nil {
		return []protoreflect.Message{tree}
	}
	var statements []protoreflect.Message
	for _, item := range list.Items {
		if inner := item.GetList(); inner != nil {
			for _, statement := range inner.Items {
				statements = append(statements, statement.ProtoReflect())
			}
			continue
		}
		statements = append(statements, item.ProtoReflect())
	}
	return statements
}

func contains(names []string, name string) bool {
	for _, n := range names {
		if n == name {
			return true
		}
	}
	return false
}
