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
cat >"$report/held.patch" <<'ENDHELD'
diff --git a/packages/daemon/internal/answerloop/registered_architect_live_test.go b/packages/daemon/internal/answerloop/registered_architect_live_test.go
--- a/packages/daemon/internal/answerloop/registered_architect_live_test.go
+++ b/packages/daemon/internal/answerloop/registered_architect_live_test.go
@@ -3,7 +3,9 @@
 package answerloop
 
 import (
+	"context"
 	"encoding/json"
+	"errors"
 	"os"
 	"os/exec"
 	"strconv"
@@ -14,13 +16,14 @@
 	"github.com/sjawhar/legion/daemon/internal/dispatch"
 	"github.com/sjawhar/legion/daemon/internal/dispatch/dispatchtest"
 	"github.com/sjawhar/legion/daemon/internal/ghrepo"
+	"github.com/sjawhar/legion/daemon/internal/store"
 	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
 )
 
 // TestRegisteredArchitectProcess runs as the child of TestStoppedArchitectAtTheBroker.
 // Only the parent has the fixture's signing keys. The pipe supplies its loopback proxy
 // and the identifiers from the actual Dispatch thread after the native process exits.
-func TestRegisteredArchitectProcess(t *testing.T) {
+func TestRegisteredPausedArchitectProcess(t *testing.T) {
 	if os.Getenv("LEGION_E2E_ANSWER_PROOF_CHILD") != "1" {
 		t.Skip("run with TestStoppedArchitectAtTheBroker")
 	}
@@ -42,7 +45,54 @@
 	if err != nil {
 		t.Fatal(err)
 	}
-	session, _ := e.agentSessionFor("architect", e.cfg.Project, seed.Issue, claim.RoleArchitect, token)
+	session, file := e.agentSessionFor("architect", e.cfg.Project, seed.Issue, claim.RoleArchitect, token)
+	// Have the pre-witness supervisor end this exact native session with a
+	// pause already pending. Only this test's scratch database crosses over.
+	writer := exec.CommandContext(t.Context(), os.Getenv("LEGION_TEST_PREVIOUS_SUPERVISOR"), "-test.v", "-test.run=^TestPauseAcrossSupervisorUpgrade$")
+	writer.Dir = "../daemon"
+	writer.Env = append(os.Environ(), "LEGION_TEST_PAUSE_WRITER=1")
+	seedData, err := json.Marshal(map[string]string{"Project": seed.Project, "Database": e.st.Pool().Config().ConnString(), "Issue": seed.Issue, "Session": session, "SessionFile": file})
+	if err != nil { t.Fatal(err) }
+	writer.Stdin = strings.NewReader(string(seedData))
+	writer.Stdout, writer.Stderr = os.Stdout, os.Stderr
+	if err := writer.Run(); err != nil { t.Fatal(err) }
+	if on, err := e.st.PauseStoppedSession(t.Context(), token, session+"-other"); on || err != nil {
+		t.Fatalf("unselected session marked paused: %v %v", on, err)
+	}
+	pauseState := func(ctx context.Context, who claim.Token, id string) (bool,error) {
+		on, err := e.st.PauseStoppedSession(ctx, who, id)
+		if id != session || who != token || on || !errors.Is(err,store.ErrPauseCauseUnknown) {
+			t.Fatalf("expected unresolved legacy cause for %s session %s: %v %v", who, id, on, err)
+		}
+		return on, err
+	}
+	pauseState(t.Context(), token, session)
+	reads := 0
+	e.cfg.Paused = func() bool { return true }
+	e.cfg.PauseStopped = func(ctx context.Context, who claim.Token, id string) (bool,error) {
+		reads++
+		return pauseState(ctx, who, id)
+	}
+	t.Logf("verified unselected control and ambiguous legacy SQL row before submission: %s %s", seed.Issue,session)
+	// Start the production outbox under the new daemon before submission.
+	bridge := exec.CommandContext(t.Context(),os.Getenv("LEGION_TEST_CURRENT_PAUSE"),"-test.v","-test.run=^TestRegisteredPauseBridge$")
+	bridge.Env=append(os.Environ(),"LEGION_TEST_PAUSE_BRIDGE=1")
+	bridge.Dir="../daemon"
+	bridge.Stdout,bridge.Stderr=os.Stdout,os.Stderr
+	replies,sendReplies,err:=os.Pipe()
+	if err!=nil {t.Fatal(err)}
+	defer replies.Close()
+	defer sendReplies.Close()
+	bridge.ExtraFiles=[]*os.File{sendReplies}
+	requestPipe,err:=bridge.StdinPipe()
+	if err!=nil {t.Fatal(err)}
+	if err:=bridge.Start();err!=nil{t.Fatal(err)}
+	sendReplies.Close()
+	defer func(){requestPipe.Close();if bridge.ProcessState==nil{_ = bridge.Wait()}}()
+	requests,responses:=json.NewEncoder(requestPipe),json.NewDecoder(replies)
+	if err:=requests.Encode(json.RawMessage(seedData));err!=nil{t.Fatal(err)}
+	var response string
+	if err:=responses.Decode(&response);err!=nil||response!="paused"{t.Fatalf("no paused daemon: %v",err)}
 	// The observer must see this boundary before the parent can submit the
 	// question. Native setup above launches its own RPC processes.
 	if err := exec.CommandContext(t.Context(), "/bin/true", "begin-architect-delivery", seed.Issue).Run(); err != nil {
@@ -62,6 +112,8 @@
 	e.cfg.ReplyDispatch = func(id string) Dispatch {
 		return dispatch.New(turn.Address, dispatchtest.Contract, dispatch.BearerTransport("fixture-write-"+id, nil))
 	}
+	forward:=&bridgeWakes{requests:requests,responses:responses,comment:turn.Comment,body:turn.Body,person:turn.Person}
+	e.cfg.Wakes=forward
 	e.restart()
 	caller := person
 	caller.ID = turn.Person
@@ -74,6 +126,110 @@
 	e.beforeStart = func(cmd *exec.Cmd) { child = cmd }
 	before := len(e.endpoint.requestBodies())
 	e.receive(h)
+	beforeRestart := e.only()
+	if beforeRestart.State != store.QuestionReceived || !beforeRestart.Wake || beforeRestart.Session != session || e.starts.Load() != 0 {
+		t.Fatal("the legacy question did not persist before the worker ran")
+	}
+	if !beforeRestart.HoldsDecision {t.Fatal("the person's reply was not held")}
+	forward.question=beforeRestart.ID
+	e.restart()
+	e.drain()
+	e.restart()
+	e.receive(h)
+	e.drain()
+	if child == nil || child.ProcessState == nil {
+		t.Fatal("the answer did not leave child exit evidence")
+	}
+	t.Logf("A04 %s answer child pid=%d exit=%s", seed.Issue, child.ProcessState.Pid(), child.ProcessState.String())
+	if err := exec.CommandContext(t.Context(), "/bin/true", "completed-architect-answer", strconv.Itoa(child.ProcessState.Pid())).Run(); err != nil {
+		t.Fatal(err)
+	}
+	calls, q := e.endpoint.requestBodies()[before:], e.only()
+	pauseState(t.Context(), token, session)
+	if reads != 2 || beforeRestart.ID != q.ID { t.Fatalf("legacy replay mismatch reads=%d", reads) }
+	t.Logf("legacy completion store=%s issue=%s session=%s question=%s state=%s pause reads=%d answer starts=%d held requests=%d", seed.Store, seed.Issue, session, q.ID, q.State, reads, e.starts.Load(),forward.calls)
+	if forward.calls!=1 || !q.HoldsDecision || len(e.rec.passed)!=0 || len(e.rec.decisions)!=0 {t.Fatalf("wrong held decision count=%d, passes=%d decisions=%d",forward.calls,len(e.rec.passed),len(e.rec.decisions))}
+	if q.State != "posted" || q.Session != session || e.starts.Load() != 1 || len(e.rec.wakes) != 0 || len(calls) != 1 ||
+		!strings.Contains(calls[0], "The release answer belongs only to this architect: FACT-architect.") || !strings.Contains(calls[0], turn.Body) {
+		t.Fatalf("registered architect: state=%s, reason=%s, actor=%s, starts=%d, wakes=%d, calls=%d", q.State, q.PassReason, q.Session, e.starts.Load(), len(e.rec.wakes), len(calls))
+	}
+	if err:=requests.Encode("posted");err!=nil{t.Fatal(err)}
+	if err:=responses.Decode(&response);err!=nil||response!="delivered"{t.Fatalf("no delivery proof: %v",err)}
+	if err:=bridge.Wait();err!=nil{t.Fatal(err)}
+	t.Logf("A25 %s completion ask=%s person-comment=%s session=%s bridge requests=%d",seed.Issue,turn.Ask,turn.Comment,session,forward.calls)
+}
+
+type bridgeWakes struct {
+	requests *json.Encoder
+	responses *json.Decoder
+	comment,body,person,question string
+	calls int
+}
+
+func (b *bridgeWakes) Wake(_ context.Context, w Wake) error {
+	b.calls++
+	if b.calls!=1 { return errors.New("duplicate native wake") }
+	if err:=b.requests.Encode(struct{Question,Comment,Body,Person string;Wake Wake}{b.question,b.comment,b.body,b.person,w});err!=nil{return err}
+	var got string
+	if err:=b.responses.Decode(&got);err!=nil{return err}
+	if got!="recorded" {return errors.New("wake was not durably held")}
+	return nil
+}
+
+func TestRegisteredArchitectProcess(t *testing.T) {
+	if os.Getenv("LEGION_E2E_ANSWER_PROOF_CHILD") != "1" {
+		t.Skip("run with TestStoppedArchitectAtTheBroker")
+	}
+	parent := os.NewFile(3, "native-session")
+	defer parent.Close()
+	input := json.NewDecoder(os.Stdin)
+	var seed struct{ Project, Issue, Store string }
+	if err := input.Decode(&seed); err != nil {
+		t.Fatal(err)
+	}
+	const text = "It was FACT-architect."
+	noted := anthropicEvents("end_turn", 10, 5, map[string]any{"type": "text", "text": "Noted."})
+	e := newEngineRig(t, noted, replyCall("toolu_answer", "answered", text))
+	e.cfg.Project = strings.ToLower(seed.Project)
+	if seed.Store == "postgres" {
+		_, e.cfg.Answers.ConversationStore.DSNFile = testdb.DSNFile(t, "legion_registered_architect")
+	}
+	token, err := claim.NewToken(e.cfg.Project, seed.Issue, claim.RoleArchitect)
+	if err != nil {
+		t.Fatal(err)
+	}
+	session, _ := e.agentSessionFor("architect", e.cfg.Project, seed.Issue, claim.RoleArchitect, token)
+	// The observer must see this boundary before the parent can submit the
+	// question. Native setup above launches its own RPC processes.
+	if err := exec.CommandContext(t.Context(), "/bin/true", "begin-architect-delivery", seed.Issue).Run(); err != nil {
+		t.Fatal(err)
+	}
+	if err := json.NewEncoder(parent).Encode(session); err != nil {
+		t.Fatal(err)
+	}
+	var turn struct{ Address, Ask, Comment, Person, Body string }
+	if err := input.Decode(&turn); err != nil || !strings.HasPrefix(turn.Address, "http://127.0.0.1:") {
+		t.Fatalf("expected the local fixture's address: %v", err)
+	}
+	e.cfg.Issues = issuesFunc(func(string) IssueFacts {
+		return IssueFacts{Recorded: true, DispatchStatus: "done", Phase: "done", Repository: ghrepo.MustParse("acme/widgets")}
+	})
+	e.cfg.Dispatch = dispatch.New(turn.Address, dispatchtest.Contract, dispatch.BearerTransport("fixture-reads", nil))
+	e.cfg.ReplyDispatch = func(id string) Dispatch {
+		return dispatch.New(turn.Address, dispatchtest.Contract, dispatch.BearerTransport("fixture-write-"+id, nil))
+	}
+	e.restart()
+	caller := person
+	caller.ID = turn.Person
+	h := dispatchHandoff(session, bare("comment.created", caller, &seed.Issue,
+		map[string]any{"id": turn.Comment, "issue_key": seed.Issue, "body": turn.Body, "ask_id": turn.Ask}))
+	h.RoleToken, h.Project = string(token), e.cfg.Project
+	h.Envelope.Payload = strings.Replace(h.Envelope.Payload, `"project":"LEGION"`, `"project":"`+seed.Project+`"`, 1)
+	h.Envelope.EventID, h.Envelope.DedupeKey = turn.Comment, turn.Comment
+	var child *exec.Cmd
+	e.beforeStart = func(cmd *exec.Cmd) { child = cmd }
+	before := len(e.endpoint.requestBodies())
+	e.receive(h)
 	e.drain()
 	e.restart()
 	e.receive(h)
diff --git a/packages/daemon/internal/daemon/pause_held_role_message_test.go b/packages/daemon/internal/daemon/pause_held_role_message_test.go
--- a/packages/daemon/internal/daemon/pause_held_role_message_test.go
+++ b/packages/daemon/internal/daemon/pause_held_role_message_test.go
@@ -769,7 +769,7 @@
 // TestPauseAcrossSupervisorUpgrade runs the writer in a separate binary
 // with the previous supervisor. Only the test's own database crosses over.
 func TestPauseAcrossSupervisorUpgrade(t *testing.T) {
-	type fixture struct{ Project, Database string }
+	type fixture struct{ Project, Database, Issue, Session, SessionFile string }
 	if os.Getenv("LEGION_TEST_PAUSE_WRITER") == "1" {
 		var f fixture
 		if err := json.NewDecoder(os.Stdin).Decode(&f); err != nil || f.Database == "" || f.Project == "" {
@@ -777,7 +777,16 @@
 		}
 		r := pauseRigOn(t, nil, f.Project, f.Database)
 		issue := r.issue(1)
+		if f.Issue != "" {
+			issue = f.Issue
+		}
 		working := r.running(issue, claim.RoleArchitect, supervise.StateWorking)
+		if f.Issue != "" {
+			if f.Session == "" || f.SessionFile == "" {
+				t.Fatal("missing registered native fixture")
+			}
+			working.Session, working.SessionFile = f.Session, f.SessionFile
+		}
 		idle := r.running(issue, claim.RoleImplementer, supervise.StateIdle)
 		queued := r.stopped(issue, claim.RoleTester)
 		r.seed(r.root(issue, phase.Implementing), working, idle, queued)
@@ -807,7 +816,7 @@
 	// Allocate the scratch database now and acquire NATS only after the old
 	// binary exits and releases its lease.
 	pool := isolatedOutboxPool(t)
-	f := fixture{"T" + randomSuffix(t)[:9], pool.Config().ConnString()}
+	f := fixture{Project: "T" + randomSuffix(t)[:9], Database: pool.Config().ConnString()}
 	cmd := exec.CommandContext(t.Context(), writer, "-test.v", "-test.run=^TestPauseAcrossSupervisorUpgrade$")
 	cmd.Env = append(os.Environ(), "LEGION_TEST_PAUSE_WRITER=1")
 	input, err := json.Marshal(f)
@@ -1391,3 +1400,122 @@
 		t.Fatal("the row was deleted without its owed worker notice")
 	}
 }
+
+
+// This test runs as the daemon half of a registered pause delivery. Its only
+// input is the private pipe from the answer process using the same scratch DB.
+func TestRegisteredPauseBridge(t *testing.T) {
+    if os.Getenv("LEGION_TEST_PAUSE_BRIDGE") != "1" { t.Skip("requires the native answer child") }
+    reply := os.NewFile(3, "bridge-response")
+    defer reply.Close()
+    out := json.NewEncoder(reply)
+    input := json.NewDecoder(os.Stdin)
+    var seed struct{ Project, Database, Issue, Session, SessionFile string }
+    if err := input.Decode(&seed); err != nil || seed.Session == "" || seed.Database == "" { t.Fatal("missing private fixture") }
+    issue := seed.Issue
+    r := pauseRigOn(t,nil,seed.Project,seed.Database)
+    r.board.show(issue,"in_progress")
+    r.rt.holdPod(issue)
+    roles := []claim.Role{claim.RoleArchitect,claim.RoleImplementer,claim.RoleTester}
+    for _,role := range roles { writePrompt(t,r.cfg,r.token(issue,role)) }
+    worker := r.token(issue,claim.RoleArchitect)
+    trace := r.traced()
+    r.boot()
+    if r.state().Paused==nil || r.claim(worker).Session!=seed.Session { t.Fatal("missing legacy pause") }
+    if err:=out.Encode("paused");err!=nil {t.Fatal(err)}
+    var msg struct { Question, Comment, Body, Person string; Wake answerloop.Wake }
+    if err:=input.Decode(&msg);err!=nil{t.Fatal(err)}
+    w:=msg.Wake
+    ref:="dispatch://"+issue+"/comment/"+msg.Comment
+    id:="dispatch:"+msg.Comment
+    if msg.Comment=="" || msg.Body=="" || msg.Person=="" || msg.Question=="" || w.Key!=msg.Question || w.Token!=worker || w.Session!=seed.Session || w.Role!=claim.RoleArchitect || w.Issue!=issue { t.Fatal("the registered question targeted another conversation") }
+    // Use the daemon's real outbox twice. A repeated wake at this boundary
+    // must not give the runtime a second decision after restart.
+    box:=&outbox{pool:r.pool,records:r.records,project:r.project,dispatchProject:r.cfg.Project}
+    dispatchWake:=releasedWakes{outbox:box,now:r.dueNow,log:quietLogger()}
+    for range 2 {if err:=dispatchWake.Wake(r.ctx,w);err!=nil{t.Fatal(err)}}
+    r.awaitLanePass(trace,issue,record.OutboxKindAgentMessage)
+    const rows=`select count(*) from outbox where issue=$1 and kind='agent_message'`
+    get:=func()(record.AgentMessage,string){
+        var raw string
+        var row int64
+        var created time.Time
+        if r.count(rows,issue)!=1 { t.Fatal("one durable decision was required") }
+        if err:=r.pool.QueryRow(r.ctx,`select id,created_at,payload::text from outbox where issue=$1 and kind='agent_message'`,issue).Scan(&row,&created,&raw);err!=nil{t.Fatal(err)}
+        var m record.AgentMessage
+        if err:=json.Unmarshal([]byte(raw),&m);err!=nil{t.Fatal(err)}
+        return m,record.OutboxPublishKey(row,created)
+    }
+    held,key:=get()
+    verifyRow:=func(m record.AgentMessage)string{
+        if m.Claim!=worker || m.Role!=claim.RoleArchitect || m.Session!=seed.Session {return "wrong claim or session"}
+        d:=m.Decision
+        if d==nil || d.ID!=id || d.Ref!=ref || d.AskIssue!=issue || d.Asker!="user:"+msg.Person || d.Relayed {return "wrong decision"}
+        if strings.Contains(m.Text,msg.Body)||strings.Contains(d.Text,msg.Body){return "question replay"}
+        if !strings.Contains(m.Text,ref)||!strings.Contains(d.Text,ref)||!strings.Contains(m.Text,d.Text){return "missing decision reference"}
+        return ""
+    }
+    reject:=func(want,got string){t.Helper();if got!=want {t.Fatalf("control %q got %q",want,got)};t.Logf("A25 %s rejected %s",issue,want)}
+    if held.Decision==nil {t.Fatal("missing durable decision")}
+    changed:=held;changed.Session="replacement";reject("wrong claim or session",verifyRow(changed))
+    changed=held;copyDecision:=*held.Decision;copyDecision.ID="another";changed.Decision=&copyDecision;reject("wrong decision",verifyRow(changed))
+    changed=held;changed.Text+=msg.Body;reject("question replay",verifyRow(changed))
+    if why:=verifyRow(held);why!=""{t.Fatalf("durable row: %s %+v %+v",why,held,held.Decision)}
+    relays:=func()int{
+        n:=r.count(`select count(*) from processed_events where source='agent-decision' and event_id=$1`,id)
+        for _,token:=range []claim.Token{worker,r.controller()} {
+            for _,post:=range r.envoy.publishedTo(token){
+                if post.key==key||strings.Contains(post.payload,msg.Comment)||strings.Contains(post.message,msg.Comment)||strings.Contains(post.message,msg.Body){n++}
+            }
+        }
+        return n
+    }
+    noEarly:=func(launches []waveLaunch,sent []pauseDirectSend,forwarded int)string{
+        for _,run:=range launches {if run.claim!=r.controller(){return "early worker"}}
+        if len(sent)!=0{return "early delivery"}
+        if forwarded!=0{return "early relay"}
+        return ""
+    }
+    reject("early worker",noEarly([]waveLaunch{{claim:worker}},nil,0))
+    reject("early delivery",noEarly(nil,[]pauseDirectSend{{Target:seed.Session}},0))
+    reject("early relay",noEarly(nil,nil,1))
+    checkHeld:=func(when string){
+        if r.state().Paused==nil{t.Fatal("lost pause")}
+        m,actual:=get()
+        if actual!=key||verifyRow(m)!=""||m.Text!=held.Text||*m.Decision!=*held.Decision {t.Fatal("changed held decision")}
+        if why:=noEarly(r.rt.launches(),r.envoy.sentDirect(),relays());why!=""{t.Fatal(why)}
+        t.Logf("A25 %s %s claim=%s session=%s question=%s decision=%s ref=%s key=%s durable=1 tree starts=0 direct=0 relays=0",issue,when,worker,seed.Session,w.Key,id,ref,key)
+    }
+    checkHeld("before-restart")
+    if err:=out.Encode("recorded");err!=nil {t.Fatal(err)}
+    var done string
+    if err:=input.Decode(&done);err!=nil||done!="posted"{t.Fatalf("no posted reply: %v",err)}
+    q,ok,err:=r.st.Question(r.ctx,w.Key)
+    if err!=nil||!ok||q.State!=store.QuestionPosted||!q.HoldsDecision||q.Session!=seed.Session||q.Token!=worker{t.Fatalf("question did not post before resume: %s %v",q.State,err)}
+    r.restart()
+    checkHeld("after-restart")
+    r.resumeProject()
+    r.awaitLaunch(worker,1)
+    r.ready(worker)
+    if r.claim(worker).Session!=seed.Session {t.Fatal("resume replaced native session")}
+    r.envoy.registered(worker,seed.Session)
+    r.makeDue(record.OutboxKindAgentMessage,issue)
+    r.eventually("original decision completed after resume",func()bool{return r.count(rows,issue)==0})
+    r.settled(worker)
+    sent:=r.envoy.sentDirect()
+    checkSent:=func(items []pauseDirectSend)string{
+        if len(items)!=1{return "delivery count"}
+        got:=items[0]
+        if got.Target!=seed.Session||got.Source!="legion-daemon:"+seed.Project||got.Key!=key||!got.Live||got.Handoff==nil||*got.Handoff{return "wrong recipient"}
+        if strings.Contains(got.Text,msg.Body){return "repeated answerable question"}
+        if got.Text!=held.Text||!strings.Contains(got.Text,ref){return "lost decision"}
+        return ""
+    }
+    if len(sent)!=1{t.Fatalf("expected one direct send, got %d",len(sent))}
+    reject("delivery count",checkSent(append(slices.Clone(sent),sent[0])))
+    other:=slices.Clone(sent);other[0].Target="replacement";reject("wrong recipient",checkSent(other))
+    repeated:=slices.Clone(sent);repeated[0].Text+=msg.Body;reject("repeated answerable question",checkSent(repeated))
+    if why:=checkSent(sent);why!=""||relays()!=0||len(r.rt.launchesOf(worker))!=1 {t.Fatalf("resume check %q: %+v",why,sent)}
+    t.Logf("A25 %s resumed session=%s decision=%s ref=%s key=%s direct=1 relays=0 architect launches=1 repeated question=0",issue,sent[0].Target,id,ref,sent[0].Key)
+    if err:=out.Encode("delivered");err!=nil{t.Fatal(err)}
+}
diff --git a/packages/daemon/internal/daemon/dispatch_broker_live_test.go b/packages/daemon/internal/daemon/dispatch_broker_live_test.go
--- a/packages/daemon/internal/daemon/dispatch_broker_live_test.go
+++ b/packages/daemon/internal/daemon/dispatch_broker_live_test.go
@@ -2577,7 +2577,7 @@
 			if err != nil {
 				t.Fatal(err)
 			}
-			cmd := exec.CommandContext(ctx, "python3", observer, issue, bin, "-test.v", "-test.run=^TestRegisteredArchitectProcess$")
+			cmd := exec.CommandContext(ctx, "python3", observer, issue, bin, "-test.v", "-test.run=^TestRegisteredPausedArchitectProcess$")
 			cmd.Dir = "../answerloop"
 			cmd.Env = append(os.Environ(), "LEGION_E2E_ANSWER_PROOF_CHILD=1")
 			cmd.ExtraFiles = []*os.File{writer}
ENDHELD
printf '%s  %s\n' 2e02a7f0889c4344428aa51353022f839b3b1865db8804545fd6b3bd731b2bcc "$report/held.patch" | sha256sum --check
git apply "$report/held.patch"
printf '%s  %s\n' bb6241291629c55c4752e8e4a15f91728b4c084a3f21c0a02aaf992af9e166b7 packages/daemon/internal/answerloop/registered_architect_live_test.go 991a2330000dfccd2c6b31e103b91c46cb4d47f9d9e2b2d9ef9ad36b93c0eb99 packages/daemon/internal/daemon/pause_held_role_message_test.go 7d298b870c6c65cb92a16c12d0d1c2de2c4f6b49d54e041a65e820e38b73a4c4 packages/daemon/internal/daemon/dispatch_broker_live_test.go | sha256sum --check
python3 - <<'PYDIAGNOSTIC'
from pathlib import Path


def replace_once(text, old, new):
    if text.count(old) != 1:
        raise SystemExit(f"diagnostic anchor must occur once: {old!r}")
    return text.replace(old, new, 1)


child = Path("packages/daemon/internal/answerloop/registered_architect_live_test.go")
child_text = replace_once(
    child.read_text(),
    '"-test.v","-test.run=^TestRegisteredPauseBridge$"',
    '"-test.v","-test.run=^TestRegisteredPauseBridge$","-test.timeout=80s"',
)
child.write_text(child_text)

bridge = Path("packages/daemon/internal/daemon/pause_held_role_message_test.go")
text = bridge.read_text()
start = text.index('    checkHeld("after-restart")\n') + len('    checkHeld("after-restart")\n')
end = text.index('    sent:=r.envoy.sentDirect()\n', start)
original = text[start:end]
steps = {
    "    r.resumeProject()": ("resume API", '    resumed := r.resumeProject()\n    t.Logf("A25 trace %s resume response=%+v", issue, resumed)'),
    "    r.awaitLaunch(worker,1)": ("await architect launch", '    implementer := r.token(issue, claim.RoleImplementer)\n    r.awaitLaunch(implementer, 1)\n    r.ready(implementer)\n    t.Logf("A25 trace %s phase owner registered before architect wait", issue)\n    r.awaitLaunch(worker,1)'),
    "    r.ready(worker)": ("mark architect ready", "    r.ready(worker)"),
    '    if r.claim(worker).Session!=seed.Session {t.Fatal("resume replaced native session")}': ("read resumed session", '    if r.claim(worker).Session!=seed.Session {t.Fatal("resume replaced native session")}'),
    "    r.envoy.registered(worker,seed.Session)": ("register original recipient", "    r.envoy.registered(worker,seed.Session)"),
    "    r.makeDue(record.OutboxKindAgentMessage,issue)": ("make held row due", "    r.makeDue(record.OutboxKindAgentMessage,issue)"),
    '    r.eventually("original decision completed after resume",func()bool{return r.count(rows,issue)==0})': ("await held row removal", '    r.eventually("original decision completed after resume",func()bool{return r.count(rows,issue)==0})'),
    "    r.settled(worker)": ("await supervisor settlement", "    r.settled(worker)"),
}
if original.splitlines() != list(steps):
    raise SystemExit("the original post-restart calls changed")
lines = []
for old, (stage, call) in steps.items():
    lines.extend([
        f'    t.Logf("A25 trace %s begin {stage}", issue)',
        call,
        f'    t.Logf("A25 trace %s end {stage}", issue)',
    ])
    if old == "    r.resumeProject()":
        lines.append('    t.Logf("A25 trace %s before launch phase=%s state=%s architect launches=%d implementer launches=%d architect starts=%v implementer starts=%v", issue, r.recordOf(issue).Phase, r.claim(worker).State, len(r.rt.launchesOf(worker)), len(r.rt.launchesOf(r.token(issue,claim.RoleImplementer))), r.startRows(issue,claim.RoleArchitect), r.startRows(issue,claim.RoleImplementer))')
    if old == "    r.makeDue(record.OutboxKindAgentMessage,issue)":
        lines.append('    t.Logf("A25 trace %s outbox rows=%d lane attempts=%+v", issue, r.count(rows,issue), trace.passes(record.LaneKey{Issue:issue,Lane:record.LaneOf(record.OutboxKindAgentMessage)}))')
repaired = text[:start] + '\n'.join(lines) + '\n' + text[end:]
restart = '    r.restart()\n    checkHeld("after-restart")'
new_restart = '    podClock := newWaveClock()\n    r.o.podStartClock = podClock\n' + restart
wait_edge = '    r.ready(implementer)\n    t.Logf("A25 trace %s phase owner registered before architect wait", issue)'
settle_edge = """    beforeRegister := r.mark()
    r.ready(implementer)
    t.Logf("A25 trace %s phase owner registered before architect wait", issue)
    const podLoadEnd = "supervise: a role's session load in its issue pod ended"
    if len(r.rt.launchesOf(worker)) != 0 || len(r.linesAfter(beforeRegister, podLoadEnd)) != 0 {
        t.Fatal("pod start advanced before the phase owner's settlement timer")
    }
    if !podClock.fireNext() {
        t.Fatal("the phase owner's registration did not arm a pod settlement timer")
    }
    ended := r.linesAfter(beforeRegister, podLoadEnd)
    if len(ended) != 1 || ended[0]["claim"] != string(implementer) || ended[0]["pod"] != issue ||
        ended[0]["generation"] != float64(r.claim(implementer).Generation) || ended[0]["endedBy"] != "registration" {
        t.Fatalf("phase owner's load did not settle after registration: %+v", ended)
    }
    t.Logf("A25 trace %s phase owner pod load ended by registration", issue)"""
for before, after in ((restart, new_restart), (wait_edge, settle_edge)):
    if repaired.count(before) != 1:
        raise SystemExit("phase-owner repair anchor changed")
    repaired = repaired.replace(before, after, 1)
gate_wait = """    const architectGateWait = "supervise: the launch waits for its issue pod's start while another role of the pod starts or loads its session"
    r.eventually("the original architect is parked at its pod start gate", func() bool {
        for _, wake := range r.state().WakesWaiting {
            if wake.Claim == worker {
                r.clock.advanceTo(wake.DueAt)
            }
        }
        if len(r.rt.launchesOf(worker)) != 0 {
            t.Fatal("the architect started while the phase owner's settlement was held")
        }
        return slices.ContainsFunc(r.linesAfter(beforeResume, architectGateWait), func(line map[string]any) bool {
            return line["claim"] == string(worker) && line["pod"] == issue && line["generation"] == float64(architectGeneration)
        })
    })
    t.Logf("A25 trace %s architect generation %d waiting before pod clock advance", issue, architectGeneration)
"""
start_witness = """    const architectPodStart = "supervise: started a role's process in its issue pod"
    r.eventually("the architect started after its phase owner's registered load ended", func() bool {
        return slices.ContainsFunc(r.linesAfter(beforeRegister, architectPodStart), func(line map[string]any) bool {
            return line["claim"] == string(worker) && line["pod"] == issue && line["generation"] == float64(architectGeneration) &&
                line["waitedFor"] == string(implementer) && line["waitEndedBy"] == "load end"
        })
    })
    t.Logf("A25 trace %s architect pod start followed phase owner load end", issue)"""
for anchor, replacement in (
    ('    resumed := r.resumeProject()', '    beforeResume := r.mark()\n    architectGeneration := r.claim(worker).Generation + 1\n    resumed := r.resumeProject()'),
    ('    if len(r.rt.launchesOf(worker)) != 0 || len(r.linesAfter(beforeRegister, podLoadEnd)) != 0 {', gate_wait + '    if len(r.rt.launchesOf(worker)) != 0 || len(r.linesAfter(beforeRegister, podLoadEnd)) != 0 {'),
    ('    r.awaitLaunch(worker,1)', '    r.awaitLaunch(worker,1)\n' + start_witness),
):
    if repaired.count(anchor) != 1:
        raise SystemExit("gate observation anchor changed")
    repaired = repaired.replace(anchor, replacement, 1)
bridge.write_text(repaired)
PYDIAGNOSTIC
cp packages/daemon/internal/answerloop/registered_architect_live_test.go packages/daemon/internal/daemon/pause_held_role_message_test.go packages/daemon/internal/daemon/dispatch_broker_live_test.go "$report/"
/work/bin/rt-npm-cache bun install --frozen-lockfile --ignore-scripts
old="$TMPDIR/pre-witness"
mkdir -p "$old"
git show HEAD:packages/daemon/internal/supervise/end.go >"$old/end.go"
printf '%s  %s\n' 7a53ae0c3f753b1ea060033f9c56a92e4198f0e525a62092813c1c4cce3090bc "$old/end.go" | sha256sum --check
git show HEAD:packages/daemon/internal/supervise/pause.go >"$old/pause.go"
printf '%s  %s\n' 7a77c49fbf12a89916d1abbaae1a79ccb793f039f08ca42ce5618bbaf69397a7 "$old/pause.go" | sha256sum --check
git show HEAD:packages/daemon/internal/supervise/sessionrun.go >"$old/sessionrun.go"
printf '%s  %s\n' 336729f22a8a86e00441d1f1b9fdc72982cc083da8c810c3ce38c3eb8c871b39 "$old/sessionrun.go" | sha256sum --check
cat >"$old/overlay.json" <<EOF
{"Replace":{"$PWD/packages/daemon/internal/supervise/end.go":"$old/end.go","$PWD/packages/daemon/internal/supervise/pause.go":"$old/pause.go","$PWD/packages/daemon/internal/supervise/sessionrun.go":"$old/sessionrun.go"}}
EOF
cd packages/daemon
env GOFLAGS=-p=3 GOMAXPROCS=3 GOMEMLIMIT=4200MiB go test -c -overlay "$old/overlay.json" -o "$old/previous" ./internal/daemon
env GOFLAGS=-p=3 GOMAXPROCS=3 GOMEMLIMIT=4200MiB go test -c -o "$old/current" ./internal/daemon
build="$TMPDIR/registered-architect"
env GOFLAGS=-p=3 GOMAXPROCS=3 GOMEMLIMIT=3600MiB go test -c -tags=e2e -o "$build" ./internal/answerloop
status=0
env LEGION_TEST_CURRENT_PAUSE="$old/current" LEGION_TEST_PREVIOUS_SUPERVISOR="$old/previous" BROKER_TEST_DATABASE_URL="$LEGION_TEST_PG_DSN" LEGION_E2E_ANSWER_PROOF_BINARY="$build" GOFLAGS=-p=3 GOMAXPROCS=3 GOMEMLIMIT=3600MiB go test -tags=e2e -timeout 15m -count=1 -v -run '^TestStoppedArchitectAtTheBroker$' ./internal/daemon >"$report/positive.log" 2>&1 || status=1
cat "$report/positive.log"
for backend in files postgres; do
  grep -Fq -- "PASS: TestStoppedArchitectAtTheBroker/$backend" "$report/positive.log" || status=1
  grep -Fq -- "$backend: foreign registrar refused, native session" "$report/positive.log" || status=1
done
if [[ $(grep -c 'foreign registrar denied twice; neither delivery acknowledged' "$report/positive.log") != 2 ]]; then echo 'missing unchanged-registrar controls'; status=1; fi
if grep -q -- '--- SKIP:' "$report/positive.log"; then status=1; fi
for check in 'legacy completion store=files' 'legacy completion store=postgres'; do
 grep -Fq -- "$check" "$report/positive.log" || status=1
done
for check in '--- PASS: TestRegisteredPauseBridge (' '--- PASS: TestRegisteredPausedArchitectProcess (' 'A03 valid 241-second stored control rejected by timestamp' 'phase owner pod load ended by registration' 'direct=1 relays=0 architect launches=1 repeated question=0' 'worker starts=0 all descendants exited'; do
 test "$(grep -Fc -- "$check" "$report/positive.log")" -eq 2 || status=1
done
python3 - "$report/positive.log" <<'PYSTORE'
from pathlib import Path
import re
import sys

log = Path(sys.argv[1]).read_text()
summary = re.split(r"^--- PASS: TestStoppedArchitectAtTheBroker \([0-9.]+s\)$", log, flags=re.M)
if len(summary) != 2:
    raise SystemExit("expected one terminal TestStoppedArchitectAtTheBroker summary")
trace, terminal = summary
parts = re.split(r"^=== RUN   TestStoppedArchitectAtTheBroker/(files|postgres)[ \t]*$", trace, flags=re.M)
if len(parts) != 5 or parts[1::2] != ["files", "postgres"]:
    raise SystemExit("missing or duplicated Files or PostgreSQL subtest")
checks = (
    "waiting before pod clock advance",
    "phase owner pod load ended by registration",
    "architect pod start followed phase owner load end",
    "--- PASS: TestRegisteredPauseBridge (",
    "--- PASS: TestRegisteredPausedArchitectProcess (",
    "A03 valid 241-second stored control rejected by timestamp",
    "direct=1 relays=0 architect launches=1 repeated question=0",
    "worker starts=0 all descendants exited",
)
for backend, case in zip(parts[1::2], parts[2::2]):
    verdict = rf"^    --- PASS: TestStoppedArchitectAtTheBroker/{backend} \([0-9.]+s\)$"
    if len(re.findall(verdict, terminal, flags=re.M)) != 1:
        raise SystemExit(f"{backend}: expected one PASS in the terminal summary")
    for check in (*checks, f"{backend}: foreign registrar refused, native session"):
        count = case.count(check)
        if count != 1:
            raise SystemExit(f"{backend}: {check!r} count = {count}, expected 1")
    if len(re.findall(r"A25 trace \S+ (?:begin|end) ", case)) != 16:
        raise SystemExit(f"{backend}: eight complete bridge stages required")
PYSTORE
exit "$status"
