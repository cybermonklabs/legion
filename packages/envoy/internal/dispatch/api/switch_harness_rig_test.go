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
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/bus"
	brokerstoretest "github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/cipher"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/outbox"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/oidc"
	"github.com/sjawhar/envoy/internal/testwait"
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
	expires := now.Add(time.Hour)
	claims := map[string]any{"iss": i.url, "sub": subject, "aud": []string{audience}, "iat": now.Unix(), "nbf": now.Add(-time.Second).Unix(), "exp": expires.Unix()}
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
	listener, err := net.Listen("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)))
	if err != nil {
		t.Fatalf("listen on harness port %d: %v", port, err)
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
	token, _, err := rig.issuer.mint(subject, audience)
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
	ctx, cancel := context.WithCancel(t.Context())
	rig := &switchHarnessRig{t: t, ctx: ctx, cancel: cancel, stopped: make(chan struct{}), people: map[string]string{}}
	t.Cleanup(cancel)
	rig.Dir = os.Getenv("SWITCH_HARNESS_DIR")
	if rig.Dir == "" {
		rig.Dir = t.TempDir()
	} else if err := os.MkdirAll(rig.Dir, 0700); err != nil {
		t.Fatal(err)
	}
	dispatchListener := harnessListen(t, ports.Dispatch)
	issuerListener := harnessListen(t, ports.Issuer)
	minterListener := harnessListen(t, ports.Minter)
	rig.DispatchURL = "http://" + dispatchListener.Addr().String()
	rig.IssuerURL = "http://" + issuerListener.Addr().String()
	rig.MinterURL = "http://" + minterListener.Addr().String()
	rig.issuer = newSwitchHarnessIssuer(t, rig.Dir, rig.IssuerURL)
	harnessServe(t, issuerListener, rig.issuer.handler())
	confirmers, err := ParseClosingConfirmers(os.Getenv("DISPATCH_CLOSING_CONFIRMERS"))
	if err != nil {
		t.Fatal(err)
	}
	stoppers, err := ParseRepositoryStoppers(os.Getenv("DISPATCH_REPOSITORY_STOPPERS"), confirmers)
	if err != nil {
		t.Fatal(err)
	}
	accounts := []string{switchHarnessAccessSubject}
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
	if dsn := os.Getenv("SWITCH_HARNESS_DATABASE_URL"); dsn != "" {
		rig.Database, err = store.Open(ctx, dsn)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(rig.Database.Pool.Close)
		if err := rig.Database.Migrate(ctx); err != nil {
			t.Fatal(err)
		}
	} else {
		if os.Getenv("DISPATCH_TEST_DATABASE_URL") == "" {
			t.Fatal("DISPATCH_TEST_DATABASE_URL is required when SWITCH_HARNESS_DATABASE_URL is unset")
		}
		rig.Database = storetest.Open(t)
	}
	accessTokenFile := filepath.Join(rig.Dir, "broker-dispatch-access-token")
	rig.renewServiceToken(accessTokenFile, switchHarnessAccessSubject, serviceTokenAudience)
	accountTokenFile := os.Getenv("SWITCH_HARNESS_BROKER_TOKEN_FILE")
	rig.BrokerURL = os.Getenv("SWITCH_HARNESS_BROKER_URL")
	if (rig.BrokerURL == "") != (accountTokenFile == "") {
		t.Fatal("SWITCH_HARNESS_BROKER_URL and SWITCH_HARNESS_BROKER_TOKEN_FILE must be set together")
	}
	if rig.BrokerURL == "" {
		accountTokenFile = filepath.Join(rig.Dir, "dispatch-broker-account-token")
		rig.renewServiceToken(accountTokenFile, switchHarnessBrokerSubject, serviceTokenAudience)
		rig.startOwnedBroker(accessTokenFile)
	}
	rig.NATSURL = os.Getenv("SWITCH_HARNESS_NATS_URL")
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
	privateBucket := access.NewBucket(func(context.Context) (access.BusClient, error) { return rig.bus, nil }, 1, rig.Database.Pool)
	handler, _, deps, served := buildTestServer(t, testServerOptions{
		store: rig.Database, system: rig.Database, lifetime: ctx, oidc: verifier, accessAccounts: accounts, closingConfirmers: confirmers, repositoryStoppers: stoppers,
		app: rig.github.app(t), githubAPIBase: rig.github.server.URL, agentSecretsURL: rig.BrokerURL, agentSecretsTokenFile: accountTokenFile,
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
	mux.Handle("/", handler)
	rig.installControls(mux)
	harnessServe(t, dispatchListener, mux)
	harnessServe(t, minterListener, http.HandlerFunc(rig.mint))
	outboxPool, err := rig.Database.Pool.Outbox()
	if err != nil {
		t.Fatal(err)
	}
	publisher := outbox.New(outbox.Deps{Store: &store.Store{Pool: outboxPool}, Publisher: rig.bus, Broker: deps.Events, Listen: rig.Database.Pool.Listener, KeptLanes: rig.bus})
	outboxStopped := make(chan struct{})
	go func() { defer close(outboxStopped); publisher.Run(store.WithSystemWork(ctx)) }()
	t.Cleanup(func() { cancel(); <-outboxStopped })
	go access.ReconcilePrivateBucketEvery(store.WithSystemWork(ctx), privateBucket, 15*time.Second)
	go access.ReconcileRepositoryMembershipsEvery(store.WithSystemWork(ctx), rig.Database.Pool, deps.GitHub)
	go served.completeClosingSwitchesEvery(store.WithSystemWork(ctx))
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

func (rig *switchHarnessRig) stop() { rig.stopOnce.Do(func() { rig.cancel(); close(rig.stopped) }) }

func (rig *switchHarnessRig) mint(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost || r.URL.Path != "/v1/tokens" {
		http.NotFound(w, r)
		return
	}
	var input struct {
		Subject string `json:"subject"`
		Person  string `json:"person"`
	}
	if err := decodeJSON(r, &input); err != nil {
		rig.API.writeHandlerError(w, r, err)
		return
	}
	if (input.Subject == "") == (input.Person == "") {
		http.Error(w, "name exactly one subject or seeded person", 400)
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
	token, expires, err := rig.issuer.mint(input.Subject, serviceTokenAudience)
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
