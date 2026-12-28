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
