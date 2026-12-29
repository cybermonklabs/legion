package main

import (
 "math/rand/v2"
 "slices"
 "testing"
)

func TestRosterRegistersTheAuthorsWithMostPlannedWritesWithoutChangingRate(t *testing.T) {
 t.Parallel()
 s := &mixSetup{registered: 2, sessions: 5, projects: []string{"ACME"}, pools: mixPools{targets: map[string]*mixTargetPool{}}, entries: []*mixEntry{
  {Name: "PATCH /api/v1/comments/{id}", Method:"PATCH", Route:"/api/v1/comments/{id}", total: 60, rates: map[string]float64{"session":60}},
  {Name: "POST /api/v1/results/{id}/retract", Method:"POST", Route:"/api/v1/results/{id}/retract", total: 30, rates: map[string]float64{"session":30}},
 }}
 comments := newMixTargetPool(false,nil)
 for i, author := range []string{"popular","popular","popular","rare"} { comments.hold(mixTarget{id: string(rune('a'+i)), source:string(rune('a'+i)), session:author}) }
 results := newMixTargetPool(false,nil)
 results.hold(mixTarget{id:"r",source:"r",session:"result-author"})
 s.pools.targets[s.entries[0].Name], s.pools.targets[s.entries[1].Name] = comments,results
 plan, err := planRosterAuthors(s)
 if err != nil { t.Fatal(err) }
 if !slices.Equal(plan.RegisteredIDs,[]string{"popular","result-author"}) || plan.RequiredAuthorSessions != 3 || plan.RegisteredAuthorSessions != 2 { t.Fatalf("author plan: %+v",plan) }
 if plan.AuthorPools[0].Before != 4 || plan.AuthorPools[0].After != 3 || plan.AuthorPools[0].PerSecond != 60 { t.Fatalf("comment pool: %+v",plan.AuthorPools[0]) }
 s.opt.registeredRosterIDs = plan.RegisteredIDs
 spec:=mixTargetSpecs[s.entries[0].Name]
 spec.registeredWriters=rosterRegisteredSet(s)
 spec.caller="session"
 r:=rand.New(rand.NewPCG(1,2))
 d:=mixDrawer{s:s}
 for range 100 { target,_,ok:=d.take(r,comments,spec,"rare",false,0,false,false); if !ok || target.session!="popular" { t.Fatalf("draw chose %+v, held %t",target,ok) } }
 if s.entries[0].total!=60 || s.entries[1].total!=30 { t.Fatal("narrowing changed the offered route rates") }
}

func TestRosterAuthorPlanReportsAnEmptyRouteBeforeLoad(t *testing.T) {
 t.Parallel()
 p:=newMixTargetPool(false,nil); p.hold(mixTarget{id:"a",source:"a",session:"author"})
 s:=&mixSetup{registered:0,pools:mixPools{targets:map[string]*mixTargetPool{"PATCH /api/v1/comments/{id}":p}},entries:[]*mixEntry{{Name:"PATCH /api/v1/comments/{id}",Method:"PATCH",Route:"/api/v1/comments/{id}",total:2,rates:map[string]float64{"session":2}}}}
 if _,err:=planRosterAuthors(s);err==nil {t.Fatal("the author plan accepted an empty eligible route pool")}
}
