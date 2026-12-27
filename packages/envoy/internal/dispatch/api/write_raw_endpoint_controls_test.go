//go:build !race

package api

import (
	"strings"
	"testing"
)

func TestRawCompactionCallbackMustReceiveItsAcquiredConnection(t *testing.T) {
	body := `func (p *PgVersioned) Callback(db *store.Pool) {
		pool,_:=db.Compaction()
		p.lockRoom(nil,"",true,pool,func(conn *pgxpool.Conn)error{conn.Exec(nil,"callback");return nil})
	}`
	s := rawSourcesFixture(t, body, func(source string) string {
		return strings.Replace(source, "return fn(conn)", "_ = conn; return fn(new(pgxpool.Conn))", 1)
	})
	fn := s.named["docs.PgVersioned.Callback"]
	if fn == nil {
		t.Fatal("missing callback fixture")
	}
	found := false
	for _, use := range s.rawUses(func(source moduleSource) bool { return source.importPath == guardDispatch+"docs" }) {
		if !use.direct || use.key.function != rawAuditFunction(fn.object) {
			continue
		}
		found = true
		if resource, proved, cause := s.rawSourceDetails(use.receiver); proved {
			t.Errorf("wrong callback connection was proved as %q (%s)", resource, cause)
		}
	}
	if !found {
		t.Fatal("no callback send")
	}
}

func TestRawEndpointRequiresItsBudgetAndLifetime(t *testing.T) {
	const processes = `package processes
	import "github.com/jackc/pgx/v5/pgxpool"
	import "github.com/sjawhar/envoy/internal/dispatch/store"
	func Register(db *store.Pool) {
		config:=db.Config()
		config.MaxConns=store.RegistryPoolSize()
		config.MinConns=0
		config.MinIdleConns=0
		pool,_:=pgxpool.NewWithConfig(nil,config)
		conn,_:=pool.Acquire(nil)
		conn.Exec(nil,"registry")
	}`
	const freeze = `package hnswfreeze
	import "github.com/jackc/pgx/v5"
	import "github.com/sjawhar/envoy/internal/dispatch/store"
	type Worker struct{Pool *store.Pool}
	func(w *Worker)Pass(){config:=w.Pool.Config().ConnConfig;conn,_:=pgx.ConnectConfig(nil,config);defer conn.Close(nil);conn.Exec(nil,"freeze")}`
	for _, row := range []struct {
		name, path, body, old, replacement, resource string
		want                                         bool
	}{
		{name: "registry", path: "processes", body: processes, resource: "process registry", want: true},
		{name: "registry changed size", path: "processes", body: processes, old: "store.RegistryPoolSize()", replacement: "int32(99)"},
		{name: "freeze", path: "hnswfreeze", body: freeze, resource: "HNSW freeze", want: true},
		{name: "freeze not closed", path: "hnswfreeze", body: freeze, old: "defer conn.Close(nil);", replacement: ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			fixture := newRawGraphFixture()
			fixture.add(t, guardPGX, `package pgx;type Conn struct{};type ConnConfig struct{};func ConnectConfig(any,*ConnConfig)(*Conn,error){return nil,nil};func(*Conn)Close(any)error{return nil};func(*Conn)Exec(any,string){}`, false)
			fixture.add(t, guardPGX+"/pgxpool", `package pgxpool
			import "github.com/jackc/pgx/v5"
			type Pool struct{};type Conn struct{};type Config struct{MaxConns,MinConns,MinIdleConns int32;ConnConfig *pgx.ConnConfig}
			func NewWithConfig(any,*Config)(*Pool,error){return nil,nil};func(*Pool)Acquire(any)(*Conn,error){return nil,nil};func(*Conn)Exec(any,string){}`, false)
			fixture.add(t, guardStore, `package store
			import "github.com/jackc/pgx/v5/pgxpool"
			type Pool struct{};func(*Pool)Config()*pgxpool.Config{return nil};func RegistryPoolSize()int32{return 1}`, true)
			body := row.body
			if row.old != "" {
				body = strings.Replace(body, row.old, row.replacement, 1)
			}
			fixture.add(t, guardDispatch+row.path, body, true)
			fixture.add(t, guardServer, `package main`, true)
			fixture.modules.listed[guardServer] = listedPackage{Deps: []string{guardStore, guardDispatch + row.path}}
			s := makeWriteGuardGraph(newLockGraph(".", fixture.modules, map[string]string{}))
			found := false
			for _, use := range s.rawUses(func(source moduleSource) bool { return source.importPath == guardDispatch+row.path }) {
				if !use.direct || use.key.class == "begin" {
					continue
				}
				found = true
				resource, proved, cause := s.rawSourceDetails(use.receiver)
				if proved != row.want || proved && resource != row.resource {
					t.Errorf("resource=%q proved=%t want %q %t: %s", resource, proved, row.resource, row.want, cause)
				}
			}
			if !found {
				t.Fatal("no endpoint write")
			}
		})
	}
}
