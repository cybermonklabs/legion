package main

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/tables/catalogstore"
	pgquery "github.com/wasilibs/go-pgquery"
)

func ownerRole(owner string) string { return pgx.Identifier{"owner_" + owner}.Sanitize() }

func objectName(table string) string { return pgx.Identifier{"public", table}.Sanitize() }

func (o *ownership) objectOwner(object catalogstore.MigrationObject) string {
	var owner string
	switch object.Kind {
	case "table", "index":
		owner = o.tables[object.Root]
	case "sequence":
		if owner = o.sequences[object.Name]; object.Root != "" {
			owner = o.tables[object.Root]
		}
	case "view", "materialized view":
		owner = o.views[object.Name]
	case "function":
		owner = o.functions[object.Name]
	default:
		owner = o.types[object.Name]
	}
	if owner == "" {
		return o.fallback
	}
	return owner
}

func missingOwner(object catalogstore.MigrationObject) error {
	if object.Kind == "table" {
		return fmt.Errorf("table %s has no record: write tables/records/%s.yaml with its owner", object.Name, object.Root)
	}
	return fmt.Errorf("%s %s has no owner: add it to tables/owners/<owner>.yaml", object.Kind, object.Name)
}

// bodyCache holds what each function definition does, read once.
type bodyCache map[string]catalogstore.MigrationEffects

type schemaState struct {
	objects []catalogstore.MigrationObject
	// byName is keyed by kind and name; overloads of a function share a key.
	byName        map[string]catalogstore.MigrationObject
	functions     map[uint32]catalogstore.MigrationObject
	effects       map[uint32]catalogstore.MigrationEffects
	unread        map[uint32]error
	functionRoles map[uint32]string
}

func (s *scratchServer) readState(ctx context.Context, db catalogstore.DB) (*schemaState, error) {
	objects, err := catalogstore.ReadMigrationObjects(ctx, db)
	if err != nil {
		return nil, err
	}
	state := &schemaState{
		objects:       objects,
		byName:        map[string]catalogstore.MigrationObject{},
		functions:     map[uint32]catalogstore.MigrationObject{},
		effects:       map[uint32]catalogstore.MigrationEffects{},
		unread:        map[uint32]error{},
		functionRoles: map[uint32]string{},
	}
	for _, object := range objects {
		state.byName[object.Kind+"/"+object.Name] = object
		if object.Kind != "function" {
			continue
		}
		state.functions[object.OID] = object
		effects, cached := s.bodies[object.Definition]
		if !cached {
			tree, err := pgquery.Parse(object.Definition)
			if err == nil {
				effects, err = catalogstore.ReadMigrationEffects(tree.Stmts[0].Stmt, object.Definition)
			}
			if err != nil {
				state.unread[object.OID] = fmt.Errorf("function %s cannot be read: %w", object.Identity, err)
				continue
			}
			s.bodies[object.Definition] = effects
		}
		state.effects[object.OID] = effects
	}
	return state, nil
}

// named lists the functions that a call of name can run.
func (state *schemaState) named(call string) []uint32 {
	name := strings.TrimPrefix(call, "public.")
	var oids []uint32
	for oid, function := range state.functions {
		if function.Name == name {
			oids = append(oids, oid)
		}
	}
	return oids
}

func (state *schemaState) writes(oid uint32, seen map[uint32]bool) bool {
	if state.unread[oid] != nil {
		return true
	}
	if seen[oid] {
		return false
	}
	seen[oid] = true
	effect := state.effects[oid]
	if len(effect.Writes) > 0 || len(effect.Objects) > 0 {
		return true
	}
	for _, call := range effect.Calls {
		for _, callee := range state.named(call) {
			if state.writes(callee, seen) {
				return true
			}
		}
	}
	return false
}

// setup gives each object to its owner's role and each role the rights that the rule allows.
func (s *scratchServer) setup(ctx context.Context, o *ownership) (*schemaState, error) {
	state, err := s.readState(ctx, s.super)
	if err != nil {
		return nil, err
	}
	var sql strings.Builder
	owners := slices.Sorted(maps.Keys(o.owners))
	roles := make([]string, len(owners))
	for i, owner := range owners {
		role := ownerRole(owner)
		roles[i] = role
		createRole(&sql, "owner_"+owner, "login")
		fmt.Fprintf(&sql, `grant create, usage on schema public to %[1]s; grant usage on schema owner_check to %[1]s;
			grant execute on function owner_check.apply(text) to %[1]s;
			alter default privileges for role %[1]s revoke execute on functions from public;`, role)
	}
	for _, object := range state.objects {
		owner := o.objectOwner(object)
		if owner == "" {
			return nil, missingOwner(object)
		}
		// An index, and a sequence that a column owns, follow their table.
		if object.Kind == "function" || object.Kind == "index" || object.Kind == "sequence" && object.Root != "" {
			continue
		}
		fmt.Fprintf(&sql, "alter %s %s owner to %s;", object.Kind, object.Identity, ownerRole(owner))
	}
	all := strings.Join(roles, ", ")
	fmt.Fprintf(&sql, `grant select, references, trigger on all tables in schema public to %[1]s;
		grant select on all sequences in schema public to %[1]s;
		alter default privileges revoke execute on functions from public;`, all)
	functions, err := o.functionSetup(state, "")
	if err != nil {
		return nil, err
	}
	sql.WriteString(functions)
	_, err = s.super.Exec(ctx, sql.String())
	return state, err
}

func createRole(sql *strings.Builder, name, login string) {
	fmt.Fprintf(sql, "do $role$ begin if not exists (select from pg_roles where rolname = %s) then create role %s %s; end if; end $role$;",
		quote(name), pgx.Identifier{name}.Sanitize(), login)
}

// functionSetup makes each function run with its owner's rights and be callable by its owner, and by
// each role where it writes nothing. A function that the list admits, or that locks a row of another
// owner's table, gets a role of its own with that one right more. provisional owns a function that no
// owner file names yet.
func (o *ownership) functionSetup(state *schemaState, provisional string) (string, error) {
	var sql strings.Builder
	owners := slices.Sorted(maps.Keys(o.owners))
	roles := make([]string, len(owners))
	for i, owner := range owners {
		roles[i] = ownerRole(owner)
	}
	all := strings.Join(roles, ", ")
	for _, function := range state.objects {
		if function.Kind != "function" {
			continue
		}
		owner := o.objectOwner(function)
		if owner == "" {
			owner = provisional
		}
		if owner == "" {
			return "", missingOwner(function)
		}
		effects := state.effects[function.OID]
		var locks []string
		for _, name := range effects.Locks {
			if table, ok := state.byName["table/"+name]; ok && o.objectOwner(table) != owner {
				locks = append(locks, name)
			}
		}
		role := ownerRole(owner)
		listed := o.listed[function.Name]
		if len(listed) > 0 || len(locks) > 0 {
			name := fmt.Sprintf("function_%d", function.OID)
			role = pgx.Identifier{name}.Sanitize()
			createRole(&sql, name, "nologin")
			fmt.Fprintf(&sql, "grant %s to %s with inherit true, set false;", ownerRole(owner), role)
			for _, table := range listed {
				if _, exists := state.byName["table/"+table]; exists {
					fmt.Fprintf(&sql, "grant insert, update, delete, truncate on %s to %s;", objectName(table), role)
				}
			}
			for _, table := range locks {
				fmt.Fprintf(&sql, "grant update on %s to %s;", objectName(table), role)
			}
			for _, call := range effects.Calls {
				for _, callee := range state.named(call) {
					if o.objectOwner(state.functions[callee]) != owner && o.checkFunction(state, callee, owner, listed, map[uint32]bool{}) == nil {
						fmt.Fprintf(&sql, "grant execute on function %s to %s;", state.functions[callee].Identity, role)
					}
				}
			}
		}
		state.functionRoles[function.OID] = role
		fmt.Fprintf(&sql, `alter function %[1]s owner to %[2]s; alter function %[1]s security definer;
			revoke execute on function %[1]s from public, %[3]s; grant execute on function %[1]s to %[4]s;`,
			function.Identity, role, all, ownerRole(owner))
		if !state.writes(function.OID, map[uint32]bool{}) {
			fmt.Fprintf(&sql, "grant execute on function %s to %s;", function.Identity, all)
		}
	}
	return sql.String(), nil
}
