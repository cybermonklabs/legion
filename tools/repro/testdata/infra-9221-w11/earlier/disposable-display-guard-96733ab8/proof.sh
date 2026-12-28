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
cat > "$out/display.sql" <<'SQL'

create table public.spec_guard_display_keys (
    xid xid8 not null,
    kind text not null,
    id text not null,
    primary key(xid,kind,id)
);
create table public.spec_guard_display_updates (issue_key text primary key, xid xid8 not null);
create function public.spec_guard_changed_display() returns trigger language plpgsql as $$
declare
    prior jsonb;
    next_row jsonb;
    item jsonb;
    source_kind text;
    source_id text;
begin
    if tg_op <> 'INSERT' then prior:=to_jsonb(old); end if;
    if tg_op <> 'DELETE' then next_row:=to_jsonb(new); end if;
    if prior = next_row then return null; end if;
    for item in select distinct q from unnest(array[prior,next_row]) q where q is not null loop
        source_kind := tg_argv[0];
        source_id := item->>'id';
        case tg_table_name
        when 'graph_nodes' then source_kind:=item->>'kind';
        when 'graph_tuples' then
            source_kind:=item->>'from_kind';source_id:=item->>'from_id';
            if item->>'kind'='shaped' and item->>'to_kind'='requirement' then
                insert into public.spec_guard_display_keys values(pg_current_xact_id(),'member',item->>'to_id') on conflict do nothing;
            end if;
        when 'document_blocks' then source_id:=item->>'node_id';
        when 'document_block_texts' then
            select node_id into source_id from public.document_blocks where artifact_id=(item->>'artifact_id')::uuid and block_id=item->>'block_id';
        when 'check_results' then
            if item->>'check_artifact_id' is not null then continue; end if;
            source_id:=item->>'check_issue_key';
        when 'check_result_retractions' then
            select check_issue_key into source_id from public.check_results where id=(item->>'result_id')::uuid and check_artifact_id is null;
        else null;
        end case;
        if source_id is not null then
            insert into public.spec_guard_display_keys values(pg_current_xact_id(),source_kind,source_id) on conflict do nothing;
        end if;
    end loop;
    return null;
end $$;
create function public.spec_guard_refresh_display() returns trigger language plpgsql as $$
begin
    if not exists(select from public.spec_guard_display_keys where xid=new.xid) then return null; end if;
    perform singleton from public.spec_query_guard_epoch for share;
    if not found then raise exception using errcode='40001', message='display transaction predates guard';end if;
    with changed as (
        delete from public.spec_guard_display_keys where xid=new.xid returning kind,id
    ), member as (
        select t.from_kind as kind,t.from_id as id from changed c
        cross join lateral (
            select distinct on (g.from_kind,g.from_id,g.kind) g.from_kind,g.from_id,g.kind,g.asserted
            from public.graph_tuples g where g.to_kind=c.kind and g.to_id=c.id and g.kind in ('part_of','serves')
              and g.from_kind in ('requirement','check') order by g.from_kind,g.from_id,g.kind,g.seq desc
        ) t where t.asserted
        union select 'requirement',id from changed where kind='member'
        union select 'requirement',t.to_id from changed c cross join lateral (
            select distinct on (g.to_id) g.to_id,g.asserted from public.graph_tuples g
            where g.from_kind=c.kind and g.from_id=c.id and g.kind='shaped' and g.to_kind='requirement'
            order by g.to_id,g.seq desc
        ) t where t.asserted
    ), affected as (
        select id issue_key from changed where kind='result'
        union select t.to_id from member m cross join lateral (
            select distinct on (g.to_id) g.to_id,g.asserted from public.graph_tuples g
            where g.from_kind=m.kind and g.from_id=m.id and g.kind='of_issue' and g.to_kind='issue'
            order by g.to_id,g.seq desc
        ) t where t.asserted
        union select s.issue_key from changed c join public.spec_query_requirement_sources s on s.requirement_id=c.id where c.kind='requirement'
    ), held as materialized (
        select h.issue_key from public.spec_query_heads h join affected a using(issue_key)
        where h.xmin is distinct from pg_current_xact_id()::xid order by h.issue_key collate "C" for update of h
    ), moved as (
        update public.spec_query_heads h set revision=h.revision+1 from held l where h.issue_key=l.issue_key returning h.issue_key
    ) insert into public.spec_guard_display_updates select issue_key,pg_current_xact_id() from moved
        on conflict(issue_key) do update set xid=excluded.xid;
    return null;
end $$;
create constraint trigger spec_guard_refresh after insert on public.spec_guard_display_keys
    deferrable initially deferred for each row execute function public.spec_guard_refresh_display();
alter table public.spec_guard_display_keys enable always trigger spec_guard_refresh;
create trigger spec_display_asks after update or delete on public.asks for each row  execute function public.spec_guard_changed_display('ask');
alter table public.asks enable always trigger spec_display_asks;
create trigger spec_display_check_result_retractions after insert or update or delete on public.check_result_retractions for each row  execute function public.spec_guard_changed_display('result');
alter table public.check_result_retractions enable always trigger spec_display_check_result_retractions;
create trigger spec_display_check_results after insert or update or delete on public.check_results for each row  execute function public.spec_guard_changed_display('result');
alter table public.check_results enable always trigger spec_display_check_results;
create trigger spec_display_comments after update or delete on public.comments for each row  execute function public.spec_guard_changed_display('comment');
alter table public.comments enable always trigger spec_display_comments;
create trigger spec_display_document_block_texts after insert or update or delete on public.document_block_texts for each row  execute function public.spec_guard_changed_display('block');
alter table public.document_block_texts enable always trigger spec_display_document_block_texts;
create trigger spec_display_document_blocks after update or delete on public.document_blocks for each row  execute function public.spec_guard_changed_display('block');
alter table public.document_blocks enable always trigger spec_display_document_blocks;
create trigger spec_display_graph_nodes after update or delete on public.graph_nodes for each row when (old.kind in ('requirement','check','block','ask','comment','message')) execute function public.spec_guard_changed_display('node');
alter table public.graph_nodes enable always trigger spec_display_graph_nodes;
create trigger spec_display_graph_tuples after update or delete on public.graph_tuples for each row when (old.from_kind in ('requirement','check','block','ask')) execute function public.spec_guard_changed_display('tuple');
alter table public.graph_tuples enable always trigger spec_display_graph_tuples;
create trigger spec_display_messages after update or delete on public.messages for each row  execute function public.spec_guard_changed_display('message');
alter table public.messages enable always trigger spec_display_messages;
SQL
cat > "$out/mixed-test.go" <<'GO'

func TestDisplayChangeDoesNotLicenseNativeAppend(t *testing.T) {
 r:=guardedSpecRig(t);writeAuthoredCheck(t,r.handler,r.issue.Key,nil);announceSpecWriter(t,r,"new");addSpecWriter(t,r,"new",true);markAs(t,r,r.asAlice,200,`"requirements_as_nodes":true`)
 original:=currentSpecification(t,r);req:=original.Requirements[0];tx,err:=r.database.Pool.Begin(t.Context());if err!=nil{t.Fatal(err)};defer tx.Rollback(t.Context())
 if _,err:=tx.Exec(t.Context(),`update comments set body='not a license' where id=$1`,req.Parent.ID);err!=nil{t.Fatal(err)}
 if _,err:=tx.Exec(t.Context(),`set constraints spec_guard_refresh immediate`);err!=nil{t.Fatal(err)}
 var raised bool;if err:=tx.QueryRow(t.Context(),`select exists(select from spec_guard_display_updates where issue_key=$1 and xid=pg_current_xact_id())`,r.issue.Key).Scan(&raised);err!=nil||!raised{t.Fatal("unobserved display change",err)}
 if _,err:=tx.Exec(t.Context(),oldSpecAppend,req.ID,"leak via observer");err!=nil{t.Fatal(err)}
 var refusal *pgconn.PgError
 if err:=tx.Commit(t.Context());!errors.As(err,&refusal)||refusal.Code!="23514"{t.Fatalf("display change authorized a raw native append: %v",err)}
 if after:=currentSpecification(t,r);after.Revision!=original.Revision||after.Digest!=original.Digest||after.Requirements[0].Parent.Text!=req.Parent.Text{t.Fatal("authorization failure did not roll back both edits")}
}
GO
python3 - "$out" <<'PY'
import json,sys,pathlib
p=pathlib.Path(sys.argv[1]);source=pathlib.Path.cwd()/'packages/envoy/internal/dispatch/api/spec_mark_test.go';s=source.read_text();old='lock table public.graph_nodes, public.graph_tuples in share row exclusive mode nowait;';assert s.count(old)==1
s=s.replace(old,'lock table public.asks, public.check_result_retractions, public.check_results, public.comments, public.document_block_texts, public.document_blocks, public.graph_nodes, public.graph_tuples, public.messages, public.spec_query_writer_fence in share row exclusive mode nowait;');old='            and h.xmin=pg_current_xact_id()::xid) then';assert s.count(old)==1
s=s.replace(old,'            and h.xmin=pg_current_xact_id()::xid and not exists (\n                select from public.spec_guard_display_updates u where u.issue_key=h.issue_key and u.xid=pg_current_xact_id())) then');key='alter table public.graph_nodes enable always trigger spec_guard_graph_nodes_delete;';assert s.count(key)==1;s=s.replace(key,key+(p/'display.sql').read_text())
small='[]string{"graph_nodes", "graph_tuples"}';assert s.count(small)==1;s=s.replace(small,'[]string{'+', '.join(json.dumps(v) for v in ['asks', 'check_result_retractions', 'check_results', 'comments', 'document_block_texts', 'document_blocks', 'graph_nodes', 'graph_tuples', 'messages', 'spec_query_writer_fence'])+'}')
key='t.Logf("busy %s refused with %s in %s", table, conflict.Code, time.Since(start))';assert s.count(key)==1;s=s.replace(key,key+'\n        var residual bool\n        if err:=r.database.Pool.QueryRow(ctx,`select to_regclass(\'public.spec_guard_display_keys\') is not null or to_regclass(\'public.spec_query_guard_epoch\') is not null`).Scan(&residual);err!=nil||residual{t.Fatal("partial installation after contention",table,err)}\n        if _,err:=r.database.Pool.Exec(ctx,`begin; lock table public.asks in row exclusive mode nowait; rollback;`);err!=nil{t.Fatal("retained earlier write lock after contention",table,err)}');s+=(p/'mixed-test.go').read_text();(p/'spec_mark_test.go').write_text(s)
j=json.loads((p/'current.json').read_text());j['Replace'][str(source)]=str(p/'spec_mark_test.go');(p/'current.json').write_text(json.dumps(j))
PY
go -C packages/envoy test -overlay="$out/current.json" -c -o "$RUNNER_TEMP/w11-current" ./internal/dispatch/api
sha256sum "$RUNNER_TEMP/w11-current" | tee -a "$out/binaries.txt"
rc=0
(cd packages/envoy/internal/dispatch/api && env W11_CURRENT=96733ab8ce30ede45fb9b10a52119b53e8f1a304 W11_PREVIOUS=558f8c499ea85984006718e2257d0910edd451c4 W11_OLD_BIN="$RUNNER_TEMP/w11-previous" W11_API_DIR="$PWD" DISPATCH_TEST_DATABASE_URL="$LEGION_TEST_PG_DSN" "$RUNNER_TEMP/w11-current" -test.v -test.count=1 -test.timeout=6m -test.run '^(TestW11OldSourceChanges|TestW11RetainedAncestorRemoval|TestDisplayChangeDoesNotLicenseNativeAppend|TestSpecGuardInstallationRefusesBusyTables|TestMarkRequiresProtectionOnTheWritingConnection|TestPrunedOldWriterCannotResumeOnItsOriginalConnection|TestPartialGuardCannotAuthorizeTheMark|TestAnUnregisteredWriterCannotChangeAMarkedRequirement|TestTheFirstMarkFencesAnOldWriterJoiningBeforeCommit|TestOldSnapshotCannotAppendToANodeCreatedAfterThatSnapshot|TestOldAnnouncementsRemainInTheMarkDecision|TestALegacyAppendToAnUnmarkedParentAdvancesTheMarkedChild|TestSharedAncestorEditsAdvanceOnlyDependentIssues|TestAnApprovalOnAMarkedIssueStandsByDigestNotVersion|TestARequestOpenedBeforeMarkCannotApproveAnUnseenQuery|TestDigestIgnoresAFormerParentsReview|TestARegistrationRacingTheMarkCannotBypassAgreement)$') > "$out/source-control.log" 2>&1 || rc=$?
cat "$out/source-control.log"
python3 - "$out" "$rc" <<'PY'
import sys,re,pathlib,collections
p=pathlib.Path(sys.argv[1]);s=(p/'source-control.log').read_text();names=['TestW11OldSourceChanges', 'TestW11RetainedAncestorRemoval', 'TestDisplayChangeDoesNotLicenseNativeAppend', 'TestSpecGuardInstallationRefusesBusyTables', 'TestMarkRequiresProtectionOnTheWritingConnection', 'TestPrunedOldWriterCannotResumeOnItsOriginalConnection', 'TestPartialGuardCannotAuthorizeTheMark', 'TestAnUnregisteredWriterCannotChangeAMarkedRequirement', 'TestTheFirstMarkFencesAnOldWriterJoiningBeforeCommit', 'TestOldSnapshotCannotAppendToANodeCreatedAfterThatSnapshot', 'TestOldAnnouncementsRemainInTheMarkDecision', 'TestALegacyAppendToAnUnmarkedParentAdvancesTheMarkedChild', 'TestSharedAncestorEditsAdvanceOnlyDependentIssues', 'TestAnApprovalOnAMarkedIssueStandsByDigestNotVersion', 'TestARequestOpenedBeforeMarkCannotApproveAnUnseenQuery', 'TestDigestIgnoresAFormerParentsReview', 'TestARegistrationRacingTheMarkCannotBypassAgreement'];assert int(sys.argv[2])==0 and not re.search(r'--- (FAIL|SKIP):',s)
assert collections.Counter(names)==collections.Counter(re.findall(r'^=== RUN\s+(Test\w+)\s*$',s,re.M))==collections.Counter(re.findall(r'^--- PASS: (Test\w+) ',s,re.M));print('NAMED',len(names))
for k in ['edit','remove','retract']:
 r=(p/('previous-'+k+'.log')).read_text();assert r.count('--- PASS: TestW11OldSourceWriter ')==1 and '--- SKIP:' not in r
 old,later=re.findall(r'prior_connection=(\d+) later_connection=(\d+)',r)[0];commit=re.findall(r'commit_hook_pid=(\d+)',r)[0];pid,status,before,live,saved=re.findall(r'kind='+k+r' pid=(\d+) oldHTTP=(\d+) old=(\d+) live=(\d+) saved=(\d+) sameDigest=true',s)[0];assert pid==old==later==commit and int(live)>int(before) and saved==live,(old,later,commit,pid,before,live,saved);print('CASE',k,pid,before,live,saved)
assert sorted(re.findall(r'busy (\w+) refused with 55P03',s))==['asks', 'check_result_retractions', 'check_results', 'comments', 'document_block_texts', 'document_blocks', 'graph_nodes', 'graph_tuples', 'messages', 'spec_query_writer_fence']
print('BUSY_ALL_ROLLED_BACK',10)
PY
git diff --exit-code HEAD --
