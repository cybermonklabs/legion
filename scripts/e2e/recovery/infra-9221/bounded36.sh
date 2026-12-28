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
work=$(mktemp -d "$TMPDIR/late.XXXXXXXX")
root=$PWD
cat >"$work/late_listener_test.go" <<'ENDLISTENER'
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
ENDLISTENER
cat >"$work/late_daemon_test.go" <<'ENDDAEMON'
package daemon

import (
    "crypto/sha256"
    "errors"
    "github.com/sjawhar/legion/daemon/internal/testwait"
    "bufio"
    "context"
    "encoding/json"
    "fmt"
    "io"
    "net"
    "net/http"
    "net/url"
    "os"
    "os/exec"
    "strings"
    "sync"
    "testing"
    "time"

    "github.com/jackc/pgx/v5"
    "github.com/nats-io/nats.go/jetstream"
    "github.com/sjawhar/legion/daemon/internal/claim"
    "github.com/sjawhar/legion/daemon/internal/intake"
    "github.com/sjawhar/legion/daemon/internal/notify"
    "github.com/sjawhar/legion/daemon/internal/phase"
    "github.com/sjawhar/legion/daemon/internal/record"
    "github.com/sjawhar/legion/daemon/internal/store"
    "github.com/sjawhar/legion/daemon/internal/supervise"
)

// No synthetic publisher. Hold the listener's actual NATS write on the wire.
func lateTransport(t *testing.T, upstream, topic string) (string, <-chan struct{}, func()) {
    t.Helper()
    u,err:=url.Parse(upstream);if err!=nil || (u.Hostname()!="127.0.0.1" && u.Hostname()!="localhost"){t.Fatalf("isolated loopback required: %v",err)}
    ln,err:=net.Listen("tcp","127.0.0.1:0");if err!=nil {t.Fatal(err)}
    blocked,release:=make(chan struct{}),make(chan struct{})
    var once sync.Once
    open:=sync.OnceFunc(func(){close(release)})
    t.Cleanup(func(){open();ln.Close()})
    go func(){
        for {
            c,err:=ln.Accept();if err!=nil{return}
            go func(){
                defer c.Close()
                dst,err:=net.DialTimeout("tcp",u.Host,3*time.Second);if err!=nil{return};defer dst.Close()
                go func(){io.Copy(c,dst);c.Close()}()
                reader:=bufio.NewReader(c)
                for {
                    line,err:=reader.ReadString('\n');if err!=nil{return}
                    if strings.HasPrefix(line,"HPUB "+topic+" ") || strings.HasPrefix(line,"PUB "+topic+" ") {
                        once.Do(func(){close(blocked)})
                        <-release
                    }
                    if _,err:=io.WriteString(dst,line);err!=nil{return}
                }
            }()
        }
    }()
    return "nats://"+ln.Addr().String(),blocked,open
}

type lateReader struct {
    jetstream.JetStream
    afterRead func(uint64)
}
func (j *lateReader) Stream(ctx context.Context, name string)(jetstream.Stream,error){
    s,err:=j.JetStream.Stream(ctx,name)
    if err==nil && name=="ENVOY_NOTIFICATIONS" && j.afterRead!=nil {f:=j.afterRead;j.afterRead=nil;f(s.CachedInfo().State.LastSeq)}
    return s,err
}

func TestFenceFallbackBeforePublish(t *testing.T){lateCommit(t,"fallback")}
func TestFenceAdmittedBeforeFallback(t *testing.T){lateCommit(t,"admitted")}
func TestFenceCrashAfterAdmission(t *testing.T){lateCommit(t,"crash")}
func TestFenceExpiresAfterAdmission(t *testing.T){lateCommit(t,"expired-admission")}
func TestFenceExpiresAfterFallback(t *testing.T){lateCommit(t,"expired-fallback")}
func TestFenceDoesNotConstrainOldListener(t *testing.T){lateCommit(t,"old")}
func lateCommit(t *testing.T,mode string){
    legacy:=false

    t.Helper()
    pool:=isolatedOutboxPool(t)
    r:=pauseRigOn(t,nil,"INFRA",pool.Config().ConnString())
    issue:=r.issue(1)
    worker:=r.running(issue,claim.RoleImplementer,supervise.StateIdle)
    const original="ses_gate_replaced"
    worker.Session,worker.SessionFile=original,"/sessions/"+original+".jsonl"
    r.seed(r.root(issue,phase.Implementing),worker)
    r.envoy.registered(worker.Token,original)
    r.envoy.sendStatus=http.StatusServiceUnavailable
    topic:="notifications.agent."+original
    proxy,blocked,release:=lateTransport(t,r.cfg.NatsURLs[0],topic)
    ctx,cancel:=context.WithTimeout(t.Context(),50*time.Second);defer cancel()
    binary:=os.Getenv("LATE_LISTENER");if mode=="old"{binary=os.Getenv("OLD_LISTENER")}
    cmd:=exec.CommandContext(ctx,binary,"-test.count=1","-test.v","-test.run=^TestLateListenerCommit$")
    cmd.Env=append(os.Environ(),"LATE_URL="+proxy,"PROBE_MODE="+mode)
    cmd.Dir=os.Getenv("LATE_LISTENER_DIR")
    in,err:=cmd.StdinPipe();if err!=nil{t.Fatal(err)}
    out,err:=cmd.StdoutPipe();if err!=nil{t.Fatal(err)};cmd.Stderr=cmd.Stdout
    if err:=cmd.Start();err!=nil{t.Fatal(err)}
    hold:=make(chan struct{})
    gate:=blocked
    if mode=="fallback" || mode=="expired-fallback" || mode=="crash" {gate=hold}
    ready:=make(chan struct{});done:=make(chan error,1)
    go func(){scan:=bufio.NewScanner(out);for scan.Scan(){l:=scan.Text();t.Log(l);if l=="late listener ready"{close(ready)};if l=="authenticated before reservation" || l=="authenticated and reserved before crash"{close(hold)}};done<-cmd.Wait();close(done)}()
    defer func(){release();in.Close();cancel();<-done}()
    select{case <-ready:case err:=<-done:t.Fatalf("listener startup: %v",err);case <-ctx.Done():t.Fatal(ctx.Err())}
    r.envoy.storeDirect=func(body pauseDirectSend)error{
        if body.Target!=original || body.Source!="legion-daemon:INFRA" || !body.Live || body.Key=="" {return fmt.Errorf("wrong request: %+v",body)}
        if err:=json.NewEncoder(in).Encode(body);err!=nil{return err}
        select{case <-gate:return nil;case <-ctx.Done():return ctx.Err();case err:=<-done:return fmt.Errorf("listener exited before barrier: %v",err)}
    }
    r.boot()
    js:=workflowJetStream(t,r.cfg.NatsURLs[0])
    watchCfg:=jetstream.ConsumerConfig{FilterSubject:topic,DeliverPolicy:jetstream.DeliverNewPolicy,AckPolicy:jetstream.AckExplicitPolicy}
    var short jetstream.Consumer
    if mode=="crash" {
        short,err=js.CreateConsumer(ctx,"ENVOY_NOTIFICATIONS",watchCfg);if err!=nil{t.Fatal(err)}
        actual,err:=short.Info(ctx);if err!=nil{t.Fatal(err)}
        if actual.Config.InactiveThreshold<=0 || actual.Config.FilterSubject!=topic{t.Fatalf("missing default observer lifetime %+v",actual.Config)}
        t.Logf("default observer name=%s ttl=%s",actual.Name,actual.Config.InactiveThreshold)
    }
    watchCfg.InactiveThreshold=time.Minute
    watchCfg.MaxAckPending,watchCfg.MaxWaiting=1,1
    delivered,err:=js.CreateConsumer(ctx,"ENVOY_NOTIFICATIONS",watchCfg);if err!=nil{t.Fatal(err)}
    initial,err:=delivered.Info(ctx);if err!=nil{t.Fatal(err)}
    witness:=initial.Name
    if witness=="" || initial.Config.InactiveThreshold!=time.Minute || initial.Config.FilterSubject!=topic || initial.Delivered.Consumer!=0 {t.Fatal("wrong initial observer")}
    t.Logf("bounded observer name=%s ttl=%s initial delivered=%d",witness,initial.Config.InactiveThreshold,initial.Delivered.Consumer)
    decision:=&record.AgentMessageDecision{ID:"dispatch:late",Asker:"user:test@example.com",Text:"Apply B.",Ref:"dispatch://INFRA-1/ask/late"}
    message:=record.AgentMessage{Claim:worker.Token,Role:worker.Role,Session:original,Text:"Apply B.",Decision:decision}
    id:=r.enqueue(issue,message)
    select{case <-gate:case <-ctx.Done():t.Fatal(ctx.Err());case err:=<-done:t.Fatalf("listener did not publish: %v",err)}
    r.eventually("lost response after actual listener admission",func()bool{return r.count(`select count(*) from outbox where id=$1 and attempts>0 and first_publish is not null and not first_publish ? 'notice_recorded'`,id)==1})
    r.d.stop()
    if mode=="crash" {
        if _,err:=fmt.Fprintln(in,"crash");err!=nil{t.Fatal(err)}
        err:=<-done
        if err==nil || cmd.ProcessState==nil || cmd.ProcessState.ExitCode()!=87 {t.Fatalf("expected listener crash: %v",err)}
        t.Log("confirmed one listener exit 87 between admission and publish")
    }
    worker.Abandoned=supervise.AbandonedSession{Session:original,SessionFile:worker.SessionFile,At:r.clock.Now(),Why:"fresh session requested"}
    worker.Session,worker.SessionFile="ses_successor","/sessions/ses_successor.jsonl"
    if _,err:=r.st.PutClaim(ctx,worker);err!=nil{t.Fatal(err)}
    if _,err:=r.pool.Exec(ctx, `update outbox set lease_token='',lease_until=null,attempts=0,next_at=now()-interval '1 minute',first_publish=case when $2 then first_publish-'stream_created'-'stream_seq' else first_publish end where id=$1`,id,legacy);err!=nil{t.Fatal(err)}
    var row record.OutboxRow
    if err:=store.Transact(ctx,r.pool,func(ctx context.Context,tx pgx.Tx)error{
        var ok bool
        row,ok,err=r.records.ClaimRow(ctx,tx,id,time.Now().UTC(),time.Minute)
        if err==nil && !ok{return fmt.Errorf("original row is not claimable")};return err
    });err!=nil{t.Fatal(err)}
    if row.FirstPublish==nil || (row.FirstPublish.StreamCreated=="")!=legacy {t.Fatalf("wrong cursor: %+v",row.FirstPublish)}
    wrapped:=&lateReader{JetStream:js}
    noRead:=func(context.Context,string,int64)(json.RawMessage,bool,error){return nil,false,fmt.Errorf("unexpected read")}
    history,err:=intake.OpenConsumers(ctx,wrapped,r.pool,intake.ConsumerSpec{Project:"LATE",ReadDispatchEvent:noRead,ReadDispatchProjectEvent:noRead});if err!=nil{t.Fatal(err)};defer history.Close()
    runtime:=&workflowRuntime{dispatchProject:r.cfg.Project,stateRun:"witness",records:r.records}
    box:=&outbox{pool:r.pool,records:r.records,project:r.project,dispatchProject:r.cfg.Project,supervisor:r.supervisor(),notices:notify.New(r.cfg.EnvoyURL,""),now:time.Now,log:quietLogger(),wakeHistory:func()*intake.Consumers{return history},queueWorkerEvent:runtime.queueWorkerEvent}
    stream,err:=js.Stream(ctx,"ENVOY_NOTIFICATIONS");if err!=nil{t.Fatal(err)}
    key:=row.FirstPublish.DedupeKey
    name:=claimName(topic,key)
    ensureOwner:=func(want string){
        c,err:=stream.Consumer(ctx,name);if err!=nil{t.Fatal(err)}
        info,err:=c.Info(ctx);if err!=nil{t.Fatal(err)}
        if info.Config.Description!=want || info.Config.FilterSubject!=topic || info.NumAckPending!=0 || info.Delivered.Consumer!=0 {t.Fatalf("wrong stored owner/config %+v",info)}
        t.Logf("observed %s owner=%s pending=%d reservation deliveries=0",name,want,info.NumPending)
    }
    awaitExpiry:=func(want string){
        ensureOwner(want)
        testwait.WithinPolling(t,10*time.Second,75*time.Millisecond,"the isolated admission consumer to expire",func()bool{
            _,err:=stream.Consumer(ctx,name)
            if err!=nil && !errors.Is(err,jetstream.ErrConsumerNotFound){t.Fatal(err)}
            return errors.Is(err,jetstream.ErrConsumerNotFound)
        })
        t.Logf("expired confirmed %s owner=%s",name,want)
    }
    if mode=="expired-admission" {awaitExpiry("listener")}
    beforeRelay=func(ctx context.Context,target,asked string)error{
        if target!=original || asked!=key {t.Fatal("unexpected decision key")}
        won,err:=reserveWake(ctx,js,topic,key,mode,"fallback");if err!=nil{t.Fatal(err)}
        if !won{return errors.New("listener already admitted")}
        return nil
    }
    defer func(){beforeRelay=nil}()
    var event string
    var sequence uint64
    observeReceipt:=func(last uint64){
        release()
        item,err:=delivered.Next(jetstream.FetchMaxWait(5*time.Second));if err!=nil{t.Fatal(err)}
        meta,err:=item.Metadata();if err!=nil{t.Fatal(err)}
        var got intake.HandoffEnvelope
        if err:=json.Unmarshal(item.Data(),&got);err!=nil || got.SourceSession!="legion-daemon:INFRA" || got.Topic!=topic || got.DedupeKey!="agent."+original+"."+row.FirstPublish.DedupeKey || got.PayloadSummary!=message.Text || meta.Sequence.Stream<=last {t.Fatalf("wrong late commit: %+v %v",got,err)}
        event,sequence=got.EventID,meta.Sequence.Stream
        if event==""{t.Fatal("no stream event id")}
        if err:=item.DoubleAck(ctx);err!=nil{t.Fatal(err)}
        t.Logf("real receipt legacy=%t snapshot=%d stored=%d key=%s event=%s",legacy,last,meta.Sequence.Stream,got.DedupeKey,event)
    }
    var seen bool
    var observed uint64
    wrapped.afterRead=func(last uint64){seen=true;observed=last}
    count:=func()int{return r.count(`select count(*) from processed_events where source='agent-decision' and event_id=$1`,decision.ID)}
    remaining:=func()int{return r.count(`select count(*) from outbox where id=$1`,id)}
    first:=box.agentMessage(ctx,row,message)
    if !seen || wrapped.afterRead!=nil{t.Fatal("no stream observation")}
    t.Logf("before release mode=%s row=%d decision commits=%d result=%v",mode,remaining(),count(),first)
    owner:="fallback"
    if mode=="admitted" || mode=="crash" {
        owner="listener"
        if first==nil || !strings.Contains(first.Error(),"listener already admitted") || count()!=0 || remaining()!=1 {t.Fatal("admitted publish lost exclusion")}
    } else if first!=nil || count()!=1 || remaining()!=0 {t.Fatal("expected fallback win")}
    ensureOwner(owner)
    won,err:=reserveWake(ctx,js,topic,key,mode,owner);if err!=nil || !won{t.Fatalf("same owner replay: %v %v",won,err)}
    if mode=="expired-fallback" {awaitExpiry(owner);owner="listener"}
    if mode=="fallback" || mode=="expired-fallback" {
        if _,err:=fmt.Fprintln(in,"release");err!=nil{t.Fatal(err)}
    }
    deliveredWake:=mode!="crash" && mode!="fallback"
    if deliveredWake {observeReceipt(observed)} else {release()}
    if mode!="crash" {if err:=<-done;err!=nil{t.Fatalf("listener: %v",err)}}
    if mode=="admitted" {
        if err:=box.agentMessage(ctx,row,message);err!=nil{t.Fatal(err)}
        if count()!=0 || remaining()!=0 {t.Fatal("stored late receipt not resolved")}
    }
    if mode=="crash" {
        if again:=box.agentMessage(ctx,row,message);again==nil || !strings.Contains(again.Error(),"listener already admitted") || count()!=0 || remaining()!=1 {t.Fatalf("crashed admission lost: %v",again)}
    }
    awaitExpiry(owner)
    // The extra pull consumer never fetched anything and has been removed by the server.
    msg,err:=stream.GetMsg(ctx,observed+1,jetstream.WithGetMsgSubject(topic))
    if deliveredWake {
        var item intake.HandoffEnvelope
        if err!=nil || msg.Sequence!=sequence || json.Unmarshal(msg.Data,&item)!=nil || item.EventID!=event {t.Fatalf("receipt lost at expiry: %v",err)}
        if _,err:=stream.GetMsg(ctx,sequence+1,jetstream.WithGetMsgSubject(topic));!errors.Is(err,jetstream.ErrMsgNotFound){t.Fatalf("extra wake: %v",err)}
    }else if !errors.Is(err,jetstream.ErrMsgNotFound) {t.Fatalf("unexpected publication: %v",err)}
    if mode=="crash" {
        testwait.WithinPolling(t,12*time.Second,100*time.Millisecond,"the default probe to expire independently",func()bool{
            _,err:=short.Info(ctx)
            if err!=nil && !errors.Is(err,jetstream.ErrConsumerNotFound){t.Fatalf("default observer read: %v",err)}
            return errors.Is(err,jetstream.ErrConsumerNotFound)
        })
        t.Log("default observer disappeared, unknown without the bounded witness")
    }
    stats,err:=delivered.Info(ctx);if err!=nil{t.Fatalf("final independent observer %s: %v",witness,err)}
    if stats.Name!=witness || stats.Config.FilterSubject!=topic || !stats.Created.Equal(initial.Created) || stats.Config.MaxWaiting!=1 || stats.Config.MaxAckPending!=1 {t.Fatal("observer identity or bounds changed")}
    if stats.NumAckPending!=0 || stats.NumPending!=0 || (deliveredWake && stats.AckFloor.Stream!=sequence) || (!deliveredWake && stats.Delivered.Consumer!=0){t.Fatalf("independent consumer: %+v",stats)}
    t.Logf("after cleanup mode=%s delivered=%v event=%s sequence=%d ack_floor=%d stream retained=%v",mode,deliveredWake,event,sequence,stats.AckFloor.Stream,deliveredWake)
    // Only the fixture that created this ephemeral observation consumer deletes it.
    // The daemon and listener rely exclusively on automatic expiry of their reservation.
    if err:=stream.DeleteConsumer(ctx,witness);err!=nil{t.Fatalf("remove own observer %s: %v",witness,err)}
    if _,err:=stream.Consumer(ctx,witness);!errors.Is(err,jetstream.ErrConsumerNotFound){t.Fatalf("observer cleanup unknown: %v",err)}
    if _,err:=stream.Consumer(ctx,name);!errors.Is(err,jetstream.ErrConsumerNotFound){t.Fatalf("reservation cleanup unknown: %v",err)}
    t.Logf("observer cleanup confirmed %s, reservation absent %s",witness,name)
    if mode=="crash" {
        if count()!=0 || remaining()!=1 || len(r.envoy.sentDirect())!=1{t.Fatal("crash should be pending")}
        t.Log("crashed before storage: replay held, then admission expired, no durable distinction from absence, outcome unknown")
        return
    }
    rebindHeldPorts(t,&r.cfg);r.envoy.registered(worker.Token,worker.Session);r.boot();r.controllerUp();r.envoy.registered(r.controller(),r.claim(r.controller()).Session)
    publications:=func()int{n:=0;for _,post:=range r.envoy.publishedTo(r.controller()) {var notice record.Notice;if json.Unmarshal([]byte(post.payload),&notice)==nil && notice.AgentDecision!=nil && notice.AgentDecision.ID==decision.ID && notice.AgentDecision.Session==original {n++}};return n}
    if count()!=0{r.eventually("controller publication after late acceptance",func()bool{return publications()!=0})}
    want:=1;if mode=="admitted"{want=0}
    if count()!=want || publications()!=want || len(r.envoy.sentDirect())!=1 || remaining()!=0 {t.Fatal("wrong count after restart")}
    t.Logf("observed mode=%s stored=%v controller commits=%d publications=%d sends=%d duplicate=%v",mode,deliveredWake,count(),publications(),len(r.envoy.sentDirect()),deliveredWake && publications()!=0)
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
ENDDAEMON
file=packages/envoy/cmd/listener/role_takeover_copies_test.go
sed 's/url := testnats.URL(t)/url := lateURL(t, testnats.URL)/' "$file" >"$work/copies_test.go"
cat >"$work/old_listener_test.go" <<'ENDOLD'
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
ENDOLD
cat >"$work/fence.patch" <<'ENDPATCH'
diff --git a/packages/envoy/cmd/listener/api.go b/packages/envoy/cmd/listener/api.go
--- a/packages/envoy/cmd/listener/api.go
+++ b/packages/envoy/cmd/listener/api.go
@@ -512,6 +512,8 @@
 	return true
 }
 
+var tryAdmission func(context.Context,contracts.Envelope)error
+
 func sendHandler(d *listenerDeps, logger *logging.Logger) http.HandlerFunc {
 	return func(w http.ResponseWriter, r *http.Request) {
 		record, w := beginMessageRoute(w, r, logger, sendRoute)
@@ -854,6 +856,7 @@
 				return original, err
 			}
 			if body.IdempotencyKey != "" {
+				if tryAdmission!=nil && legionSessionWake(item,targetSession) {if err:=tryAdmission(ctx,item);err!=nil{return bus.StoredAck{},err}}
 				return d.client.PublishAckByKeyWithinKeptFor(ctx, item, keep)
 			}
 			return d.client.PublishAckWithinKeptFor(ctx, item, keep)
diff --git a/packages/daemon/internal/daemon/agent_message.go b/packages/daemon/internal/daemon/agent_message.go
--- a/packages/daemon/internal/daemon/agent_message.go
+++ b/packages/daemon/internal/daemon/agent_message.go
@@ -129,6 +129,7 @@
 		}
 	}
 	if abandoned {
+		if beforeRelay!=nil && row.FirstPublish!=nil {if err:=beforeRelay(ctx,payload.Session,row.FirstPublish.DedupeKey);err!=nil{return err}}
 		return finish(ctx, false, 0)
 	}
 	return r.deliverHeld(ctx, row, heldMessage{token: token, role: payload.Role, session: payload.Session,
@@ -236,3 +237,5 @@
 	}
 	return routedDecisions{outbox: r, now: r.now, log: r.log}.Pass(ctx, *decision)
 }
+
+var beforeRelay func(context.Context,string,string)error
ENDPATCH
mkdir -p "$work/files/packages/daemon/internal/daemon" "$work/files/packages/envoy/cmd/listener"
cp packages/envoy/cmd/listener/api.go "$work/files/packages/envoy/cmd/listener/api.go"
cp packages/daemon/internal/daemon/agent_message.go "$work/files/packages/daemon/internal/daemon/agent_message.go"
(cd "$work/files" && git apply --no-index "$work/fence.patch")
cp "$work/files/packages/envoy/cmd/listener/api.go" "$work/api.go"
cp "$work/files/packages/daemon/internal/daemon/agent_message.go" "$work/agent_message.go"
(cd "$work" && printf '%s  %s\n' 4cb7bf497649c591b1d73da20a673b5bbf347006fa5d2bf71e293ba3059cbd4b api.go ff98b3f159e1de9fa87afba436cc93b9634ef9cb69e464389a37574bcdedc406 agent_message.go 7cf3e0866f89d969ee882c4619e806489f897e3552253abd6611c3d786f23ddb old_listener_test.go 2ffd560051f5313fdc2ca9c55adbdf430b581ef37f3b0cbad25463e6ef7f7de2 late_listener_test.go a8c79215c1244adc29fefa140362e7ebf588dd93ff338e2587ea55bfb6ebd8eb late_daemon_test.go | sha256sum --check)
cat >"$work/old.json" <<EOF
{"Replace":{"$root/$file":"$work/copies_test.go","$root/packages/envoy/cmd/listener/late_listener_test.go":"$work/old_listener_test.go"}}
EOF
cat >"$work/overlay.json" <<EOF
{"Replace":{"$root/$file":"$work/copies_test.go","$root/packages/envoy/cmd/listener/late_listener_test.go":"$work/late_listener_test.go","$root/packages/daemon/internal/daemon/late_daemon_test.go":"$work/late_daemon_test.go","$root/packages/envoy/cmd/listener/api.go":"$work/api.go","$root/packages/daemon/internal/daemon/agent_message.go":"$work/agent_message.go"}}
EOF
cp "$work/late_daemon_test.go" "$work/late_listener_test.go" "$work/old_listener_test.go" "$work/copies_test.go" "$work/overlay.json" "$work/old.json" "$work/fence.patch" "$work/api.go" "$work/agent_message.go" "$report/"
(cd packages/envoy && env GOFLAGS=-p=3 GOMAXPROCS=3 GOMEMLIMIT=4200MiB go test -c -overlay "$work/old.json" -o "$work/original" ./cmd/listener && env GOFLAGS=-p=3 GOMAXPROCS=3 GOMEMLIMIT=4200MiB go test -c -overlay "$work/overlay.json" -o "$work/listener" ./cmd/listener) >"$report/positive.log" 2>&1 || { cat "$report/positive.log"; exit 1; }
cd packages/daemon
status=0
env OLD_LISTENER="$work/original" LATE_LISTENER="$work/listener" LATE_LISTENER_DIR="$root/packages/envoy/cmd/listener" GOFLAGS=-p=3 GOMAXPROCS=3 GOMEMLIMIT=4200MiB go test -overlay "$work/overlay.json" -count=1 -timeout=9m -v -run "^(TestFenceFallbackBeforePublish|TestFenceAdmittedBeforeFallback|TestFenceCrashAfterAdmission|TestFenceExpiresAfterAdmission|TestFenceExpiresAfterFallback|TestFenceDoesNotConstrainOldListener)$" ./internal/daemon >"$report/positive.log" 2>&1 || status=1
cat "$report/positive.log"
for check in TestFenceFallbackBeforePublish TestFenceAdmittedBeforeFallback TestFenceCrashAfterAdmission TestFenceExpiresAfterAdmission TestFenceExpiresAfterFallback TestFenceDoesNotConstrainOldListener; do
 grep -q -- "^--- PASS: $check " "$report/positive.log" || status=1
done
if grep -q -- "--- SKIP:" "$report/positive.log"; then status=1; fi
exit "$status"
