package sqlsites

import (
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"testing"
)

func TestExecutionPreparedArgumentsAreNotSQLText(t *testing.T) {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, "prepared.go", `package fixture
import "github.com/jackc/pgx/v5/pgconn"
var connection *pgconn.PgConn
var batch *pgconn.Batch
var pipeline *pgconn.Pipeline
`, parser.SkipObjectResolution)
	if err != nil {
		t.Fatal(err)
	}
	config := types.Config{Importer: fixtureImporter(t, fset)}
	pkg, err := config.Check("example.com/prepared", fset, []*ast.File{file}, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct {
		receiver string
		method string
		index int
		kind ArgumentKind
	}{
		{"connection", "ExecPrepared", 1, PreparedNameArgument},
		{"connection", "ExecStatement", 1, PreparedStatementArgument},
		{"batch", "ExecPrepared", 0, PreparedNameArgument},
		{"batch", "ExecStatement", 0, PreparedStatementArgument},
		{"pipeline", "SendQueryPrepared", 0, PreparedNameArgument},
		{"pipeline", "SendQueryStatement", 0, PreparedStatementArgument},
	} {
		t.Run(row.receiver+"/"+row.method, func(t *testing.T) {
			receiver := pkg.Scope().Lookup(row.receiver).Type()
			selected := types.NewMethodSet(receiver).Lookup(nil, row.method)
			if selected == nil {
				t.Fatalf("missing driver method %s", row.method)
			}
			argument, ok := Execution(selected.Obj().(*types.Func), receiver)
			if !ok || argument.Kind != row.kind || argument.Index != row.index {
				t.Fatalf("execution argument = %+v, %t; want kind %d at %d", argument, ok, row.kind, row.index)
			}
		})
	}
}
