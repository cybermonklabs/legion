//go:build !race

package api

import (
	"slices"
	"strings"
	"testing"
)

func TestRawRetryBoundariesCannotBeClearedByReasons(t *testing.T) {
	fixture := newRawGraphFixture()
	fixture.add(t, guardPGX+"/pgxpool", `package pgxpool;type Conn struct{};func(*Conn)Exec(any,string){}`, false)
	fixture.add(t, guardDispatch+"docs", `package docs
	import "github.com/jackc/pgx/v5/pgxpool"
	type writer interface{Exec(any,string)}
	func named(writer){}
	func variadic(...*pgxpool.Conn){}
	func Slice(conn *pgxpool.Conn){_= []writer{conn}}
	func Array(conn *pgxpool.Conn){_= [1]writer{conn}}
	func MapKey(conn *pgxpool.Conn){_= map[writer]int{conn:1}}
	func MapValue(conn *pgxpool.Conn){_= map[string]writer{"one":conn}}
	func Channel(conn *pgxpool.Conn){ch:=make(chan writer,1);ch<-conn}
	func Pointer(conn *pgxpool.Conn){var value writer;pointer:=&value;*pointer=conn}
	func Variadic(conn *pgxpool.Conn){variadic(conn)}
	func Unresolved(conn *pgxpool.Conn,send func(writer)){send(conn)}
	func Named(conn *pgxpool.Conn){named(conn)}
	func NamedField(conn *pgxpool.Conn){_=struct{conn *pgxpool.Conn}{conn}}
	func Resolved(conn *pgxpool.Conn){send:=named;send(conn)}
	`, true)
	fixture.add(t, guardServer, `package main`, true)
	fixture.modules.listed[guardServer] = listedPackage{Deps: []string{guardDispatch + "docs"}}
	s := makeWriteGuardGraph(newLockGraph(".", fixture.modules, map[string]string{}))
	all := s.rawUses(func(source moduleSource) bool { return source.importPath == guardDispatch+"docs" })
	for _, row := range []struct {
		name, role string
		hard       bool
	}{
		{"Slice", "element", true}, {"Array", "element", true}, {"MapKey", "map key", true}, {"MapValue", "map value", true},
		{"Channel", "channel", true}, {"Pointer", "assignment", true}, {"Variadic", "argument 0", true}, {"Unresolved", "argument 0", true},
		{"Named", "argument 0", false}, {"NamedField", "field conn", false}, {"Resolved", "argument 0", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			root := s.named["docs."+row.name]
			if root == nil {
				t.Fatal("missing boundary fixture")
			}
			var uses []rawUse
			for _, use := range all {
				if use.key.function == rawAuditFunction(root.object) {
					uses = append(uses, use)
				}
			}
			if len(uses) == 0 {
				t.Fatal("boundary fixture has no audited use")
			}
			reasons := map[rawUseKey]rawUseReason{}
			for _, use := range uses {
				reason := reasons[use.key]
				reason.count++
				reason.reason = "The use has an exact matching reason."
				reasons[use.key] = reason
			}
			findings := s.rawRetryAudit(uses, map[*lockFunction]bool{root: true}, reasons)
			matched := slices.ContainsFunc(findings, func(d guardDiagnostic) bool {
				return strings.Contains(d.why, "opaque raw boundary") && slices.ContainsFunc(uses, func(use rawUse) bool { return use.at == d.at && strings.Contains(use.key.role, row.role) })
			})
			if matched != row.hard {
				t.Errorf("hard boundary=%t want %t: %v", matched, row.hard, findings)
			}
			if !row.hard && len(findings) != 0 {
				s.report(t, findings)
			}
			if got := s.rawEntryAudit(uses, nil, reasons); len(got) != 0 {
				s.report(t, got)
			}
			if got := s.rawRetryAudit(uses, nil, nil); len(got) != 0 {
				s.report(t, got)
			}
		})
	}
}

func TestRawGenericStorageStaysForbidden(t *testing.T) {
	fixture := newRawGraphFixture()
	fixture.add(t, guardPGX+"/pgxpool", `package pgxpool;type Conn struct{}`, false)
	fixture.add(t, guardDispatch+"docs", `package docs
	import "github.com/jackc/pgx/v5/pgxpool"
	func GenericMap[T ~map[*pgxpool.Conn]int](values T, conn *pgxpool.Conn){values[conn]=1}
	func GenericChannel[T ~chan *pgxpool.Conn](values T, conn *pgxpool.Conn){values<-conn}
	`, true)
	fixture.add(t, guardServer, `package main`, true)
	fixture.modules.listed[guardServer] = listedPackage{Deps: []string{guardDispatch + "docs"}}
	s := makeWriteGuardGraph(newLockGraph(".", fixture.modules, map[string]string{}))
	all := s.rawUses(func(source moduleSource) bool { return source.importPath == guardDispatch+"docs" })
	for _, row := range []struct{ name, role string }{{"GenericMap", "map key"}, {"GenericChannel", "channel"}} {
		t.Run(row.name, func(t *testing.T) {
			root := s.named["docs."+row.name]
			if root == nil {
				t.Fatal("missing generic storage fixture")
			}
			var uses []rawUse
			reasons := map[rawUseKey]rawUseReason{}
			for _, use := range all {
				if use.key.function == rawAuditFunction(root.object) {
					uses = append(uses, use)
					reason := reasons[use.key]
					reason.count++
					reason.reason = "The use has an exact matching reason."
					reasons[use.key] = reason
				}
			}
			for _, reasonTable := range []map[rawUseKey]rawUseReason{nil, reasons} {
				entry := s.rawEntryAudit(uses, nil, reasonTable)
				retry := s.rawRetryAudit(uses, map[*lockFunction]bool{root: true}, reasonTable)
				matched := slices.ContainsFunc(uses, func(use rawUse) bool {
					return use.key.role == row.role && use.key.kind == "unknown" && use.forbidden && use.retryBoundary != "" &&
						slices.ContainsFunc(entry, func(d guardDiagnostic) bool {
							return d.at == use.at && strings.Contains(d.why, "unclassified or embedded raw handle")
						}) &&
						slices.ContainsFunc(retry, func(d guardDiagnostic) bool { return d.at == use.at && strings.Contains(d.why, "opaque raw boundary") }) &&
						slices.ContainsFunc(retry, func(d guardDiagnostic) bool {
							return d.at == use.at && strings.Contains(d.why, "unclassified or direct raw operation")
						})
				})
				if !matched {
					t.Fatalf("generic storage lost its hard entry or retry refusal: uses=%v entry=%v retry=%v", uses, entry, retry)
				}
			}
		})
	}
}

func TestRetryGuardRejectsRawBeginsWithMatchingReasons(t *testing.T) {
	fixture := newRawGraphFixture()
	fixture.add(t, guardPGX, `package pgx
	type Tx interface{Rollback(any)error}
	type Conn struct{}
	type TxOptions struct{AccessMode string}
	const ReadOnly="read only"
	func(*Conn)Begin(any)(Tx,error){return nil,nil}
	func(*Conn)BeginTx(any,TxOptions)(Tx,error){return nil,nil}
	func BeginFunc(ctx any,conn *Conn,run func(Tx)error)error{return nil}`, false)
	fixture.add(t, guardStore, `package store
	import "github.com/jackc/pgx/v5"
	func Open(conn *pgx.Conn){conn.Begin(nil)}`, true)
	fixture.add(t, guardRegistry, `package advisorystore
	import "github.com/jackc/pgx/v5"
	func Open(){conn:=new(pgx.Conn);conn.Begin(nil)}`, true)
	fixture.add(t, guardServer, `package main
	import "github.com/jackc/pgx/v5"
	import "github.com/sjawhar/envoy/internal/dispatch/store"
	import "github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"
	func Direct(){conn:=new(pgx.Conn);conn.Begin(nil)}
	func Named(){conn:=new(pgx.Conn);pgx.BeginFunc(nil,conn,func(tx pgx.Tx)error{return nil})}
	func Unnamed(){conn:=new(pgx.Conn);pgx.BeginFunc(nil,conn,func(pgx.Tx)error{return nil})}
	func ReadOnly(){conn:=new(pgx.Conn);conn.BeginTx(nil,pgx.TxOptions{AccessMode:pgx.ReadOnly})}
	func Recorded(){conn:=new(pgx.Conn);store.Open(conn);advisorystore.Open()}`, true)
	fixture.modules.listed[guardServer] = listedPackage{Deps: []string{guardStore, guardRegistry}}
	s := makeWriteGuardGraph(newLockGraph(".", fixture.modules, map[string]string{}))
	for _, row := range []struct {
		name string
		want bool
	}{{"Direct", true}, {"Named", true}, {"Unnamed", false}, {"ReadOnly", false}, {"Recorded", false}} {
		t.Run(row.name, func(t *testing.T) {
			root := s.named["main."+row.name]
			if root == nil {
				t.Fatal("missing raw begin fixture")
			}
			findings := s.attemptRework([]*lockFunction{root}, map[guardSite]string{root.guardSite(): "A reason cannot authorize a handler's raw begin."})
			matched := slices.ContainsFunc(findings, func(d guardDiagnostic) bool {
				return d.fn == root && strings.Contains(d.why, "a write handler begins a raw transaction")
			})
			if matched != row.want {
				t.Errorf("raw begin refusal=%t want %t: %v", matched, row.want, findings)
			}
			if !row.want && len(findings) != 0 {
				s.report(t, findings)
			}
		})
	}
}

func TestRawAssertionsKeepConcreteAndInterfaceOrigins(t *testing.T) {
	fixture := newRawGraphFixture()
	fixture.add(t, guardPGX, `package pgx;type Tx interface{Rollback(any)error}`, false)
	fixture.add(t, guardPGX+"/pgxpool", `package pgxpool
	import "github.com/jackc/pgx/v5"
	type Conn struct{}
	func(*Conn)Exec(ctx any,sql string){}
	func(*Conn)Begin(ctx any)(pgx.Tx,error){return nil,nil}`, false)
	fixture.add(t, guardServer, `package main
	import "github.com/jackc/pgx/v5"
	import "github.com/jackc/pgx/v5/pgxpool"
	type writer interface{Exec(any,string)}
	func ConcreteWrite(value any){value.(*pgxpool.Conn).Exec(nil,"delete from rows")}
	func ConcreteBegin(value any){value.(*pgxpool.Conn).Begin(nil)}
	func InterfaceWrite(){conn:=new(pgxpool.Conn);var value any=conn;value.(writer).Exec(nil,"delete from rows")}
	func InterfaceBegin(){conn:=new(pgxpool.Conn);var value any=conn;value.(interface{Begin(any)(pgx.Tx,error)}).Begin(nil)}`, true)
	s := makeWriteGuardGraph(newLockGraph(".", fixture.modules, map[string]string{}))
	for _, name := range []string{"ConcreteWrite", "ConcreteBegin", "InterfaceWrite", "InterfaceBegin"} {
		t.Run(name, func(t *testing.T) {
			root := s.named["main."+name]
			if root == nil {
				t.Fatal("missing assertion fixture")
			}
			reached := s.writeRouteReach([]*lockFunction{root})
			for guard, findings := range map[string][]guardDiagnostic{
				"entry": s.oneWayIn([]*lockFunction{root}, reached, nil),
				"retry": s.attemptRework([]*lockFunction{root}, nil),
			} {
				if !slices.ContainsFunc(findings, func(d guardDiagnostic) bool {
					return d.fn == root && (strings.Contains(d.why, "raw write") || strings.Contains(d.why, "write on a separate pool") ||
						strings.Contains(d.why, "raw transaction"))
				}) {
					t.Errorf("%s lost %s assertion origin: %v", guard, name, findings)
				}
			}
		})
	}
}
