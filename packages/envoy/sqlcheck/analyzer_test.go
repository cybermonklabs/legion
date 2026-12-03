package sqlcheck

import (
	"go/types"
	"io/fs"
	"path"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/deliveryaudit"
	"github.com/sjawhar/envoy/internal/dispatch/tables"
	"golang.org/x/tools/go/analysis/analysistest"
	"golang.org/x/tools/go/packages"
)

//ci:reads packages/envoy/internal/dispatch/store/** The watched-method inventory imports type information for Store Pool and WriteBatch.
//ci:reads packages/envoy/internal/dispatch/deliveryaudit/*.sql The reader test inspects the two embedded psql scripts.

func runFixture(t *testing.T, records string, patterns ...string) {
	t.Helper()
	root := filepath.Join(analysistest.TestData(), "repo")
	const tableDir = envoyDir + "/internal/dispatch/tables"
	if records == "" {
		records = path.Join(tableDir, "records")
	}
	a := newAnalyzer(root, func(repo fs.FS) (*tables.Set, error) {
		r, err := fs.Sub(repo, records)
		if err != nil {
			return nil, err
		}
		o, err := fs.Sub(repo, path.Join(tableDir, "owners"))
		if err != nil {
			return nil, err
		}
		return tables.LoadFS(repo, r, o)
	})
	analysistest.Run(t, filepath.Join(root, envoyDir), a, patterns...)
}

func TestSQLOwnerRefusesAnSQLCallOutsideAStore(t *testing.T) {
	runFixture(t, "", "./api", "./loadtest")
}

func TestTheDetectorCountsOnlySQLStatements(t *testing.T) {
	runFixture(t, "", "./api")
}

func TestSQLOwnerRefusesADynamicSQLCall(t *testing.T) {
	runFixture(t, "", "./alphastore")
}

// The wire connection under a pooled or dedicated one runs SQL too, and a
// handler reaches it through the store with no pgx import (dispatch://INFRA-7373 R1).
func TestSQLOwnerRefusesAnSQLCallOnTheWireConnection(t *testing.T) {
	runFixture(t, "", "./apiwire")
}

func TestSQLOwnerRefusesAForeignWriteInsideAStore(t *testing.T) {
	runFixture(t, "", "./alphastore")
}

func TestTwoOwnersOfOnePackageCannotWriteEachOthersTables(t *testing.T) {
	runFixture(t, "", "./alphastore")
}

func TestSQLOwnerRefusesANewSiteInAListedFunction(t *testing.T) {
	runFixture(t, "", "./baselinecase")
}

func TestDeclaredReadersWriteNothing(t *testing.T) {
	runFixture(t, "", "./audit")
	substitute := strings.NewReplacer(":'from'", "$1", ":'to'", "$2", ":'comment'", "$1")
	for name, script := range map[string]string{"comments.sql": deliveryaudit.CommentsSQL, "trace.sql": deliveryaudit.TraceSQL} {
		t.Run(name, func(t *testing.T) {
			d := parseSQL(substitute.Replace(script), nil, false)
			if d.parseErr != nil || !d.readOnly || d.unreadable != "" || len(d.writes) != 0 || len(d.reads) == 0 {
				t.Errorf("expected a parsed read-only script: %#v", d)
			}
		})
	}
}

func TestSQLOwnerFailsClosedOnARecordOrBaselineItCannotRead(t *testing.T) {
	t.Run("record", func(t *testing.T) { runFixture(t, "badrecords", "./badrecord") })
	t.Run("baseline", func(t *testing.T) { runFixture(t, "", "./badbaseline") })
}

func TestEverySQLMethodIsWatched(t *testing.T) {
	// Use the real packages' export data, not pgx imports in the analyzer or
	// the stand-in signatures that exercise calls in analysistest.
	pkgs, err := packages.Load(&packages.Config{Mode: packages.NeedName | packages.NeedTypes}, storePath, pgxPath, poolPath, pgconnPath)
	if err != nil {
		t.Fatal(err)
	}
	if packages.PrintErrors(pkgs) != 0 {
		t.Fatal("could not load method inventory")
	}
	loaded := map[string]*types.Package{}
	for _, p := range pkgs {
		loaded[p.PkgPath] = p.Types
	}
	for _, id := range []typeName{
		{storePath, "Pool"}, {storePath, "WriteBatch"}, {pgxPath, "Tx"}, {pgxPath, "Conn"},
		{pgxPath, "Batch"}, {poolPath, "Pool"}, {poolPath, "Conn"},
		{pgconnPath, "PgConn"}, {pgconnPath, "Batch"}, {pgconnPath, "Pipeline"},
	} {
		if loaded[id.pkg] == nil {
			t.Fatalf("package %s did not load", id.pkg)
		}
		obj := loaded[id.pkg].Scope().Lookup(id.name)
		if obj == nil {
			t.Fatalf("%s.%s did not load", id.pkg, id.name)
		}
		recv := obj.Type()
		if !types.IsInterface(recv) {
			recv = types.NewPointer(recv)
		}
		methods := types.NewMethodSet(recv)
		covered := 0
		for i := range methods.Len() {
			fn := methods.At(i).Obj().(*types.Func)
			if !fn.Exported() {
				continue
			}
			sig := fn.Signature()
			for j := range sig.Params().Len() {
				p := sig.Params().At(j)
				want, takesSQL := inventoryKind(id, fn.Name(), p)
				if !takesSQL {
					continue
				}
				covered++
				got, ok := watchedMethod(recv, fn.Name(), sig)
				if !ok || got != (watchedArg{kind: want, index: j}) {
					t.Errorf("%s.%s.%s parameter %d (%s %s) is not watched as kind %d", id.pkg, id.name, fn.Name(), j, p.Name(), p.Type(), want)
				}
			}
		}
		if covered == 0 {
			t.Errorf("inventory found no SQL methods on %s.%s", id.pkg, id.name)
		}
	}
}

func inventoryKind(id typeName, method string, p *types.Var) (argumentKind, bool) {
	switch qualifiedType(p.Type()) {
	case typeName{pgxPath, "Identifier"}:
		return identifierArg, true
	case typeName{pgconnPath, "Batch"}:
		return batchArg, id.pkg == pgconnPath
	case typeName{pgxPath, "Batch"}:
		return batchArg, true
	}
	if !types.Identical(p.Type(), types.Typ[types.String]) {
		return 0, false
	}
	// The rest of the exported string parameters are SQL inputs. Skip only
	// keys, names, labels and string data that are not SQL.
	switch {
	case id == (typeName{storePath, "Pool"}) && method == "Dedicated" && p.Name() == "applicationName",
		id == (typeName{pgxPath, "Conn"}) && method == "LoadType" && p.Name() == "typeName",
		id == (typeName{pgxPath, "Conn"}) && method == "Deallocate" && p.Name() == "name",
		method == "Prepare" && p.Name() == "name",
		id.pkg == pgconnPath && method == "ParameterStatus" && p.Name() == "key",
		id.pkg == pgconnPath && method == "Deallocate" && p.Name() == "name",
		id.pkg == pgconnPath && method == "EscapeString" && p.Name() == "s",
		id.pkg == pgconnPath && method == "ExecPrepared" && p.Name() == "stmtName",
		id == (typeName{pgconnPath, "Pipeline"}) && method == "SendPrepare" && p.Name() == "name",
		id == (typeName{pgconnPath, "Pipeline"}) && method == "SendDeallocate" && p.Name() == "name",
		id == (typeName{pgconnPath, "Pipeline"}) && method == "SendQueryPrepared" && p.Name() == "stmtName",
		id == (typeName{storePath, "WriteBatch"}) && p.Name() == "what":
		return 0, false
	}
	return statementArg, true
}
