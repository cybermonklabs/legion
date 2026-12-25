package main

import (
	"context"
	"errors"
	"fmt"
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

// checkFunction judges what a function and each function it calls write.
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

// refusedShape is what PostgreSQL would run for a file's owner and the rule still refuses.
func refusedShape(node *pg.Node) error {
	return sqltree.Walk(node.ProtoReflect(), func(message protoreflect.Message) error {
		switch n := message.Interface().(type) {
		case *pg.RuleStmt:
			return errors.New("create rule is not allowed")
		case *pg.DropStmt:
			if n.Behavior == pg.DropBehavior_DROP_CASCADE {
				return errors.New("a drop with cascade is not allowed: name each object")
			}
		case *pg.AlterTableCmd:
			if n.Behavior == pg.DropBehavior_DROP_CASCADE {
				return errors.New("a drop with cascade is not allowed: name each object")
			}
		}
		return nil
	})
}

// checkBody reads the SQL of a do block or a new function, on each of its paths.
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

// fullRights reports whether a statement of owner's file runs with full rights: a change of its own
// function that has a role of its own, and a drop, enable or disable of a named trigger whose function
// is owner's, which PostgreSQL leaves to the table's owner.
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

var refusedObject = regexp.MustCompile(`(?:for|of) (table|view|materialized view|sequence|function|type|domain|index|relation) "?([\w.]+)"?`)

// withOwner adds to PostgreSQL's refusal the owner of the object that it names.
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

// runFile runs one added file as owner, or with full rights where owner is empty, and returns what
// it took from the schema.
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
	installed, err := catalogstore.ReadMigrationExpressions(ctx, s.super)
	if err != nil {
		return err
	}
	expressions := map[string]string{}
	for _, expression := range installed {
		expressions[expression.Key] = expression.Definition
	}
	// checkAfter judges what the file left in the catalog: who owns each new object, and what each
	// new expression runs later.
	checkAfter := func(db queryer) error {
		state, err := s.readState(ctx, db)
		if err != nil {
			return err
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
		installed, err := catalogstore.ReadMigrationExpressions(ctx, db)
		if err != nil {
			return err
		}
		for _, expression := range installed {
			if expressions[expression.Key] == expression.Definition {
				continue
			}
			for _, sequence := range expression.Sequences {
				if actual := o.objectOwner(state.byName["sequence/"+sequence]); actual != owner {
					return fmt.Errorf("%s uses sequence %s of owner %s", expression.Label, sequence, actual)
				}
			}
			for _, function := range expression.Functions {
				if _, ours := state.functions[function]; !ours {
					continue
				}
				if err := o.checkFunction(state, function, owner, nil, map[uint32]bool{}); err != nil {
					return fmt.Errorf("%s: %w", expression.Label, err)
				}
			}
		}
		return nil
	}

	var warning string
	config := s.config.Copy()
	config.User = "owner_" + owner
	// PostgreSQL only warns where a grant or a revoke on another owner's object does nothing here,
	// and production, where one role runs each migration, would carry it out.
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
			// A replaced function has lost what the setup gave it.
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
