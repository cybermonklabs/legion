package main

import (
	"bufio"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptrace"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gorilla/websocket"
	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/placeholder"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/policy"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/proxyrules/proxyrulestest"
)

// airlockRows is every row airlock mode reports.
var airlockRows = []string{
	"airlock.mint.approved-creation",
	"airlock.mint.approved-release",
	"airlock.mint.automatic-one-mint",
	"airlock.mint.concurrent-first-use",
	"airlock.mint.new-generation",
	"airlock.ws.open-both",
	"airlock.ws.revoked-closes",
	"airlock.ws.other-stays",
	"airlock.ws.delayed-read-closes",
	"airlock.ws.failed-read-next-closes",
	"airlock.protocols.both-versions",
	"airlock.evict.http1",
	"airlock.evict.http2",
	"airlock.evict.unknown-placeholder",
	"airlock.outside-profile.refused",
	"airlock.etag.grant-isolation",
	"airlock.etag.repeats",
}

// The airlock's hosts and what each serves: the GitHub API host, behind the github kind, whose
// conditional GETs the proxy caches and counts, and the socket host, behind a kind that allows
// GET under /v1/ and swaps a stored value into Authorization.
const (
	githubHost      = "api.github.test"
	socketHost      = "socket.revocation.test"
	socketPath      = "/v1/socket"
	etagPath        = "/repos/acme-org/widgets"
	mintPath        = "/repos/acme-org/proofs"
	githubOwner     = "acme-org"
	githubInstalled = 7
	githubAppID     = "123456"
	// carriedBound is how long after a grant's revocation its open call may still run:
	// the bound on the WebSocket's end and the eviction's 407.
	carriedBound = 10 * time.Second
	// removedHeader is the count of value cache entries a 407 reports it removed.
	removedHeader = "Cipher-Proxy-Values-Removed"
	// socketAValue and socketBValue are the stand-in values grants A and B hold for the socket
	// host; the upgrade must reach the service carrying one of them, never a placeholder.
	socketAValue = "socket-a-stand-in-value"
	socketBValue = "socket-b-stand-in-value"
)

// proxiedAppSecret is the stored GitHub App secret behind the profiles a service's pods are
// granted without asking; airlock.mint.new-generation writes a new version of it.
const proxiedAppSecret = "revocation-app-proxied"

// upstream is the airlock's one upstream service for both hosts, the probe's own HTTPS stand-in
// under the run's authority: the GitHub host's ETag route, which answers each GET with an ETag
// of its own and a 304 to a request that names one it issued, and the socket host's RFC 6455
// WebSocket, which echoes each message. Every request is recorded by proxyrulestest.Service.
type upstream struct {
	service *proxyrulestest.Service

	mu       sync.Mutex
	etags    int
	bodies   map[string]string
	etagGets []etagGet
	sockets  []string
}

// etagGet is one GET of the ETag route as the upstream received it: the validator it carried, the
// digest of its Authorization, and what the upstream answered.
type etagGet struct {
	validator     string
	authorization string
	status        int
	etag          string
}

func (u *upstream) answer(w http.ResponseWriter, r *http.Request, seen proxyrulestest.Request) bool {
	host, _, err := net.SplitHostPort(r.Host)
	if err != nil {
		host = r.Host
	}
	switch {
	case host == socketHost && seen.Path == socketPath:
		u.mu.Lock()
		u.sockets = append(u.sockets, digest(seen.Header.Get("Authorization")))
		u.mu.Unlock()
		conn, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
		if err != nil {
			return true
		}
		defer conn.Close()
		for {
			kind, message, err := conn.ReadMessage()
			if err != nil {
				return true
			}
			if err := conn.WriteMessage(kind, append([]byte("the service read "), message...)); err != nil {
				return true
			}
		}
	case host == githubHost && seen.Path == etagPath && r.Method == http.MethodGet:
		validator := r.Header.Get("If-None-Match")
		u.mu.Lock()
		defer u.mu.Unlock()
		get := etagGet{validator: validator, authorization: digest(seen.Header.Get("Authorization"))}
		if _, issued := u.bodies[validator]; validator != "" && issued {
			get.status, get.etag = http.StatusNotModified, validator
			u.etagGets = append(u.etagGets, get)
			w.Header().Set("ETag", validator)
			w.WriteHeader(http.StatusNotModified)
			return true
		}
		u.etags++
		etag := `"revocation-` + strconv.Itoa(u.etags) + `"`
		body := `{"full_name":"acme-org/widgets","answer":` + strconv.Itoa(u.etags) + `}`
		u.bodies[etag] = body
		get.status, get.etag = http.StatusOK, etag
		u.etagGets = append(u.etagGets, get)
		w.Header().Set("ETag", etag)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, body)
		return true
	}
	return false
}

// gets is a copy of every GET of the ETag route so far.
func (u *upstream) gets() []etagGet {
	u.mu.Lock()
	defer u.mu.Unlock()
	return slices.Clone(u.etagGets)
}

// bodyOf is the body the ETag route stored under etag, "" for none.
func (u *upstream) bodyOf(etag string) string {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.bodies[etag]
}

// socketsSeen is the digest of each WebSocket upgrade's Authorization the upstream accepted so
// far.
func (u *upstream) socketsSeen() []string {
	u.mu.Lock()
	defer u.mu.Unlock()
	return slices.Clone(u.sockets)
}

// sent is how many requests the upstream received for path on host.
func (u *upstream) sent(host, path string) int {
	n := 0
	for _, seen := range u.service.Requests() {
		if h, _, err := net.SplitHostPort(seen.Host); (err == nil && h == host || seen.Host == host) && seen.Path == path {
			n++
		}
	}
	return n
}

// airlockWorld is airlock mode's broker, stand-ins and pods, and the memory secrets file the
// broker follows, with the secrets written into it and the GitHub App's key.
type airlockWorld struct {
	o   options
	rep *report
	b   *broker
	// roots are the roots the proxy's certificates chain to, which every client of a grant trusts
	// alone: the run's own authority in airlock mode, the release's in production mode.
	roots       *x509.CertPool
	github      *proxyrulestest.Service
	up          *upstream
	first       pod
	second      pod
	person      pod
	shim        bool
	secretsFile string
	secrets     []storedSecret
	appKey      *rsa.PrivateKey
}

func runAirlock(ctx context.Context, rep *report, o options) error {
	iss, signInSecret, err := standUp(o.dir)
	if err != nil {
		return err
	}
	authority, err := proxyrulestest.NewAuthority("revocation-check airlock authority")
	if err != nil {
		return err
	}
	caCert, caKey, err := authority.WriteFiles(o.dir)
	if err != nil {
		return err
	}
	appKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		return err
	}
	github, err := proxyrulestest.NewService(proxyrulestest.ServiceOptions{Plain: true})
	if err != nil {
		return err
	}
	standTB{}.Cleanup(github.Close)
	github.AnswerWith(proxyrulestest.NewGitHubStand(proxyrulestest.GitHubOptions{
		Installations: map[string]int64{githubOwner: githubInstalled}, AppKey: &appKey.PublicKey,
	}).Answer)
	up := &upstream{bodies: map[string]string{}}
	if up.service, err = proxyrulestest.NewService(proxyrulestest.ServiceOptions{Hosts: []string{githubHost, socketHost}, Authority: authority}); err != nil {
		return err
	}
	standTB{}.Cleanup(up.service.Close)
	up.service.AnswerWith(up.answer)

	appValue, err := json.Marshal(map[string]string{"app_id": githubAppID, "private_key": appKeyPEM(appKey)})
	if err != nil {
		return err
	}
	stored := func(name, value string) storedSecret {
		return storedSecret{Name: secretsPrefix + name, Value: value,
			Tags: map[string]string{"owner": serviceName, "tier": "agent", policy.TagProxy: "revocation"}}
	}
	app := func(name, owner, tier string) storedSecret {
		return storedSecret{Name: secretsPrefix + name, Value: string(appValue), Tags: map[string]string{
			"owner": owner, "tier": tier, policy.TagType: policy.TypeGitHubApp, policy.TagGitHubOwners: githubOwner, policy.TagProxy: "github"}}
	}
	// A profile's own allow narrows a source that carries this tag, and no other profile may use
	// such a source.
	narrowed := app("revocation-app-narrowed", serviceName, "agent")
	narrowed.Tags[policy.TagProxyNarrowed] = "true"
	secrets := []storedSecret{
		stored("revocation-socket-a", socketAValue),
		stored("revocation-socket-b", socketBValue),
		stored("revocation-evict-http1", "evict-http1-stand-in-value"),
		stored("revocation-evict-http2", "evict-http2-stand-in-value"),
		app(proxiedAppSecret, serviceName, "agent"),
		app("revocation-app-human", ada, "human"),
		narrowed,
	}
	secretsFile, err := writeJSONFile(o.dir, "memory-secrets.json", map[string]any{"secrets": secrets})
	if err != nil {
		return err
	}
	reads := map[string]string{"contents": "read", "metadata": "read"}
	profile := func(name, source string, repositories []string) map[string]any {
		block := map[string]any{"accounts": []string{githubOwner}, "permissions": reads, "value": "token"}
		if repositories != nil {
			block["repositories"] = repositories
		}
		return map[string]any{"name": name, "source": source, "github": block}
	}
	proofs := []string{githubOwner + "/proofs"}
	// A grant's first call is served the token the broker holds for its scope
	// (requests/scope_tokens.go), and both App secrets hold one value, so on proofs alone the
	// automatic grant's first call would be served the token the approved grant's minted, and would
	// make no mint for its row to count.
	automatic := []string{githubOwner + "/proofs", githubOwner + "/automatic"}
	narrow := profile("REVOCATION_APP_NARROW", "REVOCATION_APP_NARROWED", nil)
	narrow["allow"] = []map[string]string{{"method": "GET", "pathPrefix": "/repos/"}}
	profilesFile, err := writeJSONFile(o.dir, "profiles.json", map[string]any{
		"kinds": []map[string]any{
			{"name": "github", "hosts": []string{githubHost}, "ways": []string{"mint"},
				"allow": []map[string]string{{"method": "GET", "pathPrefix": "/"}, {"method": "HEAD", "pathPrefix": "/"}}},
			{"name": "revocation", "hosts": []string{socketHost}, "headers": []string{"authorization"}, "ways": []string{"swap"},
				"allow": []map[string]string{{"method": "GET", "pathPrefix": "/v1/"}}},
		},
		"profiles": []map[string]any{
			profile("GITHUB_READ", "REVOCATION_APP_PROXIED", nil),
			profile("REVOCATION_APP_FIRST_USE", "REVOCATION_APP_PROXIED", nil),
			profile("REVOCATION_APP_AUTOMATIC", "REVOCATION_APP_PROXIED", automatic),
			profile("REVOCATION_APP_APPROVED", "REVOCATION_APP_HUMAN", proofs),
			narrow,
		},
	})
	if err != nil {
		return err
	}
	address := up.service.Addr()
	settings := append(commonSettings(iss, signInSecret, secretsFile),
		"BROKER_SERVICE_LOGINS="+serviceName+"="+serviceLoginAccount+" "+personService+"="+adaOperatorAccount,
		"BROKER_SERVICES="+serviceName+"="+servicePodAccount+" "+serviceName+"="+secondPodAccount,
		"BROKER_POD_OPERATORS="+ada+"="+adaOperatorAccount,
		"BROKER_PROFILES_FILE="+profilesFile,
		"BROKER_AIRLOCK_LISTEN_ADDR=127.0.0.1:0",
		// A release names the proxy by this URL; the probe dials the address the broker logs.
		"BROKER_AIRLOCK_PROXY_URL=http://127.0.0.1:13381",
		"BROKER_AIRLOCK_CA_CERT_FILE="+caCert,
		"BROKER_AIRLOCK_CA_KEY_FILE="+caKey,
		"BROKER_AIRLOCK_TEST_UPSTREAM_CA_FILE="+caCert,
		"BROKER_AIRLOCK_TEST_RESOLVE="+githubHost+"="+address+" "+socketHost+"="+address,
		"BROKER_AIRLOCK_TEST_DIAL_ALLOW="+githubHost+":443 "+socketHost+":443",
		"BROKER_AIRLOCK_TEST_GITHUB_API_BASE="+github.URL(),
		"BROKER_AIRLOCK_TEST_GITHUB_API_HOST="+githubHost,
	)
	stack, err := handshake(ctx, o, map[string][]string{"candidate": settings})
	if err != nil {
		return err
	}
	w := &airlockWorld{o: o, rep: rep, b: newBroker(stack.Brokers["candidate"]), roots: authority.Pool(), github: github, up: up,
		shim: o.control == controlHeaderShim, secretsFile: secretsFile, secrets: secrets, appKey: appKey}
	if w.b.proxy == "" {
		return errors.New("brokers.json names no proxy address for the broker")
	}
	login := iss.mint(serviceLoginAccount, brokerAudience, "")
	firstUID, secondUID, personUID := newPodUID("service-worker"), newPodUID("service-worker-2"), newPodUID("ada-operator")
	if w.first, err = w.b.logInAndEnroll(ctx, "service-pod-1", serviceName, login, firstUID, iss.mint(servicePodAccount, brokerAudience, firstUID)); err != nil {
		return err
	}
	if w.second, err = w.b.logInAndEnroll(ctx, "service-pod-2", serviceName, login, secondUID, iss.mint(secondPodAccount, brokerAudience, secondUID)); err != nil {
		return err
	}
	if w.person, err = w.b.logInAndEnroll(ctx, "ada-pod", personService, iss.mint(adaOperatorAccount, brokerAudience, personUID),
		personUID, iss.mint(adaOperatorAccount, brokerAudience, personUID)); err != nil {
		return err
	}
	if o.mode == "production-proof" {
		return runProductionProof(ctx, w)
	}
	w.mintRows(ctx)
	revoked, kept := w.socketRows(ctx)
	w.protocolRows(ctx, revoked, kept)
	w.delayedReadRow(ctx)
	w.failedReadRow(ctx)
	w.evictRow(ctx, "airlock.evict.http1", "REVOCATION_EVICT_HTTP1", false)
	w.evictRow(ctx, "airlock.evict.http2", "REVOCATION_EVICT_HTTP2", true)
	w.unknownPlaceholderRow(ctx)
	w.outsideProfileRow(ctx)
	w.etagRows(ctx)
	return nil
}

// --- A grant's client through the broker's proxy ------------------------------------------------

// proxied is one grant as a command holds it: its id, its placeholder and its proxy password.
type proxied struct {
	grant, placeholder, password string
}

// grantOf asks for name as p, which the broker must grant at once, and releases it.
func (w *airlockWorld) grantOf(ctx context.Context, p pod, name string) (proxied, error) {
	grant, err := w.b.granted(ctx, p, name)
	if err != nil {
		return proxied{}, err
	}
	password, held, err := w.b.release(ctx, p, grant, name)
	return proxied{grant: grant, placeholder: held, password: password}, err
}

// proxyURL is the broker's proxy with g's password, as the release hands it to a command.
func (w *airlockWorld) proxyURL(g proxied) *url.URL {
	return &url.URL{Scheme: "http", User: url.UserPassword("agent", g.password), Host: w.b.proxy}
}

// tlsConfig trusts the proxy's roots alone, which sign each bound host's leaf.
func (w *airlockWorld) tlsConfig() *tls.Config {
	return &tls.Config{RootCAs: w.roots, MinVersion: tls.VersionTLS12}
}

// client is g's HTTP client through the proxy, on the one connection it keeps (MaxConnsPerHost 1),
// speaking HTTP/2 inside the proxy's TLS where http2 is set and HTTP/1.1 otherwise. The proxy
// offers http/1.1 before h2 and crypto/tls picks in the server's order, so a client offering both
// is answered in HTTP/1.1: the HTTP/2 client offers h2 alone (http.Protocols with HTTP/2 only), as
// the client of the proxy's own HTTP/2 rows does (internal/cipher/proxy, rig.clientAt), so a proxy
// that does not answer h2 fails its handshake rather than falling back. Under the header-shim
// control its answers pass through shimmed.
func (w *airlockWorld) client(g proxied, http2 bool) *http.Client {
	transport := &http.Transport{Proxy: http.ProxyURL(w.proxyURL(g)), TLSClientConfig: w.tlsConfig(), MaxConnsPerHost: 1,
		IdleConnTimeout: time.Minute}
	if http2 {
		var protocols http.Protocols
		protocols.SetHTTP2(true)
		transport.Protocols = &protocols
	} else {
		transport.TLSNextProto = map[string]func(string, *tls.Conn) http.RoundTripper{}
	}
	var through http.RoundTripper = transport
	if w.shim {
		through = shimmed{transport}
	}
	return &http.Client{Timeout: 30 * time.Second, Transport: through}
}

// protoOf is the Proto a client of client(_, http2) must be answered in.
func protoOf(http2 bool) string {
	if http2 {
		return "HTTP/2.0"
	}
	return "HTTP/1.1"
}

// shimmed is the header-shim control: a response shim that writes Cipher-Proxy-Values-Removed: 1
// on every 407 the proxy sent without it, claiming a removal nothing made. The isolated
// instance's gauge comparison must fail under it.
type shimmed struct{ base http.RoundTripper }

func (s shimmed) RoundTrip(r *http.Request) (*http.Response, error) {
	answer, err := s.base.RoundTrip(r)
	if err == nil {
		shim(answer)
	}
	return answer, err
}

func shim(answer *http.Response) {
	if answer.StatusCode == http.StatusProxyAuthRequired && len(answer.Header.Values(removedHeader)) == 0 {
		answer.Header.Set(removedHeader, "1")
	}
}

// call is one GET of host and path through c carrying g's placeholder: the answer with its body
// read, and whether it went on a connection c already held.
type call struct {
	status    int
	proto     string
	forwarded string
	code      string
	removed   []string
	reused    bool
	body      string
	err       error
}

func (w *airlockWorld) get(ctx context.Context, c *http.Client, g proxied, method, host, path string) call {
	var reused atomic.Bool
	trace := &httptrace.ClientTrace{GotConn: func(info httptrace.GotConnInfo) { reused.Store(info.Reused) }}
	request, err := http.NewRequestWithContext(httptrace.WithClientTrace(ctx, trace), method, "https://"+host+path, nil)
	if err != nil {
		return call{err: err}
	}
	request.Header.Set("Authorization", "Bearer "+g.placeholder)
	answer, err := c.Do(request)
	if err != nil {
		return call{err: err}
	}
	defer answer.Body.Close()
	body, err := io.ReadAll(io.LimitReader(answer.Body, 1<<20))
	if err != nil {
		return call{err: fmt.Errorf("read the answer: %w", err)}
	}
	return call{status: answer.StatusCode, proto: answer.Proto, forwarded: answer.Header.Get("Cipher-Proxy-Forwarded"),
		code: answer.Header.Get("Cipher-Proxy-Code"), removed: answer.Header.Values(removedHeader), reused: reused.Load(), body: string(body)}
}

func (c call) String() string {
	if c.err != nil {
		return "no answer: " + c.err.Error()
	}
	return fmt.Sprintf("%d %s forwarded=%q code=%q removed=%v", c.status, c.proto, c.forwarded, c.code, c.removed)
}

// --- One mint per grant ---------------------------------------------------------------------------

// mints is the token requests and revokes the GitHub stand-in has been sent so far.
func (w *airlockWorld) mints() (tokens, revokes int) {
	for _, seen := range w.github.Requests() {
		switch {
		case seen.Method == http.MethodPost && strings.HasSuffix(seen.Path, "/access_tokens"):
			tokens++
		case seen.Method == http.MethodDelete && seen.Path == "/installation/token":
			revokes++
		}
	}
	return tokens, revokes
}

// useTwice makes two calls of g through a fresh client, answering whether both were forwarded.
func (w *airlockWorld) useTwice(ctx context.Context, g proxied) (bool, string) {
	c := w.client(g, false)
	first, second := w.get(ctx, c, g, http.MethodGet, githubHost, mintPath), w.get(ctx, c, g, http.MethodGet, githubHost, mintPath)
	return first.status == http.StatusOK && first.forwarded == "true" && second.status == http.StatusOK && second.forwarded == "true",
		first.String() + "; " + second.String()
}

func (w *airlockWorld) mintRows(ctx context.Context) {
	// A request a person approves is counted in two parts: its creation's provider check mints a
	// token and gives it back (one mint, one revoke), and from the approval on, the grant's calls
	// in one value generation cost one mint and no revoke.
	t0, r0 := w.mints()
	reply, err := w.b.ask(ctx, w.person, "REVOCATION_APP_APPROVED")
	t1, r1 := w.mints()
	pending := err == nil && reply.State == "pending" && reply.pageRecord() != ""
	w.rep.check("airlock.mint.approved-creation", pending && t1-t0 == 1 && r1-r0 == 1,
		"a GitHub-profile request a person must approve costs one check mint and one revoke at its creation",
		fmt.Sprintf("the request is %q (%s); its creation sent GitHub %d token requests and %d revokes", reply.State, errText(err), t1-t0, r1-r0),
		map[string]any{"mints": t1 - t0, "revokes": r1 - r0})
	ok, words := false, "not reached"
	if pending {
		err = w.b.approveOnPage(ctx, reply.pageRecord())
		granted := ""
		if err == nil && until(ctx, 20*time.Second, 250*time.Millisecond, func() bool {
			state, stateErr := w.b.requestState(ctx, w.person, reply.RequestID)
			if stateErr == nil && state.State == "granted" && state.GrantID != nil {
				granted = *state.GrantID
				return true
			}
			return false
		}) {
			var g proxied
			if g.password, g.placeholder, err = w.b.release(ctx, w.person, granted, "REVOCATION_APP_APPROVED"); err == nil {
				g.grant = granted
				ok, words = w.useTwice(ctx, g)
			}
		} else if err == nil {
			err = errors.New("the approved request was never granted")
		}
		if err != nil {
			words = err.Error()
		}
	}
	t2, r2 := w.mints()
	w.rep.check("airlock.mint.approved-release", ok && t2-t1 == 1 && r2-r1 == 0,
		"from the person's approval through the release and two calls, the grant costs one mint and no revoke",
		fmt.Sprintf("approved on the broker's page, released and used twice (%s); GitHub was sent %d token requests and %d revokes", words, t2-t1, r2-r1),
		map[string]any{"mints": t2 - t1, "revokes": r2 - r1})

	// A request nobody is asked about, for a profile that names repositories: its release mints
	// nothing, and its calls cost one mint.
	t0, r0 = w.mints()
	g, err := w.grantOf(ctx, w.first, "REVOCATION_APP_AUTOMATIC")
	tRelease, _ := w.mints()
	ok, words = false, errText(err)
	if err == nil {
		ok, words = w.useTwice(ctx, g)
	}
	t1, r1 = w.mints()
	w.rep.check("airlock.mint.automatic-one-mint", ok && tRelease == t0 && t1-t0 == 1 && r1-r0 == 0,
		"the release of a request nobody is asked about mints nothing, and its two calls cost one mint and no revoke",
		fmt.Sprintf("granted at once, its release sent GitHub %d token requests; used twice (%s); in all GitHub was sent %d token requests and %d revokes", tRelease-t0, words, t1-t0, r1-r0),
		map[string]any{"release_mints": tRelease - t0, "mints": t1 - t0, "revokes": r1 - r0})

	// A release that mints nothing, and eight first calls at once: one mint.
	t0, r0 = w.mints()
	g, err = w.grantOf(ctx, w.first, "REVOCATION_APP_FIRST_USE")
	tRelease, _ = w.mints()
	forwarded := 0
	if err == nil {
		var calls sync.WaitGroup
		var mu sync.Mutex
		for range 8 {
			calls.Add(1)
			go func() {
				defer calls.Done()
				c := w.client(g, false)
				if got := w.get(ctx, c, g, http.MethodGet, githubHost, mintPath); got.status == http.StatusOK && got.forwarded == "true" {
					mu.Lock()
					forwarded++
					mu.Unlock()
				}
			}()
		}
		calls.Wait()
	}
	t1, r1 = w.mints()
	w.rep.check("airlock.mint.concurrent-first-use", err == nil && tRelease == t0 && forwarded == 8 && t1-t0 == 1 && r1-r0 == 0,
		"a release mints nothing, and eight first calls at once on eight connections share one mint",
		fmt.Sprintf("the release sent %d token requests; %d of 8 concurrent first calls were forwarded; in all GitHub was sent %d token requests and %d revokes %s",
			tRelease-t0, forwarded, t1-t0, r1-r0, errText(err)),
		map[string]any{"release_mints": tRelease - t0, "mints": t1 - t0, "revokes": r1 - r0})

	// The next value generation: a new version of the App secret written into the memory secrets
	// file the broker follows, a reread of the name, which moves the name's value version, so the
	// proxy drops the grant's value (proxy.Server.DropName), then two calls: one more mint.
	ok, words = false, "not reached"
	tReread, rReread := t1, r1
	if err == nil {
		if err = w.moveAppValue(); err == nil {
			if err = w.b.reread(ctx, w.first, "REVOCATION_APP_FIRST_USE"); err == nil {
				tReread, rReread = w.mints()
				ok, words = w.useTwice(ctx, g)
			}
		}
	}
	t2, r2 = w.mints()
	w.rep.check("airlock.mint.new-generation", err == nil && ok && t2-tReread == 1,
		"after a new version of the App's stored value and a reread of the name, the grant's next value generation costs exactly one mint for its two calls",
		fmt.Sprintf("the new version and the reread answered %s (the reread sent GitHub %d token requests and %d revokes); two calls (%s) then sent %d token requests and %d revokes",
			errText(err), tReread-t1, rReread-r1, words, t2-tReread, r2-rReread),
		map[string]any{"reread_mints": tReread - t1, "reread_revokes": rReread - r1, "mints": t2 - tReread, "revokes": r2 - rReread})
}

// appKeyPEM is the App's private key as the github-app secret's private_key holds it.
func appKeyPEM(key *rsa.PrivateKey) string {
	return string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)}))
}

// moveAppValue writes a new version of the App secret proxiedAppSecret into the memory secrets
// file the broker follows, which reads the file again at each read and gives a value whose bytes
// changed a new version (secretstore/memory.Open). The GitHub stand verifies the App's one key,
// so the new version is the same App and key with its JSON members in the other order: its bytes,
// and with them its version, move while the stand still mints for it. The file is replaced by a
// rename, so the broker never reads half of it.
func (w *airlockWorld) moveAppValue() error {
	moved, err := json.Marshal(struct {
		PrivateKey string `json:"private_key"`
		AppID      string `json:"app_id"`
	}{PrivateKey: appKeyPEM(w.appKey), AppID: githubAppID})
	if err != nil {
		return err
	}
	secrets := slices.Clone(w.secrets)
	found := false
	for i := range secrets {
		if secrets[i].Name != secretsPrefix+proxiedAppSecret {
			continue
		}
		if secrets[i].Value == string(moved) {
			return fmt.Errorf("the new version of %s is the value it holds", proxiedAppSecret)
		}
		secrets[i].Value, found = string(moved), true
	}
	if !found {
		return fmt.Errorf("the memory secrets file holds no %s", proxiedAppSecret)
	}
	data, err := json.MarshalIndent(map[string]any{"secrets": secrets}, "", "  ")
	if err != nil {
		return err
	}
	next := w.secretsFile + ".next"
	if err := os.WriteFile(next, data, 0o600); err != nil {
		return fmt.Errorf("write the new memory secrets file: %w", err)
	}
	if err := os.Rename(next, w.secretsFile); err != nil {
		return fmt.Errorf("replace the memory secrets file: %w", err)
	}
	w.secrets = secrets
	return nil
}

// --- A revoked grant's open WebSocket --------------------------------------------------------------

// How the socket rows phase a revocation on the watch's grid. A socket's
// upgrade makes its grant's watch entry, whose grid of reads starts between the upgrade request
// and the 101, so a row reads that window on the probe's monotonic clock and opens the socket
// again while the window is longer than upgradeWindowBound, up to upgradeTries upgrades. The k-th
// watch read of the grant then begins k watch intervals (options.watchInterval) after the window's
// start at the earliest and after its end at the latest. A row sends the revocation
// revokeAfterRead after a read's latest moment, so the revocation commits just after a read and
// the next read is nearly a whole interval away. The send must come within revokeTolerance after
// that moment: a revocation sent later leaves the next read less than an interval less
// revokeAfterRead away, and a watch slower than the bound allows could then still end the socket
// in time. readDelay is how long the delayed-read row holds the read after the revocation, and
// lockLead how long before that read's earliest moment a row takes the lock it holds it with.
// readBudget is the 4 s of the 10 s bound that the read after the revocation, its hold check and the
// close may take from that read's start: the failed-read row's next read must have ended the socket
// within it.
const (
	upgradeWindowBound = 100 * time.Millisecond
	upgradeTries       = 10
	revokeAfterRead    = 300 * time.Millisecond
	revokeTolerance    = 200 * time.Millisecond
	readDelay          = 1500 * time.Millisecond
	lockLead           = time.Second
	readBudget         = 4 * time.Second
)

// phaseExpected is how each socket row's expected words state the revocation's phase.
var phaseExpected = fmt.Sprintf("sent %s after a watch read of its grant began, to within %s on the probe's monotonic clock", revokeAfterRead, revokeTolerance)

// The carried gauges on the broker's metrics port (proxy's NewCarriedCalls and NewCarriedGrants).
const (
	carriedCallsMetric  = "broker_airlock_carried_calls"
	carriedGrantsMetric = "broker_airlock_carried_grants"
)

// keptConnection is a client of the revoked grant's, holding the one connection it opened before
// the revocation, and the call that opened it.
type keptConnection struct {
	client *http.Client
	warm   call
}

// gauge is the unlabelled gauge name on the broker's metrics port.
func (w *airlockWorld) gauge(ctx context.Context, name string) (float64, error) {
	samples, err := w.b.metric(ctx, name)
	if err != nil {
		return 0, err
	}
	value, ok := samples[""]
	if !ok {
		return 0, errors.New("the metrics port names no " + name)
	}
	return value, nil
}

// quiet waits, at most 10 s, until the broker's proxy carries no call: what a row opened before
// has left the watch, so the next upgrade is the one that makes its grant's entry.
func (w *airlockWorld) quiet(ctx context.Context) error {
	var calls float64
	var err error
	if until(ctx, 10*time.Second, 50*time.Millisecond, func() bool {
		calls, err = w.gauge(ctx, carriedCallsMetric)
		return err == nil && calls == 0
	}) {
		return nil
	}
	return fmt.Errorf("the proxy still carried %v calls after 10 s (the gauge's read: %s); want none before a socket row's upgrade", calls, errText(err))
}

// dialSocket opens g's WebSocket to the socket host through the proxy, under ctx, which may carry
// a client trace.
func (w *airlockWorld) dialSocket(ctx context.Context, g proxied) (*websocket.Conn, error) {
	dialer := websocket.Dialer{Proxy: http.ProxyURL(w.proxyURL(g)), TLSClientConfig: w.tlsConfig(), HandshakeTimeout: 20 * time.Second}
	conn, upgraded, err := dialer.DialContext(ctx, "wss://"+socketHost+socketPath, http.Header{"Authorization": {"Bearer " + g.placeholder}})
	if err != nil {
		status := 0
		if upgraded != nil {
			status = upgraded.StatusCode
		}
		return nil, fmt.Errorf("the upgrade answered %d: %w", status, err)
	}
	return conn, nil
}

// exchange sends message on conn and reads the upstream's echo of it.
func exchange(conn *websocket.Conn, message string) error {
	_ = conn.SetReadDeadline(time.Now().Add(10 * time.Second))
	if err := conn.WriteMessage(websocket.TextMessage, []byte(message)); err != nil {
		return err
	}
	_, got, err := conn.ReadMessage()
	if err == nil && string(got) != "the service read "+message {
		err = fmt.Errorf("the service answered %d bytes that are not its echo", len(got))
	}
	return err
}

// phasedSocket is one grant's WebSocket through the proxy whose upgrade made the grant's watch
// entry: sent and upgraded are the probe's monotonic readings of just before the upgrade request
// was written and of the 101's first byte, the window the entry's grid starts in; opens is how
// many upgrades it took to open one within upgradeWindowBound, and grants the carried-grants gauge
// before and after that upgrade.
type phasedSocket struct {
	g              proxied
	conn           *websocket.Conn
	sent, upgraded time.Time
	opens          int
	grants         [2]float64
}

func (s phasedSocket) window() time.Duration { return s.upgraded.Sub(s.sent) }

// readAt is the earliest and the latest moment the k-th watch read of the socket's grant begins,
// on a grid of interval.
func (s phasedSocket) readAt(k int, interval time.Duration) (earliest, latest time.Time) {
	return s.sent.Add(time.Duration(k) * interval), s.upgraded.Add(time.Duration(k) * interval)
}

// openPhased opens g's WebSocket so that its upgrade makes g's watch entry, and reads the
// upgrade's window: from just before gorilla/websocket writes the upgrade request, once the
// proxy's TLS is up (TLSHandshakeDone), to the 101's first byte (GotFirstResponseByte). g has no
// other open call, so broker_airlock_carried_grants must rise by one across the upgrade. While the
// window is longer than upgradeWindowBound it closes the socket, waits for the gauge to fall back,
// which says the socket's call left and took the entry with it, and opens it again.
func (w *airlockWorld) openPhased(ctx context.Context, g proxied) (phasedSocket, error) {
	s := phasedSocket{g: g}
	for s.opens < upgradeTries {
		before, err := w.gauge(ctx, carriedGrantsMetric)
		if err != nil {
			return s, err
		}
		var sent, upgraded time.Time
		trace := &httptrace.ClientTrace{
			TLSHandshakeDone:     func(tls.ConnectionState, error) { sent = time.Now() },
			GotFirstResponseByte: func() { upgraded = time.Now() },
		}
		conn, err := w.dialSocket(httptrace.WithClientTrace(ctx, trace), g)
		if err != nil {
			return s, err
		}
		s.opens++
		after, err := w.gauge(ctx, carriedGrantsMetric)
		s.sent, s.upgraded, s.grants = sent, upgraded, [2]float64{before, after}
		switch {
		case err != nil:
		case sent.IsZero() || upgraded.IsZero():
			err = errors.New("the dial's trace read no upgrade request or no 101")
		case after != before+1:
			err = fmt.Errorf("broker_airlock_carried_grants went from %v to %v across the upgrade; want one more, the entry the socket's call made", before, after)
		}
		if err != nil {
			_ = conn.Close()
			return s, err
		}
		if s.window() <= upgradeWindowBound {
			s.conn = conn
			return s, nil
		}
		_ = conn.Close()
		if !until(ctx, 10*time.Second, 50*time.Millisecond, func() bool {
			now, err := w.gauge(ctx, carriedGrantsMetric)
			return err == nil && now == before
		}) {
			return s, fmt.Errorf("broker_airlock_carried_grants did not fall back to %v within 10 s of closing a socket whose upgrade took %s", before, s.window())
		}
	}
	return s, fmt.Errorf("each of %d upgrades took longer than %s from its request to its 101, the last %s", s.opens, upgradeWindowBound, s.window())
}

// revocation records the intended send moment (the first watch read's latest moment plus
// revokeAfterRead), the send and answer on the probe's monotonic clock, and any refusal to send
// because setup or scheduling overran the phase tolerance.
type revocation struct {
	intended, sent, answered time.Time
	err                      error
}

// onPhase is whether the revocation was sent, within revokeTolerance after its moment.
func (r revocation) onPhase() bool {
	return r.err == nil && !r.sent.Before(r.intended) && r.sent.Sub(r.intended) <= revokeTolerance
}

// revokePhased sends the revocation revokeAfterRead after the first watch read's latest moment.
// A setup or wait that overruns the tolerance fails the row and sends nothing.
func (w *airlockWorld) revokePhased(ctx context.Context, p pod, s phasedSocket) revocation {
	_, latest := s.readAt(1, w.o.watchInterval)
	r := revocation{intended: latest.Add(revokeAfterRead)}
	if !pause(ctx, time.Until(r.intended)) {
		r.err = fmt.Errorf("the run ended before the revocation's moment: %w", ctx.Err())
		r.sent, r.answered = time.Now(), time.Now()
		return r
	}
	r.sent = time.Now()
	if !r.onPhase() {
		r.err = fmt.Errorf("revocation not sent: setup or scheduling missed its intended phase by %s; allowed 0 through %s", r.sent.Sub(r.intended), revokeTolerance)
		r.answered = r.sent
		return r
	}
	r.err = w.b.revokeGrant(ctx, p, s.g.grant)
	r.answered = time.Now()
	return r
}

// phase is the detail each socket row records of its phased revocation r: the watch interval it
// was phased on, the upgrade's window and how many upgrades it took, the carried-grants gauge
// across the upgrade, the watch read it was phased on and its phase on the grid (how long after
// that read's latest and earliest moment it was sent, and how long after its moment), how long
// after its send the next read begins at the earliest and the latest, and how long it took to be
// answered.
func (w *airlockWorld) phase(s phasedSocket, r revocation) map[string]any {
	readEarliest, readLatest := s.readAt(1, w.o.watchInterval)
	nextEarliest, nextLatest := s.readAt(2, w.o.watchInterval)
	return map[string]any{
		"watch_interval_seconds":             seconds(w.o.watchInterval),
		"upgrade_window_seconds":             seconds(s.window()),
		"upgrades":                           s.opens,
		"carried_grants_across_upgrade":      s.grants,
		"revoked_after_read_seconds":         []float64{seconds(r.sent.Sub(readLatest)), seconds(r.sent.Sub(readEarliest))},
		"sent_after_its_moment_seconds":      seconds(r.sent.Sub(r.intended)),
		"phase_tolerance_seconds":            seconds(revokeTolerance),
		"next_read_after_revocation_seconds": []float64{seconds(nextEarliest.Sub(r.sent)), seconds(nextLatest.Sub(r.sent))},
		"revocation_answered_seconds":        seconds(r.answered.Sub(r.sent)),
	}
}

// phaseWords is phase in a row's words.
func (w *airlockWorld) phaseWords(s phasedSocket, r revocation) string {
	readEarliest, readLatest := s.readAt(1, w.o.watchInterval)
	return fmt.Sprintf("the upgrade took %.3f s (%d upgrades); the revocation's send was %.3f s after its intended moment (%s allowed), %.3f-%.3f s after the first watch read on its %s grid, and answered %s after %.3f s",
		s.window().Seconds(), s.opens, r.sent.Sub(r.intended).Seconds(), revokeTolerance, r.sent.Sub(readLatest).Seconds(), r.sent.Sub(readEarliest).Seconds(),
		w.o.watchInterval, errText(r.err), r.answered.Sub(r.sent).Seconds())
}

// socketEnd is how a socket's read ended: when, with what error, whether its deadline ran out,
// and the code of the close frame the command read, 0 for none. gorilla/websocket answers a
// connection that ended under it with no close frame as a CloseError of CloseAbnormalClosure
// (1006), a code no peer may send in a frame, so that one is no close frame; every other
// CloseError is a frame the command read, 1005 for one with no code.
type socketEnd struct {
	at        time.Time
	err       error
	timedOut  bool
	closeCode int
}

// awaitEnd reads conn until its read ends, at deadline at the latest.
func awaitEnd(conn *websocket.Conn, deadline time.Time) socketEnd {
	_ = conn.SetReadDeadline(deadline)
	_, _, err := conn.ReadMessage()
	return endOf(err)
}

// endOf is the socketEnd of a read that ended now with err.
func endOf(err error) socketEnd {
	end := socketEnd{at: time.Now(), err: err}
	var timeout net.Error
	end.timedOut = errors.As(err, &timeout) && timeout.Timeout()
	var closed *websocket.CloseError
	if errors.As(err, &closed) && closed.Code != websocket.CloseAbnormalClosure {
		end.closeCode = closed.Code
	}
	return end
}

// cut is whether the proxy ended the socket: a read that ended before its deadline with no close
// frame of any code. A close frame is the upstream's or the proxy's own close, never the cut the
// socket rows require.
func (e socketEnd) cut() bool {
	if e.err == nil || e.timedOut || e.closeCode != 0 {
		return false
	}
	var closed *websocket.CloseError
	var transport *net.OpError
	return errors.Is(e.err, io.EOF) || errors.Is(e.err, io.ErrUnexpectedEOF) ||
		(errors.As(e.err, &closed) && closed.Code == websocket.CloseAbnormalClosure) ||
		errors.As(e.err, &transport)
}

func (e socketEnd) String() string {
	frame := "none"
	if e.closeCode != 0 {
		frame = strconv.Itoa(e.closeCode)
	}
	return fmt.Sprintf("%s (timed out %t, close frame %s)", errText(e.err), e.timedOut, frame)
}

// endWords says when a socket ended against the revocation's send.
func endWords(end socketEnd, sent time.Time) string {
	if end.at.Before(sent) {
		return fmt.Sprintf("ended %.3f s before the revocation was sent", sent.Sub(end.at).Seconds())
	}
	return fmt.Sprintf("ended %.3f s after the revocation was sent", end.at.Sub(sent).Seconds())
}

// socketWatch reads a socket on a goroutine of its own from the moment it is made, so the moment
// the socket ends is read on the probe's monotonic clock whenever it comes: while a row waits for
// its revocation's moment as well as after the send. No other read of the socket may run beside
// it.
type socketWatch struct {
	conn  *websocket.Conn
	ended chan socketEnd
}

// watchSocket starts the watch of conn, with no read deadline.
func watchSocket(conn *websocket.Conn) socketWatch {
	sw := socketWatch{conn: conn, ended: make(chan socketEnd, 1)}
	_ = conn.SetReadDeadline(time.Time{})
	go func() {
		_, _, err := conn.ReadMessage()
		sw.ended <- endOf(err)
	}()
	return sw
}

// await is how the watched socket ended, by deadline at the latest: the read of a socket still
// open then is ended there, as timed out.
func (sw socketWatch) await(deadline time.Time) socketEnd {
	timer := time.NewTimer(time.Until(deadline))
	defer timer.Stop()
	select {
	case end := <-sw.ended:
		return end
	case <-timer.C:
		_ = sw.conn.SetReadDeadline(time.Now())
		return <-sw.ended
	}
}

// endedOnTime is a socket row's verdict on the socket's end: the revocation was sent on its phase,
// the socket was still open at that send, and the proxy cut it, with no close frame, within
// carriedBound of the send.
func endedOnTime(r revocation, end socketEnd) bool {
	return r.onPhase() && end.cut() && end.at.After(r.sent) && end.at.Sub(r.sent) <= carriedBound
}

// socketRows opens two grants' WebSockets, each grant with no other open call, revokes the first,
// phased just after a watch read of it (revokePhased), and watches each: the first is read from
// its last message on (watchSocket), so it must still be open at the revocation's send. Before
// the revocation it also opens the first grant's HTTP/1.1 and HTTP/2 connections through the proxy
// and calls once on each, and answers that grant and those two connections for protocolRows, which
// calls again on them.
func (w *airlockWorld) socketRows(ctx context.Context) (proxied, [2]keptConnection) {
	var kept [2]keptConnection
	expected := fmt.Sprintf("two grants' RFC 6455 WebSockets open through the proxy, each grant with no other open call, so that its upgrade makes its watch entry (broker_airlock_carried_grants one more across it), each upgrade %s or less from its request to its 101, one upgrade reaching the service with grant A's real value for each of A's and one with grant B's for each of B's, and each socket carries a message both ways", upgradeWindowBound)
	a, errA := w.grantOf(ctx, w.first, "REVOCATION_SOCKET_A")
	b, errB := w.grantOf(ctx, w.second, "REVOCATION_SOCKET_B")
	if errA == nil && errB == nil {
		errA = w.quiet(ctx)
	}
	if errA != nil || errB != nil {
		w.rep.add("airlock.ws.open-both", false, expected, "the grants: "+errText(errA)+"; "+errText(errB), nil)
		return proxied{}, kept
	}
	sockA, errA := w.openPhased(ctx, a)
	if errA == nil {
		defer sockA.conn.Close()
		errA = exchange(sockA.conn, "a message while grant A lives")
	}
	// A is watched from its last exchange on, through B's upgrade, the warm calls and the wait for
	// the revocation's moment, so a socket that ended before the send is seen to have.
	var watchA socketWatch
	if errA == nil {
		watchA = watchSocket(sockA.conn)
	}
	sockB, errB := w.openPhased(ctx, b)
	if errB == nil {
		defer sockB.conn.Close()
		errB = exchange(sockB.conn, "a message while grant B lives")
	}
	seenA, seenB := 0, 0
	for _, authorization := range w.up.socketsSeen() {
		switch authorization {
		case digest("Bearer " + socketAValue):
			seenA++
		case digest("Bearer " + socketBValue):
			seenB++
		}
	}
	w.rep.check("airlock.ws.open-both", errA == nil && errB == nil && seenA == sockA.opens && seenB == sockB.opens, expected,
		fmt.Sprintf("grant A's socket: %s, its upgrade %.3f s after %d upgrades, broker_airlock_carried_grants %v; grant B's: %s, its upgrade %.3f s after %d upgrades, broker_airlock_carried_grants %v; upgrades that carried A's real value: %d, B's: %d",
			errText(errA), sockA.window().Seconds(), sockA.opens, sockA.grants, errText(errB), sockB.window().Seconds(), sockB.opens, sockB.grants, seenA, seenB),
		map[string]any{"upgrade_window_seconds": []float64{seconds(sockA.window()), seconds(sockB.window())}, "upgrades": []int{sockA.opens, sockB.opens}})
	if errA != nil || errB != nil {
		return proxied{}, kept
	}
	for i, http2 := range []bool{false, true} {
		kept[i].client = w.client(a, http2)
		kept[i].warm = w.get(ctx, kept[i].client, a, http.MethodGet, socketHost, "/v1/probe")
	}
	revoked := w.revokePhased(ctx, w.first, sockA)
	if !revoked.onPhase() {
		w.rep.add("airlock.ws.revoked-closes", false, phaseExpected, w.phaseWords(sockA, revoked), w.phase(sockA, revoked))
		return a, kept
	}
	end := watchA.await(revoked.sent.Add(carriedBound + 10*time.Second))
	detail := w.phase(sockA, revoked)
	detail["ended_after_seconds"], detail["ended_before_revocation"] = seconds(end.at.Sub(revoked.sent)), end.at.Before(revoked.sent)
	w.rep.check("airlock.ws.revoked-closes", endedOnTime(revoked, end),
		fmt.Sprintf("the revoked grant's open WebSocket, read from its last message on, is still open when the revocation is %s, and ends, with no close frame of any code, at most 10 s after that send", phaseExpected),
		fmt.Sprintf("%s; grant A's socket %s: %s", w.phaseWords(sockA, revoked), endWords(end, revoked.sent), end), detail)
	pause(ctx, time.Until(revoked.sent.Add(carriedBound+time.Second)))
	errB = exchange(sockB.conn, "a message after grant A was revoked")
	w.rep.check("airlock.ws.other-stays", errB == nil,
		"the other grant's WebSocket still carries a message both ways after the first ended and its watch interval passed",
		fmt.Sprintf("grant B's socket %.1f s after A's revocation: %s", time.Since(revoked.sent).Seconds(), errText(errB)), nil)
	return a, kept
}

// openRevocable grants REVOCATION_SOCKET_A to the first pod afresh, once the proxy carries no
// call, and opens its WebSocket as openPhased does, carrying one message both ways: the socket of
// a read row, whose grant the row revokes.
func (w *airlockWorld) openRevocable(ctx context.Context) (phasedSocket, error) {
	g, err := w.grantOf(ctx, w.first, "REVOCATION_SOCKET_A")
	if err == nil {
		err = w.quiet(ctx)
	}
	if err != nil {
		return phasedSocket{}, err
	}
	s, err := w.openPhased(ctx, g)
	if err != nil {
		return s, err
	}
	if err := exchange(s.conn, "a message while the grant lives"); err != nil {
		_ = s.conn.Close()
		return s, err
	}
	return s, nil
}

// connectionReadStatement is the start of the statement of AirlockConnection (requests.Machine), the
// read of a grant that every watch read begins with, by which a read row tells a watch read's
// backend from any other that waits on its lock. pg_stat_activity shows the first 1,023 bytes of a
// statement and no more (track_activity_query_size), and this one is longer.
const connectionReadStatement = "select p.grant_id, g.enrollment_id,"

// readHold is a lock that holds the watch reads of the run's own database: airlock_placeholders in
// access exclusive mode, the one mode a plain select waits on, and that table is the first of the
// connection read a watch read begins with. holder holds the lock in a transaction of its own;
// watcher reads, on a connection of its own and outside that transaction (pg_stat_activity keeps
// one reading for a whole transaction), the backends that wait on holder (pg_blocking_pids), and
// cancels their statements.
type readHold struct {
	holder, watcher *pgx.Conn
	tx              pgx.Tx
	pid             int32
	taken           time.Time
}

// connectOwn connects to the run's own database, REVOCATION_PROBE_DATABASE_URL, and answers the
// connection once the server names it REVOCATION_PROBE_DATABASE, the database the script made for
// this run, so no lock or cancel of a read row reaches another database.
func connectOwn(ctx context.Context, o options) (*pgx.Conn, error) {
	if o.databaseURL == "" || o.databaseName == "" {
		return nil, errors.New("the script named no database of the run's (REVOCATION_PROBE_DATABASE_URL, REVOCATION_PROBE_DATABASE)")
	}
	conn, err := pgx.Connect(ctx, o.databaseURL)
	if err != nil {
		return nil, fmt.Errorf("connect to the run's database: %w", err)
	}
	var name string
	if err := conn.QueryRow(ctx, "select current_database()").Scan(&name); err != nil || name != o.databaseName {
		_ = conn.Close(ctx)
		return nil, fmt.Errorf("REVOCATION_PROBE_DATABASE_URL reaches database %q, not the run's %q (the name's read: %s)", name, o.databaseName, errText(err))
	}
	return conn, nil
}

// holdReads takes the lock of a readHold.
func (w *airlockWorld) holdReads(ctx context.Context) (*readHold, error) {
	h := &readHold{}
	var err error
	if h.holder, err = connectOwn(ctx, w.o); err != nil {
		return nil, err
	}
	if h.watcher, err = connectOwn(ctx, w.o); err == nil {
		err = h.holder.QueryRow(ctx, "select pg_backend_pid()").Scan(&h.pid)
	}
	if err == nil {
		h.tx, err = h.holder.Begin(ctx)
	}
	if err == nil {
		_, err = h.tx.Exec(ctx, "lock table airlock_placeholders in access exclusive mode")
	}
	if err != nil {
		h.release(ctx)
		return nil, fmt.Errorf("lock airlock_placeholders in the run's database: %w", err)
	}
	h.taken = time.Now()
	return h, nil
}

// awaitRead waits, until by, for a backend of the run's database to wait on h's lock in the
// connection read a watch read begins with, and answers the pid of each such backend and when the
// first was seen.
func (h *readHold) awaitRead(ctx context.Context, by time.Time) ([]int32, time.Time, error) {
	var pids []int32
	var err error
	if until(ctx, time.Until(by), 10*time.Millisecond, func() bool {
		var rows pgx.Rows
		if rows, err = h.watcher.Query(ctx, `select pid from pg_stat_activity
			where datname = current_database() and $1::int = any(pg_blocking_pids(pid)) and starts_with(query, $2)`, h.pid, connectionReadStatement); err != nil {
			return true
		}
		pids, err = pgx.CollectRows(rows, pgx.RowTo[int32])
		return err != nil || len(pids) > 0
	}) && err == nil {
		return pids, time.Now(), nil
	}
	if err == nil {
		err = errors.New("no watch read of the grant waited on the lock of airlock_placeholders")
	}
	return nil, time.Time{}, err
}

// cancel cancels the statement of each of pids that still waits on h's lock in the run's database
// (pg_cancel_backend), and answers how many it cancelled.
func (h *readHold) cancel(ctx context.Context, pids []int32) (int, error) {
	cancelled := 0
	for _, pid := range pids {
		var done bool
		err := h.watcher.QueryRow(ctx, `select pg_cancel_backend(pid) from pg_stat_activity
			where pid = $1 and datname = current_database() and $2::int = any(pg_blocking_pids(pid))`, pid, h.pid).Scan(&done)
		if errors.Is(err, pgx.ErrNoRows) {
			continue
		}
		if err != nil {
			return cancelled, err
		}
		if done {
			cancelled++
		}
	}
	return cancelled, nil
}

// release ends the lock's transaction, which lets every read that waits on it go on, closes both
// connections, and answers when the lock was let go. It runs on a context of its own, so a run
// that is being stopped still lets the lock go.
func (h *readHold) release(ctx context.Context) time.Time {
	ctx, stop := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer stop()
	if h.tx != nil {
		_ = h.tx.Rollback(ctx)
	}
	released := time.Now()
	for _, conn := range []*pgx.Conn{h.holder, h.watcher} {
		if conn != nil {
			_ = conn.Close(ctx)
		}
	}
	return released
}

// delayedReadRow is airlock.ws.delayed-read-closes: a grant's WebSocket, opened, revoked and read
// from its last message on as socketRows does, whose watch read after the revocation waits
// readDelay on a lock in the run's database (readHold), from when the row first sees it wait. The
// socket must be open at the revocation's send and still end within carriedBound of it.
func (w *airlockWorld) delayedReadRow(ctx context.Context) {
	const id = "airlock.ws.delayed-read-closes"
	expected := fmt.Sprintf("with the watch read after the revocation held %s on a lock of airlock_placeholders in the run's database, taken before that read's earliest moment, the revoked grant's WebSocket, read from its last message on, is still open when the revocation is %s, and ends, with no close frame of any code, at most 10 s after that send", readDelay, phaseExpected)
	s, err := w.openRevocable(ctx)
	if err != nil {
		w.rep.add(id, false, expected, "the socket: "+err.Error(), nil)
		return
	}
	defer s.conn.Close()
	watch := watchSocket(s.conn)
	revoked := w.revokePhased(ctx, w.first, s)
	if !revoked.onPhase() {
		w.rep.add(id, false, expected, w.phaseWords(s, revoked), w.phase(s, revoked))
		return
	}
	earliest, latest := s.readAt(2, w.o.watchInterval)
	pause(ctx, time.Until(earliest.Add(-lockLead)))
	var waiting []int32
	var seen, released time.Time
	hold, err := w.holdReads(ctx)
	if err == nil {
		waiting, seen, err = hold.awaitRead(ctx, latest.Add(readBudget))
		if err == nil {
			pause(ctx, time.Until(seen.Add(readDelay)))
		}
		released = hold.release(ctx)
	}
	end := watch.await(revoked.sent.Add(carriedBound + 10*time.Second))
	detail := w.phase(s, revoked)
	detail["ended_after_seconds"], detail["ended_before_revocation"] = seconds(end.at.Sub(revoked.sent)), end.at.Before(revoked.sent)
	words := fmt.Sprintf("%s; the lock: %s", w.phaseWords(s, revoked), errText(err))
	ok := err == nil && endedOnTime(revoked, end)
	if hold != nil && err == nil {
		takenBefore, held := earliest.Sub(hold.taken), released.Sub(seen)
		ok = ok && takenBefore > 0 && held >= readDelay
		detail["lock_taken_before_read_seconds"], detail["read_held_seconds"], detail["waiting_reads"] = seconds(takenBefore), seconds(held), len(waiting)
		words += fmt.Sprintf(", taken %.3f s before the read's earliest moment; %d watch read waited on it, let go %.3f s after it was seen waiting", takenBefore.Seconds(), len(waiting), held.Seconds())
	}
	w.rep.check(id, ok, expected, fmt.Sprintf("%s; the socket %s: %s", words, endWords(end, revoked.sent), end), detail)
}

// failedReadRow is airlock.ws.failed-read-next-closes: a grant's WebSocket, opened and revoked as
// socketRows does, whose watch read after the revocation fails in the run's database: it waits on
// a lock there (readHold), and the row cancels its statement (pg_cancel_backend), so the broker's
// read answers an error that says nothing of the grant. That read ends no call: a second after the
// lock is let go, the socket still carries a message both ways. The next read, one interval on,
// is the next that succeeds, and it ends the socket: no earlier than its earliest moment, and
// within readBudget of its latest.
func (w *airlockWorld) failedReadRow(ctx context.Context) {
	const id = "airlock.ws.failed-read-next-closes"
	expected := fmt.Sprintf("with the watch read after the revocation, which is %s, cancelled in the run's database as it waits on a lock of airlock_placeholders, that read ends no call: the revoked grant's WebSocket still carries a message both ways a second after the lock is let go; the next watch read, one interval on, ends the socket with no close frame of any code, no earlier than its earliest moment and within %s of its latest", phaseExpected, readBudget)
	s, err := w.openRevocable(ctx)
	if err != nil {
		w.rep.add(id, false, expected, "the socket: "+err.Error(), nil)
		return
	}
	defer s.conn.Close()
	revoked := w.revokePhased(ctx, w.first, s)
	if !revoked.onPhase() {
		w.rep.add(id, false, expected, w.phaseWords(s, revoked), w.phase(s, revoked))
		return
	}
	failEarliest, failLatest := s.readAt(2, w.o.watchInterval)
	nextEarliest, nextLatest := s.readAt(3, w.o.watchInterval)
	pause(ctx, time.Until(failEarliest.Add(-lockLead)))
	cancelled := 0
	var waiting []int32
	hold, err := w.holdReads(ctx)
	if err == nil {
		waiting, _, err = hold.awaitRead(ctx, failLatest.Add(readBudget))
		if err == nil {
			cancelled, err = hold.cancel(ctx, waiting)
		}
		hold.release(ctx)
	}
	errAfter := errors.New("not reached")
	if err == nil {
		pause(ctx, time.Second)
		errAfter = exchange(s.conn, "a message after the failed watch read")
	}
	end := awaitEnd(s.conn, nextLatest.Add(readBudget+10*time.Second))
	detail := w.phase(s, revoked)
	detail["cancelled_reads"], detail["ended_after_revocation_seconds"] = cancelled, seconds(end.at.Sub(revoked.sent))
	detail["ended_after_next_read_seconds"] = []float64{seconds(end.at.Sub(nextLatest)), seconds(end.at.Sub(nextEarliest))}
	ok := err == nil && cancelled > 0 && errAfter == nil && end.cut() &&
		!end.at.Before(nextEarliest) && !end.at.After(nextLatest.Add(readBudget))
	words := fmt.Sprintf("%s; the lock: %s", w.phaseWords(s, revoked), errText(err))
	if hold != nil && err == nil {
		takenBefore := failEarliest.Sub(hold.taken)
		ok = ok && takenBefore > 0
		detail["lock_taken_before_read_seconds"] = seconds(takenBefore)
		words += fmt.Sprintf(", taken %.3f s before the read's earliest moment; %d of %d watch reads waiting on it cancelled", takenBefore.Seconds(), cancelled, len(waiting))
	}
	w.rep.check(id, ok, expected,
		fmt.Sprintf("%s; a message after the failed read: %s; the socket ended %.3f-%.3f s after the next read's latest and earliest moment: %s",
			words, errText(errAfter), end.at.Sub(nextLatest).Seconds(), end.at.Sub(nextEarliest).Seconds(), end), detail)
}

// protocolRows calls the live grant on a new connection of each proxy HTTP version, and the
// revoked grant on the connection of that version it kept from before its revocation. Every
// answer a version's case reads, the kept connection's first among them, must be in that version's
// Proto, so neither case passes over the other's protocol.
func (w *airlockWorld) protocolRows(ctx context.Context, revoked proxied, kept [2]keptConnection) {
	live, err := w.grantOf(ctx, w.second, "REVOCATION_SOCKET_B")
	var seen []string
	ok := err == nil && revoked.grant != ""
	for i, http2 := range []bool{false, true} {
		want := protoOf(http2)
		if !ok || kept[i].client == nil {
			ok = false
			seen = append(seen, want+": the revoked grant kept no connection of this version")
			continue
		}
		warm := kept[i].warm
		served := w.get(ctx, w.client(live, http2), live, http.MethodGet, socketHost, "/v1/probe")
		refused := w.get(ctx, kept[i].client, revoked, http.MethodGet, socketHost, "/v1/probe")
		seen = append(seen, fmt.Sprintf("%s: the kept connection opened with %s before the revocation; live %s, revoked on its kept connection (%t) %s",
			want, warm, served, refused.reused, refused))
		// The revoked grant's call is refused 407 on the connection it kept (the transport reused
		// it), or, where the proxy closed that connection, at the CONNECT of a new one, which Go's
		// transport reports as an error naming the proxy's 407; the row's words name both.
		atConnect := refused.err != nil && strings.Contains(refused.err.Error(), "Proxy Authentication Required")
		onKept := refused.status == http.StatusProxyAuthRequired && refused.proto == want && refused.reused
		if warm.status != http.StatusOK || warm.proto != want ||
			served.status != http.StatusOK || served.proto != want || served.forwarded != "true" || (!onKept && !atConnect) {
			ok = false
		}
	}
	w.rep.check("airlock.protocols.both-versions", ok,
		"over HTTP/1.1 and HTTP/2 inside the proxy's TLS, each answer in its own version's Proto: the revoked grant's kept connection opened with a 200 before the revocation, the live grant's call is forwarded, and the revoked grant's next call is refused 407 on its kept connection, or at the CONNECT of a new connection where the proxy closed the kept one",
		strings.Join(seen, "; ")+" "+errText(err), nil)
}

// --- Ended grants leave the value cache ------------------------------------------------------------

// entries is broker_airlock_value_entries on the broker's metrics port.
func (w *airlockWorld) entries(ctx context.Context) (float64, error) {
	return w.gauge(ctx, "broker_airlock_value_entries")
}

// evictRow keeps one proxy connection for a grant's call, revokes the grant through the broker's
// API on another connection, and holds the next call on the kept connection to a 407 that reports
// the one entry it removed, before 10 s from the revocation's send, and to the gauge's loss. Each
// of its three answers must be in the Proto of the version the row is for.
func (w *airlockWorld) evictRow(ctx context.Context, id, name string, http2 bool) {
	want := protoOf(http2)
	expected := "on the kept proxy connection, every answer in " + want + ", the first call after the revocation is refused 407 GRANT_NOT_LIVE with Cipher-Proxy-Values-Removed: 1 within 10 s of the revocation's send, the gauge loses exactly that one entry, and the call after it is refused with no header and no change"
	g, err := w.grantOf(ctx, w.second, name)
	if err != nil {
		w.rep.add(id, false, expected, "the grant: "+err.Error(), nil)
		return
	}
	c := w.client(g, http2)
	first := w.get(ctx, c, g, http.MethodGet, socketHost, "/v1/first")
	before, errBefore := w.entries(ctx)
	started := time.Now()
	errRevoke := w.b.revokeGrant(ctx, w.second, g.grant)
	second := w.get(ctx, c, g, http.MethodGet, socketHost, "/v1/second")
	took := time.Since(started)
	after, errAfter := w.entries(ctx)
	third := w.get(ctx, c, g, http.MethodGet, socketHost, "/v1/third")
	afterThird, errThird := w.entries(ctx)
	headerSays := -1
	if len(second.removed) == 1 {
		headerSays, _ = strconv.Atoi(second.removed[0])
	}
	thirdSays := 0
	if len(third.removed) == 1 {
		thirdSays, _ = strconv.Atoi(third.removed[0])
	}
	gaugeMatches := errBefore == nil && errAfter == nil && errThird == nil &&
		float64(headerSays) == before-after && float64(thirdSays) == after-afterThird
	inProto := first.proto == want && second.proto == want && third.proto == want
	w.rep.check(id,
		errRevoke == nil && inProto && first.status == http.StatusOK && second.status == http.StatusProxyAuthRequired && second.code == "GRANT_NOT_LIVE" &&
			second.reused && headerSays == 1 && took <= carriedBound && gaugeMatches && third.status == http.StatusProxyAuthRequired && third.reused &&
			len(third.removed) == 0,
		expected,
		fmt.Sprintf("first %s; revoked (%s), then on the same connection (%t) %s %.3f s after the revocation's send; broker_airlock_value_entries %v -> %v; then on the same connection (%t) %s, the gauge %v",
			first, errText(errRevoke), second.reused, second, took.Seconds(), before, after, third.reused, third, afterThird),
		map[string]any{"proto": want, "protos": []string{first.proto, second.proto, third.proto}, "removal_seconds": seconds(took),
			"entries_before": before, "entries_after": after, "entries_after_third": afterThird})
}

// unknownPlaceholderRow opens one CONNECT whose password is placeholder-shaped and no grant's: it
// is refused 407 with no removal header, and the gauge does not move.
func (w *airlockWorld) unknownPlaceholderRow(ctx context.Context) {
	expected := "a CONNECT whose password is a placeholder no grant holds is refused 407 with no Cipher-Proxy-Values-Removed, and the gauge does not move"
	before, errBefore := w.entries(ctx)
	status, removed, err := w.connect(ctx, placeholder.Prefix+"unknownunknownunknownunknown0001")
	after, errAfter := w.entries(ctx)
	w.rep.check("airlock.evict.unknown-placeholder",
		err == nil && errBefore == nil && errAfter == nil && status == http.StatusProxyAuthRequired && len(removed) == 0 && before == after,
		expected, fmt.Sprintf("the CONNECT answered %d with %s %v; broker_airlock_value_entries %v -> %v %s", status, removedHeader, removed, before, after, errText(err)), nil)
}

// connect writes one CONNECT of the socket host with password on a connection of its own.
func (w *airlockWorld) connect(ctx context.Context, password string) (int, []string, error) {
	return w.connectHost(ctx, password, socketHost)
}

// connectHost writes one CONNECT of host with password on a connection of its own.
func (w *airlockWorld) connectHost(ctx context.Context, password, host string) (int, []string, error) {
	var dialer net.Dialer
	conn, err := dialer.DialContext(ctx, "tcp", w.b.proxy)
	if err != nil {
		return 0, nil, err
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(20 * time.Second))
	target := net.JoinHostPort(host, "443")
	credential := base64.StdEncoding.EncodeToString([]byte("agent:" + password))
	if _, err := io.WriteString(conn, "CONNECT "+target+" HTTP/1.1\r\nHost: "+target+"\r\nProxy-Authorization: Basic "+credential+"\r\n\r\n"); err != nil {
		return 0, nil, err
	}
	answer, err := http.ReadResponse(bufio.NewReader(conn), &http.Request{Method: http.MethodConnect})
	if err != nil {
		return 0, nil, err
	}
	defer answer.Body.Close()
	_, _ = io.Copy(io.Discard, answer.Body)
	if w.shim {
		shim(answer)
	}
	return answer.StatusCode, answer.Header.Values(removedHeader), nil
}

// outsideProfileRow sends what a GitHub profile's own allow leaves out: a write, and a read that its
// kind allows and the profile alone refuses. Neither reaches the upstream, and a read inside the
// profile does.
func (w *airlockWorld) outsideProfileRow(ctx context.Context) {
	expected := "a read inside the profile's allow is forwarded; a write and a read outside it, the read one that its kind allows, are refused by the proxy, 403 REQUEST_NOT_ALLOWED not forwarded, and the upstream receives neither"
	g, err := w.grantOf(ctx, w.first, "REVOCATION_APP_NARROW")
	if err != nil {
		w.rep.add("airlock.outside-profile.refused", false, expected, "the grant: "+err.Error(), nil)
		return
	}
	refused := func(c call) bool {
		return c.status == http.StatusForbidden && c.forwarded == "false" && c.code == "REQUEST_NOT_ALLOWED"
	}
	c := w.client(g, false)
	inside := w.get(ctx, c, g, http.MethodGet, githubHost, mintPath)
	writesBefore, readsBefore := w.up.sent(githubHost, mintPath), w.up.sent(githubHost, "/user")
	write := w.get(ctx, c, g, http.MethodPost, githubHost, mintPath)
	read := w.get(ctx, c, g, http.MethodGet, githubHost, "/user")
	writes, reads := w.up.sent(githubHost, mintPath)-writesBefore, w.up.sent(githubHost, "/user")-readsBefore
	w.rep.check("airlock.outside-profile.refused",
		inside.status == http.StatusOK && inside.forwarded == "true" && refused(write) && refused(read) && writes == 0 && reads == 0,
		expected, fmt.Sprintf("GET %s %s; POST %s %s; GET /user %s; the upstream received %d writes and %d reads", mintPath, inside, mintPath, write, read, writes, reads), nil)
}

// --- Grant-isolated conditional GETs and the repeat counter -----------------------------------------

func (w *airlockWorld) etagRows(ctx context.Context) {
	expected := "two grants of one installation token share no validator: each grant's first GET carries none, each second GET carries its own grant's, and after GitHub's 304 each grant receives its own stored body"
	// A UTC hour that ends inside the four calls would make the second pair first GETs of a new
	// hour; the rows wait out an hour's last 90 s.
	if next := time.Now().UTC().Truncate(time.Hour).Add(time.Hour); time.Until(next) < 90*time.Second {
		pause(ctx, time.Until(next)+2*time.Second)
	}
	a, errA := w.grantOf(ctx, w.first, "GITHUB_READ")
	b, errB := w.grantOf(ctx, w.second, "GITHUB_READ")
	if errA != nil || errB != nil {
		w.rep.add("airlock.etag.grant-isolation", false, expected, "the grants: "+errText(errA)+"; "+errText(errB), nil)
		w.rep.add("airlock.etag.repeats", false, "two repeats in four calls", "not reached", nil)
		return
	}
	labels := func(repeat bool) string {
		return `{installation="` + strconv.Itoa(githubInstalled) + `",profile="GITHUB_READ",repeat="` + strconv.FormatBool(repeat) + `"}`
	}
	before, errBefore := w.b.metric(ctx, "broker_airlock_github_calls_total")
	clientA, clientB := w.client(a, false), w.client(b, false)
	seenBefore := len(w.up.gets())
	calls := []call{
		w.get(ctx, clientA, a, http.MethodGet, githubHost, etagPath),
		w.get(ctx, clientB, b, http.MethodGet, githubHost, etagPath),
		w.get(ctx, clientA, a, http.MethodGet, githubHost, etagPath),
		w.get(ctx, clientB, b, http.MethodGet, githubHost, etagPath),
	}
	after, errAfter := w.b.metric(ctx, "broker_airlock_github_calls_total")
	gets := w.up.gets()[seenBefore:]
	isolated := len(gets) == 4 && gets[0].validator == "" && gets[1].validator == "" &&
		gets[2].validator == gets[0].etag && gets[3].validator == gets[1].etag && gets[0].etag != gets[1].etag &&
		gets[2].status == http.StatusNotModified && gets[3].status == http.StatusNotModified &&
		gets[0].authorization == gets[1].authorization
	for _, c := range calls {
		if c.status != http.StatusOK {
			isolated = false
		}
	}
	// Each grant's first answer is the body GitHub stored under that grant's ETag, and its second,
	// answered from the proxy's cache after the 304, is that same body and not the other grant's.
	ownBodies := [2]bool{}
	if len(gets) == 4 {
		for i := range ownBodies {
			stored := w.up.bodyOf(gets[i].etag)
			ownBodies[i] = stored != "" && calls[i].body == stored && calls[i+2].body == stored
		}
	}
	isolated = isolated && ownBodies[0] && ownBodies[1]
	described := make([]string, len(gets))
	for i, get := range gets {
		described[i] = fmt.Sprintf("validator %q -> %d %s", get.validator, get.status, get.etag)
	}
	w.rep.check("airlock.etag.grant-isolation", isolated, expected,
		fmt.Sprintf("GitHub received [%s], the two grants' tokens one installation token: %t; the callers got %v; each second answer was its grant's own stored body: A %t, B %t",
			strings.Join(described, "; "), len(gets) >= 2 && gets[0].authorization == gets[1].authorization,
			[]int{calls[0].status, calls[1].status, calls[2].status, calls[3].status}, ownBodies[0], ownBodies[1]), nil)
	repeats := after[labels(true)] - before[labels(true)]
	firsts := after[labels(false)] - before[labels(false)]
	w.rep.check("airlock.etag.repeats", errBefore == nil && errAfter == nil && repeats == 2 && firsts == 2,
		"broker_airlock_github_calls_total counts the four GETs of GITHUB_READ on installation 7: two repeats and two first calls",
		fmt.Sprintf("the counter rose by %v with repeat=true and %v with repeat=false %s %s", repeats, firsts, errText(errBefore), errText(errAfter)),
		map[string]any{"repeats": repeats, "first_calls": firsts})
}
