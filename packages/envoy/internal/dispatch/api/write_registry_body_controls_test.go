//go:build !race

package api

import (
	"slices"
	"strings"
	"testing"
)

func TestRetryGuardReadsStoredRegistrySenders(t *testing.T) {
	fixture := newRawGraphFixture()
	fixture.add(t, guardPGX, `package pgx;type Batch struct{};type BatchResults interface{Exec();Query();QueryRow()}`, false)
	fixture.add(t, guardPGX+"/pgxpool", `package pgxpool
	import "github.com/jackc/pgx/v5"
	type Conn struct{}
	func(*Conn)Exec(ctx any,sql string){}
	func(*Conn)Query(ctx any,sql string){}
	func(*Conn)QueryRow(ctx any,sql string){}
	func(*Conn)SendBatch(ctx any,batch *pgx.Batch)pgx.BatchResults{return nil}`, false)
	fixture.add(t, guardRegistry, `package advisorystore
	import "github.com/jackc/pgx/v5/pgxpool"
	import "github.com/jackc/pgx/v5"
	type Execer interface{Exec(any,string);BatchSender}
	type RowQuerier interface{QueryRow(any,string)}
	type BatchSender interface{SendBatch(any,*pgx.Batch)pgx.BatchResults}
	type RowSender interface{RowQuerier;BatchSender}
	type Querier interface{Query(any,string);BatchSender}
	func ThroughExecer(q Execer){q.Exec(nil,"select 1")}
	func ThroughRowQuerier(q RowQuerier){q.QueryRow(nil,"select 1")}
	func ThroughBatchSender(q BatchSender){q.SendBatch(nil,nil)}
	func ThroughRowSender(q RowSender){q.QueryRow(nil,"select 1")}
	func ThroughQuerier(q Querier){q.Query(nil,"select 1")}
	type Stored struct{conn *pgxpool.Conn}
	func(s *Stored)Write(){s.conn.Exec(nil,"delete from rows")}
	func Formal(conn *pgxpool.Conn){conn.Exec(nil,"select 1")}
	type Batch struct{}
	func(*Batch)Send(ctx any,conn *pgxpool.Conn,batch any){conn.Exec(ctx,"select 1")}
	func Forward(conn *pgxpool.Conn){var locks Batch;locks.Send(nil,conn,nil)}
	var stored *pgxpool.Conn
	func Reassigned(conn *pgxpool.Conn){conn=stored;conn.Exec(nil,"delete from rows")}`, true)
	fixture.add(t, guardServer, `package main
	import "github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"
	func Handler(value *advisorystore.Stored){value.Write()}`, true)
	fixture.modules.listed[guardServer] = listedPackage{Deps: []string{guardRegistry}}
	s := makeWriteGuardGraph(newLockGraph(".", fixture.modules, map[string]string{}))
	findings := s.attemptRework([]*lockFunction{s.named["main.Handler"]}, nil)
	if !slices.ContainsFunc(findings, func(d guardDiagnostic) bool {
		return d.fn == s.named["advisorystore.Stored.Write"] && strings.Contains(d.why, "write on a separate pool")
	}) {
		t.Errorf("stored registry sender escaped retry judgment: %v", findings)
	}
	for _, name := range []string{"advisorystore.Stored.Write", "advisorystore.Formal", "advisorystore.Forward", "advisorystore.Reassigned",
		"advisorystore.ThroughExecer", "advisorystore.ThroughRowQuerier", "advisorystore.ThroughBatchSender", "advisorystore.ThroughRowSender", "advisorystore.ThroughQuerier"} {
		fn := s.named[name]
		found := false
		for _, call := range s.calls[fn] {
			if f := s.called(call.Fun); f == nil || f.Name() != "Exec" && f.Name() != "Send" && f.Name() != "SendBatch" && f.Name() != "Query" && f.Name() != "QueryRow" {
				continue
			}
			found = true
			want := name == "advisorystore.Formal" || name == "advisorystore.Forward" || strings.Contains(name, ".Through")
			if got := s.registryFormalSend(fn, call); got != want {
				t.Errorf("%s formal=%t want %t", name, got, want)
			}
		}
		if !found {
			t.Fatal("missing stored/formal send " + name)
		}
	}
}

func TestRegistryCensusRejectsNotificationEffects(t *testing.T) {
	for _, row := range []struct {
		sql  string
		want bool
	}{
		{"select 1", true},
		{"select pg_advisory_xact_lock(1)", true},
		{"select pg_notify('changed','')", false},
		{"with x as (select pg_notify('changed','')) select 1", false},
		{"notify changed", false},
		{"delete from rows", false},
	} {
		if got := registryStatementSafe(row.sql); got != row.want {
			t.Errorf("%q safe=%t want %t", row.sql, got, row.want)
		}
	}
}
