package holdrecordtest

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/bus/signedrecord"
	"github.com/sjawhar/envoy/internal/cipher/api"
	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/natscallout"
	"github.com/sjawhar/envoy/internal/cipher/natshold"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/holdrecord"
	"github.com/sjawhar/envoy/internal/ratelimit"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testpool"
)

const (
	OperatorAccount = "system:serviceaccount:envoy-operator:envoy-operator"
	OperatorToken   = "holdrecordtest-operator-token"
)

type Broker struct {
	URL        string
	Pool       *pgxpool.Pool
	SigningKey ed25519.PrivateKey
	VerifyKey  ed25519.PublicKey

	deps         api.Deps
	routes       atomic.Pointer[http.ServeMux]
	floor        atomic.Pointer[signedrecord.Floor]
	replica      atomic.Pointer[http.ServeMux]
	replicaFloor atomic.Pointer[signedrecord.Floor]
	onReplica    atomic.Bool
	hook         atomic.Pointer[func(http.ResponseWriter, *http.Request) bool]
	recordWrites atomic.Int64
}

// Tables are the tables that the hold's routes read and write. Each Broker has an empty copy of
// each, in a schema of its own in the one database that the binary's tests share.
var Tables = []string{"nats_cutover", "nats_hold", "nats_hold_log", "nats_hold_record_deletes", "nats_hold_records"}

var (
	shared  storetest.Shared
	schemas atomic.Int64
)

// Main runs a binary's tests and then drops the database that they shared.
func Main(m *testing.M) int {
	code := testwait.Run(m)
	if err := shared.Drop(); err != nil {
		fmt.Fprintf(os.Stderr, "holdrecordtest: %v\n", err)
		return max(code, 1)
	}
	return code
}

// Template answers a pool on the tables that every Broker's are copies of.
func Template(t testing.TB) *pgxpool.Pool {
	t.Helper()
	pool, err := testpool.NewPool(context.Background(), shared.URL(t, storetest.Schema))
	if err != nil {
		t.Fatalf("holdrecordtest: open the template's schema: %v", err)
	}
	t.Cleanup(pool.Close)
	return pool
}

func schemaStatement(schema string) string {
	statement := "create schema " + schema
	for _, table := range Tables {
		statement += "; create table " + schema + "." + table + " (like " + storetest.Schema + "." + table + " including all)"
	}
	return statement
}

func Start(t testing.TB) *Broker {
	t.Helper()
	schema := fmt.Sprintf("hold_%d", schemas.Add(1))
	pool, err := testpool.NewPool(context.Background(), shared.URL(t, schema))
	if err != nil {
		t.Fatalf("holdrecordtest: open the test schema: %v", err)
	}
	t.Cleanup(pool.Close)
	began := time.Now()
	if _, err := pool.Exec(context.Background(), schemaStatement(schema)); err != nil {
		t.Fatalf("holdrecordtest: make the test schema: %v", err)
	}
	testdb.Cost("create schema", schema, began, "")
	pub, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("holdrecordtest: generate the hold signing key: %v", err)
	}
	b := &Broker{Pool: pool, SigningKey: key, VerifyKey: pub, deps: api.Deps{
		AccountLimit: &ratelimit.Limit{Every: time.Microsecond, Burst: 1 << 20},
		NATSHold: api.NATSHold{
			Pool:            pool,
			Schema:          schema,
			Keys:            []ed25519.PublicKey{pub},
			OperatorToken:   verifyOperatorToken,
			OperatorAccount: operatorAccount(),
		},
	}}
	b.Restart()
	b.RestartSecond()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.Method == http.MethodPut && req.URL.Path == "/v1/nats-hold/records" {
			b.recordWrites.Add(1)
		}
		if hook := b.hook.Load(); hook != nil && (*hook)(w, req) {
			return
		}
		if b.onReplica.Load() {
			b.replica.Load().ServeHTTP(w, req)
			return
		}
		b.routes.Load().ServeHTTP(w, req)
	}))
	t.Cleanup(srv.Close)
	b.URL = srv.URL
	return b
}

func (b *Broker) Restart() {
	floor := &signedrecord.Floor{}
	mux := http.NewServeMux()
	api.Register(mux, b.depsWith(floor))
	b.floor.Store(floor)
	b.routes.Store(mux)
}

func (b *Broker) RestartListing(keys ...ed25519.PublicKey) {
	b.deps.NATSHold.Keys = append([]ed25519.PublicKey{b.VerifyKey}, keys...)
	b.Restart()
}

func (b *Broker) RestartSecond() {
	floor := &signedrecord.Floor{}
	mux := http.NewServeMux()
	api.Register(mux, b.depsWith(floor))
	b.replicaFloor.Store(floor)
	b.replica.Store(mux)
}

func (b *Broker) depsWith(floor *signedrecord.Floor) api.Deps {
	deps := b.deps
	deps.NATSHold.RowFloor = floor
	return deps
}

func (b *Broker) UseReplica(on bool) { b.onReplica.Store(on) }

func (b *Broker) HoldView(second bool) *natscallout.HoldView {
	floor := b.floor.Load()
	if second {
		floor = b.replicaFloor.Load()
	}
	pool, schema := b.Pool, b.deps.NATSHold.Schema
	read := func(ctx context.Context) (natshold.Reading, bool, error) { return natshold.Read(ctx, pool, schema) }
	return natscallout.NewHoldView(read, []ed25519.PublicKey{b.VerifyKey}, floor, nil)
}

func verifyOperatorToken(_ context.Context, raw string) (identity.Caller, error) {
	if raw != OperatorToken {
		return identity.Caller{}, errors.New("holdrecordtest: not the operator's token")
	}
	now := time.Now()
	return identity.Caller{Account: operatorAccount(), IssuedAt: now, Expiry: now.Add(10 * time.Minute)}, nil
}

func operatorAccount() identity.Account {
	account, err := config.ParseAccount(config.NATSServicesVariable, OperatorAccount, OperatorAccount)
	if err != nil {
		panic("holdrecordtest: the operator account " + OperatorAccount + ": " + err.Error())
	}
	return account
}

func (b *Broker) Config() holdrecord.Config {
	return holdrecord.Config{
		BrokerURL:  b.URL,
		Token:      func(context.Context) (string, error) { return OperatorToken, nil },
		SigningKey: b.SigningKey,
		VerifyKeys: []ed25519.PublicKey{b.VerifyKey},
	}
}

func (b *Broker) Client(t testing.TB) *holdrecord.Client {
	t.Helper()
	c, err := holdrecord.New(b.Config())
	if err != nil {
		t.Fatalf("holdrecordtest: %v", err)
	}
	return c
}

func (b *Broker) Intercept(hook func(http.ResponseWriter, *http.Request) bool) {
	if hook == nil {
		b.hook.Store(nil)
		return
	}
	b.hook.Store(&hook)
}

func (b *Broker) Routes() http.Handler { return b.routes.Load() }

func (b *Broker) RecordWrites() int64 { return b.recordWrites.Load() }
