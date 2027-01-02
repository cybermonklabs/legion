//go:build unix

package testnats

import (
	"bytes"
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

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
)

const Image = "docker.io/library/nats:2.15.4@sha256:a12897667ebef56d372cf2d3cc18bdea3491c1af362e641e28668f71e83fe23d"

const HubImage = "ghcr.io/cybermonklabs/legion/ci:nats-hub-sha-19b8b24d8406cd015eec9dcdcb704413f36a697a@sha256:7e3a276a9d3d997b5080f2e226230405fb3293441b00a768bb0b43cbdb3421eb"

const LegacyImage = "docker.io/library/nats:2.10@sha256:5498ba57b9471840be3d15b033a4eec554d1c02fa6c2cc0ca2d888637f6c6e2f"

var Images = []struct{ Name, Ref string }{{"scratch", Image}, {"hub", HubImage}}

type ownServer struct {
	once sync.Once
	uri  string
}

var own = struct {
	sync.Mutex
	servers map[string]*ownServer
}{servers: map[string]*ownServer{}}

const ownUser = "testnats"

var ownConfig = fmt.Sprintf("authorization { user: %q, password: %q }\n", ownUser, ownUser)

func init() {
	for _, name := range []string{seedVariable, "NATS_NKEY_SEED_FILE"} {
		if err := os.Unsetenv(name); err != nil {
			panic(fmt.Sprintf("testnats: clear %s from the environment: %v", name, err))
		}
	}
}

// URL returns the address, with its user and password, of a NATS server with JetStream that only t
// uses. A second call by one test returns the same address, and a subtest that calls it has a
// server of its own. The server stops when t ends, so an address that a test keeps answers no
// later test.
func URL(t testing.TB) string {
	t.Helper()
	name := t.Name()
	own.Lock()
	server, held := own.servers[name]
	if !held {
		server = &ownServer{}
		own.servers[name] = server
	}
	own.Unlock()
	if !held {
		t.Cleanup(func() {
			own.Lock()
			defer own.Unlock()
			delete(own.servers, name)
		})
	}
	server.once.Do(func() {
		_, address := StartConfig(t, ownConfig, []string{"-js"}, false)
		server.uri = fmt.Sprintf("nats://%s:%s@%s", ownUser, ownUser, strings.TrimPrefix(address, "nats://"))
	})
	if server.uri == "" {
		t.Fatalf("testnats: an earlier call by %s failed to start its NATS server", name)
	}
	return server.uri
}

type unboundTB struct {
	testing.TB
	cleanups   []func()
	failed     bool
	afterTests bool
	report     io.Writer
}

func (s *unboundTB) Cleanup(clean func()) { s.cleanups = append(s.cleanups, clean) }

func (s *unboundTB) Errorf(format string, args ...any) {
	s.failed = true
	report := s.report
	if report == nil {
		report = os.Stderr
	}
	fmt.Fprintf(report, format+"\n", args...)
}

func (s *unboundTB) Deadline() (time.Time, bool) {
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

func (s *unboundTB) run() {
	for i := len(s.cleanups) - 1; i >= 0; i-- {
		s.cleanups[i]()
	}
}

func (s *unboundTB) runAfterTests() {
	s.afterTests = true
	s.run()
}

var serverIDs atomic.Uint64

type Server struct {
	id string

	dir                string
	store              string
	configPath         string
	args               []string
	log                *logCapture
	relay              *relay
	url                string
	host               string
	keepMonitorHost    bool
	keepShortFirstPing bool
	probeRoutes        bool
	name               string

	mu        sync.Mutex
	srv       *natsserver.Server
	stopping  *serverStop
	jetStream bool
	monitor   string
	started   time.Time
	routing   routeOptions
}

type shutdownServer interface {
	Shutdown()
	LameDuckShutdown()
	WaitForShutdown()
}

// ObserveLoginFailures records the test relay close and broker auth timeout boundaries.
func (s *Server) ObserveLoginFailures(observe func(peer, phase string)) {
	s.relay.loginObserver.Store(&observe)
	s.log.loginObserver.Store(&observe)
	if srv := s.natsServer(); srv != nil {
		srv.SetLoggerV2(s.log, true, false, false)
	}
}

func (s *Server) URL() string { return s.url }

func (s *Server) Name() string { return s.name }

func (s *Server) StoreDir() string { return s.store }

func (s *Server) MonitorURL() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.monitor
}

func (s *Server) Connz() (*natsserver.Connz, error) {
	srv := s.natsServer()
	if srv == nil {
		return nil, errors.New("the NATS server is stopped")
	}
	return srv.Connz(&natsserver.ConnzOptions{Username: true})
}

// Stop shuts the server down and keeps its store and URL for Start. A repeated stop joins any
// unfinished shutdown. A shutdown unfinished when every wait for a fact gives up fails t.
func (s *Server) Stop(t testing.TB) {
	t.Helper()
	s.stop(t)
}

func (s *Server) stop(t testing.TB) bool {
	t.Helper()
	return stopBeforeGivingUp(t, []*Server{s})
}

func stopInCleanup(t testing.TB, servers []*Server) bool {
	t.Helper()
	return stopCleanup(t, servers, false)
}

func stopClusterInCleanup(t testing.TB, servers []*Server) bool {
	t.Helper()
	running := slices.DeleteFunc(slices.Clone(servers), func(server *Server) bool {
		return server.abandonedLaunch() != nil
	})
	stopped := stopCleanup(t, running, true)
	return stopped && !slices.ContainsFunc(servers, func(server *Server) bool {
		stop := server.abandonedLaunch()
		return stop != nil && !stop.ended()
	})
}

func stopCleanup(t testing.TB, servers []*Server, live bool) bool {
	t.Helper()
	if _, unbound := t.(*unboundTB); unbound {
		return stopBeforeGivingUp(t, servers)
	}
	end, description, bounded := testwait.BeforeDeadline(t)
	return stopInTurn(t, servers, end, bounded, "at "+description, live)
}

func stopBeforeGivingUp(t testing.TB, servers []*Server) bool {
	t.Helper()
	end, bounded := testwait.GiveUpAt(t)
	return stopInTurn(t, servers, end, bounded, "when every wait for a fact gives up", false)
}

type serverStop struct {
	server *Server
	srv    shutdownServer
	began  time.Time
	shut   chan struct{}
	down   chan struct{}
	took   time.Duration

	abandoned      bool
	launchEnd      waitEnd
	releaseClaimed atomic.Bool
}

func newServerStop(server *Server, srv shutdownServer) *serverStop {
	return &serverStop{server: server, srv: srv, shut: make(chan struct{}), down: make(chan struct{})}
}

func (s *serverStop) begin(shutdown func(shutdownServer)) {
	s.began = time.Now()
	go func() {
		shutdown(s.srv)
		s.srv.WaitForShutdown()
		took := time.Since(s.began)
		close(s.shut)
		awaitConsumerSaves(took)
		s.took = time.Since(s.began)
		close(s.down)
	}()
}

func (s *serverStop) ended() bool {
	select {
	case <-s.down:
		return true
	default:
		return false
	}
}

func (s *serverStop) endedBy(end time.Time, bounded bool) bool {
	var expired <-chan time.Time
	if bounded {
		timer := time.NewTimer(time.Until(end))
		defer timer.Stop()
		expired = timer.C
	}
	return s.join(expired)
}

func (s *serverStop) join(expired <-chan time.Time) bool {
	select {
	case <-s.down:
		return true
	case <-expired:
		return s.ended()
	}
}

func (s *serverStop) late() string {
	what := "had not shut down"
	select {
	case <-s.shut:
		what = "had shut down but still saved a consumer's state"
	default:
	}
	return fmt.Sprintf("the NATS server %s (store %s) %s %s after its stop began",
		s.server.label(), s.server.store, what, time.Since(s.began).Round(time.Millisecond))
}

func stopInTurn(t testing.TB, servers []*Server, end time.Time, bounded bool, cutoff string, live bool) bool {
	t.Helper()
	pending := slices.DeleteFunc(slices.Clone(servers), (*Server).down)
	if len(pending) == 0 {
		return true
	}
	var expired <-chan time.Time
	if bounded {
		timer := time.NewTimer(time.Until(end))
		defer timer.Stop()
		expired = timer.C
	}
	var stopped []*serverStop
	for len(pending) > 0 {
		var i int
		var handles []*natsserver.Server
		if live {
			observation, unresolved := awaitClusterStop(pending, end, bounded, expired)
			if len(unresolved) > 0 {
				late := reportLate(t, nil, stopped, pending, cutoff)
				if late {
					t.Errorf("the NATS cluster's live stream dependencies were unresolved %s: %s", cutoff, strings.Join(unresolved, "; "))
				}
				return !late
			}
			i, handles = observation.next, observation.handles
		} else {
			order := make(chan int, 1)
			go func(servers []*Server) { order <- nextToStop(servers) }(slices.Clone(pending))
			select {
			case i = <-order:
			case <-expired:
				return !reportLate(t, nil, stopped, pending, cutoff)
			}
		}
		var observed *natsserver.Server
		if live {
			observed = handles[i]
		}
		stop, admission := pending[i].admitStop(observed, live, end, bounded)
		switch admission {
		case stopChanged:
			continue
		case stopRefused:
			return !reportLate(t, nil, stopped, pending, cutoff)
		}
		pending = slices.Delete(pending, i, i+1)
		if admission == stopAbsent {
			continue
		}
		if !stop.endedBy(end, bounded) {
			return !reportLate(t, stop, stopped, pending, cutoff)
		}
		stopped = append(stopped, stop)
	}
	return true
}

func nextToStop(servers []*Server) int {
	if len(servers) == 1 {
		return 0
	}
	type stream struct{ account, name string }
	leaders := map[stream]int{}
	behind := map[stream]bool{}
	led := make([]int, len(servers))
	for i, server := range servers {
		srv := server.natsServer()
		if srv == nil {
			return i
		}
		info, err := srv.Jsz(&natsserver.JSzOptions{Accounts: true, Streams: true})
		if err != nil {
			continue
		}
		for _, account := range info.AccountDetails {
			for _, detail := range account.Streams {
				key := stream{account.Id, detail.Name}
				switch {
				case srv.JetStreamIsStreamLeader(account.Id, detail.Name):
					leaders[key] = i
					led[i]++
				case !srv.JetStreamIsStreamCurrent(account.Id, detail.Name):
					behind[key] = true
				}
			}
		}
	}
	waitedOn := make([]int, len(servers))
	for key, i := range leaders {
		if behind[key] {
			waitedOn[i]++
		}
	}
	next := 0
	for i := range servers {
		if cmp.Or(cmp.Compare(waitedOn[i], waitedOn[next]), cmp.Compare(led[i], led[next])) < 0 {
			next = i
		}
	}
	return next
}

type clusterStopDependency struct {
	member, leader  int
	account, stream string
}

type clusterStopObservation struct {
	handles      []*natsserver.Server
	dependencies []clusterStopDependency
	unknown      []string
	next         int
}

func awaitClusterStop(servers []*Server, end time.Time, bounded bool, expired <-chan time.Time) (clusterStopObservation, []string) {
	var observation clusterStopObservation
	for {
		if bounded && !time.Now().Before(end) {
			return observation, observation.unresolved(servers, "")
		}
		reading, began := make(chan clusterStopObservation, 1), time.Now()
		go func(servers []*Server) { reading <- observeClusterStop(servers) }(slices.Clone(servers))
		select {
		case observation = <-reading:
		case <-expired:
			return observation, observation.unresolved(servers, fmt.Sprintf("the read of the members' streams that began %s earlier had not returned",
				time.Since(began).Round(time.Millisecond)))
		}
		if len(observation.dependencies) == 0 && len(observation.unknown) == 0 {
			return observation, nil
		}
		poll := time.NewTimer(testwait.Poll)
		select {
		case <-poll.C:
		case <-expired:
			poll.Stop()
			return observation, observation.unresolved(servers, "")
		}
	}
}

func (o clusterStopObservation) unresolved(servers []*Server, blocked string) []string {
	var unresolved []string
	if o.handles == nil && blocked == "" {
		unresolved = append(unresolved, "no read of the members' streams had begun")
	}
	for _, dependency := range o.dependencies {
		unresolved = append(unresolved, fmt.Sprintf("at the last completed read, %s was not current on account %q stream %q, whose leader %s still ran",
			servers[dependency.member].label(), dependency.account, dependency.stream, servers[dependency.leader].label()))
	}
	for _, unknown := range o.unknown {
		unresolved = append(unresolved, "at the last completed read, "+unknown)
	}
	if blocked != "" {
		unresolved = append(unresolved, blocked)
	}
	return unresolved
}

func observeClusterStop(servers []*Server) clusterStopObservation {
	type stream struct{ account, name string }
	observation := clusterStopObservation{handles: make([]*natsserver.Server, len(servers))}
	var streams []stream
	hosts := map[stream][]int{}
	leaders := map[stream][]int{}
	replicated := map[stream]bool{}
	led := make([]int, len(servers))
	for i, server := range servers {
		srv := server.natsServer()
		observation.handles[i] = srv
		if srv == nil {
			continue
		}
		info, err := srv.Jsz(&natsserver.JSzOptions{Accounts: true, Streams: true, Config: true, Limit: -1})
		if err != nil {
			observation.unknown = append(observation.unknown, fmt.Sprintf("the streams of %s were not read: %v", server.label(), err))
			continue
		}
		if info == nil || info.Disabled {
			observation.unknown = append(observation.unknown, fmt.Sprintf("the JetStream inventory of %s was unavailable", server.label()))
			continue
		}
		if len(info.AccountDetails) != info.Total {
			observation.unknown = append(observation.unknown, fmt.Sprintf("the accounts of %s were incomplete: %d listed of %d", server.label(), len(info.AccountDetails), info.Total))
		}
		listed := 0
		for _, account := range info.AccountDetails {
			for _, detail := range account.Streams {
				listed++
				if detail.Config == nil {
					observation.unknown = append(observation.unknown, fmt.Sprintf("the replication of %s account %q stream %q was unknown", server.label(), account.Id, detail.Name))
					continue
				}
				key := stream{account.Id, detail.Name}
				if _, seen := hosts[key]; !seen {
					streams = append(streams, key)
				}
				hosts[key] = append(hosts[key], i)
				if detail.Config.Replicas > 1 {
					replicated[key] = true
				}
				if srv.JetStreamIsStreamLeader(account.Id, detail.Name) {
					leaders[key] = append(leaders[key], i)
					led[i]++
				}
			}
		}
		if listed != info.Streams {
			observation.unknown = append(observation.unknown, fmt.Sprintf("the streams of %s changed while they were read: %d listed of %d", server.label(), listed, info.Streams))
		}
	}
	for _, key := range streams {
		if !replicated[key] || len(leaders[key]) == 0 {
			continue
		}
		if len(leaders[key]) > 1 {
			labels := make([]string, len(leaders[key]))
			for j, i := range leaders[key] {
				labels[j] = servers[i].label()
			}
			observation.unknown = append(observation.unknown, fmt.Sprintf("account %q stream %q had more than one leader: %s", key.account, key.name, strings.Join(labels, ", ")))
			continue
		}
		for _, i := range hosts[key] {
			if !observation.handles[i].JetStreamIsStreamCurrent(key.account, key.name) {
				observation.dependencies = append(observation.dependencies, clusterStopDependency{
					member: i, leader: leaders[key][0], account: key.account, stream: key.name,
				})
			}
		}
	}
	for i, server := range servers {
		if server.natsServer() != observation.handles[i] {
			observation.unknown = append(observation.unknown, fmt.Sprintf("%s was stopped or started while its streams were read", server.label()))
		}
	}
	observation.next = slices.Index(observation.handles, nil)
	if observation.next < 0 {
		observation.next = 0
		for i := range servers {
			if led[i] < led[observation.next] {
				observation.next = i
			}
		}
	}
	return observation
}

func reportLate(t testing.TB, current *serverStop, stopped []*serverStop, unbegun []*Server, cutoff string) bool {
	t.Helper()
	var waiting, earlier []string
	for _, server := range unbegun {
		running := server.running()
		if server.beginShutdown(false) == nil {
			continue
		}
		named := fmt.Sprintf("%s (store %s)", server.label(), server.store)
		if running {
			waiting = append(waiting, named)
		} else {
			earlier = append(earlier, named)
		}
	}
	if current != nil && current.ended() {
		stopped = append(stopped, current)
		current = nil
	}
	if current == nil && len(waiting) == 0 && len(earlier) == 0 {
		return false
	}
	others := ""
	if len(stopped) > 0 {
		names := make([]string, len(stopped))
		for i, stop := range stopped {
			names[i] = fmt.Sprintf("%s in %s", stop.server.label(), stop.took.Round(time.Millisecond))
		}
		others = "; of the others of its stop, these shut down: " + strings.Join(names, ", ")
	}
	if current == nil {
		late, subject, verb := waiting, "the NATS server", "had not begun its stop"
		if len(waiting) == 0 {
			late, earlier, verb = earlier, nil, "had not finished an earlier stop"
		} else if len(waiting) > 1 {
			verb = "had not begun their stop"
		}
		if len(late) > 1 {
			subject = "the NATS servers"
		}
		if len(earlier) > 0 {
			others += "; these had not finished an earlier stop: " + strings.Join(earlier, ", ")
		}
		t.Errorf("%s %s %s %s%s", subject, strings.Join(late, ", "), verb, cutoff, others)
		return true
	}
	if len(waiting) > 0 {
		others += "; these had not begun their stop: " + strings.Join(waiting, ", ")
	}
	if len(earlier) > 0 {
		others += "; these had not finished an earlier stop: " + strings.Join(earlier, ", ")
	}
	t.Errorf("%s, %s%s", current.late(), cutoff, others)
	return true
}

func (s *Server) label() string {
	if s.name != "" {
		return s.name + " at " + s.url
	}
	return s.url
}

func (s *Server) down() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.srv == nil && s.unfinishedLocked() == nil
}

func (s *Server) abandonedLaunch() *serverStop {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.stopping != nil && s.stopping.abandoned {
		return s.stopping
	}
	return nil
}

func (s *Server) unfinishedLocked() *serverStop {
	if s.srv != nil || s.stopping == nil || s.stopping.ended() {
		return nil
	}
	return s.stopping
}

func (s *Server) beginShutdown(lameDuck bool) *serverStop {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.beginOrJoinLocked(lameDuck)
}

func (s *Server) beginOrJoinLocked(lameDuck bool) *serverStop {
	if s.srv == nil {
		return s.unfinishedLocked()
	}
	s.srv = nil
	s.monitor = ""
	if lameDuck {
		s.stopping.begin(shutdownServer.LameDuckShutdown)
	} else {
		s.stopping.begin(shutdownServer.Shutdown)
	}
	return s.stopping
}

type stopAdmission uint8

const (
	stopAdmitted stopAdmission = iota
	stopChanged
	stopAbsent
	stopRefused
)

func (s *Server) admitStop(observed *natsserver.Server, live bool, end time.Time, bounded bool) (*serverStop, stopAdmission) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if bounded && !time.Now().Before(end) {
		return nil, stopRefused
	}
	if live && s.srv != observed {
		return nil, stopChanged
	}
	stop := s.beginOrJoinLocked(false)
	if stop == nil {
		return nil, stopAbsent
	}
	return stop, stopAdmitted
}

// LameDuck shuts the server down over its lame-duck window and keeps its store and URL for Start.
// A stop already in progress is joined rather than started again. A stop still not down when every wait
// for a fact gives up is an error.
func (s *Server) LameDuck() error {
	stop := s.beginShutdown(true)
	if stop == nil {
		return nil
	}
	if end, bounded := testwait.MainGiveUpAt(); !stop.endedBy(end, bounded) {
		return fmt.Errorf("%s, when every wait for a fact gives up", stop.late())
	}
	return nil
}

// Start runs the server again on its store and configuration, at the same URL. It fails t if the
// previous instance's shutdown is unfinished. A start that gives up is shut down only once nats-server's
// Start has returned, because one that still runs goes on past a Shutdown and makes the store again.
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

func (s *Server) Terminate(t testing.TB) {
	t.Helper()
	s.stop(t)
	s.relay.Close(t)
}

func (s *Server) Freeze(t testing.TB) func() {
	t.Helper()
	return s.relay.freeze()
}

func (s *Server) FreezeReplies(t testing.TB) func() {
	t.Helper()
	return s.relay.freezeReplies()
}

func (s *Server) StoredOn(t testing.TB, ctx context.Context, stream, subject string) uint64 {
	t.Helper()
	stored, err := s.storedOn(t, ctx, stream, subject)
	if err != nil {
		t.Fatalf("read what stream %s holds on %s in the NATS server itself: %v", stream, subject, err)
	}
	return stored
}

func (s *Server) StoredOnInWait(t testing.TB, ctx context.Context, stream, subject string) (uint64, error) {
	t.Helper()
	stored, err := s.storedOn(t, ctx, stream, subject)
	if err != nil && !testwait.PastGiveUp(ctx) {
		t.Fatalf("read what stream %s holds on %s in the NATS server itself: %v", stream, subject, err)
	}
	return stored, err
}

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
	opts, err := serverOptions(pending, s.args, s.store, s.host, startSettings{
		keepMonitorHost: s.keepMonitorHost, keepShortFirstPing: s.keepShortFirstPing, probeRoutes: s.probeRoutes,
	})
	if err != nil {
		return err
	}
	opts.ConfigFile = s.configPath
	opts.JetStream = jetStream
	if err := s.reloadHeld(t, srv, opts, boundOf(t)); err != nil {
		return err
	}
	s.mu.Lock()
	s.routing = routeOptionsOf(opts)
	s.mu.Unlock()
	if err := os.Rename(pending, s.configPath); err != nil {
		t.Fatalf("keep the configuration the server took: %v", err)
	}
	return nil
}

func (s *Server) reloadHeld(t testing.TB, srv *natsserver.Server, opts *natsserver.Options, end waitEnd) error {
	t.Helper()
	locked := false
	defer func() {
		if locked {
			flagsMu.Unlock()
		}
	}()
	for {
		release, err := s.relay.hold(t, end)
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

// Restart stops the server and starts it with config on the same store and URL. An unfinished
// shutdown fails t without replacing config or launching another instance.
func (s *Server) Restart(t testing.TB, config string) {
	t.Helper()
	s.whileStopped(t, func() {
		if err := os.WriteFile(s.configPath, []byte(config), 0o600); err != nil {
			t.Fatalf("write the new configuration: %v", err)
		}
	})
}

func (s *Server) whileStopped(t testing.TB, change func()) bool {
	t.Helper()
	if !s.stop(t) {
		return false
	}
	change()
	s.Start(t)
	return true
}

func (s *Server) Log() string { return s.log.String() }

// CutStream stops the server, cuts stream's first block to keep's size, removes its index, starts the
// server again and waits until the server lists each named client that it had. A member of a cluster
// must have no named client, which could connect to another member. An unfinished shutdown fails t
// without calling keep or changing files, and returns zero for both sizes.
func (s *Server) CutStream(t testing.TB, stream string, keep func(size int64) int64) (before, after int64) {
	t.Helper()
	s.awaitConsumersStored(t, stream)
	s.restartForNamedClients(t, func() {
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
	})
	return before, after
}

// FlipStored restarts s with one byte of each body changed in the stream's first message block on s's
// own disk, so that s can read none of them, or, the second time, with each whole again. It waits for
// s's named clients as CutStream does. An unfinished shutdown fails t without changing files.
func (s *Server) FlipStored(t testing.TB, stream string, bodies ...[]byte) {
	t.Helper()
	s.restartForNamedClients(t, func() {
		path := filepath.Join(s.store, "jetstream", "$G", "streams", stream, "msgs", "1.blk")
		block, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("read the stream's first message block: %v", err)
		}
		for _, body := range bodies {
			at := bytes.Index(block, body[1:])
			if at < 1 {
				t.Fatalf("the stream's first message block holds no %s", body)
			}
			block[at-1] ^= 0xff
		}
		if err := os.WriteFile(path, block, 0o640); err != nil {
			t.Fatalf("write the stream's first message block: %v", err)
		}
	})
}

func (s *Server) restartForNamedClients(t testing.TB, change func()) {
	t.Helper()
	var connected map[string]int
	if s.running() {
		connected = s.namedClients(t)
	}
	if !s.whileStopped(t, change) {
		return
	}
	// A request that a client sends before it reads that its connection closed is lost with that connection.
	until(t, boundOf(t), fmt.Sprintf("the clients %v to connect again after the server at %s restarted", connected, s.url), func() (map[string]int, bool) {
		again := s.namedClients(t)
		for name, count := range connected {
			if again[name] < count {
				return again, false
			}
		}
		return again, true
	})
}

func (s *Server) namedClients(t testing.TB) map[string]int {
	t.Helper()
	connz, err := s.Connz()
	if err != nil {
		t.Fatalf("list the clients of the NATS server at %s: %v", s.url, err)
	}
	clients := map[string]int{}
	for _, client := range connz.Conns {
		// A client with no name, such as Connect makes, never reconnects.
		if client.Name != "" {
			clients[client.Name]++
		}
	}
	return clients
}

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

func (s *Server) natsServer() *natsserver.Server {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.srv
}

func (s *Server) runningSince() (*natsserver.Server, time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.srv, s.started
}

func (s *Server) routeOptions() routeOptions {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.routing
}

type routeOptions struct {
	compression       string
	shortFirstPingOff bool
}

func routeOptionsOf(opts *natsserver.Options) routeOptions {
	compression := opts.Cluster.Compression.Mode
	if compression == "" {
		compression = natsserver.CompressionAccept
	}
	return routeOptions{compression: compression, shortFirstPingOff: opts.DisableShortFirstPing}
}

func (s *Server) running() bool { return s.natsServer() != nil }

const hostOnlyConfig = "host: 127.0.0.1\n"

func start(t testing.TB, config string, serverArgs []string) *Server {
	t.Helper()
	return startIn(t, "", config, serverArgs)
}

func startIn(t testing.TB, parent, config string, serverArgs []string, options ...startSettings) *Server {
	t.Helper()
	server := newServerIn(t, parent, config, serverArgs, options...)
	server.launch(t).write(t, server.id)
	return server
}

func newServerIn(t testing.TB, parent, config string, serverArgs []string, options ...startSettings) *Server {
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
		dir:                dir,
		store:              filepath.Join(dir, "store"),
		configPath:         filepath.Join(dir, "nats.conf"),
		args:               serverArgs,
		log:                &logCapture{},
		url:                "nats://" + address,
		host:               listener.Addr().(*net.TCPAddr).IP.String(),
		keepMonitorHost:    settings.keepMonitorHost,
		keepShortFirstPing: settings.keepShortFirstPing,
		probeRoutes:        settings.probeRoutes,
	}
	if observing() {
		server.id = fmt.Sprintf("nats-%d", serverIDs.Add(1))
	}
	server.relay = newRelay(tcpListener, server.address, true, settings.announce)
	registerServer(server)
	t.Cleanup(func() {
		if stop := server.abandonedLaunch(); stop != nil {
			stop.releaseAbandoned(t)
			return
		}
		unregisterServer(server)
		stopped := stopInCleanup(t, []*Server{server})
		server.relay.Close(t)
		if stopped {
			if err := os.RemoveAll(dir); err != nil {
				t.Errorf("remove the test NATS server's directory: %v", err)
			}
		}
	})
	if err := os.WriteFile(server.configPath, []byte(config), 0o600); err != nil {
		t.Fatalf("write the server's configuration: %v", err)
	}
	return server
}

const unbounded = time.Duration(math.MaxInt64)

func testDeadline(t testing.TB) (deadline time.Time, bounded bool) {
	timed, ok := t.(interface{ Deadline() (time.Time, bool) })
	if !ok {
		return time.Time{}, false
	}
	if deadline, bounded = timed.Deadline(); !bounded {
		return time.Time{}, false
	}
	remaining := max(time.Until(deadline), 0)
	return deadline.Add(-min(testwait.Margin(), remaining/2)), true
}

type waitEnd struct {
	end     time.Time
	bounded bool
}

func boundOf(t testing.TB) waitEnd {
	end, bounded := testDeadline(t)
	return waitEnd{end: end, bounded: bounded}
}

func (b waitEnd) left() time.Duration {
	if !b.bounded {
		return unbounded
	}
	return max(time.Until(b.end), time.Millisecond)
}

func (b waitEnd) requestWait(most time.Duration) (time.Duration, bool) {
	if !b.bounded {
		return most, true
	}
	left := time.Until(b.end)
	return min(most, left), left > 0
}

func (b waitEnd) String() string { return b.end.Format(time.RFC3339Nano) }

func left(t testing.TB) time.Duration { return boundOf(t).left() }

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

func untilErr(t testing.TB, end waitEnd, what string, read func() (error, bool)) {
	t.Helper()
	until(t, end, what, func() (errReading, bool) {
		err, holds := read()
		return errReading{err}, holds
	})
}

type errReading struct{ err error }

func (r errReading) String() string { return fmt.Sprintf("%+v", r.err) }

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
	select {
	case value := <-ch:
		return value
	default:
	}
	end.gaveUp(t, what, "")
	var zero T
	return zero
}

func (b waitEnd) gaveUp(t testing.TB, what, reading string) {
	t.Helper()
	t.Fatalf("%s", b.announceGiveUp(t, what, reading))
}

func (b waitEnd) announceGiveUp(t testing.TB, what, reading string) string {
	text := fmt.Sprintf("testnats: %s: gave up waiting for %s at %s, short of the test binary's deadline (testDeadline)", t.Name(), what, b)
	if reading != "" {
		text += "; last read: " + reading
	}
	text = strings.NewReplacer("\n", `\n`, "\r", `\r`).Replace(text)
	_, _ = os.Stderr.WriteString(text + "\n")
	return text
}

type launching struct {
	stop        *serverStop
	srv         *natsserver.Server
	jetStream   bool
	routing     routeOptions
	returned    chan struct{}
	failed      <-chan struct{}
	began       time.Time
	starting    time.Time
	started     time.Time
	transferred bool
	end         waitEnd
}

func (s *Server) launch(t testing.TB) startTimes {
	t.Helper()
	launch := s.begin(t, boundOf(t))
	defer launch.abandon()
	return s.finish(t, launch)
}

func (s *Server) begin(t testing.TB, end waitEnd) *launching {
	t.Helper()
	requireKnownServer(t)
	s.mu.Lock()
	unfinished := s.unfinishedLocked()
	s.mu.Unlock()
	if unfinished != nil {
		t.Fatal("start a NATS server whose previous shutdown has not completed")
	}
	began := observeBegin()
	opts, err := serverOptions(s.configPath, s.args, s.store, s.host, startSettings{
		keepMonitorHost: s.keepMonitorHost, keepShortFirstPing: s.keepShortFirstPing, probeRoutes: s.probeRoutes,
	})
	if err != nil {
		t.Fatalf("read the NATS configuration: %v", err)
	}
	srv, err := natsserver.NewServer(opts)
	if err != nil {
		t.Fatalf("create the NATS server: %v", err)
	}
	failed := s.log.newRun()
	srv.SetLoggerV2(s.log, opts.Debug || s.log.loginObserver.Load() != nil, opts.Trace, false)
	launch := &launching{
		stop: newServerStop(s, srv), srv: srv, jetStream: opts.JetStream, routing: routeOptionsOf(opts),
		returned: make(chan struct{}), failed: failed, began: began, starting: observeBegin(), started: time.Now(), end: end,
	}
	go func() {
		defer close(launch.returned)
		srv.Start()
	}()
	return launch
}

func (l *launching) abandon() {
	if l.transferred {
		return
	}
	l.transferred = true
	stop := l.stop
	stop.abandoned = true
	stop.launchEnd = l.end
	server := stop.server
	server.mu.Lock()
	defer server.mu.Unlock()
	server.stopping = stop
	stop.begin(func(srv shutdownServer) {
		<-l.returned
		srv.Shutdown()
	})
}

func (s *serverStop) releaseAbandoned(t testing.TB) {
	if !s.releaseClaimed.CompareAndSwap(false, true) {
		return
	}
	end := s.launchEnd
	if !s.ended() && (!end.bounded || !s.endedBy(end.end, true)) {
		if end.bounded {
			t.Errorf("%s, at the abandoned launch's deadline %s", s.late(), end)
		}
		go s.server.freeAfter(s.down)
		return
	}
	if err := s.server.freeAbandoned(); err != nil {
		t.Errorf("%v", err)
	}
}

func (s *Server) freeAfter(down <-chan struct{}) {
	<-down
	if err := s.freeAbandoned(); err != nil {
		fmt.Fprintf(os.Stderr, "%v\n", err)
	}
}

func (s *Server) freeAbandoned() error {
	unregisterServer(s)
	if err := errors.Join(s.relay.close(), os.RemoveAll(s.dir)); err != nil {
		return fmt.Errorf("testnats: free the abandoned NATS server %s: %w", s.label(), err)
	}
	return nil
}

func (s *Server) finish(t testing.TB, launch *launching) startTimes {
	t.Helper()
	if err := awaitStartUntil(t, launch.end, launch.returned, launch.failed); err != nil {
		t.Fatalf("NATS did not start: %v: %s", err, s.log.String())
	}
	if err := awaitReadyUntil(t, launch.end, launch.srv, s.log); err != nil {
		t.Fatalf("NATS did not accept connections: %v: %s", err, s.log.String())
	}
	if err := outliveResponseTimers(launch.srv); err != nil {
		t.Fatalf("keep the NATS server's response timers from firing during the test: %v", err)
	}
	var timing startTimes
	if !launch.began.IsZero() {
		timing.made, timing.ran = launch.starting.Sub(launch.began), time.Since(launch.starting)
		timing.jetStream, timing.jetStreamLogged = s.log.jetStreamSpan()
		timing.withJetStream = launch.jetStream
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.srv = launch.srv
	s.started = launch.started
	launch.transferred = true
	s.stopping = launch.stop
	s.jetStream = launch.jetStream
	s.routing = launch.routing
	if addr := launch.srv.MonitorAddr(); addr != nil {
		s.monitor = "http://" + addr.String()
	}
	return timing
}

func awaitStart(t testing.TB, done, failed <-chan struct{}) error {
	t.Helper()
	return awaitStartUntil(t, boundOf(t), done, failed)
}

func awaitStartUntil(t testing.TB, end waitEnd, done, failed <-chan struct{}) error {
	t.Helper()
	var expired <-chan time.Time
	if end.bounded {
		timer := time.NewTimer(time.Until(end.end))
		defer timer.Stop()
		expired = timer.C
	}
	select {
	case <-failed:
		return errors.New("the server logged a fatal error")
	case <-done:
		return nil
	case <-expired:
		select {
		case <-failed:
			return errors.New("the server logged a fatal error")
		case <-done:
			return nil
		default:
		}
		end.gaveUp(t, "nats-server's Start to return", "")
		return nil
	}
}

const readyProbe = time.Millisecond

type readiness interface {
	ReadyForConnections(time.Duration) bool
}

func awaitReady(t testing.TB, srv readiness, log *logCapture) error {
	t.Helper()
	return awaitReadyUntil(t, boundOf(t), srv, log)
}

func awaitReadyUntil(t testing.TB, end waitEnd, srv readiness, log *logCapture) error {
	t.Helper()
	fatal := false
	until(t, end, "the NATS server to accept connections", func() (string, bool) {
		ready := srv.ReadyForConnections(readyProbe)
		if log.fatalLogged() {
			fatal = true
			return "", true
		}
		if ready {
			return "", true
		}
		return "not ready, its log: " + log.String(), false
	})
	if fatal {
		return errors.New("the server logged a fatal error")
	}
	return nil
}

var flagsMu sync.Mutex

const (
	rigLameDuck      = 4 * time.Second
	rigLameDuckGrace = time.Second
)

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

const noLoginLimit = float64(unbounded / time.Second)

func serverOptions(path string, serverArgs []string, store, host string, options ...startSettings) (*natsserver.Options, error) {
	var settings startSettings
	if len(options) != 0 {
		settings = options[0]
	}
	flags := flag.NewFlagSet("nats-server", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	silent := func() {}
	flagsMu.Lock()
	opts, err := natsserver.ConfigureOptions(flags, append([]string{"-c", path}, serverArgs...), silent, silent, silent)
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
	opts.JetStreamMaxStore = cmp.Or(opts.JetStreamMaxStore, int64(LargeFileStoreLimit))
	opts.JetStreamMaxMemory = cmp.Or(opts.JetStreamMaxMemory, int64(LargeFileStoreLimit))
	opts.NoSigs = true
	opts.ConfigFile = path
	if opts.AuthTimeout == 0 {
		opts.AuthTimeout = noLoginLimit
	}
	if opts.LameDuckDuration == 0 && opts.LameDuckGracePeriod == 0 {
		opts.LameDuckDuration = rigLameDuck
		opts.LameDuckGracePeriod = rigLameDuckGrace
	}
	if settings.probeRoutes || opts.AuthCallout != nil && !settings.keepShortFirstPing {
		opts.DisableShortFirstPing = true
	}
	if settings.probeRoutes {
		opts.Cluster.PoolSize = 1
	}
	slices.SortFunc(opts.Routes, func(a, b *url.URL) int {
		return strings.Compare(a.String(), b.String())
	})
	return opts, nil
}

type logCapture struct {
	loginObserver              atomic.Pointer[func(string, string)]
	mu                         sync.Mutex
	text                       strings.Builder
	fatal                      bool
	failed                     chan struct{}
	jetStreamFrom, jetStreamTo time.Time
	outOfRoom                  error
	also                       io.Writer
}

const (
	jetStreamStarting  = "Starting JetStream"
	jetStreamOutOfRoom = "JetStream out of "
	noRoomForAWrite    = "no space left"
	clientsListening   = "Listening for client connections"
)

func (c *logCapture) write(level, format string, args ...any) {
	line := fmt.Sprintf(format, args...)
	c.mu.Lock()
	defer c.mu.Unlock()
	fmt.Fprintf(&c.text, "[%s] %s\n", level, line)
	if c.also != nil {
		fmt.Fprintf(c.also, "%s [%s] %s\n", time.Now().UTC().Format("15:04:05.000"), level, line)
	}
	switch {
	case c.jetStreamFrom.IsZero() && strings.HasPrefix(line, jetStreamStarting):
		c.jetStreamFrom = observeBegin()
	case !c.jetStreamFrom.IsZero() && c.jetStreamTo.IsZero() && strings.HasPrefix(line, clientsListening):
		c.jetStreamTo = observeBegin()
	case c.outOfRoom == nil && (strings.HasPrefix(line, jetStreamOutOfRoom) || strings.Contains(line, noRoomForAWrite)):
		c.outOfRoom = memoryRoom(memoryRoot, math.MaxUint64)
	}
}

func (c *logCapture) memoryWhenOutOfRoom() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.outOfRoom
}

func (c *logCapture) Noticef(format string, args ...any) { c.write("INF", format, args...) }
func (c *logCapture) Warnf(format string, args ...any)   { c.write("WRN", format, args...) }
func (c *logCapture) Errorf(format string, args ...any)  { c.write("ERR", format, args...) }
func (c *logCapture) Fatalf(format string, args ...any) {
	c.write("FTL", format, args...)
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.fatal {
		c.fatal = true
		if c.failed != nil {
			close(c.failed)
		}
	}
}
func (c *logCapture) Debugf(format string, args ...any) {
	if observe := c.loginObserver.Load(); observe != nil {
		if strings.HasPrefix(format, "Authorization callout response not received in time") {
			(*observe)("", "authorization reply timed out")
		}
		return
	}
	c.write("DBG", format, args...)
}
func (c *logCapture) Tracef(format string, args ...any) { c.write("TRC", format, args...) }

func (c *logCapture) String() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.text.String()
}

func (c *logCapture) Write(p []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.text.Write(p)
}

func (c *logCapture) newRun() <-chan struct{} {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.fatal = false
	c.failed = make(chan struct{})
	c.jetStreamFrom, c.jetStreamTo = time.Time{}, time.Time{}
	return c.failed
}

func (c *logCapture) jetStreamSpan() (time.Duration, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.jetStreamFrom.IsZero() || c.jetStreamTo.IsZero() {
		return 0, false
	}
	return c.jetStreamTo.Sub(c.jetStreamFrom), true
}

func (c *logCapture) fatalLogged() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.fatal
}

func Start(t testing.TB) (*Server, string) {
	t.Helper()
	server := start(t, "", []string{"-js"})
	return server, server.URL()
}

func StartUnbound(t testing.TB) (server *Server, stop func() error) {
	t.Helper()
	held := &unboundTB{TB: t}
	started := false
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

func StartNkeyAuthorized(t testing.TB, user string) string {
	t.Helper()
	_, uri := StartNkeyAuthorizedServer(t, user)
	return uri
}

func StartNkeyAuthorizedServer(t testing.TB, user string) (*Server, string) {
	t.Helper()
	return StartNkeyUsers(t, NkeyUser{Public: user})
}

type NkeyUser struct {
	Public      string
	Permissions string
}

func StartNkeyUsers(t testing.TB, users ...NkeyUser) (*Server, string) {
	t.Helper()
	return startNkeyConfig(t, nkeyUsersConfig(users))
}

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

type NkeyGrant struct {
	URL  string
	user string
	srv  *Server
}

func StartNkeyGranted(t testing.TB, user string, allow ...string) *NkeyGrant {
	t.Helper()
	server, uri := startNkeyConfig(t, publishGrantConfig(user, allow))
	return &NkeyGrant{URL: uri, user: user, srv: server}
}

func (g *NkeyGrant) Grant(t testing.TB, allow ...string) {
	t.Helper()
	if err := g.srv.Reload(t, publishGrantConfig(g.user, allow)); err != nil {
		t.Fatalf("NATS refused the new grant %q: %v", allow, err)
	}
}

func (g *NkeyGrant) Log() string { return g.srv.Log() }

func publishGrantConfig(user string, allow []string) string {
	return grantConfig(user, "publish", allow)
}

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

func SubscribeGrantConfig(user string, allow ...string) string {
	return grantConfig(user, "subscribe", allow)
}

func grantConfig(user, direction string, allow []string) string {
	return nkeyUsersConfig([]NkeyUser{{Public: user, Permissions: fmt.Sprintf("{ %s: { allow: %s } }", direction, quotedList(allow))}})
}

func nkeyConfig(entry string) string {
	return fmt.Sprintf("jetstream {}\nauthorization {\n  users = [ %s ]\n}\n", entry)
}

func startNkeyConfig(t testing.TB, config string) (*Server, string) {
	t.Helper()
	return StartConfig(t, config, []string{"-DV", "-js"}, false)
}

func StartConfig(t testing.TB, config string, serverArgs []string, anonymous bool, options ...StartOption) (*Server, string) {
	t.Helper()
	var settings startSettings
	for _, option := range options {
		option(&settings)
	}
	server := startIn(t, "", config, serverArgs, settings)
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

func StartAnnouncing(t testing.TB, version string) (*Server, string) {
	t.Helper()
	server := startIn(t, "", "", []string{"-js"}, startSettings{announce: version})
	return server, server.URL()
}

type StartOption func(*startSettings)

type startSettings struct {
	keepMonitorHost    bool
	keepShortFirstPing bool
	probeRoutes        bool
	announce           string
	seed               string
}

func KeepMonitorHost() StartOption {
	return func(settings *startSettings) { settings.keepMonitorHost = true }
}

func KeepShortFirstPing() StartOption {
	return func(settings *startSettings) { settings.keepShortFirstPing = true }
}

func Announcing(version string) StartOption {
	return func(settings *startSettings) { settings.announce = version }
}

func AwaitSeed(seed string) StartOption {
	return func(settings *startSettings) { settings.seed = seed }
}

func ServerVersion() string { return natsserver.VERSION }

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

func ConnectSeed(t testing.TB, uri, seed string, opts ...natsgo.Option) (*natsgo.Conn, error) {
	t.Helper()
	options := append([]natsgo.Option{natsgo.Timeout(connectSeedTimeout(t)), natsgo.NoReconnect()}, seedOptions(t, seed)...)
	return natsgo.Connect(uri, append(options, opts...)...)
}

func connectSeedTimeout(t testing.TB) time.Duration { return left(t) / 2 }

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

func seedOptions(t testing.TB, seed string) []natsgo.Option {
	t.Helper()
	if seed == "" {
		return nil
	}
	return []natsgo.Option{SeedOption(t, seed)}
}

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

func timedOut(err error) bool {
	var timeout net.Error
	return errors.As(err, &timeout) && timeout.Timeout() || loginTimedOut(err)
}

func loginTimedOut(err error) bool {
	return err != nil && strings.EqualFold(err.Error(), "nats: "+natsserver.ErrAuthTimeout.Error())
}

func endDial(end waitEnd) natsgo.Option {
	return natsgo.SetCustomDialer(endDialer{end: end})
}

type endDialer struct{ end waitEnd }

func (d endDialer) Dial(network, address string) (net.Conn, error) {
	conn, err := (&net.Dialer{Timeout: natsgo.DefaultTimeout}).Dial(network, address)
	if err != nil {
		return nil, err
	}
	if !d.end.bounded {
		return conn, nil
	}
	deadline := d.end.end
	if own := time.Now().Add(natsgo.DefaultTimeout); own.After(deadline) {
		deadline = own
	}
	if err := conn.SetDeadline(deadline); err != nil {
		return nil, errors.Join(err, conn.Close())
	}
	return conn, nil
}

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

func Connect(t testing.TB, uri string, opts ...natsgo.Option) *natsgo.Conn {
	t.Helper()
	return connectAs(t, uri, "", opts...)
}

func connectAs(t testing.TB, uri, seed string, opts ...natsgo.Option) *natsgo.Conn {
	t.Helper()
	conn := dialAs(t, uri, seed, opts...)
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

func dialAs(t testing.TB, uri, seed string, opts ...natsgo.Option) *natsgo.Conn {
	t.Helper()
	end := boundOf(t)
	options := slices.Concat([]natsgo.Option{natsgo.NoReconnect(), endDial(end)}, seedOptions(t, seed), opts)
	return until(t, end, fmt.Sprintf("a connection to the NATS server at %s", uri), func() (dialAttempt, bool) {
		conn, err := natsgo.Connect(uri, options...)
		return dialAttempt{conn: conn, err: err}, err == nil
	}).conn
}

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

func RequestTimeout(t testing.TB) jetstream.JetStreamOpt {
	return jetstream.WithDefaultTimeout(left(t))
}

func MaxWait(t testing.TB) natsgo.JSOpt {
	return natsgo.MaxWait(left(t))
}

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

// SlowConsumer makes the slow consumer's error the last one of conn. nats.go has one value for it, so
// two of them look the same, and what conn heard between them stays hidden.
func SlowConsumer(t testing.TB, conn *natsgo.Conn) {
	t.Helper()
	subject := conn.NewInbox()
	sub, err := conn.SubscribeSync(subject)
	if err != nil {
		t.Fatalf("subscribe the slow consumer: %v", err)
	}
	if err := sub.SetPendingLimits(1, -1); err != nil {
		t.Fatalf("limit the slow consumer: %v", err)
	}
	for range 3 {
		if err := conn.Publish(subject, nil); err != nil {
			t.Fatalf("publish past the slow consumer's limit: %v", err)
		}
	}
	if err := conn.FlushWithContext(Context(t)); err != nil || !errors.Is(conn.LastError(), natsgo.ErrSlowConsumer) {
		t.Fatalf("flush past the slow consumer's limit: %v, last error %v, want none and the slow consumer's", err, conn.LastError())
	}
}

func waitForJetStream(t testing.TB, check func() error) {
	t.Helper()
	untilErr(t, boundOf(t), "JetStream to answer an operation", func() (error, bool) {
		err := check()
		return err, err == nil
	})
}

const (
	streamStoreFailed     = "error creating store for stream"
	streamCreateErrorCode = natsgo.ErrorCode(10049)
)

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

func retryStreamStoreFailure(t testing.TB, create func() error) error {
	t.Helper()
	return until(t, boundOf(t), "a stream create the NATS server answers with other than its stream store failure", func() (error, bool) {
		err := create()
		var apiErr *natsgo.APIError
		storeFailed := errors.As(err, &apiErr) && apiErr.ErrorCode == streamCreateErrorCode && apiErr.Description == streamStoreFailed
		return err, !storeFailed
	})
}
