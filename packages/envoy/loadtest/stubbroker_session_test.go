package main

import (
	"bufio"
	"crypto/tls"
	"crypto/x509"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	jose "github.com/go-jose/go-jose/v4"

	"github.com/sjawhar/envoy/internal/dispatch/brokertokens"
	"github.com/sjawhar/envoy/loadtest/githubfake"
)

const testBrokerBearer = "dispatch-account"

func stubBrokerListening(t *testing.T, addr string, broker *stubBroker, certificate *tls.Certificate) (string, *http.Server) {
	t.Helper()
	broker.lg = log.New(io.Discard, "", 0)
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	server := &http.Server{Handler: broker.handler(), ReadHeaderTimeout: 10 * time.Second}
	if certificate == nil {
		go func() { _ = server.Serve(ln) }()
	} else {
		server.TLSConfig = &tls.Config{Certificates: []tls.Certificate{*certificate}, MinVersion: tls.VersionTLS12}
		go func() { _ = server.ServeTLS(ln, "", "") }()
	}
	t.Cleanup(func() { _ = server.Close() })
	return ln.Addr().String(), server
}

// TestTheServersBrokerClientIsServedEachMergeBotProfileAtTheStandIns: the merge bot's own client of
// the broker (brokertokens.Client), as the copy runs it, opens a session over https at the stand-in
// with an identity token the identity stand-in mints, for an access token of its metadata server,
// and is released each of the bot's profiles, with which it reads the repository at the GitHub fake
// through the airlock proxy. A profile the bot has no grant of is denied by name. A stand-in started
// anew on the same address, as cluster.sh does before each replay, keeps the certificate and serves
// the session the client holds already.
func TestTheServersBrokerClientIsServedEachMergeBotProfileAtTheStandIns(t *testing.T) {
	fake, err := githubfake.New(githubfake.Options{Repositories: []string{"acme/widgets"}, Latency: githubfake.LatencyNone})
	if err != nil {
		t.Fatal(err)
	}
	github := httptest.NewServer(fake)
	t.Cleanup(github.Close)
	at, err := url.Parse(github.URL)
	if err != nil {
		t.Fatal(err)
	}
	identity := newStubIdentity(stubIdentityGoogleIssuer, testSignInClient, testSignInSecret, testSignInDomain, mustStandInKey(t, jose.RS256))
	iam := httptest.NewServer(identity)
	t.Cleanup(iam.Close)
	metadata := httptest.NewServer(http.HandlerFunc(identity.metadata))
	t.Cleanup(metadata.Close)
	t.Setenv("GCE_METADATA_HOST", strings.TrimPrefix(metadata.URL, "http://"))

	dir := filepath.Join(t.TempDir(), "stub-broker")
	certificate, err := standInKeptCertificate(dir, []string{"127.0.0.1"}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	newBroker := func() *stubBroker { return &stubBroker{token: testBrokerBearer, github: at} }
	secureAddr, secure := stubBrokerListening(t, "127.0.0.1:0", newBroker(), &certificate)
	proxyAddr, proxy := stubBrokerListening(t, "127.0.0.1:0", newBroker(), nil)

	roots := x509.NewCertPool()
	certPEM, err := os.ReadFile(filepath.Join(dir, "cert.pem"))
	if err != nil || !roots.AppendCertsFromPEM(certPEM) {
		t.Fatalf("the kept certificate is no PEM certificate: %v", err)
	}
	transport := &http.Transport{TLSClientConfig: &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12}}
	t.Cleanup(transport.CloseIdleConnections)
	client, err := brokertokens.New(brokertokens.Config{
		BrokerURL: "https://" + secureAddr, ProxyURL: "http://" + proxyAddr, CAFile: filepath.Join(dir, "cert.pem"),
		IAMCredentialsURL: iam.URL, HTTP: &http.Client{Transport: transport},
	})
	if err != nil {
		t.Fatal(err)
	}
	if refused := client.Probe(t.Context(), github.URL, []string{"acme/widgets"}, brokertokens.Profiles); len(refused) != 0 {
		t.Fatalf("the stand-ins refused the bot's profiles: %v", refused)
	}
	reads := 0
	for _, routes := range fake.Counts().Requests {
		for _, n := range routes {
			reads += n
		}
	}
	if reads != len(brokertokens.Profiles) || fake.Counts().Unhandled != 0 {
		t.Errorf("the fake counted %+v; want the repository read once through each of the %d profiles", fake.Counts().Requests, len(brokertokens.Profiles))
	}
	if _, err := client.Grant(t.Context(), "GITHUB_ANOTHER"); err == nil || !strings.Contains(err.Error(), "the stand-in serves the merge bot's profiles alone") {
		t.Errorf("a profile the merge bot does not ask for was granted, or refused otherwise than by the stand-in's words: %v", err)
	}

	before, err := client.Grant(t.Context(), brokertokens.GITHUB_MERGE_BOT_STAGE)
	if err != nil {
		t.Fatal(err)
	}
	_ = secure.Close()
	_ = proxy.Close()
	transport.CloseIdleConnections()
	kept, err := standInKeptCertificate(dir, []string{"127.0.0.1"}, time.Now())
	if err != nil || !slices.Equal(kept.Certificate[0], certificate.Certificate[0]) {
		t.Fatalf("a restart made another certificate, or none: %v", err)
	}
	stubBrokerListening(t, secureAddr, newBroker(), &kept)
	stubBrokerListening(t, proxyAddr, newBroker(), nil)
	identity.machineToken = "no caller holds it"
	if refused := client.Probe(t.Context(), github.URL, []string{"acme/widgets"}, []string{brokertokens.GITHUB_MERGE_BOT_STAGE}); len(refused) != 0 {
		t.Errorf("the stand-in started anew refused the grant released before it: %v", refused)
	}
	if after, err := client.Grant(t.Context(), brokertokens.GITHUB_DISPATCH_CHECKS); err != nil || after.Placeholder == before.Placeholder {
		t.Errorf("the stand-in started anew answered %v, or one placeholder for two profiles", err)
	}
}

// TestTheBrokerStandInsProxyCarriesAGrantedReadToTheFakeAlone: as the airlock proxy refuses them, a
// request without a released placeholder and a CONNECT are refused 407, and a request to any host
// but the fake's 403, so nothing of the copy's leaves through it.
func TestTheBrokerStandInsProxyCarriesAGrantedReadToTheFakeAlone(t *testing.T) {
	t.Parallel()
	github := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Proxy-Authorization") != "" {
			t.Error("the proxy sent the fake its own credential")
		}
		_, _ = io.WriteString(w, "the fake")
	}))
	t.Cleanup(github.Close)
	at, err := url.Parse(github.URL)
	if err != nil {
		t.Fatal(err)
	}
	broker := &stubBroker{token: testBrokerBearer, github: at}
	addr, _ := stubBrokerListening(t, "127.0.0.1:0", broker, nil)
	granted := url.UserPassword("airlock", broker.placeholder(brokertokens.GITHUB_MERGE_BOT_STAGE))
	for _, c := range []struct {
		name, method, target string
		user                 *url.Userinfo
		status               int
	}{
		{"a granted read of the fake", http.MethodGet, github.URL + "/repos/acme/widgets", granted, http.StatusOK},
		{"a read with no placeholder", http.MethodGet, github.URL + "/repos/acme/widgets", nil, http.StatusProxyAuthRequired},
		{"a read with another placeholder", http.MethodGet, github.URL + "/repos/acme/widgets", url.UserPassword("airlock", stubBrokerPlaceholder+"0"), http.StatusProxyAuthRequired},
		{"a granted read of another host", http.MethodGet, "http://another.invalid/repos/acme/widgets", granted, http.StatusForbidden},
		{"a granted tunnel", http.MethodConnect, "api.github.com:443", granted, http.StatusProxyAuthRequired},
	} {
		conn, err := net.Dial("tcp", addr)
		if err != nil {
			t.Fatal(err)
		}
		request := &http.Request{Method: c.method, URL: &url.URL{Opaque: c.target}, Host: strings.TrimPrefix(github.URL, "http://"), Header: http.Header{}, Proto: "HTTP/1.1", ProtoMajor: 1, ProtoMinor: 1}
		if c.user != nil {
			password, _ := c.user.Password()
			basic := http.Request{Header: http.Header{}}
			basic.SetBasicAuth(c.user.Username(), password)
			request.Header.Set("Proxy-Authorization", basic.Header.Get("Authorization"))
		}
		if err := request.Write(conn); err != nil {
			t.Fatal(err)
		}
		response, err := http.ReadResponse(bufio.NewReader(conn), request)
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if response.StatusCode != c.status {
			t.Errorf("%s was answered %s; want %d", c.name, response.Status, c.status)
		}
		_ = response.Body.Close()
		_ = conn.Close()
	}
}

// TestTheBrokerStandInRefusesASessionItWasNotProved: a call of the session's routes that carries no
// proof of its key, and a trade of no identity token of the bot's account, are refused, so the copy's
// client is held to what production's broker holds it to.
func TestTheBrokerStandInRefusesASessionItWasNotProved(t *testing.T) {
	t.Parallel()
	addr, _ := stubBrokerListening(t, "127.0.0.1:0", &stubBroker{token: testBrokerBearer}, nil)
	client := &http.Client{Transport: &http.Transport{DisableKeepAlives: true}}
	for _, c := range []struct {
		path   string
		status int
		says   string
	}{
		{"/v1/oauth/token", http.StatusBadRequest, "invalid_dpop_proof"},
		{"/v1/enrollments", http.StatusUnauthorized, "PROOF_INVALID"},
		{"/v1/enrollments/" + stubBrokerEnrollmentID + "key/renew", http.StatusUnauthorized, "PROOF_INVALID"},
		{"/v1/requests", http.StatusUnauthorized, "PROOF_INVALID"},
		{"/v1/grants/" + stubBrokerGrantID + brokertokens.GITHUB_MERGE_BOT_STAGE + "/values", http.StatusUnauthorized, "PROOF_INVALID"},
	} {
		request, err := http.NewRequestWithContext(t.Context(), http.MethodPost, "http://"+addr+c.path, strings.NewReader("{}"))
		if err != nil {
			t.Fatal(err)
		}
		request.Header.Set("Authorization", "Bearer "+testBrokerBearer)
		response, err := client.Do(request)
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(response.Body)
		_ = response.Body.Close()
		if response.StatusCode != c.status || !strings.Contains(string(body), c.says) {
			t.Errorf("POST %s with no proof was answered %d %s; want %d %s", c.path, response.StatusCode, body, c.status, c.says)
		}
	}
	key := mustStandInKey(t, jose.RS256)
	for says, claims := range map[string]map[string]any{
		"another audience": {"aud": "https://another.invalid", "email": brokertokens.Account},
		"no entry lists":   {"aud": stubBrokerAudience, "email": "another@example.invalid"},
	} {
		token, err := key.sign(claims)
		if err != nil {
			t.Fatal(err)
		}
		if err := stubBrokerWriterToken(token); err == nil || !strings.Contains(err.Error(), says) {
			t.Errorf("an identity token with the claims %v was taken, or refused otherwise than %q: %v", claims, says, err)
		}
	}
}

// TestStubBrokerArgsOfTheMergeBotsSession: the https address needs the directory its certificate is
// kept in, a kept certificate that covers another name is refused rather than made anew, and the fake
// is an absolute http URL.
func TestStubBrokerArgsOfTheMergeBotsSession(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	token := filepath.Join(dir, "token")
	if err := os.WriteFile(token, []byte(testBrokerBearer+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	opts, err := stubBrokerArgs([]string{"-token-file", token, "-tls-listen", "0.0.0.0:8449", "-tls-dir", dir, "-host", "stub-broker.ns.svc", "-github-fake", "http://github-fake.ns.svc:9022"})
	if err != nil || opts.tlsListen != "0.0.0.0:8449" || opts.tlsDir != dir || !slices.Equal(opts.hosts, []string{"stub-broker.ns.svc"}) || opts.github.Host != "github-fake.ns.svc:9022" {
		t.Errorf("the merge bot's flags gave %+v and %v", opts, err)
	}
	for says, args := range map[string][]string{
		"-tls-dir":                {"-tls-listen", "0.0.0.0:8449"},
		"no absolute http URL":    {"-github-fake", "github-fake.ns.svc:9022"},
		"-github-fake https://gh": {"-github-fake", "https://gh"},
	} {
		if _, err := stubBrokerArgs(append([]string{"-token-file", token}, args...)); err == nil || !strings.Contains(err.Error(), says) {
			t.Errorf("stub-broker %v was taken, or refused otherwise than %q: %v", args, says, err)
		}
	}
	if _, err := standInKeptCertificate(dir, []string{"stub-broker.ns.svc"}, time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, err := standInKeptCertificate(dir, []string{"stub-broker.other.svc"}, time.Now()); err == nil || !strings.Contains(err.Error(), dir) {
		t.Errorf("a kept certificate that covers another name was taken, or refused without its directory: %v", err)
	}
}

// TestTheIdentityStandInMintsForItsOwnMachineAlone: the metadata server answers its token only to a
// request that carries Google's header, and IAM Credentials mints an identity token only for that
// token's bearer and for a request that names an audience and the account's email.
func TestTheIdentityStandInMintsForItsOwnMachineAlone(t *testing.T) {
	t.Parallel()
	stub := newStubIdentity(stubIdentityGoogleIssuer, testSignInClient, testSignInSecret, testSignInDomain, mustStandInKey(t, jose.RS256))
	ask := func(handler http.HandlerFunc, method, path, body string, header http.Header) *httptest.ResponseRecorder {
		request := httptest.NewRequest(method, path, strings.NewReader(body))
		request.Header = header
		recorder := httptest.NewRecorder()
		handler(recorder, request)
		return recorder
	}
	if got := ask(stub.metadata, http.MethodGet, stubIdentityMetadataPath, "", http.Header{}); got.Code != http.StatusNotFound {
		t.Errorf("a read of the metadata server without its header was answered %d", got.Code)
	}
	if got := ask(stub.metadata, http.MethodGet, stubIdentityMetadataPath, "", http.Header{"Metadata-Flavor": {"Google"}}); got.Code != http.StatusOK || !strings.Contains(got.Body.String(), stub.machineToken) {
		t.Errorf("the metadata server answered %d %s, want the machine's token", got.Code, got.Body)
	}
	mint := stubIdentityAccountsPath + brokertokens.Account + stubIdentityIDTokenVerb
	bearer := http.Header{"Authorization": {"Bearer " + stub.machineToken}}
	for _, c := range []struct {
		name, body string
		header     http.Header
		status     int
	}{
		{"the machine's bearer", `{"audience":"` + stubBrokerAudience + `","includeEmail":true}`, bearer, http.StatusOK},
		{"another bearer", `{"audience":"` + stubBrokerAudience + `","includeEmail":true}`, http.Header{"Authorization": {"Bearer another"}}, http.StatusUnauthorized},
		{"no audience", `{"includeEmail":true}`, bearer, http.StatusBadRequest},
		{"no email", `{"audience":"` + stubBrokerAudience + `"}`, bearer, http.StatusBadRequest},
	} {
		if got := ask(stub.ServeHTTP, http.MethodPost, mint, c.body, c.header); got.Code != c.status {
			t.Errorf("an identity token asked for with %s was answered %d %s; want %d", c.name, got.Code, got.Body, c.status)
		}
	}
	opts, err := stubIdentityArgs([]string{"-describe", "-metadata-listen", "0.0.0.0:8447", "-host", "iamcredentials.googleapis.com"})
	if err != nil || opts.metadataListen != "0.0.0.0:8447" || !slices.Equal(opts.hosts, []string{"accounts.google.com", "iamcredentials.googleapis.com"}) {
		t.Errorf("the merge bot's flags gave %+v and %v", opts, err)
	}
}
