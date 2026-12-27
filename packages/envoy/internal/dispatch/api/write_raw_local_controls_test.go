//go:build !race

package api

import (
	"go/ast"
	"slices"
	"strings"
	"testing"
)

func TestRawLocalFlowsKeepOpaqueBoundaries(t *testing.T) {
	fixture := newRawGraphFixture()
	fixture.add(t, guardPGX, `package pgx
	type Tx interface { Exec(any,string) }
	func BeginFunc(ctx any,db interface{ Begin() },fn func(Tx)error)error { return nil }
	`, false)
	fixture.add(t, guardPGX+"/pgxpool", `package pgxpool
	type Conn struct{}
	func (*Conn) Exec(ctx any,sql string) {}
	type Pool struct{}
	func (*Pool) Begin() {}
	`, false)
	fixture.add(t, guardStore, `package store
	import "github.com/jackc/pgx/v5"
	import "github.com/jackc/pgx/v5/pgxpool"
	func Retain(*pgxpool.Conn) {}
	func Buffers() []*pgxpool.Conn { return nil }
	func BeginOn(ctx any,conn *pgxpool.Conn,options any)(pgx.Tx,error) { return nil,nil }
	`, true)
	fixture.add(t, guardModule+"internal/lookalike", `package lookalike
	import "github.com/jackc/pgx/v5"
	import "github.com/jackc/pgx/v5/pgxpool"
	func BeginOn(ctx any,conn *pgxpool.Conn,options any)(pgx.Tx,error) { return nil,nil }
	`, false)
	fixture.add(t, guardDispatch+"docs", `package docs
	import "github.com/jackc/pgx/v5"
	import "github.com/jackc/pgx/v5/pgxpool"
	import "github.com/sjawhar/envoy/internal/dispatch/store"
	import "github.com/sjawhar/envoy/internal/lookalike"
	type writer interface { Exec(any,string) }
	type box[T any] struct{}
	func (b *box[T]) Put(value T) { any(value).(writer).Exec(nil,"delete from rows") }
	func put[M ~map[writer]int](keys M,conn *pgxpool.Conn) { keys[conn]=1 }
	func send[C ~chan writer](channel C,conn *pgxpool.Conn) { channel<-conn }
	func spread[S ~[]*pgxpool.Conn](rows S,out writer) { for _,out=range rows {} }
	func body(conn *pgxpool.Conn,pool *pgxpool.Pool) {
		cache:=new(box[*pgxpool.Conn]);cache.Put(conn)
		buffer:=store.Buffers();buffer[0]=conn
		var alias func(*pgxpool.Conn)=store.Retain;alias(conn)
		begin:=pgx.BeginFunc;begin(nil,pool,nil)
		pgx.BeginFunc(args(pool))
	}
	func args(pool *pgxpool.Pool)(any,*pgxpool.Pool,func(pgx.Tx)error) { return nil,pool,nil }
	func local(conn *pgxpool.Conn) *pgxpool.Conn { another:=conn;return another }
	func localCaller(conn *pgxpool.Conn) { _=local(conn) }
	func calledAtStore(conn *pgxpool.Conn) { store.Retain(conn) }
	func BeginOn(ctx any,conn *pgxpool.Conn,options any)(pgx.Tx,error) { conn.Exec(ctx,"delete from rows");return nil,nil }
	func lookalikeCaller(conn *pgxpool.Conn) { BeginOn(nil,conn,nil);lookalike.BeginOn(nil,conn,nil);store.BeginOn(nil,conn,nil) }
	`, true)
	fixture.add(t, guardDispatch+"declarations", `package declarations
	import "github.com/jackc/pgx/v5/pgxpool"
	func Receive(conn *pgxpool.Conn) {}
	func Return(conn *pgxpool.Conn)*pgxpool.Conn { return conn }
	var Kept = Receive
	`, true)
	fixture.add(t, guardServer, `package main`, true)
	fixture.modules.listed[guardServer] = listedPackage{Deps: []string{guardStore, guardDispatch + "docs"}}
	s := makeWriteGuardGraph(newLockGraph(".", fixture.modules, map[string]string{}))
	uses := s.rawUses(func(source moduleSource) bool { return source.importPath == guardDispatch+"docs" })
	for _, row := range []struct{ owner, kind, target, role string }{
		{"docs.put", "unknown", "keys", "map key"},
		{"docs.send", "unknown", "channel", "channel"},
		{"docs.spread", "unknown", "rows", "range source"},
		{"docs.body", "transfer", "Put", "argument 0"},
		{"docs.body", "transfer", "pgxpool.Conn[0]", "assignment 0"},
		{"docs.body", "function", "Retain", "bound function"},
		{"docs.body", "send", "BeginFunc", "bound callback begin"},
		{"docs.body", "send", "BeginFunc", "receiver"},
		{"docs.calledAtStore", "transfer", "Retain", "argument 0"},
		{"docs.lookalikeCaller", "transfer", "lookalike.BeginOn", "argument 1"},
		{"docs.BeginOn", "send", "Exec", "receiver"},
	} {
		fn := s.named[row.owner]
		if fn == nil {
			t.Fatal("missing fixture " + row.owner)
		}
		if !slices.ContainsFunc(uses, func(use rawUse) bool {
			return use.key.function == rawAuditFunction(fn.object) && use.key.kind == row.kind && strings.Contains(use.key.target, row.target) && strings.Contains(use.key.role, row.role) && (row.kind != "unknown" || use.forbidden) && (row.kind != "send" || use.direct)
		}) {
			t.Errorf("missing %+v", row)
		}
	}
	for _, use := range uses {
		if use.key.function == rawAuditFunction(s.named["docs.localCaller"].object) {
			t.Errorf("transparent local flow refused: %s", rawUseLabel(use.key))
		}
		if use.key.function == rawAuditFunction(s.named["docs.lookalikeCaller"].object) && strings.Contains(use.key.target, guardDispatch+"docs.BeginOn") {
			t.Errorf("transparent local constructor look-alike refused at the call: %s", rawUseLabel(use.key))
		}
		if strings.Contains(use.key.target, guardStore+".BeginOn") {
			t.Errorf("recorded BeginOn refused: %s", rawUseLabel(use.key))
		}
	}
	fn := s.named["docs.body"]
	for _, call := range s.calls[fn] {
		if !guardMethod(s.called(call.Fun), guardDispatch+"docs.box", "Put") {
			continue
		}
		if len(call.Args) != 1 {
			t.Fatal("unexpected Put fixture")
		}
		if !slices.ContainsFunc(uses, func(use rawUse) bool { return use.at == ast.Node(call.Args[0]) && use.key.kind == "transfer" }) {
			t.Error("instantiated opaque generic argument escaped at its real argument")
		}
	}
	declarations := s.rawUses(func(source moduleSource) bool { return source.importPath == guardDispatch+"declarations" })
	if len(declarations) != 2 || !slices.ContainsFunc(declarations, func(use rawUse) bool {
		return use.key.kind == "function" && strings.Contains(use.key.target, "Receive")
	}) || !slices.ContainsFunc(declarations, func(use rawUse) bool {
		return use.key.kind == "transfer" && strings.Contains(use.key.target, "Kept")
	}) {
		t.Errorf("declarations counted as value uses or initializer obligations vanished: %v", declarations)
	}
}
