package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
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
    cutQueries int
}

func (h *w7VisibilityTrace) capture(c *pgx.Conn, sql string, args []any) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if strings.Contains(sql, "values_cut as materialized") { h.cutQueries++ }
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


func TestSignedPriorityAcrossNewListingCalls(t *testing.T) {
    h:=&w7VisibilityTrace{afterTheViewerRead:&afterTheViewerRead{},t:t,installed:make(map[*pgx.Conn][2]string)}
    rig:=newPrivateProjectRig(t,testServerOptions{tracer:h})
    seedSnapshotReader(t,rig.database)
    read:=signedListSnapshotReader(t,rig)
    top:=rig.issue(t,privateTestProject,"Private source",map[string]any{"priority":1})
    mid:=rig.issue(t,privateTestProject,"Middle",map[string]any{"parent":top})
    child:=rig.issue(t,brokerTestProject,"Bridge",map[string]any{"parent":mid})
    leaf:=rig.issue(t,brokerTestProject,"Leaf",map[string]any{"parent":child})
    own:=rig.issue(t,brokerTestProject,"Own priority",map[string]any{"parent":mid,"priority":2})
    free:=rig.issue(t,brokerTestProject,"No priority",nil)
    source:=rig.issue(t,brokerTestProject,"Visible source",map[string]any{"priority":3})
    local:=rig.issue(t,brokerTestProject,"Visible child",map[string]any{"parent":source})
    type row struct{Key string `json:"key"`; Level *int `json:"resolved_priority"`; From *string `json:"priority_from"`}
    paths:=[]string{"/api/v1/issues?project=BRK&order=rank","/api/v1/issues?project=BRK&limit=10","/api/v2/issues?project=BRK&priority=1","/api/v2/issues?project=BRK&key="+leaf+"&key="+child+"&priority=1","/api/v2/issues?project=BRK&priority=none","/api/v1/issues?project=BRK&limit=10&priority=none"}
    validate:=func(private bool){
        for i,path:=range paths {
            res:=read(http.MethodGet,path,nil)
            if res.Code!=200 || (private && strings.Contains(res.Body.String(),"PRIV-")){t.Fatalf("%s status %d: %s",path,res.Code,res.Body)}
            var rows []row
            if i==0 {rows=decodeBody[[]row](t,res)} else {
                p:=decodeBody[struct{Items []row `json:"items"`; Issues []row `json:"issues"`}](t,res)
                rows=append(p.Items,p.Issues...)
            }
            want:=map[string]int{child:1,leaf:1,own:2,free:-1,source:3,local:3}
            if i==2 || i==3 {want=map[string]int{child:1,leaf:1}}
            if i==4 || i==5 {want=map[string]int{free:-1}}
            if len(want)!=len(rows){ t.Fatalf("%s wrong count: %s",path,res.Body) }
            for _,r:=range rows {
                level:=-1
                if r.Level!=nil {level=*r.Level}
                expected,ok:=want[r.Key];if !ok || level!=expected{ t.Fatalf("%s unexpected row %s level %d: %s",path,r.Key,level,res.Body) }
                delete(want,r.Key)
                if level==1 && (private && r.From!=nil || !private && (r.From==nil || *r.From!=top)) {t.Fatalf("%s wrong visibility for %s: %s",path,r.Key,res.Body)}
                if r.Key==local && (r.From==nil || *r.From!=source){t.Fatalf("%s missing visible priority origin: %s",path,res.Body)}
            }
            t.Logf("private=%t checked=%d %s",private,len(rows),path)
        }
        for _,version:=range []string{"v1","v2"}{
            path:="/api/"+version+"/issues/"+child+"/map"
            res:=read(http.MethodGet,path,nil);body:=res.Body.String()
            if res.Code!=200 || !strings.Contains(body,leaf) || !strings.Contains(body,`"resolved_priority":1`) || private && strings.Contains(body,"PRIV-"){t.Fatalf("%s status %d: %s",path,res.Code,body)}
            t.Logf("private=%t checked=map %s",private,path)
        }
    }
    validate(false)
    h.mu.Lock(); before:=h.cutQueries;h.mu.Unlock()
    takeProjectFromTheReader(t,rig.database,rig.deps.Events,privateTestProject)
    validate(true)
    h.mu.Lock(); after:=h.cutQueries;h.mu.Unlock()
    t.Logf("V1 hidden-parent branch before=%d after=%d",before,after)
    if before!=0 || after<=before { t.Fatal("did not observe changed hidden-parent query under the limited viewer alone") }
}
