package sqlsites

import (
	"go/ast"
	"go/parser"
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
		{storePath, "Statement"}, {storePath, "Batch"},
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
			if id == (typeName{storePath, "Statement"}) && (fn.Name() == "Exec" || fn.Name() == "Query" || fn.Name() == "QueryRow" || fn.Name() == "QueueWrite" || fn.Name() == "ExecLockWait" || fn.Name() == "ExecLockWaitTag" || fn.Name() == "QueueLockWait" || fn.Name() == "QueueWriteLockWait") {
				covered++
				if got, ok := Execution(fn, recv); !ok || got != (ExecutionArgument{Kind: ReceiverStatementArgument}) {
					t.Errorf("typed Statement.%s not recognized: %+v %v", fn.Name(), got, ok)
				}
			}
			if id == (typeName{storePath, "Batch"}) && fn.Name() == "Send" {
				covered++
				if got, ok := Execution(fn, recv); !ok || got != (ExecutionArgument{Kind: ReceiverBatchArgument}) {
					t.Errorf("typed Batch.Send not recognized: %+v %v", got, ok)
				}
			}
			for j := range sig.Params().Len() {
				p := sig.Params().At(j)
				want, takesSQL := inventoryKind(id, fn.Name(), p)
				if !takesSQL {
					continue
				}
				covered++
				got, ok := Execution(fn, recv)
				if !ok || got != (ExecutionArgument{Kind: want, Index: j}) {
					t.Errorf("%s.%s.%s parameter %d (%s %s) is not watched as kind %d", id.pkg, id.name, fn.Name(), j, p.Name(), p.Type(), want)
				}
			}
		}
		if covered == 0 {
			t.Errorf("inventory found no SQL methods on %s.%s", id.pkg, id.name)
		}
	}
}

func inventoryKind(id typeName, method string, p *types.Var) (ArgumentKind, bool) {
	if id == (typeName{storePath, "Statement"}) {
		return 0, false
	}
	switch qualifiedType(p.Type()) {
	case typeName{storePath, "Statement"}:
		return TypedStatementArgument, id == (typeName{storePath, "Batch"}) && method == "Queue" || id == (typeName{storePath, "Pool"})
	case typeName{pgxPath, "Identifier"}:
		return IdentifierArgument, true
	case typeName{pgconnPath, "Batch"}:
		return BatchArgument, id.pkg == pgconnPath
	case typeName{pgxPath, "Batch"}:
		if id == (typeName{storePath, "Batch"}) {
			return IncludedBatchArgument, true
		}
		return BatchArgument, true
	case typeName{pgconnPath, "StatementDescription"}:
		return PreparedStatementArgument, method == "ExecStatement" || method == "SendQueryStatement"
	}
	if !types.Identical(p.Type(), types.Typ[types.String]) {
		return 0, false
	}
	if id.pkg == pgconnPath && p.Name() == "stmtName" && (method == "ExecPrepared" || method == "SendQueryPrepared") {
		return PreparedNameArgument, true
	}
	switch {
	case id == (typeName{storePath, "Pool"}) && method == "Dedicated" && p.Name() == "applicationName",
		id == (typeName{pgxPath, "Conn"}) && method == "LoadType" && p.Name() == "typeName",
		id == (typeName{pgxPath, "Conn"}) && method == "Deallocate" && p.Name() == "name",
		method == "Prepare" && p.Name() == "name",
		id.pkg == pgconnPath && method == "ParameterStatus" && p.Name() == "key",
		id.pkg == pgconnPath && method == "Deallocate" && p.Name() == "name",
		id.pkg == pgconnPath && method == "EscapeString" && p.Name() == "s",
		id == (typeName{pgconnPath, "Pipeline"}) && method == "SendPrepare" && p.Name() == "name",
		id == (typeName{pgconnPath, "Pipeline"}) && method == "SendDeallocate" && p.Name() == "name",
		id == (typeName{storePath, "WriteBatch"}) && p.Name() == "what",
		id == (typeName{storePath, "WriteBatch"}) && method == "QueueLast" && p.Name() == "key":
		return 0, false
	}
	return StatementArgument, true
}

func TestExecutionReceiverIdentity(t *testing.T) {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, "execution.go", `package fixture
import "context"
import "github.com/jackc/pgx/v5"
type alias = pgx.Tx
type promoted struct { *pgx.Batch }
type extended interface { pgx.Tx }
type ordinary struct {}
func (ordinary) Exec(context.Context, string, ...any) error { return nil }
func QueueExec(*pgx.Batch, string, string, ...any) {}
`, parser.SkipObjectResolution)
	if err != nil {
		t.Fatal(err)
	}
	config := types.Config{Importer: fixtureImporter(t, fset)}
	pkg, err := config.Check("github.com/sjawhar/envoy/fixture", fset, []*ast.File{file}, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		name, receiver, method string
		declared               bool
		want                   ExecutionArgument
		watched                bool
	}{
		{name: "nil function"},
		{name: "free Queue helper lookalike", method: "QueueExec"},
		{name: "declared receiver", receiver: "alias", method: "Prepare", declared: true, want: ExecutionArgument{StatementArgument, 2}, watched: true},
		{name: "aliased interface receiver", receiver: "alias", method: "Prepare", want: ExecutionArgument{StatementArgument, 2}, watched: true},
		{name: "promoted concrete receiver", receiver: "promoted", method: "Queue", want: ExecutionArgument{StatementArgument, 0}, watched: true},
		{name: "embedded interface keeps its identity", receiver: "extended", method: "Prepare"},
		{name: "concrete Exec lookalike", receiver: "ordinary", method: "Exec"},
	} {
		t.Run(test.name, func(t *testing.T) {
			var fn *types.Func
			var recv types.Type
			if test.receiver != "" {
				recv = pkg.Scope().Lookup(test.receiver).Type()
				if !types.IsInterface(recv) {
					recv = types.NewPointer(recv)
				}
				method := types.NewMethodSet(recv).Lookup(nil, test.method)
				if method == nil {
					t.Fatalf("%s has no method %s", recv, test.method)
				}
				fn = method.Obj().(*types.Func)
				if test.declared {
					recv = nil
				}
			} else if test.method != "" {
				fn = pkg.Scope().Lookup(test.method).(*types.Func)
			}
			got, ok := Execution(fn, recv)
			if ok != test.watched || ok && got != test.want {
				t.Fatalf("Execution(%v, %v) = (%+v, %v), want (%+v, %v)", fn, recv, got, ok, test.want, test.watched)
			}
		})
	}
}
