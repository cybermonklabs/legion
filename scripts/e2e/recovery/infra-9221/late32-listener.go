package main

import (
    "encoding/json"
    "fmt"
    "net/http"
    "os"
    "strings"
    "testing"

    "github.com/sjawhar/envoy/listenerwire"
)

func TestLateListenerCommit(t *testing.T) {
    rig:=newGateRig(t)
    entry:=legionAgentEntry(gateReplaced,"INFRA-1","implementer")
    withLegionAgent(t,rig.deps,entry)
    stand:=registerWakeSession(t,rig)
    grantRoleClaim(t,rig.mux,gateReplaced,entry.RoleToken,replacedProcess,false)
    const tok="fixture-daemon"
    rig.broker.Says(tok,daemonAnswer("INFRA",gatePerson,rig.caller.JKT()))
    fmt.Println("late listener ready")
    var body json.RawMessage
    if err:=json.NewDecoder(os.Stdin).Decode(&body);err!=nil{t.Fatal(err)}
    var sent struct { Key string `json:"idempotency_key"` }
    if json.Unmarshal(body,&sent)!=nil || !strings.HasPrefix(sent.Key,"legion-outbox:"){t.Fatal("missing key")}
    res:=rig.postOn(t,tok,"/v1/messages/send",string(body))
    var result listenerwire.SendResponse
    if res.Code!=http.StatusOK || json.Unmarshal(res.Body.Bytes(),&result)!=nil || result.Recipient!=gateReplaced || result.EventID=="" || result.Duplicate {
        t.Fatalf("listener response %d %s",res.Code,res.Body.String())
    }
    copiesSeqs(t,receiveFrames(t,stand,1),result.EventID)
    t.Logf("actual listener delivered %s to %s key=%s",result.EventID,result.Recipient,sent.Key)
}

func lateURL(t *testing.T, fallback func(testing.TB)string)string{
    if u:=os.Getenv("LATE_URL"); strings.HasPrefix(u,"nats://127.0.0.1:"){return u};return fallback(t)
}
