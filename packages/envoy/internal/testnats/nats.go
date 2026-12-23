//go:build unix

// Package testnats runs NATS servers for Envoy's tests in the test process itself, and gives the
// tests that need no server of their own one server per test binary.
//
// Unless a helper explicitly selects an image, the server it starts is the nats-server this binary
// links in (github.com/nats-io/nats-server/v2), not a container: a test that needed a container
// runtime could not run where Envoy's agents do, which have none. Each embedded server listens
// on a loopback port of its own choosing and is reached through a relay this process owns.
// The relay holds the port the test's URL names for the test's life, which buys four things: a
// URL that survives a stop and a start (Server.Stop, Server.Start), a way to stop the bytes
// moving in either direction without dropping a connection (Server.Freeze), or the server's
// replies alone (Server.FreezeReplies), a reload with no client message in flight
// (Server.Reload), and a port no other test binary can take while the test runs. The relay
// listens on a loopback address of its own (testport.LoopbackIP), so a client another test left
// dialing its own server's old address cannot reach it after that test.
//
// A package's tests share one server rather than start one each, and each test gets it as the user
// of a JetStream account no earlier test used (URL), so no test ever deletes and recreates a
// stream another test made. nats-server moves a deleted stream's directory aside and removes it
// from a background goroutine; a second delete of the same name before that goroutine has run
// leaves the stream's files where they were while it answers success, and the next create of that
// name recovers the deleted stream's messages. Every account keeps its streams in a directory of
// its own, so the names one test uses cannot reach another.
//
// The daemon's tests have a rig of their own, packages/daemon/internal/testnats, since Go's
// internal rule keeps the daemon's module from importing this one. It is not a copy of this one:
// it serves the servers its target's nats_jetstream or nats_jetstream_pool service runs
// (LEGION_TEST_NATS_URLS) and an opt-in second pool of servers it embeds through
// testnatsinprocess, empties the server each test takes from either before handing it over, and
// runs release containers through cmd/natsimage only for a test of a published release itself.
package testnats

import (
	"cmp"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"math"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsserver "github.com/nats-io/nats-server/v2/server"
	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/nats-io/nkeys"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
)

// Image is one of the NATS server images Envoy's test containers run, beside HubImage and
// LegacyImage: ghcr.io/cybermonklabs/legion/ci, the copy of nats:2.15.4 (.github/ci-images.yaml),
// the scratch image of the release this module links and the clustered hub runs. CI's test-arm64
// and test-x86_64 jobs read this declaration and pull the image before each leg's bazel test
// (.github/workflows/ci.yaml, "Pull the test container images"), so no test reaches the registry
// mid-run; keep it a single-line string constant.
const Image = "ghcr.io/cybermonklabs/legion/ci@sha256:a12897667ebef56d372cf2d3cc18bdea3491c1af362e641e28668f71e83fe23d"

// HubImage is the NATS server image the clustered hub runs: ghcr.io/cybermonklabs/legion/ci, the
// copy of nats:2.15.4-alpine (.github/ci-images.yaml). CI's test-arm64 and test-x86_64 jobs read
// this declaration and pull the image before each leg's bazel test; keep it a single-line string
// constant.
const HubImage = "ghcr.io/cybermonklabs/legion/ci@sha256:fa092d225d8f01cf6a2e8dd0cb51f2dc9457a4cabc47996c18eb1c0bd79aa523"

// LegacyImage is the copy of nats:2.10 (.github/ci-images.yaml), whose server, v2.10.29, Envoy
// refuses to run its session consumers on (natsversion.Refusal), and the one server older than the
// v2.15.0 the listener requires that a test can still start. A test names it only for a behaviour
// of that server itself: the listener's refusal of it and that refusal's control
// (session_consumer_scan_live_test.go), and internal/bus's natslive rows that read the
// consumer-cap behaviour of a server that caps no stream which sets none, and that refuses a
// change of MaxConsumers on a stream it already holds. CI's test-arm64 job reads this declaration
// and pulls the image before each leg's bazel test; keep it a single-line string constant.
const LegacyImage = "ghcr.io/cybermonklabs/legion/ci@sha256:5498ba57b9471840be3d15b033a4eec554d1c02fa6c2cc0ca2d888637f6c6e2f"

// Images are the two NATS server images the real-server tests run Envoy on, Image and HubImage,
// each with the short name its subtest takes: the scratch nats:2.15.4 and the clustered hub's
// nats:2.15.4-alpine, two official variants of one release that take their configuration by
// different default commands and paths. No nats:2.10 is among them: Envoy requires a server whose
// scan of a consumer's stored messages reads every filter (natsversion), which nats:2.10 is not.
var Images = []struct{ Name, Ref string }{{"scratch", Image}, {"hub", HubImage}}

var (
	mainRuns      bool
	sharedMu      sync.Mutex
	shared        *accountServer
	sharedCleanup *sharedTB
)

// init runs in every test binary that imports this package, whichever helper its tests use. Every
// server these helpers start has no nkey user unless a test configures one, and nats.go refuses an
// nkey when the server sends no nonce ("nats: nkeys not supported by the server"), so an
// operator's NATS_NKEY_SEED or NATS_NKEY_SEED_FILE never reaches the tests' clients. A test that
// means to pass a seed sets it itself.
func init() {
	for _, name := range []string{seedVariable, "NATS_NKEY_SEED_FILE"} {
		if err := os.Unsetenv(name); err != nil {
			panic(fmt.Sprintf("testnats: clear %s from the environment: %v", name, err))
		}
	}
}

// Main runs the package's tests through m, then shuts the shared server down and removes its store
// if a test started it, and returns the exit code. A package whose tests use URL calls it from
// TestMain: os.Exit(testnats.Main(m)). A TestMain that composes with another fixture's Main calls
// MainRun instead.
func Main(m *testing.M) int {
	return MainRun(func() int { return testwait.Run(m) })
}

// MainRun runs the package's tests through run, then shuts the shared server down and removes its
// store if a test started it, and returns the exit code. A package whose tests use URL calls it
// from TestMain, directly or composed with another fixture's Main, with a run that runs the tests
// through testwait.Run:
// os.Exit(storetest.Run(func() int { return testnats.MainRun(func() int { return testwait.Run(m) }) })).
func MainRun(run func() int) int {
	mainRuns = true
	code := run()
	if sharedCleanup != nil {
		sharedCleanup.runAfterTests()
		if sharedCleanup.failed && code == 0 {
			code = 1
		}
	}
	return code
}

// URL returns the package's shared NATS server as the user of a JetStream account no earlier test
// used, so none of a previous test's streams, KV buckets, consumers or messages is there, and no
// stream name another test deleted can be recovered under it. A test gets one account however
// often it asks, so every connection it makes reaches the same streams; each subtest is a test of
// its own and gets its own account, since subtests that each delete and recreate one name in a
// shared account would race as tests did on a shared server.
// When the test ends, its account's streams are deleted to free their storage; nothing creates a
// stream in that account again, so a delete that leaves files behind reaches no test.
func URL(t testing.TB) string {
	t.Helper()
	if !mainRuns {
		t.Fatal("testnats: the package's TestMain must return testnats.Main(m), or testnats.MainRun(run) with a run that calls testwait.Run(m), which shuts the shared NATS server down")
	}
	return sharedServer(t).url(t)
}

// sharedServer is the package's shared server, started by the first test that asks for it. A
// start that fails fails the test that asked, with its own reason, and leaves nothing behind: the
// next test that asks starts the server afresh. Under load a JetStream start can fail where a
// later one succeeds, and a failed start once failed every later test of the binary that asked,
// with no reason of its own (TestALaterTestStartsTheSharedServerAnEarlierStartFailedToStart).
func sharedServer(t testing.TB) *accountServer {
	t.Helper()
	sharedMu.Lock()
	defer sharedMu.Unlock()
	if shared != nil {
		return shared
	}
	attempt := &sharedTB{TB: t}
	started := false
	// A failed start ends this goroutine (t.Fatalf), so what it set up is torn down here, before
	// the lock is let go.
	defer func() {
		if !started {
			attempt.run()
		}
	}()
	server := startShared(attempt)
	started = true
	shared, sharedCleanup = server, attempt
	return server
}

// startShared starts the shared server: startAccountServer, which a row of this package's tests
// replaces to have a start fail.
var startShared = startAccountServer

// sharedTB stands in for the test that asks for the package's shared server and starts it, or for
// the test that starts a server of StartUnbound. That server outlives the test, so the cleanup
// start registers on it runs from Main (or from the caller of StartUnbound's stop), after the last
// test, and what the cleanup reports goes to stderr and the exit code: a t.Errorf on a test that
// has already ended panics. A start that fails runs its cleanups at once instead (sharedServer,
// StartUnbound).
type sharedTB struct {
	testing.TB
	cleanups []func()
	failed   bool
	// afterTests is set once the cleanups run after the last test (runAfterTests), when m.Run has
	// turned testing's alarm off: then their waits end at the test binary's deadline (Deadline).
	afterTests bool
	// report is where Errorf writes: stderr when nil, or what a row of this package reads.
	report io.Writer
}

func (s *sharedTB) Cleanup(clean func()) { s.cleanups = append(s.cleanups, clean) }

func (s *sharedTB) Errorf(format string, args ...any) {
	s.failed = true
	report := s.report
	if report == nil {
		report = os.Stderr
	}
	fmt.Fprintf(report, format+"\n", args...)
}

// Deadline is the deadline of the test sharedTB stands in for, when it has one, so the shared
// server's start waits as long as that test may run (awaitReady). After the last test
// (runAfterTests) every wait there gives up at the test binary's deadline itself rather than
// testwait's margin before it (testwait.DeadlineGivingUpAt): the margin is room for go test's
// alarm, which m.Run has turned off by then. That deadline is the earlier of the test's, where it
// has one (a benchmark has none), and the one a TestMain counts (testwait.MainDeadline): when go
// test's alarm rings, or, for a Bazel target given a deadline, the end of bazel/sh/deadline.sh's
// budget where that comes first, which ends the script's lead before the TERM it sends (5 s, or
// less for a deadline under 6 s, whose budget it floors at 1 s; the exported end is rounded down).
// So a shutdown that has not ended by then is reported, naming the server, before that TERM.
func (s *sharedTB) Deadline() (time.Time, bool) {
	var deadline time.Time
	bounded := false
	if timed, ok := s.TB.(interface{ Deadline() (time.Time, bool) }); ok {
		deadline, bounded = timed.Deadline()
	}
	if !s.afterTests {
		return deadline, bounded
	}
	if counted, ok := testwait.MainDeadline(); ok && (!bounded || counted.Before(deadline)) {
		deadline, bounded = counted, true
	}
	if !bounded {
		return time.Time{}, false
	}
	return testwait.DeadlineGivingUpAt(deadline), true
}

// run runs the cleanups the shared server registered, the most recent first, as testing does.
func (s *sharedTB) run() {
	for i := len(s.cleanups) - 1; i >= 0; i-- {
		s.cleanups[i]()
	}
}

// runAfterTests runs the cleanups as run does, once the last test has ended (MainRun, and
// StartUnbound's stop, which a TestMain runs after m.Run). Their waits then end at the test
// binary's deadline rather than a margin before it (Deadline), so a shutdown that ends between
// the two, as one may where the last test ended near that deadline, fails nothing.
func (s *sharedTB) runAfterTests() {
	s.afterTests = true
	s.run()
}

// accountServer is a NATS server that hands each test a JetStream account no earlier test used.
//
// A hand-out changes no configuration: it registers the next account on the running server, and
// the server admits that account's user through users, an authentication of this process
// (accountUsers), so nothing reloads the server. A reload that changes the accounts closes every
// client whose CONNECT the server has not yet processed, whichever test it belongs to, with
// "Authorization Violation" (reloadAuthorization: each client isClientAuthorized refuses,
// server/reload.go:2354-2360 in v2.15.1), and the relay holds what every other client sends until
// the reload ends (Server.Reload), past a connect's own timeout when the reload is long. The
// accounts live in the running server alone, which nothing stops before its test ends.
type accountServer struct {
	srv   *Server
	host  string
	users *accountUsers

	mu sync.Mutex
	// handedOut is how many accounts the server has handed to a test. It only grows: an account
	// is never handed out twice.
	handedOut int
	// holders maps each test holding an account to that account's URL.
	holders map[string]string
}

// startAccountServer starts a server with JetStream that has handed out no account, removed when t
// ends.
func startAccountServer(t testing.TB) *accountServer {
	t.Helper()
	return startAccountServerWithConfig(t, "")
}

// startAccountServerWithConfig is startAccountServer with the given server configuration.
func startAccountServerWithConfig(t testing.TB, config string) *accountServer {
	t.Helper()
	users := &accountUsers{accounts: map[string]*natsserver.Account{}}
	srv := startAuthenticated(t, config, []string{"-js"}, users)
	return &accountServer{
		srv:     srv,
		host:    strings.TrimPrefix(srv.URL(), "nats://"),
		users:   users,
		holders: map[string]string{},
	}
}

// url is URL on s.
func (s *accountServer) url(t testing.TB) string {
	t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	if uri, ok := s.holders[t.Name()]; ok {
		return uri
	}
	s.handedOut++
	user := fmt.Sprintf("t%d", s.handedOut)
	if err := s.users.add(s.srv.natsServer(), user); err != nil {
		t.Fatalf("add the NATS account of user %s: %v", user, err)
	}
	uri := fmt.Sprintf("nats://%s:%s@%s", user, user, s.host)
	// Wait for the account to answer a JetStream API request, so no test has the account's URL
	// before the account serves JetStream.
	Connect(t, uri).Close()
	name := t.Name()
	s.holders[name] = uri
	t.Cleanup(func() {
		s.mu.Lock()
		delete(s.holders, name)
		s.mu.Unlock()
		deleteStreams(t, uri)
	})
	return uri
}

// accountUsers is an account server's authentication (nats-server's CustomClientAuthentication):
// it admits the user tn, whose password is its name, into the account Tn once the server has
// handed that account out, and refuses every other client.
type accountUsers struct {
	mu       sync.Mutex
	accounts map[string]*natsserver.Account
}

// Check admits c as the user it names when that user's account has been handed out and c gave the
// user's password. nats-server calls it as it processes c's CONNECT.
func (u *accountUsers) Check(c natsserver.ClientAuthentication) bool {
	opts := c.GetOpts()
	u.mu.Lock()
	account, ok := u.accounts[opts.Username]
	u.mu.Unlock()
	if !ok || opts.Password != opts.Username {
		return false
	}
	c.RegisterUser(&natsserver.User{Username: opts.Username, Account: account})
	return true
}

// add registers the account of user on srv, the running server, with JetStream and no limits, as a
// configuration's `jetstream: enabled` gives an account, and admits user into it from then on.
// EnableJetStream makes the account's store and its imports of the JetStream API before it
// returns (enableJetStream), on a server whose JetStream is on, as Start turns it on before it
// accepts a client.
func (u *accountUsers) add(srv *natsserver.Server, user string) error {
	if srv == nil {
		return errors.New("the NATS server is stopped")
	}
	account, err := srv.RegisterAccount(strings.ToUpper(user))
	if err != nil {
		return err
	}
	if err := enableJetStream(account); err != nil {
		return fmt.Errorf("enable JetStream: %w", err)
	}
	u.mu.Lock()
	defer u.mu.Unlock()
	u.accounts[user] = account
	return nil
}

// enableJetStream turns JetStream on for account with no limits, through the method of
// nats-server's Account this build links. v2.15.1 takes the limits and a queue its recovery of the
// account's streams runs on, `EnableJetStream(limits map[string]JetStreamAccountLimits, tq chan<-
// func()) error`, and a nil queue recovers them on the calling goroutine (server/jetstream.go:1192
// and :1710-1714); v2.10.29 takes the limits alone, `EnableJetStream(limits
// map[string]JetStreamAccountLimits) error` (server/jetstream.go:1050). scripts/forced-order.sh
// -server builds this package against v2.10.29, so the call names neither signature directly.
func enableJetStream(account *natsserver.Account) error {
	switch enabler := any(account).(type) {
	case interface {
		EnableJetStream(map[string]natsserver.JetStreamAccountLimits, chan<- func()) error
	}:
		return enabler.EnableJetStream(nil, nil)
	case interface {
		EnableJetStream(map[string]natsserver.JetStreamAccountLimits) error
	}:
		return enabler.EnableJetStream(nil)
	}
	return fmt.Errorf("nats-server %s's Account has neither EnableJetStream this package calls", natsserver.VERSION)
}

// deleteStreams deletes every stream in the account uri names, as its test ends.
// The listing and deletes share one context bounded by the end of the test's waits
// on a server's own fact (Context, testDeadline). Without an explicit deadline,
// nats.go gives a JetStream request five seconds of its own (v1.55.0). A server can
// answer later than that.
//
// The jetstream client exposes a failed listing through StreamNames' Err method.
// The legacy listing returns only a channel and discards the listing error. A
// listing failure therefore fails the test, as a delete failure does, rather than
// leaving the account's streams in place without reporting the failure.
// A request cut off by the context's deadline names that end as an RFC 3339 time:
// "no answer by <end>, short of the test's deadline".
//
// The server answers a delete before its background goroutines remove the
// stream's files and, after the account's last stream, the account's directories
// (filestore.go:12246 and stream.go:8927-8931 in nats-server v2.15.1).
// No step here waits for them because URL never reuses the account.
func deleteStreams(t testing.TB, uri string) {
	t.Helper()
	deleteStreamsOn(t, Connect(t, uri))
}

// deleteStreamsOn deletes the account's streams and closes conn before returning.
func deleteStreamsOn(t testing.TB, conn *natsgo.Conn) {
	t.Helper()
	defer conn.Close()
	js, err := jetstream.New(conn, RequestTimeout(t))
	if err != nil {
		t.Errorf("open JetStream to delete the test's streams: %v", err)
		return
	}
	ctx := Context(t)
	end, _ := ctx.Deadline()
	unanswered := func(err error) error {
		if errors.Is(err, context.DeadlineExceeded) {
			return fmt.Errorf("no answer by %s, short of the test's deadline: %w", end.Format(time.RFC3339Nano), err)
		}
		return err
	}
	names := js.StreamNames(ctx)
	var streams []string
	for name := range names.Name() {
		streams = append(streams, name)
	}
	if err := names.Err(); err != nil {
		t.Errorf("list the test's streams to delete them: %v", unanswered(err))
		return
	}
	for _, name := range streams {
		if err := js.DeleteStream(ctx, name); err != nil && !errors.Is(err, jetstream.ErrStreamNotFound) {
			t.Errorf("delete the test's stream %s: %v", name, unanswered(err))
		}
	}
}

// serverIDs distinguishes servers that share this process's pid, including pool members.
var serverIDs atomic.Uint64

// Server is a nats-server running in this test process, reached through a relay this process owns.
// Every helper of this package that starts a server returns one, and startIn is the only thing
// that makes one.
type Server struct {
	id string

	// store is the server's JetStream store, configPath its configuration file and args the
	// arguments it was started with: a restart and a reload read the configuration again from that
	// file, so a Reload the server took is the configuration a later start serves.
	store      string
	configPath string
	args       []string
	// authentication decides which clients the server admits, in place of the configuration's
	// users, at every start and reload, or is nil (startAuthenticated).
	authentication natsserver.Authentication
	log            *logCapture
	relay          *relay
	url            string
	// host is the server's own loopback address (testport.LoopbackIP): the relay listens there,
	// and so do the server's own client and monitoring listeners, which a client that knows their
	// port could reach as well as the relay's. keepMonitorHost moves the monitoring listener to
	// the host its configuration names instead (KeepMonitorHost), and keepShortFirstPing keeps the
	// short first PING of a server with an auth callout on (KeepShortFirstPing).
	host               string
	keepMonitorHost    bool
	keepShortFirstPing bool
	// name is the server_name StartCluster gives a member, "" for a lone server.
	name string

	mu        sync.Mutex
	srv       *natsserver.Server
	jetStream bool
	monitor   string
	// started is when srv's Start began, so a sign of life another member saw before then is not
	// one of this run's (Cluster.metaReady).
	started time.Time
}

// URL is the server's client URL, which stays the same across every Stop and Start: it names the
// relay's port, not the server's own.
func (s *Server) URL() string { return s.url }

// Name is the server_name of a cluster member (StartCluster), the name JetStream reports it by in
// a stream's or a consumer's cluster information. A lone server has none and answers "".
func (s *Server) Name() string { return s.name }

// StoreDir is the server's store directory, the same across every Stop and Start: JetStream keeps
// a stream's files under jetstream/<account>/streams/<stream> in it, and a consumer's state at
// obs/<consumer>/o.dat below that, which a forced-order test reads (hooks.go).
func (s *Server) StoreDir() string { return s.store }

// MonitorURL is the server's monitoring endpoint, where /varz and /connz are. The monitoring
// listener is the server's own rather than the relay's, so a Stop and a Start give it a new port
// and a test reads this again after one.
func (s *Server) MonitorURL() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.monitor
}

// Connz is the server's own listing of its open client connections, as its monitoring endpoint
// answers /connz with no query (nats-server's Connz with its default options), read in this process
// rather than over HTTP. It answers an error while the server is stopped.
func (s *Server) Connz() (*natsserver.Connz, error) {
	srv := s.natsServer()
	if srv == nil {
		return nil, errors.New("the NATS server is stopped")
	}
	return srv.Connz(&natsserver.ConnzOptions{})
}

// Stop shuts the server down, as stopping a server an operator restarts does, and keeps its store
// and its URL for the Start that follows. Stopping a stopped server does nothing. A shutdown that
// has not ended when every wait for a fact gives up fails t (stop says how).
func (s *Server) Stop(t testing.TB) {
	t.Helper()
	s.stop(t)
}

// stop shuts the running server down and waits for the shutdown to end, up to the moment every
// wait for a fact gives up: the test binary's deadline less testwait's margin (testwait.GiveUpAt),
// or the deadline itself after the last test, when testing's alarm no longer runs
// (sharedTB.runAfterTests). Where no wait has an end, under -timeout 0 with no bazel/sh/deadline.sh
// budget (LEGION_DEADLINE_END), whether tests still run or not, it waits for as long as the
// shutdown takes.
// nats-server's Shutdown waits for every goroutine of the server's own, each client's read loop
// among them, with no bound: on a loaded machine a shutdown that ends takes as long as the machine
// gives it, and one that never returns would hold the test to go test's alarm. At that moment
// stop fails t with Errorf, naming the server and its store and how long it waited, with every
// goroutine's stack, and returns while the shutdown goes on; the margin left is for the test's
// report and its other cleanups. A shutdown that ended beside the timer counts as ended. It calls
// no method of t that ends the test, so a caller may run it on a goroutine of its own. Such a
// caller waits for its return before the test ends, in a cleanup if a failure can end the test
// first: its report can come as late as the give-up, and testing panics at a failure reported to a
// test that has ended.
func (s *Server) stop(t testing.TB) {
	t.Helper()
	srv := s.detach()
	if srv == nil {
		return
	}
	down := make(chan struct{})
	go func() {
		defer close(down)
		srv.Shutdown()
		srv.WaitForShutdown()
	}()
	began := time.Now()
	var expired <-chan time.Time
	if end, bounded := testwait.GiveUpAt(t); bounded {
		timer := time.NewTimer(time.Until(end))
		defer timer.Stop()
		expired = timer.C
	}
	select {
	case <-down:
		return
	case <-expired:
	}
	select {
	case <-down:
		return
	default:
	}
	name := s.url
	if s.name != "" {
		name = s.name + " at " + s.url
	}
	for size := 1 << 20; ; size *= 2 {
		stacks := make([]byte, size)
		n := runtime.Stack(stacks, true)
		if n < len(stacks) {
			t.Errorf("the NATS server %s (store %s) had not shut down %s after its stop began, when every wait for a fact gives up; every goroutine:\n%s",
				name, s.store, time.Since(began).Round(time.Millisecond), stacks[:n])
			return
		}
	}
}

// detach takes the running nats-server off s and returns it, or nil when none runs, for the caller
// to shut down: from then on the relay refuses every new connection, as it does for a stopped
// server, and Start treats the server as stopped.
func (s *Server) detach() *natsserver.Server {
	s.mu.Lock()
	defer s.mu.Unlock()
	srv := s.srv
	s.srv = nil
	s.monitor = ""
	return srv
}

// LameDuck shuts the server down as an operator's lame-duck signal does: the server stops
// accepting clients, hands off the JetStream leaderships it holds, and closes its clients over its
// lame-duck window (rigLameDuck), so they move to the other servers they know rather than all at
// once. It returns once the server has shut down, keeping its store and URL for a later Start as
// Stop does, and has no bound of its own, where Stop's wait ends when every wait for a fact gives
// up. A stopped server does nothing. It takes no t, so a caller may run it on a goroutine of its
// own while the test's goroutine waits for the clients to move, and wait for its end there
// (testwait.Receive on a channel it closes after). It returns only once the lame duck itself has
// returned, which shuts JetStream down, writing every stream's state to the store, before it shuts
// the server down. It takes the server off s first, so the cleanup start registers, which stops
// the server s holds and then removes its store, finds none and removes the store under a lame
// duck still running then: a caller on a goroutine of its own whose test a failure can end first
// waits for LameDuck's return in a cleanup it registers after start, which runs before start's.
// It returns nil: the error result is main's, from when a lame duck had a bound of its own.
// A2's callers still use this error result; A2 deletes it with its last caller.
func (s *Server) LameDuck() error {
	srv := s.detach()
	if srv == nil {
		return nil
	}
	srv.LameDuckShutdown()
	srv.WaitForShutdown()
	return nil
}

// Start runs the server again on the store and the configuration it had, and returns once it
// accepts connections. Its clients reach it at the same URL: the relay held the port while it was
// down, and now joins each connection to wherever the server listens.
func (s *Server) Start(t testing.TB) {
	t.Helper()
	s.mu.Lock()
	running := s.srv != nil
	s.mu.Unlock()
	if running {
		t.Fatal("start a NATS server that is already running")
	}
	s.launch(t)
}

// Terminate shuts the server down for good and closes its relay, which frees the URL's port. The
// cleanup start registers does this itself, so a test calls it only to end a server early.
func (s *Server) Terminate(t testing.TB) {
	t.Helper()
	s.stop(t)
	s.relay.Close(t)
}

// Freeze stops the relay moving bytes between the test and the server, in either direction, and
// returns the func that thaws it. Both sides keep their connections, so a request made while the
// relay is frozen times out on a connection that is still CONNECTED, as a server that has stopped
// answering leaves it, and the traffic resumes when the returned func runs.
func (s *Server) Freeze(t testing.TB) func() {
	t.Helper()
	return s.relay.freeze()
}

// FreezeReplies stops the relay passing what the server sends its clients, while what they send
// goes on reaching the server, and returns the func that passes it again, as Freeze's does. The
// server serves every request and stores every publish it is sent, and its answers wait in the
// relay: a JetStream publish is stored and its acknowledgement never reaches the client, which is
// an acknowledgement lost on its way back, on a connection that stays CONNECTED. What the server
// holds meanwhile is read beside the relay (StoredOn).
func (s *Server) FreezeReplies(t testing.TB) func() {
	t.Helper()
	return s.relay.freezeReplies()
}

// StoredOn is how many messages stream holds on subject, read by a client connected to the
// server's own client port (its ClientURL) rather than through the relay, so it answers while the
// relay holds the server's replies (FreezeReplies) or is frozen (Freeze). The client connects as
// every fixture's does (Connect: each dial is made again until the end of its wait, testDeadline,
// and JetStream has answered before it returns). It reads a server that admits a client with no
// credential, as Start's does, and fails t when the read fails. ctx bounds the read (Context): a
// wait that asks it again on each attempt makes ctx once, before the wait, and not one context with
// its timer and cleanup on every attempt.
func (s *Server) StoredOn(t testing.TB, ctx context.Context, stream, subject string) uint64 {
	t.Helper()
	stored, err := s.storedOn(t, ctx, stream, subject)
	if err != nil {
		t.Fatalf("read what stream %s holds on %s in the NATS server itself: %v", stream, subject, err)
	}
	return stored
}

// StoredOnInWait is StoredOn for a wait's read on ctx, which ends where that wait gives up: a read
// that fails from that moment on answers its error, for the wait to give up on and name
// (testwait.PastGiveUp). An earlier failure fails t, as StoredOn's does.
func (s *Server) StoredOnInWait(t testing.TB, ctx context.Context, stream, subject string) (uint64, error) {
	t.Helper()
	stored, err := s.storedOn(t, ctx, stream, subject)
	if err != nil && !testwait.PastGiveUp(ctx) {
		t.Fatalf("read what stream %s holds on %s in the NATS server itself: %v", stream, subject, err)
	}
	return stored, err
}

// storedOn is StoredOn's read, which answers its error.
func (s *Server) storedOn(t testing.TB, ctx context.Context, stream, subject string) (uint64, error) {
	t.Helper()
	srv := s.natsServer()
	if srv == nil {
		t.Fatalf("read stream %s of a NATS server that is not running", stream)
	}
	conn := Connect(t, srv.ClientURL())
	defer conn.Close()
	js, err := conn.JetStream()
	if err != nil {
		t.Fatalf("open JetStream on the NATS server in this process: %v", err)
	}
	info, err := js.StreamInfo(stream, &natsgo.StreamInfoRequest{SubjectsFilter: subject}, natsgo.Context(ctx))
	if err != nil {
		return 0, err
	}
	return info.State.Subjects[subject], nil
}

// ConsumersOn is how many consumers stream has, read beside the relay as StoredOn reads, so it
// answers while the relay holds the server's replies (FreezeReplies): a consumer the server made
// for a create whose answer the relay holds is counted here before the client hears of it. ctx
// bounds the read, as StoredOn's does, and a read that fails fails t.
func (s *Server) ConsumersOn(t testing.TB, ctx context.Context, stream string) int {
	t.Helper()
	srv := s.natsServer()
	if srv == nil {
		t.Fatalf("read stream %s of a NATS server that is not running", stream)
	}
	conn := Connect(t, srv.ClientURL())
	defer conn.Close()
	js, err := conn.JetStream()
	if err != nil {
		t.Fatalf("open JetStream on the NATS server in this process: %v", err)
	}
	info, err := js.StreamInfo(stream, natsgo.Context(ctx))
	if err != nil {
		t.Fatalf("read the consumers of stream %s in the NATS server itself: %v", stream, err)
	}
	return info.State.Consumers
}

// Reload has the running server take config as its whole configuration, as an operator signalling
// a reload does: the server keeps its connections and applies the new configuration to them. It
// returns the server's own refusal when the server would not take the configuration, and nil when
// it did. A refused configuration never becomes the server's: the file a restart reads keeps the
// configuration the server is serving.
//
// The server reloads with no client message in flight. nats-server (2.15.1 and 2.15.3) writes each
// service import's account on every authorization reload (configureAccounts, server.go:1398) under
// the importing account's lock, and a client's request through a service import - most JetStream
// API requests, all but a direct get and a consumer's next through the system account's export
// (client.go:4944-4971) - reads that field without the lock as the server sets up the response
// (setupResponseServiceImport and addRespServiceImport, client.go:4643 and accounts.go:2671 in
// 2.15.1): a reload while a client's request is being processed is a data race in nats-server,
// which the race detector reports in this process. Holding the clients' bytes is not enough on its
// own, since a request the server has already read can still be mid-way through: so the relay
// holds what the clients send at a message boundary (relay.hold), sends the server a PING of its
// own on each client's connection and waits for its PONG (relay.barrier), which the server sends
// only once it has processed everything the client sent before it, the server reloads, and the
// relay lets the clients' bytes through. Each client keeps its connection and sees its messages
// delayed by the reload; what the server sends reaches the clients throughout, less the relay's
// own PONGs. A server whose relay is frozen cannot answer the relay, so its Reload fails. The
// relay's two waits share one end, read as the Reload begins (boundOf, testDeadline), so a Reload
// whose waits reach it fails its test by name.
//
// nats-server (2.15.1 and 2.15.3) also reads the options a reload replaces (setOpts, server.go:1224
// in 2.15.1) without the lock in two places: a direct get reads MaxPending (getDirectRequest and
// getDirectMulti, stream.go:6365 and :6236), on the read loop of the client that sent it, and a
// stream create reads the stream's buffer limits (addStreamWithAssignmentAndMode,
// stream.go:1013-1014), on a goroutine of the JetStream API's pool; v2.15.4-RC.1 is the first
// release that reads each through getOpts. The barrier orders a direct get before the reload, but
// the race detector does not see that order: the server writes its PONG with writev
// (net.Buffers.WriteTo, client.go:1890), a system call the race detector does not count as a write
// that the relay's read follows, as it counts syscall.Write. A stream create the barrier does not
// order at all: the read loop queues it for the pool (apiDispatch, jetstream_api.go:1029), which
// can still be serving it when the PONG comes. Before it reloads, the Reload therefore waits,
// within the same end, until everything the server was sent before the barrier has been served and
// ordered before the reload as the race detector sees it (awaitServed).
func (s *Server) Reload(t testing.TB, config string) error {
	t.Helper()
	s.mu.Lock()
	srv, jetStream := s.srv, s.jetStream
	s.mu.Unlock()
	if srv == nil {
		t.Fatal("reload the configuration of a NATS server that is not running")
	}
	pending := s.configPath + ".pending"
	if err := os.WriteFile(pending, []byte(config), 0o600); err != nil {
		t.Fatalf("write the new configuration: %v", err)
	}
	defer func() { _ = os.Remove(pending) }()
	opts, err := serverOptions(pending, s.args, s.store, s.host, s.authentication, startSettings{
		keepMonitorHost: s.keepMonitorHost, keepShortFirstPing: s.keepShortFirstPing,
	})
	if err != nil {
		return err
	}
	// ReloadOptions refuses an Options whose listening ports differ from the ones the server was
	// started with ("config reload not supported for HTTPPort: old=-1, new=52544"), so the new
	// options carry what the server was started with, which serverOptions imposes, and never a
	// port read back from the running server. The configuration file and JetStream are the
	// server's as well: a reload can neither move the one nor turn the other on or off.
	opts.ConfigFile = s.configPath
	opts.JetStream = jetStream
	if err := s.reloadHeld(t, srv, opts, boundOf(t)); err != nil {
		return err
	}
	if err := os.Rename(pending, s.configPath); err != nil {
		t.Fatalf("keep the configuration the server took: %v", err)
	}
	return nil
}

// reloadHeld has srv take opts with its clients held still (Reload) and returns the server's
// refusal; the relay's waits end at end. ConfigureOptions and ReloadOptions meet over
// natsserver.FlagSnapshot, a package-level variable of nats-server, so the reload takes flagsMu,
// which every server start and reload in the process takes too (serverOptions). Any other server's
// reload keeps that lock for as long as the reload takes, which can be longer than a test's request
// waits, so the clients are never held while the reload waits for it: when another goroutine holds
// the lock once the clients are still, the reload lets them go, takes the lock while they send,
// and then holds them still again under it.
func (s *Server) reloadHeld(t testing.TB, srv *natsserver.Server, opts *natsserver.Options, end waitEnd) error {
	t.Helper()
	locked := false
	// A failed hold, barrier or awaitServed ends this goroutine through t.Fatalf; this lets the
	// lock taken below go then.
	defer func() {
		if locked {
			flagsMu.Unlock()
		}
	}()
	for {
		release, err := s.relay.hold(t, end)
		// barrier and awaitServed fail t when end comes, which ends this goroutine before the
		// release below; this one runs then, and is a no-op after it (sync.OnceFunc).
		defer release()
		if err == nil {
			err = s.relay.barrier(t, end)
		}
		if err == nil {
			err = awaitServed(t, srv, end)
		}
		if err != nil {
			release()
			t.Fatalf("hold the NATS server's clients still for its reload: %v", err)
		}
		if locked || flagsMu.TryLock() {
			locked = true
			err = srv.ReloadOptions(opts)
			release()
			return err
		}
		release()
		flagsMu.Lock()
		locked = true
	}
}

// awaitServed returns once srv has served every request its clients sent before the relay's
// barrier (Server.Reload), with each read it made while serving them ordered before what the
// caller does next as the race detector sees it, or answers why it could not tell. It reads every
// client of srv (Connz), which takes each client's lock (monitor.go:405 and :457 in v2.15.1): the
// client's read loop serves what the client sent in order, and took that lock to answer the
// relay's PING (processPing, client.go:2805) after the requests it served before it, the direct
// gets among them. Then it waits until the JetStream API has no request in flight, until end
// (until): the read loop counts a request in before it queues it for the API's pool (apiDispatch,
// jetstream_api.go:1015), and the pool counts it out with an atomic add once it has served it
// (processJSAPIRoutedRequests, :1069), which orders a stream create's reads before the count of
// zero read here (Jsz). A server without JetStream counts no request.
func awaitServed(t testing.TB, srv *natsserver.Server, end waitEnd) error {
	t.Helper()
	if _, err := srv.Connz(&natsserver.ConnzOptions{}); err != nil {
		return fmt.Errorf("read the server's clients, which takes each one's lock: %w", err)
	}
	var failed error
	until(t, end, "the JetStream API to serve every request it was sent before the relay's PING", func() (string, bool) {
		info, err := srv.Jsz(nil)
		if err != nil {
			failed = err
			return err.Error(), true
		}
		return fmt.Sprintf("%d requests in flight", info.API.Inflight), info.API.Inflight == 0
	})
	if failed != nil {
		return fmt.Errorf("read the JetStream API's requests in flight: %w", failed)
	}
	return nil
}

// Restart stops the server, makes config its whole configuration and starts it again on the same
// store and URL, as an operator restarts a server after changing a grant, and returns once it
// accepts connections. Unlike Reload, every connection drops: each client reconnects to the server
// config governs and sends its subscriptions again, which that server accepts or refuses afresh.
func (s *Server) Restart(t testing.TB, config string) {
	t.Helper()
	s.stop(t)
	if err := os.WriteFile(s.configPath, []byte(config), 0o600); err != nil {
		t.Fatalf("write the new configuration: %v", err)
	}
	s.launch(t)
}

// Log is everything the server has logged so far, the debug and protocol trace among it when the
// server was started with -DV.
func (s *Server) Log() string { return s.log.String() }

// CutStream makes stream lose data as nats-server's own
// TestJetStreamConsumerReconcileConsumerAfterStreamDataLoss makes its stream lose it
// (server/jetstream_consumer_test.go v2.15.1): it stops the server, truncates the stream's first
// message block (jetstream/$G/streams/<stream>/msgs/1.blk in the store) to the size keep returns
// for the block's size, removes the stream's index (msgs/index.db beside it), and starts the
// server again, which rebuilds the stream from what the block still holds. A keep that returns 0
// cuts every message the block held, and one that returns half the size plus one byte cuts the end
// of them. It returns the block's size before the cut and after it, for the test's log, and fails
// the test when the block or the index is not there.
//
// Before the stop it waits until the state file of every consumer of stream holds the position the
// server reports for it (awaitConsumersStored), so the restarted server recovers each consumer from
// the position a test read before the cut: the server's stop can keep an earlier one on disk.
//
// It works for a server whose streams are in the global account ($G), which is where the streams
// of a server one Start made are: the shared server (URL) keeps each test's streams in the
// directory of that test's account instead. The store survives the cut as it survives every Stop
// and Start (Stop), so the restarted server recovers the stream and its consumers from what the
// cut left of them.
func (s *Server) CutStream(t testing.TB, stream string, keep func(size int64) int64) (before, after int64) {
	t.Helper()
	s.awaitConsumersStored(t, stream)
	s.Stop(t)
	messages := filepath.Join(s.store, "jetstream", "$G", "streams", stream, "msgs")
	block, index := filepath.Join(messages, "1.blk"), filepath.Join(messages, "index.db")
	stat, err := os.Stat(block)
	if err != nil {
		t.Fatalf("the stream's first message block: %v", err)
	}
	if _, err := os.Stat(index); err != nil {
		t.Fatalf("the stream's index: %v", err)
	}
	before, after = stat.Size(), keep(stat.Size())
	if err := os.Truncate(block, after); err != nil {
		t.Fatalf("cut the stream's first message block: %v", err)
	}
	if err := os.Remove(index); err != nil {
		t.Fatalf("remove the stream's index: %v", err)
	}
	s.Start(t)
	return before, after
}

// address is where the server listens for clients at this moment, which the relay dials. A stopped
// server has none, and the relay ends the connection as a refused dial would.
func (s *Server) address() (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.srv == nil {
		return "", errors.New("the NATS server is stopped")
	}
	addr := s.srv.Addr()
	if addr == nil {
		return "", errors.New("the NATS server has no client address")
	}
	return addr.String(), nil
}

// clusterAddress is where the server listens for routes at this moment, which its route relay
// dials (StartCluster). A stopped server has none, as address says.
func (s *Server) clusterAddress() (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.srv == nil {
		return "", errors.New("the NATS server is stopped")
	}
	addr := s.srv.ClusterAddr()
	if addr == nil {
		return "", errors.New("the NATS server has no route address")
	}
	return addr.String(), nil
}

// natsServer is the running nats-server, or nil while the server is stopped.
func (s *Server) natsServer() *natsserver.Server {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.srv
}

// runningSince is the running nats-server and when its Start began, or nil while the server is
// stopped.
func (s *Server) runningSince() (*natsserver.Server, time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.srv, s.started
}

// running reports whether the server is running: started and not stopped since.
func (s *Server) running() bool { return s.natsServer() != nil }

// hostOnlyConfig is the configuration of a server a test starts with none of its own:
// nats-server warns on an empty configuration file ("config has no values or is empty"), and
// serverOptions replaces the host it names with the server's own, as it does every
// configuration's. The file is never empty, so a server started without a configuration can still
// be reloaded with one.
const hostOnlyConfig = "host: 127.0.0.1\n"

// start runs a nats-server in this process whose whole configuration is config, with serverArgs as
// its command line after it (so -js for JetStream, -DV for the protocol trace), behind a relay
// holding the port of the URL it returns, and returns it once it accepts connections. When the
// test ends the server is shut down, the relay closed and the server's directory removed; until
// then AwaitConsumerStored finds the server by the relay address its URL names. It makes the
// server's directory, which holds its configuration file and its JetStream store, under the test's
// TEST_TMPDIR when Bazel sets it, and otherwise in the default directory for temporary files
// (os.TempDir).
func start(t testing.TB, config string, serverArgs []string) *Server {
	t.Helper()
	return startIn(t, "", config, serverArgs, nil)
}

// startAuthenticated is start with authentication, when it is not nil, deciding which clients the
// server admits and the account and permissions of each (nats-server's CustomClientAuthentication)
// in place of any user config declares, at every start and reload of the server.
func startAuthenticated(t testing.TB, config string, serverArgs []string, authentication natsserver.Authentication) *Server {
	t.Helper()
	return startIn(t, "", config, serverArgs, authentication)
}

// startIn is startAuthenticated with the server's directory made in parent, or, when parent is "",
// under TEST_TMPDIR when that is set and in the default directory for temporary files otherwise.
// StartOnMemoryFilesystem and StartClusterOnMemoryFilesystem pass their validated memory filesystem
// as parent. The optional settings select the listener host, short first PING and announced
// version (KeepMonitorHost, KeepShortFirstPing, Announcing); omitting them keeps start's defaults.
// It is the one place a server of this package is made: every helper here is a call on it,
// through start or startAuthenticated but for StartOnMemoryFilesystem, a cluster's members
// (startCluster), StartConfig and StartAnnouncing. It writes the server's timing lines
// (writeTiming) once its first launch has returned.
func startIn(t testing.TB, parent, config string, serverArgs []string, authentication natsserver.Authentication, options ...startSettings) *Server {
	t.Helper()
	var settings startSettings
	if len(options) != 0 {
		settings = options[0]
	}
	if config == "" {
		config = hostOnlyConfig
	}
	if parent == "" {
		parent = os.Getenv("TEST_TMPDIR")
	}
	dir, err := os.MkdirTemp(parent, "testnats")
	if err != nil {
		t.Fatalf("make the server's directory: %v", err)
	}
	listener, err := testport.ListenLoopback()
	if err != nil {
		_ = os.RemoveAll(dir)
		t.Fatalf("hold the server's port: %v", err)
	}
	tcpListener, ok := listener.(*net.TCPListener)
	if !ok {
		_ = listener.Close()
		_ = os.RemoveAll(dir)
		t.Fatalf("hold the server's port: got %T, want *net.TCPListener", listener)
	}
	address := listener.Addr().String()
	server := &Server{
		store:              filepath.Join(dir, "store"),
		configPath:         filepath.Join(dir, "nats.conf"),
		args:               serverArgs,
		authentication:     authentication,
		log:                &logCapture{},
		url:                "nats://" + address,
		host:               listener.Addr().(*net.TCPAddr).IP.String(),
		keepMonitorHost:    settings.keepMonitorHost,
		keepShortFirstPing: settings.keepShortFirstPing,
	}
	if observing() {
		server.id = fmt.Sprintf("nats-%d", serverIDs.Add(1))
	}
	server.relay = newRelay(tcpListener, server.address, true, settings.announce)
	registerServer(address, server)
	t.Cleanup(func() {
		unregisterServer(address)
		server.stop(t)
		server.relay.Close(t)
		if err := os.RemoveAll(dir); err != nil {
			t.Errorf("remove the test NATS server's directory: %v", err)
		}
	})
	if err := os.WriteFile(server.configPath, []byte(config), 0o600); err != nil {
		t.Fatalf("write the server's configuration: %v", err)
	}
	server.launch(t).write(t, server.id)
	return server
}

// unbounded is no span a test can reach: the bound of a call that takes a span under -timeout 0,
// where the test binary has no deadline.
const unbounded = time.Duration(math.MaxInt64)

// startMargin is how long before the test's own deadline (go test's -timeout) a wait of this
// package on a server's own fact gives up (testDeadline), so a server that never gets there fails
// its test, naming the wait, rather than the binary panicking with every goroutine's stack. With
// less than twice that left, the wait gives up halfway to the deadline instead, so a short
// -timeout still leaves it half of what remains. The shared wait (testwait.GiveUpAt) gives up 30 s
// before the deadline however little is left, so with less than a minute left it gives up sooner
// than these waits.
const startMargin = 30 * time.Second

// testDeadline is the end of a wait of t on a server's own fact: startMargin before t's deadline,
// or halfway to it when less than twice startMargin is left (as startMargin says), or the deadline
// itself once it has already passed, never after it, so a stall before the wait begins cannot push
// the end a failure names past the deadline (the wait gives up at once either way), and none when
// t names no deadline (bounded false), so the wait lasts as long as the binary does. It reads the
// wall clock.
// Each such wait ends on its fact: a server accepting connections (awaitReady), a cluster's
// JetStream ready (Cluster.AwaitReady), a bucket every member answers for (Cluster.AwaitBucket), a
// seed the server admits (awaitSeed). A server can take longer than a fixed wait
// allows to become ready. These waits therefore use the test's deadline rather than
// a fixed setup timeout.
func testDeadline(t testing.TB) (deadline time.Time, bounded bool) {
	timed, ok := t.(interface{ Deadline() (time.Time, bool) })
	if !ok {
		return time.Time{}, false
	}
	if deadline, bounded = timed.Deadline(); !bounded {
		return time.Time{}, false
	}
	// remaining is clamped at zero: a deadline already passed puts the wait's end at the deadline
	// itself, never after it.
	remaining := max(time.Until(deadline), 0)
	return deadline.Add(-min(startMargin, remaining/2)), true
}

// waitEnd is where a wait of a test on a server's own fact ends (testDeadline), read once, as the
// wait begins (boundOf): with less than twice startMargin left, testDeadline is halfway to the
// binary's deadline, so an end read again at each try would move later at each try and never come.
// With no deadline (bounded false) the wait has no end.
type waitEnd struct {
	end     time.Time
	bounded bool
}

// boundOf is the end of a wait of t that begins now (testDeadline).
func boundOf(t testing.TB) waitEnd {
	end, bounded := testDeadline(t)
	return waitEnd{end: end, bounded: bounded}
}

// left is what is left of b from now, at least a millisecond, since nats.go reads a zero timeout
// as none, and unbounded with no end.
func (b waitEnd) left() time.Duration {
	if !b.bounded {
		return unbounded
	}
	return max(time.Until(b.end), time.Millisecond)
}

// String is the end, as a wait's failure names it.
func (b waitEnd) String() string { return b.end.Format(time.RFC3339Nano) }

// left is what is left of a wait of t that begins now (boundOf): the bound of a call of
// nats-server's or nats.go's that takes a span (MaxWait, RequestTimeout, OwnConnectTimeout), where
// Context gives a context.
func left(t testing.TB) time.Duration { return boundOf(t).left() }

// until waits until read reports true, and returns what it read then. It is testwait.Until with
// end, the end of a wait on a server's own fact (boundOf), in place of the shared wait's give-up
// (testwait.GiveUpAt), which comes earlier when less than a minute is left: it asks read at the
// shared wait's pace (testwait.Poll) on the wall clock (testwait.Holds), once more after end, and
// then fails t naming what and printing the last value read (gaveUp). With no end it asks until
// read reports true. end is a moment on the wall clock (testDeadline), so the wait reads the wall
// clock in a child that took testwait.SetUpDone too, as receive does, and not the child's step
// clock, which the shared waits read there.
func until[T any](t testing.TB, end waitEnd, what string, read func() (T, bool)) T {
	t.Helper()
	var value T
	if !testwait.Holds(end.left(), testwait.Poll, func() bool {
		var holds bool
		value, holds = read()
		return holds
	}) {
		end.gaveUp(t, what, fmt.Sprintf("%+v", value))
	}
	return value
}

// untilErr keeps an attempt's error only for until's failure output: once read holds, the error
// is the expected outcome, not a fault for the caller to handle.
func untilErr(t testing.TB, end waitEnd, what string, read func() (error, bool)) {
	t.Helper()
	until(t, end, what, func() (errReading, bool) {
		err, holds := read()
		return errReading{err}, holds
	})
}

type errReading struct{ err error }

func (r errReading) String() string { return fmt.Sprintf("%+v", r.err) }

// receive waits for one receive from ch (a value, or the close of ch, which gives the zero value)
// and returns it. It is testwait.Receive with end (boundOf) in place of the shared wait's give-up,
// as until is testwait.Until, and like until it waits on the wall clock, in a child that took
// testwait.SetUpDone too: end is a wall-clock moment (testDeadline), and the span to it armed on
// that child's step clock (testwait.Within), which stands at the shared give-up 30 s before the
// binary's deadline, would land past that deadline whenever more than a minute of it was left, and
// the step clock would then end the binary with a panic, as go test's alarm does, where this wait
// fails t by name. A value that came beside the end is taken; with none it fails t naming what
// (gaveUp). With no end it waits until ch yields.
func receive[T any](t testing.TB, end waitEnd, what string, ch <-chan T) T {
	t.Helper()
	var expired <-chan time.Time
	if end.bounded {
		timer := time.NewTimer(time.Until(end.end))
		defer timer.Stop()
		expired = timer.C
	}
	select {
	case value := <-ch:
		return value
	case <-expired:
	}
	// The end has passed: take a value that came beside the timer.
	select {
	case value := <-ch:
		return value
	default:
	}
	end.gaveUp(t, what, "")
	var zero T
	return zero
}

// selfRecorder is a testing.TB that records a Fatalf of its own instead of printing it
// (fatalRecorder), so gaveUp need not copy the message to stderr: a control that fails such a
// handle on each poll (TestAwaitReadyWaitsOnTheClustersStateUntilTheTestsDeadline does, through
// AwaitReady) would otherwise write one stderr line per poll.
type selfRecorder interface{ recordsOwnFailure() }

// gaveUp fails t for a wait whose end, b, has come: "testnats: <test>: gave up waiting for <what>
// at <b>, short of the test binary's deadline (testDeadline)", with "; last read: <reading>" for a
// wait that has a reading, as one line. It writes the text to stderr first, as the shared wait
// writes its own, since go test's alarm panics without printing a running test's log, unless t
// records its own failure (selfRecorder), which reads the message itself and needs no stderr copy.
func (b waitEnd) gaveUp(t testing.TB, what, reading string) {
	t.Helper()
	text := fmt.Sprintf("testnats: %s: gave up waiting for %s at %s, short of the test binary's deadline (testDeadline)", t.Name(), what, b)
	if reading != "" {
		text += "; last read: " + reading
	}
	text = strings.NewReplacer("\n", `\n`, "\r", `\r`).Replace(text)
	if _, ok := t.(selfRecorder); !ok {
		_, _ = os.Stderr.WriteString(text + "\n")
	}
	t.Fatalf("%s", text)
}

// launch runs a nats-server on the server's configuration and store, and returns once it accepts
// connections and has logged no fatal error (awaitReady), answering how long each part of the
// launch took (startTimes), which startIn writes for the server's first launch. It runs again at
// each Start, Restart and member restart, on the same log, so what an earlier run logged that a
// launch reads, a fatal error among it, is forgotten first. A launch that ends before the server
// is set on s shuts that server down, however it ends: by its own t.Fatalf, or by awaitReady's
// end, which fails t inside the wait (until). Otherwise the server would go on running while
// start's cleanup removes its store.
func (s *Server) launch(t testing.TB) startTimes {
	t.Helper()
	began := observeBegin()
	opts, err := serverOptions(s.configPath, s.args, s.store, s.host, s.authentication, startSettings{
		keepMonitorHost: s.keepMonitorHost, keepShortFirstPing: s.keepShortFirstPing,
	})
	if err != nil {
		t.Fatalf("read the NATS configuration: %v", err)
	}
	srv, err := natsserver.NewServer(opts)
	if err != nil {
		t.Fatalf("create the NATS server: %v", err)
	}
	s.log.newRun()
	srv.SetLoggerV2(s.log, opts.Debug, opts.Trace, false)
	starting := observeBegin()
	returned := make(chan struct{})
	started := time.Now()
	go func() {
		defer close(returned)
		srv.Start()
	}()
	launched := false
	defer func() {
		if !launched {
			srv.Shutdown()
			srv.WaitForShutdown()
		}
	}()
	if err := awaitReady(t, srv, s.log); err != nil {
		// The log as the wait left it, before the shutdown, which has no bound of its own.
		t.Fatalf("NATS did not accept connections: %v: %s", err, s.log.String())
	}
	// nats-server says "Server is ready" as its Start returns (server.go, Start: `defer
	// s.Noticef("Server is ready")`, v2.15.1), after its client listener accepts connections, which
	// is all awaitReady reads. So a start also waits for Start to return, and the log then holds all
	// that Start said: a test that read it as soon as the listener accepted could miss that line.
	receive(t, boundOf(t), "nats-server's Start to return, saying \"Server is ready\"", returned)
	// Before s.srv is set the relay refuses every connection, so no client request reaches the
	// server before its system account's response timers are set past any test (responseThreshold).
	if err := outliveResponseTimers(srv); err != nil {
		t.Fatalf("keep the NATS server's response timers from firing during the test: %v", err)
	}
	var timing startTimes
	if !began.IsZero() {
		timing.made, timing.ran = starting.Sub(began), time.Since(starting)
		timing.jetStream, timing.jetStreamLogged = s.log.jetStreamSpan()
		timing.withJetStream = opts.JetStream
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.srv = srv
	s.started = started
	launched = true
	s.jetStream = opts.JetStream
	if addr := srv.MonitorAddr(); addr != nil {
		s.monitor = "http://" + addr.String()
	}
	return timing
}

// readyProbe is the span awaitReady gives each ask of nats-server's own readiness
// (ReadyForConnections), which checks the server's listeners once and then, within the span,
// again every 25 ms: a millisecond is one check. The wait ends at testDeadline (until), and asks
// at the shared wait's pace.
const readyProbe = time.Millisecond

// readiness is the part of a nats-server awaitReady asks.
type readiness interface {
	ReadyForConnections(time.Duration) bool
}

// awaitReady returns once srv, just started, accepts connections: the server's own readiness
// (ReadyForConnections), asked until the end of a wait on a server's own fact (until,
// testDeadline), whose last reading is the server's log. A server that logged a fatal error, a
// listener it could not open among them, fails its start at once, whether or not its client
// listener came up: awaitReady answers that as its error, and the caller fails the test with it.
// The wait's end and that failure each end launch, which shuts the server down as it ends.
func awaitReady(t testing.TB, srv readiness, log *logCapture) error {
	t.Helper()
	fatal := false
	until(t, boundOf(t), "the NATS server to accept connections", func() (string, bool) {
		ready := srv.ReadyForConnections(readyProbe)
		if log.fatalLogged() {
			fatal = true
			return "", true
		}
		return "not ready, its log: " + log.String(), ready
	})
	if fatal {
		return errors.New("the server logged a fatal error")
	}
	return nil
}

// flagsMu serialises the calls that meet over natsserver.FlagSnapshot: ConfigureOptions sets it and
// ReloadOptions merges it over the options it is given, whichever server made it.
var flagsMu sync.Mutex

// rigLameDuck is the lame_duck_duration and rigLameDuckGrace the lame_duck_grace_period of every
// server whose configuration sets neither: nats-server's two minutes would hold a test that long
// in each Server.LameDuck, and its configuration file refuses a duration under 30 seconds, so the
// rig sets them on the options it parsed. Four seconds still spreads the closing of the server's
// clients over time, after a second in which they hear the server is going.
const (
	rigLameDuck      = 4 * time.Second
	rigLameDuckGrace = time.Second
)

// ListenOn makes host the address of every listener opts has: the client and monitoring ports, and
// whichever cluster, gateway, leafnode, websocket and MQTT ports its configuration opens, whatever
// host the configuration names for any of them, so nothing of the server answers on an address
// another server had. natsd imposes it on the server a script starts.
func ListenOn(opts *natsserver.Options, host string) {
	opts.Host = host
	opts.HTTPHost = host
	for _, listener := range []struct {
		port int
		host *string
	}{
		{opts.Cluster.Port, &opts.Cluster.Host},
		{opts.Gateway.Port, &opts.Gateway.Host},
		{opts.LeafNode.Port, &opts.LeafNode.Host},
		{opts.Websocket.Port, &opts.Websocket.Host},
		{opts.MQTT.Port, &opts.MQTT.Host},
	} {
		if listener.port != 0 {
			*listener.host = host
		}
	}
}

// serverOptions parses the configuration at path and serverArgs as nats-server parses its own
// command line, then imposes what this rig owns: host, the server's loopback address, for its
// client and monitoring listeners, a port for each the server picks, the test's own store, no
// signal handlers, path as the configuration file, authentication as the server's own
// (startAuthenticated), and the lame duck's timing when the configuration sets none
// (rigLameDuck). serverArgs replace nats-server's defaults rather than add to them, as the
// arguments after the image's own command do. With keepMonitorHost the monitoring listener keeps
// the host the configuration and serverArgs name (KeepMonitorHost), and where they name none, the
// one nats-server binds it to for them (setBaselineOptions, server/opts.go): their client host, or
// every address (natsserver.DEFAULT_HOST) when they name none either. With keepShortFirstPing a
// server with an auth callout keeps its short first PING (KeepShortFirstPing), which the rig
// otherwise turns off on such a server. Omitting settings keeps those defaults, including for
// ServeHub.
func serverOptions(path string, serverArgs []string, store, host string, authentication natsserver.Authentication, options ...startSettings) (*natsserver.Options, error) {
	var settings startSettings
	if len(options) != 0 {
		settings = options[0]
	}
	flags := flag.NewFlagSet("nats-server", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	silent := func() {}
	flagsMu.Lock()
	opts, err := natsserver.ConfigureOptions(flags, append([]string{"-c", path}, serverArgs...), silent, silent, silent)
	// ConfigureOptions leaves its parse in natsserver.FlagSnapshot, which every later ReloadOptions
	// in this process merges over the configuration it is given, whatever server it belongs to.
	// Each server here carries its own options, so nothing of this parse outlives it.
	natsserver.FlagSnapshot = nil
	flagsMu.Unlock()
	if err != nil {
		return nil, err
	}
	switch {
	case !settings.keepMonitorHost:
		opts.HTTPHost = host
	case opts.HTTPHost == "":
		opts.HTTPHost = cmp.Or(opts.Host, natsserver.DEFAULT_HOST)
	}
	opts.Host = host
	opts.Port = -1
	opts.HTTPPort = -1
	opts.StoreDir = store
	opts.NoSigs = true
	opts.ConfigFile = path
	opts.CustomClientAuthentication = authentication
	if opts.LameDuckDuration == 0 && opts.LameDuckGracePeriod == 0 {
		opts.LameDuckDuration = rigLameDuck
		opts.LameDuckGracePeriod = rigLameDuckGrace
	}
	// A server with an auth callout holds a client it sends to the service until the service
	// answers or its authorization timeout passes (nats-server v2.15.1 server/auth_callout.go:457-464),
	// and it starts that client's first PING timer before it asks (client.go:2352-2353): two seconds
	// plus up to a fifth of that (client.go:7136-7142), against the callout's two. So a client the
	// service never answers is now and then sent a PING before its refusal, and nats.go v1.56.0 and
	// earlier failed the connect with "expected 'PONG', got 'PING'" rather than nats.ErrAuthorization,
	// which a test that waits out the hub's timeout for the refusal read as a failure. The nats.go
	// this module pins answers that PING and waits for the refusal (nats-io/nats.go#2301). The rig
	// still turns the short first PING off on such a server, so its first PING waits for the ping
	// interval, two minutes, unless the test keeps it on because that PING racing the callout is
	// what it checks.
	if opts.AuthCallout != nil && !settings.keepShortFirstPing {
		opts.DisableShortFirstPing = true
	}
	// nats-server's diffOptions (v2.15.1 through v2.15.4, which this module links) sorts the live
	// old Routes by URL.String() while routeStillValid reads them without a lock. Order each fresh
	// parse before the server owns it so the later sort of the rig's small route lists needs no
	// swaps.
	slices.SortFunc(opts.Routes, func(a, b *url.URL) int {
		return strings.Compare(a.String(), b.String())
	})
	return opts, nil
}

// logCapture is the server's logger: it keeps every line the server logs, for Server.Log, and
// when its current run said it was starting JetStream (jetStreamStarting) and, after that, that it
// listens for clients (clientsListening), for the run's nats-jetstream part (startTimes). A helper
// process's output (processOutput) keeps every byte the helper prints in one too, through Write.
type logCapture struct {
	mu                         sync.Mutex
	text                       strings.Builder
	fatal                      bool
	jetStreamFrom, jetStreamTo time.Time
}

// The two lines of nats-server's Start that bound its JetStream's start: EnableJetStream says
// the first as it begins, and the accept loop the second once JetStream and each configured
// account's JetStream are on and the listener is open.
const (
	jetStreamStarting = "Starting JetStream"
	clientsListening  = "Listening for client connections"
)

func (c *logCapture) write(level, format string, args ...any) {
	line := fmt.Sprintf(format, args...)
	c.mu.Lock()
	defer c.mu.Unlock()
	fmt.Fprintf(&c.text, "[%s] %s\n", level, line)
	switch {
	case c.jetStreamFrom.IsZero() && strings.HasPrefix(line, jetStreamStarting):
		c.jetStreamFrom = observeBegin()
	case !c.jetStreamFrom.IsZero() && c.jetStreamTo.IsZero() && strings.HasPrefix(line, clientsListening):
		c.jetStreamTo = observeBegin()
	}
}

func (c *logCapture) Noticef(format string, args ...any) { c.write("INF", format, args...) }
func (c *logCapture) Warnf(format string, args ...any)   { c.write("WRN", format, args...) }
func (c *logCapture) Errorf(format string, args ...any)  { c.write("ERR", format, args...) }
func (c *logCapture) Fatalf(format string, args ...any) {
	c.write("FTL", format, args...)
	c.mu.Lock()
	defer c.mu.Unlock()
	c.fatal = true
}
func (c *logCapture) Debugf(format string, args ...any) { c.write("DBG", format, args...) }
func (c *logCapture) Tracef(format string, args ...any) { c.write("TRC", format, args...) }

func (c *logCapture) String() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.text.String()
}

// Write appends p as it is, every byte of it, to what String reads.
func (c *logCapture) Write(p []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.text.Write(p)
}

// newRun forgets what an earlier run of the server logged that a launch reads, a fatal error and
// the JetStream start's two lines, before the next run (launch).
func (c *logCapture) newRun() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.fatal = false
	c.jetStreamFrom, c.jetStreamTo = time.Time{}, time.Time{}
}

// jetStreamSpan is how long the current run took from its jetStreamStarting line to its
// clientsListening line, and whether it logged both.
func (c *logCapture) jetStreamSpan() (time.Duration, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.jetStreamFrom.IsZero() || c.jetStreamTo.IsZero() {
		return 0, false
	}
	return c.jetStreamTo.Sub(c.jetStreamFrom), true
}

// fatalLogged reports whether the server has logged a fatal error.
func (c *logCapture) fatalLogged() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.fatal
}

// Start runs a NATS server with JetStream, shut down when the test ends (even when its start
// fails), and returns it with its client URL. That URL stays the server's across every Stop and
// Start a test makes: it names a port this process holds for the test's life, whatever port the
// server itself listens on after a restart, and the restart keeps the server's JetStream store,
// as a server restarted on its own volume does.
func Start(t testing.TB) (*Server, string) {
	t.Helper()
	server := start(t, "", []string{"-js"})
	return server, server.URL()
}

// StartUnbound runs a NATS server with JetStream as Start does, whose life is not t's: t's end
// leaves it running, and stop, which its caller runs once, from its TestMain after the last test,
// shuts it down, closes its relay and removes its directory, as Start's cleanup does at a test's
// end. Since no alarm runs then, stop waits for the server's shutdown up to the test binary's
// deadline itself (runAfterTests). stop writes what it could not do to stderr and answers an
// error saying so. It is for a pool that hands one server to one test after another. A start that
// fails fails t, as Start's does, and leaves nothing behind.
func StartUnbound(t testing.TB) (server *Server, stop func() error) {
	t.Helper()
	held := &sharedTB{TB: t}
	started := false
	// A failed start ends this goroutine (t.Fatalf), so what it set up is torn down here.
	defer func() {
		if !started {
			held.run()
		}
	}()
	server = start(held, "", []string{"-js"})
	started = true
	return server, func() error {
		held.runAfterTests()
		if held.failed {
			return fmt.Errorf("the NATS server at %s did not shut down cleanly: its reasons are above", server.URL())
		}
		return nil
	}
}

// StartNkeyAuthorized runs a NATS server with JetStream that accepts only clients authenticating
// as the nkey user whose public key is user, shut down when the test ends, and returns its client
// URL once the server refuses a client with no credential (awaitAuth).
func StartNkeyAuthorized(t testing.TB, user string) string {
	t.Helper()
	_, uri := StartNkeyAuthorizedServer(t, user)
	return uri
}

// StartNkeyAuthorizedServer runs the server StartNkeyAuthorized runs and returns it with its
// client URL, for a test that must stop and start it under a connected client.
func StartNkeyAuthorizedServer(t testing.TB, user string) (*Server, string) {
	t.Helper()
	return StartNkeyUsers(t, NkeyUser{Public: user})
}

// NkeyUser is one nkey user a server of StartNkeyUsers admits: its public key, and its permissions
// block in the configuration's syntax (`{ subscribe: { deny: ["x.>"] } }`), "" granting everything.
type NkeyUser struct {
	Public      string
	Permissions string
}

// StartNkeyUsers runs a NATS server as StartNkeyAuthorized does, admitting users alone, each held
// to its permissions, and returns it with its client URL once it refuses a client with no
// credential (awaitAuth). It is StartNkeyAuthorized, StartNkeyGranted and StartGranted made
// general: their configuration's shape (nkeyConfig), JetStream and the users in the global
// account, with any number of users and any permissions each.
func StartNkeyUsers(t testing.TB, users ...NkeyUser) (*Server, string) {
	t.Helper()
	return startNkeyConfig(t, nkeyUsersConfig(users))
}

// nkeyUsersConfig is the configuration of a server of StartNkeyUsers.
func nkeyUsersConfig(users []NkeyUser) string {
	entries := make([]string, len(users))
	for index, user := range users {
		entry := fmt.Sprintf("{ nkey: %q", user.Public)
		if user.Permissions != "" {
			entry += ", permissions: " + user.Permissions
		}
		entries[index] = entry + " }"
	}
	return nkeyConfig(strings.Join(entries, ", "))
}

// NkeyGrant is a NATS test server, started by StartNkeyGranted, whose one nkey user may publish
// only to the subjects its grant names; Grant changes the grant.
type NkeyGrant struct {
	URL  string
	user string
	srv  *Server
}

// StartNkeyGranted runs a NATS server as StartNkeyAuthorized does, whose one user may publish
// only to the subjects allow names (and subscribe to anything): a publish to any other subject is
// the server's permissions violation, as a per-client grant makes it. The test can change the
// grant.
func StartNkeyGranted(t testing.TB, user string, allow ...string) *NkeyGrant {
	t.Helper()
	server, uri := startNkeyConfig(t, publishGrantConfig(user, allow))
	return &NkeyGrant{URL: uri, user: user, srv: server}
}

// Grant replaces the user's publish grant with allow and has the server reload its configuration,
// as an operator changing a grant does: the server keeps its connections and applies the new grant
// to them. It fails the test, with the server's reason, when the server refused the new
// configuration.
func (g *NkeyGrant) Grant(t testing.TB, allow ...string) {
	t.Helper()
	if err := g.srv.Reload(t, publishGrantConfig(g.user, allow)); err != nil {
		t.Fatalf("NATS refused the new grant %q: %v", allow, err)
	}
}

// Log is the server's log, with the debug and protocol trace: a publish the grant refuses is
// there as `Permissions Violation for Publish to "<subject>"`, on the line of the connection
// (`cid:<id>`, nats.Conn.GetClientID) that sent it.
func (g *NkeyGrant) Log() string { return g.srv.Log() }

func publishGrantConfig(user string, allow []string) string {
	return grantConfig(user, "publish", allow)
}

// StartNkeyDenied runs a NATS server with JetStream whose nkey user, the one whose public key is
// user, may publish to anything but deny, and whose no_auth_user, an admin in the same account, may
// do anything, and returns its client URL. A test plays a program whose grant lacks the subjects of
// deny with the user (its seed in NATS_NKEY_SEED), and sets the server up, its stream included,
// through a connection that names no credential.
func StartNkeyDenied(t testing.TB, user string, deny ...string) string {
	t.Helper()
	_, admin := User(t)
	quoted := make([]string, len(deny))
	for index, subject := range deny {
		quoted[index] = fmt.Sprintf("%q", subject)
	}
	config := fmt.Sprintf("jetstream {}\nauthorization {\n  users = [ { nkey: %q, permissions: { publish: { deny: [%s] } } }, { nkey: %q } ]\n}\nno_auth_user: %q\n",
		user, strings.Join(quoted, ", "), admin, admin)
	_, uri := StartConfig(t, config, []string{"-js"}, true)
	return uri
}

// SubscribeGrantConfig is the configuration of a server with JetStream whose one user, the nkey user
// whose public key is user, may subscribe only to the subjects allow names, in any queue group, and
// publish to anything: a subscription to any other subject is the server's permissions violation,
// as a per-client grant makes it. StartConfig takes it, and Restart or Reload a changed one.
func SubscribeGrantConfig(user string, allow ...string) string {
	return grantConfig(user, "subscribe", allow)
}

// grantConfig is the configuration of a server with JetStream whose one nkey user may use direction
// (publish or subscribe) only on the subjects allow names.
func grantConfig(user, direction string, allow []string) string {
	return nkeyUsersConfig([]NkeyUser{{Public: user, Permissions: fmt.Sprintf("{ %s: { allow: %s } }", direction, quotedList(allow))}})
}

func nkeyConfig(entry string) string {
	return fmt.Sprintf("jetstream {}\nauthorization {\n  users = [ %s ]\n}\n", entry)
}

// startNkeyConfig runs a NATS server with JetStream and the debug and protocol trace in its log,
// whose configuration is config: StartConfig with the arguments -DV -js. config must declare the
// users it enforces.
func startNkeyConfig(t testing.TB, config string) (*Server, string) {
	t.Helper()
	return StartConfig(t, config, []string{"-DV", "-js"}, false)
}

// StartConfig runs a NATS server whose whole configuration is config, with serverArgs as its
// command line after it (so -js for JetStream), shut down when the test ends (even when its start
// fails). It returns the server with its client URL once it answers a client with no credential
// (awaitAuth): with anonymous false, by refusing it; with anonymous true, by admitting it, as a
// configuration naming a no_auth_user makes it. options change that wait (AwaitSeed), where the
// monitoring listener binds (KeepMonitorHost), the short first PING of a server with an auth
// callout (KeepShortFirstPing) and the version its clients read (Announcing).
func StartConfig(t testing.TB, config string, serverArgs []string, anonymous bool, options ...StartOption) (*Server, string) {
	t.Helper()
	var settings startSettings
	for _, option := range options {
		option(&settings)
	}
	server := startIn(t, "", config, serverArgs, nil, settings)
	began := observeBegin()
	if settings.seed != "" {
		awaitSeed(t, server.URL(), settings.seed)
	} else {
		awaitAuth(t, server.URL(), anonymous)
	}
	if !began.IsZero() {
		writeTiming(t, "nats-ready", time.Since(began), server.id, "admission", nil)
	}
	return server, server.URL()
}

// StartAnnouncing runs a NATS server with JetStream, as Start does, whose clients read version as
// the server's own (Announcing), and returns it with its client URL. It serves a test whose
// subject is only the version a server reports, such as a refusal of a release this binary does
// not link: the server is the linked one, which serves everything else as that release does.
// A test whose subject is how another release behaves runs on that release instead.
func StartAnnouncing(t testing.TB, version string) (*Server, string) {
	t.Helper()
	server := startIn(t, "", "", []string{"-js"}, nil, startSettings{announce: version})
	return server, server.URL()
}

// StartOption is a setting of StartConfig.
type StartOption func(*startSettings)

type startSettings struct {
	keepMonitorHost    bool
	keepShortFirstPing bool
	announce           string
	seed               string
}

// KeepMonitorHost binds the server's monitoring listener to the host its configuration and
// arguments name, or, where they name none, to the one nats-server binds it to for them
// (serverOptions): every address for a configuration that names no host. Without it the rig binds
// the listener to the server's own loopback address. The listener's port stays the rig's choice. A
// test of where a configuration puts the monitoring listener takes it.
func KeepMonitorHost() StartOption {
	return func(settings *startSettings) { settings.keepMonitorHost = true }
}

// KeepShortFirstPing keeps the short first PING of a server with an auth callout on: nats-server
// sends a client its first PING two seconds after the client connects, plus up to a fifth of
// that, even while the callout service has not answered for the client yet. The rig turns it off
// on such a server (serverOptions says why); a test of a callout answer that races that PING takes
// it.
func KeepShortFirstPing() StartOption {
	return func(settings *startSettings) { settings.keepShortFirstPing = true }
}

// Announcing has the relay of the server's client port write version into the version field of
// every INFO the server sends a client (relay.go, announced), the first one and every one after it,
// so a client reads version as the server's own (nats.go's ConnectedServerVersion). The server
// itself is the one this binary links, and behaves as that release does.
func Announcing(version string) StartOption {
	return func(settings *startSettings) { settings.announce = version }
}

// AwaitSeed has StartConfig wait for the server to admit the nkey user whose seed is seed
// (awaitSeed), in place of its probe with no credential, which it then does not make: a server
// with an auth callout holds a client with no credential for its authorization timeout while it
// waits for a service that answers nothing yet, so that probe could not tell it ready. Its
// anonymous argument is then read by nothing.
func AwaitSeed(seed string) StartOption {
	return func(settings *startSettings) { settings.seed = seed }
}

// ServerVersion is the version of the nats-server this test binary links, the one every embedded
// server of this package runs, or the hooked release packages/envoy/scripts/forced-order.sh built
// the binary against. A test whose rows differ by release reads it to know which row it runs.
func ServerVersion() string { return natsserver.VERSION }

// awaitAuth waits for the server at uri to answer a connection with no credential the way its
// configuration says: to admit it when admit is set, as a server with a no_auth_user does, and
// otherwise to refuse it with its own authorization violation, the proof it enforces its nkey
// users. Either answer also proves it speaks the client protocol. A server can answer a dial
// before the NATS protocol handshake, and a dial then ends in EOF or a refusal that says nothing
// about the server's users, so that is retried until the wait's end (until, testDeadline); each
// connect's dial carries that end (endDial). The opposite answer fails the test at once: a server
// that admits the connection enforces no users, and every refusal a test expects of it would pass
// for the wrong reason; one that refuses it has no no_auth_user.
func awaitAuth(t testing.TB, uri string, admit bool) {
	t.Helper()
	what := fmt.Sprintf("NATS at %s to refuse a client with no credential with its authorization violation", uri)
	if admit {
		what = fmt.Sprintf("NATS at %s to admit a client with no credential", uri)
	}
	end := boundOf(t)
	untilErr(t, end, what, func() (error, bool) {
		conn, err := natsgo.Connect(uri, natsgo.NoReconnect(), endDial(end))
		switch {
		case err == nil:
			conn.Close()
			if admit {
				return nil, true
			}
			t.Fatalf("NATS at %s admitted a client with no credential: it enforces no nkey users", uri)
		case errors.Is(err, natsgo.ErrAuthorization):
			if !admit {
				return err, true
			}
			t.Fatalf("NATS at %s refused a client with no credential: it has no no_auth_user", uri)
		}
		return err, false
	})
}

// ConnectSeed connects to uri as the nkey user whose seed is seed (SeedOption), or with no
// credential when seed is "", with no reconnect and a connect timeout of half of what is left of
// the test's wait (connectSeedTimeout), then opts. It returns the connection or the server's
// answer: a test that expects a refusal reads it from the error. It makes one try at each server
// uri names and no second at any of them, so a server that counts its connects counts this one
// once; a caller may replace the timeout by passing natsgo.Timeout among opts.
// For a counted attempt, pass a single server URL. Use AwaitConnectSeed when retries are acceptable.
func ConnectSeed(t testing.TB, uri, seed string, opts ...natsgo.Option) (*natsgo.Conn, error) {
	t.Helper()
	options := append([]natsgo.Option{natsgo.Timeout(connectSeedTimeout(t)), natsgo.NoReconnect()}, seedOptions(t, seed)...)
	return natsgo.Connect(uri, append(options, opts...)...)
}

// connectSeedTimeout is ConnectSeed's connect timeout (natsgo.Timeout): half of what is left of
// the test's wait (left), since nats.go spends it once on the try's dial, through the net.Dialer it
// builds from it, and again on its handshake (nats.go v1.55.0 nats.go:2017-2021, 2944), so a try at
// one server ends by the end of the wait; with no deadline (-timeout 0) it is no bound a test can
// reach. A fixed bound such as one second ends a connect on a loaded runner with "i/o timeout"
// before the server's answer comes, and a test then reads that timeout as the answer: the callout
// cluster test as an admission, the loopback test's control as a dial that did not reach its
// server, and the grant test as an admin the server would not take. A try at each of several
// servers takes it anew, so a list of servers that each give no answer can hold a connect past the
// wait.
func connectSeedTimeout(t testing.TB) time.Duration { return left(t) / 2 }

// SeedOption has a connection present the nkey user whose seed is seed, as a server started with
// StartNkeyAuthorized requires of every client.
func SeedOption(t testing.TB, seed string) natsgo.Option {
	t.Helper()
	user, err := nkeys.FromSeed([]byte(seed))
	if err != nil {
		t.Fatalf("read the seed: %v", err)
	}
	public, err := user.PublicKey()
	if err != nil {
		t.Fatalf("read the seed's public key: %v", err)
	}
	return natsgo.Nkey(public, user.Sign)
}

// seedOptions is the option that signs a connect as the nkey user whose seed is seed
// (SeedOption), or none when seed is "".
func seedOptions(t testing.TB, seed string) []natsgo.Option {
	t.Helper()
	if seed == "" {
		return nil
	}
	return []natsgo.Option{SeedOption(t, seed)}
}

// AwaitConnectSeed is ConnectSeed made until the end of a wait on a server's own fact (until,
// testDeadline), for a test whose verdict needs the server's answer to the connect: the
// connection, or the server's refusal, which it returns as ConnectSeed returns them. Each try sets
// nats.go's default timeout (2 s) in place of ConnectSeed's (connectSeedTimeout): it bounds the
// try's handshake (processConnectInit, nats.go v1.55.0 nats.go:2944), and the try's dial takes the
// same (endDial).
// On a loaded machine a server that answers can answer later than that. So a try that ends on a
// timeout (timedOut) is made again, and a slow answer costs the test time and not its result; a
// server that never answers fails the test at the wait's end, naming the wait and its last try's
// timeout. Each try's dial carries the wait's end (endDial). Any other answer ends the wait at once
// and is returned: a refusal, which a test that expects one reads from the error, and any other
// failure, which the test reports. A try that timed out may have reached the server, which then
// acted on it as on any connect. opts come after that timeout, so a natsgo.Timeout among them
// replaces it, and are applied anew at each try, on the goroutine that called AwaitConnectSeed, as
// natsgo.Connect applies each option once (nats.go v1.55.0 nats.go:1147-1153), so a test that
// counts what the server did per try can count and name the tries through an option of its own.
func AwaitConnectSeed(t testing.TB, uri, seed string, opts ...natsgo.Option) (*natsgo.Conn, error) {
	t.Helper()
	end := boundOf(t)
	opts = append([]natsgo.Option{natsgo.Timeout(natsgo.DefaultTimeout), endDial(end)}, opts...)
	dial := until(t, end, fmt.Sprintf("an answer of the NATS server at %s to a connect, a connection or a refusal rather than a timeout", uri), func() (dialAttempt, bool) {
		conn, err := ConnectSeed(t, uri, seed, opts...)
		return dialAttempt{conn: conn, err: err}, !timedOut(err)
	})
	return dial.conn, dial.err
}

// timedOut reports whether a connect ended on a timeout of its own: its dial ran past the dialer's
// timeout, or a read or write of its handshake past the deadline nats.go set on the socket. nats.go
// returns the socket's error as it is (createConn and processConnectInit, nats.go v1.55.0
// nats.go:2538-2546 and :2944-2968), and wrapped in ErrTLS for a TLS handshake (makeTLSConn,
// :2602).
func timedOut(err error) bool {
	var timeout net.Error
	return errors.As(err, &timeout) && timeout.Timeout()
}

// endDial is the dial of each connect a wait on a server's own fact makes (connectAs, which
// Connect and Cluster.AwaitReady call, awaitAuth, AwaitConnectSeed, and awaitSeed in callout.go):
// a dial with nats.go's default timeout, as nats.go's own dialer makes it (nats.go v1.55.0
// nats.go:2017-2020), whose connection carries end, the wait's end (testDeadline), as its
// deadline. nats.go runs a wss:// URL's TLS handshake on the
// dialled connection (createConn, wsInitHandshake and makeTLSConn: nats.go:2549-2550,
// ws.go:598-603, nats.go:2600-2601) before it sets its connect's own deadline (processConnectInit,
// nats.go:2944), so with no deadline from the dial a server that accepts and sends nothing would
// hold the connect, and the wait asking it, past end, to go test's timeout panic; with it the
// handshake ends at end, and the wait fails naming the connect. A dial begun later than nats.go's
// default timeout before end, the one more ask a wait makes once end has passed among them, carries
// that timeout from the dial instead, so that ask is still answered. The deadline bounds the
// connect alone: processConnectInit sets its own over it before its first read or write of a
// nats:// URL, and clears both before the connect returns (nats.go:2944-2945), and with
// NoReconnect, which each such connect sets, no later dial is made. Under -timeout 0, where a wait
// has no end, the connection carries no deadline.
//
// The dial and its deadline read the wall clock, as testDeadline does. The connection keeps the
// deadline its dial gave it, and the read deadline it carries now (deadlineConn), for a row to
// read.
func endDial(end waitEnd) natsgo.Option {
	return natsgo.SetCustomDialer(endDialer{end: end})
}

// endDialer is endDial's dialer.
type endDialer struct{ end waitEnd }

func (d endDialer) Dial(network, address string) (net.Conn, error) {
	conn, err := (&net.Dialer{Timeout: natsgo.DefaultTimeout}).Dial(network, address)
	if err != nil {
		return nil, err
	}
	dialed := &deadlineConn{Conn: conn, dialedAt: time.Now()}
	if !d.end.bounded {
		return dialed, nil
	}
	deadline := d.end.end
	if own := dialed.dialedAt.Add(natsgo.DefaultTimeout); own.After(deadline) {
		deadline = own
	}
	dialed.deadline = deadline
	if err := dialed.SetDeadline(deadline); err != nil {
		return nil, errors.Join(err, conn.Close())
	}
	return dialed, nil
}

// deadlineConn is a connection endDialer dialed. It keeps the moment its dial was made and the
// deadline the dial gave it, and the read deadline the connection carries now, which nats.go sets
// and clears through it (SetDeadline, SetReadDeadline): what a row reads of the deadline a
// connection a wait made is left with, as a value rather than through a read that would fail only
// once that deadline came. Everything else is the connection's own.
type deadlineConn struct {
	net.Conn
	dialedAt, deadline time.Time

	mu   sync.Mutex
	read time.Time
}

func (c *deadlineConn) SetDeadline(t time.Time) error {
	c.mu.Lock()
	c.read = t
	c.mu.Unlock()
	return c.Conn.SetDeadline(t)
}

func (c *deadlineConn) SetReadDeadline(t time.Time) error {
	c.mu.Lock()
	c.read = t
	c.mu.Unlock()
	return c.Conn.SetReadDeadline(t)
}

// readDeadline is the read deadline c carries now, on the wall clock, or the zero time for none.
func (c *deadlineConn) readDeadline() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.read
}

// dialAttempt is one dial of Connect's wait, so the failure of a wait that ran out prints the
// server's answer to its last dial rather than a nil connection.
type dialAttempt struct {
	conn *natsgo.Conn
	err  error
}

func (a dialAttempt) String() string {
	if a.err == nil {
		return "connected"
	}
	return a.err.Error()
}

// Connect waits for a test NATS server to accept a real connection and JetStream to answer an
// operation before returning it. The relay accepts a connection before the server behind it has
// finished its protocol handshake, and NATS can complete that handshake while JetStream is still
// starting; a KV test needs both readiness boundaries. Each dial's own budget is nats.go's
// default, its connection carries the wait's end until the connect returns (endDial), and a dial
// that fails is made again until that end (until, testDeadline). Each account info is bounded by
// readWait and sent again when it runs out (waitForJetStream): only the leader of a cluster's meta
// group answers one, so a member asked while that group has no leader answers nothing
// (nats-server v2.15.1, jsAccountInfoRequest).
// opts follow the wait's dial options and can supply a credential (SeedOption).
func Connect(t testing.TB, uri string, opts ...natsgo.Option) *natsgo.Conn {
	t.Helper()
	return connectAs(t, uri, "", opts...)
}

// connectAs is Connect as the nkey user whose seed is seed, or with no credential when seed is "",
// with opts after the wait's dial options and the credential.
func connectAs(t testing.TB, uri, seed string, opts ...natsgo.Option) *natsgo.Conn {
	t.Helper()
	end := boundOf(t)
	options := slices.Concat([]natsgo.Option{natsgo.NoReconnect(), endDial(end)}, seedOptions(t, seed), opts)
	dial := until(t, end, fmt.Sprintf("a connection to the NATS server at %s", uri), func() (dialAttempt, bool) {
		conn, err := natsgo.Connect(uri, options...)
		return dialAttempt{conn: conn, err: err}, err == nil
	})
	conn := dial.conn
	returned := false
	defer func() {
		if !returned {
			conn.Close()
		}
	}()
	AwaitJetStream(t, conn)
	returned = true
	return conn
}

// AwaitJetStream returns once JetStream answers an account info on conn, the readiness Connect
// waits for: a relay, or a server whose JetStream is still starting, can complete the handshake
// before JetStream answers, and only the leader of a cluster's meta group answers an account info,
// so a member asked while that group has no leader answers nothing. Each probe is bounded by
// readWait and every failed one is sent again (waitForJetStream), until the end of a wait on a
// server's own fact (until, testDeadline): an account info nats.go reads as no responders
// (nats.ErrJetStreamNotEnabled, for a subscription not yet routed) is sent again as well. conn may
// be any connection, a bus client's among them.
func AwaitJetStream(t testing.TB, conn *natsgo.Conn) {
	t.Helper()
	js, err := conn.JetStream(natsgo.MaxWait(readWait))
	if err != nil {
		t.Fatalf("open JetStream on the connection to %s: %v", conn.ConnectedUrlRedacted(), err)
	}
	waitForJetStream(t, func() error {
		_, err := js.AccountInfo()
		return err
	})
}

// RequestTimeout is the option every JetStream client a test makes takes
// (jetstream.New(conn, testnats.RequestTimeout(t))). nats.go bounds a request whose context has no
// deadline by its own DefaultTimeout, five seconds on the wall clock, and a test's request often
// has none: context.Background, t.Context, or a context of a clocktest.Fake, which reports no
// deadline. So a server that answers late on a loaded machine would fail the test with "context
// deadline exceeded". With this option such a request waits as long as one of a MaxWait context.
func RequestTimeout(t testing.TB) jetstream.JetStreamOpt {
	return jetstream.WithDefaultTimeout(left(t))
}

// MaxWait is the option every legacy JetStream context a test makes takes
// (conn.JetStream(testnats.MaxWait(t))). nats.go's legacy context bounds each request made without
// a nats.Context option, a KeyValue operation's among them, by its own wait, five seconds on the
// wall clock unless natsgo.MaxWait sets another, and a test's requests rarely carry that option.
// So a server that answers late on a loaded machine would fail the test with "context deadline
// exceeded". With this option such a request waits as long as left says: until testDeadline, the
// end of every wait of this package on a server's own fact, 30 s before the test binary's deadline
// or halfway to it with less than a minute left, and with no deadline (-timeout 0) for no span a
// test can reach, so a late answer costs the test time and not its result. The span is measured
// once, when the option is made, and nats.go gives every request of the context that same span: a
// request a test sends long after it made the context can wait past testDeadline by that much, and
// is then still ended by the binary's own -timeout. The same wait is the default expiry of a pull
// subscription's Fetch and the time a KV watcher waits for its initial values, so neither ends
// early either. A wait that sends a request again when it draws no answer bounds each send by
// readWait instead (Connect, awaitInfo, awaitStreamOn): with this option a send the server never
// answers would hold that wait until its end. openKeyValue's open of a KV handle runs on the
// JetStream context the handle keeps, one with this option, so it bounds by readWait its wait for
// each open's answer instead.
func MaxWait(t testing.TB) natsgo.JSOpt {
	return natsgo.MaxWait(left(t))
}

// Context is the context a test's call to nats.go takes, a flush's among them
// (conn.FlushWithContext(testnats.Context(t))): one whose deadline is testDeadline, the end
// MaxWait's requests wait to, when the binary has a deadline, cancelled when t ends. Under
// -timeout 0 there is no such deadline, and nats.go refuses a flush whose context reports none
// (nats.ErrNoDeadlineContext), so the flush would fail correct code there. So it is that context
// as clock.WithShownDeadline shows it, the workaround bus's flushes on a fake clock take too: with
// no deadline, under one the farthest a time.Duration reaches, so nats.go is shown a deadline, as it
// requires, and the deadline bounds nothing a test can reach, so the call waits for its answer as
// every wait under -timeout 0 does.
func Context(t testing.TB) context.Context {
	var ctx context.Context
	var cancel context.CancelFunc
	if end := boundOf(t); end.bounded {
		ctx, cancel = context.WithDeadline(context.Background(), end.end)
	} else {
		ctx, cancel = context.WithCancel(context.Background())
	}
	shown, release := clock.WithShownDeadline(ctx)
	t.Cleanup(func() {
		release()
		cancel()
	})
	return shown
}

// waitForJetStream retries a real JetStream operation until the end of a wait on a server's own
// fact (until, testDeadline), rather than trusting a successful core-NATS connect.
func waitForJetStream(t testing.TB, check func() error) {
	t.Helper()
	untilErr(t, boundOf(t), "JetStream to answer an operation", func() (error, bool) {
		err := check()
		return err, err == nil
	})
}

// nats-server answers a stream create it could not make a file store for with streamStoreFailed,
// under the stream-create error code; RecreateKeyValue retries that answer.
const (
	streamStoreFailed     = "error creating store for stream"
	streamCreateErrorCode = natsgo.ErrorCode(10049)
)

// RecreateKeyValue creates the KV bucket config names in place of one the test has just deleted,
// and returns it.
//
// nats-server before 2.15.3 answers a stream delete before it is done with the account's
// directories: a goroutine of its own then removes the account's streams directory, which it can
// only do once that directory is empty, so only when the deleted stream was the account's last
// (stream.go, stop, v2.10 through v2.15.1). A create that arrives before that goroutine has run
// can lose the directory between making it and making its stream's own inside it: the server logs
// "could not create storage directory - mkdir .../streams/<stream>: no such file or directory" and
// answers the create "error creating store for stream". No API says when the goroutine has run, so
// the create is retried on exactly that answer; any other error fails the test at once. From 2.15.3
// stop removes no account directory (v2.15.4 stream.go:9005-9011), so on the 2.15.4 the module
// links, and that CI and the Bazel services run, the retry never fires; it stays for an older
// server the pool is given (LEGION_TEST_NATS_URLS), which the pool does not refuse.
func RecreateKeyValue(t testing.TB, js natsgo.JetStreamContext, config *natsgo.KeyValueConfig) natsgo.KeyValue {
	t.Helper()
	var kv natsgo.KeyValue
	err := retryStreamStoreFailure(t, func() error {
		var err error
		kv, err = js.CreateKeyValue(config)
		return err
	})
	if err != nil {
		t.Fatalf("recreate KV bucket %s: %v", config.Bucket, err)
	}
	return kv
}

// retryStreamStoreFailure runs create again while it fails with the server's stream store
// failure, until the end of a wait on a server's own fact (until, testDeadline), and returns its
// first other answer.
func retryStreamStoreFailure(t testing.TB, create func() error) error {
	t.Helper()
	return until(t, boundOf(t), "a stream create the NATS server answers with other than its stream store failure", func() (error, bool) {
		err := create()
		var apiErr *natsgo.APIError
		storeFailed := errors.As(err, &apiErr) && apiErr.ErrorCode == streamCreateErrorCode && apiErr.Description == streamStoreFailed
		return err, !storeFailed
	})
}
