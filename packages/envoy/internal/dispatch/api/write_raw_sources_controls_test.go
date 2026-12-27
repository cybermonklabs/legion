//go:build !race

package api

import (
	"strings"
	"testing"
)

func rawSourcesFixture(t *testing.T, body string, transforms ...func(string) string) *writeGuardGraph {
	t.Helper()
	fixture := newRawGraphFixture()
	fixture.add(t, guardPGX+"/pgxpool", `package pgxpool
	type Conn struct{}
	type Pool struct{}
	func (*Pool) Acquire(ctx any) (*Conn,error) { return nil,nil }
	func (*Conn) Exec(ctx any,sql string) {}
	func NewWithConfig(ctx any,cfg any) (*Pool,error) { return nil,nil }
	`, false)
	fixture.add(t, guardStore, `package store
	import "github.com/jackc/pgx/v5/pgxpool"
	type poolSizes struct{ Compaction,Leases int }
	type Pool struct{ compaction,leases,shared *pgxpool.Pool; sizes poolSizes;leaseCallers *LeaseCallers }
	type LeaseCallers struct{pool LeasePool}
	const compactionApplicationName="dispatch-compaction"
	func (p *Pool) separate(field **pgxpool.Pool,size int,name,app string,hook any) (*pgxpool.Pool,error) { return nil,nil }
	func (p *Pool) Compaction() (*pgxpool.Pool,error) { return p.separate(&p.compaction,p.sizes.Compaction,"document compaction",compactionApplicationName,nil) }
	func (p *Pool) Acquire(ctx any) (*pgxpool.Conn,error) { return nil,nil }
	func RegistryPoolSize() int32 { return 1 }
	type LeasePool struct{ pool *pgxpool.Pool }
	func (p *LeasePool) Acquire(ctx any) (*pgxpool.Conn,error) { return p.pool.Acquire(ctx) }
	func(p *Pool)openSeparateLocked(field **pgxpool.Pool,size int,name,app string,hook any)(*pgxpool.Pool,error){return nil,nil}
	func(p *Pool)Leases()(*LeaseCallers,error){
		if p.leaseCallers==nil{
			leases,err:=p.openSeparateLocked(&p.leases,p.sizes.Leases,"loop leases","",nil)
			if err!=nil{return nil,err}
			p.leaseCallers=&LeaseCallers{pool:LeasePool{pool:leases}}
		}
		return p.leaseCallers,nil
	}
	`, true)
	source := `package docs
	import "github.com/jackc/pgx/v5/pgxpool"
	import "github.com/sjawhar/envoy/internal/dispatch/store"
	type connectionSource interface{ Acquire(any) (*pgxpool.Conn,error) }
	type PgVersioned struct{}
	func (p *PgVersioned) holdRoom(ctx any, room string, wait bool, acquire func(any)(*pgxpool.Conn,error)) (*pgxpool.Conn,any,func(),error) {
		conn,err:=acquire(ctx)
		if err!=nil { return nil,ctx,nil,err }
		return conn,ctx,func(){},nil
	}
	func (p *PgVersioned) lockRoom(ctx any,room string,wait bool,source connectionSource,fn func(*pgxpool.Conn)error) error {
		conn,_,_,err:=p.holdRoom(ctx,room,wait,func(ctx any)(*pgxpool.Conn,error){
			conn,err:=source.Acquire(ctx)
			if err!=nil { return nil,err }
			return conn,nil
		})
		if err!=nil { return err }
		return fn(conn)
	}
	type wrapper struct{ connectionSource }
	func (w *wrapper) Acquire(ctx any)(*pgxpool.Conn,error) { return w.connectionSource.Acquire(ctx) }
	type reservedWrapper struct{ source connectionSource }
	func (w *reservedWrapper) Acquire(ctx any)(*pgxpool.Conn,error) { return w.source.Acquire(ctx) }
	type sharedWrapper struct{ source connectionSource }
	func (w *sharedWrapper) Acquire(ctx any)(*pgxpool.Conn,error) { return w.source.Acquire(ctx) }
	type changedWrapper struct{ source connectionSource }
	func (w *changedWrapper) Acquire(ctx any)(*pgxpool.Conn,error) { return w.source.Acquire(ctx) }
	type convertedHolder struct{ conn *pgxpool.Conn }
	type convertedShape struct{ conn *pgxpool.Conn }
	type invoker interface{ Send(connectionSource) }
	type indirectInvoker struct{}
	func (*indirectInvoker) Send(source connectionSource) { conn,_:=source.Acquire(nil);conn.Exec(nil,"method-value") }
	` + body
	for _, transform := range transforms {
		source = transform(source)
	}
	fixture.add(t, guardDispatch+"docs", source, true)
	fixture.add(t, guardServer, `package main`, true)
	fixture.modules.listed[guardServer] = listedPackage{Deps: []string{guardStore, guardDispatch + "docs"}}
	return makeWriteGuardGraph(newLockGraph(".", fixture.modules, map[string]string{}))
}

func TestRawSourceProofRejectsMixedAndUnreadRoots(t *testing.T) {
	s := rawSourcesFixture(t, `
	func Good(db *store.Pool) { pool,_:=db.Compaction();conn,_:=pool.Acquire(nil);conn.Exec(nil,"good") }
	func Shared(db *store.Pool) { conn,_:=db.Acquire(nil);conn.Exec(nil,"shared") }
	func Mixed(db *store.Pool,change bool) { pool,_:=db.Compaction();conn,_:=pool.Acquire(nil);if change { conn,_=db.Acquire(nil) };conn.Exec(nil,"mixed") }
	func Unread(conn *pgxpool.Conn) { conn.Exec(nil,"unread") }
	func cycle() *pgxpool.Conn { return cycle() }
	func Cyclic() { cycle().Exec(nil,"cycle") }
	type fieldOwner struct{ conn *pgxpool.Conn }
	func Reassigned(db *store.Pool) { pool,_:=db.Compaction();conn,_:=pool.Acquire(nil);box:=fieldOwner{conn:conn};box.conn,_=db.Acquire(nil);box.conn.Exec(nil,"field") }
	func SameBudget(db *store.Pool) { pool,_:=pgxpool.NewWithConfig(nil,store.RegistryPoolSize());conn,_:=pool.Acquire(nil);conn.Exec(nil,"budget") }
	func (p *PgVersioned) GoodCallback(db *store.Pool) { pool,_:=db.Compaction();p.lockRoom(nil,"",true,pool,func(conn *pgxpool.Conn)error{conn.Exec(nil,"callback-good");return nil}) }
	func (p *PgVersioned) SharedCallback(db *store.Pool) { p.lockRoom(nil,"",true,db,func(conn *pgxpool.Conn)error{conn.Exec(nil,"callback-shared");return nil}) }
	func Reserved(lease *store.LeasePool) { conn,_:=lease.Acquire(nil);conn.Exec(nil,"reserved") }
	func Wrapper(lease *store.LeasePool,db *store.Pool,shared bool) { var source connectionSource=lease;if shared { source=db };w:=wrapper{source};conn,_:=w.Acquire(nil);conn.Exec(nil,"wrapper") }
	func ReservedWrapper(lease *store.LeasePool) { w:=reservedWrapper{source:lease};conn,_:=w.Acquire(nil);conn.Exec(nil,"reserved-wrapper") }
	func SharedWrapper(db *store.Pool) { w:=sharedWrapper{source:db};conn,_:=w.Acquire(nil);conn.Exec(nil,"shared-wrapper") }
	func ChangedWrapper(lease *store.LeasePool,db *store.Pool) { w:=changedWrapper{source:lease};w.source=db;conn,_:=w.Acquire(nil);conn.Exec(nil,"changed-wrapper") }
	func MapConnection(db *store.Pool) { pool,_:=db.Compaction();conn,_:=pool.Acquire(nil);shared,_:=db.Acquire(nil);byName:=map[string]*pgxpool.Conn{"shared":shared};conn,_=byName["shared"];conn.Exec(nil,"map-connection") }
	func MapFactory(lease *store.LeasePool,db *store.Pool) { var source connectionSource=lease;byName:=map[string]connectionSource{"shared":db};source,_=byName["shared"];conn,_:=source.Acquire(nil);conn.Exec(nil,"map-factory") }
	func ReceiveConnection(db *store.Pool,ch <-chan *pgxpool.Conn) { pool,_:=db.Compaction();conn,_:=pool.Acquire(nil);conn,_=<-ch;conn.Exec(nil,"receive") }
	func AssertConnection(db *store.Pool,value any) { pool,_:=db.Compaction();conn,_:=pool.Acquire(nil);conn,_=value.(*pgxpool.Conn);conn.Exec(nil,"assert") }
	func ConvertedConnection(db *store.Pool) { pool,_:=db.Compaction();good,_:=pool.Acquire(nil);_=convertedHolder{conn:good};shared,_:=db.Acquire(nil);box:=convertedHolder(convertedShape{conn:shared});box.conn.Exec(nil,"converted") }
	func PointerConvertedConnection(db *store.Pool) { pool,_:=db.Compaction();good,_:=pool.Acquire(nil);_=convertedHolder{conn:good};shared,_:=db.Acquire(nil);box:=(*convertedHolder)(&convertedShape{conn:shared});box.conn.Exec(nil,"pointer-converted") }
	func ElementConnection(db *store.Pool) { pool,_:=db.Compaction();good,_:=pool.Acquire(nil);shared,_:=db.Acquire(nil);conns:=[]*pgxpool.Conn{good};copy(conns,[]*pgxpool.Conn{shared});conns[0].Exec(nil,"element") }
	func ElementFactory(lease *store.LeasePool,db *store.Pool) { sources:=[]connectionSource{lease};copy(sources,[]connectionSource{db});conn,_:=sources[0].Acquire(nil);conn.Exec(nil,"element-factory") }
	func KnownMethod(lease *store.LeasePool) { new(indirectInvoker).Send(lease) }
	func UnknownMethod(db *store.Pool) { var via invoker=new(indirectInvoker);send:=via.Send;send(db) }
	`)
	uses := s.rawUses(func(source moduleSource) bool { return source.importPath == guardDispatch+"docs" })
	for _, row := range []struct {
		name, source string
		want         bool
	}{
		{"Good", "document compaction", true},
		{"Shared", "", false},
		{"Mixed", "", false},
		{"Unread", "", false},
		{"Cyclic", "", false},
		{"Reassigned", "", false},
		{"SameBudget", "", false},
		{"PgVersioned.GoodCallback", "document compaction", true},
		{"PgVersioned.SharedCallback", "", false},
		{"Reserved", "loop leases", true},
		{"Wrapper", "", false},
		{"ReservedWrapper", "loop leases", true},
		{"SharedWrapper", "", false},
		{"ChangedWrapper", "", false},
		{"MapConnection", "", false},
		{"MapFactory", "", false},
		{"ReceiveConnection", "", false},
		{"AssertConnection", "", false},
		{"ConvertedConnection", "", false},
		{"PointerConvertedConnection", "", false},
		{"ElementConnection", "", false},
		{"ElementFactory", "", false},
		{"indirectInvoker.Send", "", false},
	} {
		fn := s.named["docs."+row.name]
		if fn == nil {
			t.Fatal("missing source fixture " + row.name)
		}
		found := false
		for _, use := range uses {
			if !use.direct || use.key.function != rawAuditFunction(fn.object) {
				continue
			}
			found = true
			source, proved := s.rawSource(use.receiver)
			if proved != row.want || proved && source != row.source {
				t.Errorf("%s source=%q proved=%t, want %q %t", row.name, source, proved, row.source, row.want)
			}
			reason := map[rawUseKey]rawUseReason{use.key: {count: 1, reason: "The copied compaction reason.", background: "document compaction"}}
			if !row.want && len(s.rawEntryAudit([]rawUse{use}, nil, reason)) == 0 {
				t.Errorf("copied reason admitted %s", row.name)
			}
		}
		if !found {
			t.Errorf("no direct send in %s", row.name)
		}
	}
	fn := s.named["docs.Good"]
	for _, call := range s.calls[fn] {
		if !guardMethod(s.called(call.Fun), guardPGX+"/pgxpool.Conn", "Exec") {
			continue
		}
		proof := rawSourceProof{s: s, active: map[any]bool{}, left: 0}
		if _, ok := proof.expression(s.callReceiver(call)); ok {
			t.Error("exhausted source proof succeeded")
		}
	}
}

func TestRawSourceProofReportsEveryRefusedSupplier(t *testing.T) {
	s := rawSourcesFixture(t, `
	func Run(source connectionSource) { conn,_:=source.Acquire(nil);conn.Exec(nil,"write") }
	func FirstUncalled(source connectionSource) { Run(source) }
	func SecondUncalled(source connectionSource) { Run(source) }
	func Called(lease *store.LeasePool) { Run(lease) }
	`)
	fn := s.named["docs.Run"]
	if fn == nil {
		t.Fatal("missing multi-failure fixture")
	}
	var found bool
	for _, use := range s.rawUses(func(source moduleSource) bool { return source.importPath == guardDispatch+"docs" }) {
		if !use.direct || use.key.function != rawAuditFunction(fn.object) {
			continue
		}
		found = true
		_, proved, cause := s.rawSourceDetails(use.receiver)
		if proved {
			t.Fatal("uncalled factory callers passed source proof")
		}
		for _, want := range []string{"docs.FirstUncalled", "docs.SecondUncalled"} {
			if !strings.Contains(cause, want) {
				t.Errorf("cause %q omitted refused supplier %s", cause, want)
			}
		}
	}
	if !found {
		t.Fatal("no direct send in multi-failure fixture")
	}
}
