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

// Each statement kind, ALTER TABLE subtype and called function of the shipped migrations and of the
// migrated schema's function bodies has a rule. The rules read no database here (grammarCatalog):
// every object they read is the file's owner's, so each refusal is of a kind, a subtype or a call
// with no rule, or of a reach the rules cannot read.
func TestTheOwnerRulesCoverShippedSQL(t *testing.T) {
	migrations, err := pgmigrate.Load(os.DirFS("../../../../../.."), testDir)
	if err != nil {
		t.Fatal(err)
	}
	set, err := tables.Load(os.DirFS("../../../../../.."))
	if err != nil {
		t.Fatal(err)
	}
	type source struct {
		name, sql string
		parsed    *pg.ParseResult
	}
	functions := set.FunctionWrites()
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
				if _, known := functions[name.name]; !known && name.catalog == "" && (name.schema == "" || name.schema == "public") {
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
		w := writeReader{owner: grammarOwner, baseSet: empty, headSet: empty, catalog: grammarCatalog{functions}}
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

// grammarOwner owns every object the grammar test reads. It is platform, the owner of a schema, an
// extension and an event trigger, so the platform rules pass too.
const grammarOwner = "platform"

// grammarCatalog is a catalog of no database: each name resolves to an object of grammarOwner of the
// kind the statement names, each type name to a type that is no domain, and each schema function
// that a record or a shipped migration names to a body that changes nothing.
type grammarCatalog struct{ known map[string][]string }

func (grammarCatalog) relation(name relation, want pg.ObjectType) (object, error) {
	o := object{kind: want, name: name, owner: grammarOwner}
	switch want {
	case 0, pg.ObjectType_OBJECT_FOREIGN_TABLE:
		o.kind = pg.ObjectType_OBJECT_TABLE
	case indexObject:
		o.table = &object{kind: pg.ObjectType_OBJECT_TABLE, owner: grammarOwner}
	}
	return o, nil
}

func (grammarCatalog) createTarget(relation, bool) (string, object, error) {
	return "public", object{}, nil
}

func (grammarCatalog) inSchema(string, string) (object, error) { return object{}, nil }

func (grammarCatalog) children(object, bool) ([]object, error) { return nil, nil }

func (grammarCatalog) foreignKeyed(object) ([]object, error) { return nil, nil }

func (grammarCatalog) typ(name relation) (object, error) {
	return object{kind: pg.ObjectType_OBJECT_TYPE, name: name, owner: grammarOwner}, nil
}

func (grammarCatalog) domain(typeRef) (domainUse, error) { return domainUse{}, nil }

func (grammarCatalog) function(name relation, _ []string) (routine, error) {
	return routine{object: object{kind: pg.ObjectType_OBJECT_FUNCTION, name: name, owner: grammarOwner}, language: "sql"}, nil
}

func (c grammarCatalog) functions(name sqltree.FunctionName) ([]routine, error) {
	if _, known := c.known[name.Name]; !known || !name.MayBePublic() {
		return nil, nil
	}
	return []routine{{object: object{oid: 1, kind: pg.ObjectType_OBJECT_FUNCTION, name: relation{name: name.Name}, owner: grammarOwner}, language: "sql"}}, nil
}

func (grammarCatalog) definition(routine) (string, error) {
	return "create function grammar_body() returns void language sql as $$ select $$", nil
}

func (grammarCatalog) trigger(object, string) (object, bool, error) { return object{}, false, nil }

func (grammarCatalog) triggerFunctions(string) ([]routine, error) { return nil, nil }

func (grammarCatalog) deferrableTriggers(object) ([]routine, error) { return nil, nil }

func (grammarCatalog) writtenTables() ([]object, error) { return nil, nil }

func (grammarCatalog) settingReaders(string) ([]routine, error) { return nil, nil }

func (grammarCatalog) stored(object, bool) (storedRelation, error) { return storedRelation{}, nil }

// holdsBody answers that each body stays, so the end of a file reads each call its bodies make.
func (grammarCatalog) holdsBody(string) (bool, error) { return true, nil }

func (grammarCatalog) under(_ string, read func() error) error { return read() }

func (grammarCatalog) outside(read func() error) error { return read() }

func (grammarCatalog) persistent(_ string, read func() error) error { return read() }
