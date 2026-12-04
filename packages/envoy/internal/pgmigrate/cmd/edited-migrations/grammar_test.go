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
		if err := sqltree.Walk(parsed.ProtoReflect(), func(node protoreflect.Message) error {
			if fn, ok := node.Interface().(*pg.CreateFunctionStmt); ok {
				name := qualifiedName(fn.Funcname)
				if name.catalog == "" && name.schema == "public" {
					functions[name.name] = nil
				}
			}
			return nil
		}); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
	}
	for _, migration := range migrations {
		parse(migration.Name, migration.SQL)
	}
	liveSources := 0
	t.Run("migrated function definitions", func(t *testing.T) {
		db := storetest.Open(t)
		schema, err := catalogstore.ReadSchema(testwait.Context(t), db.Pool)
		if err != nil {
			t.Fatal(err)
		}
		for _, def := range schema.Definitions {
			if def.HasSQLBody() {
				parse("function "+def.Name, def.SQL)
				liveSources++
			}
		}
	})
	shipped := map[string]bool{} // Exact source and reason, never a statement or function wildcard.
	seen, problems := map[string]bool{}, map[string]bool{}
	kinds := map[string]bool{}
	subtypes := map[pg.AlterTableType]bool{}
	volatile := map[sqltree.FunctionName]bool{}
	calls := map[sqltree.FunctionName]bool{}
	for _, src := range sources {
		w := writeReader{functions: functions}
		w.observe = func(node protoreflect.ProtoMessage, err error) {
			if kind := sqltree.StatementKind(node); kind != "" {
				kinds[kind] = true
			}
			switch n := node.(type) {
			case *pg.AlterTableCmd:
				subtypes[n.Subtype] = true
			case *pg.FuncCall:
				name, _, kind := sqltree.ResolveCall(n, functions)
				calls[name] = true
				if kind == sqltree.CallBuiltin {
					if b, ok := sqltree.LookupBuiltin(name); ok && b.Volatility == "v" {
						volatile[b.FunctionName] = true
					}
				}
			}
			if err != nil {
				finding := fmt.Sprintf("%s: %v", src.name, err)
				if shipped[finding] {
					seen[finding] = true
				} else {
					problems[finding] = true
				}
			}
		}
		if err := w.readParsedSQL(src.sql, src.parsed, false); err != nil {
			t.Errorf("%s: %v", src.name, err)
		}
	}
	for _, finding := range slices.Sorted(maps.Keys(problems)) {
		t.Error(finding)
	}
	for exception := range shipped {
		if !seen[exception] {
			t.Errorf("unused shipped exception: %s", exception)
		}
	}
	var names []string
	for name := range volatile {
		names = append(names, name.String())
	}
	slices.Sort(names)
	t.Logf("%d migrations, %d installed function bodies: %d statement kinds, %d ALTER TABLE subtypes, %d called names, %d volatile built-ins: %v; %d shipped exceptions", len(migrations), liveSources, len(kinds), len(subtypes), len(calls), len(volatile), names, len(seen))
}
