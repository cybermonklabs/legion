package holdrecordtest

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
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

	deps          api.Deps
	routes        atomic.Pointer[http.ServeMux]
	floors        atomic.Pointer[floors]
	replica       atomic.Pointer[http.ServeMux]
	replicaFloors atomic.Pointer[floors]
	onReplica     atomic.Bool
	hook          atomic.Pointer[func(http.ResponseWriter, *http.Request) bool]
	recordWrites  atomic.Int64
}

// floors are one broker process's floors of the hold row and of the retirement window, which its
// routes and its hold view share.
type floors struct{ row, window signedrecord.Floor }

func Start(t testing.TB) *Broker {
	t.Helper()
	dsn := storetest.URL(t)
	parsed, err := url.Parse(dsn)
	if err != nil {
		t.Fatal("holdrecordtest: the test schema's DSN does not parse")
	}
	pool, err := testpool.NewPool(context.Background(), dsn)
	if err != nil {
		t.Fatalf("holdrecordtest: open the test schema: %v", err)
	}
	t.Cleanup(pool.Close)
	pub, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("holdrecordtest: generate the hold signing key: %v", err)
	}
	b := &Broker{Pool: pool, SigningKey: key, VerifyKey: pub, deps: api.Deps{
		AccountLimit: &ratelimit.Limit{Every: time.Microsecond, Burst: 1 << 20},
		NATSHold: api.NATSHold{
			Pool:            pool,
			Schema:          parsed.Query().Get("search_path"),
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
	floors := &floors{}
	mux := http.NewServeMux()
	api.Register(mux, b.depsWith(floors))
	b.floors.Store(floors)
	b.routes.Store(mux)
}

func (b *Broker) RestartListing(keys ...ed25519.PublicKey) {
	b.deps.NATSHold.Keys = append([]ed25519.PublicKey{b.VerifyKey}, keys...)
	b.Restart()
}

func (b *Broker) RestartSecond() {
	floors := &floors{}
	mux := http.NewServeMux()
	api.Register(mux, b.depsWith(floors))
	b.replicaFloors.Store(floors)
	b.replica.Store(mux)
}

func (b *Broker) depsWith(floors *floors) api.Deps {
	deps := b.deps
	deps.NATSHold.RowFloor, deps.NATSHold.WindowFloor = &floors.row, &floors.window
	return deps
}

func (b *Broker) UseReplica(on bool) { b.onReplica.Store(on) }

func (b *Broker) HoldView(second bool) *natscallout.HoldView {
	floors := b.floors.Load()
	if second {
		floors = b.replicaFloors.Load()
	}
	pool, schema := b.Pool, b.deps.NATSHold.Schema
	read := func(ctx context.Context) (natshold.Reading, bool, error) { return natshold.Read(ctx, pool, schema) }
	return natscallout.NewHoldView(read, []ed25519.PublicKey{b.VerifyKey}, &floors.row, nil).
		WithWindow(func(ctx context.Context) (natshold.WindowReading, bool, error) {
			return natshold.ReadWindow(ctx, pool, schema)
		}, &floors.window)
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
