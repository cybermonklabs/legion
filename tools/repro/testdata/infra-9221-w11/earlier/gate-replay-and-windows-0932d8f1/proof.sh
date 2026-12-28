printf %s eyJhcHByb3ZhbCI6eyJzdGF0ZSI6InN0YWxlIiwibGF0ZXN0X3ZlcnNpb24iOjEsInZlcnNpb24iOjEsInF1ZXJ5X3JldmlzaW9uIjoyLCJjdXJyZW50X3NoYTI1NiI6IjBmYzZlMTMxMjQwZDYwNzBiNzg3NDMyYTNlYzIyMDZkMzYyMTkwOWEzNDNlZDhlZTcyMGQxOGU3ZmZjYmIyYTAiLCJkaWdlc3Rfb3dlZCI6ZmFsc2UsImJ5Ijp7ImtpbmQiOiJ1c2VyIiwiaWQiOiJhbGljZSIsInByb3ZlbiI6dHJ1ZX0sImF0IjoiMjAyNi0xMi0yOFQwNjoyNDoxNi4xNzMxMjVaIiwic2VxIjo4LCJjb250ZW50X3NoYTI1NiI6ImU0NGU4MzI0MTYxMjk2NzUxYWRmMWEyYjAzOWFlOGYzNzc2ZWY4NDAzNzY3OTQ2ZjM1Mzk0YmVlMDVmNDY3MDAiLCJjb250ZW50X3NoYTI1Nl9zb3VyY2UiOiJpbnNlcnQiLCJraW5kIjoicGVyc29uIiwiY2Fycmllc192ZXJzaW9uIjpudWxsfSwiaW5pdGlhbCI6eyJ0eXBlIjoiYXJ0aWZhY3QuZGlnZXN0IiwicGF5bG9hZCI6eyJuYW1lIjoic3BlYy5tZCIsInZlcnNpb24iOjEsImFydGlmYWN0X2lkIjoiMzA1MTJhOGItYjVkMi00YWRkLTg2OTctMDZmMTRkMGUyZDQ2IiwiY29udGVudF9zaGEyNTYiOiJlNDRlODMyNDE2MTI5Njc1MWFkZjFhMmIwMzlhZThmMzc3NmVmODQwMzc2Nzk0NmYzNTM5NGJlZTA1ZjQ2NzAwIiwiYXBwcm92ZWRfc2hhMjU2IjpudWxsLCJhcHByb3ZhbF9jdXJyZW50IjpmYWxzZSwiYXBwcm92ZWRfdmVyc2lvbiI6bnVsbH19LCJzZXR0bGVkIjp7InR5cGUiOiJhcnRpZmFjdC5kaWdlc3QiLCJwYXlsb2FkIjp7Im5hbWUiOiJzcGVjLm1kIiwidmVyc2lvbiI6MSwiYXJ0aWZhY3RfaWQiOiIzMDUxMmE4Yi1iNWQyLTRhZGQtODY5Ny0wNmYxNGQwZTJkNDYiLCJjb250ZW50X3NoYTI1NiI6IjBmYzZlMTMxMjQwZDYwNzBiNzg3NDMyYTNlYzIyMDZkMzYyMTkwOWEzNDNlZDhlZTcyMGQxOGU3ZmZjYmIyYTAiLCJhcHByb3ZlZF9zaGEyNTYiOiJlNDRlODMyNDE2MTI5Njc1MWFkZjFhMmIwMzlhZThmMzc3NmVmODQwMzc2Nzk0NmYzNTM5NGJlZTA1ZjQ2NzAwIiwiYXBwcm92YWxfY3VycmVudCI6ZmFsc2UsImFwcHJvdmVkX3ZlcnNpb24iOjF9fX0= | base64 -d > "$out/capture.json"
printf '%s  %s\n' a60f56f9a2e75e9df75190bab3a9ae0dc156ee1633517622ea6bda29ed33285d "$out/capture.json" | sha256sum -c -
cat > "$out/replay_test.go" <<'GO'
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
GO
printf '%s  %s\n' 9b8280950260fd11e9996c24278d8a725d88d7cf37248bac334287440af80d49 "$out/replay_test.go" | sha256sum -c -
python3 - "$out" <<'PY'
import json,sys,pathlib
p=pathlib.Path(sys.argv[1]);dest=pathlib.Path.cwd()/'packages/daemon/internal/workflow/w11_replay_test.go';assert not dest.exists();(p/'overlay.json').write_text(json.dumps({'Replace':{str(dest):str(p/'replay_test.go')}}))
PY
go -C packages/daemon test -p 6 -overlay="$out/overlay.json" -c -o "$RUNNER_TEMP/w11-workflow" ./internal/workflow 2>&1 | tee "$out/compile.log"
sha256sum "$RUNNER_TEMP/w11-workflow" > "$out/executable.txt"
base_dir="$PWD"
replay52() {
 (cd "$base_dir/packages/daemon/internal/workflow" && env W11_CAPTURE="$out/capture.json" W11_OMIT_SETTLEMENT="$1" "$RUNNER_TEMP/w11-workflow" -test.v -test.count=1 -test.timeout=6m -test.run '^TestW11CapturedApprovalGate$')
}
rc=0
replay52 yes > "$out/omit.log" 2>&1 || rc=$?
cat "$out/omit.log"
python3 - "$rc" "$out/omit.log" <<'PY'
import sys,re
s=open(sys.argv[2]).read();assert int(sys.argv[1])==1 and 'approval stayed open after settlement of a different digest at version one' in s and re.findall('^--- FAIL: (Test\\w+)',s,re.M)==['TestW11CapturedApprovalGate'] and '--- SKIP:' not in s
PY
rc=0
replay52 '' > "$out/settle.log" 2>&1 || rc=$?
cat "$out/settle.log"
failed=$rc
rc=0
DISPATCH_TEST_DATABASE_URL="$LEGION_TEST_PG_DSN" go -C packages/envoy test -v -p 6 -count=1 -timeout=8m ./internal/dispatch/delivery -run '^(TestXidWindowDeployedEventRecorded|TestXidWindowAttributionMoveRecorded|TestXidWindowDeliveredAttributionMoveEndsAHold)$' > "$out/xid-delivery.log" 2>&1 || rc=$?
cat "$out/xid-delivery.log"
if [ "$rc" != 0 ]; then failed=1; fi
rc=0
DISPATCH_TEST_DATABASE_URL="$LEGION_TEST_PG_DSN" go -C packages/envoy test -v -p 6 -count=1 -timeout=8m ./internal/dispatch/refs -run '^(TestTheGrammarReindexTakesItsTransactionIdOnlyAtItsWritePhase)$' > "$out/xid-refs.log" 2>&1 || rc=$?
cat "$out/xid-refs.log"
if [ "$rc" != 0 ]; then failed=1; fi
rc=0
DISPATCH_TEST_DATABASE_URL="$LEGION_TEST_PG_DSN" go -C packages/envoy test -v -p 6 -count=1 -timeout=8m ./internal/dispatch/store -run '^(TestMigrationTakesAnXIDBeforeItsFirstWrite)$' > "$out/xid-store.log" 2>&1 || rc=$?
cat "$out/xid-store.log"
if [ "$rc" != 0 ]; then failed=1; fi
python3 - "$out" "$failed" <<'PY'
import pathlib,re,sys,collections
o=pathlib.Path(sys.argv[1]);expected={'settle': ['TestW11CapturedApprovalGate'], 'xid-delivery': ['TestXidWindowDeployedEventRecorded', 'TestXidWindowAttributionMoveRecorded', 'TestXidWindowDeliveredAttributionMoveEndsAHold'], 'xid-refs': ['TestTheGrammarReindexTakesItsTransactionIdOnlyAtItsWritePhase'], 'xid-store': ['TestMigrationTakesAnXIDBeforeItsFirstWrite']}
for k,v in expected.items():
 s=(o/(k+'.log')).read_text();assert collections.Counter(v)==collections.Counter(re.findall(r'^=== RUN\s+(Test\w+)\s*$',s,re.M))==collections.Counter(re.findall(r'^--- PASS: (Test\w+) ',s,re.M)) and not re.search(r'--- (?:FAIL|SKIP): ',s),k
print('CHECKED',sum(map(len,expected.values())),expected);assert int(sys.argv[2])==0
PY
git diff --exit-code HEAD --
