package main

import (
    "encoding/json"
    "errors"
    "time"

    natsgo "github.com/nats-io/nats.go"
    "github.com/sjawhar/envoy/internal/bus"
    "github.com/sjawhar/envoy/internal/testwait"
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
    seqs:=copiesSeqs(t,receiveFrames(t,stand,1),result.EventID)
    seq:=seqs[result.EventID]
    // This recipient connects through the wire barrier. Check its actual
    // subscription on the server with a connection probe before and after exit.
    probe:=func()error{
        msg:=natsgo.NewMsg(bus.DeliverSubject(gateReplaced))
        msg.Header.Set(bus.ConnectionProbeHeader,"1")
        reply,err:=rig.harness.client.Conn.RequestMsg(msg,time.Second)
        if err==nil && string(reply.Data)!=bus.RelayReplyDone {t.Fatalf("unexpected probe response %q",reply.Data)}
        return err
    }
    if err:=probe();err!=nil{t.Fatalf("missing original responder: %v",err)}
    stand.silent.Store(true)
    stand.close()
    testwait.Until(t,"the original recipient to disconnect",func()(string,bool){
        err:=probe();return fmt.Sprint(err),errors.Is(err,natsgo.ErrNoResponders)
    })
    rig.requireUnacknowledged(t,gateReplaced,seqs,result.EventID)
    awaitAckState(t,rig.consumers,gateReplaced,1,0)
    t.Logf("recipient disconnected with one pending ack for %s sequence %d", result.EventID,seq)
    back:=startCopiesStandIn(t,rig.url,gateReplaced,answerDone)
    request,err:=json.Marshal(map[string]any{
        "session_id":gateReplaced,"self_subscribed":true,"client_instance_id":replacedProcess,
        "topics":[]string{},"capabilities":[]string{"aside","btw","steer"},
        "delivery":map[string]any{"consumer":true,"epoch":"reconnected-"+gateReplaced},
    })
    if err!=nil{t.Fatal(err)}
    resumed:=rig.postOn(t,rig.personToken(gateReplaced,gatePerson),"/v1/interests/subscribe",string(request))
    if resumed.Code!=http.StatusOK {t.Fatalf("same session failed to reconnect: %d %s",resumed.Code,resumed.Body.String())}
    if err:=probe();err!=nil{t.Fatalf("missing new responder: %v",err)}
    again:=copiesSeqs(t,receiveFrames(t,back,1),result.EventID)
    if seq!=again[result.EventID] { t.Fatalf("different stream positions %d and %d",seq,again[result.EventID]) }
    awaitAckState(t,rig.consumers,gateReplaced,0,seq)
    t.Logf("lost ack: original recipient %s reconnected, redelivered same event %s at sequence %d, confirmed acknowledgement",gateReplaced,result.EventID,seq)
    t.Logf("actual listener delivered %s to %s key=%s",result.EventID,result.Recipient,sent.Key)
}

func lateURL(t *testing.T, fallback func(testing.TB)string)string{
    if u:=os.Getenv("LATE_URL"); strings.HasPrefix(u,"nats://127.0.0.1:"){return u};return fallback(t)
}
