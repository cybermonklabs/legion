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
