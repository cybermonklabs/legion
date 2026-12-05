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
	"github.com/sjawhar/envoy/internal/pgmigrate"
	pgquery "github.com/wasilibs/go-pgquery"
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
	var signature strings.Builder
	for _, node := range fn.Parameters {
		arg := node.GetFunctionParameter()
		switch arg.GetMode() {
		case pg.FunctionParameterMode_FUNC_PARAM_OUT, pg.FunctionParameterMode_FUNC_PARAM_TABLE:
			continue
		}
		appendArgumentType(&signature, arg.GetArgType())
	}
	source := statementSource(stmt, sql)
	return name.name, &routineDefinition{signature.String(), sync.OnceValues(func() (routineReferences, error) {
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
	var signature strings.Builder
	for _, arg := range target.GetObjargs() {
		appendArgumentType(&signature, arg.GetTypeName())
	}
	want := signature.String()
	for i, definition := range overloads {
		if target.GetArgsUnspecified() && len(overloads) != 1 || !target.GetArgsUnspecified() && definition.signature != want {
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

// readAddedRoutines records an added file's routine changes, and none of its relation changes, in
// both histories.
func readAddedRoutines(m pgmigrate.Migration, histories objectHistories) error {
	parsed, err := pgquery.Parse(m.SQL)
	if err != nil {
		return fmt.Errorf("read routine definitions in %s: %w", m.Name, err)
	}
	for _, stmt := range parsed.Stmts {
		routine, definition := newRoutine(stmt, m.SQL)
		histories.base.applyRoutine(stmt.Stmt, routine, definition)
		histories.head.applyRoutine(stmt.Stmt, routine, definition)
	}
	return nil
}

func (w migrationJudge) checkRoutineSequences(name sqltree.FunctionName) error {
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
