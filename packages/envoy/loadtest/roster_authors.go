package main

import (
 "cmp"
 "context"
 "fmt"
 "slices"
 "strings"

 "github.com/jackc/pgx/v5"
 "github.com/sjawhar/envoy/internal/dispatch/accesslog"
)

type rosterAuthorPool struct {
 Route string `json:"route"`
 Before int `json:"before"`
 After int `json:"after"`
 PerSecond float64 `json:"per_second"`
}

type rosterAuthorPlan struct {
 RegisteredIDs []string `json:"registered_ids,omitempty"`
 RequiredAuthorSessions int `json:"required_author_sessions"`
 RegisteredAuthorSessions int `json:"registered_author_sessions"`
 AuthorPools []rosterAuthorPool `json:"author_pools,omitempty"`
}

const mixBrokerSession = "ses_loadgen_replay"

func rosterAuthorRoute(mount string) bool {
 return mount == "PATCH /api/v1/comments/{id}" || mount == "POST /api/v1/results/{id}/retract"
}

func rosterRegisteredSet(s *mixSetup) map[string]bool {
 if s.registeredRosterSet != nil {return s.registeredRosterSet}
 if s.opt.rosterSessionsPath == "" && s.opt.registeredRosterIDs == nil { return nil }
 ids := s.opt.registeredRosterIDs
 if ids == nil { ids = s.registeredIDs(s.sessionIDs()) }
 out := make(map[string]bool,len(ids))
 for _,id := range ids { out[id]=true }
 s.registeredRosterSet=out
 return out
}

func rosterRegistrableID(id string) bool {
 if id=="" { return false }
 for _,c := range id {
  if c>='a'&&c<='z'||c>='A'&&c<='Z'||c>='0'&&c<='9'||strings.ContainsRune("-_=",c) {continue}
  return false
 }
 return true
}

func planRosterAuthors(s *mixSetup) (rosterAuthorPlan,error) {
 plan:=rosterAuthorPlan{}
 weights:=map[string]float64{}
 broker:=false
 for _,e:=range s.entries {
  mount:=e.Method+" "+e.Route
  if e.Kind==kindWrite && !mixDaemonWrites[mount] && e.sessionCredentials()[accesslog.KindBrokerToken]>0 {broker=true}
  if !rosterAuthorRoute(mount)||e.rates[accesslog.KindSession]<=0 {continue}
  p:=s.pools.targets[mount]
  if p==nil {return plan,fmt.Errorf("%s has no targets owned by a session; prepare an eligible author pool before replaying",mount)}
  counts:=map[string]int{}
  p.mu.Lock()
  for _,t:=range p.held {if t.person==""&&t.session!=""&&rosterRegistrableID(t.session){counts[t.session]++}}
  p.mu.Unlock()
  before:=0
  for _,n:=range counts {before+=n}
  if before==0 {return plan,fmt.Errorf("%s has no targets owned by a registrable session; prepare an eligible author pool before replaying",mount)}
  for id,n:=range counts {weights[id]+=e.rates[accesslog.KindSession]*float64(n)/float64(before)}
  plan.AuthorPools=append(plan.AuthorPools,rosterAuthorPool{Route:mount,Before:before,PerSecond:e.total})
 }
 authors:=sortedKeys(weights)
 slices.SortFunc(authors,func(a,b string) int {return cmp.Or(cmp.Compare(weights[b],weights[a]),strings.Compare(a,b))})
 plan.RequiredAuthorSessions=len(authors)
 if broker&&s.registered>0 {plan.RegisteredIDs=append(plan.RegisteredIDs,mixBrokerSession)}
 for _,id:=range authors {
  if len(plan.RegisteredIDs)==s.registered {break}
  if !slices.Contains(plan.RegisteredIDs,id){plan.RegisteredIDs=append(plan.RegisteredIDs,id)}
 }
 registered:=map[string]bool{}
 for _,id:=range plan.RegisteredIDs {registered[id]=true;if _,ok:=weights[id];ok {plan.RegisteredAuthorSessions++}}
 for i:=range plan.AuthorPools {
  p:=s.pools.targets[plan.AuthorPools[i].Route]
  p.mu.Lock()
  for _,t:=range p.held {if t.person==""&&registered[t.session]{plan.AuthorPools[i].After++}}
  p.mu.Unlock()
  if plan.AuthorPools[i].After==0 {return plan,fmt.Errorf("%s has no target owned by the %d registered sessions; increase -registered-session-multiple before replaying",plan.AuthorPools[i].Route,s.registered)}
 }
 for i:=0;len(plan.RegisteredIDs)<s.registered;i++ {id:=sessionID(i);if !registered[id]{plan.RegisteredIDs=append(plan.RegisteredIDs,id);registered[id]=true}}
 return plan,nil
}

func loadRosterAuthors(ctx context.Context,conn *pgx.Conn,s *mixSetup) (rosterAuthorPlan,error) {
 s.pools.targets=map[string]*mixTargetPool{}
 for _,e:=range s.entries {
  mount:=e.Method+" "+e.Route
  if !rosterAuthorRoute(mount)||e.rates[accesslog.KindSession]<=0 {continue}
  p,err:=loadMixTargetPool(ctx,conn,s,e,mixTargetSpecs[mount],max(1,mixPoolLimit/max(1,s.copy.Multiple)))
  if err!=nil{return rosterAuthorPlan{},fmt.Errorf("plan the authors of %s: %w",mount,err)}
  s.pools.targets[mount]=p
 }
 return planRosterAuthors(s)
}
