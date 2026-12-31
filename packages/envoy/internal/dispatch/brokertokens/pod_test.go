package brokertokens_test

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/cipherclient"
	"github.com/sjawhar/envoy/ciphertest"
	"github.com/sjawhar/envoy/internal/dispatch/brokertokens"
)

type podBroker struct {
	URL       string
	client    *http.Client
	deny      bool
	mu        sync.Mutex
	services  []string
	profiles  []string
	grants    []string
	protocols []string
	password  string
	held      string
}

func newPodBroker(t *testing.T, deny bool) *podBroker {
	t.Helper()
	return startPodBroker(t, deny, (*httptest.Server).Start)
}

// newPodBrokerOverHTTP2 is a broker that serves TLS and offers HTTP/2, with a client that takes it.
func newPodBrokerOverHTTP2(t *testing.T) *podBroker {
	t.Helper()
	return startPodBroker(t, false, func(server *httptest.Server) {
		server.EnableHTTP2 = true
		server.StartTLS()
	})
}

func startPodBroker(t *testing.T, deny bool, start func(*httptest.Server)) *podBroker {
	t.Helper()
	b := &podBroker{deny: deny, password: "pod-proxy-password-" + t.Name(), held: "pod-placeholder-" + t.Name()}
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]string
		_ = json.NewDecoder(r.Body).Decode(&body)
		b.mu.Lock()
		defer b.mu.Unlock()
		b.protocols = append(b.protocols, r.Proto)
		origin := "http://" + r.Host
		if r.TLS != nil {
			origin = "https://" + r.Host
		}
		switch {
		case r.Method != http.MethodPost:
			http.NotFound(w, r)
		case r.URL.Path == "/v1/launcher-credentials/token":
			object, err := ciphertest.VerifyRequestObject(body["request"], origin, time.Minute, time.Now())
			if err != nil {
				http.Error(w, "unsigned login", http.StatusBadRequest)
				return
			}
			b.services = append(b.services, object.Service())
			fmt.Fprint(w, `{"credential_id":"launcher-1"}`)
		case r.URL.Path == "/v1/enrollments":
			_ = json.NewEncoder(w).Encode(map[string]any{"enrollment_id": "enrollment-1", "lease_expires_at": time.Now().Add(time.Hour)})
		case r.URL.Path == "/v1/requests":
			object, err := ciphertest.VerifyRequestObject(body["request"], origin, time.Minute, time.Now())
			if err != nil || len(object.Details) != 1 {
				http.Error(w, "unsigned request", http.StatusBadRequest)
				return
			}
			b.profiles = append(b.profiles, object.Details[0].Identifier)
			if b.deny {
				fmt.Fprint(w, `{"state":"denied","request_id":"request-1","detail":"requester-not-listed"}`)
				return
			}
			id := fmt.Sprintf("grant-of-pod-%d", len(b.profiles))
			b.grants = append(b.grants, id)
			fmt.Fprintf(w, `{"state":"granted","request_id":"request-1","grant_id":%q}`, id)
		case len(b.grants) > 0 && r.URL.Path == "/v1/grants/"+b.grants[len(b.grants)-1]+"/values":
			profile := b.profiles[len(b.profiles)-1]
			_ = json.NewEncoder(w).Encode(map[string]any{"values": map[string]string{}, "airlock": map[string]any{
				"proxy_password": b.password, "names": map[string]any{profile: map[string]string{"value": b.held}},
			}})
		default:
			http.NotFound(w, r)
		}
	}))
	start(server)
	t.Cleanup(server.Close)
	b.URL, b.client = server.URL, server.Client()
	return b
}

func podTokenFile(t *testing.T) string {
	t.Helper()
	claims := base64.RawURLEncoding.EncodeToString([]byte(`{"sub":"system:serviceaccount:example:example-scheduler","kubernetes.io":{"pod":{"uid":"pod-uid"}}}`))
	path := filepath.Join(t.TempDir(), "token")
	require.NoError(t, os.WriteFile(path, []byte("eyJhbGciOiJSUzI1NiJ9."+claims+".c2ln\n"), 0o600))
	return path
}

func podAuthorityFile(t *testing.T) (string, []byte) {
	t.Helper()
	authority, err := ciphertest.NewProxyAuthority("pod airlock test authority")
	require.NoError(t, err)
	path := filepath.Join(t.TempDir(), "ca.crt")
	require.NoError(t, os.WriteFile(path, authority.CertificatePEM(), 0o600))
	return path, authority.CertificatePEM()
}

func TestBrokerTokensPodClientGrantsItsProfileOnTheServicesSession(t *testing.T) {
	t.Parallel()
	const service, profile = "example-scheduler", "EXAMPLE_SCHEDULER_GITHUB_READ"
	broker := newPodBroker(t, false)
	caFile, caPEM := podAuthorityFile(t)
	client, err := brokertokens.NewPod(brokertokens.PodConfig{
		BrokerURL: broker.URL, Token: cipherclient.ProjectedToken{Path: podTokenFile(t)}, Service: service,
		Reason: "the pod client's test asks for this profile", ProxyURL: "http://airlock.example.test:3128", CAFile: caFile,
	})
	require.NoError(t, err)
	grant, err := client.Grant(t.Context(), profile)
	require.NoError(t, err)

	broker.mu.Lock()
	defer broker.mu.Unlock()
	require.Equal(t, []string{service}, broker.services, "the pod logged in as the configured service")
	require.Equal(t, []string{profile}, broker.profiles, "the request names the configured profile")
	require.Equal(t, profile, grant.Profile)
	require.Equal(t, broker.held, grant.Placeholder)
	require.Equal(t, broker.grants, []string{grant.ID}, "the grant names the record the broker released")
	proxy, err := url.Parse(grant.ProxyURL())
	require.NoError(t, err)
	password, _ := proxy.User.Password()
	require.Equal(t, "airlock.example.test:3128", proxy.Host, "the proxy is the configured airlock")
	require.Equal(t, broker.password, password, "the proxy carries the release's password")
	require.Equal(t, caPEM, grant.CAPEM())
}

// The pod client's broker calls keep to HTTP/1.1, as New's do (main's overHTTP1): a broker that
// offers HTTP/2 to a client that would take it still sees HTTP/1.1 alone.
//
// Fails where NewPod hands the session cfg.HTTP as it came: the broker's calls arrive over HTTP/2.0.
func TestBrokerTokensPodClientSpeaksHTTP1Alone(t *testing.T) {
	t.Parallel()
	broker := newPodBrokerOverHTTP2(t)
	caFile, _ := podAuthorityFile(t)
	client, err := brokertokens.NewPod(brokertokens.PodConfig{
		BrokerURL: broker.URL, Token: cipherclient.ProjectedToken{Path: podTokenFile(t)}, Service: "example-scheduler",
		Reason: "the pod client's test asks for this profile", ProxyURL: "http://airlock.example.test:3128", CAFile: caFile,
		HTTP: broker.client,
	})
	require.NoError(t, err)
	_, err = client.Grant(t.Context(), "EXAMPLE_SCHEDULER_GITHUB_READ")
	require.NoError(t, err)

	broker.mu.Lock()
	defer broker.mu.Unlock()
	require.NotEmpty(t, broker.protocols, "the broker was called")
	for _, protocol := range broker.protocols {
		require.Equal(t, "HTTP/1.1", protocol, "every broker call: %v", broker.protocols)
	}
}

func TestBrokerTokensPodClientNamesTheBrokersRefusal(t *testing.T) {
	t.Parallel()
	broker := newPodBroker(t, true)
	caFile, _ := podAuthorityFile(t)
	client, err := brokertokens.NewPod(brokertokens.PodConfig{
		BrokerURL: broker.URL, Token: cipherclient.ProjectedToken{Path: podTokenFile(t)}, Service: "example-scheduler",
		Reason: "the pod client's test asks for this profile", ProxyURL: "http://airlock.example.test:3128", CAFile: caFile,
	})
	require.NoError(t, err)
	_, err = client.Grant(t.Context(), "EXAMPLE_SCHEDULER_GITHUB_READ")
	require.ErrorContains(t, err, "denied")
	require.ErrorContains(t, err, "EXAMPLE_SCHEDULER_GITHUB_READ")
}

func TestBrokerTokensPodClientRefusesAnIncompleteConfiguration(t *testing.T) {
	t.Parallel()
	caFile, _ := podAuthorityFile(t)
	token := podTokenFile(t)
	complete := brokertokens.PodConfig{
		BrokerURL: "https://broker.example.test", Token: cipherclient.ProjectedToken{Path: token}, Service: "example-scheduler",
		Reason: "the pod client's test asks for this profile", ProxyURL: "http://airlock.example.test:3128", CAFile: caFile,
	}
	_, err := brokertokens.NewPod(complete)
	require.NoError(t, err)
	for name, change := range map[string]func(*brokertokens.PodConfig){
		"no broker":        func(c *brokertokens.PodConfig) { c.BrokerURL = "" },
		"untrusted broker": func(c *brokertokens.PodConfig) { c.BrokerURL = "http://broker.example.test" },
		"no token file":    func(c *brokertokens.PodConfig) { c.Token = cipherclient.ProjectedToken{} },
		"no service":       func(c *brokertokens.PodConfig) { c.Service = "" },
		"invalid service":  func(c *brokertokens.PodConfig) { c.Service = "Not A Service" },
		"no reason":        func(c *brokertokens.PodConfig) { c.Reason = "" },
		"no proxy":         func(c *brokertokens.PodConfig) { c.ProxyURL = "" },
		"no certificate":   func(c *brokertokens.PodConfig) { c.CAFile = "" },
	} {
		cfg := complete
		change(&cfg)
		_, err := brokertokens.NewPod(cfg)
		require.Error(t, err, name)
	}
}
