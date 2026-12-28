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
ENDLISTENER
cat >"$work/late_daemon_test.go" <<'ENDDAEMON'
package daemon

import (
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

func TestLostWakeAckAcrossRecipientRestart(t *testing.T){lateCommit(t,false,false)}
func TestLostLegacyWakeAckAcrossRecipientRestart(t *testing.T){lateCommit(t,true,false)}
func TestListenerCommitAfterWakeLookup(t *testing.T){lateCommit(t,false,true)}
func lateCommit(t *testing.T,legacy, afterLookup bool){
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
    cmd:=exec.CommandContext(ctx,os.Getenv("LATE_LISTENER"),"-test.count=1","-test.v","-test.run=^TestLateListenerCommit$")
    cmd.Env=append(os.Environ(),"LATE_URL="+proxy)
    cmd.Dir=os.Getenv("LATE_LISTENER_DIR")
    in,err:=cmd.StdinPipe();if err!=nil{t.Fatal(err)}
    out,err:=cmd.StdoutPipe();if err!=nil{t.Fatal(err)};cmd.Stderr=cmd.Stdout
    if err:=cmd.Start();err!=nil{t.Fatal(err)}
    ready:=make(chan struct{});done:=make(chan error,1)
    go func(){scan:=bufio.NewScanner(out);for scan.Scan(){l:=scan.Text();t.Log(l);if l=="late listener ready"{close(ready)}};done<-cmd.Wait();close(done)}()
    defer func(){release();in.Close();cancel();<-done}()
    select{case <-ready:case err:=<-done:t.Fatalf("listener startup: %v",err);case <-ctx.Done():t.Fatal(ctx.Err())}
    r.envoy.storeDirect=func(body pauseDirectSend)error{
        if body.Target!=original || body.Source!="legion-daemon:INFRA" || !body.Live || body.Key=="" {return fmt.Errorf("wrong request: %+v",body)}
        if err:=json.NewEncoder(in).Encode(body);err!=nil{return err}
        select{case <-blocked:return nil;case <-ctx.Done():return ctx.Err();case err:=<-done:return fmt.Errorf("listener exited before barrier: %v",err)}
    }
    r.boot()
    js:=workflowJetStream(t,r.cfg.NatsURLs[0])
    delivered,err:=js.CreateConsumer(ctx,"ENVOY_NOTIFICATIONS",jetstream.ConsumerConfig{FilterSubject:topic,DeliverPolicy:jetstream.DeliverNewPolicy,AckPolicy:jetstream.AckExplicitPolicy});if err!=nil{t.Fatal(err)}
    decision:=&record.AgentMessageDecision{ID:"dispatch:late",Asker:"user:test@example.com",Text:"Apply B.",Ref:"dispatch://INFRA-1/ask/late"}
    message:=record.AgentMessage{Claim:worker.Token,Role:worker.Role,Session:original,Text:"Apply B.",Decision:decision}
    id:=r.enqueue(issue,message)
    select{case <-blocked:case <-ctx.Done():t.Fatal(ctx.Err());case err:=<-done:t.Fatalf("listener did not publish: %v",err)}
    r.eventually("lost response after actual listener admission",func()bool{return r.count(`select count(*) from outbox where id=$1 and attempts>0 and first_publish is not null and not first_publish ? 'notice_recorded'`,id)==1})
    r.d.stop()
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
    observeReceipt:=func(last uint64){
        release()
        item,err:=delivered.Next(jetstream.FetchMaxWait(5*time.Second));if err!=nil{t.Fatal(err)}
        meta,err:=item.Metadata();if err!=nil{t.Fatal(err)}
        var got intake.HandoffEnvelope
        if err:=json.Unmarshal(item.Data(),&got);err!=nil || got.SourceSession!="legion-daemon:INFRA" || got.Topic!=topic || got.DedupeKey!="agent."+original+"."+row.FirstPublish.DedupeKey || got.PayloadSummary!=message.Text || meta.Sequence.Stream<=last {t.Fatalf("wrong late commit: %+v %v",got,err)}
        if err:=item.DoubleAck(ctx);err!=nil{t.Fatal(err)}
        t.Logf("real receipt legacy=%t snapshot=%d stored=%d key=%s",legacy,last,meta.Sequence.Stream,got.DedupeKey)
    }
    var seen bool
    var observed uint64
    wrapped.afterRead=func(last uint64){
        seen=true
        observed=last
        if !afterLookup {observeReceipt(last)}
    }
    first:=box.agentMessage(ctx,row,message)
    if !seen {t.Fatal("no stream snapshot before releasing the publisher")}
    if afterLookup {
        t.Logf("publisher held past lookup: row remaining=%d, decision commits=%d, result=%v",r.count(`select count(*) from outbox where id=$1`,id),r.count(`select count(*) from processed_events where source='agent-decision' and event_id=$1`,decision.ID),first)
        observeReceipt(observed)
    }
    if wrapped.afterRead!=nil{t.Fatalf("no stream observation: %v",first)}
    if err:=<-done;err!=nil{t.Fatalf("listener: %v",err)}
    count:=func()int{return r.count(`select count(*) from processed_events where source='agent-decision' and event_id=$1`,decision.ID)}
    t.Logf("after scan legacy=%t first=%v decision commits=%d",legacy,first,count())
    if first!=nil && count()==0 {
        if err:=box.agentMessage(ctx,row,message);err!=nil{t.Fatal(err)}
    }
    if r.count(`select count(*) from outbox where id=$1`,id)!=0{t.Fatal("receipt left row unfinished")}
    rebindHeldPorts(t,&r.cfg);r.envoy.registered(worker.Token,worker.Session);r.boot();r.controllerUp();r.envoy.registered(r.controller(),r.claim(r.controller()).Session)
    publications:=func()int{n:=0;for _,post:=range r.envoy.publishedTo(r.controller()) {var notice record.Notice;if json.Unmarshal([]byte(post.payload),&notice)==nil && notice.AgentDecision!=nil && notice.AgentDecision.ID==decision.ID && notice.AgentDecision.Session==original {n++}};return n}
    if count()!=0{r.eventually("controller publication after late acceptance",func()bool{return publications()!=0})}
    t.Logf("real listener race legacy=%t commits=%d controller publications=%d sends=%d",legacy,count(),publications(),len(r.envoy.sentDirect()))
    if count()!=0 || publications()!=0 || len(r.envoy.sentDirect())!=1{t.Fatal("late listener commit also relayed the decision")}
}
ENDDAEMON
file=packages/envoy/cmd/listener/role_takeover_copies_test.go
sed 's/url := testnats.URL(t)/url := lateURL(t, testnats.URL)/' "$file" >"$work/copies_test.go"
cat >"$work/overlay.json" <<EOF
{"Replace":{"$root/$file":"$work/copies_test.go","$root/packages/envoy/cmd/listener/late_listener_test.go":"$work/late_listener_test.go","$root/packages/daemon/internal/daemon/late_daemon_test.go":"$work/late_daemon_test.go"}}
EOF
cp "$work/late_daemon_test.go" "$work/late_listener_test.go" "$work/copies_test.go" "$work/overlay.json" "$report/"
(cd packages/envoy && env GOFLAGS=-p=3 GOMAXPROCS=3 GOMEMLIMIT=4200MiB go test -c -overlay "$work/overlay.json" -o "$work/listener" ./cmd/listener) >"$report/positive.log" 2>&1 || { cat "$report/positive.log"; exit 1; }
cd packages/daemon
status=0
env LATE_LISTENER="$work/listener" LATE_LISTENER_DIR="$root/packages/envoy/cmd/listener" GOFLAGS=-p=3 GOMAXPROCS=3 GOMEMLIMIT=4200MiB go test -overlay "$work/overlay.json" -count=1 -timeout=9m -v -run "^(TestLostWakeAckAcrossRecipientRestart|TestLostLegacyWakeAckAcrossRecipientRestart|TestListenerCommitAfterWakeLookup)$" ./internal/daemon >"$report/positive.log" 2>&1 || status=1
cat "$report/positive.log"
for check in TestLostWakeAckAcrossRecipientRestart TestLostLegacyWakeAckAcrossRecipientRestart TestListenerCommitAfterWakeLookup; do
 grep -q -- "^--- PASS: $check " "$report/positive.log" || status=1
done
if grep -q -- "--- SKIP:" "$report/positive.log"; then status=1; fi
exit "$status"
