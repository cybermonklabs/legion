package sqlsites

import (
	"go/token"
	"go/types"
	"os"
	"testing"

	"golang.org/x/tools/go/packages"
)

func TestEverySQLMethodIsWatched(t *testing.T) {
	loaded := map[string]*types.Package{}
	if srcdir, manifest := os.Getenv("TEST_SRCDIR"), os.Getenv("SQLSITES_EXPORTS"); srcdir != "" && manifest != "" {
		imports, err := ExportImporter(srcdir, manifest, token.NewFileSet())
		if err != nil {
			t.Fatal(err)
		}
		for _, path := range []string{storePath, pgxPath, poolPath, pgconnPath} {
			pkg, err := imports.Import(path)
			if err != nil {
				t.Fatalf("import %s: %v", path, err)
			}
			loaded[path] = pkg
		}
	} else {
		pkgs, err := packages.Load(&packages.Config{Mode: packages.NeedName | packages.NeedTypes}, storePath, pgxPath, poolPath, pgconnPath)
		if err != nil {
			t.Fatal(err)
		}
		if packages.PrintErrors(pkgs) != 0 {
			t.Fatal("could not load method inventory")
		}
		for _, pkg := range pkgs {
			loaded[pkg.PkgPath] = pkg.Types
		}
	}
	for _, id := range []typeName{
		{storePath, "Pool"}, {storePath, "WriteBatch"}, {pgxPath, "Tx"}, {pgxPath, "Conn"},
		{pgxPath, "Batch"}, {poolPath, "Pool"}, {poolPath, "Conn"},
		{pgconnPath, "PgConn"}, {pgconnPath, "Batch"}, {pgconnPath, "Pipeline"},
	} {
		pkg := loaded[id.pkg]
		if pkg == nil {
			t.Fatalf("package %s did not load", id.pkg)
		}
		obj := pkg.Scope().Lookup(id.name)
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
		id == (typeName{storePath, "WriteBatch"}) && p.Name() == "what",
		id == (typeName{storePath, "WriteBatch"}) && method == "QueueLast" && p.Name() == "key":
		return 0, false
	}
	return statementArg, true
}
