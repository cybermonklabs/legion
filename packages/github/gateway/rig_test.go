package gateway_test

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/prometheus/client_golang/prometheus"
	"google.golang.org/api/option"

	"github.com/sjawhar/envoy/githubwire/callerid"
	"github.com/sjawhar/envoy/githubwire/gatewaywire"
	"github.com/sjawhar/legion/github/gateway"
	"github.com/sjawhar/legion/github/gateway/budget"
	"github.com/sjawhar/legion/github/gateway/immutable"
	"github.com/sjawhar/legion/github/gateway/schema"
	"github.com/sjawhar/legion/github/gateway/tokens"
	"github.com/sjawhar/legion/github/gateway/validators"
	"github.com/sjawhar/legion/github/internal/gcsdouble"
	"github.com/sjawhar/legion/github/internal/githubfake"
	"github.com/sjawhar/legion/github/internal/testissuer"
	"github.com/sjawhar/legion/github/internal/testpg/testdb"
)

// The rig's App, the audience its delegator's tokens carry, and its two installations: acme, which
// every grant of the tests is cut from, and other, an installation of another account.
const (
	appSource = "EXAMPLE_APP"
	audience  = "github-gateway"
	acmeID    = 171
	otherID   = 172
)

// acmePermissions are acme's installation's, and every permission a grant of all of them holds.
var acmePermissions = map[string]string{
	"actions": "read", "contents": "read", "issues": "read", "metadata": "read", "pull_requests": "read", "secrets": "read",
}

var template testdb.Template

func TestMain(m *testing.M) { os.Exit(template.Main("gateway", schema.Apply, m.Run)) }

// rig is one database, one bucket, one fake GitHub and one test issuer, and the gateway replicas a
// test starts on them.
type rig struct {
	t       *testing.T
	github  *githubfake.Server
	issuer  *testissuer.Issuer
	pool    *pgxpool.Pool
	gcs     *gcsdouble.Server
	clock   *clock
	gateway *replica
	client  *http.Client
}

// replica is one gateway Server on the rig's database, bucket and GitHub, served on a port of its
// own, and the registry its budget counts on.
type replica struct {
	url      string
	registry *prometheus.Registry
}

// clock is the clock the rig's tokens and its fake GitHub read, which a test moves forward to bring
// an installation token near its expiry.
type clock struct{ ahead atomic.Int64 }

func (c *clock) Now() time.Time            { return time.Now().Add(time.Duration(c.ahead.Load())) }
func (c *clock) Advance(by time.Duration) { c.ahead.Add(int64(by)) }

func newRig(t *testing.T) *rig {
	t.Helper()
	transport := &http.Transport{}
	t.Cleanup(transport.CloseIdleConnections)
	r := &rig{t: t, clock: &clock{}, client: &http.Client{Transport: transport, Timeout: time.Minute}}
	r.github = githubfake.Start(t)
	r.github.Now(r.clock.Now)
	r.github.SetInstallation(acmeID, "acme", acmePermissions)
	r.github.SetInstallation(otherID, "other", map[string]string{"contents": "read", "pull_requests": "read"})
	r.github.SetRepository("acme", "widgets", 1001, true)
	r.issuer = testissuer.Start(t)
	r.pool = testdb.Pool(t, template.Clone(t, "gateway"))
	r.gcs = gcsdouble.Start(t)
	r.gateway = r.replica(nil)
	return r
}

// replica starts another gateway on the rig, its Config first passed through edit when edit is not
// nil.
func (r *rig) replica(edit func(*gateway.Config)) *replica {
	r.t.Helper()
	ctx := context.Background()
	registry := prometheus.NewRegistry()
	quiet := slog.New(slog.DiscardHandler)
	counted := budget.New(registry, quiet, time.Now)
	upstream := &http.Transport{}
	r.t.Cleanup(upstream.CloseIdleConnections)
	held, err := tokens.New(ctx, tokens.Config{
		AppID: "1", Key: r.github.AppKey(), APIURL: r.github.URL(), HTTP: &http.Client{Transport: upstream, Timeout: time.Minute},
		Pool: r.pool, Seal: seal(r.t), Now: r.clock.Now, Budget: counted,
	})
	if err != nil {
		r.t.Fatalf("start the replica's tokens: %v", err)
	}
	bucket, err := immutable.NewGCS(ctx, "example-gateway-immutable", option.WithEndpoint(r.gcs.URL()+"/storage/v1/"), option.WithoutAuthentication())
	if err != nil {
		r.t.Fatalf("open the replica's bucket: %v", err)
	}
	verifier, err := callerid.NewVerifier(ctx, callerid.Config{Issuer: r.issuer.URL(), Audience: audience, Client: r.issuer.Client()})
	if err != nil {
		r.t.Fatalf("start the replica's verifier: %v", err)
	}
	cfg := gateway.Config{
		Tokens:     held,
		Validators: validators.New(r.pool, 64<<20),
		Immutable:  immutable.New(bucket, 64<<20),
		Budget:     counted,
		Verifiers:  callerid.Verifiers{verifier},
		Delegators: []gateway.Delegator{{Issuer: r.issuer.URL(), Namespace: "dispatch", ServiceAccount: "envoy-broker"}},
		AppSource:  appSource,
		APIURL:     r.github.URL(),
		Transport:  upstream,
		Pool:       r.pool,
		Log:        quiet,
	}
	if edit != nil {
		edit(&cfg)
	}
	server, err := gateway.New(cfg)
	if err != nil {
		r.t.Fatalf("start the replica: %v", err)
	}
	r.t.Cleanup(server.Close)
	served := httptest.NewServer(server.Handler())
	r.t.Cleanup(served.Close)
	return &replica{url: served.URL, registry: registry}
}

// seal is the AES-256-GCM key every replica of a rig seals its tokens with.
func seal(t *testing.T) cipher.AEAD {
	t.Helper()
	block, err := aes.NewCipher(bytes.Repeat([]byte{7}, 32))
	if err != nil {
		t.Fatal(err)
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		t.Fatal(err)
	}
	return aead
}

// grant is a delegation of acme for the grant named name, holding every permission acme's
// installation holds, scoped to repositories (none: every repository).
func grant(name string, repositories ...string) gatewaywire.Delegation {
	d := gatewaywire.Delegation{
		Grant: name, Enrollment: "enrollment-" + name, Profile: "GITHUB_READ", Source: appSource, Account: "acme",
		Permissions: map[string]string{},
	}
	for k, v := range acmePermissions {
		d.Permissions[k] = v
	}
	if len(repositories) > 0 {
		d.Repositories = repositories
	}
	return d
}

// answer is what the gateway answered one call.
type answer struct {
	status int
	header http.Header
	body   []byte
}

func (a answer) source() string  { return a.header.Get(gatewaywire.SourceHeader) }
func (a answer) refusal() string { return a.header.Get(gatewaywire.RefusalHeader) }

// call is one request to a gateway: method on path, with bearer as its credential and d, when not
// nil, as its delegation, and header beside them.
type call struct {
	method string
	path   string
	bearer string
	d      *gatewaywire.Delegation
	header http.Header
}

// delegator is a token of the rig's delegator, the broker's ServiceAccount.
func (r *rig) delegator() string { return r.issuer.Token(r.t, "dispatch", "envoy-broker", audience) }

// read is a GET of path from the rig's first replica by its delegator on behalf of d.
func (r *rig) read(d gatewaywire.Delegation, path string) answer {
	r.t.Helper()
	return r.send(r.gateway, call{method: http.MethodGet, path: path, bearer: r.delegator(), d: &d})
}

// send is exchange, failing the test on an error.
func (r *rig) send(to *replica, c call) answer {
	r.t.Helper()
	got, err := r.exchange(to, c)
	if err != nil {
		r.t.Fatal(err)
	}
	return got
}

// exchange sends c to a replica and reads its whole answer. It touches no testing.T, so a goroutine
// other than the test's may call it.
func (r *rig) exchange(to *replica, c call) (answer, error) {
	request, err := http.NewRequestWithContext(context.Background(), c.method, to.url+c.path, nil)
	if err != nil {
		return answer{}, err
	}
	request.Host = "api.github.com"
	for k, values := range c.header {
		request.Header[k] = values
	}
	if c.bearer != "" {
		request.Header.Set("Authorization", "Bearer "+c.bearer)
	}
	if c.d != nil {
		encoded, err := gatewaywire.Encode(*c.d)
		if err != nil {
			return answer{}, fmt.Errorf("encode the delegation: %w", err)
		}
		request.Header.Set(gatewaywire.DelegationHeader, encoded)
	}
	response, err := r.client.Do(request)
	if err != nil {
		return answer{}, fmt.Errorf("%s %s: %w", c.method, c.path, err)
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if err != nil {
		return answer{}, fmt.Errorf("read the answer to %s %s: %w", c.method, c.path, err)
	}
	return answer{status: response.StatusCode, header: response.Header, body: body}, nil
}

// callsTo is every request the fake GitHub received on the escaped path.
func (r *rig) callsTo(path string) []githubfake.Call {
	var out []githubfake.Call
	for _, c := range r.github.Calls() {
		if c.Path == path {
			out = append(out, c)
		}
	}
	return out
}

// installationOf is the installation of the fake's minted token whose Authorization text has the
// digest githubfake records, and whether that token was narrowed to repositories; 0 for none.
func (r *rig) installationOf(digest string) (int64, bool) {
	for _, minted := range r.github.Minted() {
		sum := sha256.Sum256([]byte("Bearer " + minted.Value))
		if hex.EncodeToString(sum[:]) == digest {
			return minted.Installation, minted.Repositories != nil
		}
	}
	return 0, false
}

// metric sums the series of the metric family name on registry whose labels hold every pair of
// labels.
func metric(t *testing.T, registry *prometheus.Registry, name string, labels map[string]string) float64 {
	t.Helper()
	families, err := registry.Gather()
	if err != nil {
		t.Fatalf("gather the replica's metrics: %v", err)
	}
	total := 0.0
	for _, family := range families {
		if family.GetName() != name {
			continue
		}
		for _, m := range family.GetMetric() {
			held := map[string]string{}
			for _, pair := range m.GetLabel() {
				held[pair.GetName()] = pair.GetValue()
			}
			matches := true
			for k, v := range labels {
				matches = matches && held[k] == v
			}
			if !matches {
				continue
			}
			switch {
			case m.GetCounter() != nil:
				total += m.GetCounter().GetValue()
			case m.GetGauge() != nil:
				total += m.GetGauge().GetValue()
			}
		}
	}
	return total
}

// waitBound bounds every wait of a test for something another goroutine does.
const waitBound = 30 * time.Second

// eventually polls ready every 10 ms until it is true or waitBound passes, and reports which.
func eventually(ready func() bool) bool {
	end := time.Now().Add(waitBound)
	for time.Now().Before(end) {
		if ready() {
			return true
		}
		time.Sleep(10 * time.Millisecond)
	}
	return ready()
}

// held is a route of the fake GitHub that holds each request until it is let go, then answers 200
// with body under the accepted permissions: the upstream request a burst merges into.
type held struct {
	calls   atomic.Int32
	entered chan struct{}
	release chan struct{}
	open    sync.Once
}

// hold serves pattern (a ServeMux pattern of the fake) as a held route, let go at the latest when
// the test ends.
func (r *rig) hold(pattern, accepted string, body []byte) *held {
	h := &held{entered: make(chan struct{}, 128), release: make(chan struct{})}
	r.github.Handle(pattern, func(w http.ResponseWriter, _ *http.Request) {
		h.calls.Add(1)
		h.entered <- struct{}{}
		select {
		case <-h.release:
		case <-time.After(waitBound):
		}
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.Header().Set("X-Accepted-GitHub-Permissions", accepted)
		w.Header().Set("ETag", `"`+base64.RawURLEncoding.EncodeToString(body)+`"`)
		_, _ = w.Write(body)
	})
	r.t.Cleanup(h.letGo)
	return h
}

func (h *held) letGo() { h.open.Do(func() { close(h.release) }) }

// waitEntered waits for the held route's next request, failing t when none comes within waitBound.
func (h *held) waitEntered(t *testing.T) {
	t.Helper()
	select {
	case <-h.entered:
	case <-time.After(waitBound):
		t.Fatalf("no request reached the held route within %s", waitBound)
	}
}

// requireSource fails t unless a is status with Legion-Source source.
func requireSource(t *testing.T, what string, a answer, status int, source gatewaywire.Source) {
	t.Helper()
	if a.status != status || a.source() != string(source) {
		t.Fatalf("%s = %d with Legion-Source %q (refusal %q, body %s), want %d from %q",
			what, a.status, a.source(), a.refusal(), strings.TrimSpace(string(a.body)), status, source)
	}
}

// requireRefusal fails t unless a is the gateway's refusal with code at status.
func requireRefusal(t *testing.T, what string, a answer, status int, code string) {
	t.Helper()
	if a.status != status || a.refusal() != code || !strings.Contains(string(a.body), `"code":"`+code+`"`) {
		t.Fatalf("%s = %d with refusal %q and body %s, want %d refusing %s in GitHub's error shape",
			what, a.status, a.refusal(), strings.TrimSpace(string(a.body)), status, code)
	}
}
