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

	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/roleservice/server"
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

	loginEndsMeanwhile   = 8 * time.Second
	loginOutlivesTheTest = time.Hour
)

var planner = rolelease.Role{Project: "ACME", Name: "planner"}

type twoSets struct {
	t               *testing.T
	login           time.Duration
	onLog, onNative *rig
	replicas        []*program
}

type program struct {
	t    *testing.T
	base string
	logs *logtest.Buffer
}

func newTwoSets(t *testing.T, login time.Duration) *twoSets {
	t.Helper()
	options := []nats.Option{
		func(o *nats.Options) error { o.AllowReconnect = true; return nil },
		nats.MaxReconnects(-1), nats.ReconnectWait(betweenCalls), nats.ReconnectBufSize(-1),
	}
	s := &twoSets{t: t, login: login}
	s.onLog = &rig{t: t, cluster: testnats.StartCluster(t, 3), clock: &movingClock{}, options: options}
	s.onLog.admin = testnats.Connect(t, s.onLog.cluster.URL(), options...)
	s.onNative = &rig{t: t, cluster: testnats.StartCluster(t, 3), clock: &movingClock{}, options: options, admin: s.onLog.admin}
	nativeAdmin := testnats.Connect(t, s.onNative.cluster.URL())
	for name, config := range rolestoretest.Configs() {
		switch set, err := topology.ServersOf(name); {
		case err != nil:
			t.Fatal(err)
		case set == topology.NativeServers:
			rolestoretest.Make(t, s.onNative.cluster, nativeAdmin, config)
		default:
			rolestoretest.Make(t, s.onLog.cluster, s.onLog.admin, config)
		}
	}
	rolestoretest.Private(t, s.onLog.admin)
	rolestoretest.WriterBack(t, s.onLog.admin, time.Hour)
	s.onLog.serve(groupOf(service, reviewer.Key()), groupOf(listener))
	s.onLog.aListenerHoldsNothing()
	s.onLog.programs()
	for range 2 {
		s.starts()
	}
	return s
}

func (s *twoSets) starts() *program {
	t := s.t
	t.Helper()
	address, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	dials := func(cluster *testnats.Cluster) func() (*nats.Conn, error) {
		return func() (*nats.Conn, error) { return nats.Connect(cluster.URL(), nats.NoReconnect()) }
	}
	ofLog, ofNative := dials(s.onLog.cluster), dials(s.onNative.cluster)
	shifts := &server.Shifts{
		Trusted: trusted(t), Calls: ofLog, Stores: ofLog,
		Hub: func(context.Context, *nats.Conn) error { return nil },
		Left: func(ctx context.Context, conn *nats.Conn) (time.Duration, error) {
			_, err := conn.RequestWithContext(ctx, natsgrant.LoginSubject, nil)
			return s.login, err
		},
		Native: &server.NativeServers{Calls: ofNative, Stores: ofNative, Open: rolestore.OpenSets},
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
	testwait.Eventually(t, "the replica to be ready", p.ready)
	s.replicas = append(s.replicas, p)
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
	sends := func(r *rig, by *caller) {
		c.goes(func(n int) {
			id := fmt.Sprintf("%s-%04d", by.kind, n)
			switch got := r.triesToSend(by, r.request(by, reviewer, id, id)); got.Outcome {
			case rolelease.SendDelivered, rolelease.SendStored:
				c.served.Add(1)
				c.keeps(c.kept, id)
			case rolelease.SendUnavailable:
			default:
				s.t.Errorf("the sender of %s hears %+v", id, got)
			}
		})
	}
	sends(s.onLog, s.onLog.daemon)
	sends(s.onNative, s.onNative.agent("ses_sender").by)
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
	before, began := c.served.Load(), time.Now()
	testwait.Eventually(c.s.t, when+" the calls to be served", func() bool {
		return c.served.Load() > before+50 || time.Since(began) > servesAgainWithin
	})
	if got := c.served.Load() - before; got <= 50 {
		c.s.t.Fatalf("%s the service serves %d calls in %v", when, got, time.Since(began))
	}
	c.s.t.Logf("%s 50 calls are served after %v", when, time.Since(began))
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
	s := newTwoSets(t, login)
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
		if got := s.onLog.triesToAskForChain(c.holder.by.identity); got.Outcome != native.RoleChainOutcomeUnavailable {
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

	withoutQuorum.Stop(t)
	startsAgain()
	c.goesOn("once the new servers are back")
	s.each("to have the native servers again", func(p *program) bool { return p.has("native", true) })
	c.ends()
	for _, p := range s.replicas {
		if told := p.logs.Lines("the role service goes on without the native servers"); told == "" || strings.Count(told, "\n") > 5 {
			t.Errorf("while the native servers are away %s logs\n%s", p.base, told)
		}
	}
}

func TestTodaysServersStop(t *testing.T) {
	t.Parallel()
	s := newTwoSets(t, loginEndsMeanwhile)
	c := s.contest()
	c.goes(func(int) { c.waitsForAPage() })
	c.goesOn("before the stop")

	startsAgain := s.onLog.stops()
	testwait.Span(t, stopsWithin, "so long a call may still be served")
	s.each("to see that today's servers are away", func(p *program) bool { return p.has("log", false) })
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
