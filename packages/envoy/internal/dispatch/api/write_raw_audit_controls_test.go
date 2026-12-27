//go:build !race

package api

import (
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"slices"
	"strings"
	"testing"
)

func rawAuditSample(t *testing.T, text string) []rawUse {
	t.Helper()
	fset := token.NewFileSet()
	imports := rawAuditImporter{}
	check := func(path, source string) (*ast.File, *types.Info) {
		t.Helper()
		file, err := parser.ParseFile(fset, path+".go", source, 0)
		if err != nil {
			t.Fatal(err)
		}
		info := &types.Info{Types: map[ast.Expr]types.TypeAndValue{}, Defs: map[*ast.Ident]types.Object{}, Uses: map[*ast.Ident]types.Object{}, Selections: map[*ast.SelectorExpr]*types.Selection{}, Instances: map[*ast.Ident]types.Instance{}}
		pkg, err := (&types.Config{Importer: imports}).Check(path, fset, []*ast.File{file}, info)
		if err != nil {
			t.Fatal(err)
		}
		imports[path] = pkg
		return file, info
	}
	check(rawAuditPGX+"/pgconn", `package pgconn
	type PgConn struct{}
	func (*PgConn) Exec(sql string) {}
	func (*PgConn) Frontend() *int { return nil }
	`)
	check(rawAuditPGX, `package pgx
	import "github.com/jackc/pgx/v5/pgconn"
	type Conn struct{}
	type TxOptions struct{}
	type Tx interface{ Exec(any,string) }
	func (*Conn) Exec(ctx any, sql string) {}
	func (*Conn) PgConn() *pgconn.PgConn { return nil }
	func BeginFunc(ctx any, db interface{ Begin() }, fn func(Tx)error) error { return nil }
	`)
	check(rawAuditPGX+"/pgxpool", `package pgxpool
	import "github.com/jackc/pgx/v5"
	type Pool struct{}
	type Conn struct{}
	type Tx struct{}
	func (*Pool) Exec(ctx any, sql string) {}
	func (*Pool) Begin() {}
	func (*Pool) Ping(any) {}
	func (*Conn) Exec(ctx any, sql string) {}
	func (*Conn) Release() {}
	func (*Conn) NewDangerousMethod() {}
	func (*Conn) Conn() *pgx.Conn { return nil }
	func (*Tx) Exec(ctx any, sql string) {}
	`)
	file, info := check("sample", text)
	return auditRawFile("sample", file, info, func(expr ast.Expr) string {
		value := info.Types[expr].Value
		if value == nil {
			return "unknown"
		}
		switch value.ExactString() {
		case `"select 1"`:
			return "Read"
		case `"select pg_advisory_xact_lock(1)"`:
			return "Lock"
		default:
			return "Write"
		}
	}, nil)
}

func TestRawUseAuditClassifiesEachHandle(t *testing.T) {
	uses := rawAuditSample(t, `package sample
	import "github.com/jackc/pgx/v5"
	import "github.com/jackc/pgx/v5/pgconn"
	import "github.com/jackc/pgx/v5/pgxpool"
	func sends(pool *pgxpool.Pool, conn *pgxpool.Conn, tx *pgxpool.Tx, direct *pgx.Conn, low *pgconn.PgConn) {
		pool.Exec(nil,"delete from rows")
		conn.Exec(nil,"delete from rows")
		tx.Exec(nil,"delete from rows")
		direct.Exec(nil,"delete from rows")
		low.Exec("delete from rows")
		conn.Exec(nil,"select 1")
		conn.Exec(nil,"select pg_advisory_xact_lock(1)")
		pgx.BeginFunc(nil,pool,nil)
		_ = conn.Exec
		(conn.Exec)(nil,"delete from rows")
		_ = low.Frontend()
		pool.Ping(nil)
		conn.Release()
	}`)
	for _, receiver := range []string{"pgxpool.Pool", "pgxpool.Conn", "pgxpool.Tx", "/v5.Conn", "pgconn.PgConn"} {
		if !slices.ContainsFunc(uses, func(use rawUse) bool {
			return use.direct && use.key.class == "Write" && strings.Contains(use.key.target, receiver)
		}) {
			t.Errorf("missing direct Write on %s", receiver)
		}
	}
	for _, use := range uses {
		if use.key.class == "Read" || use.key.class == "Lock" || strings.Contains(use.key.target, "Release") || strings.Contains(use.key.target, "Ping") {
			t.Errorf("classified read, lock or lifecycle gained a reason obligation: %s", rawUseLabel(use.key))
		}
	}
	for _, row := range []struct{ target, class, role string }{{"BeginFunc", "begin", "receiver"}, {"Exec", "unknown", "bound"}, {"Frontend", "unknown", "receiver"}} {
		if !slices.ContainsFunc(uses, func(use rawUse) bool {
			return strings.Contains(use.key.target, row.target) && use.key.class == row.class && strings.Contains(use.key.role, row.role)
		}) {
			t.Errorf("missing classified use %+v", row)
		}
	}
}

func TestRawUseAuditKeepsUnknownUsesForbidden(t *testing.T) {
	uses := rawAuditSample(t, `package sample
	import "github.com/jackc/pgx/v5/pgxpool"
	func opaque(conn *pgxpool.Conn) {
		conn.NewDangerousMethod()
		_ = conn.NewDangerousMethod
		_ = conn == new(pgxpool.Conn)
	}`)
	reasons := map[rawUseKey]rawUseReason{}
	for _, use := range uses {
		row := reasons[use.key]
		row.count++
		row.reason = "The exact use is listed."
		reasons[use.key] = row
	}
	failures := rawReasonFailures(uses, reasons)
	for _, row := range []struct{ target, role string }{{"NewDangerousMethod", "receiver"}, {"conn", "parent *ast.BinaryExpr"}} {
		if !slices.ContainsFunc(failures, func(failure rawReasonFailure) bool {
			return strings.Contains(failure.why, "unrecognized raw use") && strings.Contains(failure.key.target, row.target) && strings.Contains(failure.key.role, row.role)
		}) {
			t.Errorf("matching reason admitted unknown use %+v: %v", row, failures)
		}
	}
}
