package envoyload

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"golang.org/x/oauth2"

	"github.com/sjawhar/envoy/internal/cipher/ciphertest"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipherclient"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// Fan-out's own reader of Dispatch's membership route (store.DispatchVisibility) reads each
// project the stand-in names public as public under the stand-in's bearer, and reads no
// visibility of a project the stand-in does not name, or under another bearer.
func TestFanoutsVisibilityReaderReadsTheStandInsPublicProjects(t *testing.T) {
	t.Parallel()
	standIn, err := NewBrokerStandIn(BrokerStandInConfig{BearerToken: standInBearer(), PublicProjects: []string{"LOAD"}})
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(standIn)
	t.Cleanup(server.Close)
	reader := func(bearer string) *store.DispatchVisibility {
		file := filepath.Join(t.TempDir(), "dispatch-bearer")
		if err := os.WriteFile(file, []byte(bearer), 0o600); err != nil {
			t.Fatal(err)
		}
		return store.NewDispatchVisibility(server.URL, ciphertoken.NewAccountToken("ENVOY_FANOUT_DISPATCH_TOKEN_FILE", file), nil)
	}
	ctx := testwait.Context(t)
	read, err := reader(standInBearer()).Visibility(ctx, "LOAD")
	if err != nil || read.Visibility != native.ProjectVisibilityPublic {
		t.Fatalf("the reader read LOAD as %+v, %v; want public", read, err)
	}
	if read, err := reader(standInBearer()).Visibility(ctx, "OTHER"); err == nil {
		t.Errorf("the reader read OTHER, which the stand-in names no visibility for, as %+v", read)
	}
	if read, err := reader("another-bearer").Visibility(ctx, "LOAD"); err == nil {
		t.Errorf("the reader read LOAD under another bearer as %+v", read)
	}
}

// captureFixtures is this package's one -capture flag: a test that captures a real system's
// answers writes its fixtures under it, and otherwise holds the committed fixtures to that system.
var captureFixtures = flag.Bool("capture", false, "write captured fixtures from real rigs")

// introspectionFixtures are the broker's captured introspection answers, each in
// testdata/introspection-<name>.json: a live session token's, a live token of another project's
// session (the edge's), a revoked token's and the answer to a token the broker never issued.
var introspectionFixtures = []string{"active", "edge", "inactive", "unknown"}

// introspectionCaptureCommand is the command that captures the fixtures, run in packages/envoy.
const introspectionCaptureCommand = `BROKER_TEST_DATABASE_URL=<a Postgres the test may create databases in> go test -count=1 -run '^TestCaptureTheBrokersIntrospectionAnswers$' ./loadtest/envoyload -capture`

// introspectionFixturePath is the fixture of the answer name.
func introspectionFixturePath(name string) string {
	return filepath.Join("testdata", "introspection-"+name+".json")
}

// introspectionManifest is testdata/introspection-manifest.json: the command that captured the
// fixtures, from which rig, when, and each fixture's path, what it is and its SHA-256.
type introspectionManifest struct {
	Command    string                       `json:"command"`
	Source     string                       `json:"source"`
	CapturedAt string                       `json:"captured_at"`
	Fixtures   []introspectionManifestEntry `json:"fixtures"`
}

// introspectionManifestEntry is one fixture of the manifest. PerRunFields are the fields whose
// values each capture draws anew: the token's expiry and its key's thumbprint.
type introspectionManifestEntry struct {
	Path         string   `json:"path"`
	Identity     string   `json:"identity"`
	SHA256       string   `json:"sha256"`
	PerRunFields []string `json:"per_run_fields,omitempty"`
}

// introspectionIdentities says what each fixture's token is.
var introspectionIdentities = map[string]string{
	"active":   "the token a pod of ciphertest.ExchangeAccount traded for, introspected at once",
	"edge":     "the token a pod of ciphertest.OtherProjectAccount traded for, introspected at once: another project's session, as an edge listener serves one",
	"inactive": "the token a pod of ciphertest.ExchangeAccount traded for, revoked at POST /v1/oauth/revoke, then introspected",
	"unknown":  "a token the broker never issued",
}

// brokerPostForm posts form to target through client, with bearer where it is not empty, and
// answers the status and the body.
func brokerPostForm(t *testing.T, client *http.Client, target, bearer string, form url.Values) (int, []byte, http.Header) {
	t.Helper()
	request, err := http.NewRequestWithContext(testwait.Context(t), http.MethodPost, target, strings.NewReader(form.Encode()))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if bearer != "" {
		request.Header.Set("Authorization", "Bearer "+bearer)
	}
	response, err := client.Do(request)
	if err != nil {
		t.Fatalf("POST %s: %v", target, err)
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatalf("read the answer of POST %s: %v", target, err)
	}
	return response.StatusCode, body, response.Header
}

// brokerTrade is one trade at rig's token endpoint as a pod of account makes it: its subject
// token, naming no session, proved with a fresh key through cipherclient's DPoP signer, as
// ciphertest's own test trades. It answers the access token the trade minted.
func brokerTrade(t *testing.T, rig *ciphertest.Rig, account string) string {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	form := url.Values{
		"grant_type":         {cipherclient.GrantTypeTokenExchange},
		"client_id":          {oauthwire.ExchangeClientID},
		"subject_token":      {rig.MintSubjectToken(t, account, uuid.NewString())},
		"subject_token_type": {oauthwire.SubjectTokenTypeKubernetes},
	}
	proved := &http.Client{Transport: cipherclient.NewDPoPTransport(key, http.DefaultTransport)}
	status, body, _ := brokerPostForm(t, proved, rig.URL+cipherclient.TokenPath, "", form)
	var answer oauth2.Token
	if err := json.Unmarshal(body, &answer); err != nil || status != http.StatusOK || answer.AccessToken == "" {
		t.Fatalf("%s's trade = %d %s, want 200 and a token", account, status, body)
	}
	return answer.AccessToken
}

// brokerIntrospect is the broker's answer to token, byte for byte, asked as the listener asks:
// POST /v1/oauth/introspect with the token in a form, presenting the rig's ListenerToken. It
// fails t on any status but 200, and on an answer Rig.Introspect reads otherwise.
func brokerIntrospect(t *testing.T, rig *ciphertest.Rig, token string) []byte {
	t.Helper()
	status, body, _ := brokerPostForm(t, http.DefaultClient, rig.URL+brokerIntrospectPath, rig.ListenerToken, url.Values{"token": {token}})
	if status != http.StatusOK {
		t.Fatalf("POST %s = %d %s, want 200", brokerIntrospectPath, status, body)
	}
	answer, err := decodeIntrospection(body)
	if err != nil {
		t.Fatalf("the broker's answer %s is no introspection: %v", body, err)
	}
	if read := rig.Introspect(t, token); !reflect.DeepEqual(read, answer) {
		t.Fatalf("the broker answered %s, which Rig.Introspect reads as %+v", body, read)
	}
	return body
}

// decodeIntrospection reads data as exactly one oauthwire.Introspection, refusing a field the
// struct does not declare.
func decodeIntrospection(data []byte) (oauthwire.Introspection, error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	var answer oauthwire.Introspection
	if err := dec.Decode(&answer); err != nil {
		return oauthwire.Introspection{}, err
	}
	if dec.More() {
		return oauthwire.Introspection{}, errors.New("more than one value")
	}
	return answer, nil
}

// encodeLikeBroker is answer as the broker's route writes it (internal/cipher/api's writeJSON).
func encodeLikeBroker(t *testing.T, answer any) []byte {
	t.Helper()
	var b bytes.Buffer
	if err := json.NewEncoder(&b).Encode(answer); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// checkBrokerAnswer holds data, the broker's answer name, to its kind: one introspection whose
// encoding is data exactly, and for each name the identity its token is.
func checkBrokerAnswer(t *testing.T, name string, data []byte) oauthwire.Introspection {
	t.Helper()
	answer, err := decodeIntrospection(data)
	if err != nil {
		t.Fatalf("answer %s, %s, is no introspection: %v", name, data, err)
	}
	if encoded := encodeLikeBroker(t, answer); !bytes.Equal(encoded, data) {
		t.Errorf("answer %s is %q, which the broker's encoding writes as %q", name, data, encoded)
	}
	var holds bool
	switch name {
	case "active":
		holds = answer.Active && answer.Session == ciphertest.ExchangeSession && slices.Equal(answer.Projects, []string{ciphertest.ExchangeProject}) && answer.Thumbprint != ""
	case "edge":
		holds = answer.Active && answer.Session == ciphertest.OtherProjectSession && slices.Equal(answer.Projects, []string{ciphertest.OtherProject}) && answer.Thumbprint != ""
	case "inactive", "unknown":
		holds = reflect.DeepEqual(answer, oauthwire.Introspection{})
	}
	if !holds {
		t.Errorf("answer %s is %+v, which is not %s", name, answer, introspectionIdentities[name])
	}
	return answer
}

// readIntrospectionFixture is the committed fixture of the answer name.
func readIntrospectionFixture(t *testing.T, name string) []byte {
	t.Helper()
	data, err := os.ReadFile(introspectionFixturePath(name))
	if err != nil {
		t.Fatalf("read the broker's captured answer %s (%s captures it): %v", name, introspectionCaptureCommand, err)
	}
	return data
}

// TestCaptureTheBrokersIntrospectionAnswers: ciphertest's rig, the real broker over a real
// Postgres, answers its introspection for a live session token, a live token of another project's
// session, a revoked token and a token it never issued. Under -capture the answers, byte for byte,
// are written to testdata/introspection-*.json with the manifest of the capture; otherwise the
// committed fixtures are held to the rig's answers: the same fields with the same values, but for
// the token's expiry and its key's thumbprint, which each trade draws anew and which the live
// answer holds in their form. The rig skips the test where BROKER_TEST_DATABASE_URL is unset.
func TestCaptureTheBrokersIntrospectionAnswers(t *testing.T) {
	t.Parallel()
	rig := ciphertest.NewRig(t)
	revoked := brokerTrade(t, rig, ciphertest.ExchangeAccount)
	live := map[string][]byte{
		"active": brokerIntrospect(t, rig, brokerTrade(t, rig, ciphertest.ExchangeAccount)),
		"edge":   brokerIntrospect(t, rig, brokerTrade(t, rig, ciphertest.OtherProjectAccount)),
	}
	if status, body, _ := brokerPostForm(t, http.DefaultClient, rig.URL+"/v1/oauth/revoke", rig.UIToken,
		url.Values{"token": {revoked}, "client_id": {oauthwire.ExchangeClientID}}); status != http.StatusOK {
		t.Fatalf("POST /v1/oauth/revoke = %d %s, want 200", status, body)
	}
	live["inactive"] = brokerIntrospect(t, rig, revoked)
	live["unknown"] = brokerIntrospect(t, rig, "unknown-"+uuid.NewString())
	asked := time.Now()
	for _, name := range introspectionFixtures {
		checkBrokerAnswer(t, name, live[name])
	}
	if t.Failed() {
		t.FailNow()
	}

	if *captureFixtures {
		manifest := introspectionManifest{
			Command:    introspectionCaptureCommand,
			Source:     "internal/cipher/ciphertest.NewRig: the broker's own handlers over a Postgres the test made; each answer as POST /v1/oauth/introspect wrote it, presenting the rig's ListenerToken",
			CapturedAt: asked.UTC().Format(time.RFC3339),
		}
		for _, name := range introspectionFixtures {
			path := introspectionFixturePath(name)
			if err := os.WriteFile(path, live[name], 0o644); err != nil {
				t.Fatal(err)
			}
			sum := sha256.Sum256(live[name])
			entry := introspectionManifestEntry{Path: filepath.ToSlash(path), Identity: introspectionIdentities[name], SHA256: hex.EncodeToString(sum[:])}
			if name == "active" || name == "edge" {
				entry.PerRunFields = []string{"exp", "jkt"}
			}
			manifest.Fixtures = append(manifest.Fixtures, entry)
		}
		data, err := json.MarshalIndent(manifest, "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join("testdata", "introspection-manifest.json"), append(data, '\n'), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}

	for _, name := range introspectionFixtures {
		fixture := readIntrospectionFixture(t, name)
		checkBrokerAnswer(t, name, fixture)
		compareBrokerAnswer(t, name, fixture, live[name], asked)
	}
}

// compareBrokerAnswer holds fixture, a committed answer, to live, the rig's answer of the same
// kind asked at asked: the same fields, each with the same value but exp and jkt, which live
// holds in their form: an expiry within the rig's fifteen-minute access tokens of asked, and the
// base64url SHA-256 thumbprint RFC 7638 spells.
func compareBrokerAnswer(t *testing.T, name string, fixture, live []byte, asked time.Time) {
	t.Helper()
	var want, got map[string]any
	if err := json.Unmarshal(fixture, &want); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(live, &got); err != nil {
		t.Fatal(err)
	}
	keys := func(m map[string]any) []string {
		out := make([]string, 0, len(m))
		for k := range m {
			out = append(out, k)
		}
		slices.Sort(out)
		return out
	}
	if !slices.Equal(keys(want), keys(got)) {
		t.Errorf("answer %s: the fixture has fields %v, the rig's answer %v", name, keys(want), keys(got))
	}
	for field, value := range want {
		if field == "exp" || field == "jkt" {
			continue
		}
		if !reflect.DeepEqual(value, got[field]) {
			t.Errorf("answer %s: the fixture's %s is %v, the rig's %v", name, field, value, got[field])
		}
	}
	if exp, ok := got["exp"].(float64); ok {
		if at := time.Unix(int64(exp), 0); at.Before(asked.Add(-time.Minute)) || at.After(asked.Add(16*time.Minute)) {
			t.Errorf("answer %s: the rig's token expires at %v, not within its fifteen minutes of %v", name, at, asked)
		}
	}
	if jkt, ok := got["jkt"].(string); ok {
		if raw, err := base64.RawURLEncoding.DecodeString(jkt); err != nil || len(raw) != sha256.Size {
			t.Errorf("answer %s: the rig's jkt %q is no base64url SHA-256 thumbprint", name, jkt)
		}
	}
}

// standInIntrospect asks the stand-in at base about token, presenting bearer where it is not
// empty, and sending no token where token is empty.
func standInIntrospect(t *testing.T, base, bearer, token string) (int, []byte, http.Header) {
	t.Helper()
	form := url.Values{}
	if token != "" {
		form.Set("token", token)
	}
	return brokerPostForm(t, http.DefaultClient, base+brokerIntrospectPath, bearer, form)
}

// standInBearer is the account token the stand-ins of these tests take.
func standInBearer() string { return "example-" + "listener-account" }

// introspectionTemplates are the committed fixtures, each decoded and held to its kind.
func introspectionTemplates(t *testing.T) (map[string][]byte, map[string]oauthwire.Introspection) {
	t.Helper()
	raw := make(map[string][]byte, len(introspectionFixtures))
	decoded := make(map[string]oauthwire.Introspection, len(introspectionFixtures))
	for _, name := range introspectionFixtures {
		raw[name] = readIntrospectionFixture(t, name)
		decoded[name] = checkBrokerAnswer(t, name, raw[name])
	}
	if t.Failed() {
		t.FailNow()
	}
	return raw, decoded
}

// TestTheBrokerStandInAnswersIntrospectionAsTheBrokerDoes: the stand-in, given the broker's
// captured answers as the identities of two tokens, answers each token's introspection with the
// broker's bytes, a token it was not given with the broker's answer to a token it never issued,
// and a token revoked while it serves with the broker's answer to a revoked token. It refuses a
// caller presenting no bearer or another, answers 503 through an outage and serves again after
// it, and refuses a form with no token and a method other than POST as the broker does.
func TestTheBrokerStandInAnswersIntrospectionAsTheBrokerDoes(t *testing.T) {
	t.Parallel()
	fixtures, answers := introspectionTemplates(t)
	activeToken, edgeToken := "token-"+uuid.NewString(), "token-"+uuid.NewString()
	standIn, err := NewBrokerStandIn(BrokerStandInConfig{
		BearerToken: standInBearer(),
		Identities:  map[string]oauthwire.Introspection{activeToken: answers["active"], edgeToken: answers["edge"]},
	})
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(standIn)
	t.Cleanup(srv.Close)

	answered := func(what, token, fixture string) {
		t.Helper()
		status, body, header := standInIntrospect(t, srv.URL, standInBearer(), token)
		if status != http.StatusOK || !bytes.Equal(body, fixtures[fixture]) || header.Get("Content-Type") != "application/json" {
			t.Errorf("%s: the stand-in answered %d %s %q, want 200 application/json and the broker's %s answer %q", what, status, header.Get("Content-Type"), body, fixture, fixtures[fixture])
		}
	}
	answered("the session's token", activeToken, "active")
	answered("the edge session's token", edgeToken, "edge")
	answered("a token the run does not name", "token-"+uuid.NewString(), "unknown")
	standIn.Revoke(activeToken)
	answered("the session's token once revoked", activeToken, "inactive")
	standIn.SetIdentity(activeToken, answers["active"])
	answered("a revoked token given its identity again", activeToken, "inactive")

	for what, bearer := range map[string]string{"no bearer": "", "another bearer": standInBearer() + "-other"} {
		status, body, _ := standInIntrospect(t, srv.URL, bearer, edgeToken)
		if status != http.StatusUnauthorized || bytes.Contains(body, []byte(`"active"`)) {
			t.Errorf("a caller presenting %s was answered %d %s, want 401 and no answer about the token", what, status, body)
		}
	}

	standIn.SetOutage(true)
	status, body, _ := standInIntrospect(t, srv.URL, standInBearer(), edgeToken)
	var refusal struct {
		Code string `json:"code"`
	}
	if err := json.Unmarshal(body, &refusal); err != nil || status != http.StatusServiceUnavailable || refusal.Code != "DATABASE_UNAVAILABLE" {
		t.Errorf("during the outage the stand-in answered %d %s, want 503 DATABASE_UNAVAILABLE", status, body)
	}
	standIn.SetOutage(false)
	answered("the edge session's token after the outage", edgeToken, "edge")

	status, body, _ = standInIntrospect(t, srv.URL, standInBearer(), "")
	if err := json.Unmarshal(body, &refusal); err != nil || status != http.StatusBadRequest || refusal.Code != "TOKEN_REQUIRED" {
		t.Errorf("a form with no token was answered %d %s, want the broker's 400 TOKEN_REQUIRED", status, body)
	}
	request, err := http.NewRequestWithContext(testwait.Context(t), http.MethodGet, srv.URL+brokerIntrospectPath, nil)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Authorization", "Bearer "+standInBearer())
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	_ = response.Body.Close()
	if response.StatusCode != http.StatusMethodNotAllowed {
		t.Errorf("GET %s was answered %d, want 405", brokerIntrospectPath, response.StatusCode)
	}

	if _, err := NewBrokerStandIn(BrokerStandInConfig{Identities: map[string]oauthwire.Introspection{activeToken: answers["active"]}}); err == nil {
		t.Error("a stand-in with no bearer was built")
	}
}

// standInThumbprint is a thumbprint for the key of the session named session: the base64url
// SHA-256 RFC 7638 spells, drawn from the name so each session's is its own.
func standInThumbprint(session string) string {
	sum := sha256.Sum256([]byte(session))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

// TestTheStandInAnswersEachIdentityOfARun: a stand-in given each identity of a run, built from
// the broker's captured answers (IdentityAs) - the simulated sessions, the edge listener's
// session and the probe's two session identities - answers each as the broker answered the
// token its identity was built from, with the identity's own session, key thumbprint and expiry;
// an identity the run does not name is refused as the broker refuses a token it never issued; a
// held membership is answered held and otherwise as before; and the edge's project has its
// repositories where another project has none.
func TestTheStandInAnswersEachIdentityOfARun(t *testing.T) {
	t.Parallel()
	fixtures, templates := introspectionTemplates(t)
	expires := time.Now().Add(time.Hour).Truncate(time.Second)
	rows := []struct {
		name, session, template string
	}{
		{"a simulated session", "sim-0000", "active"},
		{"another simulated session", "sim-0001", "active"},
		{"the edge listener's session", "edge-0000", "edge"},
		{"the probe's first session identity", "probe-0", "active"},
		{"the probe's second session identity", "probe-1", "active"},
	}
	identities := make(map[string]oauthwire.Introspection, len(rows))
	tokens := make([]string, len(rows))
	for i, row := range rows {
		tokens[i] = fmt.Sprintf("run-token-%d-%s", i, uuid.NewString())
		answer, err := IdentityAs(templates[row.template], row.session, standInThumbprint(row.session), expires)
		if err != nil {
			t.Fatalf("%s: %v", row.name, err)
		}
		identities[tokens[i]] = answer
	}
	edgeProjects := templates["edge"].Projects
	if len(edgeProjects) != 1 {
		t.Fatalf("the edge's captured answer names projects %v, want one", edgeProjects)
	}
	edgeRepositories := []string{"example-org/example-repo"}
	standIn, err := NewBrokerStandIn(BrokerStandInConfig{
		BearerToken:  standInBearer(),
		Identities:   identities,
		ProjectRepos: map[string][]string{edgeProjects[0]: edgeRepositories},
	})
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(standIn)
	t.Cleanup(srv.Close)

	answerOf := func(token string) map[string]any {
		t.Helper()
		status, body, _ := standInIntrospect(t, srv.URL, standInBearer(), token)
		var got map[string]any
		if err := json.Unmarshal(body, &got); err != nil || status != http.StatusOK {
			t.Fatalf("the stand-in answered %d %s, want 200 and an introspection", status, body)
		}
		return got
	}
	for i, row := range rows {
		var want map[string]any
		if err := json.Unmarshal(fixtures[row.template], &want); err != nil {
			t.Fatal(err)
		}
		want["session"], want["jkt"], want["exp"] = row.session, standInThumbprint(row.session), float64(expires.Unix())
		if got := answerOf(tokens[i]); !reflect.DeepEqual(got, want) {
			t.Errorf("%s was answered %v, want the broker's %s answer as session %s: %v", row.name, got, row.template, row.session, want)
		}
	}

	status, body, _ := standInIntrospect(t, srv.URL, standInBearer(), "token-"+uuid.NewString())
	if status != http.StatusOK || !bytes.Equal(body, fixtures["unknown"]) {
		t.Errorf("an identity the run does not name was answered %d %q, want the broker's %q", status, body, fixtures["unknown"])
	}
	if _, err := IdentityAs(templates["inactive"], "sim-9999", standInThumbprint("sim-9999"), expires); err == nil {
		t.Error("an identity was built from the broker's answer to a token that is not live")
	}

	before := answerOf(tokens[0])
	held := identities[tokens[0]]
	held.Held = true
	standIn.SetIdentity(tokens[0], held)
	after := answerOf(tokens[0])
	if after["held"] != true {
		t.Errorf("a held membership was answered %v, want held", after)
	}
	delete(after, "held")
	if !reflect.DeepEqual(after, before) {
		t.Errorf("a held membership was answered %v, want %v and held", after, before)
	}

	repositories := func(project string) (int, []byte) {
		t.Helper()
		request, err := http.NewRequestWithContext(testwait.Context(t), http.MethodGet, srv.URL+brokerRepositoriesPath+"?project="+url.QueryEscape(project), nil)
		if err != nil {
			t.Fatal(err)
		}
		request.Header.Set("Authorization", "Bearer "+standInBearer())
		response, err := http.DefaultClient.Do(request)
		if err != nil {
			t.Fatal(err)
		}
		defer response.Body.Close()
		body, err := io.ReadAll(response.Body)
		if err != nil {
			t.Fatal(err)
		}
		return response.StatusCode, body
	}
	status, body = repositories(edgeProjects[0])
	var list struct {
		Project      string   `json:"project"`
		Repositories []string `json:"repositories"`
	}
	if err := json.Unmarshal(body, &list); err != nil || status != http.StatusOK || list.Project != edgeProjects[0] || !slices.Equal(list.Repositories, edgeRepositories) {
		t.Errorf("the edge's project %s was answered %d %s, want its repositories %v", edgeProjects[0], status, body, edgeRepositories)
	}
	if status, body = repositories("ELSEWHERE"); status != http.StatusServiceUnavailable || !bytes.Contains(body, []byte("REPOSITORIES_UNKNOWN")) {
		t.Errorf("a project the run names no repositories for was answered %d %s, want 503 REPOSITORIES_UNKNOWN", status, body)
	}
}
