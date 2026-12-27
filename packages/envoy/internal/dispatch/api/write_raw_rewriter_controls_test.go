//go:build !race

package api

import (
	"slices"
	"strings"
	"testing"
)

func TestRawQueryRewritersKeepUnknownSQL(t *testing.T) {
	fixture := newRawGraphFixture()
	fixture.add(t, guardPGX, `package pgx
	type Conn struct{}
	type Batch struct{}
	func (*Batch) Queue(sql string,args ...any) {}
	type NamedArgs map[string]any
	func (NamedArgs) RewriteQuery(any,*Conn,string,[]any)(string,[]any,error) { return "",nil,nil }
	type StrictNamedArgs map[string]any
	func (StrictNamedArgs) RewriteQuery(any,*Conn,string,[]any)(string,[]any,error) { return "",nil,nil }
	`, false)
	fixture.add(t, guardPGX+"/pgxpool", `package pgxpool
	import "github.com/jackc/pgx/v5"
	type Conn struct{}
	func (*Conn) Exec(ctx any,sql string,args ...any) {}
	func (*Conn) SendBatch(ctx any,batch *pgx.Batch) {}
	`, false)
	fixture.add(t, guardStore, `package store
	type Pool struct{}
	func (*Pool) Exec(ctx any,sql string,args ...any) {}
	`, true)
	fixture.add(t, guardDispatch+"docs", `package docs
	import "github.com/jackc/pgx/v5"
	import "github.com/jackc/pgx/v5/pgxpool"
	import "github.com/sjawhar/envoy/internal/dispatch/store"
	type rewriter struct{}
	func (rewriter) RewriteQuery(any,*pgx.Conn,string,[]any)(string,[]any,error) { return "delete from rows",nil,nil }
	func Raw() { conn:=new(pgxpool.Conn);conn.Exec(nil,"select 1",rewriter{}) }
	func RawBatch() { conn:=new(pgxpool.Conn);batch:=&pgx.Batch{};batch.Queue("begin");batch.Queue("select 1",rewriter{});batch.Queue("commit");conn.SendBatch(nil,batch) }
	func Read() { conn:=new(pgxpool.Conn);conn.Exec(nil,"select 1") }
	func Named() { conn:=new(pgxpool.Conn);conn.Exec(nil,"select 1",pgx.NamedArgs{}) }
	func Strict() { conn:=new(pgxpool.Conn);conn.Exec(nil,"select 1",pgx.StrictNamedArgs{}) }
	func Recorded() { db:=new(store.Pool);db.Exec(nil,"select 1",rewriter{}) }
	`, true)
	fixture.add(t, guardServer, `package main`, true)
	fixture.modules.listed[guardServer] = listedPackage{Deps: []string{guardStore, guardDispatch + "docs"}}
	s := makeWriteGuardGraph(newLockGraph(".", fixture.modules, map[string]string{}))
	uses := s.rawUses(func(source moduleSource) bool { return source.importPath == guardDispatch+"docs" })
	for _, name := range []string{"Raw", "RawBatch", "Read", "Named", "Strict", "Recorded"} {
		root := s.named["docs."+name]
		if root == nil {
			t.Fatal("missing fixture " + name)
		}
		reached := s.writeRouteReach([]*lockFunction{root})
		var checked []*lockFunction
		for fn := range reached {
			checked = append(checked, fn)
		}
		want := name == "Raw" || name == "RawBatch"
		for guard, findings := range map[string][]guardDiagnostic{
			"entry": s.oneWayIn(checked, reached, nil),
			"retry": s.attemptRework([]*lockFunction{root}, nil),
		} {
			unknown := slices.ContainsFunc(findings, func(d guardDiagnostic) bool {
				return d.fn == root && strings.Contains(d.why, "SQL whose class cannot be determined")
			})
			if want && !unknown {
				t.Errorf("%s missed %s's rewritten SQL: %v", guard, name, findings)
			}
			if !want && len(findings) != 0 {
				t.Errorf("%s refused %s: %v", guard, name, findings)
			}
		}
		if name == "RawBatch" {
			continue
		}
		direct := slices.ContainsFunc(uses, func(use rawUse) bool {
			return use.key.function == rawAuditFunction(root.object) && use.direct && use.key.class == "unknown"
		})
		if direct != want {
			t.Errorf("%s direct unknown=%t, want %t", name, direct, want)
		}
	}
}
