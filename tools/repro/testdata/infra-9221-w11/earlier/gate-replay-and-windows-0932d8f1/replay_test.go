package workflow

import (
 "encoding/json"
 "fmt"
 "net/http"
 "net/http/httptest"
 "os"
 "testing"
 "github.com/sjawhar/legion/daemon/internal/classify"
 "github.com/sjawhar/legion/daemon/internal/config"
 "github.com/sjawhar/legion/daemon/internal/dispatch"
 "github.com/sjawhar/legion/daemon/internal/intake"
 "github.com/sjawhar/legion/daemon/internal/record"
)

func TestW11CapturedApprovalGate(t *testing.T) {
 data,err:=os.ReadFile(os.Getenv("W11_CAPTURE"));if err!=nil{t.Fatal(err)}
 var cap map[string]json.RawMessage
 if err:=json.Unmarshal(data,&cap);err!=nil{t.Fatal(err)}
 decode:=func(which string,seq int64)intake.DispatchArtifact{
  t.Helper()
  var event struct{Type string `json:"type"`; Payload json.RawMessage `json:"payload"`}
  if err:=json.Unmarshal(cap[which],&event);err!=nil || event.Type!="artifact.digest" {t.Fatalf("event %s %v",which,err)}
  raw,err:=json.Marshal(map[string]any{"id":seq+9000,"issue_key":gatedRoot,"artifact_id":nil,"project":"LEGION","seq":seq,"type":event.Type,"actor":map[string]string{"kind":"system","id":"specification"},"notify":false,"created_at":hashMark(seq).At,"payload":event.Payload});if err!=nil{t.Fatal(err)}
  fact,unread,err:=intake.DecodeDispatchEvent("LEGION",gatedRoot,raw);if err!=nil || len(unread)!=0{t.Fatalf("decode %s: %v %v",which,unread,err)}
  a,ok:=fact.(intake.DispatchArtifact);if !ok || a.Kind!=intake.DispatchArtifactDigest || a.Verdict==nil || *a.Verdict {t.Fatalf("fact=%#v",fact)};return a
 }
 first,last:=decode("initial",7),decode("settled",9)
 if first.Version!=1 || last.Version!=first.Version || last.ArtifactID!=first.ArtifactID || first.ArtifactID=="" || last.ContentSHA256==first.ContentSHA256 || last.ApprovedSHA256!=first.ContentSHA256 || first.ApprovedSHA256!=""{t.Fatalf("initial=%+v settled=%+v",first,last)}
 server:=httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter,r *http.Request){
  if r.URL.Path!="/api/v1/artifacts/"+first.ArtifactID || r.Method!="GET" || r.Header.Get("Legion-Daemon-Contract")!="427" {http.Error(w,"wrong request",400);return}
  w.Header().Set("Content-Type","application/json");fmt.Fprintf(w,`{"primary":true,"issue_key":%q,"approval":%s}`,gatedRoot,cap["approval"])
 }));defer server.Close()
 approval,err:=dispatch.New(server.URL,427,http.DefaultTransport).Approval(t.Context(),first.ArtifactID);if err!=nil{t.Fatal(err)}
 read:=intake.ReadApproval(approval,10,hashMark(10).At,false)
 if !approval.Primary || approval.State!="stale" || approval.Seq!=8 || read.DigestOwed==nil || *read.DigestOwed || read.Verdict==nil || *read.Verdict || read.CurrentSHA256!=last.ContentSHA256 || read.Refused {t.Fatalf("approval %+v read %+v",approval,read)}
 t.Logf("captured artifact=%s initial=%s final=%s review=%d state=%s",first.ArtifactID,first.ContentSHA256,last.ContentSHA256,approval.Seq,approval.State)
 pool:=migratedPool(t);engine:=testEngine(config.DesignGateRootIssues,nil);act:=applyFacts(t,pool,engine)
 apply:=func(id string,f intake.DispatchArtifact){t.Helper();if result:=act(id,f);result.Refusal!=nil{t.Fatalf("%s refused: %#v",id,result.Refusal)}}
 hashTree(t,pool,first.Version);gate:=openAt(first.Version,first.Version,8,8);gate.ArtifactID=first.ArtifactID;gate.ApprovedDigest=first.ContentSHA256;gate.Verdict.Digest=first.ContentSHA256;seedGate(t,pool,gate)
 apply("initial-older",first);assertHashGate(t,pool,gatedRoot,true,true,1)
 if os.Getenv("W11_OMIT_SETTLEMENT")=="" {apply("settlement",last)}
 if record.GateOpen(gateState(t,pool,gatedRoot)){t.Fatal("approval stayed open after settlement of a different digest at version one")}
 after:=assertHashGate(t,pool,gatedRoot,false,false,1)
 if after.Verdict==nil || after.Verdict.Current || after.Verdict.Digest!=last.ContentSHA256 || after.ApprovedDigest!=first.ContentSHA256 || after.LatestVersion!=1 || record.DigestOwed(after){t.Fatalf("stored gate=%+v verdict=%+v",after,after.Verdict)}
 if _,held:=classify.StandingGate(engine.cfg.Steps,gatesOf(t,pool,gatedRoot));!held{t.Fatal("the stale gate admitted the merger")}
 apply("settlement",last);apply("old-after-settlement",first)
 replayed:=assertHashGate(t,pool,gatedRoot,false,false,1);if replayed.Verdict==nil || replayed.Verdict.Digest!=last.ContentSHA256{t.Fatalf("lost settlement %+v",replayed)}
 t.Log("older event ignored, approved gate closed on the same-version settlement, merger held, duplicate and old delivery kept it closed")
 apply("changes",hashReview(gatedRoot,last.ArtifactID,intake.DispatchArtifactChangesRequested,1,11,"guard request precedence"))
 current:=last;current.ContentSHA256=first.ContentSHA256;current.Mark=hashMark(12);current.Verdict=new(true);apply("control-current",current)
 final:=gateState(t,pool,gatedRoot);if final.ToldChangesVersion==nil || *final.ToldChangesVersion!=1 || record.GateOpen(final){t.Fatalf("later current digest erased changes request: %+v",final)}
 t.Log("synthetic current digest could not erase the later request for changes")
}
