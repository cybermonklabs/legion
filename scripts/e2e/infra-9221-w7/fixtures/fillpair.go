package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/peoplestore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

func signedRoleReader(t *testing.T, db *store.Store) cookieRequest {
	t.Helper()
	ctx := t.Context()
	sessions := peoplestore.NewPgSessionStore(db.Pool)
	login := identity.CookieIdentity{SigningKey: testSigningKey, Sessions: sessions}
	broker := events.NewBroker()
	service := docs.New(docs.Deps{Store:db, Events:broker, Identity:login, Settle:time.Hour})
	testcleanup.Add(t, func(){_ = service.Shutdown(ctx)})
	requests := storetest.Request(t,db)
	checkRequestPool(t, requests)
	deps,err := NewDeps(DepsInput{
		Store: requests,System: db, Identity: login, AgentTokens: sharedAgentTokens(t,"agent-token"),
		Docs: service, Events:broker,
	})
	if err != nil { t.Fatal(err) }
	handler := http.NewServeMux()
	testcleanup.Add(t, Register(handler,ctx,deps).Wait)
	gen,err := sessions.EnsureSession(ctx,snapshotReader)
	if err != nil { t.Fatal(err) }
	seedPeople(t,db,snapshotReader)
	cookie,err := http.ParseSetCookie(auth.IssueSessionCookie(snapshotReader, gen, testSigningKey,true))
	if err!=nil {t.Fatal(err)}
	return func(method,target string,body any) *httptest.ResponseRecorder {
		raw,err:=json.Marshal(body)
		if err!=nil {t.Fatal(err)}
		if body==nil {raw=nil}
		req:=httptest.NewRequest(method,target,bytes.NewReader(raw))
		if body!=nil {req.Header.Set("Content-Type","application/json")}
		req.AddCookie(cookie)
		res:=httptest.NewRecorder()
		handler.ServeHTTP(res,req)
		return res
	}
}


func signedListSnapshotReader(t *testing.T, rig *privateProjectRig) cookieRequest {
	t.Helper()
	return signedRoleReader(t, rig.database)
}

type w7VisibilityTrace struct {
	*afterTheViewerRead
	t *testing.T
	mu sync.Mutex
	armedForList bool
	installed map[*pgx.Conn][2]string
	compared int
	walked, projected int
}

func (h *w7VisibilityTrace) capture(c *pgx.Conn, sql string, args []any) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if strings.Contains(sql,"selected as materialized") {
        if strings.Contains(sql,"issue_resolved ordering") {h.projected++}
        if strings.Contains(sql,"dispatch_issue_inherited_values(array[i.key]") {h.walked++}
    }
	if !h.armedForList {
		return
	}
	if strings.Contains(sql, "set_config('dispatch.viewer_sees'") && len(args) == 5 && (args[1] == "bob" || args[1] == snapshotReader) {
		h.installed[c] = [2]string{fmt.Sprint(args[1]),fmt.Sprint(args[0])}
	}
	if len(args) < 19 || !strings.Contains(sql, "$19") {
		return
	}
	arg, ok := args[18].([]byte)
	if !ok { return }
	var v struct {
		Person string `json:"person"`
		Sees []string `json:"sees"`
	}
	if json.Unmarshal(arg, &v) != nil || (v.Person != "bob" && v.Person != snapshotReader) { return }
	installed, seen := h.installed[c]
	h.t.Logf("pid=%d viewer=%s role projects=%s list $19 projects=%v role observed=%v", c.PgConn().PID(), v.Person, installed[1], v.Sees, seen)
	if !seen { return }
	h.compared++
	if v.Person != installed[0] || strings.Join(v.Sees, ",") != installed[1] {
		h.t.Errorf("the grants of the snapshot and the list differ: role=%v, list=%v", installed, v.Sees)
	}
}

func (h *w7VisibilityTrace) TraceQueryStart(ctx context.Context, c *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	h.capture(c, data.SQL, data.Args)
	return h.afterTheViewerRead.TraceQueryStart(ctx, c, data)
}

func (h *w7VisibilityTrace) TraceBatchStart(ctx context.Context, c *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	for _, q := range data.Batch.QueuedQueries {
		h.capture(c, q.SQL, q.Arguments)
	}
	return h.afterTheViewerRead.TraceBatchStart(ctx, c, data)
}


func checkRequestPool(t *testing.T, requests *store.Store) {
    ctx := store.WithViewer(t.Context(), store.Viewer{Person: snapshotReader, Sees: []string{brokerTestProject}})
    var login string
    var active bool
    if err:=requests.Pool.QueryRow(ctx, `select current_user, row_security_active('public.issues'::regclass)`).Scan(&login,&active); err!=nil || login!="dispatch_app" || !active {
        t.Fatalf("request pool login=%s rls=%t err=%v",login,active,err)
    }
    t.Logf("effective role %s, issue row security %t", login,active)
}

func TestPublishedProjectPolicyWithBothListReaders(t *testing.T) {
    hook:=&w7VisibilityTrace{afterTheViewerRead:&afterTheViewerRead{},t:t,installed:make(map[*pgx.Conn][2]string)}
    rig:=newPrivateProjectRig(t,testServerOptions{tracer:hook})
    seedSnapshotReader(t,rig.database)
    read:=signedListSnapshotReader(t,rig)
    first:=rig.issue(t,brokerTestProject,"Control",nil)
    hidden:=rig.issue(t,privateTestProject,"Astrolabe",map[string]any{"priority":1})
    child:=rig.issue(t,brokerTestProject,"Astrolabe",map[string]any{"parent":hidden})
    setBoardRank(t,rig.database,first,"a")
    setBoardRank(t,rig.database,hidden,"b")
    setBoardRank(t,rig.database,child,"c")
    awaitSafeHorizon(t,rig.served)
    type page struct {
        Items []struct { Key string `json:"key"`; Parent *string `json:"parent"`; Level *int `json:"resolved_priority"`; From *string `json:"priority_from"`; Event *int64 `json:"last_event_id"` } `json:"items"`
        Next *string `json:"next_cursor"`; Total *int `json:"total"`; Through *int64 `json:"changed_through"`; Complete *bool `json:"changed_complete"`
    }
    get:=func(phase,path string,total int,keys string,private bool) page {
        t.Helper()
        r:=read(http.MethodGet,"/api/v2/issues?"+path,nil)
        if r.Code!=200 { t.Fatalf("%s status=%d %s",phase,r.Code,r.Body) }
        p:=decodeBody[page](t,r)
        var got []string
        for _,i:=range p.Items {
            got=append(got,i.Key)
            if private && i.Key==child && (i.Parent!=nil || i.From!=nil || i.Level==nil || *i.Level!=1) { t.Fatalf("lost inherited priority or leaked parent in %s %s",phase,r.Body) }
        }
        if strings.Join(got,",")!=keys || (private && strings.Contains(r.Body.String(),hidden)) { t.Fatalf("%s expected keys %s, got %s",phase,keys,r.Body) }
        if total>=0 && (p.Total==nil || *p.Total!=total) {t.Fatalf("%s wrong total %s",phase,r.Body)}
        if total<0 && (p.Total!=nil || p.Through==nil || p.Complete==nil || !*p.Complete || len(p.Items)!=1 || p.Items[0].Event==nil || *p.Through < *p.Items[0].Event) {t.Fatalf("incremental gap %s",r.Body)}
        t.Logf("PAIR phase=%s keys=%s total=%d",phase,strings.Join(got,","),total)
        return p
    }
    db:=storetest.Request(t,rig.database)
    sql:=func(phase string,open bool,seen []string, want string){
        t.Helper()
        ctx:=store.WithViewer(t.Context(),store.Viewer{Person:snapshotReader,Sees:seen,Open:open})
        var search, inherited []string
        err:=db.Pool.QueryRow(ctx,`select array(select v from dispatch_issue_search_keys(plainto_tsquery('english','astrolabe')) v order by v), array(select issue_key from dispatch_issue_inherited_values($1::text[]) order by issue_key)`,[]string{hidden,child}).Scan(&search,&inherited)
        if err!=nil || strings.Join(search,",")!=want || strings.Join(inherited,",")!=want { t.Fatalf("%s search=%v inheritance=%v want=%s err=%v",phase,search,inherited,want,err) }
        t.Logf("PAIR phase=%s search=%s inheritance=%s",phase,strings.Join(search,","),strings.Join(inherited,","))
    }
    sql("empty-grants",false,nil,"")
    sql("public",true,[]string{brokerTestProject},child+","+hidden)
    get("public-all","sort=rank",3,first+","+hidden+","+child,false)
    q:="sort=rank&roots=true&limit=1"
    a:=get("first-root",q,2,first,false)
    w7:=os.Getenv("COMPARE_W7")=="yes"
    if w7!=(a.Next!=nil) { t.Fatalf("unexpected reader: w7=%t next=%v",w7,a.Next) }
    cont:=q+"&offset=1"
    if w7 {cont=q+"&cursor="+url.QueryEscape(*a.Next)}
    get("public-second",cont,2,hidden,false)
    hook.act=func(){takeProjectFromTheReader(t,rig.database,rig.deps.Events,privateTestProject)}
    hook.mu.Lock();hook.armedForList=true;hook.mu.Unlock()
    before:=hook.reads.Load();hook.armed.Store(true)
    p:=get("revoked-second",cont,2,child,true)
    hook.mu.Lock();hook.armedForList=false;matches:=hook.compared;hook.mu.Unlock()
    if !hook.ran.Load() || matches<1 || hook.reads.Load()-before<2 || p.Next!=nil {t.Fatalf("loss not observed: reads=%d matched=%d next=%v",hook.reads.Load()-before,matches,p.Next)}
    t.Logf("on loss: grant reads=%d transaction statements matched=%d",hook.reads.Load()-before,matches)
    get("fresh-second",cont,2,child,true)
    get("private-all","sort=rank",2,first+","+child,true)
    get("by-key","sort=rank&key="+hidden+"&key="+child,1,child,true)
    get("hidden-ancestor","sort=rank&ancestor="+hidden,0,"",true)
    get("priority-filter","sort=rank&priority=1",1,child,true)
    get("changed","changed_after=0&key="+hidden+"&key="+child,-1,child,true)
    sql("private",true,[]string{brokerTestProject},child)
    sql("limited",false,[]string{brokerTestProject},child)
    sql("private-empty",false,nil,"")
    ctx:=store.WithViewer(t.Context(),store.Viewer{Person:snapshotReader,Sees:[]string{brokerTestProject}})
    var sensitive,positive bool
    err:=db.Pool.QueryRow(ctx,`select has_table_privilege(current_user,'public.issues','SELECT'),
        has_table_privilege(current_user,'public.issue_order_fill','SELECT,UPDATE,INSERT,DELETE') or
        has_function_privilege(current_user,'public.issue_order_on_insert()','EXECUTE') or
        has_function_privilege(current_user,'public.issue_order_on_change()','EXECUTE') or
        has_function_privilege(current_user,'public.issue_order_refresh(text[])','EXECUTE')`).Scan(&positive,&sensitive)
    if err!=nil || !positive || sensitive {t.Fatalf("check progress and trigger privileges: issues=%t sensitive=%t err=%v",positive,sensitive,err)}
    if _,err:=db.Pool.Exec(ctx,`select done from public.issue_order_fill`); err==nil || !strings.Contains(err.Error(),"42501") { t.Fatalf("expected permission denial under dispatch_app, got %v",err) }
    t.Log("role can read visible issues, denied fill table and private routines")
    seedExec(t,rig.database,"simulate pre-trigger rows",`update issue_resolved set rank=null, created_at=null, updated_at=null, project_key=null, status=null`)
    query:="sort=priority&limit=1"
    firstPage:=get("walk-priority",query,2,child,true)
    if firstPage.Next==nil {t.Fatal("missing priority cursor before fill")}
    resume:=query+"&cursor="+url.QueryEscape(*firstPage.Next)
    get("walk-continuation",resume,2,first,true)
    hook.mu.Lock(); walked, early:=hook.walked,hook.projected; hook.mu.Unlock()
    if walked<2 || early!=0 {t.Fatalf("missing walk or premature projection: walked=%d projected=%d",walked,early)}
    if rows,err:=rig.database.FillIssueOrder(t.Context()); err!=nil || rows!=3 {t.Fatalf("filled %d keys, want 3: %v",rows,err)}
    latest:=get("stored-priority",query,2,child,true)
    if latest.Next==nil || *latest.Next!=*firstPage.Next {t.Fatal("priority cursor changed across completion")}
    get("stored-continuation",resume,2,first,true)
    get("stored-priority-group","group=priority&sort=rank",2,child+","+first,true)
    get("stored-status-group","group=status&sort=priority",2,child+","+first,true)
    get("stored-project-group","group=project&sort=priority",2,child+","+first,true)
    hook.mu.Lock(); projected:=hook.projected; hook.mu.Unlock()
    if projected<5 { t.Fatalf("only %d statements read order projection",projected) }
    t.Logf("priority SQL walked=%d early=%d projected=%d",walked,early,projected)
    reply:=read(http.MethodPatch,"/api/v1/issues/"+child,map[string]any{"title":"After fill"})
    if reply.Code!=200 || strings.Contains(reply.Body.String(),hidden) {t.Fatalf("signed write %d %s",reply.Code,reply.Body)}
    var copied bool
    err=rig.database.Pool.QueryRow(t.Context(),`select i.title='After fill' and i.updated_at=r.updated_at and i.rank=r.rank from issues i join issue_resolved r on i.key=r.issue_key where i.key=$1`,child).Scan(&copied)
    if err!=nil || !copied {t.Fatalf("signed trigger parity=%t err=%v",copied,err)}
    t.Log("signed PATCH matched updated_at and rank")
}
