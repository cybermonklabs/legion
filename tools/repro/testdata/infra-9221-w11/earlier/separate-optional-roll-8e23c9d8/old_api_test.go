package api
import("testing";"os";"net/http")
func exportIssue55(t *testing.T,r settleRig,arm string){
 for v,q:=range map[string]string{"v1":"","v2":"?exclude=artifacts&include=children"}{
 a:=r.asAlice(http.MethodGet,"/api/"+v+"/issues/"+r.issue.Key+q,nil);if a.Code!=200{t.Fatalf("%s: %s",arm,a.Body.String())};if err:=os.WriteFile("/work/w11-evidence/"+arm+"-"+v+".json",a.Body.Bytes(),0600);err!=nil{t.Fatal(err)}
 }
}
func TestW11OldIssueRead(t *testing.T){r:=newSettleRig(t);uploadDocument(t,r.handler,"/api/v1/issues/"+r.issue.Key,"verification.md","A retained memo.\n");exportIssue55(t,r,"old")}
