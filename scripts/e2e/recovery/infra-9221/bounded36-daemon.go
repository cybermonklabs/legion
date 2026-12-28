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
