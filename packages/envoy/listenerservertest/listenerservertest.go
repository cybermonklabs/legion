// Package listenerservertest runs the Envoy listener's own binary (cmd/listener) for the tests of
// a client of its /v1 API that live outside cmd/listener, Dispatch's among them: the listener's
// routes are built in cmd/listener's package main, which no other package can import, so such a
// test drives the real listener as a process, on a NATS server and an OIDC issuer of its own that
// the test controls. A package whose tests start one runs them through Main.
//
// Under go test the binary is built with the host go from cmd/listener's directory, once per test
// process (cmdtest.BuildCommand). Under Bazel the test target names //packages/envoy/cmd/listener in
// its data and in ENVOY_TEST_BINARIES as the command envoy-listener, and the server runs that
// build.
//
// A test whose own handler stands in for the listener's send route keeps direct Sends in
// DirectSends, the store that route uses. The API names only listenerwire types and plain values.
package listenerservertest

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/internal/webhook"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

const (
	// DispatchPrincipal is the service account the listener takes as Dispatch's
	// (ENVOY_DISPATCH_PRINCIPAL), the one verified caller whose sends may carry a role mark or the
	// source dispatch.
	DispatchPrincipal = "system:serviceaccount:dispatch:example-dispatch"
	// SharedToken is the listener's shared bearer (ENVOY_API_TOKEN).
	SharedToken = "listener-shared-token"
	audience    = "envoy"
	machineID   = "test-machine"
	command     = "envoy-listener"
)

// Main runs the package's tests and then removes the listener binaries they built: a package whose
// tests call Start uses it as its TestMain, func TestMain(m *testing.M) { os.Exit(listenerservertest.Main(m)) }.
func Main(m *testing.M) int { return cmdtest.Main(m) }

// Run is Main for a package whose tests also need another harness's Main, which runs m.Run
// itself: run runs the package's tests through that Main, and Run removes the binaries after.
func Run(run func() int) int { return cmdtest.Run(run) }

// Option sets how Start starts the listener.
type Option func(*settings)

type settings struct {
	keysStatus    int
	natsURL       string
	webhookSecret string
	ciLane        bool
	brokerURL     string
	messageIDKey  string
	retryWindow   time.Duration
	flags         []string

	dispatchEndpoints bool
}

// WithKeysFailing has the issuer answer every read of its key set with status from before the
// listener starts, so the listener can verify no projected token: it answers each such token 503
// with Retry-After 1 (listenerwire.CodeIdentityUnchecked) and never 401.
func WithKeysFailing(status int) Option {
	return func(s *settings) { s.keysStatus = status }
}

// WithNATSURL runs the listener on the NATS server at url, which the test started, in place of one
// of its own.
func WithNATSURL(url string) Option {
	return func(s *settings) { s.natsURL = url }
}

// WithGitHubWebhook has the listener take GitHub's deliveries at POST /webhook/github, each signed
// with secret.
func WithGitHubWebhook(secret string) Option {
	return func(s *settings) { s.webhookSecret = secret }
}

// WithCILane has the listener store each workflow_job and workflow_run delivery on the stream of CI
// events.
func WithCILane() Option {
	return func(s *settings) { s.ciLane = true }
}

// WithBroker has the listener take the access tokens the token broker at url answers for, each with
// a DPoP proof that names the listener by Server.URL.
func WithBroker(url string) Option {
	return func(s *settings) { s.brokerURL = url }
}

// WithMessageIDKeyFile has the listener store messages under ids of the message id key in the file at
// path.
func WithMessageIDKeyFile(path string) Option {
	return func(s *settings) { s.messageIDKey = path }
}

// WithRetryWindow has the listener wait this long, and not a minute, for a session that has no record
// before it stores a wake for a message to it.
func WithRetryWindow(window time.Duration) Option {
	return func(s *settings) { s.retryWindow = window }
}

// WithLongWaits runs a build of the listener that waits for hours, not seconds, for NATS to confirm or
// answer: a slow server then delays a test that checks none of those waits, and does not fail it. A
// Bazel test names //packages/envoy/cmd/listener:listener_test_alone under these flags.
func WithLongWaits() Option {
	return func(s *settings) {
		s.flags = []string{"-ldflags", "-X main.publishAckWaitBuild=1h0m0s -X main.consumerAckWaitBuild=2h0m0s" +
			" -X main.storeRequestWaitBuild=2h0m0s -X main.sendRequestBudgetBuild=2h0m0s"}
	}
}

// Server is one listener process the test started, with the NATS server and the issuer it runs
// on.
type Server struct {
	URL       string
	StartedAt time.Time
	ReadyAt   time.Time

	natsURL string
	issuer  *oidctest.Issuer
	key     *oidctest.Key
	client  *bus.Client
	process *cmdtest.Process
	http    *http.Client

	standMu sync.Mutex
	stands  map[string][]*Session
}

// Start provisions the operator-managed buckets on a NATS server of its own (or WithNATSURL's),
// then starts the listener with its shared token (SharedToken) and a projected-token verifier over
// an issuer that lists Dispatch's account (DispatchPrincipal) alone. It returns once the listener
// answers /healthz healthy. The listener stops when the test ends.
func Start(t *testing.T, options ...Option) *Server {
	t.Helper()
	var set settings
	for _, option := range options {
		option(&set)
	}
	issuer := oidctest.New(t)
	key := issuer.PublishKey(t, "listener-test-server-key")
	if set.keysStatus != 0 {
		issuer.FailKeys(set.keysStatus)
	}
	natsURL := set.natsURL
	if natsURL == "" {
		_, natsURL = testnats.Start(t)
	}
	bustest.ProvisionURL(t, natsURL, 1)
	binary := cmdtest.BuildCommand(t, cmdtest.Command{Name: command, Dir: listenerDir(t), Flags: set.flags})
	held := cmdtest.HoldPort(t)
	origin := "http://127.0.0.1:" + strconv.Itoa(held.Port)
	cmd := exec.Command(binary)
	cmd.Env = []string{
		"PORT=" + strconv.Itoa(held.Port),
		"ENVOY_LISTEN_HOST=127.0.0.1",
		"ENVOY_MACHINE_ID=" + machineID,
		"NATS_URLS=" + natsURL,
		"ENVOY_API_TOKEN=" + SharedToken,
		"ENVOY_OIDC_ISSUER=" + issuer.URL(),
		"ENVOY_OIDC_AUDIENCE=" + audience,
		"ENVOY_OIDC_ACCOUNTS=" + DispatchPrincipal,
		"ENVOY_DISPATCH_PRINCIPAL=" + DispatchPrincipal,
	}
	if set.webhookSecret != "" {
		cmd.Env = append(cmd.Env, "ENVOY_WEBHOOKS=github", "ENVOY_GITHUB_WEBHOOK_SECRET="+set.webhookSecret, "ENVOY_REVIEWER_APP_ID=1")
	}
	if set.ciLane {
		cmd.Env = append(cmd.Env, webhook.CILaneEnvVar+"=on")
	}
	if set.messageIDKey != "" {
		cmd.Env = append(cmd.Env, bus.MessageIDKeyFileEnvVar+"="+set.messageIDKey)
	}
	if set.retryWindow != 0 {
		cmd.Env = append(cmd.Env, "ENVOY_UNPLACEABLE_RETRY_WINDOW="+set.retryWindow.String())
	}
	if set.brokerURL != "" {
		account := filepath.Join(t.TempDir(), "listener-account-token")
		if err := os.WriteFile(account, []byte("listener-account-token\n"), 0o600); err != nil {
			t.Fatalf("write the listener's own account token: %v", err)
		}
		cmd.Env = append(cmd.Env, "ENVOY_AGENT_SECRETS_URL="+set.brokerURL, "ENVOY_AGENT_SECRETS_ACCOUNT_TOKEN_FILE="+account, "ENVOY_PUBLIC_URL="+origin)
	}
	if set.dispatchEndpoints {
		provisionDispatchEndpoints(t, natsURL)
		cmd.Env = append(cmd.Env, "ENVOY_DISPATCH_ENDPOINTS=on")
	}
	held.Pass(cmd, "ENVOY_LISTEN_FD")
	transport := &http.Transport{}
	t.Cleanup(transport.CloseIdleConnections)
	s := &Server{
		URL:       origin,
		natsURL:   natsURL,
		issuer:    issuer,
		key:       key,
		client:    bustest.Client(t, natsURL),
		StartedAt: time.Now(),
		process:   cmdtest.Start(t, "the listener", cmd),
		http:      &http.Client{Transport: transport},
		stands:    map[string][]*Session{},
	}
	s.awaitHealthy(t)
	return s
}

// Restart kills the listener without a warning, starts it again at the same address and on the same
// NATS server, and returns once it is healthy.
func (s *Server) Restart(t *testing.T) {
	t.Helper()
	if err := s.process.Cmd.Process.Kill(); err != nil {
		t.Fatalf("kill the listener: %v", err)
	}
	s.process.WaitExit(t, "SIGKILL")
	cmd := exec.Command(s.process.Cmd.Path)
	cmd.Env = slices.DeleteFunc(slices.Clone(s.process.Cmd.Env), func(set string) bool { return strings.HasPrefix(set, "ENVOY_LISTEN_FD=") })
	s.process = cmdtest.Start(t, "the listener", cmd)
	s.awaitHealthy(t)
}

// Output is what the listener has written to its standard output and error so far.
func (s *Server) Output() string { return s.process.Output.String() }

// Stop stops the listener with SIGTERM, as a deploy does, and returns once its process has exited.
// Every Start gives its listener the same machine id, and while one runs, another on its NATS server
// stands by and never answers healthy: a test stops the first before it starts the next.
func (s *Server) Stop(t testing.TB) {
	t.Helper()
	s.process.Terminate(t)
	s.process.WaitExit(t, "SIGTERM")
}

func listenerDir(t *testing.T) string {
	t.Helper()
	_, source, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("read where listenerservertest's source is")
	}
	return filepath.Join(filepath.Dir(source), "..", "cmd", "listener")
}

func (s *Server) awaitHealthy(t *testing.T) {
	t.Helper()
	ctx := testwait.Context(t)
	testwait.Until(t, "the listener to answer /healthz healthy", func() (string, bool) {
		select {
		case <-s.process.Exited:
			t.Fatalf("the listener exited before it was healthy:\n%s", s.process.Output.String())
		default:
		}
		status, answer, err := s.call(ctx, http.MethodGet, "/healthz", nil)
		if err != nil {
			return err.Error(), false
		}
		if status == http.StatusOK && s.ReadyAt.IsZero() {
			s.ReadyAt = time.Now()
		}
		var health struct {
			Status string `json:"status"`
		}
		_ = json.Unmarshal(answer, &health)
		return fmt.Sprintf("status %d %q; output:\n%s", status, health.Status, s.process.Output.String()), health.Status == "healthy"
	})
}

// NATSURL is the URL of the NATS server the listener runs on, which admits a client that presents
// no credential.
func (s *Server) NATSURL() string { return s.natsURL }

// Publisher publishes to the stream of the NATS server the listener runs on, on a connection of
// its own, as Dispatch's bus client does.
func (s *Server) Publisher(t testing.TB) *Publisher {
	t.Helper()
	return &Publisher{client: bustest.Client(t, s.natsURL)}
}

// LastStored is the last envelope the stream of the listener's NATS server holds on subject.
func (s *Server) LastStored(t testing.TB, subject string) listenerwire.Envelope {
	t.Helper()
	return lastStored(t, s.client, subject)
}

// Token is a projected token the issuer minted for subject and the listener's audience, live for
// an hour.
func (s *Server) Token(t testing.TB, subject string) string {
	t.Helper()
	return s.issuer.Mint(t, s.key, s.issuer.Claims(subject, audience))
}

// AccountTokenFile is a file of its own holding Dispatch's token (Token of DispatchPrincipal), as
// the kubelet projects Dispatch's service-account token, which a client presents as Dispatch's
// identity.
func (s *Server) AccountTokenFile(t testing.TB) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "dispatch-account-token")
	if err := os.WriteFile(path, []byte(s.Token(t, DispatchPrincipal)+"\n"), 0o600); err != nil {
		t.Fatalf("write Dispatch's account token: %v", err)
	}
	return path
}

func presentSharedToken(request *http.Request) {
	request.Header.Set("Authorization", "Bearer "+SharedToken)
}

func (s *Server) call(ctx context.Context, method, path string, body any) (int, []byte, error) {
	return s.callAs(ctx, presentSharedToken, method, path, body)
}

func (s *Server) callAs(ctx context.Context, present func(*http.Request), method, path string, body any) (int, []byte, error) {
	var reader io.Reader
	if body != nil {
		encoded, err := json.Marshal(body)
		if err != nil {
			return 0, nil, fmt.Errorf("encode the %s %s body: %w", method, path, err)
		}
		reader = bytes.NewReader(encoded)
	}
	request, err := http.NewRequestWithContext(ctx, method, s.URL+path, reader)
	if err != nil {
		return 0, nil, fmt.Errorf("build %s %s: %w", method, path, err)
	}
	present(request)
	request.Header.Set("Content-Type", "application/json")
	response, err := s.http.Do(request)
	if err != nil {
		return 0, nil, fmt.Errorf("%s %s: %w", method, path, err)
	}
	defer response.Body.Close()
	answer, err := io.ReadAll(response.Body)
	if err != nil {
		return 0, nil, fmt.Errorf("read the answer to %s %s: %w", method, path, err)
	}
	return response.StatusCode, answer, nil
}

// Register registers sessionID, titled title and advertising capabilities, through the listener's
// POST /v1/interests/subscribe on consumer delivery, following no topic, with a stand-in of its own
// taking every frame the listener relays to it (Session), as a session's plugin does; a
// registration of an id that ran before, the same session coming back, is one too.
func (s *Server) Register(t *testing.T, sessionID, title string, capabilities ...string) *Session {
	t.Helper()
	return s.RegisterAs(t, presentSharedToken, sessionID, title, capabilities...)
}

// RegisterAs is Register under the session's own credential, which present puts on the request in
// place of the shared token.
func (s *Server) RegisterAs(t *testing.T, present func(*http.Request), sessionID, title string, capabilities ...string) *Session {
	t.Helper()
	return s.register(t, present, listenerwire.SubscribeRequest{SessionID: sessionID, Dir: "/test/" + sessionID, Title: title, Topics: []string{}, Capabilities: capabilities})
}

// RegisterRequest is Register for a session that says more of itself than its title, such as the topics
// it follows. Each request registers on consumer delivery, whatever it says of its delivery.
func (s *Server) RegisterRequest(t *testing.T, request listenerwire.SubscribeRequest) *Session {
	t.Helper()
	return s.register(t, presentSharedToken, request)
}

func (s *Server) register(t *testing.T, present func(*http.Request), request listenerwire.SubscribeRequest) *Session {
	t.Helper()
	session := s.standIn(t, request.SessionID)
	request.SelfSubscribed = true
	request.Delivery = &listenerwire.SubscribeDelivery{Consumer: true, Epoch: "listenerservertest-" + id.New()}
	status, answer, err := s.callAs(testwait.Context(t), present, http.MethodPost, "/v1/interests/subscribe", request)
	if err != nil {
		t.Fatalf("register %s on consumer delivery: %v", request.SessionID, err)
	}
	if status != http.StatusOK || !strings.Contains(string(answer), `"mode":"consumer"`) {
		t.Fatalf("register %s on consumer delivery: status %d %s", request.SessionID, status, answer)
	}
	return session
}

// Deregister ends sessionID's registration through the listener's DELETE /v1/sessions, as its plugin does
// at a clean stop. The session still answers the listener's probe until its stand-in closes (Session.Close).
func (s *Server) Deregister(t testing.TB, sessionID string) {
	t.Helper()
	status, answer, err := s.call(testwait.Context(t), http.MethodDelete, "/v1/sessions/"+url.PathEscape(sessionID), nil)
	if err != nil || status/100 != 2 {
		t.Fatalf("deregister %s: status %d %s (%v)", sessionID, status, answer, err)
	}
}

// Claim has sessionID claim role outright through the listener's POST /v1/roles/set, as a
// session's plugin does.
func (s *Server) Claim(t testing.TB, sessionID, role string) {
	t.Helper()
	if err := s.ClaimFor(sessionID, role); err != nil {
		t.Fatal(err)
	}
}

// ClaimFor is Claim answering what went wrong rather than failing a test: a row runs it on the
// goroutine of a request it holds.
func (s *Server) ClaimFor(sessionID, role string) error {
	status, answer, err := s.call(context.Background(), http.MethodPost, "/v1/roles/set", map[string]any{"session_id": sessionID, "role": role})
	if err != nil {
		return fmt.Errorf("%s claims %s: %w", sessionID, role, err)
	}
	if status != http.StatusOK {
		return fmt.Errorf("%s claims %s: status %d %s", sessionID, role, status, answer)
	}
	return nil
}

// ReleaseRole deletes role's claim from the role bucket, as the reaper deletes a released pod's,
// and answers what went wrong: a row runs it on the goroutine of a request it holds.
func (s *Server) ReleaseRole(role string) error {
	claims, err := s.client.JS().KeyValue(bus.RoleClaimBucket)
	if err != nil {
		return fmt.Errorf("open the role bucket: %w", err)
	}
	return claims.Delete(role)
}

// EndSession stops sessionID as its plugin does when the agent stops: the relay subscription of each
// stand-in Register made for it goes with its connection, and its registration leaves the session
// bucket and its presence record goes, so nothing answers the listener's probe of its relay subject and
// the listener reads the session stopped. It waits until the listener's registry lookup no longer finds it among live or
// unresponsive sessions.
func (s *Server) EndSession(t testing.TB, sessionID string) {
	t.Helper()
	s.standMu.Lock()
	stands := s.stands[sessionID]
	delete(s.stands, sessionID)
	s.standMu.Unlock()
	for _, stand := range stands {
		stand.Close()
	}
	sessions, err := s.client.JS().KeyValue(bus.SessionBucket)
	if err != nil {
		t.Fatalf("open the session bucket: %v", err)
	}
	if err := sessions.Delete(sessionID); err != nil {
		t.Fatalf("end %s: %v", sessionID, err)
	}
	s.removePresence(t, sessionID)
	path := "/v1/registry/" + url.PathEscape(sessionID) + "?include=" + string(session.Unresponsive)
	reading := testwait.ReadingContext(t)
	testwait.Until(t, fmt.Sprintf("the listener to forget session %.16s", sessionID), func() (string, bool) {
		status, answer, err := s.call(reading, http.MethodGet, path, nil)
		if err != nil {
			return err.Error(), false
		}
		return fmt.Sprintf("status %d %.300s", status, answer), status == http.StatusNotFound
	})
}

// Crash stops stand as a process that died does: its relay subscription goes with its connection,
// and its registration ages past the live window (session.LiveWindow) of the listener's clock, so the
// listener still holds its consumer and a role's claim still names it. Its presence record goes: a record's
// age is that of its write, so an aged one cannot be made.
func (s *Server) Crash(t testing.TB, stand *Session) {
	t.Helper()
	stand.Close()
	sessions, err := s.client.JS().KeyValue(bus.SessionBucket)
	if err != nil {
		t.Fatalf("open the session bucket: %v", err)
	}
	stored, err := sessions.Get(stand.ID)
	if err != nil {
		t.Fatalf("read %s's registration: %v", stand.ID, err)
	}
	var entry session.SessionEntry
	if err := json.Unmarshal(stored.Value(), &entry); err != nil {
		t.Fatalf("decode %s's registration: %v", stand.ID, err)
	}
	entry.UpdatedAt = time.Now().Add(-(session.LiveWindow + time.Minute)).UnixMilli()
	value, err := json.Marshal(entry)
	if err != nil {
		t.Fatalf("encode %s's registration: %v", stand.ID, err)
	}
	if _, err := sessions.Put(stand.ID, value); err != nil {
		t.Fatalf("age %s's registration: %v", stand.ID, err)
	}
	s.removePresence(t, stand.ID)
}

func (s *Server) removePresence(t testing.TB, sessionID string) {
	t.Helper()
	records, err := s.client.JS().KeyValue(native.PresenceBucket)
	if errors.Is(err, natsgo.ErrBucketNotFound) {
		return
	}
	if err != nil {
		t.Fatalf("open the presence bucket: %v", err)
	}
	keys, err := records.Keys()
	if err != nil && !errors.Is(err, natsgo.ErrNoKeysFound) {
		t.Fatalf("list the presence records: %v", err)
	}
	for _, key := range keys {
		if key == native.ListenersKey || key == native.ReadServiceKey {
			continue
		}
		stored, err := records.Get(key)
		if err != nil {
			t.Fatalf("read the presence record %s: %v", key, err)
		}
		record, err := native.DecodePresence(stored.Value())
		if err != nil {
			t.Fatalf("decode the presence record %s: %v", key, err)
		}
		if record.SessionID != sessionID {
			continue
		}
		if err := records.Delete(key); err != nil {
			t.Fatalf("remove %s's presence record: %v", sessionID, err)
		}
	}
}

// StoredForSession is how many of the messages the stream holds for sessionID alone carry text: those on its
// agent subject (contracts.LegacyAgentSubject) and those that Dispatch stores for it, in every project.
func (s *Server) StoredForSession(t testing.TB, sessionID, text string) int {
	t.Helper()
	return s.storedWith(t, contracts.LegacyAgentSubject(sessionID), text) + s.storedWith(t, native.DispatchAgentPrefix+"*."+sessionID, text)
}

// StoredForRole is how many of the messages the stream holds on role's kept lane
// (bus.KeptRoleSubject), from which alone the role's next holder is handed a copy, carry text.
func (s *Server) StoredForRole(t testing.TB, role, text string) int {
	t.Helper()
	return s.storedWith(t, bus.KeptRoleSubject(role), text)
}

func (s *Server) storedWith(t testing.TB, subject, text string) int {
	t.Helper()
	ctx := testwait.Context(t)
	carrying := 0
	for next := uint64(1); ; {
		stored, err := s.client.NextStoredMessage(ctx, subject, next)
		if errors.Is(err, natsgo.ErrMsgNotFound) {
			return carrying
		}
		if err != nil {
			t.Fatalf("read what the stream holds on %s from %d: %v", subject, next, err)
		}
		if bytes.Contains(stored.Data, []byte(text)) {
			carrying++
		}
		next = stored.Sequence + 1
	}
}

// LegacySessionIDs are two session ids an earlier listener stored past this one's write bound for
// a key of the session bucket (testnats.LegacyKeys): readable still fits the interest bucket's get
// bound, and unreadable is past it, so a read of its interest record is too large.
func LegacySessionIDs() (readable, unreadable string) {
	return testnats.LegacyKeys(bus.SessionBucket, "q")
}

// StoreSession writes a live session's registration, titled title and on another machine, into the
// session bucket as an earlier listener or another writer put it: a publish to the bucket's subject
// for the key sessionID, which is what nats.go's own key-value put sends, so an id this listener
// refuses to write, or one outside nats.go's key alphabet, is stored too. It returns once the
// listener's GET /v1/sessions lists the session, which it answers from the copy of the bucket it
// keeps, so the listener holds the session.
func (s *Server) StoreSession(t testing.TB, sessionID, title string) {
	t.Helper()
	entry, err := json.Marshal(session.SessionEntry{SelfSubscribed: true, MachineID: "earlier", Dir: "/test/" + title, Title: title, UpdatedAt: contracts.NowMillis()})
	if err != nil {
		t.Fatalf("encode the %d-byte session %.16s's registration: %v", len(sessionID), sessionID, err)
	}
	if _, err := s.client.JS().Publish("$KV."+bus.SessionBucket+"."+sessionID, entry, natsgo.Context(testwait.Context(t))); err != nil {
		t.Fatalf("store the %d-byte session %.16s by a direct bucket write: %v", len(sessionID), sessionID, err)
	}
	reading := testwait.ReadingContext(t)
	testwait.Until(t, fmt.Sprintf("the listener's GET /v1/sessions to list the %d-byte session %.16s", len(sessionID), sessionID), func() (string, bool) {
		status, answer, err := s.call(reading, http.MethodGet, "/v1/sessions", nil)
		if err != nil {
			return err.Error(), false
		}
		var rows []listenerwire.SessionInfo
		if status != http.StatusOK || json.Unmarshal(answer, &rows) != nil {
			return fmt.Sprintf("status %d %.300s", status, answer), false
		}
		return fmt.Sprintf("%d rows", len(rows)), slices.ContainsFunc(rows, func(row listenerwire.SessionInfo) bool { return row.SessionID == sessionID })
	})
}

// Frame is one frame the listener relayed to a session's stand-in: the envelope it carried.
type Frame struct {
	Envelope listenerwire.Envelope
	Data     []byte
}

// Session is a session Register registered, with the stand-in that takes its frames.
type Session struct {
	ID     string
	server *Server
	frames chan Frame
	conn   *natsgo.Conn
	closed atomic.Bool
}

const (
	replyReceived = "received"
	replyDone     = "done"
)

func (s *Server) standIn(t *testing.T, sessionID string) *Session {
	t.Helper()
	stand := &Session{ID: sessionID, server: s, frames: make(chan Frame, 256), conn: testnats.Connect(t, s.natsURL)}
	t.Cleanup(stand.Close)
	s.standMu.Lock()
	s.stands[sessionID] = append(s.stands[sessionID], stand)
	s.standMu.Unlock()
	if _, err := stand.conn.Subscribe(bus.DeliverSubject(sessionID), func(msg *natsgo.Msg) {
		if msg.Header.Get(bus.ConnectionProbeHeader) == "1" {
			stand.reply(t, msg.Reply, replyDone)
			return
		}
		frame := Frame{Data: msg.Data}
		if err := json.Unmarshal(msg.Data, &frame.Envelope); err != nil {
			t.Errorf("decode a frame for %s: %v", sessionID, err)
			return
		}
		stand.reply(t, msg.Reply, replyReceived)
		stand.reply(t, msg.Reply, replyDone)
		stand.frames <- frame
	}); err != nil {
		t.Fatalf("subscribe the stand-in of %s to its relay subject: %v", sessionID, err)
	}
	if err := stand.conn.FlushWithContext(testwait.Context(t)); err != nil {
		t.Fatalf("flush the stand-in's subscription: %v", err)
	}
	return stand
}

// Close stops the session's process: nothing answers the listener's probe of the session, and no frame
// reaches it.
func (stand *Session) Close() {
	stand.closed.Store(true)
	stand.conn.Close()
}

func (stand *Session) reply(t *testing.T, subject, word string) {
	if subject == "" {
		return
	}
	if err := stand.conn.Publish(subject, []byte(word)); err != nil && !(stand.closed.Load() && errors.Is(err, natsgo.ErrConnectionClosed)) {
		t.Errorf("reply %s for %s: %v", word, stand.ID, err)
	}
}

// Heard waits through the shared wait until a copy of each of texts has reached the session, then
// reads what else reached it by a later action rather than a window: the frames that reach it
// before a marker stored on its own agent subject. Its one consumer follows that subject and every
// topic the session registered with, and the listener relays a session's consumer in stream order,
// so every copy the stream held for the session when the marker was stored reaches it before the
// marker. It answers the frames read that carry each of texts and of watched, by the text each
// carries; a frame that carries none of them is passed over.
func (stand *Session) Heard(t *testing.T, texts []string, watched ...string) map[string][]Frame {
	t.Helper()
	all := slices.Concat(texts, watched)
	frames := map[string][]Frame{}
	take := func(frame Frame) {
		for _, text := range all {
			if bytes.Contains(frame.Data, []byte(text)) {
				frames[text] = append(frames[text], frame)
			}
		}
	}
	for {
		var missing []string
		for _, text := range texts {
			if len(frames[text]) == 0 {
				missing = append(missing, text)
			}
		}
		if len(missing) == 0 {
			break
		}
		take(testwait.Receive(t, fmt.Sprintf("a copy of each of %q at %s", missing, stand.ID), stand.frames))
	}
	subject := contracts.LegacyAgentSubject(stand.ID)
	marker := contracts.Envelope{
		EventID: id.New(), Source: "agent", SourceEventID: "marker", Topic: subject, DedupeKey: "listenerservertest-marker-" + id.New(),
		IssuedAt: contracts.NowMillis(), PayloadSummary: "listener test server marker", TraceID: id.New(),
	}
	data, err := json.Marshal(marker)
	if err != nil {
		t.Fatalf("encode the marker: %v", err)
	}
	if _, err := stand.server.client.JS().Publish(subject, data, natsgo.Context(testwait.Context(t))); err != nil {
		t.Fatalf("store the marker on %s: %v", subject, err)
	}
	for {
		frame := testwait.Receive(t, fmt.Sprintf("the marker stored on %s to reach %s's stand-in", subject, stand.ID), stand.frames)
		if frame.Envelope.EventID == marker.EventID {
			return frames
		}
		take(frame)
	}
}
