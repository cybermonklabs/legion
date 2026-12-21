package main

import (
	"cmp"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"fmt"
	mathrand "math/rand/v2"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
)

// Each caller kind Dispatch's request line names (accesslog's Kind constants) is one the replay
// presents: a person by sign-in, an anonymous caller by none, a session by the credential its line
// names, the shared agent token by the endpoint's -token-file, and every other kind by the file of
// its own flag (mixCredentialFiles). A kind the server adds fails here by name until the replay
// presents it.
func TestEveryCallerKindTheRequestLineNamesIsPresented(t *testing.T) {
	pkg := readGoPackage(t, filepath.Join("..", "internal", "dispatch", "accesslog"))
	presented := map[string]string{mixPersonKind: "a person's sign-in", mixAnonymousKind: "no credential",
		accesslog.KindSession: "the credential its line names", accesslog.KindSharedToken: "the endpoint's -token-file"}
	for _, f := range mixCredentialFiles {
		presented[f.kind] = "-" + f.flag
	}
	kinds := 0
	for _, name := range sortedKeys(pkg.consts) {
		if !strings.HasPrefix(name, "Kind") {
			continue
		}
		kinds++
		if how, ok := presented[pkg.consts[name]]; ok {
			t.Logf("caller kind %s (accesslog.%s): %s", pkg.consts[name], name, how)
			continue
		}
		t.Errorf("Dispatch's request line names the caller kind %q (accesslog.%s), and the replay presents no credential of it", pkg.consts[name], name)
	}
	if kinds < len(presented) {
		t.Fatalf("UNKNOWN: read %d caller kinds of accesslog, fewer than the replay presents", kinds)
	}
}

// credentialTestMix is the mix fixture holding one route, the issue messages write, at one request a
// second, by caller kinds and the credentials its session requests named their session under.
func credentialTestMix(t *testing.T, kinds map[string]float64, credentials map[string]float64) mixDocument {
	t.Helper()
	doc, _, err := readMixFile(mixFixtureFile)
	if err != nil {
		t.Fatal(err)
	}
	const method, route = "POST", "/api/v1/issues/{key}/messages"
	class := classifyRoute(method, route)
	r := mixRoute{Method: method, Route: route, Family: class.Family, Kind: class.Kind, RequestsPerDay: 86400, Basis: mixBasisExact,
		CallerKinds: kinds, Peers: mixPeers{Credentials: map[string]mixCount{}}, AnswerBytes: mixBytes{P50: 100, P95: 1000}}
	for h := range r.RequestsPerHour {
		r.RequestsPerHour[h] = 3600
	}
	for kind, n := range credentials {
		r.Peers.Credentials[kind] = mixCount{Requests: n, Callers: 1}
	}
	doc.Routes = []mixRoute{r}
	return doc
}

// writeSecretFile writes b to name under dir, mode 600, and answers its path.
func writeSecretFile(t *testing.T, dir, name string, b []byte) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, b, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// TestTheReplayPresentsEachCallersCredentialAtTheDaysShares: each request presents the credential
// of the caller kind the named day's line gave it, and a session's request the credential the day's
// session requests named their session under, each at its share; a session's write names its
// session in the body under a bearer, and none under a broker token, which proves its own; every
// other agent kind's write names none, as its line named none.
func TestTheReplayPresentsEachCallersCredentialAtTheDaysShares(t *testing.T) {
	doc := credentialTestMix(t,
		map[string]float64{mixPersonKind: 10, accesslog.KindToken: 20, accesslog.KindBrokerToken: 10, accesslog.KindSession: 60},
		map[string]float64{accesslog.KindSharedToken: 50, accesslog.KindBrokerToken: 25, accesslog.KindToken: 25})
	rec, _, err := readCopyRecordPath(copyFixtureFile)
	if err != nil {
		t.Fatal(err)
	}
	s, err := planMixSetup(mixReplayOptions{rate: 1, sessions: 1, hour: mixHourDay, rngSeed: 1}, doc, "", rec, "", dryMixPools(64))
	if err != nil {
		t.Fatal(err)
	}
	var marker int64
	d := newMixDrawer(s, s.sessionIDs(), 1, func() int64 { marker++; return marker })
	r := mathrand.New(mathrand.NewPCG(5, 7))
	const draws = 40000
	got := map[string]int{}
	for range draws {
		req := d.draw(r)
		got[cmp.Or(req.credential, req.caller)]++
		body, _ := req.body.(map[string]any)
		_, named := body["actor"]
		wantNamed := req.caller == accesslog.KindSession && req.credential != accesslog.KindBrokerToken
		if named != wantNamed {
			t.Fatalf("a write of caller kind %s presenting %s names a session in its body %v, want %v", req.caller, req.credential, named, wantNamed)
		}
	}
	for presented, share := range map[string]float64{mixPersonKind: 0.10, accesslog.KindToken: 0.20 + 0.15,
		accesslog.KindBrokerToken: 0.10 + 0.15, accesslog.KindSharedToken: 0.30} {
		if n := float64(got[presented]) / draws; n < share-0.015 || n > share+0.015 {
			t.Errorf("%.3f of the requests present %s, want %.2f: %v", n, presented, share, got)
		}
	}
	if len(got) != 4 {
		t.Errorf("the requests present %v, want a person's sign-in, the personal token, the broker token and the shared token alone", got)
	}
	planned := planMix(s, time.Minute, requestStream)
	for presented := range planned.Presented {
		if got[presented] == 0 {
			t.Errorf("the dry plan counts requests presenting %s, which no draw presented: %v", presented, planned.Presented)
		}
	}
}

// pemOf is key in PEM, as SEC 1's EC PRIVATE KEY or PKCS #8's PRIVATE KEY.
func pemOf(t *testing.T, key *ecdsa.PrivateKey, pkcs8 bool) []byte {
	t.Helper()
	if pkcs8 {
		der, err := x509.MarshalPKCS8PrivateKey(key)
		if err != nil {
			t.Fatal(err)
		}
		return pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})
	}
	der, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: der})
}

// A run's plan is refused where its mix holds a credential the run holds none of, naming each
// credential, its entries and the flags that give it; the shared token and a person need none. A
// dry plan reads no credential. A broker token goes with its key, which is a P-256 key in either
// PEM form, and a mix whose session requests name no credential cannot be replayed faithfully.
func TestARunIsRefusedACredentialItHoldsNoneOf(t *testing.T) {
	dir := t.TempDir()
	doc := credentialTestMix(t,
		map[string]float64{mixPersonKind: 10, accesslog.KindToken: 20, accesslog.KindBrokerToken: 10, accesslog.KindSession: 60},
		map[string]float64{accesslog.KindSharedToken: 30, accesslog.KindBrokerToken: 30})
	b, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	o := mixReplayOptions{mixPath: writeSecretFile(t, dir, "mix.json", b), copyPath: copyFixtureFile, rate: 1, sessions: 1, hour: mixHourDay,
		rngSeed: 1, credentialFiles: map[string]string{}}
	_, err = newMixSetup(o, mixPools{})
	if err == nil {
		t.Fatal("a run of a mix holding personal and broker tokens was planned with no credential of either")
	}
	for _, want := range []string{accesslog.KindToken + ": ", "-personal-token-file", accesslog.KindBrokerToken + ": ", "-broker-token-file and -broker-key-file",
		"POST /api/v1/issues/{key}/messages"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("the refusal does not name %q: %v", want, err)
		}
	}
	for _, held := range []string{accesslog.KindSharedToken + ": ", mixPersonKind + ": "} {
		if strings.Contains(err.Error(), held) {
			t.Errorf("the refusal names %q, which the run holds: %v", held, err)
		}
	}
	if _, err := newMixSetup(o, dryMixPools(64)); err != nil {
		t.Errorf("a dry plan was refused for its credentials: %v", err)
	}

	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	o.credentialFiles[accesslog.KindToken] = writeSecretFile(t, dir, "personal-token", []byte("replay-personal-token\n"))
	o.credentialFiles[accesslog.KindBrokerToken] = writeSecretFile(t, dir, "broker-token", []byte("replay-broker-token\n"))
	for _, pkcs8 := range []bool{false, true} {
		o.brokerKeyFile = writeSecretFile(t, dir, fmt.Sprintf("broker-key-%v.pem", pkcs8), pemOf(t, key, pkcs8))
		s, err := newMixSetup(o, mixPools{})
		if err != nil {
			t.Fatalf("a run holding each credential its mix presents was refused (PKCS #8 key %v): %v", pkcs8, err)
		}
		if c := s.credentials[accesslog.KindToken]; c == nil || c.token != "replay-personal-token" || c.key != nil {
			t.Errorf("the personal token was read as %+v", c)
		}
		if c := s.credentials[accesslog.KindBrokerToken]; c == nil || c.token != "replay-broker-token" || c.key == nil || !c.key.Equal(key) {
			t.Errorf("the broker token was read as %+v, want its token and its key", c)
		}
	}
	o.brokerKeyFile = ""
	if _, err := newMixSetup(o, mixPools{}); err == nil || !strings.Contains(err.Error(), "-broker-key-file") {
		t.Errorf("a broker token with no key was taken, or refused without naming -broker-key-file: %v", err)
	}
	other, err := ecdsa.GenerateKey(elliptic.P384(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	o.brokerKeyFile = writeSecretFile(t, dir, "broker-key-p384.pem", pemOf(t, other, true))
	if _, err := newMixSetup(o, mixPools{}); err == nil || !strings.Contains(err.Error(), "P-256") {
		t.Errorf("a broker key on P-384 was taken, or refused without naming P-256: %v", err)
	}

	fixture := mixReplayOptions{mixPath: mixFixtureFile, copyPath: copyFixtureFile, rate: 1, sessions: 1, hour: mixHourDay, rngSeed: 1}
	if _, err := newMixSetup(fixture, mixPools{}); err == nil || !strings.Contains(err.Error(), mixUnnamedCredential) {
		t.Errorf("a mix whose session requests name no credential was planned for a run, or refused without saying so: %v", err)
	}
}

// credentialLogLines are the lines a server's logger has written to b so far (stubchat_test.go's
// lockedBuffer).
func credentialLogLines(b *lockedBuffer) []string {
	written := strings.TrimSpace(b.String())
	if written == "" {
		return nil
	}
	return strings.Split(written, "\n")
}

// accessLineField is the value of field in a text handler's request line, "" where it has none.
func accessLineField(line, field string) string {
	m := regexp.MustCompile(`(?:^| )` + regexp.QuoteMeta(field) + `=("(?:[^"\\]|\\.)*"|\S*)`).FindStringSubmatch(line)
	if m == nil {
		return ""
	}
	if strings.HasPrefix(m[1], `"`) {
		var v string
		if json.Unmarshal([]byte(m[1]), &v) == nil {
			return v
		}
	}
	return m[1]
}
