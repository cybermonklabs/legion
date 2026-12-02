package catalogstore

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/tables"
)

// Schema is the inventory and body analysis of Dispatch's public schema.
type Schema struct {
	Tables    []Table
	Triggers  []Trigger
	Functions []Function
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
	Calls     []string
	Reachable []string
	Writes    []string
	Notifies  []string
	Err       error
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
	builtin, err := readBuiltins(ctx, db)
	if err != nil {
		return Schema{}, err
	}
	definitions := make([]Definition, len(schema.Functions))
	for i, fn := range schema.Functions {
		definitions[i].Function = fn
		if fn.HasSQLBody() {
			definitions[i].SQL, err = ReadFunctionDefinition(ctx, db, fn.OID)
			if err != nil {
				return Schema{}, err
			}
		}
	}
	schema.Effects = AnalyzeFunctions(definitions, builtin)
	return schema, nil
}

func readBuiltins(ctx context.Context, db DB) ([]string, error) {
	functions, err := readBuiltinFunctions(ctx, db, false)
	if err != nil {
		return nil, err
	}
	names := make([]string, len(functions))
	for i, fn := range functions {
		names[i] = fn.Name
	}
	return names, nil
}

type parsedFunction struct {
	Function
	body
	calls []callName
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
	parsed := make([]parsedFunction, len(definitions))
	public := make(map[string][]*parsedFunction)
	for i, definition := range definitions {
		fn := &parsed[i]
		fn.Function = definition.Function
		if fn.HasSQLBody() {
			fn.body, fn.err = readBody(fn.Language, definition.SQL)
			fn.calls = slices.SortedFunc(maps.Keys(fn.body.calls), func(a, b callName) int {
				return cmp.Or(cmp.Compare(a.name, b.name), cmp.Compare(a.schema, b.schema))
			})
		}
		public[fn.Name] = append(public[fn.Name], fn)
	}
	effects := make(map[uint32]Effects)
	for i := range parsed {
		if fn := &parsed[i]; fn.HasSQLBody() {
			effects[fn.OID] = readEffects(fn, public, builtins)
		}
	}
	return effects
}

func readEffects(root *parsedFunction, public map[string][]*parsedFunction, builtins map[string]bool) Effects {
	visited := map[*parsedFunction]bool{}
	reachable, writes, notifies := map[string]struct{}{}, map[string]struct{}{}, map[string]struct{}{}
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
			switch {
			case (call.schema == "" || call.schema == "public") && len(public[call.name]) > 0:
				queue = append(queue, public[call.name]...)
			case (call.schema == "" || call.schema == "pg_catalog") && builtins[call.name]:
			default:
				return Effects{Err: fmt.Errorf("function %s: unreadable body of %s: unresolved function %s", root.Name, fn.Name, call)}
			}
		}
	}
	calls := make([]string, len(root.calls))
	for i, call := range root.calls {
		calls[i] = call.String()
	}
	slices.Sort(calls)
	return Effects{Calls: calls, Reachable: slices.Sorted(maps.Keys(reachable)), Writes: slices.Sorted(maps.Keys(writes)), Notifies: slices.Sorted(maps.Keys(notifies))}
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
