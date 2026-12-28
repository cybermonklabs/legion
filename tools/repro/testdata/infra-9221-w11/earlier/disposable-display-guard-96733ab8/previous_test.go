package api
import (
 "fmt"
 "context"
 "github.com/jackc/pgx/v5"
 "net/http"
 "os"
 "strings"
 "testing"
 "github.com/jackc/pgx/v5/pgxpool"
 "github.com/sjawhar/envoy/internal/dispatch/processes"
 "github.com/sjawhar/envoy/internal/dispatch/store"
)
func TestW11OldSourceWriter(t *testing.T){
 ctx:=t.Context(); cfg,err:=pgxpool.ParseConfig(os.Getenv("LEGION_TEST_PG_DSN"));if err!=nil{t.Fatal(err)}
 name:=os.Getenv("W11_DB");if !strings.HasPrefix(name,"dispatch_test_run_") || (cfg.ConnConfig.Host!="127.0.0.1" && cfg.ConnConfig.Host!="localhost" && cfg.ConnConfig.Host!="::1") {t.Fatal("not a disposable sidecar")}
 cfg.ConnConfig.Database=name
 pool,err:=pgxpool.NewWithConfig(ctx,cfg);if err!=nil{t.Fatal(err)};db:=&store.Store{Pool:store.NewPool(pool)};t.Cleanup(db.Pool.Close)
 handler,_,_:=newTestServer(t,testServerOptions{store:db}); reg,err:=processes.Register(ctx, db.Pool, processes.Instance{Commit:os.Getenv("W11_PREVIOUS"),SigningKeys:[]string{"fingerprint"}},nil);if err!=nil{t.Fatal(err)}
 out:=os.NewFile(3,"signal");defer out.Close();fmt.Fprintln(out,"registered",reg.ID)
 var cmd string
 if _,err:=fmt.Fscanln(os.Stdin,&cmd);err!=nil||cmd!="drain"{t.Fatal("bad drain",err)}
 if err:=reg.Deregister(ctx);err!=nil{t.Fatal(err)}
 var pid int;if err:=db.Pool.QueryRow(ctx,"select pg_backend_pid()").Scan(&pid);err!=nil{t.Fatal(err)}
 fmt.Fprintln(out,"drained",reg.ID,pid)
 if _,err:=fmt.Fscanln(os.Stdin,&cmd);err!=nil||cmd!="write"{t.Fatal("bad release",err)}
 id,kind:=os.Getenv("W11_SOURCE"),os.Getenv("W11_CHANGE")
 var status int;var body string; witness:=0
 original:=handler
 oldHandler:=http.HandlerFunc(func(w http.ResponseWriter,q *http.Request){
  observed:=store.WithBeforeRequestWriteCommit(q.Context(),func(c context.Context,tx pgx.Tx)error{return tx.QueryRow(c,`select pg_backend_pid()`).Scan(&witness)})
  original.ServeHTTP(w,q.WithContext(observed))
 })
 switch kind{
 case "edit":r:=dispatchRequest(t,oldHandler,http.MethodPatch,"/api/v1/comments/"+id,map[string]any{"body":"Edited by the older writer"},"alice");status=r.Code;body=r.Body.String()
 case "remove":r:=dispatchRequest(t,oldHandler,http.MethodDelete,"/api/v2/comments/"+id,nil,"alice");status=r.Code;body=r.Body.String()
 case "retract":r:=retractAsPerson(t,oldHandler,id,"Older writer withdrew this result");status=r.Code;body=r.Body.String()
 default:t.Fatal("unknown kind")
 }
 if (kind=="retract" && status!=201)||(kind!="retract"&&status!=200){t.Fatalf("old HTTP %s status %d %s",kind,status,body)}
 var now int;if err:=db.Pool.QueryRow(ctx,"select pg_backend_pid()").Scan(&now);err!=nil{t.Fatal(err)}
 t.Logf("old HTTP %s status=%d prior_connection=%d later_connection=%d",kind,status,pid,now)
 t.Logf("commit_hook_pid=%d",witness);fmt.Fprintln(out,"committed",status)
}
