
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
