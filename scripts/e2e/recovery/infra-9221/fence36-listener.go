package main

import (
    "context"
    "crypto/sha256"
    "github.com/nats-io/nats.go/jetstream"
    "github.com/sjawhar/envoy/internal/contracts"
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
    mode:=os.Getenv("PROBE_MODE")
    js,err:=jetstream.New(rig.harness.client.Conn);if err!=nil{t.Fatal(err)}
    entered,refused:=0,false
    tryAdmission=func(ctx context.Context,item contracts.Envelope)error{
        entered++
        if item.DedupeKey!="agent."+gateReplaced+"."+sent.Key || item.SourceSession!="legion-daemon:INFRA" || item.Topic!="notifications.agent."+gateReplaced {return fmt.Errorf("incorrect admission")}
        if mode=="fallback" || mode=="expired-fallback" {
            fmt.Println("authenticated before reservation")
            var line string
            if _,err:=fmt.Fscan(os.Stdin,&line);err!=nil || line!="release" {t.Fatalf("gate input %s %v",line,err)}
        }
        won,err:=reserveWake(ctx,js,item.Topic,sent.Key,mode,"listener");if err!=nil{t.Fatalf("listener reserve: %v",err)}
        if !won{refused=true;return fmt.Errorf("controller already won")}
        if mode=="crash" {
            fmt.Println("authenticated and reserved before crash")
            var line string
            if _,err:=fmt.Fscan(os.Stdin,&line);err!=nil || line!="crash" {t.Fatalf("crash gate input %s %v",line,err)}
            os.Exit(87)
        }
        return nil
    }
    res:=rig.postOn(t,tok,"/v1/messages/send",string(body))
    if entered!=1{t.Fatalf("expected exactly one admission, got %d",entered)}
    if mode=="fallback" {
        if !refused || res.Code==http.StatusOK {t.Fatalf("lost fallback exclusion: refused=%v status=%d",refused,res.Code)}
        t.Logf("authenticated listener refused before publish status=%d key=%s",res.Code,sent.Key)
        return
    }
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

// Scratch stream only. No new subjects, grants, or public request fields.
func claimName(topic,key string) string { return fmt.Sprintf("probe-%x",sha256.Sum256([]byte(topic+"/"+key))) }
func lifetime(mode string) time.Duration {
    if strings.HasPrefix(mode,"expired-"){return 500*time.Millisecond}
    return 4*time.Second
}
func reserveWake(ctx context.Context, js jetstream.JetStream, topic,key,mode,side string)(bool,error) {
    stream,err:=js.Stream(ctx,"ENVOY_NOTIFICATIONS");if err!=nil{return false,err}
    if stream.CachedInfo().Config.Retention!=jetstream.LimitsPolicy {return false,fmt.Errorf("unexpected stream retention")}
    name:=claimName(topic,key)
    cfg:=jetstream.ConsumerConfig{Durable:name,Name:name,Description:side,FilterSubject:topic,
        DeliverPolicy:jetstream.DeliverNewPolicy,AckPolicy:jetstream.AckExplicitPolicy,
        MaxAckPending:1,MaxWaiting:1,InactiveThreshold:lifetime(mode)}
    _,createErr:=stream.CreateConsumer(ctx,cfg)
    consumer,err:=stream.Consumer(ctx,name);if err!=nil{return false,fmt.Errorf("cannot read admission: %w (create %v)",err,createErr)}
    info,err:=consumer.Info(ctx);if err!=nil{return false,err}
    have:=info.Config
    fmt.Printf("reservation %s name=%s requested=%s stored=%s create=%v ttl=%s filter=%s max_ack_pending=%d delivered=%d pending=%d\n",mode,name,side,have.Description,createErr,have.InactiveThreshold,have.FilterSubject,have.MaxAckPending,info.Delivered.Consumer,info.NumPending)
    if have.Name!=name || have.FilterSubject!=topic || have.InactiveThreshold!=cfg.InactiveThreshold || have.MaxAckPending!=1 || have.MaxWaiting!=1 || have.DeliverPolicy!=cfg.DeliverPolicy || have.AckPolicy!=cfg.AckPolicy || info.Delivered.Consumer!=0 {return false,fmt.Errorf("incorrect reservation: %+v",info)}
    if have.Description!=side {
        if createErr==nil || (have.Description!="listener"&&have.Description!="fallback") { return false,fmt.Errorf("no proof of conflicting create rejection") }
        return false,nil
    }
    if createErr!=nil{return false,createErr}
    return true,nil
}
