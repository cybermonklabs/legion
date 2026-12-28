gofmt -d packages/daemon/internal/api/architect.go packages/daemon/internal/api/architect_test.go packages/daemon/internal/api/gate_basis.go packages/daemon/internal/dispatch/types.go packages/daemon/internal/dispatch/client.go packages/daemon/internal/dispatch/wire.go packages/daemon/internal/dispatch/client_results_test.go packages/daemon/internal/daemon/outbox_close_read.go packages/daemon/internal/daemon/outbox_close_read_test.go packages/daemon/internal/daemon/outbox_test.go packages/daemon/internal/daemon/dispatch_broker_live_test.go packages/daemon/internal/record/close_wait.go packages/daemon/internal/record/close_wait_test.go > "$out/format.diff"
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
 read("legacy","GATE","")
 announceSpecWriter(t,r,"capable");addSpecWriter(t,r,"capable",true);markAs(t,r,r.asAlice,200,`"requirements_as_nodes":true`)
 check=writeAuthoredCheck(t,r.handler,key,nil);before:=currentSpecification(t,r);approved=before.Revision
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
git diff --exit-code HEAD --
go -C packages/daemon test -count=1 -v -p 4 -timeout=12m ./internal/record ./internal/dispatch ./internal/api ./internal/daemon -run '^(TestApprovedNodeChecksFollowTheReviewedSnapshot|TestARemovedApprovedCheckIsUnapprovedAtClose|TestUnapprovedChecksNamesEachRemovedOrRewordedCheck|TestSpecificationChecksDistinguishRevisionZeroFromCurrent|TestIssueChildrenReadsTheChildrenAndFallsBackOnADispatchWithoutTheRead|TestIssueRowKeepsItsLinks|TestIssueResultsReadsEachCheckState|TestMarkedCriteriaUseOnlyThePrimaryDocument|TestGateRegistrationRefusesAnotherIssuesDocumentAndAChildIssue|TestGateRegistrationCarriesAnApprovalDispatchAlreadyShows|TestGateRegistrationCarriesAChangesRequestDispatchAlreadyShows|TestAChangedApprovedCheckIsUnapprovedAtClose|TestACloseReadCarriesTheStatesBack|TestACloseReadKeepsTheGenerationOfItsIssueSnapshot|TestACloseReadKeepsItsReadStartGeneration)$' 2>&1 | tee "$out/daemon.log"
python3 - "$out" <<'PY'
import re,pathlib,sys,collections
p=pathlib.Path(sys.argv[1]);s=(p/'daemon.log').read_text();expected=['TestApprovedNodeChecksFollowTheReviewedSnapshot', 'TestARemovedApprovedCheckIsUnapprovedAtClose', 'TestUnapprovedChecksNamesEachRemovedOrRewordedCheck', 'TestSpecificationChecksDistinguishRevisionZeroFromCurrent', 'TestIssueChildrenReadsTheChildrenAndFallsBackOnADispatchWithoutTheRead', 'TestIssueRowKeepsItsLinks', 'TestIssueResultsReadsEachCheckState', 'TestMarkedCriteriaUseOnlyThePrimaryDocument', 'TestGateRegistrationRefusesAnotherIssuesDocumentAndAChildIssue', 'TestGateRegistrationCarriesAnApprovalDispatchAlreadyShows', 'TestGateRegistrationCarriesAChangesRequestDispatchAlreadyShows', 'TestAChangedApprovedCheckIsUnapprovedAtClose', 'TestACloseReadCarriesTheStatesBack', 'TestACloseReadKeepsTheGenerationOfItsIssueSnapshot', 'TestACloseReadKeepsItsReadStartGeneration']
assert collections.Counter(expected)==collections.Counter(re.findall('^=== RUN\\s+(Test\\w+)\\s*$',s,re.M))==collections.Counter(re.findall('^--- PASS: (Test\\w+) ',s,re.M)) and not re.search('--- (SKIP|FAIL): ',s)
c=(p/'caller.log').read_text();requests=re.findall(r'DAEMON_REQUEST path=(\S+) status=(\d+) contract=(\d+)',c);assert all(status=='200' and ct=='427'for path,status,ct in requests);assert [path.split('/requirements')[-1]for path,status,ct in requests if '/requirements'in path]==['?revision=2','','?revision=2',''];print('DAEMON_OK',len(expected),len(requests))
PY
git diff --exit-code HEAD --
