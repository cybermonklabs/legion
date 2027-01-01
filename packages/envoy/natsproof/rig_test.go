package natsproof_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/natscensus"
	"github.com/cybermonklabs/legion/packages/envoy/natsgrant"
	"github.com/cybermonklabs/legion/packages/envoy/natslayout"
	"github.com/cybermonklabs/legion/packages/envoy/natsproof"
)

const configMap = "example-config"

var declaredStore = natscensus.Store{Name: "EXAMPLE_KEPT", Subjects: []string{"example-kept.>"}}

const exampleAccounts = `  EXAMPLE_A {
    exports: [
      {"accounts": ["EXAMPLE_B"], "service": "example.project-7.one"}
      {"accounts": ["EXAMPLE_B"], "service": "example.project-7.two"}
      {"accounts": ["EXAMPLE_B"], "stream": "_INBOX.example-reply.machine-9.>"}
      {"accounts": ["EXAMPLE_B"], "service": "example.project-7.open"}
    ]
    mappings: {"example.project-7.old": "example.project-7.new", "example.split.*": [{"destination": "example.project-7.left.$1", "weight": 30}, {"destination": "example.project-7.right.$1", "weight": 20}]}
  }
  EXAMPLE_B {
    jetstream: enabled
    imports: [
      {"service": {"account": "EXAMPLE_A", "subject": "example.project-7.one"}}
      {"stream": {"account": "EXAMPLE_A", "subject": "_INBOX.example-reply.machine-9.>"}}
    ]
  }
  EXAMPLE_C {}
`

const linkAccount = `  HUB_LINK {
    exports: [
      {"service": "$JS.OLD.API.CONSUMER.CREATE.EXAMPLE", "accounts": ["JETSTREAM"]}
      {"service": "$JS.OLD.API.CONSUMER.DELETE.EXAMPLE.*", "accounts": ["JETSTREAM"]}
      {"service": "$JS.FC.EXAMPLE.*.*", "accounts": ["JETSTREAM"]}
      {"stream": "MIRROR.EXAMPLE.>", "accounts": ["JETSTREAM"]}
    ]
  }
`

const linkImports = `
      {"service": {"account": "HUB_LINK", "subject": "$JS.OLD.API.CONSUMER.CREATE.EXAMPLE"}}
      {"service": {"account": "HUB_LINK", "subject": "$JS.OLD.API.CONSUMER.DELETE.EXAMPLE.*"}}
      {"service": {"account": "HUB_LINK", "subject": "$JS.FC.EXAMPLE.*.*"}}
      {"stream": {"account": "HUB_LINK", "subject": "MIRROR.EXAMPLE.>"}}
    ]
`

var tokensOfCrossings = []string{"project-7", "machine-9", "_INBOX", "example-reply"}

func requireNoCrossing(t *testing.T, text string) {
	t.Helper()
	for _, token := range tokensOfCrossings {
		require.NotContains(t, text, token)
	}
}

func replacedOnce(t *testing.T, text, from, to string) string {
	t.Helper()
	require.Equal(t, 1, strings.Count(text, from), "%q stands once in the file", from)
	return strings.Replace(text, from, to, 1)
}

func golden(t *testing.T, name string) string {
	t.Helper()
	text, err := os.ReadFile(filepath.Join("..", "infra", "core", "testdata", name))
	require.NoError(t, err)
	return string(text)
}

func named(t *testing.T, name, text string) []byte {
	t.Helper()
	file, err := natslayout.WithFileEntry(name, []byte(text))
	require.NoError(t, err)
	return file
}

func openText(t *testing.T) string {
	t.Helper()
	return replacedOnce(t, golden(t, "authorization-first-hold.golden"), "accounts {\n", "accounts {\n"+exampleAccounts) +
		`mappings: {"example.project-7.global": "example.project-7.moved"}` + "\n"
}

func closedText(t *testing.T, open string) string {
	t.Helper()
	text := replacedOnce(t, open, `server_tags: ["`, `server_tags: ["closed", "`)
	text = replacedOnce(t, text, "accounts {\n", "accounts {\n"+linkAccount)
	return replacedOnce(t, text, "  JETSTREAM {\n    jetstream: enabled\n", "  JETSTREAM {\n    jetstream: enabled\n    imports: ["+linkImports)
}

type proofs struct {
	mu      sync.Mutex
	version int
	data    map[string]string
	refused error
	written int
	proving func()
}

func (p *proofs) object() natsproof.ConfigMap {
	return natsproof.ConfigMap{Version: strconv.Itoa(p.version), Data: maps.Clone(p.data)}
}

func (p *proofs) Get(context.Context) (natsproof.ConfigMap, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.object(), nil
}

// Update keeps the version where it changes nothing, as Kubernetes does.
func (p *proofs) Update(_ context.Context, object natsproof.ConfigMap) (natsproof.ConfigMap, error) {
	_, proved := object.Data[natsproof.LayoutKey]
	if before := p.proving; proved && before != nil {
		p.proving = nil
		before()
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.refused != nil {
		return natsproof.ConfigMap{}, p.refused
	}
	if object.Version != strconv.Itoa(p.version) {
		return natsproof.ConfigMap{}, errors.New("the object has been modified")
	}
	if proved {
		p.written++
	}
	if !maps.Equal(object.Data, p.data) {
		p.version++
		p.data = maps.Clone(object.Data)
	}
	return p.object(), nil
}

func (p *proofs) proof(t *testing.T) (digest string, ok bool) {
	t.Helper()
	object, err := p.Get(t.Context())
	require.NoError(t, err)
	digest, ok = object.Data[natsproof.LayoutKey]
	return digest, ok
}

type rig struct {
	cluster          *testnats.Cluster
	censusKey, ready string
	readySeed        string
	census           *nats.Conn
	servers          []string
	file             []byte
	proofs           *proofs
}

func startRig(t *testing.T, text string) *rig {
	t.Helper()
	censusSeed, census := testnats.User(t)
	readySeed, ready := testnats.User(t)
	r := &rig{censusKey: census, ready: ready, readySeed: readySeed, servers: []string{"n1", "n2", "n3"}, proofs: &proofs{data: map[string]string{"other": "kept"}}}
	r.file = named(t, configMap, r.withUsers(t, text))
	r.cluster = testnats.StartClusterConfigWithSeed(t, 3, string(r.file), readySeed)
	r.census = r.connect(t, censusSeed, nats.CustomInboxPrefix(natsgrant.HoldCensusInbox))
	return r
}

func (r *rig) connect(t *testing.T, seed string, options ...nats.Option) *nats.Conn {
	t.Helper()
	conn, err := nats.Connect(r.cluster.Servers[0].URL(), append(options, testnats.SeedOption(t, seed),
		nats.MaxReconnects(-1), nats.ReconnectWait(20*time.Millisecond), nats.Timeout(10*time.Second))...)
	require.NoError(t, err)
	t.Cleanup(conn.Close)
	return conn
}

func list(subjects []string) string {
	quoted := make([]string, len(subjects))
	for i, subject := range subjects {
		quoted[i] = strconv.Quote(subject)
	}
	return "[" + strings.Join(quoted, ", ") + "]"
}

func (r *rig) withUsers(t *testing.T, text string) string {
	t.Helper()
	grant := natsgrant.HoldCensus()
	require.Empty(t, grant.PublishDeny)
	require.Empty(t, grant.SubscribeDeny)
	permissions := fmt.Sprintf(`{"publish": {"allow": %s}, "subscribe": {"allow": %s}}`, list(grant.Publish), list(grant.Subscribe))
	text = replacedOnce(t, text, "accounts {\n", fmt.Sprintf("accounts {\n  \"$SYS\" {\n    users: [\n      {\"nkey\": %q, \"permissions\": %s}\n    ]\n  }\n", r.censusKey, permissions))
	text = replacedOnce(t, text, "  JETSTREAM {\n", fmt.Sprintf("  JETSTREAM {\n    users: [\n      {\"nkey\": %q}\n    ]\n", r.ready))
	return replacedOnce(t, text, "auth_users: [", fmt.Sprintf("auth_users: [%q, %q, ", r.censusKey, r.ready))
}

func (r *rig) give(t *testing.T, server int, file []byte) {
	t.Helper()
	require.NoError(t, r.cluster.ReloadMember(t, server, string(file)))
}

func (r *rig) giveAll(t *testing.T, file []byte) {
	t.Helper()
	for i := range r.servers {
		r.give(t, i, file)
	}
}

func (r *rig) read(ctx context.Context) ([]natscensus.ServerAccounts, error) {
	for wait := 150 * time.Millisecond; ; wait *= 2 {
		read, err := natscensus.ReadAccounts(ctx, r.census, natscensus.Options{Servers: r.servers, Wait: wait})
		if !errors.Is(err, natscensus.ErrServerSilent) || wait > time.Second {
			return read, err
		}
	}
}

func (r *rig) readAround(ctx context.Context, act func()) ([]natscensus.ServerAccounts, error) {
	read, err := r.read(ctx)
	if err != nil {
		return nil, err
	}
	act()
	after, err := r.read(ctx)
	if err != nil {
		return after, err
	}
	for i := range after {
		read[i].After = after[i].After
	}
	return read, nil
}

func (r *rig) hub() natsproof.Hub {
	return natsproof.WithoutPause(natsproof.Hub{
		Servers: r.servers,
		File:    func(context.Context) ([]byte, error) { return bytes.Clone(r.file), nil },
		Read:    r.read,
		Proofs:  r.proofs,
	})
}

func (r *rig) look(stores ...natscensus.Store) natsproof.Look {
	if len(stores) == 0 {
		stores = []natscensus.Store{declaredStore}
	}
	return natsproof.Look{Stores: stores, Read: func(ctx context.Context) ([]natscensus.JSZ, error) {
		servers := make([]natscensus.MonitoredServer, len(r.servers))
		for i, name := range r.servers {
			servers[i] = natscensus.MonitoredServer{Name: name, URL: r.cluster.Servers[i].MonitorURL()}
		}
		return natscensus.ReadMonitoredStores(ctx, servers, 0)
	}}
}

func (r *rig) requireProved(t *testing.T) {
	t.Helper()
	before := r.proofs.written
	digest, err := natsproof.Prove(testwait.Context(t), r.hub(), r.look())
	require.NoError(t, err)
	require.Equal(t, before+1, r.proofs.written, "the writes that set the key")
	want, err := natslayout.DeclaredGraphDigestOf(r.file)
	require.NoError(t, err)
	require.Equal(t, want, digest)
	proof, _ := r.proofs.proof(t)
	require.Equal(t, want, proof)
	require.Equal(t, "kept", r.proofs.data["other"])
}

func (r *rig) requireRefused(t *testing.T, hub natsproof.Hub, differs bool) string {
	t.Helper()
	r.proofs.put(t, "an old proof")
	digest, err := natsproof.Prove(testwait.Context(t), hub, r.look())
	return r.proofs.requireNone(t, digest, err, differs)
}

func (p *proofs) requireNone(t *testing.T, digest string, err error, differs bool) string {
	t.Helper()
	require.Error(t, err)
	require.Empty(t, digest)
	require.Equal(t, differs, errors.Is(err, natsproof.ErrDiffers), "%v", err)
	require.True(t, differs || strings.Contains(err.Error(), "could not compare"), "%v", err)
	requireNoCrossing(t, err.Error())
	_, ok := p.proof(t)
	require.False(t, ok, "a proof stands after a failure")
	require.Equal(t, "kept", p.data["other"])
	return err.Error()
}

func (r *rig) requireRefusedInTime(t *testing.T, hub natsproof.Hub, differs bool) string {
	t.Helper()
	r.proofs.put(t, "an old proof")
	ctx, end := context.WithCancel(testwait.Context(t))
	defer end()
	read, reads := hub.Read, 0
	hub.Read = func(ctx context.Context) ([]natscensus.ServerAccounts, error) {
		if reads++; reads > 2 {
			end()
			return nil, ctx.Err()
		}
		return read(ctx)
	}
	digest, err := natsproof.Prove(ctx, hub, r.look())
	refused := r.proofs.requireNone(t, digest, err, differs)
	require.Equal(t, 3, reads)
	return refused
}

func (p *proofs) put(t *testing.T, digest string) {
	t.Helper()
	object, err := p.Get(t.Context())
	require.NoError(t, err)
	object.Data[natsproof.LayoutKey] = digest
	_, err = p.Update(t.Context(), object)
	require.NoError(t, err)
}
