package main

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"

	pg "github.com/pganalyze/pg_query_go/v6"
	"github.com/sjawhar/envoy/internal/dispatch/tables/catalogstore"
	"github.com/sjawhar/envoy/internal/dispatch/tables/sqltree"
	pgquery "github.com/wasilibs/go-pgquery"
	"google.golang.org/protobuf/reflect/protoreflect"
)

// Routine definitions are immutable between snapshots. Read bodies only if a call reaches one.
type routineDefinition struct {
	signature  string
	references func() (routineReferences, error)
}

func newRoutine(stmt *pg.RawStmt, sql string) (string, *routineDefinition) {
	fn := stmt.Stmt.GetCreateFunctionStmt()
	if fn == nil || fn.IsProcedure {
		return "", nil
	}
	name := qualifiedName(fn.Funcname)
	if name.catalog != "" || name.schema != "public" || name.name == "" {
		return "", nil
	}
	source := statementSource(stmt, sql)
	return name.name, &routineDefinition{createSignature(fn), sync.OnceValues(func() (routineReferences, error) {
		calls, sequences, err := catalogstore.ReadStoredSequenceCalls(stmt.Stmt, source)
		return routineReferences{calls, sequences}, err
	})}
}

// Function identity uses input types, not argument names, defaults, OUT fields, or typmods.
func appendArgumentType(signature *strings.Builder, arg *pg.TypeName) {
	for _, part := range arg.GetNames() {
		signature.WriteString(strconv.Quote(part.GetString_().GetSval()))
	}
	if len(arg.GetArrayBounds()) != 0 {
		signature.WriteString("[]")
	}
	signature.WriteByte(';')
}

// anySignature stands for the input argument types of a function that a statement names without
// them. appendArgumentType ends each type with ';', so no signature it writes is anySignature.
const anySignature = "*"

// createSignature returns the input argument types of the function that fn creates.
func createSignature(fn *pg.CreateFunctionStmt) string {
	var signature strings.Builder
	for _, node := range fn.Parameters {
		arg := node.GetFunctionParameter()
		switch arg.GetMode() {
		case pg.FunctionParameterMode_FUNC_PARAM_OUT, pg.FunctionParameterMode_FUNC_PARAM_TABLE:
			continue
		}
		appendArgumentType(&signature, arg.GetArgType())
	}
	return signature.String()
}

// argumentSignature returns the input argument types of the function that target names, or
// anySignature where it names none.
func argumentSignature(target *pg.ObjectWithArgs) string {
	if target.GetArgsUnspecified() {
		return anySignature
	}
	var signature strings.Builder
	for _, arg := range target.GetObjargs() {
		appendArgumentType(&signature, arg.GetTypeName())
	}
	return signature.String()
}

// functionRename returns the function that a rename of a function names, its new name, and the input
// argument types that the statement names.
func functionRename(n *pg.RenameStmt) (from, to relation, signature string) {
	target := n.Object.GetObjectWithArgs()
	from = qualifiedName(target.GetObjname())
	return from, inSchema(from, n.Newname), argumentSignature(target)
}

// functionMove returns the function that a schema change of a function names, its new name, and the
// input argument types that the statement names.
func functionMove(n *pg.AlterObjectSchemaStmt) (from, to relation, signature string) {
	target := n.Object.GetObjectWithArgs()
	from = qualifiedName(target.GetObjname())
	to = from
	to.schema = n.Newschema
	return from, to, argumentSignature(target)
}

func (h *objectHistory) putRoutine(name string, definition *routineDefinition) {
	if h.routines == nil {
		h.routines = make(map[string][]*routineDefinition)
	}
	overloads := h.routines[name]
	for i, existing := range overloads {
		if existing.signature == definition.signature {
			next := slices.Clone(overloads)
			next[i] = definition
			h.routines[name] = next
			return
		}
	}
	h.routines[name] = append(slices.Clip(overloads), definition)
}

func (h *objectHistory) takeRoutine(target *pg.ObjectWithArgs) *routineDefinition {
	name := qualifiedName(target.GetObjname())
	if name.catalog != "" || name.schema != "public" {
		return nil
	}
	overloads := h.routines[name.name]
	want := argumentSignature(target)
	for i, definition := range overloads {
		if want == anySignature && len(overloads) != 1 || want != anySignature && definition.signature != want {
			continue
		}
		if len(overloads) == 1 {
			delete(h.routines, name.name)
		} else {
			h.routines[name.name] = slices.Delete(slices.Clone(overloads), i, i+1)
		}
		return definition
	}
	return nil
}

func (h *objectHistory) renameRoutine(n *pg.RenameStmt) {
	if !functionObject(n.RenameType) || n.RenameType == pg.ObjectType_OBJECT_PROCEDURE {
		return
	}
	if definition := h.takeRoutine(n.Object.GetObjectWithArgs()); definition != nil {
		h.putRoutine(n.Newname, definition)
	}
}

func (h *objectHistory) moveRoutine(n *pg.AlterObjectSchemaStmt) {
	if functionObject(n.ObjectType) && n.ObjectType != pg.ObjectType_OBJECT_PROCEDURE && n.Newschema != "public" {
		h.takeRoutine(n.Object.GetObjectWithArgs())
	}
}

func (h *objectHistory) dropRoutines(n *pg.DropStmt) {
	if functionObject(n.RemoveType) && n.RemoveType != pg.ObjectType_OBJECT_PROCEDURE {
		for _, target := range n.Objects {
			h.takeRoutine(target.GetObjectWithArgs())
		}
	}
}

// applyRoutine is the one way a routine definition enters or leaves a history: it records stmt's
// change to the public functions a call can reach. routine and definition are newRoutine's reading
// of stmt, made once per statement so that every history the statement reaches shares one read of
// the function's body.
func (h *objectHistory) applyRoutine(stmt *pg.Node, routine string, definition *routineDefinition) {
	if definition != nil {
		h.putRoutine(routine, definition)
		return
	}
	switch n := stmt.Node.(type) {
	case *pg.Node_RenameStmt:
		h.renameRoutine(n.RenameStmt)
	case *pg.Node_AlterObjectSchemaStmt:
		h.moveRoutine(n.AlterObjectSchemaStmt)
	case *pg.Node_DropStmt:
		h.dropRoutines(n.DropStmt)
	}
}

// addDefinedFunctions adds to defined each public function overload, by name and input argument
// types, that a statement of sql, or of a DO block in it, creates or replaces, renames a function to
// or moves into public.
func addDefinedFunctions(defined map[string]map[string]bool, parsed *pg.ParseResult, sql string) {
	for _, stmt := range parsed.Stmts {
		var name relation
		var signature string
		switch n := stmt.Stmt.Node.(type) {
		case *pg.Node_CreateFunctionStmt:
			name, signature = qualifiedName(n.CreateFunctionStmt.Funcname), createSignature(n.CreateFunctionStmt)
		case *pg.Node_RenameStmt:
			if functionObject(n.RenameStmt.RenameType) {
				_, name, signature = functionRename(n.RenameStmt)
			}
		case *pg.Node_AlterObjectSchemaStmt:
			if functionObject(n.AlterObjectSchemaStmt.ObjectType) {
				_, name, signature = functionMove(n.AlterObjectSchemaStmt)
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
		if name.catalog == "" && name.schema == "public" && name.name != "" {
			if defined[name.name] == nil {
				defined[name.name] = make(map[string]bool)
			}
			defined[name.name][signature] = true
		}
	}
}

// createdFunction reports whether this migration created or replaced an overload of the public
// function name, or gave one that name, and has not dropped or renamed it since.
func (w *ownership) createdFunction(name sqltree.FunctionName) bool {
	return name.MayBePublic() && len(w.createdFunctions[relation{schema: "public", name: name.Name}]) != 0
}

// readableRoutine refuses a call to a public function to which an added migration of the pull
// request gives an overload that this migration has not itself created, replaced or given the name
// by the time the call is read: before a call that runs as the migration runs, or anywhere in the
// migration for a call in a stored body, which the end of the file reads. A call can reach any
// overload, and another added migration may run before this one and give an overload a body that
// the check cannot read here.
func (w migrationJudge) readableRoutine(name sqltree.FunctionName) error {
	if !name.MayBePublic() {
		return nil
	}
	created := w.createdFunctions[relation{schema: "public", name: name.Name}]
	for signature := range w.defined[name.Name] {
		if !created[signature] {
			return fmt.Errorf("cannot read the effects of function %s: an added migration of this pull request defines it", name)
		}
	}
	return nil
}

func (w migrationJudge) checkRoutineSequences(name sqltree.FunctionName) error {
	if err := w.readableRoutine(name); err != nil {
		return err
	}
	found := false
	for _, history := range [2]*objectHistory{w.history.base, w.history.head} {
		if history == nil || len(history.routines[name.Name]) == 0 {
			continue
		}
		found = true
		seen := make(map[*routineDefinition]bool)
		queue := slices.Clone(history.routines[name.Name])
		// The queue grows as each body adds the routines it calls.
		for i := 0; i < len(queue); i++ {
			definition := queue[i]
			if seen[definition] {
				continue
			}
			seen[definition] = true
			references, err := definition.references()
			if err != nil {
				return fmt.Errorf("cannot read sequence effects of function %s: %w", name, err)
			}
			for _, sequence := range references.sequences {
				if sequence.Target == nil {
					return fmt.Errorf("function %s: cannot attribute %s sequence argument to one owner", name, sequence.Function)
				}
				if err := w.objectChange(sequence.Function+" on", sequenceObject, relationOf(sequence.Target)); err != nil {
					return fmt.Errorf("%w (through function %s)", err, name)
				}
			}
			for _, call := range references.calls {
				kind, callees, _ := sqltree.ResolveFunction(call, history.routines, sqltree.LookupBuiltin)
				switch kind {
				case sqltree.CallRecorded:
					if err := w.readableRoutine(call); err != nil {
						return fmt.Errorf("%w (through function %s)", err, name)
					}
					queue = append(queue, callees...)
				case sqltree.CallUnresolved:
					return fmt.Errorf("cannot read sequence effects of function %s: unresolved function %s", name, call)
				}
			}
		}
	}
	if !found {
		return fmt.Errorf("cannot read sequence effects of function %s: no definition in the migration history", name)
	}
	return nil
}

type routineReferences struct {
	calls     []sqltree.FunctionName
	sequences []catalogstore.SequenceCall
}
