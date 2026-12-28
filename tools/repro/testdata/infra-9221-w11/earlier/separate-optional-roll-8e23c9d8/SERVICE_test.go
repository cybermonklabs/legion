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
