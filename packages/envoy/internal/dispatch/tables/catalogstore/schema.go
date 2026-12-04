package catalogstore

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"slices"

	pg "github.com/pganalyze/pg_query_go/v6"
	"github.com/sjawhar/envoy/internal/dispatch/tables"
	"github.com/sjawhar/envoy/internal/dispatch/tables/sqltree"
)

// Schema is the inventory and body analysis of Dispatch's public schema.
type Schema struct {
	Tables    []Table
	Triggers  []Trigger
	Functions []Function
	Builtins  []BuiltinFunction
	Effects   map[uint32]Effects
}

// Definition pairs a function's catalog identity with its CREATE FUNCTION statement.
// Only SQL and PL/pgSQL functions have a statement here.
type Definition struct {
	Function
	SQL string
}

// Effects lists direct calls and all reachable Dispatch functions, writes and notifies.
// Err marks a function whose own body, or a body it reaches, cannot be read.
type Effects struct {
	Calls          []string
	Reachable      []string
	Writes         []string
	SequenceWrites []string // Sequences with no owning column.
	Notifies       []string
	Err            error
}

func (fn Function) HasSQLBody() bool { return fn.Language == "sql" || fn.Language == "plpgsql" }

// ReadSchema reads the installed schema and analyzes its SQL and PL/pgSQL bodies.
func ReadSchema(ctx context.Context, db DB) (Schema, error) {
	var schema Schema
	var err error
	if schema.Tables, err = ReadTables(ctx, db); err != nil {
		return Schema{}, err
	}
	if schema.Triggers, err = ReadTriggers(ctx, db); err != nil {
		return Schema{}, err
	}
	if schema.Functions, err = ReadFunctions(ctx, db); err != nil {
		return Schema{}, err
	}
	if schema.Builtins, err = ReadBuiltinFunctions(ctx, db); err != nil {
		return Schema{}, err
	}
	bodies, err := ReadFunctionDefinitions(ctx, db)
	if err != nil {
		return Schema{}, err
	}
	targets, err := readObjectTargets(ctx, db)
	if err != nil {
		return Schema{}, err
	}
	builtin := make([]sqltree.Builtin, 0, len(schema.Builtins))
	for _, fn := range schema.Builtins {
		key := fn.NameKey()
		entry := sqltree.Builtin{FunctionName: key, Volatility: fn.Volatility}
		if fn.Volatility == sqltree.Volatile {
			if file, ok := sqltree.LookupBuiltin(key); ok {
				entry.Reason = file.Reason
			}
		}
		builtin = append(builtin, entry)
	}
	definitions := make([]Definition, len(schema.Functions))
	for i, fn := range schema.Functions {
		definitions[i] = Definition{Function: fn, SQL: bodies[fn.OID]}
	}
	index := sqltree.IndexBuiltins(builtin)
	schema.Effects = analyzeFunctions(definitions, func(name sqltree.FunctionName) (sqltree.Builtin, bool) {
		fn, ok := index[name]
		return fn, ok
	}, targets)
	return schema, nil
}

type parsedFunction struct {
	Function
	body
	calls []sqltree.FunctionName
	err   error
}

// AnalyzeFunctions reads every SQL/PLpgSQL definition and follows calls in public.
// The raw AST does not resolve SQL types. For an overloaded name, include every overload
// rather than hide a write by guessing which one PostgreSQL will choose at runtime.
func AnalyzeFunctions(definitions []Definition, builtinNames []string) map[uint32]Effects {
	builtins := make(map[string]bool, len(builtinNames))
	for _, name := range builtinNames {
		builtins[name] = true
	}
	return analyzeFunctions(definitions, func(name sqltree.FunctionName) (sqltree.Builtin, bool) {
		if b, found := sqltree.LookupBuiltin(name); found {
			return b, true
		}
		// Callers can provide the names of built-ins represented by a captured fixture.
		return sqltree.Builtin{FunctionName: name, Volatility: sqltree.Immutable}, (name.Schema == "" || name.Schema == "pg_catalog") && builtins[name.Name]
	}, nil)
}

type builtinLookup func(sqltree.FunctionName) (sqltree.Builtin, bool)

func analyzeFunctions(definitions []Definition, builtin builtinLookup, targets map[relationMutation]objectTarget) map[uint32]Effects {
	parsed := make([]parsedFunction, len(definitions))
	public := make(map[string][]*parsedFunction)
	for i, definition := range definitions {
		fn := &parsed[i]
		fn.Function = definition.Function
		if fn.HasSQLBody() {
			fn.body, fn.err = readBody(definition.SQL)
			fn.calls = sortedCalls(fn.body.calls)
		}
		public[fn.Name] = append(public[fn.Name], fn)
	}
	effects := make(map[uint32]Effects)
	for i := range parsed {
		if fn := &parsed[i]; fn.HasSQLBody() {
			effects[fn.OID] = readEffects(fn, public, builtin, targets)
		}
	}
	return effects
}

func sortedCalls(calls map[sqltree.FunctionName]struct{}) []sqltree.FunctionName {
	return slices.SortedFunc(maps.Keys(calls), func(a, b sqltree.FunctionName) int {
		return cmp.Or(cmp.Compare(a.Name, b.Name), cmp.Compare(a.Schema, b.Schema))
	})
}

func readEffects(root *parsedFunction, public map[string][]*parsedFunction, builtin builtinLookup, targets map[relationMutation]objectTarget) Effects {
	visited := map[*parsedFunction]bool{}
	reachable, writes, notifies := map[string]struct{}{}, map[string]struct{}{}, map[string]struct{}{}
	var sequences map[string]struct{}
	queue := []*parsedFunction{root}
	for i := 0; i < len(queue); i++ {
		fn := queue[i]
		if visited[fn] {
			continue
		}
		visited[fn] = true
		if !fn.HasSQLBody() {
			return Effects{Err: fmt.Errorf("function %s: unreadable body of %s: language %s", root.Name, fn.Name, fn.Language)}
		}
		if fn.err != nil {
			return Effects{Err: fmt.Errorf("function %s: unreadable body of %s: %w", root.Name, fn.Name, fn.err)}
		}
		reachable[fn.Name] = struct{}{}
		maps.Copy(writes, fn.writes)
		maps.Copy(notifies, fn.notifies)
		for _, call := range fn.calls {
			callKind, callees, b, _ := sqltree.ResolveFunction(call, public, builtin, true)
			if callKind == sqltree.CallRecorded {
				queue = append(queue, callees...)
				continue
			}
			if callKind != sqltree.CallBuiltin {
				return Effects{Err: fmt.Errorf("function %s: unreadable body of %s: unresolved function %s", root.Name, fn.Name, call)}
			}
			kind, err := sqltree.BuiltinCallRule(b)
			if err != nil {
				return Effects{Err: fmt.Errorf("function %s: unreadable body of %s: %w", root.Name, fn.Name, err)}
			}
			if kind != pg.ObjectType_OBJECT_TYPE_UNDEFINED {
				for _, object := range fn.objects[call] {
					var name string
					if object != nil {
						name = sqltree.RelationName(object)
					}
					target, known := targets[relationMutation{kind, name}]
					switch {
					case !known:
						return Effects{Err: fmt.Errorf("function %s: unreadable body of %s: cannot attribute %s target %q to a table or free sequence", root.Name, fn.Name, call, name)}
					case target.sequence != "":
						if sequences == nil {
							sequences = make(map[string]struct{})
						}
						sequences[target.sequence] = struct{}{}
					default:
						writes[target.table] = struct{}{}
					}
				}
			}
		}
	}
	calls := make([]string, len(root.calls))
	for i, call := range root.calls {
		calls[i] = call.String()
	}
	slices.Sort(calls)
	return Effects{Calls: calls, Reachable: slices.Sorted(maps.Keys(reachable)), Writes: slices.Sorted(maps.Keys(writes)),
		SequenceWrites: slices.Sorted(maps.Keys(sequences)), Notifies: slices.Sorted(maps.Keys(notifies))}
}

// Derived builds a table record's generated fields from the catalog.
// A new record may precede its function-owner assignments; an update may not.
func (s Schema) Derived(table string, owners map[string]string, allowUnowned bool) (tables.Derived, error) {
	var derived tables.Derived
	functions := map[string]struct{}{}
	for _, trigger := range s.Triggers {
		if trigger.Table != table {
			continue
		}
		owner := owners[trigger.Function]
		if owner == "" {
			if !allowUnowned {
				return tables.Derived{}, fmt.Errorf("table %s: trigger %s: function %s has no owner", table, trigger.Name, trigger.Function)
			}
			owner = "TODO"
		}
		effects, ok := s.Effects[trigger.FunctionOID]
		if !ok {
			return tables.Derived{}, fmt.Errorf("table %s: trigger %s: function %s has an unreadable body", table, trigger.Name, trigger.Function)
		}
		if effects.Err != nil {
			return tables.Derived{}, fmt.Errorf("table %s: trigger %s: %w", table, trigger.Name, effects.Err)
		}
		derived.Triggers = append(derived.Triggers, tables.Trigger{
			Name: trigger.Name, Function: trigger.Function, Owner: owner, Writes: effects.Writes, Notifies: effects.Notifies,
		})
		for _, fn := range effects.Reachable {
			functions[fn] = struct{}{}
		}
	}
	slices.SortFunc(derived.Triggers, func(a, b tables.Trigger) int { return cmp.Compare(a.Name, b.Name) })
	derived.Functions = slices.Sorted(maps.Keys(functions))
	writers := map[string]struct{}{}
	for _, fn := range s.Functions {
		if !fn.HasSQLBody() {
			continue
		}
		effects, ok := s.Effects[fn.OID]
		if !ok {
			return tables.Derived{}, fmt.Errorf("function %s has no recorded effects", fn.Name)
		}
		if effects.Err != nil {
			return tables.Derived{}, effects.Err
		}
		if slices.Contains(effects.Writes, table) {
			writers[fn.Name] = struct{}{}
		}
	}
	derived.WrittenBy = slices.Sorted(maps.Keys(writers))
	return derived, nil
}
