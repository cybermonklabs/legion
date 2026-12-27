//go:build !race

package api

import (
	"strings"
	"testing"
)

func TestRawForAllRequiresTheReservedBacking(t *testing.T) {
	const source = `package store
	import "errors"
	import "fmt"
	import "slices"
	import "sync"
	import "github.com/jackc/pgx/v5/pgxpool"
	type LeasePool struct{pool *pgxpool.Pool}
	func(p *LeasePool)Acquire(ctx any)(*pgxpool.Conn,error){return p.pool.Acquire(ctx)}
	type LeaseCallers struct{pool,spare LeasePool;shared *pgxpool.Pool;mu sync.Mutex;reserved,refused []string}
	type poolSizes struct{Leases int}
	type Pool struct{leases,shared *pgxpool.Pool;sizes poolSizes;leaseCallers *LeaseCallers}
	func(p *Pool)openSeparateLocked(field **pgxpool.Pool,size int,name,app string,hook any)(*pgxpool.Pool,error){return nil,nil}
	func(p *Pool)Leases()(*LeaseCallers,error){
		if p.leaseCallers==nil{
			leases,err:=p.openSeparateLocked(&p.leases,p.sizes.Leases,"loop leases","",nil)
			if err!=nil{return nil,err}
			p.leaseCallers=&LeaseCallers{pool:LeasePool{pool:leases}}
		}
		return p.leaseCallers,nil
	}
	func(c *LeaseCallers)For(name string)(*LeasePool,error){
		c.mu.Lock()
		defer c.mu.Unlock()
		if slices.Contains(c.reserved,name){return nil,errors.New("reserved already")}
		c.reserved=append(c.reserved,name)
		return &c.pool,nil
	}
	func(c *LeaseCallers)ForAll(names ...string)(*pgxpool.Pool,error){
		if len(names)==0{return nil,errors.New("reserve the lease pool: no caller named")}
		for _,name:=range names{if _,err:=c.For(name);err!=nil{return nil,fmt.Errorf("reserve the lease pool for %s: %w",name,err)}}
		return c.pool.pool,nil
	}
	func unreserved(string)(*LeasePool,error){return nil,nil}
	func other(c *LeaseCallers)*LeaseCallers{return c}
	func otherCallers(c *LeaseCallers)(*LeaseCallers,error){return c,nil}
	func change(*string){}
	func(p *Pool)sharedPair()(*pgxpool.Pool,error){return p.shared,nil}
	func(c *LeaseCallers)elsewhere()(*pgxpool.Pool,error){return c.shared,nil}
	func(c *LeaseCallers)another()(LeasePool,error){return c.spare,nil}
	var _=errors.New
	var _=fmt.Errorf`
	for _, row := range []struct {
		name, old, replacement string
		want, single           bool
	}{
		{name: "reserved group", want: true, single: true},
		{name: "other names and messages", old: `for _,name:=range names{if _,err:=c.For(name);err!=nil{return nil,fmt.Errorf("reserve the lease pool for %s: %w",name,err)}}`, replacement: `for _,caller:=range names{if _,failed:=c.For(caller);failed!=nil{return nil,fmt.Errorf("lease %s: %w",caller,failed)}}`, want: true, single: true},
		{name: "unwrapped refusal", old: `if _,err:=c.For(name);err!=nil{return nil,fmt.Errorf("reserve the lease pool for %s: %w",name,err)}`, replacement: "if _,err:=c.For(name);err!=nil{return nil,err}", want: true, single: true},
		{name: "zero first", old: "len(names)==0", replacement: "0==len(names)", want: true, single: true},
		{name: "other reservation message", old: `errors.New("reserved already")`, replacement: `fmt.Errorf("%s has reserved",name)`, want: true, single: true},
		{name: "nothing reserved", old: "c.reserved=append(c.reserved,name)", replacement: "_=append(c.reserved,name)", single: true},
		{name: "reservation kept elsewhere", old: "c.reserved=append(c.reserved,name)", replacement: "c.refused=append(c.reserved,name)", single: true},
		{name: "other name kept", old: "c.reserved=append(c.reserved,name)", replacement: `c.reserved=append(c.reserved,"other")`, single: true},
		{name: "second reservation of a name", old: `if slices.Contains(c.reserved,name){return nil,errors.New("reserved already")}`, replacement: `if slices.Contains(c.refused,name){return nil,errors.New("reserved already")}`, single: true},
		{name: "reservation without its lock", old: "c.mu.Lock()", replacement: "c.mu.TryLock()", single: true},
		{name: "reservation of the spare pool", old: "return &c.pool,nil", replacement: "return &c.spare,nil", single: true},
		{name: "spare pool returned", old: "return c.pool.pool,nil", replacement: "return c.spare.pool,nil", single: true},
		{name: "slot replaced by a pair", old: "func(c *LeaseCallers)elsewhere()", replacement: "func(c *LeaseCallers)Swap(){c.pool.pool,_=c.elsewhere()};func(c *LeaseCallers)elsewhere()"},
		{name: "lease replaced by a pair", old: "func(c *LeaseCallers)another()", replacement: "func(c *LeaseCallers)Swap(){c.pool,_=c.another()};func(c *LeaseCallers)another()"},
		{name: "opened pool replaced by a pair", old: "if err!=nil{return nil,err}", replacement: "if err!=nil{return nil,err};leases,err=p.sharedPair()"},
		{name: "shared return", old: "return c.pool.pool,nil", replacement: "return c.shared,nil", single: true},
		{name: "no reservation", old: "if _,err:=c.For(name);err!=nil", replacement: "if _,err:=unreserved(name);err!=nil", single: true},
		{name: "empty names allowed", old: `if len(names)==0{return nil,errors.New("reserve the lease pool: no caller named")}`, replacement: `if false{return nil,errors.New("reserve the lease pool: no caller named")}`, single: true},
		{name: "empty first name checked", old: "len(names)==0", replacement: "len(names[0])==0", single: true},
		{name: "ignored reservation error", old: `if _,err:=c.For(name);err!=nil{return nil,fmt.Errorf("reserve the lease pool for %s: %w",name,err)}`, replacement: "_,_=c.For(name)", single: true},
		{name: "cleared reservation error", old: `if _,err:=c.For(name);err!=nil{return nil,fmt.Errorf("reserve the lease pool for %s: %w",name,err)}`, replacement: "if _,err:=c.For(name);err!=nil{err=nil;return nil,err}", single: true},
		{name: "shared pool written into the slot", old: "return c.pool.pool,nil", replacement: "c.pool.pool=c.shared;return c.pool.pool,nil"},
		{name: "receiver replaced", old: "return c.pool.pool,nil", replacement: "c=&LeaseCallers{pool:LeasePool{pool:c.shared}};return c.pool.pool,nil"},
		{name: "receiver replaced by a call", old: "return c.pool.pool,nil", replacement: "c=other(c);return c.pool.pool,nil", single: true},
		{name: "receiver replaced by a pair", old: "return c.pool.pool,nil", replacement: "c,_=otherCallers(c);return c.pool.pool,nil", single: true},
		{name: "receiver replaced before the loop", old: `if len(names)==0{return nil,errors.New("reserve the lease pool: no caller named")}`, replacement: `if len(names)==0{return nil,errors.New("reserve the lease pool: no caller named")};c,_=otherCallers(c)`, single: true},
		{name: "other receiver reserved", old: "c.For(name)", replacement: "other(c).For(name)", single: true},
		{name: "name replaced", old: "for _,name:=range names{", replacement: `for _,name:=range names{name="other";`, single: true},
		{name: "name changed through its address", old: "for _,name:=range names{", replacement: "for _,name:=range names{change(&name);", single: true},
		{name: "other name reserved", old: "c.For(name)", replacement: `c.For("other")`, single: true},
		{name: "only the first name", old: `for _,name:=range names{if _,err:=c.For(name);err!=nil{return nil,fmt.Errorf("reserve the lease pool for %s: %w",name,err)}}`, replacement: `for i,name:=range names{if i==0{if _,err:=c.For(name);err!=nil{return nil,fmt.Errorf("reserve the lease pool for %s: %w",name,err)}}}`, single: true},
		{name: "some names skipped", old: "for _,name:=range names{", replacement: `for _,name:=range names{if name=="x"{continue};`, single: true},
		{name: "stopped before the end", old: `for _,name:=range names{if _,err:=c.For(name);err!=nil{return nil,fmt.Errorf("reserve the lease pool for %s: %w",name,err)}}`, replacement: `for _,name:=range names{if _,err:=c.For(name);err!=nil{return nil,fmt.Errorf("reserve the lease pool for %s: %w",name,err)};break}`, single: true},
		{name: "early shared return", old: `if len(names)==0{return nil,errors.New("reserve the lease pool: no caller named")}`, replacement: `if len(names)==0{return nil,errors.New("reserve the lease pool: no caller named")};if len(names)>9{return c.shared,nil}`, single: true},
		{name: "shared constructor", old: "p.leaseCallers=&LeaseCallers{pool:LeasePool{pool:leases}}", replacement: "_=leases;p.leaseCallers=&LeaseCallers{pool:LeasePool{pool:p.shared}}"},
		{name: "wrong pool slot", old: "&p.leases,p.sizes.Leases", replacement: "&p.shared,p.sizes.Leases"},
		{name: "wrong budget", old: `p.sizes.Leases,"loop leases"`, replacement: `99,"loop leases"`},
	} {
		t.Run(row.name, func(t *testing.T) {
			fixture := newRawGraphFixture()
			fixture.add(t, "errors", `package errors;func New(string)error{return nil}`, false)
			fixture.add(t, "fmt", `package fmt;func Errorf(string,...any)error{return nil}`, false)
			fixture.add(t, "slices", `package slices;func Contains[S ~[]E,E comparable](s S,v E)bool{return false}`, false)
			fixture.add(t, "sync", `package sync;type Mutex struct{};func(*Mutex)Lock(){};func(*Mutex)Unlock(){};func(*Mutex)TryLock()bool{return false}`, false)
			fixture.add(t, guardPGX+"/pgxpool", `package pgxpool;type Pool struct{};type Conn struct{};func(*Pool)Acquire(any)(*Conn,error){return nil,nil};func(*Conn)Exec(any,string){}`, false)
			body := source
			if row.old != "" {
				if strings.Count(body, row.old) != 1 {
					t.Fatalf("mutation anchor found %d times", strings.Count(body, row.old))
				}
				body = strings.Replace(body, row.old, row.replacement, 1)
			}
			fixture.add(t, guardStore, body, true)
			fixture.add(t, guardDispatch+"duty", `package duty
			import "github.com/sjawhar/envoy/internal/dispatch/store"
			func Send(callers *store.LeaseCallers){pool,_:=callers.ForAll("one","two");conn,_:=pool.Acquire(nil);conn.Exec(nil,"write")}
			func Single(lease *store.LeasePool){conn,_:=lease.Acquire(nil);conn.Exec(nil,"single")}`, true)
			fixture.add(t, guardServer, `package main`, true)
			fixture.modules.listed[guardServer] = listedPackage{Deps: []string{guardStore, guardDispatch + "duty"}}
			s := makeWriteGuardGraph(newLockGraph(".", fixture.modules, map[string]string{}))
			found := map[string]bool{}
			for _, use := range s.rawUses(func(source moduleSource) bool { return source.importPath == guardDispatch+"duty" }) {
				if !use.direct {
					continue
				}
				found[use.key.function] = true
				want := row.want
				if strings.HasSuffix(use.key.function, ".Single") {
					want = row.single
				}
				resource, proved, cause := s.rawSourceDetails(use.receiver)
				if proved != want || proved && resource != "loop leases" {
					t.Errorf("%s: resource=%q proved=%t want %t: %s", use.key.function, resource, proved, want, cause)
				}
			}
			for _, name := range []string{guardDispatch + "duty.Send", guardDispatch + "duty.Single"} {
				if !found[name] {
					t.Errorf("no direct lease write in %s", name)
				}
			}
		})
	}
}
