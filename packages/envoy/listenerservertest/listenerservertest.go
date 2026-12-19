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
package listenerservertest

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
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
	"github.com/sjawhar/envoy/listenerwire"
)

const (
	// DispatchPrincipal is the service account the listener takes as Dispatch's
	// (ENVOY_DISPATCH_PRINCIPAL), the one verified caller whose sends may carry a role mark or the
	// source dispatch.
	DispatchPrincipal = "system:serviceaccount:dispatch:example-dispatch"
	// SharedToken is the listener's shared bearer (ENVOY_API_TOKEN).
	SharedToken = "listener-shared-token"
	// Audience is the audience the listener verifies a projected token for (ENVOY_OIDC_AUDIENCE).
	Audience = "envoy"
	// MachineID is the machine the listener runs on (ENVOY_MACHINE_ID).
	MachineID = "test-machine"
	// command is the name a test target's ENVOY_TEST_BINARIES gives the listener's build.
	command = "envoy-listener"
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
	keysStatus int
}

// WithKeysFailing has the issuer answer every read of its key set with status from before the
// listener starts, so the listener can verify no projected token: it answers each such token 503
// with Retry-After 1 (listenerwire.CodeIdentityUnchecked) and never 401.
func WithKeysFailing(status int) Option {
	return func(s *settings) { s.keysStatus = status }
}

// Server is one listener process the test started, with the NATS server and the issuer it runs
// on.
type Server struct {
	// URL is where the listener serves, http://127.0.0.1:<port>.
	URL     string
	natsURL string
	issuer  *oidctest.Issuer
	key     *oidctest.Key
	client  *bus.Client
	process *cmdtest.Process
	// http is the server's own client: a test server another part of the test closes closes the
	// idle connections of http.DefaultTransport, which would break a request of the server's own
	// (docs/testing/a-request-on-httpdefaulttransport-beside-other-tests-servers.md).
	http *http.Client
}

// Start starts the listener on a NATS server of its own, provisioned with the stream and the
// buckets a listener copies, behind its shared token (SharedToken) and a projected-token verifier
// over an issuer of its own that lists Dispatch's account (DispatchPrincipal) alone, and returns
// once the listener answers /healthz healthy. The listener stops when the test ends.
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
	_, natsURL := testnats.Start(t)
	bustest.ProvisionURL(t, natsURL, 1)
	binary := cmdtest.BuildCommand(t, cmdtest.Command{Name: command, Dir: listenerDir(t)})
	held := cmdtest.HoldPort(t)
	cmd := exec.Command(binary)
	cmd.Env = []string{
		"PORT=" + strconv.Itoa(held.Port),
		"ENVOY_LISTEN_HOST=127.0.0.1",
		"ENVOY_MACHINE_ID=" + MachineID,
		"NATS_URLS=" + natsURL,
		"ENVOY_API_TOKEN=" + SharedToken,
		"ENVOY_OIDC_ISSUER=" + issuer.URL(),
		"ENVOY_OIDC_AUDIENCE=" + Audience,
		"ENVOY_OIDC_ACCOUNTS=" + DispatchPrincipal,
		"ENVOY_DISPATCH_PRINCIPAL=" + DispatchPrincipal,
	}
	held.Pass(cmd, "ENVOY_LISTEN_FD")
	transport := &http.Transport{}
	t.Cleanup(transport.CloseIdleConnections)
	s := &Server{
		URL:     "http://127.0.0.1:" + strconv.Itoa(held.Port),
		natsURL: natsURL,
		issuer:  issuer,
		key:     key,
		client:  bustest.Client(t, natsURL),
		process: cmdtest.Start(t, "the listener", cmd),
		http:    &http.Client{Transport: transport},
	}
	s.awaitHealthy(t)
	return s
}

// listenerDir is cmd/listener's directory of the checkout this package's source is in, which go
// build builds the listener from.
func listenerDir(t *testing.T) string {
	t.Helper()
	_, source, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("read where listenerservertest's source is")
	}
	return filepath.Join(filepath.Dir(source), "..", "cmd", "listener")
}

// awaitHealthy waits until the listener answers /healthz with status healthy: it answers 200
// starting from the moment it serves, before NATS connects, and healthy only once /v1 serves. A
// listener that exited fails the test at once.
func (s *Server) awaitHealthy(t *testing.T) {
	t.Helper()
	ctx := testwait.Context(t)
	testwait.Until(t, "the listener to answer /healthz healthy", func() (string, bool) {
		select {
		case <-s.process.Exited:
			t.Fatalf("the listener exited before it was healthy:\n%s", s.process.Output.String())
		default:
		}
		request, err := http.NewRequestWithContext(ctx, http.MethodGet, s.URL+"/healthz", nil)
		if err != nil {
			t.Fatalf("build the /healthz request: %v", err)
		}
		response, err := s.http.Do(request)
		if err != nil {
			return err.Error(), false
		}
		defer response.Body.Close()
		var health struct {
			Status string `json:"status"`
		}
		_ = json.NewDecoder(response.Body).Decode(&health)
		return fmt.Sprintf("status %d %q; output:\n%s", response.StatusCode, health.Status, s.process.Output.String()), health.Status == "healthy"
	})
}

// Output is everything the listener has written to its standard output and error so far.
func (s *Server) Output() string { return s.process.Output.String() }

// NATSURL is the NATS server the listener runs on, for a test that publishes on it as another
// writer of the stream does.
func (s *Server) NATSURL() string { return s.natsURL }

// Token is a projected token the issuer minted for subject and the listener's audience, live for
// an hour.
func (s *Server) Token(t testing.TB, subject string) string {
	t.Helper()
	return s.issuer.Mint(t, s.key, s.issuer.Claims(subject, Audience))
}

// TokenUntil is Token expiring at exp, as a projected token the kubelet rewrote later is: two
// tokens minted for one subject in one second differ only by their exp.
func (s *Server) TokenUntil(t testing.TB, subject string, exp time.Time) string {
	t.Helper()
	claims := s.issuer.Claims(subject, Audience)
	claims["exp"] = exp.Unix()
	return s.issuer.Mint(t, s.key, claims)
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

// call makes one request of the listener on its shared token, with body as JSON when it is not
// nil, and answers its status and body.
func (s *Server) call(t testing.TB, method, path string, body any) (int, []byte) {
	t.Helper()
	var reader io.Reader
	if body != nil {
		encoded, err := json.Marshal(body)
		if err != nil {
			t.Fatalf("encode the %s %s body: %v", method, path, err)
		}
		reader = bytes.NewReader(encoded)
	}
	request, err := http.NewRequestWithContext(testwait.Context(t), method, s.URL+path, reader)
	if err != nil {
		t.Fatalf("build %s %s: %v", method, path, err)
	}
	request.Header.Set("Authorization", "Bearer "+SharedToken)
	request.Header.Set("Content-Type", "application/json")
	response, err := s.http.Do(request)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	defer response.Body.Close()
	answer, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatalf("read the answer to %s %s: %v", method, path, err)
	}
	return response.StatusCode, answer
}

// Register registers sessionID, titled title and advertising capabilities, through the listener's
// POST /v1/interests/subscribe on consumer delivery, following no topic, with a stand-in of its own
// taking every frame the listener relays to it (Session), as a session's plugin does; a
// registration of an id that ran before, the same session coming back, is one too.
func (s *Server) Register(t *testing.T, sessionID, title string, capabilities ...string) *Session {
	t.Helper()
	session := s.standIn(t, sessionID)
	status, answer := s.call(t, http.MethodPost, "/v1/interests/subscribe", map[string]any{
		"session_id": sessionID, "self_subscribed": true, "topics": []string{}, "title": title,
		"dir": "/test/" + sessionID, "capabilities": capabilities,
		"delivery": map[string]any{"consumer": true, "epoch": "listenerservertest-" + id.New()},
	})
	if status != http.StatusOK || !strings.Contains(string(answer), `"mode":"consumer"`) {
		t.Fatalf("register %s on consumer delivery: status %d %s", sessionID, status, answer)
	}
	return session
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
	body, err := json.Marshal(map[string]any{"session_id": sessionID, "role": role})
	if err != nil {
		return fmt.Errorf("encode %s's claim of %s: %w", sessionID, role, err)
	}
	request, err := http.NewRequest(http.MethodPost, s.URL+"/v1/roles/set", bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("build %s's claim of %s: %w", sessionID, role, err)
	}
	request.Header.Set("Authorization", "Bearer "+SharedToken)
	request.Header.Set("Content-Type", "application/json")
	response, err := s.http.Do(request)
	if err != nil {
		return fmt.Errorf("%s claims %s: %w", sessionID, role, err)
	}
	defer response.Body.Close()
	answer, _ := io.ReadAll(response.Body)
	if response.StatusCode != http.StatusOK {
		return fmt.Errorf("%s claims %s: status %d %s", sessionID, role, response.StatusCode, answer)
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

// EndSession removes sessionID's registration from the session bucket, as its plugin does when
// the agent stops: nothing is left for the listener to read.
func (s *Server) EndSession(t testing.TB, sessionID string) {
	t.Helper()
	sessions, err := s.client.JS().KeyValue(bus.SessionBucket)
	if err != nil {
		t.Fatalf("open the session bucket: %v", err)
	}
	if err := sessions.Delete(sessionID); err != nil {
		t.Fatalf("end %s: %v", sessionID, err)
	}
}

// Crash stops stand as a process that died does: its relay subscription goes with its connection,
// and its registration ages past the live window (session.LiveWindow) of the listener's clock, with
// nothing else of it changed, so the listener still holds its consumer and a role's claim still
// names it.
func (s *Server) Crash(t testing.TB, stand *Session) {
	t.Helper()
	stand.closed.Store(true)
	stand.conn.Close()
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
}

// StoredForSession is how many of the messages the stream holds on sessionID's own agent subject
// (contracts.LegacyAgentSubject), the one subject Register has its consumer follow, carry text.
func (s *Server) StoredForSession(t testing.TB, sessionID, text string) int {
	t.Helper()
	return s.storedWith(t, contracts.LegacyAgentSubject(sessionID), text)
}

// StoredForRole is how many of the messages the stream holds on role's kept lane
// (bus.KeptRoleSubject), from which alone the role's next holder is handed a copy, carry text.
func (s *Server) StoredForRole(t testing.TB, role, text string) int {
	t.Helper()
	return s.storedWith(t, bus.KeptRoleSubject(role), text)
}

// storedWith is how many of the messages the stream holds on subject carry text.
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
	testwait.Until(t, fmt.Sprintf("the listener's GET /v1/sessions to list the %d-byte session %.16s", len(sessionID), sessionID), func() (string, bool) {
		status, answer := s.call(t, http.MethodGet, "/v1/sessions", nil)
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

// The words a session's plugin answers a relayed frame with, which the listener reads
// (relayReplyReceived and relayReplyDone in cmd/listener/session_relay.go): a stand-in answers
// each frame received and done at once, and the connection probe a registration makes done.
const (
	replyReceived = "received"
	replyDone     = "done"
)

// standIn subscribes a connection of its own to sessionID's relay subject (bus.DeliverSubject), as
// the session's plugin does, answering the listener's connection probe and every frame.
func (s *Server) standIn(t *testing.T, sessionID string) *Session {
	t.Helper()
	stand := &Session{ID: sessionID, server: s, frames: make(chan Frame, 256), conn: testnats.Connect(t, s.natsURL)}
	t.Cleanup(func() {
		stand.closed.Store(true)
		stand.conn.Close()
	})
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

// reply sends word on subject, and fails the test when it cannot, unless the stand-in was closed
// under it.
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
// before a marker stored on its own agent subject. Its consumer follows that subject alone
// (Register has it follow no topic), and the listener relays a session's consumer in stream order,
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
