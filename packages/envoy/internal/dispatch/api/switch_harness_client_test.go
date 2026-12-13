//go:build switchharness

package api

//ci:builds packages/envoy ./cmd/dev-oidc-issuer cmdtest.BuildCommand ./cmd/dev-oidc-issuer in ../../..

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/go-jose/go-jose/v4"
	"github.com/go-jose/go-jose/v4/jwt"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cipher/ciphertest"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/cipher"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/oidc"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/privatebucket"
)

type switchHarnessHTTPClient struct {
	t                        *testing.T
	dispatch, issuer, minter string
	http                     *http.Client
}

func (c switchHarnessHTTPClient) request(method, target, token string, body any, want int) []byte {
	c.t.Helper()
	return c.send(method, target, body, want, func(request *http.Request) {
		if token != "" {
			request.Header.Set("Authorization", "Bearer "+token)
		}
	})
}

func (c switchHarnessHTTPClient) send(method, target string, body any, want int, authenticate func(*http.Request)) []byte {
	c.t.Helper()
	var payload []byte
	var err error
	if body != nil {
		payload, err = json.Marshal(body)
		if err != nil {
			c.t.Fatal(err)
		}
	}
	request, err := http.NewRequestWithContext(c.t.Context(), method, target, bytes.NewReader(payload))
	if err != nil {
		c.t.Fatal(err)
	}
	authenticate(request)
	if body != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	response, err := c.http.Do(request)
	if err != nil {
		c.t.Fatalf("%s %s: %v", method, target, err)
	}
	defer response.Body.Close()
	answer, err := io.ReadAll(response.Body)
	if err != nil {
		c.t.Fatal(err)
	}
	if response.StatusCode != want {
		c.t.Fatalf("%s %s = %d: %s; want %d", method, target, response.StatusCode, answer, want)
	}
	return answer
}

func (c switchHarnessHTTPClient) token(body any) string {
	c.t.Helper()
	var answer struct {
		Token     string     `json:"token"`
		ExpiresAt *time.Time `json:"expires_at"`
	}
	if err := json.Unmarshal(c.request(http.MethodPost, c.minter+"/v1/tokens", "", body, 200), &answer); err != nil {
		c.t.Fatal(err)
	}
	if answer.Token == "" {
		c.t.Fatal("minter returned no token")
	}
	return answer.Token
}

func (c switchHarnessHTTPClient) privacy(key, token string) projectPrivacy {
	c.t.Helper()
	var answer projectPrivacy
	if err := json.Unmarshal(c.request(http.MethodGet, c.dispatch+"/api/v2/projects/"+key+"/privacy", token, nil, 200), &answer); err != nil {
		c.t.Fatal(err)
	}
	return answer
}

// browserPrivacy reads key's privacy as person through the harness Dispatch's browser identity,
// header:X-Dispatch-User. A personal bearer is a session credential, and row security gives a
// private project's owner arm only to a person's browser credential.
func (c switchHarnessHTTPClient) browserPrivacy(key, person string) projectPrivacy {
	c.t.Helper()
	var answer projectPrivacy
	body := c.send(http.MethodGet, c.dispatch+"/api/v2/projects/"+key+"/privacy", nil, 200, func(request *http.Request) {
		request.Header.Set(identity.UserHeader, person)
	})
	if err := json.Unmarshal(body, &answer); err != nil {
		c.t.Fatal(err)
	}
	return answer
}

func requireHarnessCode(t *testing.T, body []byte, want string) {
	t.Helper()
	var answer struct {
		Code string `json:"code"`
	}
	if err := json.Unmarshal(body, &answer); err != nil {
		t.Fatalf("decode refusal: %v: %s", err, body)
	}
	if answer.Code != want {
		t.Fatalf("refusal code = %q; want %q: %s", answer.Code, want, body)
	}
}

func TestTheSwitchHarnessServesOverHTTP(t *testing.T) {
	// Not parallel: these ordered subcases drive one externally owned harness through a complete transition.
	input := make([]string, 3)
	for i, name := range []string{"SWITCH_HARNESS_DISPATCH_URL", "SWITCH_HARNESS_ISSUER_URL", "SWITCH_HARNESS_MINTER_URL"} {
		input[i] = strings.TrimRight(os.Getenv(name), "/")
		if input[i] == "" {
			t.Fatalf("%s is required", name)
		}
		parsed, err := url.Parse(input[i])
		if err != nil || parsed.Host == "" {
			t.Fatalf("%s is not an HTTP URL", name)
		}
	}
	c := switchHarnessHTTPClient{t: t, dispatch: input[0], issuer: input[1], minter: input[2], http: &http.Client{Timeout: 45 * time.Second}}
	var configuration struct {
		Confirmers map[string]string `json:"confirmers"`
	}
	var owner, writer string
	tokens := map[string]string{}
	digest := sha256.Sum256([]byte(time.Now().UTC().Format(time.RFC3339Nano)))
	key := "SH" + strings.ToUpper(hex.EncodeToString(digest[:3]))
	base := c.dispatch + "/harness/projects/" + key
	var closing time.Time
	proofBody := func(since time.Time) map[string]any {
		return map[string]any{"closing_since": since}
	}
	confirm := func(stopper string) {
		c.request(http.MethodPut, c.dispatch+"/api/v2/projects/"+key+"/privacy/confirmations/"+stopper, tokens[stopper], proofBody(closing), 200)
	}
	t.Run("readyOnTheGivenPorts", func(t *testing.T) {
		c.t = t
		if err := json.Unmarshal(c.request(http.MethodGet, c.dispatch+"/harness/confirmers", "", nil, 200), &configuration); err != nil {
			t.Fatal(err)
		}
		for _, name := range []string{"session-watch", "store-fence"} {
			if configuration.Confirmers[name] == "" {
				t.Fatalf("harness must declare %s", name)
			}
		}
		var discovery struct {
			Issuer string `json:"issuer"`
			Keys   string `json:"jwks_uri"`
		}
		if err := json.Unmarshal(c.request(http.MethodGet, c.issuer+"/.well-known/openid-configuration", "", nil, 200), &discovery); err != nil {
			t.Fatal(err)
		}
		if discovery.Issuer != c.issuer || discovery.Keys != c.issuer+"/keys" {
			t.Fatalf("discovery did not use the given issuer URL: %+v", discovery)
		}
		c.request(http.MethodGet, discovery.Keys, "", nil, 200)
		owner = c.token(map[string]string{"person": switchHarnessOwner})
		writer = c.token(map[string]string{"person": switchHarnessWriter})
		for stopper, subject := range configuration.Confirmers {
			tokens[stopper] = c.token(map[string]string{"subject": subject})
		}
	})
	if t.Failed() {
		return
	}
	t.Run("privacyReadOverHTTP", func(t *testing.T) {
		c.t = t
		c.request(http.MethodPost, c.dispatch+"/harness/projects", "", map[string]string{"project": key}, 200)
		public := c.privacy(key, owner)
		if public.Project != key || public.State != "public" || public.ClosingSince != nil || public.PublicSince != nil || len(public.Confirmations) != 0 || len(public.ReturnConfirmations) != 0 {
			t.Fatalf("bad public privacy answer: %+v", public)
		}
		var v1 projectPrivacy
		if err := json.Unmarshal(c.request(http.MethodGet, c.dispatch+"/api/v1/projects/"+key+"/privacy", writer, nil, 200), &v1); err != nil {
			t.Fatal(err)
		}
		if v1.State != "public" || v1.Project != key {
			t.Fatalf("v1 privacy differs: %+v", v1)
		}
	})
	t.Run("closingTransitionOverHTTP", func(t *testing.T) {
		c.t = t
		c.request(http.MethodPost, base+"/close", "", nil, 200)
		answer := c.privacy(key, owner)
		if answer.State != "closing" || answer.ClosingSince == nil {
			t.Fatalf("closing did not record its generation: %+v", answer)
		}
		closing = *answer.ClosingSince
		requireHarnessCode(t, c.request(http.MethodPost, base+"/switch", "", nil, 409), "OUTSIDE_TOKENS_LIVE")
	})
	if t.Failed() {
		return
	}
	t.Run("wrongSubjectConfirmationHolds", func(t *testing.T) {
		c.t = t
		wrong := c.token(map[string]string{"subject": "system:serviceaccount:harness:wrong"})
		body := proofBody(closing)
		requireHarnessCode(t, c.request(http.MethodPut, c.dispatch+"/api/v2/projects/"+key+"/privacy/confirmations/store-fence", wrong, body, 403), "CLOSING_CONFIRMER_REQUIRED")
		answer := c.privacy(key, owner)
		if answer.State != "closing" || len(answer.Confirmations) != 0 {
			t.Fatalf("wrong subject changed the barrier: %+v", answer)
		}
	})
	t.Run("staleConfirmationHolds", func(t *testing.T) {
		c.t = t
		body := proofBody(closing.Add(-time.Second))
		requireHarnessCode(t, c.request(http.MethodPut, c.dispatch+"/api/v2/projects/"+key+"/privacy/confirmations/store-fence", tokens["store-fence"], body, 409), "CLOSING_STATE_CHANGED")
		answer := c.privacy(key, owner)
		if answer.State != "closing" || len(answer.Confirmations) != 0 {
			t.Fatalf("stale proof changed the barrier: %+v", answer)
		}
	})
	t.Run("missingConfirmationHolds", func(t *testing.T) {
		c.t = t
		for stopper := range configuration.Confirmers {
			if stopper != "session-watch" {
				confirm(stopper)
			}
		}
		deadline := time.NewTimer(90 * time.Second)
		defer deadline.Stop()
		pace := time.NewTicker(250 * time.Millisecond)
		defer pace.Stop()
		for {
			answer := c.request(http.MethodPost, base+"/complete", "", nil, 409)
			var refusal struct {
				Code  string `json:"code"`
				Error string `json:"error"`
			}
			json.Unmarshal(answer, &refusal)
			if refusal.Code == "CLOSING_CONFIRMATIONS_MISSING" {
				if !strings.Contains(refusal.Error, "session-watch") {
					t.Fatalf("missing stopper not named: %s", answer)
				}
				break
			}
			if refusal.Code != "OUTSIDE_TOKENS_LIVE" {
				t.Fatalf("unexpected barrier refusal: %s", answer)
			}
			select {
			case <-deadline.C:
				t.Fatal("the production settle floor did not end within 90 seconds")
			case <-pace.C:
			}
		}
		if answer := c.privacy(key, owner); answer.State != "closing" {
			t.Fatalf("missing proof completed the switch: %+v", answer)
		}
	})
	if t.Failed() {
		return
	}
	t.Run("switchCompletes", func(t *testing.T) {
		c.t = t
		if configuration.Confirmers["session-watch"] == "" {
			t.Fatal("the harness declares no session-watch confirmer")
		}
		current := map[string]bool{}
		for _, confirmation := range c.privacy(key, owner).Confirmations {
			current[confirmation.Stopper] = true
		}
		for stopper := range configuration.Confirmers {
			if want := stopper != "session-watch"; current[stopper] != want {
				t.Fatalf("before the switch completes, %s current=%t; want %t: %v", stopper, current[stopper], want, current)
			}
		}
		requireHarnessCode(t, c.request(http.MethodPost, base+"/complete", "", nil, 409), "CLOSING_CONFIRMATIONS_MISSING")
		confirm("session-watch")
		c.request(http.MethodPost, base+"/complete", "", nil, 200)
		answer := c.browserPrivacy(key, switchHarnessOwner)
		if answer.State != "private" {
			t.Fatalf("all current proofs and broker fence/count did not complete: %+v", answer)
		}
		if answer.PublicSince != nil {
			t.Fatalf("private project retained its public generation: %+v", answer)
		}
	})
	t.Run("returnConfirmationsAndReturnToPublic", func(t *testing.T) {
		c.t = t
		c.request(http.MethodPost, base+"/public", "", nil, 200)
		answer := c.privacy(key, owner)
		if answer.State != "public" || answer.PublicSince == nil {
			t.Fatalf("return did not record a public generation: %+v", answer)
		}
		path := c.dispatch + "/api/v2/projects/" + key + "/privacy/return-confirmations/store-fence"
		c.request(http.MethodPut, path, tokens["store-fence"], map[string]any{"public_since": answer.PublicSince}, 200)
		requireHarnessCode(t, c.request(http.MethodPut, path, tokens["store-fence"], map[string]any{"public_since": answer.PublicSince.Add(-time.Second)}, 409), "RETURN_STATE_CHANGED")
		answer = c.privacy(key, owner)
		if len(answer.ReturnConfirmations) != 1 || answer.ReturnConfirmations[0].Stopper != "store-fence" || !answer.ReturnConfirmations[0].PublicSince.Equal(*answer.PublicSince) {
			t.Fatalf("return proof not discovered: %+v", answer)
		}
	})
	t.Run("ordinaryRouteStillOff", func(t *testing.T) {
		c.t = t
		body := c.request(http.MethodPut, c.dispatch+"/api/v2/projects/"+key+"/access", owner, map[string]string{"visibility": "private"}, 409)
		requireHarnessCode(t, body, "PRIVATE_PROJECTS_OFF")
		if answer := c.privacy(key, owner); answer.State != "public" {
			t.Fatalf("ordinary route started a switch: %+v", answer)
		}
	})
	fmt.Printf("switchharness HTTP client used external process at %s\n", c.dispatch)
}

func TestSwitchHarnessRequiresExternalDependenciesOnlyForProcessProof(t *testing.T) {
	t.Parallel()
	lookup := func(values map[string]string) func(string) (string, bool) {
		return func(name string) (string, bool) { value, set := values[name]; return value, set }
	}
	defaults, err := readSwitchHarnessOptions(lookup(map[string]string{
		"SWITCH_HARNESS_ISSUER_URL": "http://external-client-issuer.example",
	}))
	if err != nil || defaults != (switchHarnessOptions{Host: "127.0.0.1"}) {
		t.Fatalf("default consumer options = %+v, %v", defaults, err)
	}
	values := map[string]string{
		"SWITCH_HARNESS_PROCESS_PROOF":         "1",
		"SWITCH_HARNESS_HOST":                  "192.0.2.10",
		"SWITCH_HARNESS_READY_FILE":            "/run/fixture/ready.json",
		"SWITCH_HARNESS_BROKER_URL":            "http://broker.example",
		"SWITCH_HARNESS_BROKER_TOKEN_FILE":     "/run/fixture/broker-token",
		"SWITCH_HARNESS_DATABASE_URL":          "postgres://fixture/dispatch",
		"SWITCH_HARNESS_NATS_URL":              "nats://hub.example",
		"SWITCH_HARNESS_NATS_CREDS_FILE":       "/run/fixture/nats.creds",
		"SWITCH_HARNESS_ISSUER_URL":            "http://issuer.example/",
		"SWITCH_HARNESS_BROKER_ACCESS_ACCOUNT": "system:serviceaccount:fixture:broker",
		"SWITCH_HARNESS_LISTENER_URL":          "http://listener.example",
		"SWITCH_HARNESS_LISTENER_TOKEN_FILE":   "/run/fixture/listener-token",
	}
	options, err := readSwitchHarnessOptions(lookup(values))
	want := switchHarnessOptions{
		ProcessProof: true, Host: values["SWITCH_HARNESS_HOST"], ReadyFile: values["SWITCH_HARNESS_READY_FILE"],
		BrokerURL: values["SWITCH_HARNESS_BROKER_URL"], BrokerTokenFile: values["SWITCH_HARNESS_BROKER_TOKEN_FILE"],
		DatabaseURL: values["SWITCH_HARNESS_DATABASE_URL"], NATSURL: values["SWITCH_HARNESS_NATS_URL"],
		NATSCredsFile: values["SWITCH_HARNESS_NATS_CREDS_FILE"], IssuerURL: "http://issuer.example",
		BrokerAccessAccount: values["SWITCH_HARNESS_BROKER_ACCESS_ACCOUNT"],
		ListenerURL:         values["SWITCH_HARNESS_LISTENER_URL"], ListenerTokenFile: values["SWITCH_HARNESS_LISTENER_TOKEN_FILE"],
	}
	if err != nil || options != want {
		t.Fatalf("external process options = %+v, %v; want %+v", options, err, want)
	}
	for _, name := range []string{
		"SWITCH_HARNESS_READY_FILE", "SWITCH_HARNESS_BROKER_URL", "SWITCH_HARNESS_BROKER_TOKEN_FILE",
		"SWITCH_HARNESS_DATABASE_URL", "SWITCH_HARNESS_NATS_URL", "SWITCH_HARNESS_NATS_CREDS_FILE",
		"SWITCH_HARNESS_ISSUER_URL", "SWITCH_HARNESS_BROKER_ACCESS_ACCOUNT",
		"SWITCH_HARNESS_LISTENER_URL", "SWITCH_HARNESS_LISTENER_TOKEN_FILE",
	} {
		value := values[name]
		t.Run("missing "+name, func(t *testing.T) {
			delete(values, name)
			defer func() { values[name] = value }()
			if _, err := readSwitchHarnessOptions(lookup(values)); err == nil || !strings.Contains(err.Error(), name) {
				t.Fatalf("missing external dependency %s: %v", name, err)
			}
		})
	}
	for _, name := range []string{"SWITCH_HARNESS_BROKER_URL", "SWITCH_HARNESS_BROKER_TOKEN_FILE"} {
		if _, err := readSwitchHarnessOptions(lookup(map[string]string{name: values[name]})); err == nil {
			t.Fatalf("accepted %s without its broker counterpart", name)
		}
	}
}

func TestSwitchHarnessDropsOnlyItsDefaultDatabaseAndRetainsASuppliedDatabaseAcrossRestart(t *testing.T) {
	t.Parallel()
	owner := storetest.Open(t)
	dsn := owner.Pool.Config().ConnConfig.ConnString()
	var ownedName string
	t.Run("default database belongs to the harness", func(t *testing.T) {
		database := openSwitchHarnessDatabase(t, t.Context(), "")
		if err := database.Pool.QueryRow(t.Context(), `select current_database()`).Scan(&ownedName); err != nil {
			t.Fatal(err)
		}
	})
	testwait.Eventually(t, "the default harness database to be dropped after cleanup", func() bool {
		var exists bool
		if err := owner.Pool.QueryRow(t.Context(), `select exists(select 1 from pg_database where datname=$1)`, ownedName).Scan(&exists); err != nil {
			t.Fatal(err)
		}
		return !exists
	})
	var borrowed *store.Store
	t.Run("first boot on an externally owned database", func(t *testing.T) {
		borrowed = openSwitchHarnessDatabase(t, t.Context(), dsn)
		if _, err := borrowed.Pool.Exec(t.Context(), `insert into projects(key,name,default_assignee) values('LIFE','Retained project','owner@example.com')`); err != nil {
			t.Fatal(err)
		}
	})
	var one int
	if err := borrowed.Pool.QueryRow(t.Context(), `select 1`).Scan(&one); err == nil {
		t.Fatal("the stopped harness left its borrowed database pool open")
	}
	t.Run("restart reads the retained project", func(t *testing.T) {
		restarted := openSwitchHarnessDatabase(t, t.Context(), dsn)
		var name string
		if err := restarted.Pool.QueryRow(t.Context(), `select name from projects where key='LIFE'`).Scan(&name); err != nil || name != "Retained project" {
			t.Fatalf("restart lost the supplied database: %q, %v", name, err)
		}
	})
	if err := owner.Pool.QueryRow(t.Context(), `select 1`).Scan(&one); err != nil {
		t.Fatalf("harness cleanup closed the external owner's pool: %v", err)
	}
}

func TestSwitchHarnessRetainsSigningTrustAndEveryHeldAddressAcrossRestart(t *testing.T) {
	t.Parallel()
	directory := t.TempDir()
	held := make(map[string]*net.TCPListener)
	for _, role := range []string{"dispatch", "issuer", "minter"} {
		listener, err := testport.ListenLoopback()
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { listener.Close() })
		held[role] = listener.(*net.TCPListener)
	}
	issuerURL := "http://" + held["issuer"].Addr().String()
	var originalToken string
	for _, boot := range []string{"first boot", "restart"} {
		t.Run(boot, func(t *testing.T) {
			issuer := newSwitchHarnessIssuer(t, directory, issuerURL)
			for role, socket := range held {
				raw, err := socket.SyscallConn()
				if err != nil {
					t.Fatal(err)
				}
				var descriptor int
				var duplicateErr error
				if err := raw.Control(func(fd uintptr) { descriptor, duplicateErr = syscall.Dup(int(fd)) }); err != nil || duplicateErr != nil {
					t.Fatalf("duplicate held %s socket: %v, %v", role, err, duplicateErr)
				}
				listener := harnessListenAt(t, "127.0.0.1", 0, strconv.Itoa(descriptor))
				if listener.Addr().String() != socket.Addr().String() {
					t.Fatalf("%s changed its held address: %s != %s", role, listener.Addr(), socket.Addr())
				}
				var handler http.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, boot+" "+role) })
				if role == "issuer" {
					handler = issuer.handler()
				}
				harnessServe(t, listener, handler)
				client := switchHarnessHTTPClient{t: t, http: &http.Client{Timeout: 10 * time.Second}}
				path := "/"
				if role == "issuer" {
					path = "/.well-known/openid-configuration"
				}
				body := client.request(http.MethodGet, "http://"+socket.Addr().String()+path, "", nil, 200)
				if role != "issuer" && string(body) != boot+" "+role {
					t.Fatalf("%s did not serve the new boot: %s", role, body)
				}
			}
			verifier, err := oidc.New(t.Context(), issuerURL, serviceTokenAudience)
			if err != nil {
				t.Fatal(err)
			}
			if originalToken == "" {
				originalToken, _, err = issuer.mint(switchHarnessAccessSubject, serviceTokenAudience)
				if err != nil {
					t.Fatal(err)
				}
			}
			claims, err := verifier.Verify(t.Context(), originalToken)
			if err != nil || claims.Subject != switchHarnessAccessSubject {
				t.Fatalf("old service token lost signing trust on %s: %+v, %v", boot, claims, err)
			}
			otherKey := newSwitchHarnessIssuer(t, t.TempDir(), issuerURL)
			forged, _, err := otherKey.mint(switchHarnessAccessSubject, serviceTokenAudience)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := verifier.Verify(t.Context(), forged); !errors.Is(err, oidc.ErrSignature) {
				t.Fatalf("a key outside the retained trust was accepted: %v", err)
			}
		})
		for role, socket := range held {
			stranger, err := net.Listen("tcp", socket.Addr().String())
			if err == nil {
				stranger.Close()
				t.Fatalf("%s address was released between boots", role)
			}
		}
	}
}

func TestSwitchHarnessMintsVerifiableTokensThroughThePersistentExternalIssuerAfterRestart(t *testing.T) {
	t.Parallel()
	binary := cmdtest.BuildCommand(t, cmdtest.Command{Name: "switchharness-dev-oidc-issuer", Dir: "../../..", Target: "./cmd/dev-oidc-issuer", Flags: []string{"-p", "1"}})
	process, _ := harnessOwnedProcess(t, "persistent dev-oidc-issuer", exec.Command(binary))
	process.WaitForOutput(t, "issuer listening url=")
	_, reported, found := strings.Cut(process.Output.String(), "issuer listening url=")
	fields := strings.Fields(reported)
	if !found || len(fields) == 0 {
		t.Fatalf("issuer did not report its bound URL: %s", process.Output.String())
	}
	issuerURL := fields[0]
	transport := http.DefaultTransport.(*http.Transport).Clone()
	testcleanup.Add(t, transport.CloseIdleConnections)
	client := switchHarnessHTTPClient{t: t, http: &http.Client{Transport: transport, Timeout: 10 * time.Second}}
	var baseline struct {
		Token string `json:"token"`
	}
	if err := json.Unmarshal(client.request(http.MethodPost, issuerURL+"/_dev/mint", "", map[string]string{
		"subject": switchHarnessAccessSubject, "audience": serviceTokenAudience,
	}, http.StatusOK), &baseline); err != nil {
		t.Fatal(err)
	}
	verifier, err := oidc.New(t.Context(), issuerURL, serviceTokenAudience)
	if err != nil {
		t.Fatal(err)
	}
	if claims, err := verifier.Verify(t.Context(), baseline.Token); err != nil || claims.Subject != switchHarnessAccessSubject {
		t.Fatalf("persistent issuer's initial token does not verify: %+v, %v", claims, err)
	}
	previous := baseline.Token
	for _, boot := range []string{"first boot", "restart"} {
		t.Run(boot, func(t *testing.T) {
			old := previous
			rig := &switchHarnessRig{IssuerURL: issuerURL}
			listener := harnessListen(t, 0)
			harnessServe(t, listener, http.HandlerFunc(rig.mint))
			client := switchHarnessHTTPClient{t: t, minter: "http://" + listener.Addr().String(), http: client.http}
			keys, err := oidc.NewKeys(t.Context(), issuerURL)
			if err != nil {
				t.Fatal(err)
			}
			public, err := keys.Key(t.Context(), "", string(jose.RS256))
			if err != nil {
				t.Fatal(err)
			}
			verifier := oidc.NewWithKeys(issuerURL, serviceTokenAudience, keys)
			mint := func(t *testing.T, body map[string]any) (string, jwt.Claims) {
				t.Helper()
				client.t = t
				var answer struct {
					Token     string     `json:"token"`
					ExpiresAt *time.Time `json:"expires_at"`
				}
				if err := json.Unmarshal(client.request(http.MethodPost, client.minter+"/v1/tokens", "", body, http.StatusOK), &answer); err != nil {
					t.Fatal(err)
				}
				signed, err := jwt.ParseSigned(answer.Token, []jose.SignatureAlgorithm{jose.RS256})
				if err != nil {
					t.Fatalf("HTTP minter did not return a signed JWT: %v", err)
				}
				var claims jwt.Claims
				if err := signed.Claims(public, &claims); err != nil {
					t.Fatalf("HTTP token was not signed by the persistent external issuer: %v", err)
				}
				if claims.Subject != switchHarnessAccessSubject || claims.Expiry == nil || claims.IssuedAt == nil || answer.ExpiresAt == nil || !answer.ExpiresAt.Equal(claims.Expiry.Time()) {
					t.Fatalf("HTTP token's subject, times or expiry metadata differ: %+v, expires_at=%v", claims, answer.ExpiresAt)
				}
				return answer.Token, claims
			}
			t.Run("subject over HTTP", func(t *testing.T) {
				before := time.Now().UTC().Truncate(time.Second)
				token, signed := mint(t, map[string]any{"subject": switchHarnessAccessSubject})
				if signed.IssuedAt.Time().Before(before) || signed.IssuedAt.Time().After(time.Now()) || signed.Expiry.Time().Sub(signed.IssuedAt.Time()) != time.Hour {
					t.Fatalf("default HTTP token does not retain its issue time and one-hour lifetime: %+v", signed)
				}
				if claims, err := verifier.Verify(t.Context(), token); err != nil || claims.Subject != switchHarnessAccessSubject {
					t.Fatalf("HTTP subject token does not verify: %+v, %v", claims, err)
				}
				previous = token
			})
			for _, control := range []struct {
				field   string
				value   any
				refusal error
			}{
				{"issuer", "https://other-issuer.example", oidc.ErrIssuer},
				{"audience", "another-audience", oidc.ErrAudience},
				{"iat", time.Now().Add(-2 * time.Hour).Unix(), nil},
				{"exp", time.Now().Add(-time.Hour).Unix(), oidc.ErrExpired},
			} {
				t.Run("explicit "+control.field+" over HTTP", func(t *testing.T) {
					token, signed := mint(t, map[string]any{"subject": switchHarnessAccessSubject, control.field: control.value})
					var got any
					switch control.field {
					case "issuer":
						got = signed.Issuer
					case "audience":
						if len(signed.Audience) != 1 {
							t.Fatalf("HTTP token audiences = %v, want one", signed.Audience)
						}
						got = signed.Audience[0]
					case "iat":
						got = signed.IssuedAt.Time().Unix()
					case "exp":
						got = signed.Expiry.Time().Unix()
					}
					if got != control.value {
						t.Fatalf("HTTP token signed %s=%v, want %v", control.field, got, control.value)
					}
					if _, err := verifier.Verify(t.Context(), token); !errors.Is(err, control.refusal) {
						t.Fatalf("verify HTTP token with explicit %s = %v, want %v", control.field, err, control.refusal)
					}
				})
			}
			t.Run("old tokens retain issuer trust", func(t *testing.T) {
				claims, err := verifier.Verify(t.Context(), old)
				if err != nil || claims.Subject != switchHarnessAccessSubject {
					t.Fatalf("issuer trust changed across rig restart: %+v, %v", claims, err)
				}
			})
		})
	}
}

type switchHarnessBrokerCall struct {
	method, path, authorization string
}

type switchHarnessRegression struct {
	rig     *switchHarnessRig
	deps    Deps
	bucket  *access.Bucket
	broker  *ciphertest.Rig
	calls   chan switchHarnessBrokerCall
	account string
	client  switchHarnessHTTPClient
	owner   string
	// reader is the owner's personal token listing REGR. A personal token reads a private
	// project only where its own list names it (access.VisibleProjectsSQL).
	reader string
}

// These are ordinary integration dependencies, not the process-proof stack.
// The broker's real handlers decide every count and fence; the proxy only records requests.
func newSwitchHarnessRegression(t *testing.T) *switchHarnessRegression {
	t.Helper()
	database := storetest.Open(t)
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	_, natsURL := testnats.Start(t)
	publisher, err := bus.ConnectOwningStream([]string{natsURL}, bus.WithEnvironment(testnats.SeedOnly("")))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(publisher.Close)
	rig := &switchHarnessRig{t: t, ctx: ctx, cancel: cancel, Database: database, bus: publisher, Dir: t.TempDir(), NATSURL: natsURL}
	issuerListener := harnessListen(t, 0)
	rig.IssuerURL = "http://" + issuerListener.Addr().String()
	rig.issuer = newSwitchHarnessIssuer(t, rig.Dir, rig.IssuerURL)
	harnessServe(t, issuerListener, rig.issuer.handler())
	verifier, err := oidc.New(ctx, rig.IssuerURL, serviceTokenAudience)
	if err != nil {
		t.Fatal(err)
	}
	dispatchMux := http.NewServeMux()
	dispatch := httptest.NewServer(dispatchMux)
	t.Cleanup(dispatch.Close)
	rig.DispatchURL = dispatch.URL
	accessToken, _, err := rig.mintServiceToken(ctx, switchHarnessAccessSubject, serviceTokenAudience)
	if err != nil {
		t.Fatal(err)
	}
	broker := ciphertest.NewRig(t, ciphertest.WithProjectAccess(projectaccess.New(dispatch.URL,
		ciphertoken.NewAccountToken("SWITCH_HARNESS_ACCESS_TOKEN_FILE", accountTokenFile(t, accessToken)), nil)))
	target, err := url.Parse(broker.URL)
	if err != nil {
		t.Fatal(err)
	}
	proxy := httputil.NewSingleHostReverseProxy(target)
	calls := make(chan switchHarnessBrokerCall, 64)
	recording := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/admin/closing-fences" || r.URL.Path == "/v1/admin/machine-tokens" {
			calls <- switchHarnessBrokerCall{r.Method, r.URL.RequestURI(), r.Header.Get("Authorization")}
		}
		proxy.ServeHTTP(w, r)
	}))
	t.Cleanup(recording.Close)
	rig.BrokerURL = recording.URL
	account := accountTokenFile(t, broker.UIToken)
	confirmers := closingRegressionConfirmers()
	bucket := access.NewBucket(func(context.Context) (access.BusClient, error) { return privatebucket.NewClient(publisher), nil }, 1, database.Pool)
	handler, _, deps, served := buildTestServer(t, testServerOptions{
		store: database, system: database, lifetime: ctx, oidc: verifier, accessAccounts: []string{switchHarnessAccessSubject},
		closingConfirmers: confirmers,
		agentSecretsURL:   recording.URL, agentSecretsTokenFile: account,
		privateBucket: func(*store.Store) *access.Bucket { return bucket }, agentPublisher: publisher,
	}, t.Cleanup)
	rig.Handler, rig.API = handler, served
	dispatchMux.Handle("/", handler)
	seedPeople(t, database, switchHarnessOwner)
	owner := mintPersonalToken(t, handler, switchHarnessOwner, "harness-regression", nil).Token
	client := switchHarnessHTTPClient{t: t, dispatch: dispatch.URL, http: dispatch.Client()}
	client.request(http.MethodPost, dispatch.URL+"/api/v1/projects", owner, map[string]any{
		"key": "REGR", "name": "Harness regression", "actor": map[string]string{"kind": "session", "id": "harness-regression"},
	}, 201)
	listed := dispatchRequest(t, handler, http.MethodPost, "/api/v1/me/agent-tokens",
		map[string]any{"name": "harness-regression REGR reader", "projects": []string{"REGR"}}, switchHarnessOwner)
	if listed.Code != http.StatusCreated {
		t.Fatalf("mint the owner's REGR token: status=%d body=%s", listed.Code, listed.Body.String())
	}
	reader := decodeBody[agentTokenResponse](t, listed).Token
	return &switchHarnessRegression{rig: rig, deps: deps, bucket: bucket, broker: broker, calls: calls, account: account, client: client, owner: owner, reader: reader}
}

func (f *switchHarnessRegression) closeAndConfirm() time.Time {
	t := f.rig.t
	t.Helper()
	ctx := store.WithViewer(f.rig.ctx, personViewer(t, f.rig.Database, switchHarnessOwner))
	current, _, err := f.rig.API.startClosing(ctx, "REGR", model.Actor{Kind: "user", ID: switchHarnessOwner, Proven: true, Credential: &model.Credential{Scopes: []string{model.ScopePerson}}})
	if err != nil || current.ClosingSince == nil {
		t.Fatalf("start closing: %+v, %v", current, err)
	}
	for stopper, subject := range f.deps.ClosingConfirmers {
		token, _, err := f.rig.mintServiceToken(ctx, subject, serviceTokenAudience)
		if err != nil {
			t.Fatal(err)
		}
		body := map[string]any{"closing_since": current.ClosingSince}
		f.client.request(http.MethodPut, f.rig.DispatchURL+"/api/v2/projects/REGR/privacy/confirmations/"+stopper, token, body, 200)
	}
	awaitBackgroundWrites(t, f.rig.API)
	// Stage an elapsed settle floor, not a count, fence or authorization answer.
	if _, err := f.rig.Database.Pool.Exec(ctx, `update projects set closing_seen_at=statement_timestamp()-interval '2 minutes' where key='REGR'`); err != nil {
		t.Fatal(err)
	}
	return *current.ClosingSince
}

func TestSwitchHarnessUsesItsAccountFileForTheExternalBrokersRealCountAndFence(t *testing.T) {
	t.Parallel()
	f := newSwitchHarnessRegression(t)
	ctx := t.Context()
	since := f.closeAndConfirm()
	if _, err := f.broker.Store.Pool.Exec(ctx, `insert into oauth_access_tokens(signature,request_id,request,active,expires_at)
		values('harness-outside','harness-outside','{"session":{"extra":{"project_scope":"person","projects":"REGR"}}}',true,now()+interval '1 hour')`); err != nil {
		t.Fatal(err)
	}
	count, err := f.deps.AgentSecrets.OutsideTokens(ctx, "REGR")
	if err != nil || count.Live != 1 || count.LastExpiresAt == nil {
		t.Fatalf("real external token inventory = %+v, %v", count, err)
	}
	fence, err := f.deps.AgentSecrets.FenceClosing(ctx, "REGR", since)
	if err != nil || !fence.ClosingSince.Equal(since) || fence.FencedAt.IsZero() {
		t.Fatalf("real external fence = %+v, %v", fence, err)
	}
	for _, want := range []switchHarnessBrokerCall{
		{http.MethodGet, "/v1/admin/machine-tokens?project=REGR", "Bearer " + f.broker.UIToken},
		{http.MethodPost, "/v1/admin/closing-fences", "Bearer " + f.broker.UIToken},
	} {
		if got := testwait.Receive(t, "a request reaching the external HTTP broker", f.calls); got != want {
			t.Fatalf("broker request = %+v, want %+v", got, want)
		}
	}
	var persisted time.Time
	if err := f.broker.Store.Pool.QueryRow(ctx, `select closing_since from closing_fences where project='REGR'`).Scan(&persisted); err != nil || !persisted.Equal(since) {
		t.Fatalf("external broker did not persist its fence: %s, %v", persisted, err)
	}
	if err := os.WriteFile(f.account, []byte(f.broker.ListenerToken), 0600); err != nil {
		t.Fatal(err)
	}
	// The server's account reader caches its token, so a fresh client reads the rewritten file:
	// this row holds the broker to the file's credential, not to the cache's expiry.
	wrongAccount := cipher.New(f.rig.BrokerURL, f.account)
	if _, err := wrongAccount.OutsideTokens(ctx, "REGR"); err == nil {
		t.Fatal("count accepted the listener account after the projected account file changed")
	} else {
		var refusal *cipher.Error
		if !errors.As(err, &refusal) || refusal.Status != http.StatusForbidden || refusal.Code != "ACCOUNT_LACKS_POWER" {
			t.Fatalf("wrong account count refusal = %v", err)
		}
	}
	if _, err := wrongAccount.FenceClosing(ctx, "REGR", since); err == nil {
		t.Fatal("fence accepted the listener account after the projected account file changed")
	} else {
		var refusal *cipher.Error
		if !errors.As(err, &refusal) || refusal.Status != http.StatusForbidden || refusal.Code != "ACCOUNT_LACKS_POWER" {
			t.Fatalf("wrong account fence refusal = %v", err)
		}
	}
}

func TestSwitchHarnessOutboxDeliversTheCommittedCopyThroughNATSAndLocalFanout(t *testing.T) {
	t.Parallel()
	f := newSwitchHarnessRegression(t)
	var issue struct {
		Key string `json:"key"`
	}
	if err := json.Unmarshal(f.client.request(http.MethodPost, f.rig.DispatchURL+"/api/v2/issues", f.owner,
		map[string]any{"project": "REGR", "title": "Outbox delivery", "actor": map[string]string{"kind": "session", "id": "harness-regression"}}, 201), &issue); err != nil {
		t.Fatal(err)
	}
	observer, err := bus.Dial("switchharness-external-observer", []string{f.rig.NATSURL}, testnats.SeedOnly(""))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(observer.Close)
	stream, err := observer.JetStream()
	if err != nil {
		t.Fatal(err)
	}
	topic := "notifications.dispatch.issue." + issue.Key + ".comment.created"
	subscription, err := stream.PullSubscribe(topic, "harness-outbox-observer", natsgo.BindStream(bus.Stream))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { subscription.Unsubscribe() })
	local, unsubscribe := f.deps.Events.Subscribe()
	defer unsubscribe()
	f.rig.startBackground(f.deps, f.bucket)
	f.client.request(http.MethodPost, f.rig.DispatchURL+"/api/v1/issues/"+issue.Key+"/comments", f.owner,
		map[string]any{"body": "A committed copy delivered by the actual outbox.", "actor": map[string]string{"kind": "session", "id": "harness-regression"}}, 201)
	var committed model.Event
	for {
		committed = testwait.Receive(t, "the API's committed comment on local fanout", local)
		if committed.Type == "comment.created" && committed.IssueKey != nil && *committed.IssueKey == issue.Key {
			break
		}
	}
	messages, err := subscription.Fetch(1, natsgo.Context(testwait.Context(t)))
	if err != nil || len(messages) != 1 {
		t.Fatalf("external NATS consumer received %d copies: %v", len(messages), err)
	}
	var envelope contracts.Envelope
	if err := json.Unmarshal(messages[0].Data, &envelope); err != nil {
		t.Fatal(err)
	}
	var delivered model.Event
	if err := json.Unmarshal([]byte(envelope.Payload), &delivered); err != nil {
		t.Fatal(err)
	}
	if delivered.ID != committed.ID || delivered.Type != committed.Type || !strings.Contains(envelope.Payload, "A committed copy delivered by the actual outbox.") {
		t.Fatalf("NATS delivered a different event: %+v, want %+v", delivered, committed)
	}
	if err := messages[0].Ack(); err != nil {
		t.Fatal(err)
	}
	testwait.Eventually(t, "the delivered outbox event to be marked published", func() bool {
		var published *time.Time
		if err := f.rig.Database.Pool.QueryRow(t.Context(), `select published_at from events where id=$1`, committed.ID).Scan(&published); err != nil {
			t.Fatal(err)
		}
		return published != nil
	})
}

func TestSwitchHarnessAutomaticallyCompletesClosingAndRecreatesThePrivateBucket(t *testing.T) {
	t.Parallel()
	f := newSwitchHarnessRegression(t)
	since := f.closeAndConfirm()
	f.rig.startBackground(f.deps, f.bucket)
	testwait.Eventually(t, "the background pass to complete closing without another switch request", func() bool {
		answer := f.client.privacy("REGR", f.reader)
		return answer.State == "private" && answer.ClosingSince == nil
	})
	var brokerSince time.Time
	if err := f.broker.Store.Pool.QueryRow(t.Context(), `select closing_since from closing_fences where project='REGR'`).Scan(&brokerSince); err != nil || !brokerSince.Equal(since) {
		t.Fatalf("automatic completion bypassed the broker fence: %s, %v", brokerSince, err)
	}
	readProject := func() (privatebucket.Project, bool) {
		bucket, err := f.rig.bus.JS().KeyValue(privatebucket.Bucket)
		if err != nil {
			return privatebucket.Project{}, false
		}
		entry, err := bucket.Get("REGR")
		if err != nil {
			return privatebucket.Project{}, false
		}
		value, err := privatebucket.Decode("REGR", entry.Value())
		if err != nil {
			t.Fatal(err)
		}
		project, ok := value.(privatebucket.Project)
		return project, ok
	}
	before, ok := readProject()
	if !ok || !before.Sees(switchHarnessOwner) || before.PrivateSince().IsZero() {
		t.Fatalf("completed private project has no correct hub key: %+v", before)
	}
	if err := f.rig.bus.JS().DeleteKeyValue(privatebucket.Bucket); err != nil {
		t.Fatal(err)
	}
	testwait.Eventually(t, "the automatic reconcile to recreate the deleted bucket and its key", func() bool {
		after, ok := readProject()
		return ok && after.Sees(switchHarnessOwner) && after.PrivateSince().Equal(before.PrivateSince())
	})
}
