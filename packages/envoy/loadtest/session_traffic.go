package main

import (
 "fmt"
 "net/url"
 "strings"
 "sync"

 "github.com/sjawhar/envoy/internal/dispatch/accesslog"
)

const sessionPlannedSilentLimit = 0

const (
 measureSessionSilent = "load.session_senders_planned_but_silent"
 measureSessionDifferent = "load.session_requests_under_another_id"
 measureSessionWrites = "load.unregistered_session_writes"
 measureSessionAddedShare = "load.added_session_read_plan_share"
 measureSessionDaemonWrites = "load.daemon_writes"
)

type sessionTrafficGroup struct {
 Listed int `json:"listed"`
 Planned int `json:"planned_senders"`
 Sent int `json:"sent_senders"`
 Silent int `json:"planned_but_silent"`
 Different int64 `json:"requests_under_another_id"`
 PlannedOverListed float64 `json:"planned_over_listed"`
}

type rosterWriteCounts struct {
 Registered int64 `json:"registered_sender"`
 Added int64 `json:"added_sender"`
 Neither int64 `json:"unknown_sender"`
 Daemon int64 `json:"daemon_writes"`
 UnregisteredAddressee int64 `json:"unregistered_addressee"`
}

type sessionTrafficRecord struct {
 Registered sessionTrafficGroup `json:"registered"`
 Added sessionTrafficGroup `json:"added"`
 ReadClients int `json:"read_clients"`
 UnknownSenders int `json:"unknown_senders"`
 AddedReadPlanShare float64 `json:"added_read_plan_share"`
 Writes rosterWriteCounts `json:"writes"`
}

type sessionTrafficCounter struct {
 mu sync.Mutex
 groups map[string]int
 planned, sent, readPlan, readClients map[string]bool
 different [2]int64
 writes rosterWriteCounts
 listed [2]int
}

func newSessionTrafficCounter(s *mixSetup) *sessionTrafficCounter {
 if s.opt.rosterSessionsPath=="" {return nil}
 c:=&sessionTrafficCounter{groups:make(map[string]int,s.sessions),planned:map[string]bool{},sent:map[string]bool{},readPlan:map[string]bool{},readClients:map[string]bool{},listed:[2]int{s.registered,s.sessions-s.registered}}
 for i,id:=range s.sessionIDs(){group:=0;if i>=s.registered{group=1};c.groups[id]=group}
 return c
}

func (c *sessionTrafficCounter) plan(req mixRequest) {
 if c==nil||req.plannedSession=="" {return}
 c.mu.Lock()
 defer c.mu.Unlock()
 c.planned[req.plannedSession]=true
 if req.entry.Kind!=kindWrite {c.readPlan[req.plannedSession]=true}
}

func requestSessionPath(route,path string) string {
 segments:=strings.Split(strings.SplitN(path,"?",2)[0],"/")
 for i,part:=range strings.Split(route,"/") {
  if part=="{session_id}"&&i<len(segments){id,_:=url.PathUnescape(segments[i]);return id}
 }
 return ""
}

func requestBodySession(body any) string {
 var actor map[string]any
 switch b:=body.(type){
 case map[string]any: actor,_=b["actor"].(map[string]any)
 case mixUpload:actor=b.Actor
 case mixEditRequest:actor=b.Actor
 case *mixEdit:actor=b.actor
 }
 if actor["kind"]=="session" {id,_:=actor["id"].(string);return id}
 return ""
}

func requestSession(req mixRequest,body any) string {
 if req.entry.poll {return requestSessionPath(req.entry.Route,req.path)}
 if req.entry.Kind!=kindWrite {return ""}
 if id:=requestBodySession(body);id!=""{return id}
 if req.caller==accesslog.KindSession&&req.credential==accesslog.KindBrokerToken {
  if req.daemonProject!=""{return replayDaemonPrefix+req.daemonProject}
  return mixBrokerSession
 }
 return ""
}

func (c *sessionTrafficCounter) observe(req mixRequest,id string) {
 if c==nil{return}
 c.mu.Lock()
 defer c.mu.Unlock()
 if id!=""&&!strings.HasPrefix(id,replayDaemonPrefix){c.sent[id]=true}
 if req.plannedSession!=""&&id!=req.plannedSession {
  if group,ok:=c.groups[req.plannedSession];ok {c.different[group]++}
 }
 if req.entry.Kind!=kindWrite {
  if req.reader!=""{c.readClients[req.reader]=true}
  return
 }
 switch {
 case strings.HasPrefix(id,replayDaemonPrefix):c.writes.Daemon++
 case id!="":
  switch group,ok:=c.groups[id];{
  case !ok:c.writes.Neither++
  case group==0:c.writes.Registered++
  default:c.writes.Added++
  }
 }
 if to:=requestSessionPath(req.entry.Route,req.path);to!="" {
  if group,ok:=c.groups[to];!ok||group!=0{c.writes.UnregisteredAddressee++}
 }
}

func (c *sessionTrafficCounter) record() *sessionTrafficRecord {
 if c==nil{return nil}
 c.mu.Lock()
 defer c.mu.Unlock()
 r:=&sessionTrafficRecord{Writes:c.writes,ReadClients:len(c.readClients)}
 groups:=[2]*sessionTrafficGroup{&r.Registered,&r.Added}
 for k,g:=range groups{g.Listed=c.listed[k];g.Different=c.different[k]}
 for id:=range c.planned {if k,ok:=c.groups[id];ok{groups[k].Planned++;if !c.sent[id]{groups[k].Silent++}}}
 for id:=range c.sent {if k,ok:=c.groups[id];ok{groups[k].Sent++}else{r.UnknownSenders++}}
 for _,g:=range groups{if g.Listed>0{g.PlannedOverListed=float64(g.Planned)/float64(g.Listed)}}
 added:=0
 for id:=range c.readPlan {if c.groups[id]==1{added++}}
 if len(c.readPlan)>0{r.AddedReadPlanShare=float64(added)/float64(len(c.readPlan))}
 return r
}

func sessionTrafficMeasures(in judgeInput) []measure {
 r:=in.SessionTraffic
 if r==nil {
  if in.Load==nil||in.Load.RegisteredScheduled==0{return nil}
  return []measure{prewindowMeasure(measureSessionSilent,0,sessionPlannedSilentLimit,compareAtMost,unitCount,"summary.json holds no mix.session_traffic record","")}
 }
 reason:=fmt.Sprintf("registered: %d listed, %d planned sender ids, %d ids sent, %d planned ids sent nothing, %d requests under another id, planned/listed %g; added: %d listed, %d planned sender ids, %d ids sent, %d planned ids sent nothing, %d requests under another id, planned/listed %g; %d distinct modelled read clients, which are not authenticated session ids",r.Registered.Listed,r.Registered.Planned,r.Registered.Sent,r.Registered.Silent,r.Registered.Different,r.Registered.PlannedOverListed,r.Added.Listed,r.Added.Planned,r.Added.Sent,r.Added.Silent,r.Added.Different,r.Added.PlannedOverListed,r.ReadClients)
 writes:=fmt.Sprintf("replayed writes: %d registered session senders, %d added session senders, %d unknown session senders, %d unregistered addressees; %d daemon writes are exempt because a daemon id is its credential, not a listener session",r.Writes.Registered,r.Writes.Added,r.Writes.Neither,r.Writes.UnregisteredAddressee,r.Writes.Daemon)
 share:=diagnostic(measureSessionAddedShare,r.AddedReadPlanShare,unitRatio)
 share.Reason="the added ids' share of distinct ids planned for session-naming reads; reported, not gated; "+reason
 daemons:=diagnostic(measureSessionDaemonWrites,float64(r.Writes.Daemon),unitCount)
 daemons.Reason=writes
 return []measure{
  prewindowMeasure(measureSessionSilent,float64(r.Registered.Silent+r.Added.Silent),sessionPlannedSilentLimit,compareAtMost,unitCount,"",reason),
  prewindowMeasure(measureSessionDifferent,float64(r.Registered.Different+r.Added.Different),0,compareAtMost,unitCount,"",reason),
  prewindowMeasure(measureSessionWrites,float64(r.Writes.Added+r.Writes.Neither+r.Writes.UnregisteredAddressee),0,compareAtMost,unitCount,"",writes),share,daemons,
 }
}
