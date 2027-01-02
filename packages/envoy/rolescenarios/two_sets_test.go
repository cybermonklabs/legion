package rolescenarios

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/roleservice"
	"github.com/sjawhar/envoy/internal/roleservice/server"
	"github.com/sjawhar/envoy/internal/roleservice/storetest"
	"github.com/sjawhar/envoy/internal/rolestore"
	"github.com/sjawhar/envoy/internal/rolestore/rolestoretest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/rolecaller"
	"github.com/sjawhar/envoy/rolelease"
	"github.com/sjawhar/envoy/topology"
)

const (
	servesAgainWithin = time.Minute
	stopsWithin       = 10 * time.Second
	actEndsWithin     = 30 * time.Second
	betweenCalls      = 50 * time.Millisecond
	withoutNative     = `"msg":"the role service goes on without the native servers"`

	loginEndsMeanwhile   = 8 * time.Second
	loginOutlivesTheTest = time.Hour
)

var (
	author  = rolelease.Role{Project: "ACME", Name: "author"}
	planner = rolelease.Role{Project: "ACME", Name: "planner"}
)

type twoSets struct {
	t               *testing.T
	login           time.Duration
	onLog, onNative *rig
	natives         *rig
	replicas        []*program
}

type program struct {
	t    *testing.T
	base string
	logs *logtest.Buffer
}

func newTwoSets(t *testing.T, servers int, login time.Duration, change ...func(*server.Shifts)) *twoSets {
	t.Helper()
	s := newServers(t, servers, login)
	for range 2 {
		s.starts(change...)
	}
	return s
}

func newServers(t *testing.T, servers int, login time.Duration) *twoSets {
	t.Helper()
	options := []nats.Option{
		func(o *nats.Options) error { o.AllowReconnect = true; return nil },
		nats.MaxReconnects(-1), nats.ReconnectWait(betweenCalls), nats.ReconnectBufSize(-1),
	}
	s := &twoSets{t: t, login: login}
	s.onLog = &rig{t: t, cluster: testnats.StartCluster(t, servers), clock: &movingClock{}, options: options}
	s.onLog.admin = testnats.Connect(t, s.onLog.cluster.URL(), options...)
	s.onNative = &rig{t: t, cluster: testnats.StartCluster(t, servers), clock: &movingClock{}, options: options, admin: s.onLog.admin}
	s.natives = &rig{t: t, cluster: s.onNative.cluster, admin: testnats.Connect(t, s.onNative.cluster.URL())}
	for name, config := range rolestoretest.Configs() {
		switch set, err := topology.ServersOf(name); {
		case err != nil:
			t.Fatal(err)
		case set == topology.NativeServers:
			rolestoretest.Make(t, s.natives.cluster, s.natives.admin, config)
		default:
			rolestoretest.Make(t, s.onLog.cluster, s.onLog.admin, config)
		}
	}
	rolestoretest.Private(t, s.onLog.admin)
	rolestoretest.WriterBack(t, s.onLog.admin, time.Hour)
	s.onLog.serve(groupOf(service, reviewer.Key(), author.Key()), groupOf(listener))
	s.onLog.aListenerHoldsNothing()
	s.onLog.programs()
	return s
}

func (s *twoSets) starts(change ...func(*server.Shifts)) *program {
	s.t.Helper()
	p := s.runs(change...)
	testwait.Eventually(s.t, "the replica to be ready", p.ready)
	s.replicas = append(s.replicas, p)
	return p
}

func (s *twoSets) runs(change ...func(*server.Shifts)) *program {
	t := s.t
	t.Helper()
	address, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	dials := func(cluster *testnats.Cluster) func(context.Context) (*nats.Conn, error) {
		return func(context.Context) (*nats.Conn, error) { return nats.Connect(cluster.URL(), nats.NoReconnect()) }
	}
	ofLog, ofNative := dials(s.onLog.cluster), dials(s.onNative.cluster)
	shifts := &server.Shifts{
		Trusted: trusted(t), Calls: ofLog, Stores: ofLog,
		Hub: func(context.Context, *nats.Conn) error { return nil },
		Left: func(ctx context.Context, conn *nats.Conn) (time.Duration, error) {
			_, err := conn.RequestWithContext(ctx, natsgrant.LoginSubject, nil)
			return s.login, err
		},
		Open:   rolestore.OpenLog,
		Native: &server.NativeServers{Calls: ofNative, Stores: ofNative, Open: rolestore.OpenNative},
	}
	for _, c := range change {
		c(shifts)
	}
	p := &program{t: t, base: "http://" + address.Addr().String(), logs: &logtest.Buffer{}}
	ctx, stop := context.WithCancel(context.WithoutCancel(t.Context()))
	ended := make(chan error, 1)
	go func() {
		ended <- server.RunOn(ctx, address, shifts, func() {}, slog.New(slog.NewJSONHandler(p.logs, nil)))
	}()
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("the log of %s:\n%s", p.base, p.logs)
		}
	})
	t.Cleanup(func() {
		stop()
		if err := testwait.Receive(t, "the service to stop", ended); err != nil {
			t.Error(err)
		}
	})
	return p
}

func (p *program) says(path string) (int, string) {
	p.t.Helper()
	answer, err := http.Get(p.base + path)
	if err != nil {
		p.t.Fatal(err)
	}
	defer answer.Body.Close()
	body, err := io.ReadAll(answer.Body)
	if err != nil {
		p.t.Fatal(err)
	}
	return answer.StatusCode, string(body)
}

func (p *program) ready() bool {
	p.t.Helper()
	status, _ := p.says("/readyz")
	return status == http.StatusOK
}

func (p *program) shows(series string) bool {
	p.t.Helper()
	_, metrics := p.says("/metrics")
	return strings.Contains(metrics, "\n"+series+"\n")
}

func (p *program) has(set string, want bool) bool {
	p.t.Helper()
	value := "0"
	if want {
		value = "1"
	}
	return p.shows(server.ServersMetric + `{set="` + set + `"} ` + value)
}

func (s *twoSets) each(what string, holds func(p *program) bool) {
	s.t.Helper()
	for _, p := range s.replicas {
		testwait.Eventually(s.t, "each replica "+what, func() bool { return holds(p) })
	}
}

func (r *rig) stops() (startsAgain func()) {
	r.t.Helper()
	for _, one := range r.cluster.Servers {
		one.Stop(r.t)
	}
	return func() {
		r.t.Helper()
		for _, one := range r.cluster.Servers {
			one.Start(r.t)
		}
		r.cluster.AwaitReady(r.t)
	}
}

type contest struct {
	s      *twoSets
	holder *agent
	over   atomic.Bool
	loops  sync.WaitGroup
	served atomic.Int64

	keptOnLog, keptOnNative atomic.Int64

	mu   sync.Mutex
	kept map[string]bool
	read map[string]bool
}

func (s *twoSets) contest() *contest {
	s.t.Helper()
	c := &contest{s: s, holder: s.onNative.agent("ses_holder").holds(), kept: map[string]bool{}, read: map[string]bool{}}
	other := s.onNative.agent("ses_other")
	other.beat()
	c.goes(func(int) {
		switch got := other.triesToClaim(native.RoleClaimModeSoft); got.Result {
		case native.RoleClaimResultHeld:
			s.t.Errorf("a second session claims the role of the first one and hears %+v", got)
		case native.RoleClaimResultRefused:
			c.served.Add(1)
		}
	})
	c.goes(func(int) {
		switch got := c.holder.triesToClaim(native.RoleClaimModeSoft); {
		case got.Result == native.RoleClaimResultHeld && got.HolderEpoch == c.holder.epoch:
			c.served.Add(1)
		case got.Result != native.RoleClaimResultUnavailable:
			s.t.Errorf("the holder, whose epoch is %d, claims its role again and hears %+v", c.holder.epoch, got)
		}
	})
	c.goes(func(int) { c.reads() })
	sends := func(r *rig, by *caller, kept *atomic.Int64) {
		c.goes(func(n int) {
			id := fmt.Sprintf("%s-%04d", by.kind, n)
			switch got := r.triesToSend(by, r.request(by, reviewer, id, id)); got.Outcome {
			case rolelease.SendDelivered, rolelease.SendStored:
				c.served.Add(1)
				kept.Add(1)
				c.keeps(c.kept, id)
			case rolelease.SendUnavailable:
			default:
				s.t.Errorf("the sender of %s hears %+v", id, got)
			}
		})
	}
	sends(s.onLog, s.onLog.daemon, &c.keptOnLog)
	sends(s.onNative, s.onNative.agent("ses_sender").by, &c.keptOnNative)
	return c
}

func (c *contest) goes(call func(n int)) {
	c.loops.Go(func() {
		for n := 0; !c.over.Load() && !c.s.t.Failed(); n++ {
			call(n)
			testwait.Pause(betweenCalls)
		}
	})
}

func (c *contest) keeps(in map[string]bool, id string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	in[id] = true
}

func (c *contest) reads() {
	page := c.holder.triesToRead(0)
	switch page.Result {
	case native.RoleCatchupResultPage:
		c.served.Add(1)
	case native.RoleCatchupResultUnavailable:
	default:
		c.s.t.Errorf("the holder reads its mail and hears %+v", page)
	}
	for _, one := range page.Copies {
		c.keeps(c.read, textOf(c.s.t, one.Body))
		c.holder.triesToConfirm(one)
	}
}

func (c *contest) missing() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.DeleteFunc(slices.Sorted(maps.Keys(c.kept)), func(id string) bool { return c.read[id] })
}

func (c *contest) goesOn(when string) {
	c.s.t.Helper()
	served, onLog, onNative, began := c.served.Load(), c.keptOnLog.Load(), c.keptOnNative.Load(), time.Now()
	goesOn := func() bool {
		return c.served.Load() > served+50 && c.keptOnLog.Load() > onLog && c.keptOnNative.Load() > onNative
	}
	testwait.Eventually(c.s.t, when+" the calls to be served, and a send on each set of servers to be kept", func() bool {
		return goesOn() || time.Since(began) > servesAgainWithin
	})
	if !goesOn() {
		c.s.t.Fatalf("%s the service serves %d calls in %v, and keeps %d sends of today's servers and %d of the new ones",
			when, c.served.Load()-served, time.Since(began), c.keptOnLog.Load()-onLog, c.keptOnNative.Load()-onNative)
	}
	c.s.t.Logf("%s %d calls are served after %v, and of the new messages %d of the daemon and %d of the session are accepted",
		when, c.served.Load()-served, time.Since(began), c.keptOnLog.Load()-onLog, c.keptOnNative.Load()-onNative)
}

func (c *contest) ends() {
	c.s.t.Helper()
	c.over.Store(true)
	c.loops.Wait()
	testwait.Until(c.s.t, "each message that was kept to reach the holder", func() ([]string, bool) {
		c.reads()
		missing := c.missing()
		return missing, len(missing) == 0
	})
	epoch := c.holder.epoch
	if got := c.holder.claim(native.RoleClaimModeSoft); got.Result != native.RoleClaimResultHeld || got.HolderEpoch != epoch {
		c.s.t.Errorf("the holder, whose epoch was %d, claims its role again and hears %+v", epoch, got)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.s.t.Logf("%d messages were kept, and the holder read %d", len(c.kept), len(c.read))
}

func (r *rig) asksForHolders() native.RoleHoldersAnswer {
	r.t.Helper()
	request, err := native.EncodeRoleHoldersRequest(native.RoleHoldersRequest{})
	if err != nil {
		r.t.Fatal(err)
	}
	subject, err := native.RoleHoldersSubject(r.dispatch.identity)
	if err != nil {
		r.t.Fatal(err)
	}
	authority, err := native.EncodeRoleRequestAuthority(native.RoleRequestAuthority{Scope: &r.dispatch.scope})
	if err != nil {
		r.t.Fatal(err)
	}
	answer, err := native.DecodeRoleHoldersAnswer(r.ask(r.dispatch.conn, subject, nats.Header{rolecaller.AuthorityHeader: {string(authority)}}, request).Data)
	if err != nil {
		r.t.Fatal(err)
	}
	return answer
}

func TestTheNewServersStop(t *testing.T) {
	t.Parallel()
	for _, login := range []time.Duration{loginEndsMeanwhile, loginOutlivesTheTest} {
		t.Run(login.String(), func(t *testing.T) {
			t.Parallel()
			theNewServersStop(t, login)
		})
	}
}

func theNewServersStop(t *testing.T, login time.Duration) {
	s := newTwoSets(t, 3, login)
	c := s.contest()
	c.goesOn("before the stop")

	startsAgain := s.onNative.stops()
	s.each("to see that the native servers are away", func(p *program) bool { return p.has("native", false) })
	withoutQuorum := s.onNative.cluster.Servers[0]
	withoutQuorum.Start(t)
	started := s.starts()
	n := 0
	testwait.Eventually(t, "the replica that started meanwhile to answer each kind of send", func() bool {
		n++
		id := fmt.Sprintf("away-%d", n)
		if got := s.onLog.triesToSend(s.onLog.daemon, s.onLog.request(s.onLog.daemon, planner, id, id)); got.Outcome != rolelease.SendRefused || got.Reason != rolelease.SendUnclaimed {
			t.Errorf("a send for a role of the listener hears %+v, want the listener's answer", got)
		}
		if got := s.onLog.triesToSend(s.onLog.daemon, s.onLog.request(s.onLog.daemon, reviewer, id, id)); got.Outcome != rolelease.SendUnavailable {
			t.Errorf("a send for a role of the service hears %+v, want unavailable", got)
		}
		if got := s.onLog.triesToAskForChain(native.RoleChainKindChain, c.holder.by.identity); got.Outcome != native.RoleChainOutcomeUnavailable {
			t.Errorf("the question for a chain hears %+v, want unavailable", got)
		}
		if got := s.onLog.asksForHolders(); got.Result != native.RoleHoldersResultUnavailable {
			t.Errorf("the question who holds the roles hears %+v, want unavailable", got)
		}
		sends := func(outcome, reason string) string {
			return fmt.Sprintf(`%s{caller_kind="daemon",outcome=%q,reason=%q} 0`, server.SendsMetric, outcome, reason)
		}
		return t.Failed() || !started.shows(sends(native.RoleSendOutcomeRefused, native.RoleSendRefusalUnclaimed)) &&
			!started.shows(sends(native.RoleSendOutcomeUnavailable, "stores_unavailable"))
	})
	for _, p := range s.replicas {
		if !p.ready() || !p.has("log", true) {
			t.Errorf("without the native servers %s is not ready", p.base)
		}
	}

	for line := range strings.Lines(started.logs.Lines(`"level":"ERROR"`)) {
		if !strings.Contains(line, withoutNative) {
			t.Errorf("the replica that started without the native servers logs %s", line)
		}
	}

	withoutQuorum.Stop(t)
	startsAgain()
	c.goesOn("once the new servers are back")
	s.each("to have the native servers again", func(p *program) bool { return p.has("native", true) })
	c.ends()
	for _, p := range s.replicas {
		if told := p.logs.Lines(withoutNative); told == "" || strings.Count(told, "\n") > 5 {
			t.Errorf("while the native servers are away %s logs\n%s", p.base, told)
		}
	}
}

func TestTodaysServersStop(t *testing.T) {
	t.Parallel()
	s := newTwoSets(t, 3, loginEndsMeanwhile)
	c := s.contest()
	c.goes(func(int) { c.waitsForAPage() })
	c.goesOn("before the stop")

	startsAgain := s.onLog.stops()
	stopped := time.Now()
	s.each("to see that today's servers are away", func(p *program) bool { return p.has("log", false) })
	if took := time.Since(stopped); took > stopsWithin {
		t.Errorf("the replicas see only after %v that today's servers are away", took)
	}
	before := c.served.Load()
	testwait.Span(t, 3*time.Second, "the calls go on, and none may be served")
	if after := c.served.Load(); after != before {
		t.Errorf("%d calls are served without today's servers", after-before)
	}

	startsAgain()
	c.goesOn("once today's servers are back")
	s.each("to have both sets again", func(p *program) bool { return p.ready() && p.has("log", true) && p.has("native", true) })
	c.ends()
}

type cut struct {
	at    storetest.Call
	armed atomic.Bool
}

func (c *cut) in(shifts *server.Shifts) {
	changesStores(shifts, func(ofLog *nats.Conn, stores roleservice.Stores) roleservice.Stores {
		return storetest.Around(stores, func(_ context.Context, call storetest.Call, do func() error) error {
			err := do()
			if call == c.at && c.armed.CompareAndSwap(true, false) {
				ofLog.Close()
			}
			return err
		})
	})
}

func changesStores(shifts *server.Shifts, change func(ofLog *nats.Conn, stores roleservice.Stores) roleservice.Stores) {
	var ofLog atomic.Pointer[nats.Conn]
	openLog, openNative := shifts.Open, shifts.Native.Open
	shifts.Open = func(ctx context.Context, conn, calls *nats.Conn, seen *rolestore.Seen, signals *roleservice.Signals, logger *slog.Logger) (roleservice.Stores, func(), error) {
		ofLog.Store(conn)
		return openLog(ctx, conn, calls, seen, signals, logger)
	}
	shifts.Native.Open = func(ctx context.Context, opened roleservice.Stores, conn, calls *nats.Conn, seen *rolestore.Seen, signals *roleservice.Signals, logger *slog.Logger) (roleservice.Stores, func(), error) {
		stores, end, err := openNative(ctx, opened, conn, calls, seen, signals, logger)
		if err != nil {
			return stores, end, err
		}
		return change(ofLog.Load(), stores), end, nil
	}
}

func TestAClaimEndsWithTheConnectionOfItsGroup(t *testing.T) {
	t.Parallel()
	c := &cut{at: storetest.Call{Name: "Leases.Read", Key: reviewer.Key()}}
	s := newTwoSets(t, 2, loginOutlivesTheTest, c.in)
	a := s.onNative.agent("ses_holder")
	a.beat()
	c.armed.Store(true)
	if got := a.triesToClaim(native.RoleClaimModeSoft); got.Result != native.RoleClaimResultUnavailable || c.armed.Load() {
		t.Errorf("a claim whose group was read on a connection that ended since hears %+v, want unavailable", got)
	}
	if s.natives.hasLease(reviewer) {
		t.Error("the claim wrote a lease after that connection ended")
	}
	if got := a.claim(native.RoleClaimModeSoft); got.Result != native.RoleClaimResultHeld || s.natives.leasesWritten() != 1 {
		t.Errorf("the repeated claim hears %+v after %d writes, want held after one", got, s.natives.leasesWritten())
	}
}

func TestAPageEndsWithTheConnectionOfItsPrivateProjects(t *testing.T) {
	t.Parallel()
	c := &cut{at: storetest.Call{Name: "Projects.Private"}}
	s := newTwoSets(t, 2, loginOutlivesTheTest, c.in)
	a := s.onNative.agent("ses_holder").holds()
	s.onLog.dispatches("names-core", issueEvent(t, "CORE", "a title"))
	if got := a.reads(); len(got) != 1 {
		t.Fatalf("while CORE is public the holder reads %+v, want the message that names it", got)
	}
	c.armed.Store(true)
	if got := a.triesToRead(0); got.Result != native.RoleCatchupResultUnavailable || len(got.Copies) != 0 || c.armed.Load() {
		t.Errorf("a page for which the private projects were read on a connection that ended since is %+v, want unavailable", got)
	}
	s.onLog.privateProjects("CORE")
	if got := a.reads(); len(got) != 0 {
		t.Errorf("once CORE is private the holder reads %+v, want nothing", got)
	}
}

func (c *contest) waitsForAPage() {
	a := c.holder
	request, err := native.EncodeRoleCatchupRequest(native.RoleCatchupRequest{HeldRole: a.held()})
	if err != nil {
		c.s.t.Error(err)
		return
	}
	subject, err := native.RoleCallSubject(native.RoleCallVerbCatchup, a.by.identity, a.by.context)
	if err != nil {
		c.s.t.Error(err)
		return
	}
	authority, err := native.EncodeRoleRequestAuthority(native.RoleRequestAuthority{Scope: &a.by.scope})
	if err != nil {
		c.s.t.Error(err)
		return
	}
	ctx, done := context.WithTimeout(context.Background(), actEndsWithin)
	defer done()
	began := time.Now()
	_, err = a.by.conn.RequestMsgWithContext(ctx, &nats.Msg{Subject: subject, Data: request, Header: nats.Header{rolecaller.AuthorityHeader: {string(authority)}}})
	if err != nil && !errors.Is(err, nats.ErrNoResponders) {
		c.s.t.Errorf("a call for a page has no answer after %v: %v", time.Since(began), err)
	}
}

type wrongClocks struct {
	ofLog, ofNative, ofMail movingClock

	mu    sync.Mutex
	conns []*nats.Conn
}

func (c *wrongClocks) in(shifts *server.Shifts) {
	shifts.Options.PassEvery = time.Second
	changesStores(shifts, func(ofLog *nats.Conn, stores roleservice.Stores) roleservice.Stores {
		c.mu.Lock()
		defer c.mu.Unlock()
		c.conns = append(c.conns, ofLog)
		stores.Groups, stores.Presence = movedGroups{stores.Groups, &c.ofLog}, movedPresence{stores.Presence, &c.ofLog}
		stores.Mail = movedMail{movedMail{stores.Mail, &c.ofNative}, &c.ofMail}
		if ask := stores.LeasesTime; ask != nil {
			stores.LeasesTime = func(ctx context.Context) (time.Time, error) {
				at, err := ask(ctx)
				return c.ofNative.of(at), err
			}
		}
		return stores
	})
}

func (c *wrongClocks) replaceEngines() {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, conn := range c.conns {
		conn.Close()
	}
	c.conns = nil
}

func TestTheClockOfOneSetIsOff(t *testing.T) {
	t.Parallel()
	const off, untilDue = 11 * time.Second, 10 * time.Second
	for set, of := range map[string]func(*wrongClocks) *movingClock{
		"today's servers": func(c *wrongClocks) *movingClock { return &c.ofLog },
		"the new servers": func(c *wrongClocks) *movingClock { return &c.ofNative },
	} {
		t.Run(set, func(t *testing.T) {
			t.Parallel()
			c := &wrongClocks{}
			s := newTwoSets(t, 2, loginOutlivesTheTest, c.in)
			a, sender := s.onNative.agent("ses_holder").holds(), s.onNative.agent("ses_sender").by
			epoch := a.epoch
			s.onNative.sent(sender, "waits")
			c.ofMail.shifts(untilDue - rolelease.CopyAge)
			of(c).shifts(-off)
			c.replaceEngines()
			s.each("to refuse its passes for the clock", func(p *program) bool {
				return strings.Count(p.logs.Lines("the minute pass was not whole"), "are too far apart") >= 3
			})
			for n := range 10 {
				if got := a.triesToClaim(native.RoleClaimModeSoft); got.Result != native.RoleClaimResultUnavailable {
					t.Errorf("a claim hears %+v, want unavailable", got)
				}
				if got := a.triesToRelease(native.RoleReleaseModeRelease); got.Result != native.RoleEndResultUnavailable {
					t.Errorf("a release hears %+v, want unavailable", got)
				}
				id := fmt.Sprintf("off-%d", n)
				if got := s.onNative.triesToSend(sender, s.onNative.request(sender, reviewer, id, id)); got.Outcome != rolelease.SendUnavailable {
					t.Errorf("a send for a role of the service hears %+v, want unavailable", got)
				}
				if got := s.onLog.triesToSend(s.onLog.daemon, s.onLog.request(s.onLog.daemon, planner, id, id)); got.Outcome != rolelease.SendRefused || got.Reason != rolelease.SendUnclaimed {
					t.Errorf("a send for a role of the listener hears %+v, want the listener's answer", got)
				}
			}
			if n := s.natives.inMailbox(); n != 1 {
				t.Errorf("the mailbox holds %d messages, want the one that only the wrong clock counts as 72 hours old", n)
			}
			of(c).shifts(off)
			c.replaceEngines()
			if got := a.claim(native.RoleClaimModeSoft); got.Result != native.RoleClaimResultHeld || got.HolderEpoch != epoch {
				t.Errorf("once the clock is right the holder, whose epoch is %d, claims its role again and hears %+v", epoch, got)
			}
			testwait.Eventually(t, "the message to end at 72 hours", func() bool {
				return s.natives.inMailbox() == 0 && len(s.onLog.noticesFor("ses_sender", "waits")) == 1
			})
		})
	}
}

func TestTwoSetsServeOneRole(t *testing.T) {
	t.Parallel()
	s := newServers(t, 2, loginOutlivesTheTest)
	rolestoretest.Make(t, s.onLog.cluster, s.onLog.admin, rolestoretest.Configs()[leasesStore])
	former := s.onNative.agent("ses_former")
	former.beat()
	former.epoch = 41
	for _, role := range []rolelease.Role{reviewer, author} {
		s.onLog.writes(rolelease.Lease{Role: role, Epoch: former.epoch, Holder: &rolelease.Holder{
			Session: former.by.identity, Process: former.process, Principal: lovelace, Context: former.by.context, ClaimedAt: time.Now(),
		}})
	}
	s.starts()
	s.starts()
	if got := former.page(0); got.Result == native.RoleCatchupResultPage {
		t.Errorf("the session that only the old leases of today's servers name reads %+v", got)
	}

	holder, sender := s.onNative.agent("ses_holder").holds(), s.onLog.agent("ses_sender")
	ceiling, err := natsgrant.RoleListenerScope("listener-a", true, nil)
	if err != nil {
		t.Fatal(err)
	}
	onLog := s.onLog.caller(native.RoleCallerListener, "listener-a", ceiling)
	scope := sender.by.scope
	scope.Member = ""
	sends := func(to rolelease.Role, id, want string) {
		t.Helper()
		ask := s.onLog.request(sender.by, to, id, id, func(ask *native.RoleSendRequest) {
			ask.Authority = native.RoleRequestAuthority{Ceiling: &ceiling, Delegated: &native.VerifiedDelegatedCaller{
				Kind: native.RoleCallerSession, Identity: sender.by.identity, Session: sender.by.identity, Process: sender.process, Scope: scope,
			}}
		})
		if got := answered(t, func() native.RoleSendAnswer { return s.onLog.triesToSend(onLog, ask) },
			func(got native.RoleSendAnswer) bool { return got.Outcome == rolelease.SendUnavailable }); got.Outcome != want {
			t.Fatalf("the send of %s with a listener's login hears %+v, want %s", id, got, want)
		}
	}
	pushed, pushedOnLog := s.natives.pushesTo(holder), s.onLog.pushesTo(holder)
	sends(reviewer, "taken", rolelease.SendDelivered)
	testwait.Receive(t, "the push to the holder", pushed)
	if got := holder.handles(); !slices.Equal(got, []string{"taken"}) {
		t.Errorf("the holder handles %q, want the message", got)
	}
	sends(reviewer, "turned down", rolelease.SendDelivered)
	if got := holder.refuses(holder.reads()[0]); got != native.RoleEndResultDone {
		t.Errorf("a refusal hears %s", got)
	}
	if got := s.onLog.noticesFor("ses_sender", "turned down"); len(got) != 1 {
		t.Errorf("the log of today's servers holds the notices %q, want one", got)
	}
	sends(author, "for nobody", rolelease.SendStored)
	testwait.Eventually(t, "a wake in the log of today's servers", func() bool { return s.onLog.wakes(author) == 1 })
	if len(pushedOnLog) != 0 {
		t.Errorf("%d pushes to the session leave on today's servers", len(pushedOnLog))
	}

	on := map[*rig]native.RoleLeaseRead{s.onLog: {}, s.onNative: {}}
	for r := range on {
		on[r] = r.agent("ses_asks").asks()
	}
	if got := on[s.onNative]; !got.Equal(on[s.onLog]) || got.Holder == nil || got.Holder.Session != "ses_holder" || got.HolderEpoch != holder.epoch {
		t.Errorf("the question who holds the role hears %+v on today's servers and %+v on the new ones", on[s.onLog], got)
	}
}

func TestALossOnTodaysServersIsNotToldOfTheNewOnes(t *testing.T) {
	t.Parallel()
	s := newServers(t, 2, loginOutlivesTheTest)
	var last atomic.Pointer[nats.Conn]
	p := s.starts(func(shifts *server.Shifts) {
		dial := shifts.Native.Stores
		shifts.Native.Stores = func(ctx context.Context) (*nats.Conn, error) {
			conn, err := dial(ctx)
			last.Store(conn)
			return conn, err
		}
	})
	testwait.Eventually(t, "the replica to have the native servers", func() bool { return p.has("native", true) })
	rolestoretest.Delete(t, s.onLog.admin, "KV_"+bus.PrivateProjectsBucket)
	last.Load().Close()
	testwait.Eventually(t, "the replica to have the native servers again, or to say that it goes on without them", func() bool {
		return p.has("native", true) || p.logs.Lines(withoutNative) != ""
	})
	if told := p.logs.Lines(withoutNative); told != "" {
		t.Errorf("after the loss of a store on today's servers the replica says of the new ones %s", told)
	}
}

func TestAReplicaWithoutTheSecondAddressDoesNotStart(t *testing.T) {
	t.Parallel()
	s := newServers(t, 2, loginOutlivesTheTest)
	s.onNative.agent("ses_holder").beat()
	p := s.runs(func(shifts *server.Shifts) { shifts.Native, shifts.Open = nil, rolestore.Open })
	testwait.Eventually(t, "the replica to say why it does not serve", func() bool {
		_, why := p.says("/readyz")
		return strings.Contains(why, bus.RoleLeasesBucket)
	})
	status, why := p.says("/readyz")
	if status != http.StatusServiceUnavailable {
		t.Errorf("/readyz answers %d, want 503", status)
	}
	for name := range rolestoretest.Configs() {
		if set, err := topology.ServersOf(name); err != nil || (set == topology.NativeServers) != strings.Contains(why, strings.TrimPrefix(name, "KV_")) {
			t.Errorf("/readyz says %q, want it to name each store that is missing and no other: %s", why, name)
		}
	}
	for _, r := range []*rig{s.onLog, s.onNative} {
		by := r.agent("ses_holder").by
		subject, err := native.RoleCallSubject(native.RoleCallVerbClaim, by.identity, by.context)
		if err != nil {
			t.Fatal(err)
		}
		if answer, err := by.conn.RequestWithContext(testwait.Context(t), subject, nil); !errors.Is(err, nats.ErrNoResponders) {
			t.Errorf("a claim on %s hears %v (%v), want that nobody takes it", r.cluster.URL(), answer, err)
		}
	}
}
