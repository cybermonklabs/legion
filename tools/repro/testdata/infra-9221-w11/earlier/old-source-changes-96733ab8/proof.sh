cat > "$out/current_test.go" <<'GO'
package api
import (
 "fmt"
 "net/http"
 "os"
 "os/exec"
 "strings"
 "testing"
 "github.com/sjawhar/envoy/internal/dispatch/processes"
)
func TestW11OldSourceChanges(t *testing.T){
 for _,kind:=range []string{"edit","remove","retract"}{t.Run(kind,func(t *testing.T){
 ctx:=t.Context();child:=guardedSpecRig(t);db:=child.database.Pool
 check:=writeAuthoredCheck(t,child.handler,child.issue.Key,nil);item:=currentSpecification(t,child).Checks[0];address:=item.Parent.ID
 if kind=="retract"{posted:=recordResult(t,child.handler,child.issue.Key,resultBody(check,"pass",headCommit,nil));requireTaken(t,"record",posted,201);address=decodeBody[recordedResult](t,posted).Result.ID}
 stamp,previous:=os.Getenv("W11_CURRENT"),os.Getenv("W11_PREVIOUS");if stamp==previous||len(previous)!=40||len(stamp)!=40{t.Fatal("missing executable stamps")}
 registered,err:=processes.Register(ctx,db,processes.Instance{Commit:stamp,SigningKeys:[]string{"fingerprint"}},nil);if err!=nil{t.Fatal(err)};defer registered.Deregister(ctx)
 announceSpecWriter(t,child,stamp)
 var name string;if err:=db.QueryRow(ctx,"select current_database()").Scan(&name);err!=nil{t.Fatal(err)}
 p:=exec.CommandContext(ctx,os.Getenv("W11_OLD_BIN"),"-test.run=^TestW11OldSourceWriter$","-test.v","-test.timeout=3m")
 p.Dir=os.Getenv("W11_API_DIR");p.Env=append(os.Environ(),"W11_CHANGE="+kind,"W11_SOURCE="+address,"W11_DB="+name);previousLog,err:=os.Create("/work/w11-evidence/previous-"+kind+".log");if err!=nil{t.Fatal(err)};defer previousLog.Close();p.Stdout=previousLog;p.Stderr=previousLog
 pipe,signal,err:=os.Pipe();if err!=nil{t.Fatal(err)};defer pipe.Close();p.ExtraFiles=[]*os.File{signal};send,err:=p.StdinPipe();if err!=nil{t.Fatal(err)}
 if err:=p.Start();err!=nil{t.Fatal(err)};signal.Close();defer func(){send.Close();if p.ProcessState==nil{p.Wait()}}()
 var step,id,gone string;var pid int
 if _,err:=fmt.Fscanln(pipe,&step,&id);err!=nil||step!="registered"{t.Fatal("old admission",step,err)}
 markAs(t,child,child.asAlice,http.StatusServiceUnavailable,"BUILDS_ROLLING");fmt.Fprintln(send,"drain")
 if _,err:=fmt.Fscanln(pipe,&step,&gone,&pid);err!=nil||step!="drained"||gone!=id{t.Fatal("old drain",step,err)}
 markAs(t,child,child.asAlice,http.StatusOK,`"requirements_as_nodes":true`)
 before:=takeSpecSnapshot(t,child);var still bool;if err:=db.QueryRow(ctx,`select exists(select from pg_stat_activity where pid=$1 and datname=current_database())`,pid).Scan(&still);err!=nil||!still{t.Fatal("missing retained backend",pid,err)}
 fmt.Fprintln(send,"write");var status int;if _,err:=fmt.Fscanln(pipe,&step,&status);err!=nil||step!="committed"{t.Fatalf("old write %s status=%d %v",step,status,err)};if err:=p.Wait();err!=nil{t.Fatal(err)}
 live:=currentSpecification(t,child);saved:=takeSpecSnapshot(t,child);c:=live.Checks[0];changed:=false
 switch kind {case "edit":changed=c.Parent.Text=="Edited by the older writer";case "remove":changed=c.Parent.Removed&&c.Parent.Text=="";case "retract":changed=c.NewestResult!=nil&&c.NewestResult.Retracted!=nil}
 if !changed || live.Digest!=before.Digest{t.Fatalf("source did not change as intended: %s %+v",kind,c)}
 t.Logf("kind=%s pid=%d oldHTTP=%d old=%d live=%d saved=%d sameDigest=%t",kind,pid,status,before.Revision,live.Revision,saved.Revision,before.Digest==live.Digest)
 if live.Revision<=before.Revision||saved.Revision!=live.Revision||string(saved.Payload)==string(before.Payload){t.Fatalf("stale saved answer after old %s",kind)}
 })}
}
func TestW11RetainedAncestorRemoval(t *testing.T){
 parent,child,address:=crossingSpecIssues(t);conn,err:=parent.database.Pool.Acquire(t.Context());if err!=nil{t.Fatal(err)};defer conn.Release()
 announceSpecWriter(t,child,"new");addSpecWriter(t,child,"new",true);markAs(t,child,child.asAlice,http.StatusOK,`"requirements_as_nodes":true`)
 before:=takeSpecSnapshot(t,child);tag,err:=conn.Exec(t.Context(),`update graph_nodes set state='gone' where kind='requirement' and id=$1`,strings.TrimPrefix(address,"dispatch://requirement/"));if err!=nil||tag.RowsAffected()!=1{t.Fatal("unmarked ancestor write",tag,err)}
 live:=currentSpecification(t,child);saved:=takeSpecSnapshot(t,child);if !live.Checks[0].Targets[0].Removed || live.Digest!=before.Digest{t.Fatal("target did not become removed")}
 t.Logf("gone old=%d live=%d saved=%d",before.Revision,live.Revision,saved.Revision)
 if live.Revision<=before.Revision||saved.Revision!=live.Revision||string(saved.Payload)==string(before.Payload){t.Fatal("stale saved answer after old node removal")}
}
GO
python3 - "$out" current <<'PY'
import sys,pathlib,json
p=pathlib.Path(sys.argv[1]);t=sys.argv[2];v=pathlib.Path.cwd()/'packages/envoy/internal/dispatch/api/w11_bridge_test.go';assert not v.exists();(p/(t+'.json')).write_text(json.dumps({"Replace":{str(v):str(p/(t+'_test.go'))}}))
PY
go -C packages/envoy test -overlay="$out/current.json" -c -o "$RUNNER_TEMP/w11-current" ./internal/dispatch/api
sha256sum "$RUNNER_TEMP/w11-current" | tee -a "$out/binaries.txt"
rc=0
(cd packages/envoy/internal/dispatch/api && env W11_CURRENT=96733ab8ce30ede45fb9b10a52119b53e8f1a304 W11_PREVIOUS=558f8c499ea85984006718e2257d0910edd451c4 W11_OLD_BIN="$RUNNER_TEMP/w11-previous" W11_API_DIR="$PWD" DISPATCH_TEST_DATABASE_URL="$LEGION_TEST_PG_DSN" "$RUNNER_TEMP/w11-current" -test.v -test.count=1 -test.timeout=6m -test.run '^(TestW11OldSourceChanges|TestW11RetainedAncestorRemoval)$') > "$out/source-control.log" 2>&1 || rc=$?
cat "$out/source-control.log"
python3 - "$out" "$rc" <<'PY'
import sys,pathlib,re
p=pathlib.Path(sys.argv[1]);s=(p/'source-control.log').read_text();assert int(sys.argv[2])==1 and not re.search(r'--- SKIP:',s)
for k in ['edit','remove','retract']:
 r=(p/('previous-'+k+'.log')).read_text();assert r.count('--- PASS: TestW11OldSourceWriter ')==1 and '--- SKIP:' not in r
 print('old HTTP',k,[line for line in r.splitlines() if 'old HTTP' in line or 'commit_hook_pid' in line]);assert 'stale saved answer after old '+k in s
assert 'stale saved answer after old node removal' in s and s.count('--- FAIL: TestW11OldSourceChanges/')==3 and '--- FAIL: TestW11RetainedAncestorRemoval ' in s
print('EXPECTED_SOURCE_FAILURES',4)
PY
git diff --exit-code HEAD --
