//go:build !race

package api

import (
	"strings"
	"testing"
)

func TestRawFactoryFunctionArgumentsKeepEverySupplier(t *testing.T) {
	const body = `
	type leaseCall func(connectionSource)
	func Exclusive(source connectionSource) { conn,_:=source.Acquire(nil);conn.Exec(nil,"forwarded") }
	func second(call leaseCall,source connectionSource) { call(source) }
	func first(call leaseCall,source connectionSource) { second(call,source) }
	func Run(lease *store.LeasePool,db *store.Pool) { first(Exclusive,lease);_=db }
	`
	for _, row := range []struct {
		name, old, replacement string
		want                   bool
	}{
		{name: "twice forwarded reservation", want: true},
		{name: "shared last supplier", old: "first(Exclusive,lease);_=db", replacement: "first(Exclusive,lease);second(Exclusive,db)"},
		{name: "stored field", old: "second(call,source)", replacement: "_=struct{call leaseCall}{call};second(call,source)"},
		{name: "sent channel", old: "second(call,source)", replacement: "ch:=make(chan leaseCall,1);ch<-call;second(call,source)"},
	} {
		t.Run(row.name, func(t *testing.T) {
			source := body
			if row.old != "" {
				source = strings.Replace(source, row.old, row.replacement, 1)
			}
			s := rawSourcesFixture(t, source)
			fn := s.named["docs.Exclusive"]
			uses := s.rawUses(func(source moduleSource) bool { return source.importPath == guardDispatch+"docs" })
			found := false
			for _, use := range uses {
				if !use.direct || s.rawUseOwner(use) != fn {
					continue
				}
				found = true
				resource, proved, cause := s.rawSourceDetails(use.receiver)
				if proved != row.want || proved && resource != "loop leases" {
					t.Errorf("resource=%q proved=%t want %t: %s", resource, proved, row.want, cause)
				}
				if !proved && cause == "" {
					t.Error("source refusal has no cause")
				}
			}
			if !found {
				t.Fatal("no forwarded direct send")
			}
		})
	}
}
