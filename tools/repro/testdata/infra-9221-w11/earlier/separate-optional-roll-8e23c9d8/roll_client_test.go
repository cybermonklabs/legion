package dispatch
import("testing";"os";"net/http";"net/http/httptest";"encoding/json";"reflect";"fmt")
func TestW11RollIssueRead(t *testing.T){
 for _,arm:=range []string{"old","unmarked","marked","false","invalid"}{t.Run(arm,func(t *testing.T){
  f:=arm;if arm=="false"||arm=="invalid"{f="unmarked"};data,err:=os.ReadFile("/work/w11-evidence/"+f+"-v2.json");if err!=nil{t.Fatal(err)}
  var obj map[string]any;if err:=json.Unmarshal(data,&obj);err!=nil{t.Fatal(err)};if arm=="false"{obj["requirements_as_nodes"]=false};if arm=="invalid"{obj["requirements_as_nodes"]="false"};data,err=json.Marshal(obj);if err!=nil{t.Fatal(err)}
  server:=httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter,r *http.Request){if r.URL.Path!="/api/v2/issues/"+obj["key"].(string){http.Error(w,"unexpected",500);return};w.Header().Set("Content-Type","application/json");w.Write(data)}));defer server.Close()
  client:=New(server.URL,427,http.DefaultTransport);row,err:=client.IssueRow(t.Context(),obj["key"].(string));old:=os.Getenv("W11_ARM")=="old"
  if !old&&arm=="invalid"{if err==nil{t.Fatal("malformed marker decoded")};return}
  if err!=nil||row.PrimaryArtifactID==""||row.VerificationArtifactID==""||row.VerificationArtifactID!=obj["verification_artifact_id"]||row.PrimaryArtifactID!=obj["primary_artifact_id"]{t.Fatalf("identity %s %+v %v",arm,row,err)}
  family,err:=client.IssueChildren(t.Context(),row.Key);if err!=nil{t.Fatal(err)}
  marker:=reflect.ValueOf(row).FieldByName("RequirementsAsNodes");if marker.IsValid()==old||!old && (marker.Bool()!=(arm=="marked")||marker.Bool()!=reflect.ValueOf(family).FieldByName("RequirementsAsNodes").Bool()){t.Fatal("lost explicit marker")}
  fmt.Printf("ROLL_READER build=%s fixture=%s explicit=%t primary=%s verification=%s\n",os.Getenv("W11_ARM"),arm,marker.IsValid(),row.PrimaryArtifactID,row.VerificationArtifactID)
 })}
}
