package main

import (
	"fmt"
	"slices"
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
// under the search_path the body's function sets, where it sets one. With triggers set it is the
// triggers that a write of the body fires, not a call, and with fired set the triggers of another
// owner on that table, which a write of the body reaches (readFired).
type deferredCall struct {
	name       sqltree.FunctionName
	searchPath string
	triggers   bool
	fired      object
	// holder is the text of the stored body that makes the call, "" for a body with no such text.
	holder string
}

func (w *writeReader) deferCall(name sqltree.FunctionName) {
	w.deferredCalls = append(w.deferredCalls, deferredCall{name: name, searchPath: w.bodyPath, holder: w.holder})
}

// checkDeferred reads each call of a body the file stores, once the file's statements have run. A
// call of a public function that an added file after this one defines is refused: when the stored
// body runs, the call may reach that later body, which the check cannot read here. A body that no
// function holds any longer, because the file dropped or replaced its function, runs nothing after
// the file, so its calls are not read.
func (w *writeReader) checkDeferred() error {
	held := map[string]bool{}
	for _, call := range w.deferredCalls {
		if call.holder != "" {
			stays, read := held[call.holder]
			if !read {
				var err error
				if stays, err = w.catalog.holdsBody(call.holder); err != nil {
					return err
				}
				held[call.holder] = stays
			}
			if !stays {
				continue
			}
		}
		if !call.triggers && !call.fired.found() && call.name.MayBePublic() && w.later[call.name.Name] {
			return fmt.Errorf("cannot read the effects of function %s: an added migration of this pull request defines it", call.name)
		}
		read := func() error {
			switch {
			case call.triggers:
				return w.readTriggers()
			case call.fired.found():
				return w.readFired(call.fired)
			}
			if err := refusedBuiltin(call.name); err != nil {
				return err
			}
			routines, err := w.readFunctions(call.name)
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
			err = w.under(call.searchPath, read)
		} else {
			err = read()
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// triggerReads is what one statement has read of the triggers its writes fire: the functions of the
// triggers (triggerFunctions) and what their bodies do (triggerCalls), by the search_path they were
// read under (readPath). reading and reaching hold each search_path under which readTriggers and
// triggerCalls are reading them, so that a write in the body of a trigger function, read under that
// path, does not read them again: each of them is already in the list. A body whose function sets
// a search_path of its own writes under that path, and its writes read them under it.
type triggerReads struct {
	functions []routine
	listed    bool
	reached   map[string][]bodyCall
	reading   map[string]bool
	reaching  map[string]bool
}

// callName names the function of r as a call of it does, without the public schema.
func (r routine) callName() sqltree.FunctionName {
	name := sqltree.FunctionName{Name: r.name.name}
	if r.name.schema != "public" {
		name.Schema = r.name.schema
	}
	return name
}

// triggerFunctions reads the functions of the enabled triggers, on any table, whose function the
// file's owner owns. A write fires the triggers of the table it names, of the children and
// partitions it reaches, and of the tables that its foreign keys cascade to, and PostgreSQL
// resolves the names of each trigger's body when the trigger runs. Reading every such function
// covers each of them without modelling which events fire which trigger. A function of another
// owner acts for that owner, so only the file owner's functions write under the owner's name:
// another owner's function of a trigger on a table the write reaches is read as that owner's
// (readFired).
func (w *writeReader) triggerFunctions() ([]routine, error) {
	if !w.triggers.listed {
		functions, err := w.catalog.triggerFunctions(w.owner)
		if err != nil {
			return nil, err
		}
		w.triggers.functions, w.triggers.listed = functions, true
	}
	return w.triggers.functions, nil
}

// firedTriggers reads the triggers that a write of the statement fires (readTriggers). A body the
// file stores runs after the file, with the triggers the file left: its writes read them at the end
// of the file (end), under the search_path its function sets where it sets one (checkDeferred).
func (w *writeReader) firedTriggers() error {
	w.wrote = true
	if w.mode != storedBody {
		return w.readTriggers()
	}
	if w.bodyPath != "" {
		call := deferredCall{searchPath: w.bodyPath, triggers: true, holder: w.holder}
		if !slices.Contains(w.deferredCalls, call) {
			w.deferredCalls = append(w.deferredCalls, call)
		}
	}
	return nil
}

// readTriggers reads the body of each trigger function (triggerFunctions) as a call of that
// function, by the rules a statement of the file is judged by (readRoutines): under the function's
// own search_path where it sets one, and once for each search_path in a statement (readKey), so a
// trigger function whose body writes a table with triggers ends the read. A write in the body of a
// trigger function read under the same search_path reads them no further (triggerReads), so a
// refusal of one trigger function's body names that function. A write in the body of another
// owner's trigger function fires the file owner's too, which act for the file's owner (asOwner).
func (w *writeReader) readTriggers() error {
	if w.acting != nil {
		return w.asOwner(nil, w.readTriggers)
	}
	if w.triggers.reading[w.readPath] {
		return nil
	}
	functions, err := w.triggerFunctions()
	if err != nil {
		return err
	}
	if w.triggers.reading == nil {
		w.triggers.reading = map[string]bool{}
	}
	w.triggers.reading[w.readPath] = true
	defer delete(w.triggers.reading, w.readPath)
	for _, r := range functions {
		if err := w.readRoutines(r.callName(), []routine{r}, w.mode != calledBody); err != nil {
			return err
		}
	}
	return nil
}

// triggerCalls reads what the body of each trigger function does (callReach), through each call
// chain it makes, as a call of the function: a command that writes rows reaches what a call of each
// trigger function reaches (resolveCalls). A statement reads them once for each search_path
// (triggerReads). The read of a trigger's body under the same search_path does not read them again
// for its own writes, since each trigger function is an entry of its own.
func (w *writeReader) triggerCalls() ([]bodyCall, error) {
	if calls, read := w.triggers.reached[w.readPath]; read {
		return calls, nil
	}
	if w.triggers.reaching[w.readPath] {
		return nil, nil
	}
	functions, err := w.triggerFunctions()
	if err != nil {
		return nil, err
	}
	if w.triggers.reaching == nil {
		w.triggers.reaching = map[string]bool{}
	}
	w.triggers.reaching[w.readPath] = true
	defer delete(w.triggers.reaching, w.readPath)
	var calls []bodyCall
	for _, r := range functions {
		reach, err := w.reachRoutines(r.callName(), []routine{r}, nil)
		if err != nil {
			return nil, err
		}
		calls = append(calls, bodyCall{name: r.callName(), callReach: reach})
	}
	if w.triggers.reached == nil {
		w.triggers.reached = map[string][]bodyCall{}
	}
	w.triggers.reached[w.readPath] = calls
	return calls, nil
}

// readKey is a body a call of the statement has read: its function's OID, the search_path its names
// resolve under, the function's own or else the caller's (readPath), and the OID of the trigger
// function whose owner the rules admit the changes of in it, 0 for the file's owner (asOwner).
type readKey struct {
	oid    uint32
	path   string
	acting uint32
}

// readRoutines judges the body of each function a call of name reaches, by the rules a statement of
// the file is judged by: the call passes where every object the bodies change is the file owner's.
// Each body's names resolve under the search_path its function sets, else the caller's. A body is
// read once for each search_path a call of the statement reaches it under (readKey): under two paths
// its names can resolve to two relations, and a recursive or cyclic call graph still ends, since a
// call chain reaches each body under one of finitely many paths. A refusal names the function the
// file calls where wrap is set, as it is for every call but one a body the check reads makes.
func (w *writeReader) readRoutines(name sqltree.FunctionName, routines []routine, wrap bool) error {
	for _, r := range routines {
		key := readKey{r.oid, r.searchPath, w.acting.id()}
		if key.path == "" {
			key.path = w.readPath
		}
		if w.read[key] {
			continue
		}
		if w.read == nil {
			w.read = map[readKey]bool{}
		}
		w.read[key] = true
		read := func(stmt *pg.Node, definition string) error { return w.readBody(stmt, definition, calledBody, "") }
		err := w.readRoutineBody(r, read)
		if err == nil && r.searchPath == "" && !temporarySchema(r.name.schema) && w.readPath != runnerPath {
			// A body with no search_path of its own runs after the file under its caller's, which a
			// session of the runner resets to public.
			err = w.under(runnerPath, func() error { return w.readRoutines(name, []routine{r}, false) })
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

// under runs read with the session's search_path at searchPath (catalog.under), and keys the bodies
// read in it that set no search_path of their own by that path (readPath).
func (w *writeReader) under(searchPath string, read func() error) error {
	outer := w.readPath
	w.readPath = searchPath
	defer func() { w.readPath = outer }()
	return w.catalog.under(searchPath, read)
}

// readRoutineBody shares the resolved identity, definition (read once in a statement) and
// function-local settings between the owner rules and the body-order analysis. The caller's
// settings are restored on return.
func (w *writeReader) readRoutineBody(r routine, read func(*pg.Node, string) error) error {
	if r.language != "sql" && r.language != "plpgsql" {
		return fmt.Errorf("cannot read the effects of function %s: its body is in language %s", r.name, r.language)
	}
	definition, err := w.definition(r)
	if err != nil {
		return err
	}
	body := func() error { return read(definition.stmt, definition.text) }
	if r.searchPath != "" {
		return w.under(r.searchPath, body)
	}
	return body()
}

// functionSearchPath is the search_path a function's own SET option gives its body, or "" where it
// sets none or takes the session's (FROM CURRENT).
func functionSearchPath(fn *pg.CreateFunctionStmt) string {
	for _, option := range fn.Options {
		set := option.GetDefElem().GetArg().GetVariableSetStmt()
		if option.GetDefElem().GetDefname() != "set" || !strings.EqualFold(set.GetName(), "search_path") || set.GetKind() != pg.VariableSetKind_VAR_SET_VALUE {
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
// PL/pgSQL, the type of each variable of a PL/pgSQL body (readDeclarations), and, for a function,
// its parameters, return type and parameters' defaults. Where its function sets a search_path
// (searchPath), its names resolve under it. A body whose names the check cannot resolve before it
// runs is refused (checkBodyOrder).
func (w *writeReader) readBody(stmt *pg.Node, source string, mode sqlMode, searchPath string) error {
	outerPath, outerHolder, outerLate := w.bodyPath, w.holder, w.lateBound
	if mode == storedBody {
		w.bodyPath, w.holder = searchPath, storedText(stmt)
	}
	late := mode.body() && !temporaryFunction(stmt)
	w.lateBound = w.lateBound || late
	defer func() { w.bodyPath, w.holder, w.lateBound = outerPath, outerHolder, outerLate }()
	read := func() error {
		if _, _, err := w.checkBodyOrder(stmt, source, nil); err != nil {
			return err
		}
		err := catalogstore.WalkBody(stmt, source,
			func(body string) error { return w.readSQL(body, mode) },
			func(body protoreflect.Message) error { return w.walk(body, mode) })
		if err != nil {
			return err
		}
		return w.readDeclarations(stmt, source)
	}
	if w.lateBound && !outerLate {
		inner := read
		read = func() error { return w.inPass(outsidePass, func() error { return w.catalog.outside(inner) }) }
		if mode == calledBody && !w.ended {
			// A body a statement of the file runs, a call's or a trigger's, runs now in the file's
			// session, where its names can resolve to the file's temporary objects, and later as it
			// resolves after the file.
			afterPath := functionSearchPath(stmt.GetCreateFunctionStmt())
			if afterPath == "" {
				afterPath = runnerPath
			}
			read = func() error {
				if err := w.inPass(sessionPass, func() error { return w.catalog.persistent(afterPath, inner) }); err != nil {
					return err
				}
				return w.inPass(outsidePass, func() error { return w.catalog.outside(inner) })
			}
		}
	}
	var err error
	switch {
	case searchPath != "":
		err = w.under(searchPath, read)
	case mode == storedBody && late:
		// A body with no search_path of its own runs after the file under its caller's, which a
		// session of the runner resets to public.
		if err = read(); err == nil {
			err = w.under(runnerPath, read)
		}
	default:
		err = read()
	}
	if err != nil {
		return w.report(stmt, fmt.Errorf("cannot read SQL body: %w", err))
	}
	return nil
}

// runnerPath is the search_path a session of Dispatch's runner, and of the server, reads a name
// under after the file: the reset value of its settings (pgmigrate.Pin).
const runnerPath = "public"

// temporaryFunction reports whether stmt creates a function of the session's temporary schema, which
// lives only in the file's session.
func temporaryFunction(stmt *pg.Node) bool {
	fn := stmt.GetCreateFunctionStmt()
	return fn != nil && temporarySchema(qualifiedName(fn.Funcname).schema)
}

// storedText is the text PostgreSQL stores as the body of the function a CREATE FUNCTION makes
// (pg_proc.prosrc), or "" where no one text holds its body: a SQL-standard body, or a C function's
// file and symbol.
func storedText(stmt *pg.Node) string {
	fn := stmt.GetCreateFunctionStmt()
	if fn == nil || fn.SqlBody != nil {
		return ""
	}
	_, quoted, _ := sqltree.FunctionBody(fn)
	return quoted
}

// A function's SET search_path option restores local changes, but an ordinary SET or
// set_config(..., false) overrides that scope and changes the caller's path as well.
type pathEffect uint8

const (
	localPath pathEffect = 1 << iota
	sessionPath
)

func pathChange(local bool) pathEffect {
	if local {
		return localPath
	}
	return sessionPath
}

// bodyCommand is what checkBodyOrder reads of one command of a body, or of one statement of the file
// (judgeStatement).
type bodyCommand struct {
	setPath  pathEffect // The change of search_path a SET or a RESET of the command makes.
	changed  []string   // Relations a rename, a move or a drop changes, by their old and new names.
	defined  []string   // Functions it defines.
	routines []string   // Functions and triggers whose body, owner or firing it changes (routineChanges).
	names    []string   // Relations it names.
	writes   bool       // Whether it writes rows, which fires triggers.
	calls    []bodyCall
	// fired are the functions of the triggers of other owners on the tables it writes (addStored).
	fired []routine
}

// bodyCall is a call a command makes: the function it names, and what the call does (callReach):
// the change of search_path a set_config's arguments give, and, once resolveCalls has read them,
// what the bodies the call reaches do.
type bodyCall struct {
	name sqltree.FunctionName
	callReach
}

// callReach is what the bodies a call reaches do, read through every call chain they make: whether
// the call reaches a body the catalog holds (stored), not a built-in's or an extension's, the change
// of search_path they leave to the caller, whether one of them resolves its names under the caller's
// search_path (its function sets none), and the relations they name, by the bare name a command names
// them by.
type callReach struct {
	stored     bool
	path       pathEffect
	callerPath bool
	names      []string
}

// readCommand reads one command: what it changes, names, defines, writes and calls.
func readCommand(tree protoreflect.Message) bodyCommand {
	var c bodyCommand
	_ = sqltree.Walk(tree, func(m protoreflect.Message) error {
		if targets, _ := sqltree.WriteTargets(m.Interface()); len(targets) > 0 {
			c.writes = true
		}
		c.routines = append(c.routines, routineChanges(m.Interface())...)
		switch n := m.Interface().(type) {
		case *pg.VariableSetStmt:
			if strings.EqualFold(n.Name, "search_path") || n.Kind == pg.VariableSetKind_VAR_RESET_ALL {
				c.setPath |= pathChange(n.IsLocal)
			}
		case *pg.FuncCall:
			name, _ := sqltree.CallName(n)
			call := bodyCall{name: name}
			if name.Name == "set_config" {
				if setting := constantArgument(n, 0).GetSval(); setting == nil || strings.EqualFold(setting.GetSval(), "search_path") {
					call.path = pathChange(len(n.Args) == 3 && constantArgument(n, 2).GetBoolval().GetBoolval())
				}
			}
			c.calls = append(c.calls, call)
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
	return c
}

// constantArgument is the constant that argument i of fn holds, through a cast, as PostgreSQL
// deparses a stored call's ('search_path'::text), or nil.
func constantArgument(fn *pg.FuncCall, i int) *pg.A_Const {
	if i >= len(fn.Args) {
		return nil
	}
	arg := fn.Args[i]
	if cast := arg.GetTypeCast(); cast != nil {
		arg = cast.Arg
	}
	return arg.GetAConst()
}

// routineChanges names each function and each trigger whose body, owner or firing node changes: a
// function, a procedure or a routine that it creates or replaces, alters, renames, moves, gives
// another owner or drops, a trigger that it creates, renames or drops, and a trigger of a table that
// it enables or disables.
func routineChanges(node protoreflect.ProtoMessage) []string {
	function := func(target *pg.ObjectWithArgs) string {
		return "function " + qualifiedName(target.GetObjname()).String()
	}
	trigger := func(name string, table relation) string {
		return "trigger " + name + " on table " + table.String()
	}
	switch n := node.(type) {
	case *pg.CreateFunctionStmt:
		return []string{"function " + qualifiedName(n.Funcname).String()}
	case *pg.AlterFunctionStmt:
		return []string{function(n.Func)}
	case *pg.RenameStmt:
		switch {
		case functionObject(n.RenameType):
			return []string{function(n.Object.GetObjectWithArgs())}
		case n.RenameType == pg.ObjectType_OBJECT_TRIGGER:
			return []string{trigger(n.Subname, relationOf(n.Relation))}
		}
	case *pg.AlterObjectSchemaStmt:
		if functionObject(n.ObjectType) {
			return []string{function(n.Object.GetObjectWithArgs())}
		}
	case *pg.AlterOwnerStmt:
		if functionObject(n.ObjectType) {
			return []string{function(n.Object.GetObjectWithArgs())}
		}
	case *pg.DropStmt:
		var changes []string
		for _, target := range n.Objects {
			switch {
			case functionObject(n.RemoveType):
				changes = append(changes, function(target.GetObjectWithArgs()))
			case n.RemoveType == pg.ObjectType_OBJECT_TRIGGER:
				table, name := memberTarget(target)
				changes = append(changes, trigger(name.name, table))
			}
		}
		return changes
	case *pg.CreateTrigStmt:
		return []string{trigger(n.Trigname, relationOf(n.Relation))}
	case *pg.AlterTableStmt:
		var changes []string
		for _, item := range n.Cmds {
			switch cmd := item.GetAlterTableCmd(); cmd.GetSubtype() {
			case pg.AlterTableType_AT_EnableTrig, pg.AlterTableType_AT_EnableAlwaysTrig,
				pg.AlterTableType_AT_EnableReplicaTrig, pg.AlterTableType_AT_DisableTrig:
				changes = append(changes, trigger(cmd.GetName(), relationOf(n.Relation)))
			case pg.AlterTableType_AT_EnableTrigAll, pg.AlterTableType_AT_DisableTrigAll,
				pg.AlterTableType_AT_EnableTrigUser, pg.AlterTableType_AT_DisableTrigUser:
				changes = append(changes, "the triggers of table "+relationOf(n.Relation).String())
			}
		}
		return changes
	}
	return nil
}

// path is the change of search_path the command makes: its SET's or RESET's, and each of its calls'.
func (c *bodyCommand) path() pathEffect {
	effect := c.setPath
	for _, call := range c.calls {
		effect |= call.path
	}
	return effect
}

// resolveCalls reads what the bodies each call of c reaches do (calledPathEffect), and, for a
// command that writes rows, what the bodies of the trigger functions do (triggerCalls), and those
// of the functions of other owners' triggers on the tables it writes (fired), as calls of c. It
// refuses a command that changes search_path and also calls a function whose body resolves its
// names under the caller's search_path: PostgreSQL resolves that body's names when the body runs,
// which can be after the change, and the check resolves them before the command runs. The change is
// a SET or a RESET, a set_config, or a call other than that one whose bodies change the path, so a
// command whose one change of search_path is that call itself passes, as does a call of a function
// that sets its own search_path.
func (w *writeReader) resolveCalls(c *bodyCommand, visiting map[uint32]bool) error {
	for i := range c.calls {
		reach, err := w.calledPathEffect(c.calls[i].name, visiting)
		if err != nil {
			return err
		}
		c.calls[i].stored = reach.stored
		c.calls[i].path |= reach.path
		c.calls[i].callerPath = reach.callerPath
		c.calls[i].names = reach.names
	}
	if c.writes {
		triggers, err := w.triggerCalls()
		if err != nil {
			return err
		}
		c.calls = append(c.calls, triggers...)
	}
	for _, r := range c.fired {
		reach, err := w.reachRoutines(r.callName(), []routine{r}, visiting)
		if err != nil {
			return err
		}
		c.calls = append(c.calls, bodyCall{name: r.callName(), callReach: reach})
	}
	for i, call := range c.calls {
		changed := c.setPath != 0
		for j, other := range c.calls {
			changed = changed || j != i && other.path != 0
		}
		if call.callerPath && changed {
			return fmt.Errorf("it changes search_path and calls function %s in the same command, and the check resolves that function's names before the command runs", call.name)
		}
	}
	return nil
}

// relationOrder refuses a body that renames, moves or drops relation name, which another of its
// commands names.
func relationOrder(name string) error {
	return fmt.Errorf("it renames, moves or drops relation %q, which another of its commands names, and the check resolves the body's names before it runs", name)
}

// checkBodyOrder refuses a body whose names the check cannot resolve before the body runs: one that
// changes search_path and runs another command, one with a command that changes search_path and
// calls a function that takes the caller's (resolveCalls), one that renames, moves or drops a
// relation that another command names, itself or through the bodies its calls reach, one that
// calls a function it defines, and one with a command that changes what a routine or a trigger runs
// (routineChanges) and another command that writes rows or calls a function whose body the catalog
// holds. It answers the change of search_path the body leaves to its caller, which includes called
// bodies, not just object-changing calls (set_config's builtin object rule is immaterial), and the
// relations the body names, itself and through every call chain it makes. Each command's calls
// include those of what the relations it reads and writes run (command). visiting holds only this
// call chain's resolved OIDs, so recursion terminates without caching an incomplete effect or
// reusing one under another caller's search_path.
func (w *writeReader) checkBodyOrder(stmt *pg.Node, source string, visiting map[uint32]bool) (pathEffect, []string, error) {
	trees, readable := w.bodyCommands(stmt, source)
	if !readable {
		return 0, nil, nil // The walk that reads the body refuses it.
	}
	commands := make([]bodyCommand, 0, len(trees))
	for _, tree := range trees {
		c, err := w.command(tree)
		if err != nil {
			return 0, nil, err
		}
		commands = append(commands, c)
	}
	// Check local name changes before resolving calls: a function defined by this body does not
	// exist in the catalog yet.
	for i, c := range commands {
		for j, other := range commands {
			if i == j {
				continue
			}
			if effect := c.path(); effect != 0 {
				return effect, nil, fmt.Errorf("it changes search_path and runs another command, and the check resolves the body's names before it runs")
			}
			for _, name := range c.changed {
				if name != "" && slices.Contains(other.names, name) {
					return 0, nil, relationOrder(name)
				}
			}
			for _, name := range c.defined {
				for _, call := range other.calls {
					if call.name.Name == name {
						return 0, nil, fmt.Errorf("cannot read the effects of function %s: the body defines it before it calls it", name)
					}
				}
			}
		}
	}
	var effect pathEffect
	var names []string
	for i := range commands {
		c := &commands[i]
		if err := w.resolveCalls(c, visiting); err != nil {
			return 0, nil, err
		}
		effect |= c.path()
		if c.path() != 0 && len(commands) > 1 {
			return effect, nil, fmt.Errorf("it changes search_path and runs another command, and the check resolves the body's names before it runs")
		}
		names = append(names, c.names...)
		for _, call := range c.calls {
			names = append(names, call.names...)
		}
	}
	// A called body resolves its names when it runs, after the commands before its call have run.
	for i, c := range commands {
		for j, other := range commands {
			if i == j {
				continue
			}
			for _, name := range c.changed {
				for _, call := range other.calls {
					if name != "" && slices.Contains(call.names, name) {
						return 0, nil, relationOrder(name)
					}
				}
			}
		}
	}
	// The check read the bodies that a write fires and a call reaches as the catalog held them before
	// the body ran, and a command that changes a function or a trigger changes them for the commands
	// that run after it: in any order, since a loop runs a command again after the ones that follow it.
	for i, c := range commands {
		if len(c.routines) == 0 {
			continue
		}
		for j, other := range commands {
			if i != j && (other.writes || slices.ContainsFunc(other.calls, func(call bodyCall) bool { return call.stored })) {
				return 0, nil, fmt.Errorf("it changes %s and another of its commands writes rows or calls a function, and the check reads the body before it runs", c.routines[0])
			}
		}
	}
	return effect, names, nil
}

// calledPathEffect reads what the bodies a call of name reaches do (callReach), through each call
// chain they make. visiting holds the OIDs of the chain's bodies, which it does not read again, so a
// recursive or cyclic call graph ends.
func (w *writeReader) calledPathEffect(name sqltree.FunctionName, visiting map[uint32]bool) (callReach, error) {
	routines, err := w.readFunctions(name)
	if err != nil {
		return callReach{}, err
	}
	return w.reachRoutines(name, routines, visiting)
}

// reachRoutines reads what the bodies of routines do (callReach), as a call of name reaches them:
// the function that a refusal names.
func (w *writeReader) reachRoutines(name sqltree.FunctionName, routines []routine, visiting map[uint32]bool) (callReach, error) {
	reach := callReach{stored: len(routines) > 0}
	for _, r := range routines {
		reach.callerPath = reach.callerPath || r.searchPath == ""
		if visiting[r.oid] {
			continue
		}
		if visiting == nil {
			visiting = map[uint32]bool{}
		}
		visiting[r.oid] = true
		var called pathEffect
		var names []string
		err := w.readRoutineBody(r, func(body *pg.Node, definition string) error {
			var err error
			called, names, err = w.checkBodyOrder(body, definition, visiting)
			return err
		})
		delete(visiting, r.oid)
		if err != nil {
			return callReach{}, fmt.Errorf("%w (through function %s)", err, name)
		}
		if r.searchPath != "" {
			called &^= localPath
		}
		reach.path |= called
		reach.names = append(reach.names, names...)
	}
	return reach, nil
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

// bodyTrees is the tree of each command of a body (bodyCommands), and whether the body is readable.
type bodyTrees struct {
	trees    []protoreflect.Message
	readable bool
}

// bodyCommands parses the commands of the body of stmt, whose text is source: each statement of each
// fragment of SQL it holds, and each statement of a SQL-standard body. A body the check reads once
// for each call chain that reaches it is parsed once in a statement, by its text. It is unreadable
// where the walk that reads the body refuses it.
func (w *writeReader) bodyCommands(stmt *pg.Node, source string) ([]protoreflect.Message, bool) {
	if body, ok := w.fetched.bodies[source]; ok {
		return body.trees, body.readable
	}
	var trees []protoreflect.Message
	err := catalogstore.WalkBody(stmt, source, func(body string) error {
		parsed, err := pgquery.Parse(body)
		if err != nil {
			return nil // The walk that reads the body refuses it.
		}
		for _, raw := range parsed.Stmts {
			trees = append(trees, raw.Stmt.ProtoReflect())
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
		trees = append(trees, bodyStatements(tree)...)
		return nil
	})
	body := bodyTrees{trees, err == nil}
	if w.fetched.bodies == nil {
		w.fetched.bodies = map[string]bodyTrees{}
	}
	w.fetched.bodies[source] = body
	return body.trees, body.readable
}
