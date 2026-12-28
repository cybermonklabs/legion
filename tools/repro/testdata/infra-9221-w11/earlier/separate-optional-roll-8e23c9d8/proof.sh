python3 - "$out" <<'PY'
import pathlib,sys,json
p=pathlib.Path(sys.argv[1]);src=pathlib.Path.cwd()/'packages/envoy/internal/dispatch/model/model.go';text=src.read_text();tag='`json:"requirements_as_nodes"`';assert text.count(tag)==1;(p/'model.go').write_text(text.replace(tag,'`json:"requirements_as_nodes,omitempty"`'));(p/'optional.json').write_text(json.dumps({'Replace':{str(src):str(p/'model.go')}}))
PY
go -C packages/envoy run -overlay="$out/optional.json" ./cmd/dispatch openapi 2>&1 | tee "$out/optional-generate.log"
git diff --binary --full-index HEAD -- packages/contracts/schemas > "$out/optional.patch"
cp packages/contracts/schemas/dispatch-openapi.json "$out/new-v1-schema.json"
cp packages/contracts/schemas/dispatch-openapi-v2.json "$out/new-v2-schema.json"
printf '%s  %s\n' 6c87f3da86c5f5cb6e11417c1e1798a150b219ab4d215cf91ecee69b5067f5cd "$out/optional.patch" | sha256sum -c -
go -C packages/daemon test -p 6 -overlay="$out/roll_client.json" -c -o "$RUNNER_TEMP/roll-new" ./internal/dispatch 2>&1 | tee "$out/new-client-compile.log"
sha256sum "$RUNNER_TEMP/roll-old" "$RUNNER_TEMP/roll-new" > "$out/roll-executables.txt"
cat > "$out/GATE_test.go" <<'GO'
package api
import(
 "os"
 "net/http"
 "strings"
 "testing"
 "github.com/sjawhar/legion/daemon/internal/dispatch"
 "github.com/sjawhar/legion/daemon/internal/record"
)
func TestW11DaemonReader(t *testing.T){
 ctx:=t.Context();url:=os.Getenv("W11_URL");if !strings.HasPrefix(url,"http://127.0.0.1:"){t.Fatal("local only")};c:=dispatch.New(url,DaemonAPIVersion(),http.DefaultTransport)
 row,err:=c.IssueRow(ctx,os.Getenv("W11_KEY"));if err!=nil{t.Fatal(err)}
 if row.PrimaryArtifactID!=os.Getenv("W11_PRIMARY")||row.VerificationArtifactID!=os.Getenv("W11_VERIFY"){t.Fatalf("missing retained issue identities %+v",row)}
 primary,err:=c.Approval(ctx,row.PrimaryArtifactID);if err!=nil{t.Fatal(err)};legacy,err:=c.Approval(ctx,row.VerificationArtifactID);if err!=nil{t.Fatal(err)};result,err:=c.IssueResults(ctx,row.Key);if err!=nil{t.Fatal(err)}
 id:=stepDocumentOf(record.DesignStepCriteria,row);t.Logf("issue=%s primary=%s verification=%s criteria=%s resultsID=%q checks=%d state=%s",row.Key,row.PrimaryArtifactID,row.VerificationArtifactID,id,result.VerificationArtifactID,len(result.Checks),primary.State)
 if !stepDocument(record.DesignStepSpec,primary) {t.Fatal("primary not eligible for spec")}
 if os.Getenv("W11_ARM")=="legacy"{if id!=row.VerificationArtifactID||!stepDocument(record.DesignStepCriteria,legacy)||result.VerificationArtifactID!=id{t.Fatal("wrong unmarked criteria")};return}
 if primary.State!="approved"||primary.CurrentSHA256==nil||*primary.CurrentSHA256==""||len(result.Checks)!=1||result.VerificationArtifactID!=""{t.Fatal("missing marked approval or native check")}
 if id!=row.PrimaryArtifactID||!stepDocument(record.DesignStepCriteria,primary){t.Fatalf("criteria did not bind the reviewed primary, got %s want %s",id,row.PrimaryArtifactID)}
}
GO
python3 - "$out" GATE packages/daemon/internal/api <<'PY'
import json,sys,pathlib
out=pathlib.Path(sys.argv[1]);tag=sys.argv[2];target=pathlib.Path.cwd()/sys.argv[3]/'w11_contract_probe_test.go';assert not target.exists();(out/(tag+'.json')).write_text(json.dumps({"Replace":{str(target):str(out/(tag+'_test.go'))}}))
PY
go -C packages/daemon test -p 6 -overlay="$out/GATE.json" -c -o "$RUNNER_TEMP/w11-GATE" ./internal/api 2>&1 | tee "$out/GATE-compile.log"
sha256sum "$RUNNER_TEMP/w11-GATE" | tee -a "$out/reader-executables.txt"
cat > "$out/CLOSE_test.go" <<'GO'
package daemon
import(
 "os"
 "net/http"
 "strings"
 "testing"
 "github.com/sjawhar/legion/daemon/internal/api"
 "github.com/sjawhar/legion/daemon/internal/dispatch"
 "github.com/sjawhar/legion/daemon/internal/record"
)
func TestW11DaemonReader(t *testing.T){
 ctx:=t.Context();url:=os.Getenv("W11_URL");if !strings.HasPrefix(url,"http://127.0.0.1:"){t.Fatal("local only")};c:=dispatch.New(url,api.DaemonAPIVersion(),http.DefaultTransport)
 runner:=&outbox{dispatch:c};key:=os.Getenv("W11_KEY"); arm:=os.Getenv("W11_ARM");ans,err:=runner.readCloseChecks(ctx,record.Issue{Key:key},closeHeads{});if err!=nil{t.Fatal(err)}
 if ans.Results.Issue!=key||ans.Results.VerificationArtifactID!=""|| (arm=="changed"&&len(ans.Results.Checks)!=1)||(arm=="removed"&&len(ans.Results.Checks)!=0){t.Fatalf("wrong close response %+v",ans)}
 misses:=record.UnapprovedChecks(ans.Approval);t.Logf("issue=%s approvedRevision=%s check=%s count=%d approvalPresent=%v unapproved=%v",key,os.Getenv("W11_REV"),os.Getenv("W11_CHECK"),len(ans.Results.Checks),ans.Approval!=nil,misses)
 if len(misses)!=1||!strings.Contains(os.Getenv("W11_CHECK"),misses[0]){t.Fatalf("close missed the %s approved check",arm)}
}
GO
python3 - "$out" CLOSE packages/daemon/internal/daemon <<'PY'
import json,sys,pathlib
out=pathlib.Path(sys.argv[1]);tag=sys.argv[2];target=pathlib.Path.cwd()/sys.argv[3]/'w11_contract_probe_test.go';assert not target.exists();(out/(tag+'.json')).write_text(json.dumps({"Replace":{str(target):str(out/(tag+'_test.go'))}}))
PY
go -C packages/daemon test -p 6 -overlay="$out/CLOSE.json" -c -o "$RUNNER_TEMP/w11-CLOSE" ./internal/daemon 2>&1 | tee "$out/CLOSE-compile.log"
sha256sum "$RUNNER_TEMP/w11-CLOSE" | tee -a "$out/reader-executables.txt"
cat > "$out/SERVICE_test.go" <<'GO'
package api
import (
 "net/http"
 "net/http/httptest"
 "os"
 "os/exec"
 "testing"
 "strings"
 "strconv"
 "fmt"
)
func exportIssue55(t *testing.T,r settleRig,arm string){
 for v,q:=range map[string]string{"v1":"","v2":"?exclude=artifacts&include=children"}{
 a:=r.asAlice(http.MethodGet,"/api/"+v+"/issues/"+r.issue.Key+q,nil);if a.Code!=200{t.Fatalf("%s: %s",arm,a.Body.String())};if err:=os.WriteFile("/work/w11-evidence/"+arm+"-"+v+".json",a.Body.Bytes(),0600);err!=nil{t.Fatal(err)}
 }
}
func TestW11DispatchWithDaemonReaders(t *testing.T) {
 r:=guardedSpecRig(t); key:=r.issue.Key; primary:=r.issue.PrimaryArtifactID
 verify:=uploadDocument(t,r.handler,"/api/v1/issues/"+key,"verification.md","A retained memo.\n").Artifact.ID
 if verify==""||primary==""||verify==primary { t.Fatal("need distinct memos") }
 server:=httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter,q *http.Request){
  if q.Method!="GET"{http.Error(w,"read-only",405);return};q.Header.Set("X-Dispatch-User","alice")
  w0:=httptest.NewRecorder();r.handler.ServeHTTP(w0,q);for k,vs:=range w0.Header(){for _,v:=range vs{w.Header().Add(k,v)}};w.WriteHeader(w0.Code);w.Write(w0.Body.Bytes())
  t.Logf("DAEMON_REQUEST path=%s status=%d contract=%s marker=%t revision=%t",q.URL.RequestURI(),w0.Code,q.Header.Get("Legion-Daemon-Contract"),strings.Contains(w0.Body.String(),`"requirements_as_nodes":true`),strings.Contains(w0.Body.String(),`"query_revision"`))
 }));defer server.Close()
 if !strings.HasPrefix(server.URL,"http://127.0.0.1:"){t.Fatal("loopback viewer required")}
 var check string;var approved int64
 read:=func(arm,tag,expect string){
  t.Helper();p:=exec.CommandContext(t.Context(),os.Getenv("W11_"+tag),"-test.v","-test.count=1","-test.timeout=2m","-test.run=^TestW11DaemonReader$");p.Dir=os.Getenv("W11_"+tag+"_DIR");p.Env=append(os.Environ(),"W11_URL="+server.URL,"W11_KEY="+key,"W11_PRIMARY="+primary,"W11_VERIFY="+verify,"W11_CHECK="+check,"W11_REV="+strconv.FormatInt(approved,10),"W11_ARM="+arm)
  b,err:=p.CombinedOutput();if e:=os.WriteFile("/work/w11-evidence/"+tag+"-"+arm+".log",b,0600);e!=nil{t.Fatal(e)}
  t.Logf("%s %s exit=%v %s",tag,arm,err,string(b))
  if expect=="" {if err!=nil||!strings.Contains(string(b),"--- PASS: TestW11DaemonReader "){t.Errorf("%s %s prerequisite failed",tag,arm)};return}
  if err==nil || !strings.Contains(string(b),"--- FAIL: TestW11DaemonReader ")|| !strings.Contains(string(b),expect) {t.Errorf("%s %s did not expose expected caller gap %q",tag,arm,expect)}
 }
 exportIssue55(t,r,"unmarked");read("legacy","GATE","")
 announceSpecWriter(t,r,"capable");addSpecWriter(t,r,"capable",true);markAs(t,r,r.asAlice,200,`"requirements_as_nodes":true`)
 exportIssue55(t,r,"marked");check=writeAuthoredCheck(t,r.handler,key,nil);before:=currentSpecification(t,r);approved=before.Revision
 approve:=r.asAlice(http.MethodPost,"/api/v2/artifacts/"+primary+"/reviews",map[string]any{"state":"approved","reason":"Verify the retained row count","query_revision":approved});requireTaken(t,"approve query",approve,201)
 verifyAnswer:=func(arm string){
  current:=r.asAlice(http.MethodGet,"/api/v2/issues/"+key+"/requirements",nil);stored:=r.asAlice(http.MethodGet,fmt.Sprintf("/api/v2/issues/%s/requirements?revision=%d",key,approved),nil)
  if current.Code!=200 || stored.Code!=200 || !strings.Contains(stored.Body.String(),check)||!strings.Contains(stored.Body.String(),"Reload and count the rows."){t.Fatal("missing approved check")}
  if arm=="changed"&& !strings.Contains(current.Body.String(),"Count only saved rows")||arm=="removed"&&strings.Contains(current.Body.String(),check){t.Fatal("wrong live check state")}
  for k,v:=range map[string]string{"current":current.Body.String(),"approved":stored.Body.String()}{if e:=os.WriteFile("/work/w11-evidence/"+arm+"-"+k+".json",[]byte(v),0600);e!=nil{t.Fatal(e)}}
 }
 verifyAnswer("approved");read("marked","GATE","")
 createConversationNode(t,r,r.asAlice,map[string]any{"op":"text","node":check,"text":"Count only saved rows"});verifyAnswer("changed");read("changed","CLOSE","")
 createConversationNode(t,r,r.asAlice,map[string]any{"op":"delete","node":check});verifyAnswer("removed");read("removed","CLOSE","")
}
GO
python3 - "$out" SERVICE packages/envoy/internal/dispatch/api <<'PY'
import json,sys,pathlib
out=pathlib.Path(sys.argv[1]);tag=sys.argv[2];target=pathlib.Path.cwd()/sys.argv[3]/'w11_contract_probe_test.go';assert not target.exists();(out/(tag+'.json')).write_text(json.dumps({"Replace":{str(target):str(out/(tag+'_test.go'))}}))
PY
python3 - "$out" <<'PY'
import pathlib,sys,json
p=pathlib.Path(sys.argv[1]);j=json.loads((p/'SERVICE.json').read_text());j['Replace'].update(json.loads((p/'optional.json').read_text())['Replace']);(p/'SERVICE.json').write_text(json.dumps(j))
PY
go -C packages/envoy test -p 6 -overlay="$out/SERVICE.json" -c -o "$RUNNER_TEMP/w11-SERVICE" ./internal/dispatch/api 2>&1 | tee "$out/SERVICE-compile.log"
sha256sum "$RUNNER_TEMP/w11-SERVICE" | tee -a "$out/reader-executables.txt"
base_dir="$PWD"
(cd packages/envoy/internal/dispatch/api && env W11_GATE="$RUNNER_TEMP/w11-GATE" W11_CLOSE="$RUNNER_TEMP/w11-CLOSE" W11_GATE_DIR="$base_dir/packages/daemon/internal/api" W11_CLOSE_DIR="$base_dir/packages/daemon/internal/daemon" DISPATCH_TEST_DATABASE_URL="$LEGION_TEST_PG_DSN" "$RUNNER_TEMP/w11-SERVICE" -test.v -test.count=1 -test.timeout=10m -test.run '^TestW11DispatchWithDaemonReaders$') 2>&1 | tee "$out/caller.log"
python3 - "$out" <<'PY'
import json,pathlib,sys
p=pathlib.Path(sys.argv[1]);s=(p/'caller.log').read_text();assert '--- PASS: TestW11DispatchWithDaemonReaders ' in s and '--- SKIP:' not in s
for label in ['legacy','marked','changed','removed']:
 a=(p/(('GATE-' if label in ['legacy','marked'] else 'CLOSE-')+label+'.log')).read_text();assert '--- '+'PASS'+': TestW11DaemonReader ' in a and '--- SKIP:' not in a
saved=[json.loads((p/(arm+'-approved.json')).read_text()) for arm in ['approved','changed','removed']];assert saved[0]==saved[1]==saved[2] and len(saved[0]['checks'])==1
print('W11_DAEMON_CAPTURE_OK',saved[0]['revision'],saved[0]['checks'][0]['ref'])
PY
for arm in old new; do
 (cd packages/daemon/internal/dispatch && env W11_ARM="$arm" "$RUNNER_TEMP/roll-$arm" -test.v -test.count=1 -test.run '^TestW11RollIssueRead$') 2>&1 | tee "$out/reader-$arm.log"
done
(cd packages/dispatch && OUT55="$out" bun --no-install - <<'JS'
import Ajv2020 from 'ajv/dist/2020';
import assert from 'node:assert/strict';
const p=process.env.OUT55;
for (const v of ['v1','v2']){
 const row=async k=>Bun.file(`${p}/${k}-${v}.json`).json();const before=await row('old'),unmarked=await row('unmarked'),marked=await row('marked');
 const key='requirements_as_nodes';assert(!Object.hasOwn(before,key));assert(!Object.hasOwn(unmarked,key));assert.equal(marked[key],true);
 for(const data of [before,unmarked,marked])assert(data.primary_artifact_id&&data.verification_artifact_id&&data.primary_artifact_id!==data.verification_artifact_id);
 for (const age of ['old','new']){
 const doc=await Bun.file(`${p}/${age}-${v}-schema.json`).json();const ajv=new Ajv2020({allErrors:false,strict:false,validateFormats:false});ajv.addSchema({$id:'dispatch',...doc});
 const validate=ajv.getSchema(`dispatch#/paths/~1api~1${v}~1issues~1{key}/get/responses/200/content/application~1json/schema`);assert(validate);
 const cases={absent:before,unmarked,marked,explicit_false:{...unmarked,[key]:false},invalid:{...unmarked,[key]:'false'},unrelated:{...unmarked,unrelated_w11_input:'x'}};
 const out={};for(const [label,data]of Object.entries(cases)){out[label]=validate(data); console.log('SCHEMA',v,age,label,out[label],JSON.stringify(validate.errors??[]).slice(0,500));}
 await Bun.write(`${p}/${age}-${v}-verdict.json`,JSON.stringify(out));
 }}
JS
) 2>&1 | tee "$out/schema.log"
python3 - "$out" <<'PY'
import pathlib,sys,json
p=pathlib.Path(sys.argv[1]);rs={(v,age):json.loads((p/(age+'-'+v+'-verdict.json')).read_text())for v in ['v1','v2']for age in ['old','new']};print('ROLL',rs)
for (v,age),ans in rs.items():
 assert ans['absent'] and ans['unmarked'];assert ans['marked']==ans['explicit_false']==(age=='new' or v=='v1');assert ans['invalid']==(age=='old' and v=='v1');assert ans['unrelated']==(v=='v1')
PY
