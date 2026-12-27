//go:build !race

package api

import (
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"maps"
	"slices"
	"strings"
	"testing"
)

type rawAuditImporter map[string]*types.Package

func (i rawAuditImporter) Import(path string) (*types.Package, error) { return i[path], nil }

func TestRawUseAuditTracksConcreteTransitions(t *testing.T) {
	fset := token.NewFileSet()
	imports := rawAuditImporter{}
	check := func(path, text string) (*ast.File, *types.Info) {
		t.Helper()
		file, err := parser.ParseFile(fset, path+".go", text, 0)
		if err != nil {
			t.Fatal(err)
		}
		info := &types.Info{Types: map[ast.Expr]types.TypeAndValue{}, Defs: map[*ast.Ident]types.Object{}, Uses: map[*ast.Ident]types.Object{}, Selections: map[*ast.SelectorExpr]*types.Selection{}, Instances: map[*ast.Ident]types.Instance{}}
		config := types.Config{Importer: imports}
		pkg, err := config.Check(path, fset, []*ast.File{file}, info)
		if err != nil {
			t.Fatal(err)
		}
		imports[path] = pkg
		return file, info
	}
	check(rawAuditPGX, `package pgx; type Tx interface { Exec(any,string) }; type TxOptions struct{}`)
	check(rawAuditPGX+"/pgxpool", `package pgxpool
	type Conn struct{}
	func (*Conn) Exec(ctx any, sql string) {}
	func (*Conn) Release() {}
	func (*Conn) NewDangerousMethod() {}
	func (*Conn) Begin() interface{ Exec(any,string) } { return nil }
	`)
	check(rawAuditStore, `package store
	import "github.com/jackc/pgx/v5"
	import "github.com/jackc/pgx/v5/pgxpool"
	func BeginOn(ctx any, conn *pgxpool.Conn, options pgx.TxOptions) (pgx.Tx,error) { return nil,nil }
	func Retain(conn *pgxpool.Conn) {}
	type Pool struct{}
	func (*Pool) Acquire() (*pgxpool.Conn,error) { return nil,nil }
	`)
	text := `package sample
	import "github.com/jackc/pgx/v5"
	import "github.com/jackc/pgx/v5/pgxpool"
	import "github.com/sjawhar/envoy/internal/dispatch/store"
	type writer interface{ Exec(any,string) }
	type tracked interface{ Retain(*pgxpool.Conn) }
	type acquiring interface{ Acquire() (*pgxpool.Conn,error) }
	func acceptAcquiring(acquiring) {}
	type generic[T any] struct{ value T }
	type embedded struct{ *pgxpool.Conn }
	var start writer = new(pgxpool.Conn)
	func tuple() (*pgxpool.Conn,error) { return new(pgxpool.Conn),nil }
	func consume(writer,error) {}
	func retain[T any](t T) {}
	func returned() (writer,error) { return tuple() }
	func shapes(t tracked) {
		conn := new(pgxpool.Conn)
		var send writer = conn
		_ = send
		consume(tuple())
		box := struct{ Conn writer }{conn}
		_ = box
		keys := map[writer]int{conn:1}
		_ = keys
		var assigned writer
		for _,assigned = range []*pgxpool.Conn{conn} { _=assigned }
		_ = assigned.(*pgxpool.Conn)
		_ = conn.Exec
		_ = (*pgxpool.Conn).Exec
		retain(conn)
		_ = generic[*pgxpool.Conn]{conn}
		t.Retain(conn)
		store.Retain(conn)
		_,_ = store.BeginOn(nil,conn,pgx.TxOptions{})
		conn.Exec(nil,"delete from rows")
		conn.NewDangerousMethod()
		conn.Release()
		db := new(store.Pool)
		acceptAcquiring(db)
	}
	`
	file, info := check("sample", text)
	uses := auditRawFile("sample", file, info, func(ast.Expr) string { return "Write" }, nil)
	find := func(kind, target, role string) bool {
		return slices.ContainsFunc(uses, func(use rawUse) bool {
			return use.key.kind == kind && strings.Contains(use.key.target, target) && strings.Contains(use.key.role, role)
		})
	}
	for _, row := range []struct{ kind, target, role string }{
		{"embedded", "pgxpool.Conn", "field"}, {"transfer", "start", "assignment"},
		{"transfer", "consume", "argument 0"}, {"transfer", "returned", "result 0"},
		{"transfer", "writer", "map key"}, {"transfer", "assigned", "range value"},
		{"assertion", "pgxpool.Conn", "result"}, {"send", "Exec", "bound"},
		{"generic", "retain", "type argument"}, {"generic", "generic", "type argument"},
		{"transfer", "store.Retain", "argument 0"},
		{"transfer", "acceptAcquiring", "argument 0"},
		{"send", "Exec", "receiver"}, {"unknown", "NewDangerousMethod", "receiver"},
	} {
		if !find(row.kind, row.target, row.role) {
			t.Errorf("missing %s %s %s", row.kind, row.target, row.role)
		}
	}
	ast.Inspect(file, func(node ast.Node) bool {
		call, ok := node.(*ast.CallExpr)
		if !ok || types.ExprString(call.Fun) != "t.Retain" {
			return true
		}
		if !slices.ContainsFunc(uses, func(use rawUse) bool {
			return use.at == call.Args[0] && use.key.kind == "transfer" && use.key.role == "argument 0"
		}) {
			t.Error("interface method argument has no transfer obligation")
		}
		return true
	})
	for _, use := range uses {
		if strings.Contains(use.key.target, "BeginOn") || strings.Contains(use.key.target, "Release") {
			t.Errorf("refused recorded construction or harmless lifecycle: %s", rawUseLabel(use.key))
		}
	}
	if !slices.ContainsFunc(uses, func(use rawUse) bool { return use.forbidden && strings.Contains(use.key.target, "NewDangerousMethod") }) {
		t.Error("unclassified method is not forbidden")
	}
	counts := map[rawUseKey]int{}
	for _, use := range uses {
		counts[use.key]++
	}
	reasons := map[rawUseKey]rawUseReason{}
	for key, count := range counts {
		reasons[key] = rawUseReason{count: count, reason: "The tiny fixture's exact use."}
	}
	var recognized []rawUse
	for _, use := range uses {
		if !use.forbidden {
			recognized = append(recognized, use)
		}
	}
	recognizedReasons := map[rawUseKey]rawUseReason{}
	for _, use := range recognized {
		recognizedReasons[use.key] = reasons[use.key]
	}
	if failures := matchRawReasons(recognized, recognizedReasons); len(failures) != 0 {
		t.Fatalf("exact reasons: %v", failures)
	}
	if failures := matchRawReasons(uses, reasons); len(failures) == 0 {
		t.Fatal("a matching reason suppressed an unknown raw method or embedded handle")
	}
	key := recognized[0].key
	for name, mutate := range map[string]func(map[rawUseKey]rawUseReason){
		"missing": func(rows map[rawUseKey]rawUseReason) { delete(rows, key) },
		"blank":   func(rows map[rawUseKey]rawUseReason) { row := rows[key]; row.reason = " "; rows[key] = row },
		"stale": func(rows map[rawUseKey]rawUseReason) {
			rows[rawUseKey{kind: "absent"}] = rawUseReason{count: 1, reason: "No use."}
		},
		"multiplicity": func(rows map[rawUseKey]rawUseReason) { row := rows[key]; row.count++; rows[key] = row },
	} {
		t.Run(name, func(t *testing.T) {
			rows := maps.Clone(recognizedReasons)
			mutate(rows)
			if len(matchRawReasons(recognized, rows)) == 0 {
				t.Error("invalid reason set passed")
			}
		})
	}
}

func TestRawInterfaceMethodExpressionsUseConcreteContracts(t *testing.T) {
	fixture := newRawGraphFixture()
	fixture.add(t, rawAuditPGX+"/pgxpool", `package pgxpool
	type Conn struct{}
	func(*Conn)Exec(ctx any,sql string,args ...any)error{return nil}
	func(*Conn)Begin(ctx any)(*Conn,error){return nil,nil}
	func(*Conn)CopyFrom(ctx any,table string)error{return nil}
	func(*Conn)NewDangerousMethod(){}
	func(*Conn)Hijack()*Conn{return nil}
	func(*Conn)Release(){}`, false)
	fixture.add(t, "sample", `package sample
	import "github.com/jackc/pgx/v5/pgxpool"
	type sender interface{Exec(ctx any,q string,sql ...any)error}
	type unnamed interface{Exec(any,string,...any)error}
	type beginner interface{Begin(any)(*pgxpool.Conn,error)}
	type copier interface{CopyFrom(any,string)error}
	type danger interface{NewDangerousMethod()}
	type escaping interface{Hijack()*pgxpool.Conn}
	type lifecycle interface{Release()}
	func Write(conn *pgxpool.Conn){sender.Exec(conn,nil,"delete from rows","select 1")}
	func Unnamed(conn *pgxpool.Conn){unnamed.Exec(conn,nil,"delete from rows")}
	func Read(conn *pgxpool.Conn){sender.Exec(conn,nil,"select 1")}
	func Lock(conn *pgxpool.Conn){sender.Exec(conn,nil,"select pg_advisory_xact_lock(1)")}
	func Begin(conn *pgxpool.Conn){beginner.Begin(conn,nil)}
	func Copy(conn *pgxpool.Conn){copier.CopyFrom(conn,nil,"rows")}
	func Unknown(conn *pgxpool.Conn){danger.NewDangerousMethod(conn)}
	func Handle(conn *pgxpool.Conn){_=escaping.Hijack(conn)}
	func Release(conn *pgxpool.Conn){lifecycle.Release(conn)}`, true)
	source := fixture.modules.sources[0]
	uses := auditRawFile("sample", source.file, fixture.modules.info, func(expr ast.Expr) string {
		switch types.ExprString(expr) {
		case `"select 1"`:
			return "Read"
		case `"select pg_advisory_xact_lock(1)"`:
			return "Lock"
		}
		return "Write"
	}, nil)
	for _, row := range []struct {
		name, kind, class string
		forbidden         bool
	}{
		{"Write", "send", "Write", false}, {"Unnamed", "send", "Write", false},
		{"Read", "", "", false}, {"Lock", "", "", false},
		{"Begin", "send", "begin", false}, {"Copy", "send", "Copy", false},
		{"Unknown", "unknown", "", true}, {"Handle", "handle", "", false}, {"Release", "", "", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			var found []rawUse
			for _, use := range uses {
				if use.key.function == "sample."+row.name {
					found = append(found, use)
				}
			}
			if row.kind == "" {
				if len(found) != 0 {
					t.Errorf("harmless concrete method has raw obligations: %v", found)
				}
				return
			}
			if !slices.ContainsFunc(found, func(use rawUse) bool {
				return use.key.kind == row.kind && use.key.class == row.class && use.forbidden == row.forbidden &&
					(row.kind != "send" || use.direct)
			}) {
				t.Errorf("missing %s:%s forbidden=%t: %v", row.kind, row.class, row.forbidden, found)
			}
			if row.forbidden {
				reasons := map[rawUseKey]rawUseReason{}
				for _, use := range found {
					reason := reasons[use.key]
					reason.count++
					reason.reason = "A matching reason cannot clear an unknown concrete method."
					reasons[use.key] = reason
				}
				if failures := matchRawReasons(found, reasons); len(failures) == 0 {
					t.Error("matching reasons cleared an unknown concrete method")
				}
			}
		})
	}
}
