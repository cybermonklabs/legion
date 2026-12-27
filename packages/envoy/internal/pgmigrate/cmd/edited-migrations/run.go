package main

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	pg "github.com/pganalyze/pg_query_go/v6"
	"github.com/sjawhar/envoy/internal/dispatch/tables/catalogstore"
	"github.com/sjawhar/envoy/internal/dispatch/tables/contractstore"
	"github.com/sjawhar/envoy/internal/dispatch/tables/sqltree"
	"github.com/sjawhar/envoy/internal/pgmigrate"
	pgquery "github.com/wasilibs/go-pgquery"
	"google.golang.org/protobuf/reflect/protoreflect"
)

type queryer interface {
	catalogstore.DB
	QueryRow(context.Context, string, ...any) pgx.Row
}

type statement struct {
	node *pg.Node
	sql  string
}

func statements(sql string) ([]statement, error) {
	tree, err := pgquery.Parse(sql)
	if err != nil {
		return nil, err
	}
	result := make([]statement, 0, len(tree.Stmts))
	for _, raw := range tree.Stmts {
		start, end := int(raw.StmtLocation), len(sql)
		if raw.StmtLen > 0 {
			end = start + int(raw.StmtLen)
		}
		result = append(result, statement{raw.Stmt, strings.TrimSpace(sql[start:end])})
	}
	return result, nil
}

func functionName(names []*pg.Node) string {
	if len(names) == 0 {
		return ""
	}
	return names[len(names)-1].GetString_().GetSval()
}

func (o *ownership) checkFunction(state *schemaState, oid uint32, owner string, allowed []string, seen map[uint32]bool) error {
	if seen[oid] {
		return nil
	}
	seen[oid] = true
	if err := state.unread[oid]; err != nil {
		return err
	}
	if err := o.checkEffects(state, state.effects[oid], owner, allowed, seen); err != nil {
		return fmt.Errorf("function %s: %w", state.functions[oid].Name, err)
	}
	return nil
}

func (o *ownership) checkEffects(state *schemaState, effect catalogstore.MigrationEffects, owner string, allowed []string, seen map[uint32]bool) error {
	for _, table := range effect.Writes {
		object, known := state.byName["table/"+table]
		if !known {
			object = catalogstore.MigrationObject{Kind: "table", Name: table, Root: table}
		}
		if actual := o.objectOwner(object); actual != owner && !slices.Contains(allowed, object.Root) {
			if actual == "" {
				return fmt.Errorf("writes table %s, which has no record", table)
			}
			return fmt.Errorf("writes table %s of owner %s, not %s", table, actual, owner)
		}
	}
	for _, name := range effect.Objects {
		object, known := state.byName["sequence/"+name]
		if !known {
			object, known = state.byName["index/"+name]
		}
		if !known {
			continue
		}
		if actual := o.objectOwner(object); actual != owner && !slices.Contains(allowed, object.Root) {
			return fmt.Errorf("writes %s %s of owner %s, not %s", object.Kind, name, actual, owner)
		}
	}
	for _, call := range effect.Calls {
		for _, callee := range state.named(call) {
			if err := o.checkFunction(state, callee, owner, allowed, seen); err != nil {
				return err
			}
		}
	}
	return nil
}

func refusedShape(node *pg.Node) error {
	return sqltree.Walk(node.ProtoReflect(), func(message protoreflect.Message) error {
		switch n := message.Interface().(type) {
		case *pg.RuleStmt:
			return errors.New("create rule is not allowed")
		case *pg.CreateFunctionStmt:
			if n.IsProcedure {
				return errors.New("create procedure is not allowed: write a function, whose owner and writes this check reads")
			}
		case *pg.DefineStmt:
			if n.Kind == pg.ObjectType_OBJECT_AGGREGATE {
				return errors.New("create aggregate is not allowed: write a function, whose owner and writes this check reads")
			}
		case *pg.AlterDefaultPrivilegesStmt, *pg.DropOwnedStmt, *pg.ReassignOwnedStmt:
			return errors.New("the statement acts on every object of the login that runs it, and a server runs the migrations of all owners with one login: name each object")
		}
		return sqltree.CheckDropBehavior(message)
	})
}

func (o *ownership) checkBody(state *schemaState, stmt statement, owner string) error {
	effects, err := catalogstore.ReadMigrationEffects(stmt.node, stmt.sql)
	if err != nil {
		return err
	}
	var allowed []string
	if function := stmt.node.GetCreateFunctionStmt(); function != nil {
		allowed = o.listed[functionName(function.Funcname)]
	}
	return o.checkEffects(state, effects, owner, allowed, map[uint32]bool{})
}

func (o *ownership) fullRights(ctx context.Context, db queryer, state *schemaState, stmt statement, owner string) (bool, error) {
	ownRole := func(name string) bool {
		return o.functions[name] == owner && slices.ContainsFunc(state.named(name), func(oid uint32) bool {
			return state.functionRoles[oid] != ownerRole(owner)
		})
	}
	ownTrigger := func(table []string, trigger string) (bool, error) {
		var function string
		err := db.QueryRow(ctx, `select p.proname from pg_trigger t join pg_proc p on p.oid = t.tgfoid
			where t.tgrelid = to_regclass($1) and t.tgname = $2 and not t.tgisinternal`,
			pgx.Identifier(table).Sanitize(), trigger).Scan(&function)
		if errors.Is(err, pgx.ErrNoRows) {
			return false, nil
		}
		return err == nil && o.functions[function] == owner, err
	}
	if function := stmt.node.GetCreateFunctionStmt(); function != nil {
		return function.Replace && ownRole(functionName(function.Funcname)), nil
	}
	if drop := stmt.node.GetDropStmt(); drop != nil {
		switch drop.RemoveType {
		case pg.ObjectType_OBJECT_FUNCTION:
			return !slices.ContainsFunc(drop.Objects, func(object *pg.Node) bool {
				return !ownRole(functionName(object.GetObjectWithArgs().GetObjname()))
			}), nil
		case pg.ObjectType_OBJECT_TRIGGER:
			for _, object := range drop.Objects {
				var names []string
				for _, name := range object.GetList().GetItems() {
					names = append(names, name.GetString_().GetSval())
				}
				if len(names) < 2 {
					return false, nil
				}
				if own, err := ownTrigger(names[:len(names)-1], names[len(names)-1]); !own || err != nil {
					return false, err
				}
			}
			return true, nil
		}
		return false, nil
	}
	alter := stmt.node.GetAlterTableStmt()
	if alter == nil || len(alter.Cmds) == 0 {
		return false, nil
	}
	table := []string{alter.Relation.Relname}
	if alter.Relation.Schemaname != "" {
		table = []string{alter.Relation.Schemaname, alter.Relation.Relname}
	}
	for _, command := range alter.Cmds {
		cmd := command.GetAlterTableCmd()
		switch cmd.GetSubtype() {
		case pg.AlterTableType_AT_EnableTrig, pg.AlterTableType_AT_EnableAlwaysTrig,
			pg.AlterTableType_AT_EnableReplicaTrig, pg.AlterTableType_AT_DisableTrig:
			if own, err := ownTrigger(table, cmd.Name); !own || err != nil {
				return false, err
			}
		default:
			return false, nil
		}
	}
	return true, nil
}

const beforeEachRow int16 = 1 | 2

type installedTrigger struct {
	table, function, version string
	functionOID              uint32
	beforeRow                bool
}

func readTriggers(ctx context.Context, db queryer) (map[string]installedTrigger, error) {
	rows, err := db.Query(ctx, `select format('trigger %I on table %I', t.tgname, c.relname), c.relname, p.proname, t.xmin::text, p.oid, t.tgtype & $1 = $1
		from pg_trigger t join pg_class c on c.oid = t.tgrelid join pg_proc p on p.oid = t.tgfoid
		where c.relnamespace = 'public'::regnamespace and not t.tgisinternal`, beforeEachRow)
	if err != nil {
		return nil, err
	}
	triggers := map[string]installedTrigger{}
	var key string
	var trigger installedTrigger
	_, err = pgx.ForEachRow(rows, []any{&key, &trigger.table, &trigger.function, &trigger.version, &trigger.functionOID, &trigger.beforeRow}, func() error {
		triggers[key] = trigger
		return nil
	})
	return triggers, err
}

func (o *ownership) foreignRowChanges(state *schemaState, triggers map[string]installedTrigger) map[string]string {
	changes := map[string]string{}
	for key, trigger := range triggers {
		if !trigger.beforeRow || !state.effects[trigger.functionOID].ChangesRow {
			continue
		}
		function := state.functions[trigger.functionOID]
		stored, writer := o.objectOwner(state.byName["table/"+trigger.table]), o.objectOwner(function)
		if stored != writer {
			changes[key+"\n"+function.Definition] = fmt.Sprintf("%s: function %s of owner %s changes the row that table %s of owner %s stores; a trigger on another owner's table may only read the row",
				key, trigger.function, writer, trigger.table, stored)
		}
	}
	return changes
}

var refusedObject = regexp.MustCompile(`(?:for|of) (table|view|materialized view|sequence|function|type|domain|index|relation) "?([\w.]+)"?`)

func (o *ownership) withOwner(state *schemaState, err error) error {
	var refusal *pgconn.PgError
	if !errors.As(err, &refusal) {
		return err
	}
	match := refusedObject.FindStringSubmatch(refusal.Message)
	if match == nil {
		return err
	}
	kinds := []string{match[1]}
	if match[1] == "relation" || match[1] == "table" {
		kinds = []string{"table", "view", "materialized view", "sequence", "index"}
	}
	for _, kind := range kinds {
		if object, known := state.byName[kind+"/"+match[2]]; known {
			return fmt.Errorf("%w; %s %s belongs to owner %s", err, kind, match[2], o.objectOwner(object))
		}
	}
	return err
}

func (s *scratchServer) runFile(ctx context.Context, o *ownership, m pgmigrate.Migration, owner string) ([]contractstore.Change, error) {
	before, err := contractstore.Read(ctx, s.super)
	if err != nil {
		return nil, err
	}
	if owner == "" {
		if err := s.apply(ctx, m); err != nil {
			return nil, fmt.Errorf("%s: %w", m.Name, err)
		}
	} else if err := s.runAs(ctx, o, m, owner); err != nil {
		return nil, fmt.Errorf("%s: owner %s: %w", m.Name, owner, err)
	}
	after, err := contractstore.Read(ctx, s.super)
	return contractstore.Compare(before, after), err
}

func (s *scratchServer) runAs(ctx context.Context, o *ownership, m pgmigrate.Migration, owner string) error {
	parts, err := statements(m.SQL)
	if err != nil {
		return err
	}
	state, err := s.setup(ctx, o)
	if err != nil {
		return fmt.Errorf("set up the owners: %w", err)
	}
	objects := map[string]bool{}
	for _, object := range state.objects {
		objects[object.Key()] = true
	}
	installed, err := catalogstore.ReadMigrationUses(ctx, s.super)
	if err != nil {
		return err
	}
	uses := map[string]bool{}
	for _, use := range installed {
		uses[use.Key] = true
	}
	triggers, err := readTriggers(ctx, s.super)
	if err != nil {
		return err
	}
	rowChanges := o.foreignRowChanges(state, triggers)
	checkAfter := func(db queryer) error {
		var path string
		if err := db.QueryRow(ctx, `select pg_catalog.set_config(name, reset_val, false) from pg_catalog.pg_settings where name = 'search_path'`).Scan(&path); err != nil {
			return fmt.Errorf("reset the search path, under which the catalog prints names: %w", err)
		}
		after, err := readTriggers(ctx, db)
		if err != nil {
			return err
		}
		for key, trigger := range triggers {
			table, function := o.objectOwner(state.byName["table/"+trigger.table]), o.objectOwner(state.byName["function/"+trigger.function])
			if table != owner && function != owner && after[key].version != trigger.version {
				return fmt.Errorf("%s belongs to owner %s, whose function %s it calls", key, function, trigger.function)
			}
		}
		state, err := s.readState(ctx, db)
		if err != nil {
			return err
		}
		added := o.foreignRowChanges(state, after)
		for _, key := range slices.Sorted(maps.Keys(added)) {
			if rowChanges[key] == "" {
				return errors.New(added[key])
			}
		}
		for _, object := range state.objects {
			if objects[object.Key()] {
				continue
			}
			switch actual := o.objectOwner(object); actual {
			case owner:
			case "":
				return missingOwner(object)
			default:
				return fmt.Errorf("new %s %s belongs to owner %s, not %s", object.Kind, object.Name, actual, owner)
			}
		}
		installed, err := catalogstore.ReadMigrationUses(ctx, db)
		if err != nil {
			return err
		}
		for _, use := range installed {
			if uses[use.Key] {
				continue
			}
			if use.Sequence != "" {
				if actual := o.objectOwner(state.byName["sequence/"+use.Sequence]); actual != owner {
					return fmt.Errorf("%s uses sequence %s of owner %s", use.User, use.Sequence, actual)
				}
			} else if function, ours := state.functions[use.Function]; ours {
				if err := o.checkFunction(state, use.Function, owner, o.listed[function.Name], map[uint32]bool{}); err != nil {
					return fmt.Errorf("%s: %w", use.User, err)
				}
			}
		}
		return nil
	}

	var warning string
	config := s.config.Copy()
	config.User = "owner_" + owner
	config.OnNotice = func(_ *pgconn.PgConn, notice *pgconn.Notice) {
		if strings.HasPrefix(notice.Message, "no privileges were granted") || strings.HasPrefix(notice.Message, "no privileges could be revoked") {
			warning = notice.Message
		}
	}
	conn, err := pgx.ConnectConfig(ctx, config)
	if err != nil {
		return err
	}
	defer conn.Close(context.Background())

	if m.NonTransactional {
		for _, stmt := range parts {
			if err := refusedShape(stmt.node); err != nil {
				return fmt.Errorf("%w\nstatement: %s", err, stmt.sql)
			}
		}
		if err := pgmigrate.ExecNonTransactional(ctx, conn, m, nil); err != nil {
			return o.withOwner(state, err)
		}
		return checkAfter(conn)
	}
	return pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error {
		for _, stmt := range parts {
			warning = ""
			err := refusedShape(stmt.node)
			if err == nil && (stmt.node.GetDoStmt() != nil || stmt.node.GetCreateFunctionStmt() != nil) {
				err = o.checkBody(state, stmt, owner)
			}
			var full bool
			if err == nil {
				full, err = o.fullRights(ctx, tx, state, stmt, owner)
			}
			if err == nil {
				if full {
					_, err = tx.Exec(ctx, "select owner_check.apply($1)", stmt.sql)
				} else {
					_, err = tx.Exec(ctx, stmt.sql)
				}
			}
			if err == nil && warning != "" {
				err = fmt.Errorf("PostgreSQL: %s", warning)
			}
			if err != nil {
				return fmt.Errorf("%w\nstatement: %s", o.withOwner(state, err), stmt.sql)
			}
			if stmt.node.GetCreateFunctionStmt() != nil {
				if state, err = s.readState(ctx, tx); err != nil {
					return err
				}
				setup, err := o.functionSetup(state, owner)
				if err != nil {
					return err
				}
				if _, err := tx.Exec(ctx, "select owner_check.apply($1)", setup); err != nil {
					return fmt.Errorf("set up the functions again: %w", err)
				}
			}
		}
		return checkAfter(tx)
	})
}
