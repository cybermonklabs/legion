package main

import (
	"context"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path"
	"slices"
	"strings"
	"time"

	pg "github.com/pganalyze/pg_query_go/v6"
	"github.com/sjawhar/envoy/internal/dispatch/tables/catalogstore"
	"github.com/sjawhar/envoy/internal/dispatch/tables/sqltree"
	"github.com/sjawhar/envoy/internal/pgmigrate"
	"google.golang.org/protobuf/reflect/protoreflect"
)

// changedOwners lists the owners of what a file changes, the one that it changes most first.
func (o *ownership) changedOwners(state *schemaState, parts []statement) []string {
	count := map[string]int{}
	relation := func(name string) {
		for _, kind := range []string{"table", "view", "materialized view", "sequence", "index"} {
			if object, known := state.byName[kind+"/"+name]; known {
				count[o.objectOwner(object)]++
				return
			}
		}
		count[o.tables[name]]++
		count[o.views[name]]++
		count[o.sequences[name]]++
	}
	function := func(name string) { count[o.functions[name]]++ }
	triggers := map[string]string{}
	for _, stmt := range parts {
		if stmt.node.GetDoStmt() != nil {
			if effects, err := catalogstore.ReadMigrationEffects(stmt.node, stmt.sql); err == nil {
				for _, table := range effects.Writes {
					relation(table)
				}
			}
			continue
		}
		_ = sqltree.Walk(stmt.node.ProtoReflect(), func(message protoreflect.Message) error {
			targets, _ := sqltree.WriteTargets(message.Interface())
			for _, target := range targets {
				relation(target.GetRelname())
			}
			switch n := message.Interface().(type) {
			case *pg.CreateStmt:
				relation(n.Relation.Relname)
			case *pg.CreateTableAsStmt:
				relation(n.Into.Rel.Relname)
			case *pg.ViewStmt:
				relation(n.View.Relname)
			case *pg.AlterTableStmt:
				tableChange := false
				for _, command := range n.Cmds {
					cmd := command.GetAlterTableCmd()
					switch cmd.Subtype {
					case pg.AlterTableType_AT_EnableTrig, pg.AlterTableType_AT_EnableAlwaysTrig,
						pg.AlterTableType_AT_EnableReplicaTrig, pg.AlterTableType_AT_DisableTrig:
						if name := triggers[n.Relation.Relname+"/"+cmd.Name]; name != "" {
							function(name)
							continue
						}
					}
					tableChange = true
				}
				if tableChange {
					relation(n.Relation.Relname)
				}
			case *pg.IndexStmt:
				relation(n.Relation.Relname)
			case *pg.CreateSeqStmt:
				relation(n.Sequence.Relname)
			case *pg.AlterSeqStmt:
				relation(n.Sequence.Relname)
			case *pg.RenameStmt:
				if n.Relation != nil {
					relation(n.Relation.Relname)
				}
			case *pg.CreateTrigStmt:
				triggers[n.Relation.Relname+"/"+n.Trigname] = functionName(n.Funcname)
				function(functionName(n.Funcname))
			case *pg.CreateFunctionStmt:
				function(functionName(n.Funcname))
			case *pg.AlterFunctionStmt:
				function(functionName(n.Func.Objname))
			case *pg.FuncCall:
				name := functionName(n.Funcname)
				if slices.ContainsFunc(state.named(name), func(oid uint32) bool { return state.writes(oid, map[uint32]bool{}) }) {
					function(name)
				}
			case *pg.DropStmt:
				for _, object := range n.Objects {
					switch n.RemoveType {
					case pg.ObjectType_OBJECT_FUNCTION:
						function(functionName(object.GetObjectWithArgs().GetObjname()))
					case pg.ObjectType_OBJECT_TABLE, pg.ObjectType_OBJECT_VIEW, pg.ObjectType_OBJECT_MATVIEW,
						pg.ObjectType_OBJECT_SEQUENCE, pg.ObjectType_OBJECT_INDEX:
						relation(functionName(object.GetList().GetItems()))
					}
				}
			}
			return nil
		})
	}
	delete(count, "")
	owners := slices.Sorted(maps.Keys(count))
	slices.SortStableFunc(owners, func(a, b string) int { return count[b] - count[a] })
	return owners
}

// checkHistory runs each migration that the tree added after the commit as the owner of what it
// changes, on the schema of the migrations before it, and lists each refusal.
func checkHistory(after, postgres string, stdout, stderr io.Writer) int {
	ctx, cancel := context.WithTimeout(context.Background(), time.Hour)
	defer cancel()
	if err := history(ctx, after, postgres, stdout, stderr); err != nil {
		fmt.Fprintf(stderr, "edited-migrations: %v\n", err)
		return 1
	}
	return 0
}

func history(ctx context.Context, after, postgres string, stdout, stderr io.Writer) error {
	var checked, passed, refused, shared int
	defer func() {
		fmt.Fprintf(stdout, "history after %s: %d migrations checked, %d passed, %d refused, %d change objects of more than one owner\n", after, checked, passed, refused, shared)
	}()
	listed, err := exec.CommandContext(ctx, "git", "diff", "--no-renames", "--name-only", "--diff-filter=A", after, "--", migrationDir).Output()
	if err != nil {
		return fmt.Errorf("list the migrations added after %s: %w", after, err)
	}
	added := map[string]bool{}
	for _, file := range strings.Fields(string(listed)) {
		if strings.HasSuffix(file, ".up.sql") {
			added[path.Base(file)] = true
		}
	}
	// A baseline is not judged, and each file must run at its own turn.
	set, err := pgmigrate.Load(pgmigrate.WithoutBaselines(os.DirFS("."), migrationDir), migrationDir)
	if err != nil {
		return err
	}
	o, err := loadOwnership(".", "", set)
	if err != nil {
		return err
	}
	server, err := startServer(ctx, postgres, stderr)
	if err != nil {
		return err
	}
	defer server.close()
	if err := server.createVersionTable(ctx); err != nil {
		return err
	}
	if err := server.prepare(ctx, set); err != nil {
		return err
	}
	for _, m := range set {
		if !added[m.Name] {
			if err := server.apply(ctx, m); err != nil {
				return fmt.Errorf("%s: %w", m.Name, err)
			}
			continue
		}
		checked++
		parts, err := statements(m.SQL)
		if err != nil {
			return fmt.Errorf("%s: %w", m.Name, err)
		}
		o.fallback = ""
		state, err := server.readState(ctx, server.super)
		if err != nil {
			return err
		}
		owners := o.changedOwners(state, parts)
		if len(owners) == 0 {
			owners = []string{"platform"}
		}
		if len(owners) > 1 {
			shared++
		}
		owner := owners[0]
		if line, _ := ownerLine(m); line != "" {
			owner = line
		}
		// The records name the schema of today: an object that has left it is the file's.
		o.fallback = owner
		if _, err := server.runFile(ctx, o, m, owner); err != nil {
			refused++
			fmt.Fprintf(stdout, "REFUSED %s: owner %s\n%v\nchanges objects of: %s\nmigration SQL:\n%s\n\n", m.Name, owner, err, strings.Join(owners, ", "), m.SQL)
			o.fallback = ""
			if err := server.apply(ctx, m); err != nil {
				return fmt.Errorf("%s with full rights: %w", m.Name, err)
			}
		} else {
			passed++
		}
	}
	return nil
}
