package testnatscallout

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nkeys"

	"github.com/sjawhar/envoy/internal/bus/signedrecord"
	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/identity"
	identityboot "github.com/sjawhar/envoy/internal/cipher/identity/boot"
	"github.com/sjawhar/envoy/internal/cipher/natscallout"
	"github.com/sjawhar/envoy/internal/cipher/natshold"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testnats/calloutinventory"
	"github.com/sjawhar/envoy/natsgrant"
)

type Verifier func(ctx context.Context, raw string) (account string, google bool, issued, expiry time.Time, err error)

const (
	kubernetesAccountKind identity.Kind = "kubernetes"
	googleAccountKind     identity.Kind = "google"
)

// What StartDeciding's decide takes and answers.
type (
	Deps     = natscallout.Deps
	Service  = config.NATSService
	Request  = natscallout.Request
	Decision = natscallout.Decision
)

// Decide is the decision of the hub that Start makes.
func Decide(ctx context.Context, deps Deps, services []Service, request Request) (Decision, error) {
	return natscallout.Decide(ctx, deps, services, request)
}

// What StartDeciding's decide takes and answers.
type (
	Deps     = natscallout.Deps
	Service  = config.NATSService
	Request  = natscallout.Request
	Decision = natscallout.Decision
)

// Decide is the decision of the hub that Start makes.
func Decide(ctx context.Context, deps Deps, services []Service, request Request) (Decision, error) {
	return natscallout.Decide(ctx, deps, services, request)
}

// What StartDeciding's decide takes and answers.
type (
	Deps     = natscallout.Deps
	Service  = config.NATSService
	Request  = natscallout.Request
	Decision = natscallout.Decision
)

// Decide is the decision of the hub that Start makes.
func Decide(ctx context.Context, deps Deps, services []Service, request Request) (Decision, error) {
	return natscallout.Decide(ctx, deps, services, request)
}

// What StartDeciding's decide takes and answers.
type (
	Deps     = natscallout.Deps
	Service  = config.NATSService
	Request  = natscallout.Request
	Decision = natscallout.Decision
)

// Decide is the decision of the hub that Start makes.
func Decide(ctx context.Context, deps Deps, services []Service, request Request) (Decision, error) {
	return natscallout.Decide(ctx, deps, services, request)
}

// What StartDeciding's decide takes and answers.
type (
	Deps     = natscallout.Deps
	Service  = config.NATSService
	Request  = natscallout.Request
	Decision = natscallout.Decision
)

// Decide is the decision of the hub that Start makes.
func Decide(ctx context.Context, deps Deps, services []Service, request Request) (Decision, error) {
	return natscallout.Decide(ctx, deps, services, request)
}

type Hub struct {
	url                  string
	server               *testnats.Server
	adminKey, serviceKey string
	adminSign            nats.SignatureHandler
	adminSeedFile        string
	log                  *logtest.Buffer
	registry             *metrics.Registry
	settings             natscallout.Settings
	deps                 natscallout.Deps
	decide               natscallout.DecideFunc

	mu      sync.Mutex
	service *natscallout.Service
	tokens  []string
}

func Start(t testing.TB, services string, verify Verifier, options ...Option) *Hub {
	t.Helper()
	return StartDeciding(t, services, verify, natscallout.Decide, options...)
}

// StartDeciding is Start for a hub whose auth service decides with decide.
func StartDeciding(t testing.TB, services string, verify Verifier, decide natscallout.DecideFunc, options ...Option) *Hub {
	t.Helper()
	if verify == nil {
		t.Fatal("testnatscallout: a hub verifies each service token with the test's Verifier, and Start was given none")
	}
	listed, err := config.ParseNATSServices(services, identityboot.Settings{})
	if err != nil {
		t.Fatalf("testnatscallout: read the services the hub lists: %v", err)
	}
	keys := testnats.NewCalloutKeys(t)
	adminSeed, adminKey := testnats.User(t)
	admin, err := nkeys.FromSeed([]byte(adminSeed))
	if err != nil {
		t.Fatalf("testnatscallout: read the admin's seed: %v", err)
	}
	everything := []string{">"}
	server, url := testnats.StartWithCalloutServer(t, keys,
		testnats.StaticUser{NKey: adminKey, Publish: everything, Subscribe: everything})
	dir := t.TempDir()
	write := func(name, seed string) string {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(seed), 0o600); err != nil {
			t.Fatalf("testnatscallout: write the auth service's %s: %v", name, err)
		}
		return path
	}
	log := &logtest.Buffer{}
	registry := metrics.New()
	h := &Hub{
		url: url, server: server,
		adminKey: adminKey, serviceKey: keys.ServicePublic, adminSign: admin.Sign, adminSeedFile: write("admin.seed", adminSeed),
		log: log, registry: registry, decide: decide,
		settings: natscallout.Settings{
			URLs:     []string{url},
			SeedFile: write("service.seed", keys.ServiceSeed), IssuerSeedFile: write("issuer.seed", keys.IssuerSeed),
			XKeySeedFile: write("xkey.seed", keys.XKeySeed), Services: listed,
		},
	}
	h.deps = natscallout.Deps{
		ServiceToken: func(ctx context.Context, raw string) (identity.Caller, error) {
			h.mu.Lock()
			h.tokens = append(h.tokens, raw)
			h.mu.Unlock()
			account, google, issued, expiry, err := verify(ctx, raw)
			if err != nil {
				return identity.Caller{}, err
			}
			kind := kubernetesAccountKind
			if google {
				kind = googleAccountKind
			}
			return identity.Caller{Account: identity.Account{Kind: kind, Address: account}, IssuedAt: issued, Expiry: expiry}, nil
		},
		Log:     slog.New(slog.NewTextHandler(log, nil)),
		Metrics: natscallout.NewMetrics(registry),
	}
	for _, option := range options {
		option(t, &h.deps)
	}
	h.settings.Protected, err = calloutinventory.Of(listed, h.deps.DaemonProjects)
	if err != nil {
		t.Fatalf("testnatscallout: read the protected-consumer inventory: %v", err)
	}
	h.StartService(t)
	return h
}

type Option func(testing.TB, *natscallout.Deps)

// WithoutSubscription leaves subject out of each grant, as an auth service of a release before that
// right does.
func WithoutSubscription(subject string) natscallout.DecideFunc {
	return func(ctx context.Context, deps natscallout.Deps, services []config.NATSService, request natscallout.Request) (natscallout.Decision, error) {
		decision, err := natscallout.Decide(ctx, deps, services, request)
		decision.Grant.Subscribe = slices.DeleteFunc(slices.Clone(decision.Grant.Subscribe), func(granted string) bool {
			granted, _, _ = strings.Cut(granted, " ")
			return granted == subject
		})
		return decision, err
	}
}

func DaemonProjects(account string, projects ...string) Option {
	return func(_ testing.TB, deps *natscallout.Deps) {
		others := deps.DaemonProjects
		deps.DaemonProjects = func(caller, provider string) ([]string, bool) {
			if caller == account {
				return slices.Clone(projects), true
			}
			if others == nil {
				return nil, false
			}
			return others(caller, provider)
		}
	}
}

func Held() Option {
	return func(t testing.TB, deps *natscallout.Deps) {
		t.Helper()
		public, private, err := ed25519.GenerateKey(rand.Reader)
		if err != nil {
			t.Fatalf("testnatscallout: make the hold row's signing key: %v", err)
		}
		signedAt := time.Now().UTC().Truncate(time.Microsecond)
		held := string(natsgrant.OperatorPhaseHeld)
		sig, err := signedrecord.Sign(private, signedrecord.HoldRow(1, held, "hold-1", signedAt))
		if err != nil {
			t.Fatalf("testnatscallout: sign the hold row: %v", err)
		}
		row := natshold.Reading{Gen: 1, Phase: held, HoldID: "hold-1", SignedAt: signedAt, Sig: sig}
		read := func(context.Context) (natshold.Reading, bool, error) { return row, true, nil }
		deps.Hold = natscallout.NewHoldView(read, []ed25519.PublicKey{public}, nil, nil)
	}
}

func (h *Hub) URL() string { return h.url }

func (h *Hub) Admin(t testing.TB, options ...nats.Option) *nats.Conn {
	t.Helper()
	conn, err := nats.Connect(h.url, append([]nats.Option{nats.Nkey(h.adminKey, h.adminSign), nats.Name(adminName),
		nats.Timeout(adminConnectTimeout), nats.MaxReconnects(-1), nats.ReconnectWait(adminReconnectWait)}, options...)...)
	if err != nil {
		t.Fatalf("testnatscallout: connect to the hub at %s as its admin: %v", h.url, err)
	}
	t.Cleanup(conn.Close)
	return conn
}

const adminName = "testnatscallout admin"

const (
	adminConnectTimeout = 10 * time.Second
	adminReconnectWait  = 100 * time.Millisecond
)

// AdminSeedFile names the file of the admin's seed, for a program that a test starts on the hub.
func (h *Hub) AdminSeedFile() string { return h.adminSeedFile }

func (h *Hub) StaticKeys() []string { return []string{h.adminKey, h.serviceKey} }

func (h *Hub) StopServer(t testing.TB) {
	t.Helper()
	h.server.Stop(t)
}

func (h *Hub) StartServer(t testing.TB) {
	t.Helper()
	h.server.Start(t)
	h.mu.Lock()
	service := h.service
	h.mu.Unlock()
	if service != nil {
		h.awaitReady(t, service)
	}
}

func (h *Hub) MonitorURL() string { return h.server.MonitorURL() }

func (h *Hub) ServerLog() string { return h.server.Log() }

func (h *Hub) StopService() {
	h.mu.Lock()
	service := h.service
	h.service = nil
	h.mu.Unlock()
	if service != nil {
		service.Close()
	}
}

func (h *Hub) StartService(t testing.TB) {
	t.Helper()
	h.mu.Lock()
	running := h.service != nil
	h.mu.Unlock()
	if running {
		t.Fatal("testnatscallout: start the hub's auth service while it runs")
	}
	service, err := natscallout.StartDeciding(t.Context(), h.settings, h.deps, h.decide)
	if err != nil {
		t.Fatalf("testnatscallout: start the auth service: %v", err)
	}
	t.Cleanup(service.Close)
	h.awaitReady(t, service)
	h.mu.Lock()
	h.service = service
	h.mu.Unlock()
}

func (h *Hub) awaitReady(t testing.TB, service *natscallout.Service) {
	t.Helper()
	if err := service.Ready(testnats.Context(t)); err != nil {
		t.Fatalf("testnatscallout: wait for the auth service to subscribe at the hub at %s: %v", h.url, err)
	}
}

func (h *Hub) ServiceLog() string { return h.log.String() }

func (h *Hub) Tokens() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.tokens)
}

func (h *Hub) Refused(t testing.TB, label string) int {
	t.Helper()
	total := 0
	for line := range strings.SplitSeq(string(h.registry.Text("broker_nats_callout_decisions_total")), "\n") {
		if !strings.HasPrefix(line, "broker_nats_callout_decisions_total{") || !strings.Contains(line, `outcome="refused",reason="`+label+`"}`) {
			continue
		}
		n, err := strconv.Atoi(line[strings.LastIndex(line, " ")+1:])
		if err != nil {
			t.Errorf("testnatscallout: a decision counter line %q: %v", line, err)
			continue
		}
		total += n
	}
	return total
}
