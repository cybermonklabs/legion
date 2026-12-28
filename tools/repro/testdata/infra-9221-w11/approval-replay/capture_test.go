package api
import ("testing";"os";"net/http";"encoding/json")
func TestW11CaptureAuthorityAfterSettle(t *testing.T) {
 r:=markedSpecRig(t)
 source:=conversationSource(t,r,true)
 createConversationNode(t,r,r.asAlice,requirementFrom(source))
 proposal:=createConversationNode(t,r,r.asFirst,requirementFrom(source)).Nodes[0]
 before:=currentSpecification(t,r)
 issue,artifact:=r.issue.Key,r.issue.PrimaryArtifactID
 requireTaken(t,"approve",r.asAlice(http.MethodPost,"/api/v2/artifacts/"+artifact+"/reviews",map[string]any{"state":"approved","query_revision":before.Revision}),http.StatusCreated)
 requireTaken(t,"settle",r.asAlice(http.MethodPost,statePath(issue,proposal.Address,"settle"),nil),http.StatusOK)
 live:=currentSpecification(t,r)
 if live.Digest==before.Digest || live.Revision<=before.Revision {t.Fatal("settlement did not advance")}
 answer:=r.asAlice(http.MethodGet,"/api/v1/artifacts/"+artifact,nil); requireTaken(t,"read",answer,http.StatusOK)
 reply:=decodeBody[map[string]json.RawMessage](t,answer)
 var facts map[string]any
 if err:=json.Unmarshal(reply["approval"],&facts);err!=nil || facts["state"]!="stale" || facts["content_sha256"]!=before.Digest || facts["current_sha256"]!=live.Digest || facts["digest_owed"]!=false {t.Fatalf("bad approval: %s",reply["approval"])}
 captures:=map[string]any{"approval":reply["approval"]}
 count:=0
 for _,e:=range issueEvents(t,r.handler,issue){
  if e.Type!="artifact.digest" {continue};count++
  var data map[string]any
  if err:=json.Unmarshal(e.Payload,&data);err!=nil || data["artifact_id"]!=artifact || data["approval_current"]!=false {t.Fatalf("bad digest: %s",e.Payload)}
  switch data["content_sha256"] {
  case before.Digest: if data["approved_sha256"]!=nil {t.Fatal("approval predates request")};captures["initial"]=e
  case live.Digest: if data["approved_sha256"]!=before.Digest {t.Fatal("wrong standing digest")};captures["settled"]=e
  }
 }
 if count!=2 || len(captures)!=3 {t.Fatalf("incomplete capture %d",count)}
 b,err:=json.Marshal(captures);if err!=nil{t.Fatal(err)};if err:=os.WriteFile(os.Getenv("CAPTURE_W11"),b,0600);err!=nil{t.Fatal(err)}
}
