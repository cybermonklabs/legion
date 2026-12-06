//go:build ciexchange || switchharness

package api

//ci:builds packages/envoy ./cmd/cipherd cmdtest.BuildCommand ./cmd/cipherd in ../../..
//ci:builds packages/envoy ./internal/testnats/cmd/natsd cmdtest.BuildCommand ./internal/testnats/cmd/natsd in ../../..

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/go-jose/go-jose/v4"
	"github.com/go-jose/go-jose/v4/jwt"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/bus"
	brokerstoretest "github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/agentstream"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/cipher"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/outbox"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/oidc"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenfd"
	"github.com/sjawhar/envoy/privatebucket"
)

const (
	switchHarnessOwner         = "harness-owner@example.com"
	switchHarnessWriter        = "harness-writer@example.com"
	switchHarnessBrokerSubject = "system:serviceaccount:harness:dispatch"
	switchHarnessAccessSubject = "system:serviceaccount:harness:broker"
)

type switchHarnessPorts struct{ Dispatch, Issuer, Minter int }

func readSwitchHarnessPorts(lookup func(string) (string, bool)) (switchHarnessPorts, error) {
	ports := switchHarnessPorts{18180, 18181, 18182}
	for _, entry := range []struct {
		name string
		port *int
	}{
		{"SWITCH_HARNESS_DISPATCH_PORT", &ports.Dispatch}, {"SWITCH_HARNESS_ISSUER_PORT", &ports.Issuer}, {"SWITCH_HARNESS_MINTER_PORT", &ports.Minter},
	} {
		if raw, set := lookup(entry.name); set {
			port, err := strconv.Atoi(raw)
			if err != nil || port < 0 || port > 65535 {
				return switchHarnessPorts{}, fmt.Errorf("%s must be a port from 0 through 65535", entry.name)
			}
			*entry.port = port
		}
	}
	return ports, nil
}

// These inputs are for the run-owned process stack. The posted R11 invocation
// still owns its broker, issuer and NATS unless it explicitly selects this mode.
type switchHarnessOptions struct {
	ProcessProof                                                                                                     bool
	Host, ReadyFile, BrokerURL, BrokerTokenFile, DatabaseURL, NATSURL, NATSCredsFile, IssuerURL, BrokerAccessAccount string
	ListenerURL, ListenerTokenFile                                                                                   string
	DispatchFD, IssuerFD, MinterFD                                                                                   string
}

func readSwitchHarnessOptions(lookup func(string) (string, bool)) (switchHarnessOptions, error) {
	get := func(name string) string { value, _ := lookup(name); return strings.TrimSpace(value) }
	options := switchHarnessOptions{
		ProcessProof: get("SWITCH_HARNESS_PROCESS_PROOF") == "1",
		Host:         get("SWITCH_HARNESS_HOST"), ReadyFile: get("SWITCH_HARNESS_READY_FILE"),
		BrokerURL: get("SWITCH_HARNESS_BROKER_URL"), BrokerTokenFile: get("SWITCH_HARNESS_BROKER_TOKEN_FILE"),
		DatabaseURL: get("SWITCH_HARNESS_DATABASE_URL"), NATSURL: get("SWITCH_HARNESS_NATS_URL"),
		NATSCredsFile: get("SWITCH_HARNESS_NATS_CREDS_FILE"), BrokerAccessAccount: get("SWITCH_HARNESS_BROKER_ACCESS_ACCOUNT"),
		ListenerURL: get("SWITCH_HARNESS_LISTENER_URL"), ListenerTokenFile: get("SWITCH_HARNESS_LISTENER_TOKEN_FILE"),
		DispatchFD: get("SWITCH_HARNESS_DISPATCH_FD"), IssuerFD: get("SWITCH_HARNESS_ISSUER_FD"), MinterFD: get("SWITCH_HARNESS_MINTER_FD"),
	}
	if options.Host == "" {
		options.Host = "127.0.0.1"
	}
	if (options.BrokerURL == "") != (options.BrokerTokenFile == "") {
		return switchHarnessOptions{}, errors.New("SWITCH_HARNESS_BROKER_URL and SWITCH_HARNESS_BROKER_TOKEN_FILE must be set together")
	}
	if options.ProcessProof {
		options.IssuerURL = strings.TrimRight(get("SWITCH_HARNESS_ISSUER_URL"), "/")
		for _, input := range []struct{ name, value string }{
			{"SWITCH_HARNESS_BROKER_URL", options.BrokerURL}, {"SWITCH_HARNESS_BROKER_TOKEN_FILE", options.BrokerTokenFile},
			{"SWITCH_HARNESS_DATABASE_URL", options.DatabaseURL}, {"SWITCH_HARNESS_NATS_URL", options.NATSURL},
			{"SWITCH_HARNESS_NATS_CREDS_FILE", options.NATSCredsFile}, {"SWITCH_HARNESS_ISSUER_URL", options.IssuerURL},
			{"SWITCH_HARNESS_BROKER_ACCESS_ACCOUNT", options.BrokerAccessAccount}, {"SWITCH_HARNESS_READY_FILE", options.ReadyFile},
			{"SWITCH_HARNESS_LISTENER_URL", options.ListenerURL}, {"SWITCH_HARNESS_LISTENER_TOKEN_FILE", options.ListenerTokenFile},
		} {
			if input.value == "" {
				return switchHarnessOptions{}, fmt.Errorf("%s is required in process-proof mode", input.name)
			}
		}
	}
	return options, nil
}

type switchHarnessRig struct {
	t                                                     *testing.T
	ctx                                                   context.Context
	cancel                                                context.CancelFunc
	Dir                                                   string
	DispatchURL, IssuerURL, MinterURL, BrokerURL, NATSURL string
	BrokerPID, NATSPID                                    int
	Database                                              *store.Store
	API                                                   *server
	Handler                                               http.Handler
	issuer                                                *switchHarnessIssuer
	github                                                *switchHarnessGitHub
	bus                                                   *bus.Client
	people                                                map[string]string
	options                                               switchHarnessOptions
	scheduling                                            *switchHarnessDatabasePause
	pauseMu                                               sync.Mutex
	backgroundPaused                                      bool
	workers                                               sync.WaitGroup
	stopOnce                                              sync.Once
	stopped                                               chan struct{}
}

type switchHarnessIssuer struct {
	url, kid string
	key      *rsa.PrivateKey
}

func newSwitchHarnessIssuer(t *testing.T, dir, url string) *switchHarnessIssuer {
	t.Helper()
	path := filepath.Join(dir, "issuer-key.pem")
	raw, err := os.ReadFile(path)
	var key *rsa.PrivateKey
	if errors.Is(err, os.ErrNotExist) {
		key, err = rsa.GenerateKey(rand.Reader, 2048)
		if err == nil {
			err = os.WriteFile(path, pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)}), 0600)
		}
	} else if err == nil {
		block, _ := pem.Decode(raw)
		if block == nil {
			t.Fatal("SWITCH_HARNESS_DIR issuer-key.pem is not PEM")
		}
		key, err = x509.ParsePKCS1PrivateKey(block.Bytes)
	}
	if err != nil {
		t.Fatalf("load the disposable harness issuer key: %v", err)
	}
	public, err := x509.MarshalPKIXPublicKey(&key.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	digest := sha256.Sum256(public)
	return &switchHarnessIssuer{url: url, kid: hex.EncodeToString(digest[:]), key: key}
}

func (i *switchHarnessIssuer) mint(subject, audience string) (string, time.Time, error) {
	now := time.Now().UTC().Truncate(time.Second)
	return i.mintWith(subject, i.url, audience, now, now.Add(time.Hour))
}

// mintWith signs with the harness's one fixture key and the claims a driver chose: an issuer, an
// audience or a lifetime the verifier must refuse, or another subject, with no verifier stub and
// no key leaving the process.
func (i *switchHarnessIssuer) mintWith(subject, issuer, audience string, issued, expires time.Time) (string, time.Time, error) {
	claims := map[string]any{"iss": issuer, "sub": subject, "aud": []string{audience}, "iat": issued.Unix(), "nbf": issued.Add(-time.Second).Unix(), "exp": expires.Unix()}
	if parts := strings.Split(subject, ":"); len(parts) == 4 && parts[0] == "system" && parts[1] == "serviceaccount" {
		claims["kubernetes.io"] = map[string]any{"namespace": parts[2], "serviceaccount": map[string]string{"name": parts[3], "uid": "switchharness-service-account"}, "pod": map[string]string{"name": "switchharness-pod", "uid": "switchharness-pod"}}
	}
	body, err := json.Marshal(claims)
	if err != nil {
		return "", time.Time{}, err
	}
	signer, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.RS256, Key: i.key}, (&jose.SignerOptions{}).WithType("JWT").WithHeader("kid", i.kid))
	if err != nil {
		return "", time.Time{}, err
	}
	signed, err := signer.Sign(body)
	if err != nil {
		return "", time.Time{}, err
	}
	token, err := signed.CompactSerialize()
	return token, expires, err
}

func (i *switchHarnessIssuer) handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /.well-known/openid-configuration", func(w http.ResponseWriter, r *http.Request) {
		WriteJSON(w, 200, map[string]any{"issuer": i.url, "jwks_uri": i.url + "/keys", "id_token_signing_alg_values_supported": []string{"RS256"}})
	})
	mux.HandleFunc("GET /keys", func(w http.ResponseWriter, r *http.Request) {
		WriteJSON(w, 200, jose.JSONWebKeySet{Keys: []jose.JSONWebKey{{Key: &i.key.PublicKey, KeyID: i.kid, Algorithm: "RS256", Use: "sig"}}})
	})
	return mux
}

func harnessListen(t *testing.T, port int) net.Listener {
	t.Helper()
	return harnessListenAt(t, "127.0.0.1", port, "")
}

func harnessListenAt(t *testing.T, host string, port int, descriptor string) net.Listener {
	t.Helper()
	var listener net.Listener
	var err error
	if descriptor != "" {
		socket, inspectErr := listenfd.Inspect("harness listener descriptor", descriptor)
		if inspectErr != nil {
			t.Fatal(inspectErr)
		}
		listener, err = listenfd.Adopt(socket)
	} else {
		listener, err = net.Listen("tcp", net.JoinHostPort(host, strconv.Itoa(port)))
	}
	if err != nil {
		t.Fatalf("listen on harness address %s:%d: %v", host, port, err)
	}
	t.Cleanup(func() { listener.Close() })
	return listener
}

func harnessServe(t *testing.T, listener net.Listener, handler http.Handler) {
	t.Helper()
	server := &http.Server{Handler: handler, ReadHeaderTimeout: 10 * time.Second}
	go func() {
		if err := server.Serve(listener); err != nil && !errors.Is(err, http.ErrServerClosed) && !errors.Is(err, net.ErrClosed) {
			t.Errorf("harness HTTP server: %v", err)
		}
	}()
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := server.Shutdown(ctx); err != nil {
			t.Errorf("stop harness HTTP server: %v", err)
		}
	})
}

func harnessOwnedProcess(t *testing.T, name string, cmd *exec.Cmd) (*cmdtest.Process, int) {
	t.Helper()
	process := cmdtest.Start(t, name, cmd)
	t.Cleanup(func() {
		_ = cmd.Process.Signal(syscall.SIGTERM)
		select {
		case <-process.Exited:
		case <-time.After(15 * time.Second):
			_ = cmd.Process.Kill()
			<-process.Exited
		}
	})
	return process, cmd.Process.Pid
}

func harnessEnvironment(prefix string, values ...string) []string {
	env := make([]string, 0, len(os.Environ())+len(values))
	for _, entry := range os.Environ() {
		if !strings.HasPrefix(entry, prefix) && !strings.HasPrefix(entry, "KUBERNETES_SERVICE_HOST=") {
			env = append(env, entry)
		}
	}
	return append(env, values...)
}

func harnessBinary(t *testing.T, variable, target, name string) string {
	t.Helper()
	if path := os.Getenv(variable); path != "" {
		return path
	}
	return cmdtest.BuildCommand(t, cmdtest.Command{Name: name, Dir: filepath.Join("..", "..", ".."), Target: target, Flags: []string{"-p", "1"}})
}

func (rig *switchHarnessRig) startOwnedNATS() {
	binary := harnessBinary(rig.t, "SWITCH_HARNESS_NATSD_BINARY", "./internal/testnats/cmd/natsd", "switchharness-natsd")
	cmd := exec.Command(binary, "-p", "-1", "-store_dir", filepath.Join(rig.Dir, "nats-store"))
	cmd.Env = harnessEnvironment("NATS_")
	process, pid := harnessOwnedProcess(rig.t, "switchharness natsd", cmd)
	expression := regexp.MustCompile(`Listening for client connections on (127\.0\.0\.1:[0-9]+)`)
	address := testwait.Until(rig.t, "natsd to report its bound client address", func() (string, bool) {
		output := process.Output.String()
		if match := expression.FindStringSubmatch(output); len(match) == 2 {
			return match[1], true
		}
		select {
		case <-process.Exited:
			rig.t.Fatalf("natsd exited before reporting its address: %s", output)
		default:
		}
		return output, false
	})
	rig.NATSURL = "nats://" + address
	rig.NATSPID = pid
	rig.watchProcess("natsd", process)
}

func (rig *switchHarnessRig) watchProcess(name string, process *cmdtest.Process) {
	go func() {
		select {
		case <-rig.ctx.Done():
			return
		case <-process.Exited:
			if rig.ctx.Err() == nil {
				rig.t.Errorf("owned %s exited before the harness stopped: %s", name, process.Output.String())
				rig.stop()
			}
		}
	}()
}

func (rig *switchHarnessRig) writeServiceToken(path, subject, audience string) error {
	token, _, err := rig.mintServiceToken(rig.ctx, subject, audience)
	if err != nil {
		return err
	}
	// Account.Read opens the path for each call. Rename prevents a renewal read
	// from seeing an empty or partially written token.
	fresh := path + ".renewing"
	if err := os.WriteFile(fresh, []byte(token+"\n"), 0600); err != nil {
		return err
	}
	return os.Rename(fresh, path)
}

func (rig *switchHarnessRig) renewServiceToken(path, subject, audience string) {
	if err := rig.writeServiceToken(path, subject, audience); err != nil {
		rig.t.Fatal(err)
	}
	go func() {
		ticker := time.NewTicker(30 * time.Minute)
		defer ticker.Stop()
		for {
			select {
			case <-rig.ctx.Done():
				return
			case <-ticker.C:
				if err := rig.writeServiceToken(path, subject, audience); err != nil {
					rig.t.Errorf("renew disposable harness service token: %v", err)
					rig.stop()
					return
				}
			}
		}
	}()
}

func (rig *switchHarnessRig) mintServiceToken(ctx context.Context, subject, audience string) (string, time.Time, error) {
	if rig.issuer != nil {
		return rig.issuer.mint(subject, audience)
	}
	payload, err := json.Marshal(map[string]string{"subject": subject, "audience": audience})
	if err != nil {
		return "", time.Time{}, err
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, rig.IssuerURL+"/_dev/mint", bytes.NewReader(payload))
	if err != nil {
		return "", time.Time{}, err
	}
	request.Header.Set("Content-Type", "application/json")
	response, err := (&http.Client{Timeout: 10 * time.Second}).Do(request)
	if err != nil {
		return "", time.Time{}, fmt.Errorf("mint through persistent issuer: %w", err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		io.Copy(io.Discard, response.Body)
		return "", time.Time{}, fmt.Errorf("persistent issuer mint answered HTTP %d", response.StatusCode)
	}
	var answer struct {
		Token string `json:"token"`
	}
	if err := json.NewDecoder(response.Body).Decode(&answer); err != nil {
		return "", time.Time{}, err
	}
	parsed, err := jwt.ParseSigned(answer.Token, []jose.SignatureAlgorithm{jose.RS256})
	if err != nil {
		return "", time.Time{}, err
	}
	// Expiry is response metadata, not an authorization decision. The real OIDC
	// verifiers in Dispatch, the broker and NATS verify this token when used.
	var claims jwt.Claims
	if err := parsed.UnsafeClaimsWithoutVerification(&claims); err != nil {
		return "", time.Time{}, err
	}
	if claims.Expiry == nil {
		return "", time.Time{}, errors.New("persistent issuer minted a token without exp")
	}
	return answer.Token, claims.Expiry.Time(), nil
}

func (rig *switchHarnessRig) startOwnedBroker(accessTokenFile string) {
	if os.Getenv("BROKER_TEST_DATABASE_URL") == "" && os.Getenv("SWITCH_HARNESS_BROKER_DATABASE_URL") == "" {
		rig.t.Fatal("BROKER_TEST_DATABASE_URL is required for the owned cmd/cipherd process")
	}
	databaseURL := os.Getenv("SWITCH_HARNESS_BROKER_DATABASE_URL")
	if databaseURL == "" {
		databaseURL = brokerstoretest.DatabaseURL(rig.t)
	}
	memory := filepath.Join(rig.Dir, "broker-memory.json")
	if err := os.WriteFile(memory, []byte(`{"secrets":[]}`), 0600); err != nil {
		rig.t.Fatal(err)
	}
	signInSecret := filepath.Join(rig.Dir, "broker-signin-secret")
	if err := os.WriteFile(signInSecret, []byte("disposable-harness-secret"), 0600); err != nil {
		rig.t.Fatal(err)
	}
	binary := harnessBinary(rig.t, "SWITCH_HARNESS_CIPHERD_BINARY", "./cmd/cipherd", "switchharness-cipherd")
	cmd := exec.Command(binary)
	cmd.Env = harnessEnvironment("BROKER_",
		"BROKER_DATABASE_URL="+databaseURL, "BROKER_LISTEN_ADDR=127.0.0.1:0", "BROKER_PUBLIC_URL=http://127.0.0.1:0",
		"BROKER_METRICS_LISTEN_ADDR=127.0.0.1:0", "BROKER_DRAIN_SECONDS=0", "BROKER_SECRETS_STORE=memory",
		"BROKER_SECRETS_PREFIX=switchharness/", "BROKER_MEMORY_SECRETS_FILE="+memory,
		"BROKER_SIGNIN_ISSUER="+rig.IssuerURL, "BROKER_SIGNIN_CLIENT_ID=switchharness", "BROKER_SIGNIN_CLIENT_SECRET_FILE="+signInSecret, "BROKER_SIGNIN_DOMAIN=example.com",
		"BROKER_K8S_OIDC_ISSUER="+rig.IssuerURL, "BROKER_K8S_OIDC_AUDIENCE=legion-broker-pod "+serviceTokenAudience,
		"BROKER_API_ACCOUNTS=dispatch="+switchHarnessBrokerSubject,
		"BROKER_PROJECT_ACCESS_URL="+rig.DispatchURL, "BROKER_PROJECT_ACCESS_TOKEN_FILE="+accessTokenFile,
		"BROKER_EXCHANGE_K8S_AUDIENCE=legion-broker-exchange", "BROKER_EXCHANGE_ACCOUNTS=system:serviceaccount:harness:outside===switchharness-outside")
	process, pid := harnessOwnedProcess(rig.t, "switchharness cmd/cipherd", cmd)
	address := testwait.Until(rig.t, "cmd/cipherd to report its bound API address", func() (string, bool) {
		output := process.Output.String()
		for _, line := range strings.Split(output, "\n") {
			var record struct {
				Message string `json:"message"`
				Addr    string `json:"addr"`
			}
			if json.Unmarshal([]byte(line), &record) == nil && record.Message == "broker listening" && record.Addr != "" {
				return record.Addr, true
			}
		}
		select {
		case <-process.Exited:
			rig.t.Fatalf("cmd/cipherd exited before reporting its address: %s", output)
		default:
		}
		return output, false
	})
	rig.BrokerURL = "http://" + address
	rig.BrokerPID = pid
	rig.watchProcess("cmd/cipherd", process)
}

func newSwitchHarnessRig(t *testing.T, ports switchHarnessPorts) *switchHarnessRig {
	t.Helper()
	options, err := readSwitchHarnessOptions(os.LookupEnv)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	rig := &switchHarnessRig{t: t, ctx: ctx, cancel: cancel, options: options, stopped: make(chan struct{}), people: map[string]string{}}
	t.Cleanup(cancel)
	rig.Dir = os.Getenv("SWITCH_HARNESS_DIR")
	if rig.Dir == "" {
		rig.Dir = t.TempDir()
	} else if err := os.MkdirAll(rig.Dir, 0700); err != nil {
		t.Fatal(err)
	}
	dispatchListener := harnessListenAt(t, options.Host, ports.Dispatch, options.DispatchFD)
	minterListener := harnessListenAt(t, options.Host, ports.Minter, options.MinterFD)
	rig.DispatchURL = "http://" + dispatchListener.Addr().String()
	rig.MinterURL = "http://" + minterListener.Addr().String()
	rig.IssuerURL = options.IssuerURL
	if rig.IssuerURL == "" {
		issuerListener := harnessListenAt(t, options.Host, ports.Issuer, options.IssuerFD)
		rig.IssuerURL = "http://" + issuerListener.Addr().String()
		rig.issuer = newSwitchHarnessIssuer(t, rig.Dir, rig.IssuerURL)
		harnessServe(t, issuerListener, rig.issuer.handler())
	}
	confirmers, err := ParseClosingConfirmers(os.Getenv("DISPATCH_CLOSING_CONFIRMERS"))
	if err != nil {
		t.Fatal(err)
	}
	stoppers, err := ParseRepositoryStoppers(os.Getenv("DISPATCH_REPOSITORY_STOPPERS"), confirmers)
	if err != nil {
		t.Fatal(err)
	}
	// The production parser, so an entry it refuses refuses the harness before it serves.
	readers, err := ParsePrivacyReaders(os.Getenv("DISPATCH_PRIVACY_READERS"))
	if err != nil {
		t.Fatal(err)
	}
	accounts := []string{switchHarnessAccessSubject}
	if options.BrokerAccessAccount != "" {
		accounts = append(accounts, options.BrokerAccessAccount)
	}
	if setting, set := os.LookupEnv("SWITCH_HARNESS_ACCESS_ACCOUNTS"); set {
		for _, subject := range strings.Split(setting, ",") {
			if subject = strings.TrimSpace(subject); subject != "" {
				accounts = append(accounts, subject)
			}
		}
	} else {
		for _, subject := range confirmers {
			accounts = append(accounts, subject)
		}
	}
	slices.Sort(accounts)
	accounts = slices.Compact(accounts)
	rig.Database = openSwitchHarnessDatabase(t, ctx, options.DatabaseURL)
	if options.ProcessProof {
		rig.scheduling = newSwitchHarnessDatabasePause()
		rig.Database = storetest.TracedStore(t, rig.Database, rig.scheduling)
		// Always release the scheduling barrier before any worker/pool cleanup.
		t.Cleanup(rig.scheduling.Resume)
	}
	accessTokenFile := filepath.Join(rig.Dir, "broker-dispatch-access-token")
	if !options.ProcessProof {
		rig.renewServiceToken(accessTokenFile, switchHarnessAccessSubject, serviceTokenAudience)
	}
	accountTokenFile := options.BrokerTokenFile
	rig.BrokerURL = options.BrokerURL
	if rig.BrokerURL == "" {
		accountTokenFile = filepath.Join(rig.Dir, "dispatch-broker-account-token")
		rig.renewServiceToken(accountTokenFile, switchHarnessBrokerSubject, serviceTokenAudience)
		rig.startOwnedBroker(accessTokenFile)
	}
	rig.NATSURL = options.NATSURL
	ownedNATS := rig.NATSURL == ""
	if rig.NATSURL == "" {
		rig.startOwnedNATS()
	}
	busOptions := []bus.ConnectOption{bus.WithName("dispatch-switchharness")}
	if ownedNATS {
		busOptions = append(busOptions, bus.WithEnvironment(func(name string) (string, bool) {
			if strings.HasPrefix(name, "NATS_") || name == "ENVOY_NATS_SOCKS5_PROXY" {
				return "", false
			}
			return os.LookupEnv(name)
		}))
	} else if options.NATSCredsFile != "" {
		busOptions = append(busOptions, bus.WithEnvironment(func(name string) (string, bool) {
			if name == bus.ServiceTokenFileEnvVar {
				return options.NATSCredsFile, true
			}
			if strings.HasPrefix(name, "NATS_") || name == "ENVOY_NATS_SOCKS5_PROXY" {
				return "", false
			}
			return os.LookupEnv(name)
		}))
	}
	rig.bus, err = bus.ConnectOwningStream([]string{rig.NATSURL}, busOptions...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(rig.bus.Close)
	verifier, err := oidc.New(ctx, rig.IssuerURL, serviceTokenAudience)
	if err != nil {
		t.Fatal(err)
	}
	rig.github = newSwitchHarnessGitHub(t, rig.Dir)
	bucketBus := privatebucket.NewClient(rig.bus)
	var bucketControls *switchHarnessBucketControls
	if options.ProcessProof {
		wrapped, controls := newSwitchHarnessBusClient(ctx, rig.bus)
		bucketBus, bucketControls = privatebucket.NewClient(wrapped), controls
	}
	privateBucket := access.NewBucket(func(context.Context) (access.BusClient, error) { return bucketBus, nil }, 1, rig.Database.Pool)
	renamePairs, err := store.ReadRepoRenames(ctx, rig.Database.Pool)
	if err != nil {
		t.Fatal(err)
	}
	var conversation agentstream.Source
	if options.ProcessProof {
		conversation = agentstream.NewNATS(rig.bus.Connection())
	}
	handler, _, deps, served := buildTestServer(t, testServerOptions{
		store: rig.Database, system: rig.Database, lifetime: ctx, oidc: verifier, accessAccounts: accounts, closingConfirmers: confirmers, repositoryStoppers: stoppers,
		privacyReaders: readers,
		app:            rig.github.app(t), githubAPIBase: rig.github.server.URL, agentSecretsURL: rig.BrokerURL, agentSecretsTokenFile: accountTokenFile,
		servedOrigins: []string{rig.DispatchURL}, renames: refs.NewRenames(renamePairs),
		envoyURL: options.ListenerURL, envoyAccountTokenFile: options.ListenerTokenFile,
		outboxPublishes: options.ProcessProof, agentStream: conversation,
		privateBucket: func(*store.Store) *access.Bucket { return privateBucket }, agentPublisher: rig.bus,
		brokerTokens: func(database *store.Store) *ciphertoken.Verifier {
			verified, err := ciphertoken.New(ciphertoken.Options{
				BrokerURL: rig.BrokerURL, Account: ciphertoken.NewAccountToken(cipher.TokenFileSetting, accountTokenFile),
				Origins: []string{rig.DispatchURL}, Replay: store.NewDPoPProofs(database.Pool),
				Address:        auth.ForwardedAddress,
				ServesReadOnly: true, ServesResults: true, ServesApproveOnly: true,
			})
			if err != nil {
				t.Fatal(err)
			}
			return verified
		},
	}, t.Cleanup)
	rig.API = served
	rig.Handler = handler
	seedPeople(t, rig.Database, switchHarnessOwner, switchHarnessWriter)
	for _, person := range []string{switchHarnessOwner, switchHarnessWriter} {
		rig.people[person] = mintPersonalToken(t, handler, person, "switchharness-"+strconv.FormatInt(time.Now().UnixNano(), 10), nil).Token
	}
	mux := http.NewServeMux()
	// Guard the entire registered API mux before dispatch, just as routes.New does.
	mux.Handle("/", WithPrivacyReaders(deps, handler))
	rig.installControls(mux)
	if options.ProcessProof {
		installSwitchHarnessDependencyControls(mux, bucketControls)
		mux.HandleFunc("POST /harness/background/pause", func(w http.ResponseWriter, r *http.Request) {
			rig.pauseMu.Lock()
			defer rig.pauseMu.Unlock()
			if rig.backgroundPaused {
				WriteJSON(w, http.StatusOK, map[string]bool{"paused": true})
				return
			}
			if err := deps.Docs.Quiesce(r.Context()); err != nil {
				http.Error(w, err.Error(), http.StatusServiceUnavailable)
				return
			}
			awaitQuietDatabase(t, rig.Database, false)
			if err := rig.scheduling.Pause(r.Context()); err != nil {
				http.Error(w, err.Error(), http.StatusServiceUnavailable)
				return
			}
			rig.backgroundPaused = true
			WriteJSON(w, http.StatusOK, map[string]bool{"paused": true})
		})
		mux.HandleFunc("POST /harness/background/resume", func(w http.ResponseWriter, r *http.Request) {
			rig.pauseMu.Lock()
			defer rig.pauseMu.Unlock()
			rig.scheduling.Resume()
			rig.backgroundPaused = false
			WriteJSON(w, http.StatusOK, map[string]bool{"paused": false})
		})
		harnessServe(t, dispatchListener, rig.scheduling.Middleware(mux))
	} else {
		harnessServe(t, dispatchListener, mux)
	}
	harnessServe(t, minterListener, http.HandlerFunc(rig.mint))
	rig.startBackground(deps, privateBucket)
	for _, key := range strings.Split(os.Getenv("SWITCH_HARNESS_PROJECTS"), ",") {
		if key = strings.TrimSpace(key); key != "" {
			if _, err := rig.seedProject(key, "example/"+strings.ToLower(key)); err != nil {
				t.Fatal(err)
			}
		}
	}
	fmt.Printf("switchharness processes dispatch_pid=%d broker_pid=%d nats_pid=%d broker_url=%s nats_url=%s\n", os.Getpid(), rig.BrokerPID, rig.NATSPID, rig.BrokerURL, rig.NATSURL)
	fmt.Printf("switchharness urls dispatch=%s issuer=%s minter=%s github=%s\n", rig.DispatchURL, rig.IssuerURL, rig.MinterURL, rig.github.server.URL)
	return rig
}

// A supplied database belongs to the process driver. Close only this process's
// pools; storetest owns and drops only the disposable database it creates.
func openSwitchHarnessDatabase(t *testing.T, ctx context.Context, dsn string) *store.Store {
	t.Helper()
	if dsn == "" {
		if os.Getenv("DISPATCH_TEST_DATABASE_URL") == "" {
			t.Fatal("DISPATCH_TEST_DATABASE_URL is required when SWITCH_HARNESS_DATABASE_URL is unset")
		}
		return storetest.Open(t)
	}
	database, err := store.Open(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(database.Pool.Close)
	if err := database.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	return database
}

// renameRepositories is one boot's repository rename pass, as cmd/dispatch's renameRepositories
// runs it: the pairs read now, every line bounded together, failures counted and logged, and the
// start continuing. A line a missed membership write refuses is written by a later boot.
func (rig *switchHarnessRig) renameRepositories(deps Deps) store.RepoRenamePass {
	renameCtx, endRename := context.WithTimeout(store.WithSystemWork(rig.ctx), 30*time.Second)
	defer endRename()
	renamePairs, readErr := store.ReadRepoRenames(renameCtx, rig.Database.Pool)
	pass := store.RewriteRenamedRepositories(renameCtx, rig.Database.Pool, renamePairs, deps.GitHub.RepositoryID)
	if readErr != nil {
		pass.Failures++
		pass.Left = store.RepoRenamesLeft{}
	}
	const summary = "switchharness: rewrote renamed repositories' old names"
	if err := pass.Err(); err != nil {
		slog.Error(summary, append(pass.LogArgs(), "error", err)...)
	} else {
		slog.Info(summary, pass.LogArgs()...)
	}
	return pass
}

func (rig *switchHarnessRig) startBackground(deps Deps, privateBucket *access.Bucket) {
	rig.t.Helper()
	// Membership recovery follows the actual rename pass, as it does at boot.
	rig.renameRepositories(deps)
	outboxPool, err := rig.Database.Pool.Outbox()
	if err != nil {
		rig.t.Fatal(err)
	}
	listen := rig.Database.Pool.Listener
	if rig.scheduling != nil {
		listen = func(ctx context.Context) (*pgx.Conn, error) {
			return rig.Database.Pool.Listener(rig.scheduling.Dedicated(ctx))
		}
	}
	outboxDeps := outbox.Deps{Store: &store.Store{Pool: outboxPool}, Publisher: rig.bus, Broker: deps.Events, Listen: listen, KeptLanes: rig.bus}
	if rig.options.ProcessProof {
		holders := roles.NewBuckets(rig.bus, roles.Windows{})
		outboxDeps.RoleClaims, outboxDeps.Sessions = holders, holders
		outboxDeps.PostIssueMessage = rig.API.postSystemMessage
		outboxDeps.RefreshListenerRecord = func(ctx context.Context) bool {
			rig.API.refreshListenerRecord(ctx)
			return true
		}
	}
	publisher := outbox.New(outboxDeps)
	rig.t.Cleanup(func() {
		if rig.scheduling != nil {
			rig.scheduling.Resume()
		}
		rig.cancel()
		rig.workers.Wait()
	})
	rig.runBackground(func(ctx context.Context) { publisher.Run(ctx) })
	rig.runBackground(func(ctx context.Context) {
		for {
			changed := rig.bus.ConnectionChanged()
			if rig.bus.Connected() {
				break
			}
			select {
			case <-ctx.Done():
				return
			case <-changed:
			}
		}
		access.ReconcilePrivateBucketEvery(ctx, privateBucket, privatebucket.ReconcileEvery)
	})
	rig.runBackground(func(ctx context.Context) {
		access.ReconcileRepositoryMembershipsEvery(ctx, rig.Database.Pool, deps.GitHub)
	})
	rig.runBackground(func(ctx context.Context) { RunClosingCompletions(ctx, deps) })
}

func (rig *switchHarnessRig) runBackground(work func(context.Context)) {
	rig.workers.Add(1)
	go func() {
		defer rig.workers.Done()
		work(store.WithSystemWork(rig.ctx))
	}()
}

func (rig *switchHarnessRig) writeReadyFile() error {
	if rig.options.ReadyFile == "" {
		return nil
	}
	body, err := json.Marshal(map[string]any{
		"dispatch_url": rig.DispatchURL, "issuer_url": rig.IssuerURL, "minter_url": rig.MinterURL,
		"broker_url": rig.BrokerURL, "nats_url": rig.NATSURL, "github_url": rig.github.server.URL,
		"dispatch_pid": os.Getpid(), "broker_pid": rig.BrokerPID, "nats_pid": rig.NATSPID,
		"database_owned": rig.options.DatabaseURL == "", "process_proof": rig.options.ProcessProof,
	})
	if err != nil {
		return err
	}
	file, err := os.CreateTemp(filepath.Dir(rig.options.ReadyFile), ".switchharness-ready-*")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	if _, err := file.Write(append(body, '\n')); err != nil {
		file.Close()
		return err
	}
	if err := file.Close(); err != nil {
		return err
	}
	return os.Rename(file.Name(), rig.options.ReadyFile)
}

func (rig *switchHarnessRig) stop() { rig.stopOnce.Do(func() { rig.cancel(); close(rig.stopped) }) }

func (rig *switchHarnessRig) mint(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost || r.URL.Path != "/v1/tokens" {
		http.NotFound(w, r)
		return
	}
	var input struct {
		Subject string `json:"subject"`
		Person  string `json:"person"`
		// The test-only signing controls, each defaulting to what a projected token carries.
		Issuer    *string `json:"issuer"`
		Audience  *string `json:"audience"`
		IssuedAt  *int64  `json:"iat"`
		ExpiresAt *int64  `json:"exp"`
	}
	if err := decodeJSON(r, &input); err != nil {
		rig.API.writeHandlerError(w, r, err)
		return
	}
	if (input.Subject == "") == (input.Person == "") {
		http.Error(w, "name exactly one subject or seeded person", 400)
		return
	}
	signing := input.Issuer != nil || input.Audience != nil || input.IssuedAt != nil || input.ExpiresAt != nil
	if input.Person != "" && signing {
		http.Error(w, "signing controls apply to a subject's token alone", 400)
		return
	}
	if input.Person != "" {
		token, found := rig.people[input.Person]
		if !found {
			http.Error(w, "person is not seeded", 400)
			return
		}
		WriteJSON(w, 200, map[string]any{"token": token, "expires_at": nil})
		return
	}
	now := time.Now().UTC().Truncate(time.Second)
	issuer, audience, issued, expires := rig.issuer.url, serviceTokenAudience, now, now.Add(time.Hour)
	if input.Issuer != nil {
		issuer = *input.Issuer
	}
	if input.Audience != nil {
		audience = *input.Audience
	}
	if input.IssuedAt != nil {
		issued = time.Unix(*input.IssuedAt, 0).UTC()
	}
	if input.ExpiresAt != nil {
		expires = time.Unix(*input.ExpiresAt, 0).UTC()
	}
	var token string
	var err error
	if signing {
		token, expires, err = rig.issuer.mintWith(input.Subject, issuer, audience, issued, expires)
	} else {
		token, expires, err = rig.mintServiceToken(r.Context(), input.Subject, serviceTokenAudience)
	}
	if err != nil {
		http.Error(w, "cannot sign disposable service token", 500)
		return
	}
	WriteJSON(w, 200, map[string]any{"token": token, "expires_at": expires})
}

func (rig *switchHarnessRig) seedProject(key, repository string) (int, error) {
	ctx := rig.ctx
	var exists bool
	if err := rig.Database.Pool.QueryRow(ctx, `select exists(select 1 from projects where key=$1)`, key).Scan(&exists); err != nil {
		return 0, err
	}
	if exists {
		return http.StatusOK, nil
	}
	request := func(method, path string, body any) *httptest.ResponseRecorder {
		payload, _ := json.Marshal(body)
		r := httptest.NewRequest(method, path, bytes.NewReader(payload))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("X-Dispatch-User", switchHarnessOwner)
		answer := httptest.NewRecorder()
		rig.Handler.ServeHTTP(answer, r)
		return answer
	}
	answer := request(http.MethodPost, "/api/v1/projects", map[string]string{"key": key, "name": key})
	if answer.Code != http.StatusCreated {
		return answer.Code, fmt.Errorf("seed public harness project: %s", answer.Body.String())
	}
	if repository != "" {
		answer = request(http.MethodPut, "/api/v1/projects/"+key+"/default-repository", map[string]string{"repo": repository})
		if answer.Code != http.StatusOK {
			return answer.Code, fmt.Errorf("seed default repository: %s", answer.Body.String())
		}
	}
	var event model.Event
	err := access.WriteWithBucket(ctx, rig.Database.Pool.Begin, rig.API.deps.PrivateBucket, func(tx pgx.Tx, bucket *access.BucketWrite) error {
		if _, err := access.LockForAccessWrite(ctx, tx, key, "", ""); err != nil {
			return err
		}
		_, written, err := access.AddPrincipal(ctx, tx, bucket, rig.API.deps.Events, key, access.PrincipalPerson, switchHarnessWriter, model.Actor{Kind: "user", ID: switchHarnessOwner})
		event = written
		return err
	})
	if err == nil {
		rig.API.publish(ctx, event)
	}
	return http.StatusCreated, err
}

func (rig *switchHarnessRig) ownerControl(next http.HandlerFunc) http.HandlerFunc {
	return withAPIVersion(apiV2, func(w http.ResponseWriter, r *http.Request) {
		owner := r.Clone(r.Context())
		owner.Header.Del("Authorization")
		owner.Header.Del("DPoP")
		owner.Header.Set("X-Dispatch-User", switchHarnessOwner)
		rig.API.withViewer(next)(w, owner)
	})
}

func (rig *switchHarnessRig) installControls(mux *http.ServeMux) {
	mux.HandleFunc("GET /harness/confirmers", func(w http.ResponseWriter, r *http.Request) {
		WriteJSON(w, 200, map[string]any{"confirmers": rig.API.deps.ClosingConfirmers, "repository_stoppers": rig.API.repositoryStopperNames()})
	})
	mux.HandleFunc("POST /harness/projects", func(w http.ResponseWriter, r *http.Request) {
		var input struct {
			Project           string `json:"project"`
			DefaultRepository string `json:"default_repository"`
		}
		if err := decodeJSON(r, &input); err != nil {
			rig.API.writeHandlerError(w, r, err)
			return
		}
		status, err := rig.seedProject(input.Project, input.DefaultRepository)
		if err != nil {
			http.Error(w, err.Error(), status)
			return
		}
		r.SetPathValue("key", input.Project)
		rig.ownerControl(rig.API.getProjectPrivacy)(w, r)
	})
	mux.HandleFunc("POST /harness/projects/{key}/close", rig.ownerControl(func(w http.ResponseWriter, r *http.Request) {
		_, committed, err := rig.API.startClosing(r.Context(), r.PathValue("key"), model.Actor{Kind: "user", ID: switchHarnessOwner})
		rig.API.publish(r.Context(), committed...)
		if err != nil {
			rig.API.writeAccessError(w, r, err)
			return
		}
		rig.API.getProjectPrivacy(w, r)
	}))
	mux.HandleFunc("POST /harness/projects/{key}/switch", rig.ownerControl(func(w http.ResponseWriter, r *http.Request) {
		answer := httptest.NewRecorder()
		rig.API.answerSwitchToPrivate(answer, r, r.PathValue("key"), model.Actor{Kind: "user", ID: switchHarnessOwner})
		if answer.Code == http.StatusOK {
			rig.API.getProjectPrivacy(w, r)
			return
		}
		for name, values := range answer.Header() {
			w.Header()[name] = values
		}
		w.WriteHeader(answer.Code)
		w.Write(answer.Body.Bytes())
	}))
	mux.HandleFunc("POST /harness/projects/{key}/complete", rig.ownerControl(func(w http.ResponseWriter, r *http.Request) {
		_, committed, err := rig.API.completeSwitch(r.Context(), r.PathValue("key"))
		rig.API.publish(r.Context(), committed...)
		if err != nil {
			rig.API.writeAccessError(w, r, err)
			return
		}
		rig.API.getProjectPrivacy(w, r)
	}))
	mux.HandleFunc("POST /harness/projects/{key}/public", rig.ownerControl(func(w http.ResponseWriter, r *http.Request) {
		var event model.Event
		err := access.WriteWithBucket(r.Context(), rig.API.deps.Store.Pool.Begin, rig.API.deps.PrivateBucket, func(tx pgx.Tx, bucket *access.BucketWrite) error {
			by := model.Actor{Kind: "user", ID: switchHarnessOwner}
			if err := lockClosingForOwner(r.Context(), tx, r.PathValue("key"), by); err != nil {
				return err
			}
			_, written, err := access.SetVisibility(r.Context(), tx, bucket, rig.API.deps.Events, r.PathValue("key"), model.ProjectPublic, by)
			event = written
			return err
		})
		if err != nil {
			rig.API.writeAccessError(w, r, err)
			return
		}
		rig.API.publish(r.Context(), event)
		rig.API.getProjectPrivacy(w, r)
	}))
	mux.HandleFunc("POST /harness/github/repositories", rig.github.control)
	mux.HandleFunc("POST /harness/stop", func(w http.ResponseWriter, r *http.Request) {
		WriteJSON(w, 200, map[string]string{"state": "stopping"})
		rig.stop()
	})
}
