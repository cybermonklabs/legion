package main

//ci:reads packages/envoy/internal/dispatch/store/migrations/** The grammar test reads each shipped migration.

import (
	"fmt"
	"maps"
	"os"
	"slices"
	"testing"

	pg "github.com/pganalyze/pg_query_go/v6"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/tables"
	"github.com/sjawhar/envoy/internal/dispatch/tables/catalogstore"
	"github.com/sjawhar/envoy/internal/dispatch/tables/sqltree"
	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testwait"
	pgquery "github.com/wasilibs/go-pgquery"
	"google.golang.org/protobuf/reflect/protoreflect"
)

func TestMain(m *testing.M) { os.Exit(storetest.Main(m)) }

func TestTheOwnerRulesCoverShippedSQL(t *testing.T) {
	migrations, err := pgmigrate.Load(os.DirFS("../../../../../.."), testDir)
	if err != nil {
		t.Fatal(err)
	}
	type source struct {
		name, sql string
		parsed    *pg.ParseResult
	}
	functions := loadTestRecords(t).FunctionWrites()
	var sources []source
	parse := func(name, sql string) {
		parsed, err := pgquery.Parse(sql)
		if err != nil {
			t.Errorf("%s: %v", name, err)
			return
		}
		sources = append(sources, source{name, sql, parsed})
		// Also read functions shipped in older SQL but removed by a later file.
		for _, stmt := range parsed.Stmts {
			if fn := stmt.Stmt.GetCreateFunctionStmt(); fn != nil {
				name := qualifiedName(fn.Funcname)
				if _, known := functions[name.name]; !known && name.catalog == "" && name.schema == "public" {
					functions[name.name] = nil
				}
			}
		}
	}
	for _, migration := range migrations {
		parse(migration.Name, migration.SQL)
	}
	liveSources := 0
	t.Run("migrated function definitions", func(t *testing.T) {
		db := storetest.Open(t)
		ctx := testwait.Context(t)
		definitions, err := catalogstore.ReadFunctionDefinitions(ctx, db.Pool)
		if err != nil {
			t.Fatal(err)
		}
		functions, err := catalogstore.ReadFunctions(ctx, db.Pool)
		if err != nil {
			t.Fatal(err)
		}
		for _, fn := range functions {
			if fn.HasSQLBody() {
				parse("function "+fn.Name, definitions[fn.OID])
				liveSources++
			}
		}
	})
	problems := map[string]bool{}
	kinds := map[string]bool{}
	subtypes := map[pg.AlterTableType]bool{}
	volatile := map[sqltree.FunctionName]bool{}
	calls := map[sqltree.FunctionName]bool{}
	for _, src := range sources {
		for _, stmt := range src.parsed.Stmts {
			if stmt.Stmt.GetDoStmt() != nil {
				kinds["DoStmt"] = true
			}
		}
		empty := &tables.Set{}
		w := writeReader{ownership: &ownership{baseSet: empty, headSet: empty}, ownerJudge: grammarJudge{}, functions: functions}
		w.report = func(node protoreflect.ProtoMessage, err error) error {
			if kind := sqltree.StatementKind(node); kind != "" {
				kinds[kind] = true
			}
			switch n := node.(type) {
			case *pg.AlterTableCmd:
				subtypes[n.Subtype] = true
			case *pg.FuncCall:
				name, _ := sqltree.CallName(n)
				kind, _, builtin := sqltree.ResolveFunction(name, functions, sqltree.LookupBuiltin)
				calls[name] = true
				if kind == sqltree.CallBuiltin && builtin.Volatility == sqltree.Volatile {
					volatile[builtin.FunctionName] = true
				}
			}
			if err != nil {
				problems[fmt.Sprintf("%s: %v", src.name, err)] = true
			}
			return nil
		}
		if err := w.readParsedSQL(src.sql, src.parsed, migrationBlock); err != nil {
			t.Errorf("%s: %v", src.name, err)
		}
	}
	for _, finding := range slices.Sorted(maps.Keys(problems)) {
		t.Error(finding)
	}
	var names []string
	for name := range volatile {
		names = append(names, name.String())
	}
	slices.Sort(names)
	t.Logf("%d migrations, %d installed function bodies: %d statement kinds, %d ALTER TABLE subtypes, %d called names, %d volatile built-ins: %v", len(migrations), liveSources, len(kinds), len(subtypes), len(calls), len(volatile), names)
}

type grammarJudge struct{}

func (grammarJudge) check(relation) error                               { return nil }
func (grammarJudge) checkOwner(string, string, relation, string) error  { return nil }
func (grammarJudge) objectChange(string, pg.ObjectType, relation) error { return nil }
func (grammarJudge) liveObject(pg.ObjectType, relation) bool            { return false }
func (grammarJudge) checkChildren(string, string, relation, relation, bool) error {
	return nil
}

func (grammarJudge) createRelation(string, pg.ObjectType, relation, createMode) (bool, error) {
	return true, nil
}

func (grammarJudge) checkRoutineSequences(sqltree.FunctionName) error { return nil }
