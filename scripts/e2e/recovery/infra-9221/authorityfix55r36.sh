set -euo pipefail
report=/work/receipt-evidence
mkdir -p "$report"
test "$(git rev-parse HEAD)" = 9d3ea86770b742b1b3668387187841616107e638
printf 'Receipt base %s / patch %s
' "$(git rev-parse HEAD)" "$(sha256sum /work/in/task62.patch)"
test -n "${DISPATCH_TEST_DATABASE_URL:?}"
test -n "${LEGION_TEST_PG_DSN:?}"
git apply /work/in/task62.patch
git apply --numstat /work/in/task62.patch | cut -f3 | LC_ALL=C sort | xargs sha256sum >"$report/changed.sha256"
printf '%s  %s\n' db0b2792381c76a9dbb9d04330f257a33be42623da2b53954c50b6f12048a211 "$report/changed.sha256" | sha256sum --check
wc -l "$report/changed.sha256"
test -s packages/daemon/internal/dispatchtool/delegated_test.go
test -x "$LEGION_TEST_OMP"
"$LEGION_TEST_OMP" --version
psql "$LEGION_TEST_PG_DSN" -At -v ON_ERROR_STOP=1 -c "select current_setting('server_version'),current_setting('scram_iterations'),current_user"
work=$(mktemp -d "$TMPDIR/authority.XXXXXXXX")
root=$PWD
cat >"$report/wake_outcome_test.go" <<'ENDOUTCOME'
package main

import (
    "context"
    "crypto/sha256"
    "encoding/json"
    "errors"
    "fmt"
    "net/http"
    "net/http/httptest"
    "strconv"
    "strings"
    "testing"
    "time"

    server "github.com/nats-io/nats-server/v2/server"
    natsgo "github.com/nats-io/nats.go"
    "github.com/nats-io/nats.go/jetstream"
    "github.com/sjawhar/envoy/internal/bus"
    "github.com/sjawhar/envoy/internal/contracts"
    "github.com/sjawhar/envoy/internal/testwait"
    "github.com/sjawhar/envoy/listenerwire"
)

// Private server, one test at a time. The unmodified send handler only has
// the original connection. The second principal owns the protected subjects.
var probeURL string
func privateProbeURL(t *testing.T, fallback func(testing.TB)string)string{
    if probeURL=="" {return fallback(t)}
    return probeURL
}
const fixtureSession=gateReplaced
const protectedTarget="notifications.agent."+fixtureSession
const decisions="notifications.legion.infra.private_outcome."
const controlPath="/v2/internal/session-wake"
const fixtureActor="legion-daemon:INFRA"
const authToken="fixture-daemon"

type frozen55 struct{ Project,Session,Key,Text,Payload string }
type call55 struct{ Frozen frozen55; Action string; Open uint64; Epoch string }
type result55 struct{ Frozen frozen55; State,Epoch,Event string; Open uint64 }
func (f frozen55) subject()string{return fmt.Sprintf("%s%x",decisions,sha256.Sum256([]byte(f.Project+"/"+f.Session+"/"+f.Key)))}
func (f frozen55) message()contracts.Envelope{return contracts.AgentSendEnvelope(f.Session,f.Key,contracts.Message{Source:"agent",SourceSession:"legion-daemon:"+f.Project,Text:f.Text,Payload:&f.Payload})}
func encode55(v any)[]byte{ b,err:=json.Marshal(v);if err!=nil{panic(err)};return b }

type store55 struct{ nc *natsgo.Conn; stream jetstream.Stream; generation string }
func open55(t *testing.T, url string,init bool) *store55 {
    t.Helper()
    c,err:=natsgo.Connect(url,natsgo.UserInfo("private-writer","local-fixture"));if err!=nil{t.Fatal(err)}
    t.Cleanup(c.Close)
    js,err:=jetstream.New(c);if err!=nil{t.Fatal(err)}
    s,err:=js.Stream(t.Context(),bus.Stream);if err!=nil{t.Fatal(err)}
    if init {
        config:=s.CachedInfo().Config
        // Only on the private server. Keep receipts independent of the
        // duplicate window. Message TTL is enabled only for loss injection.
        config.AllowAtomicPublish=true
        config.AllowMsgTTL=true
        config.Duplicates=250*time.Millisecond
        config.MaxAge=0
        s,err=js.UpdateStream(t.Context(),config);if err!=nil{t.Fatal(err)}
    }
    info,err:=s.Info(t.Context());if err!=nil{t.Fatal(err)}
    if !info.Config.AllowAtomicPublish || info.Config.Duplicates!=250*time.Millisecond || info.Config.MaxAge!=0 || info.Config.Storage!=jetstream.FileStorage {t.Fatal("not the protected file stream")}
    return &store55{nc:c,stream:s,generation:info.Created.UTC().Format(time.RFC3339Nano)}
}
func (s *store55) read(ctx context.Context,f frozen55)(result55,uint64,error){
    m,err:=s.stream.GetLastMsgForSubject(ctx,f.subject());if err!=nil{return result55{},0,err}
    var v result55
    if json.Unmarshal(m.Data,&v)!=nil||v.Epoch!=s.generation || v.Frozen!=f || m.Subject!=f.subject() || m.Sequence==0 {return result55{},0,errors.New("receipt binding mismatch")}
    return v,m.Sequence,nil
}
func (s *store55) commit(m *natsgo.Msg)(uint64,int,error){
    msg,err:=s.nc.RequestMsg(m,3*time.Second);if err!=nil{return 0,0,err}
    var a struct{Seq uint64 `json:"seq"`; Error *struct{Code int `json:"err_code"`;Description string `json:"description"`} `json:"error"`}
    if err:=json.Unmarshal(msg.Data,&a);err!=nil{return 0,0,err}
    if a.Error!=nil{return 0,a.Error.Code,errors.New(a.Error.Description)}
    if a.Seq==0{return 0,0,errors.New("missing storage acknowledgement")}
    return a.Seq,0,nil
}
func marker55(f frozen55,state,epoch,event string,expected uint64)*natsgo.Msg{
    m:=natsgo.NewMsg(f.subject());m.Data=encode55(result55{f,state,epoch,event,expected});m.Header.Set(server.JSExpectedLastSubjSeq,strconv.FormatUint(expected,10));return m
}
// Only the initial, previously unattempted fixture may issue this. The
// HTTP operation cannot allocate a key or go back to an open state.
func (s *store55) prepare(t *testing.T, f frozen55,expire bool)call55{
    t.Helper()
    m:=marker55(f,"open",s.generation,"",0)
    if expire {m.Header.Set("Nats-TTL","1s")}
    seq,code,err:=s.commit(m);if err!=nil{t.Fatalf("open: %d %v",code,err)}
    if _,code,_:=s.commit(m);code!=10071 {t.Fatalf("second open did not fail compare: %d",code)}
    return call55{f,"original",seq,s.generation}
}
func (s *store55) stage(req call55,env contracts.Envelope)(*natsgo.Msg,error){
    // Stage the original event, then commit it only with the checked outcome.
    m:=natsgo.NewMsg(env.Topic);m.Data=encode55(env);m.Header.Set(server.JSBatchId,env.EventID);m.Header.Set(server.JSBatchSeq,"1")
    if err:=s.nc.PublishMsg(m);err!=nil{return nil,err}
    if err:=s.nc.FlushTimeout(2*time.Second);err!=nil{return nil,err}
    end:=marker55(req.Frozen,"original",s.generation,env.EventID,req.Open)
    end.Header.Set(server.JSBatchId,env.EventID);end.Header.Set(server.JSBatchSeq,"2");end.Header.Set(server.JSBatchCommit,"1")
    return end,nil
}
func (s *store55) handle(t *testing.T,rig *gateRig,r *http.Request,w http.ResponseWriter,barrier func()){
    var req call55
    if r.Method!="POST"||json.NewDecoder(r.Body).Decode(&req)!=nil{w.WriteHeader(400);return}
    f:=req.Frozen;env:=f.message()
    if !daemonSendsAsItself(r,env)||f.Project!="INFRA"||f.Session!=fixtureSession||!legionSessionWake(env,fixtureSession){w.WriteHeader(403);return}
    if req.Open==0 || req.Epoch!=s.generation{w.WriteHeader(503);return}
    latest,seq,err:=s.read(r.Context(),f);if err!=nil{w.WriteHeader(503);return}
    if latest.State=="open" {
        if seq!=req.Open {w.WriteHeader(503);return}
        var appendMsg *natsgo.Msg
        switch req.Action{
        case "original":
            ok,err:=rig.deps.holdsWakeRole(r.Context(),fixtureSession,env.SourceSession);if err!=nil||!ok {w.WriteHeader(409);return}
            appendMsg,err=s.stage(req,env);if err!=nil{t.Fatal(err)}
            if barrier!=nil {barrier()}
        case "fallback":appendMsg=marker55(f,"fallback",s.generation,"",req.Open)
        default:w.WriteHeader(400);return
        }
        _,code,err:=s.commit(appendMsg)
        if err!=nil && code!=10071{t.Fatalf("commit %s code=%d err=%v",req.Action,code,err)}
        if code==10071{t.Logf("server rejected late %s for %s expected=%d code=%d",req.Action,f.Key,req.Open,code)}
        latest,_,err=s.read(r.Context(),f);if err!=nil{w.WriteHeader(503);return}
    }
    if latest.Open!=req.Open || (latest.State!="original" && latest.State!="fallback") {w.WriteHeader(503);return}
    if latest.State!=req.Action {w.WriteHeader(409)}
    if _,err:=w.Write(encode55(latest));err!=nil{t.Fatal(err)}
}

func privateServer55(t *testing.T,dir string,protect bool)*server.Server {
    t.Helper()
    legacy:=&server.User{Username:"original"}
    if protect {legacy.Permissions=&server.Permissions{Publish:&server.SubjectPermission{Deny:[]string{protectedTarget,"notifications.agent.*."+fixtureSession,decisions+">"}}}}
    srv,err:=server.NewServer(&server.Options{Host:"127.0.0.1",Port:-1,JetStream:true,StoreDir:dir,NoLog:true,NoSigs:true,
        NoAuthUser:"original",Users:[]*server.User{legacy,{Username:"private-writer",Password:"local-fixture"},
        {Username:"observer",Password:"local-fixture",Permissions:&server.Permissions{Publish:&server.SubjectPermission{Allow:[]string{"$JS.API.STREAM.INFO."+bus.Stream,"$JS.API.STREAM.MSG.GET."+bus.Stream}},Subscribe:&server.SubjectPermission{Allow:[]string{"_INBOX.>"}}}}}})
    if err!=nil {t.Fatal(err)}
    go srv.Start()
    if !srv.ReadyForConnections(8*time.Second){t.Fatal("private server not ready")}
    t.Cleanup(func(){srv.Shutdown();srv.WaitForShutdown()})
    return srv
}
func authorized55(t *testing.T,url string)(*gateRig,*sessionStandIn){
    probeURL=url
    t.Cleanup(func(){probeURL=""})
    rig:=newGateRig(t)
    entry:=legionAgentEntry(fixtureSession,"INFRA-1","implementer")
    withLegionAgent(t,rig.deps,entry)
    stand:=registerWakeSession(t,rig)
    grantRoleClaim(t,rig.mux,fixtureSession,entry.RoleToken,replacedProcess,false)
    rig.broker.Says(authToken,daemonAnswer("INFRA",gatePerson,rig.caller.JKT()))
    return rig,stand
}
func reconnect55(t *testing.T,rig *gateRig,stand *sessionStandIn,winner result55)uint64 {
    seqs:=copiesSeqs(t,receiveFrames(t,stand,1),winner.Event)
    seq:=seqs[winner.Event]
    // Check the recipient subscription before and after its connection exits.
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
    rig.requireUnacknowledged(t,gateReplaced,seqs,winner.Event)
    awaitAckState(t,rig.consumers,gateReplaced,1,0)
    t.Logf("recipient disconnected with one pending ack for %s sequence %d", winner.Event,seq)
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
    again:=copiesSeqs(t,receiveFrames(t,back,1),winner.Event)
    if seq!=again[winner.Event] { t.Fatalf("different stream positions %d and %d",seq,again[winner.Event]) }
    awaitAckState(t,rig.consumers,gateReplaced,0,seq)
    t.Logf("lost ack: original recipient %s reconnected, redelivered same event %s at sequence %d, confirmed acknowledgement",gateReplaced,winner.Event,seq)
    t.Logf("actual listener delivered %s to %s key=%s",winner.Event,fixtureSession,winner.Frozen.Key)
    return seq
}
func TestUnrestrictedOriginalBypass(t *testing.T){
    srv:=privateServer55(t,t.TempDir(),false)
    rig,stand:=authorized55(t,srv.ClientURL())
    writer:=open55(t,srv.ClientURL(),true)
    f:=frozen55{"INFRA",fixtureSession,"legion-outbox:71:1731000000000000","A decision for the original session.",""}
    req:=writer.prepare(t,f,false)
    if _,_,err:=writer.commit(marker55(f,"fallback",writer.generation,"",req.Open));err!=nil{t.Fatal(err)}
    response:=daemonWakeRequest(t,rig,f.Key)
    var ans listenerwire.SendResponse
    if response.Code!=200||json.Unmarshal(response.Body.Bytes(),&ans)!=nil||ans.Recipient!=f.Session||ans.EventID==""{t.Fatalf("adverse control not live: %d %s",response.Code,response.Body.String())}
    old,_,err:=writer.read(t.Context(),f);if err!=nil||old.State!="fallback"{t.Fatal("no fallback control")}
    seq:=copiesSeqs(t,receiveFrames(t,stand,1),ans.EventID)[ans.EventID]
    t.Logf("adverse old writer bypass confirmed: fallback plus original event=%s sequence=%d",ans.EventID,seq)
}
func TestProtectedOriginalAndFallback(t *testing.T){
    var original,fallback call55
    var winner result55
    var sequence uint64
    var stale *natsgo.Msg
    dir:=t.TempDir()
    ok:=t.Run("admission",func(t *testing.T){
        srv:=privateServer55(t,dir,true)
        rig,stand:=authorized55(t,srv.ClientURL())
        writer:=open55(t,srv.ClientURL(),true)
        var barrier func()
        rig.mux.HandleFunc(controlPath,func(w http.ResponseWriter,r *http.Request){writer.handle(t,rig,r,w,barrier)})
        invoke:=func(req call55,credential string,want int)result55{
            res:=rig.postOn(t,credential,controlPath,string(encode55(req)))
            if res.Code!=want {t.Fatalf("%s on %s: got %d %s want %d",req.Action,req.Frozen.Key,res.Code,res.Body.String(),want)}
            var v result55
            if want==200||want==409 {
                if json.Unmarshal(res.Body.Bytes(),&v)!=nil||v.Frozen!=req.Frozen||v.Open!=req.Open||v.Epoch!=req.Epoch {t.Fatalf("invalid outcome: %s",res.Body.String())}
            }
            return v
        }
        f:=frozen55{"INFRA",fixtureSession,"legion-outbox:71:1731000000000000","A decision for the original session.",""}
        fallback=writer.prepare(t,f,false)
        foreign:=rig.personToken(fixtureSession,gatePerson)
        invoke(fallback,foreign,403)
        other:=fallback;other.Frozen.Project="OTHER";invoke(other,authToken,403)
        other=fallback;other.Frozen.Session="replacement";invoke(other,authToken,403)
        other=fallback;other.Frozen.Payload="altered";invoke(other,authToken,503)
        other=fallback;other.Frozen.Text="altered";invoke(other,authToken,503)
        other=fallback;other.Frozen.Key="legion-outbox:72:1731000000000000";invoke(other,authToken,503)
        other=fallback;other.Epoch="previous";invoke(other,authToken,503)
        other=fallback;other.Open=0;invoke(other,authToken,503)
        other=fallback;other.Open++;invoke(other,authToken,503)
        t.Log("binding controls denied person, project, session, payload, text, missing history, wrong epoch, legacy and wrong revision")
        // The original batch has been sent to the server before settlement.
        // The final comparison is evaluated by the server on commit.
        settle:=fallback;settle.Action="fallback"
        barrier=func(){
            barrier=nil
            result:=invoke(settle,authToken,200)
            if result.State!="fallback" || result.Event!=""{t.Fatal("unexpected first fallback")}
            t.Logf("fallback won while original staged open=%d",settle.Open)
        }
        if got:=invoke(fallback,authToken,409);got.State!="fallback"{t.Fatal("late original was accepted")}
        if _,err:=writer.stream.GetLastMsgForSubject(t.Context(),protectedTarget);!errors.Is(err,jetstream.ErrMsgNotFound){t.Fatalf("partial atomic publish: %v",err)}
        t.Log("late batch excluded before any consumer delivery")
        writer.nc.Close();writer=open55(t,srv.ClientURL(),false)
        if got:=invoke(settle,authToken,200);got.State!="fallback"{t.Fatal("lost fallback on reopen")}
        // Release the old HTTP handler with its original privileges restricted
        // on the test server. Verify a server-side refusal, not a timeout.
        failed:=make(chan string,16)
        legacyCtx,stop:=context.WithTimeout(t.Context(),6*time.Second);defer stop()
        handler:=func(_ *natsgo.Conn,_ *natsgo.Subscription,err error){
            select{case failed<-err.Error():default:}
            // No storage ack exists for a permission refusal. Stop waiting
            // once the server itself identifies the denied target.
            if strings.Contains(strings.ToLower(err.Error()),"permissions violation") && strings.Contains(err.Error(),protectedTarget){stop()}
        }
        legacy:=rig.harness.client.Connection();legacy.SetErrorHandler(handler)
        reqBody:=string(encode55(map[string]any{"target_session":fixtureSession,"source":"agent","source_session":fixtureActor,"message":f.Text,"idempotency_key":f.Key,"handoff":false,"connected_only":true}))
        req:=brokerTokenRequest(t,rig.caller,http.MethodPost,"/v1/messages/send",authToken,reqBody)
        rejected:=httptest.NewRecorder()
        rig.front.ServeHTTP(rejected,req.WithContext(legacyCtx))
        if !errors.Is(legacyCtx.Err(),context.Canceled){t.Fatalf("did not observe old writer permission refusal: %v",legacyCtx.Err())}
        if rejected.Code==200{t.Fatal("old listener succeeded under restriction")}
        denied:=func(subject string){
            select{case got:=<-failed:if !strings.Contains(strings.ToLower(got),"permissions violation")|| !strings.Contains(got,subject){t.Fatalf("wrong lower-level failure %s",got)};t.Logf("server denied %s: %s",subject,got)
            case <-time.After(4*time.Second):t.Fatalf("no server rejection for %s",subject)}
        }
        denied(protectedTarget)
        if err:=legacy.Publish(f.subject(),[]byte("bad"));err!=nil{t.Fatal(err)};denied(f.subject())
        readOnly,err:=natsgo.Connect(srv.ClientURL(),natsgo.UserInfo("observer","local-fixture"),natsgo.ErrorHandler(handler));if err!=nil{t.Fatal(err)};defer readOnly.Close()
        reader,err:=jetstream.New(readOnly);if err!=nil{t.Fatal(err)}
        rs,err:=reader.Stream(t.Context(),bus.Stream);if err!=nil{t.Fatal(err)}
        if _,err:=rs.GetLastMsgForSubject(t.Context(),f.subject());err!=nil{t.Fatal(err)}
        if err:=readOnly.Publish(protectedTarget,[]byte("bad"));err!=nil{t.Fatal(err)};denied(protectedTarget)
        t.Log("rollback of the original handler denied, daemon read allowed and data publish denied")
        f.Key="legion-outbox:73:1731000000000000";f.Payload="immutable selection B"
        original=writer.prepare(t,f,false)
        winner=invoke(original,authToken,200)
        if winner.State!="original"||winner.Event==""{t.Fatal("original not committed")}
        writer.nc.Close();writer=open55(t,srv.ClientURL(),false)
        if again:=invoke(original,authToken,200);again!=winner{t.Fatal("replayed request changed original")}
        tryFallback:=original;tryFallback.Action="fallback"
        if again:=invoke(tryFallback,authToken,409);again!=winner{t.Fatal("late fallback followed stored wake")}
        sequence=reconnect55(t,rig,stand,winner)
        stored,err:=writer.stream.GetMsg(t.Context(),sequence);if err!=nil{t.Fatal(err)}
        var got contracts.Envelope
        if json.Unmarshal(stored.Data,&got)!=nil || got.Topic!=protectedTarget || got.EventID!=winner.Event || got.Payload!=f.Payload || got.PayloadSummary!=f.Text || got.SourceSession!=fixtureActor || got.DedupeKey!="agent."+f.Session+"."+f.Key {t.Fatal("wrong stored event or payload")}
        if _,err:=writer.stream.GetMsg(t.Context(),sequence+1,jetstream.WithGetMsgSubject(protectedTarget));!errors.Is(err,jetstream.ErrMsgNotFound){t.Fatal("extra stored wake")}
        t.Logf("original delivered once, locked payload, lost acknowledgement and reconnect, late fallback refused open=%d event=%s",original.Open,winner.Event)
        f.Key="legion-outbox:74:1731000000000000"
        lost:=writer.prepare(t,f,true)
        stale=marker55(f,"fallback",lost.Epoch,"",lost.Open)
        testwait.Until(t,"the injected open record to expire",func()(string,bool){_,_,err:=writer.read(t.Context(),f);return fmt.Sprint(err),errors.Is(err,jetstream.ErrMsgNotFound)})
        invoke(lost,authToken,503);lost.Action="fallback";invoke(lost,authToken,503)
        if _,code,_:=writer.commit(stale);code!=10071{t.Fatalf("expired compare accepted: %d",code)}
        if invoke(settle,authToken,200).State!="fallback"||invoke(original,authToken,200)!=winner{t.Fatal("terminal outcomes failed beyond duplicate window")}
        t.Log("missing open stays pending for both operations, stale append rejected, winners survive duplicate window")
    })
    if !ok{t.Fatal("admission did not complete")}
    t.Run("server-restart",func(t *testing.T){
        srv:=privateServer55(t,dir,true);s:=open55(t,srv.ClientURL(),false)
        for _,req:=range []call55{original,fallback}{
            result,_,err:=s.read(t.Context(),req.Frozen)
            if err!=nil||result.Epoch!=req.Epoch||result.Open!=req.Open {t.Fatalf("lost durable outcome %v",err)}
            if req==original && result!=winner || req==fallback && result.State!="fallback"{t.Fatal("winner changed on restart")}
            if _,code,_:=s.commit(marker55(req.Frozen,"fallback",req.Epoch,"",req.Open));code!=10071{t.Fatal("stale revision reused")}
        }
        if _,code,_:=s.commit(stale);code!=10071 {t.Fatal("expired revision reusable after restart")}
        stored,err:=s.stream.GetMsg(t.Context(),sequence);if err!=nil{t.Fatal(err)}
        var env contracts.Envelope
        if json.Unmarshal(stored.Data,&env)!=nil||env.EventID!=winner.Event{t.Fatal("lost original event")}
        t.Logf("file server restarted, both outcomes durable, stale revisions rejected, original sequence=%d event=%s",sequence,winner.Event)
    })
}
ENDOUTCOME
sed 's/url := testnats.URL(t)/url := privateProbeURL(t, testnats.URL)/' packages/envoy/cmd/listener/role_takeover_copies_test.go >"$report/copies_test.go"
printf '%s  %s\n' 29e9624813233c4f9df75b399844dc63c6846c3265b5fb255100a821e4b0d808 "$report/wake_outcome_test.go" d153e42a6beedc78485ab657a9a36a6bd5f00b54f39f2683caea98d82231f6da "$report/copies_test.go" 165533e470bc67f0ebff0e53cab32c5f8baf3bb382339c11d62a2e3dad73e974 packages/envoy/cmd/listener/api.go | sha256sum --check
cat >"$report/overlay.json" <<EOF
{"Replace":{"$root/packages/envoy/cmd/listener/role_takeover_copies_test.go":"$report/copies_test.go","$root/packages/envoy/cmd/listener/wake_outcome_test.go":"$report/wake_outcome_test.go"}}
EOF
cd packages/envoy
status=0
env GOFLAGS=-p=3 GOMAXPROCS=3 GOMEMLIMIT=4200MiB go test -count=1 -parallel=1 -timeout=9m -v -overlay "$report/overlay.json" -run '^(TestUnrestrictedOriginalBypass|TestProtectedOriginalAndFallback)$' ./cmd/listener >"$report/positive.log" 2>&1 || status=1
cat "$report/positive.log"
for check in TestUnrestrictedOriginalBypass TestProtectedOriginalAndFallback TestProtectedOriginalAndFallback/admission TestProtectedOriginalAndFallback/server-restart; do
 grep -Fq -- "--- PASS: $check (" "$report/positive.log" || status=1
done
if grep -Fq -- '--- SKIP:' "$report/positive.log"; then status=1; fi
exit "$status"
