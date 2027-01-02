package server_test

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/rolemove"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
	"github.com/sjawhar/envoy/topology"
)

func TestAMoveHoldsWhenAListenerStops(t *testing.T) {
	t.Parallel()
	p := startSingleHub(t)
	p.canStop = true
	out := startWayOut(t, p.hub)
	p.secondHub = out.url
	b := startMoveBench(t, p, smallGroup)
	runs := b.second.listener.Process
	b.outlives(t, []*programs{p}, func(at rolemove.Decision) func() {
		b.killsWithMessagesOnTheirWay(t, runs, b.second, out, at.State.Own.Side != roles.GroupMoving)
		return func() {
			time.Sleep(away)
			next := *b.second
			next.port = b.second.listener.Port
			next.startsOnSecondMachine(t)
			runs = next.listener.Process
		}
	}, duringTheCopying, insideTheStop)
}

func TestAMoveHoldsWhenAReplicaStops(t *testing.T) {
	t.Parallel()
	b := startMoveBench(t, startSingleHub(t), smallGroup)
	out := startWayOut(t, b.p.hub)
	startsReplica := func() *cmdtest.Process {
		next := *b.p
		next.hub = out.url
		next.startRoleService(t, next.tokenFile(t, roleServiceAccount, hubAudience, ""))
		return next.service
	}
	second := startsReplica()
	b.outlives(t, b.helper.listeners, func(at rolemove.Decision) func() {
		b.killsWithMessagesOnTheirWay(t, second, b.p, out, at.State.Own.Side == roles.GroupService)
		return func() {
			time.Sleep(away)
			second = startsReplica()
		}
	}, duringTheCopying, insideTheStop)
}

func TestAMoveHoldsWhenAListenerStandsStill(t *testing.T) {
	t.Parallel()
	p := startSingleHub(t)
	out := startWayOut(t, p.hub)
	p.secondHub = out.url
	b := startMoveBench(t, p, smallGroup)
	b.outlives(t, []*programs{p}, func(rolemove.Decision) func() {
		return standsStill(t, b.second.listener.Process, out, b.awaitsAWrite(t, b.second, out))
	}, duringTheCopying, rightBeforeTheStop)
}

func TestAMoveHoldsWhenAReplicaStandsStill(t *testing.T) {
	t.Parallel()
	b := startMoveBench(t, startSingleHub(t), smallGroup)
	out := startWayOut(t, b.p.hub)
	second := *b.p
	second.hub = out.url
	second.startRoleService(t, second.tokenFile(t, roleServiceAccount, hubAudience, ""))
	b.outlives(t, b.helper.listeners, func(at rolemove.Decision) func() {
		awaitAccepted := func() {}
		if at.State.Own.Side == roles.GroupService {
			awaitAccepted = b.awaitsAWrite(t, b.p, out)
		}
		return standsStill(t, second.service, out, awaitAccepted)
	}, duringTheCopying, rightBeforeTheStop)
}

// TestAMoveHoldsWhenTheLeaderOfAStoreStops and TestAMoveHoldsWhenTheLeaderOfAStoreStandsStill alone let a message come
// after a later one of the same sender, where a server was away on its way. The session relay causes that also without a
// move: it goes on with newer messages while an older one has no answer, and sends the older one again later. Once no
// session gets its messages over the relay, take partIsAServer and the exception that rests on it out.
func TestAMoveHoldsWhenTheLeaderOfAStoreStops(t *testing.T) {
	t.Parallel()
	p := startHubOn(t, roles.GroupListener, hubServers, hubServers, everyServer)
	p.movesWithoutALeader(t, func(leader string, awaitNext func(nats.JetStreamContext)) (comesBack func()) {
		server := p.cluster.Servers[p.cluster.Member(leader)]
		server.Stop(t)
		return func() {
			awaitNext(p.stream)
			server.Start(t)
		}
	}, duringTheCopying, insideTheStop)
}

func TestAMoveHoldsWhenTheLeaderOfAStoreStandsStill(t *testing.T) {
	t.Parallel()
	for _, place := range []placeOfAnOutage{duringTheCopying, insideTheStop} {
		t.Run(place.name, func(t *testing.T) {
			t.Parallel()
			p, servers := startHubOfProcesses(t)
			p.movesWithoutALeader(t, func(leader string, awaitNext func(nats.JetStreamContext)) (comesBack func()) {
				at := slices.IndexFunc(servers, func(server *testnats.HubProcess) bool { return server.Name() == leader })
				admin, err := testnats.ConnectSeed(t, servers[(at+1)%len(servers)].URL(), p.adminSeed)
				require.NoError(t, err)
				stream, err := admin.JetStream()
				require.NoError(t, err)
				goesOn := servers[at].Freeze(t)
				return func() {
					defer admin.Close()
					awaitNext(stream)
					goesOn()
				}
			}, place)
		})
	}
}

func (p *programs) movesWithoutALeader(t *testing.T, stops func(leader string, awaitNext func(nats.JetStreamContext)) (comesBack func()), at ...placeOfAnOutage) {
	t.Helper()
	p.awaitEveryCopy(t)
	p.reconnects, p.canStop = true, true
	admin, err := testnats.ConnectSeed(t, p.hub, p.adminSeed, keepsTrying)
	require.NoError(t, err)
	t.Cleanup(admin.Close)
	p.admin = admin
	p.stream, err = admin.JetStream(testnats.MaxWait(t))
	require.NoError(t, err)
	b := startMoveBench(t, p, smallGroup)
	b.partIsAServer = true
	b.outlives(t, b.helper.listeners, func(at rolemove.Decision) func() {
		stream := streamOf(at.Actions[0])
		leader := testnats.AwaitStreamLeader(t, p.stream, stream, "").Cluster.Leader
		t.Logf("%s leads %s and stops", leader, stream)
		comesBack := stops(leader, func(asks nats.JetStreamContext) {
			next := testnats.AwaitStreamLeader(t, asks, stream, leader).Cluster.Leader
			t.Logf("%s leads %s in its place", next, stream)
		})
		return func() {
			comesBack()
			p.awaitEveryCopy(t)
			p.awaitReady(t, "the role service", p.serviceURL)
			p.awaitStores(t, b.here.role)
			p.awaitReady(t, "the listener", p.listener.URL)
			p.awaitReady(t, "the second listener", b.second.listener.URL)
			for _, listener := range []*programs{p, b.second} {
				for _, role := range []string{b.here.role, b.there.role} {
					testwait.Until(t, "a listener to say again who holds "+role, func() (string, bool) {
						status, body := listener.lookup(t, role)
						return fmt.Sprintf("%d %s", status, body), status == http.StatusOK
					})
				}
			}
		}
	}, at...)
}

// TestAGroupServesAgainWhenItsMoverDiesInTheStop starts no other mover until the group serves again. The replicas of the
// role service alone can end the stop.
func TestAGroupServesAgainWhenItsMoverDiesInTheStop(t *testing.T) {
	t.Parallel()
	for _, goal := range bothWays {
		t.Run("to the "+string(goal), func(t *testing.T) {
			t.Parallel()
			b := startMoveBench(t, startSingleHub(t), smallGroup)
			b.helper.replicasEndStops = true
			holder := b.p.newAgent(t, "ses_starts")
			holder.takesRole(t, b.starts)
			if goal == rolelease.SideListener {
				b.goesOn(t)
				b.finishes(t, b.newMover(t, rolelease.SideService))
			}
			b.servesAgain(t, goal, holder)
			b.goesOn(t)
			b.requireNothingLost(t)
		})
	}
}

func (b *moveBench) servesAgain(t *testing.T, goal rolelease.Side, holder *agent) {
	t.Helper()
	for place, is := range map[string]func(rolemove.Decision) bool{
		"right after the stop began": func(d rolemove.Decision) bool { return d.State.Own.Side == roles.GroupMoving },
		"right before it opens the other side": func(d rolemove.Decision) bool {
			return d.State.Own.Side == roles.GroupMoving && d.State.Wants != nil && len(d.Actions) > 0
		},
	} {
		b.goesOn(t)
		last := b.runs(t, b.newMover(t, goal), is)
		require.Empty(t, last.End, "%s", last.Cause)
		stood, leaves := last.State.Own, last.State.Own.From
		b.open = false
		back := testwait.Until(t, "the group to serve again without a mover", func() (roles.Group, bool) {
			g := b.p.group(t, b.group.key)
			return g, g.Number != stood.Number
		})
		t.Logf("on the way to the %s, the mover died %s, and the group stood still for %s", goal, place, time.Since(last.State.StopAt).Round(time.Millisecond))
		require.Equal(t, leaves, back.Side, "the side that serves again")
		require.Zero(t, back.StartedAt, "the move that is under way")
		b.goesOn(t)
		holder = b.startsAgain(t, holder, fmt.Sprintf("ses_starts_%d", back.Number))
		require.Equal(t, back.Number, b.p.group(t, b.group.key).Number, "the number of the group's record after a send and a claim")
	}
	b.finishes(t, b.newMover(t, goal))
}

const nobodyAnswered = 0

const away = 3 * time.Second

func keepsTrying(options *nats.Options) error {
	options.AllowReconnect, options.MaxReconnect, options.ReconnectWait = true, -1, 100*time.Millisecond
	return nil
}

func kills(t *testing.T, process *cmdtest.Process) {
	t.Helper()
	require.NoError(t, process.Cmd.Process.Kill())
	testwait.Receive(t, "the killed process to end", process.Exited)
}

const onTheirWay = 100 * time.Millisecond

func (b *moveBench) killsWithMessagesOnTheirWay(t *testing.T, process *cmdtest.Process, by *programs, out *wayOut, stores bool) {
	t.Helper()
	if stores {
		b.awaitsAWrite(t, by, out)
		time.Sleep(onTheirWay)
	}
	kills(t, process)
	out.loses()
}

func (b *moveBench) awaitsAWrite(t *testing.T, by *programs, out *wayOut) (awaitAccepted func()) {
	t.Helper()
	name := fmt.Sprintf("burst %d", len(b.traffic.single)/burst)
	shut := out.shutsAt(name + " ")
	awaitAccepted = b.traffic.sendsAtOnce(t, by, name, b.here.role, b.there.role)
	testwait.Receive(t, "the part to store a message of "+name, shut)
	return awaitAccepted
}

func standsStill(t *testing.T, process *cmdtest.Process, out *wayOut, awaitAccepted func()) (goesOn func()) {
	t.Helper()
	require.NoError(t, process.Cmd.Process.Signal(syscall.SIGSTOP))
	return func() {
		time.Sleep(away)
		out.opens()
		require.NoError(t, process.Cmd.Process.Signal(syscall.SIGCONT))
		awaitAccepted()
	}
}

type wayOut struct {
	url string

	mu   sync.Mutex
	at   []byte
	shut chan struct{}
	open *opensLater
}

type opensLater struct {
	done chan struct{}
	lost bool
}

func opensNow() *opensLater {
	open := &opensLater{done: make(chan struct{})}
	close(open.done)
	return open
}

func startWayOut(t *testing.T, hub string) *wayOut {
	t.Helper()
	parts, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	out := &wayOut{url: "nats://" + parts.Addr().String(), open: opensNow()}
	t.Cleanup(func() {
		_ = parts.Close()
		out.opens()
	})
	go func() {
		for {
			part, err := parts.Accept()
			if err != nil {
				return
			}
			server, err := net.Dial("tcp", strings.TrimPrefix(hub, "nats://"))
			if err != nil {
				_ = part.Close()
				continue
			}
			go func() {
				_, _ = io.Copy(part, server)
				_ = part.Close()
			}()
			go out.passes(server, part)
		}
	}()
	return out
}

func (w *wayOut) passes(server, part net.Conn) {
	defer func() { _ = server.Close() }()
	sent := make([]byte, 64<<10)
	for {
		n, err := part.Read(sent)
		open := w.opening(sent[:n])
		<-open.done
		if open.lost {
			return
		}
		if _, failed := server.Write(sent[:n]); err != nil || failed != nil {
			return
		}
	}
}

func (w *wayOut) opening(sent []byte) *opensLater {
	w.mu.Lock()
	defer w.mu.Unlock()
	if len(w.at) > 0 && bytes.Contains(sent, w.at) {
		w.at, w.open = nil, &opensLater{done: make(chan struct{})}
		close(w.shut)
	}
	return w.open
}

func (w *wayOut) shutsAt(words string) <-chan struct{} {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.at, w.shut = []byte(words), make(chan struct{})
	return w.shut
}

func (w *wayOut) opens() { w.ends(false) }

func (w *wayOut) loses() { w.ends(true) }

func (w *wayOut) ends(lost bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	select {
	case <-w.open.done:
	default:
		w.open.lost = lost
		close(w.open.done)
		w.open = opensNow()
	}
}

func streamOf(a rolemove.Action) string {
	store := a.Cutoff.Store
	if a.Kind == rolemove.ActionCopy {
		store = a.Copy.Cutoff.Store
	}
	switch store.Kind {
	case rolemove.StoreLog:
		return bus.Stream
	case rolemove.StoreMailbox:
		return topology.RoleMailStream(store.Number).Name()
	case rolemove.StoreClaims:
		return "KV_" + bus.RoleClaimBucket
	}
	return "KV_" + bus.RoleLeasesBucket
}

type placeOfAnOutage struct {
	name string
	is   func(rolemove.Decision) bool
}

var (
	duringTheCopying = placeOfAnOutage{"during the copying", func(d rolemove.Decision) bool {
		return d.State.Step == rolemove.StepAhead && d.Actions[0].Kind == rolemove.ActionCopy
	}}
	rightBeforeTheStop = placeOfAnOutage{"right before the stop", beginsTheStop}
	insideTheStop      = placeOfAnOutage{"inside the stop", func(d rolemove.Decision) bool {
		return d.State.Own.Side == roles.GroupMoving && d.Actions[0].Kind == rolemove.ActionCutoff
	}}
)

func (p *programs) awaitStores(t *testing.T, role string) {
	t.Helper()
	asks := p.newDispatch(t)
	testwait.Until(t, "the role service to have its stores again", func() (string, bool) {
		message, err := asks.ask(t, asks.question(t, role))
		if err != nil {
			return err.Error(), false
		}
		answer, err := native.DecodeRoleLeaseRead(message.Data)
		return fmt.Sprintf("%+v %v", answer, err), err == nil && answer.Result != native.LeaseResultUnavailable
	})
}

func beginsTheStop(d rolemove.Decision) bool {
	return d.Actions[0].Kind == rolemove.ActionNote && d.Actions[0].Note.Record.Side == roles.GroupMoving
}

func (b *moveBench) outlives(t *testing.T, others []*programs, stops func(at rolemove.Decision) (comesBack func()), at ...placeOfAnOutage) {
	t.Helper()
	every := b.helper.listeners
	for _, goal := range bothWays {
		b.goesOn(t)
		places := at
		for end := (rolemove.Decision{}); end.End != rolemove.EndDone; {
			b.awaitBack(t)
			b.helper.listeners = every
			end = b.runs(t, b.newMover(t, goal), func(d rolemove.Decision) bool {
				switch {
				case len(d.Actions) == 0 || len(places) == 0:
					return false
				case b.back != nil:
					return beginsTheStop(d)
				case places[0].is(d):
					t.Logf("on the way to the %s, the part stops %s at %s", goal, places[0].name, time.Now().UTC().Format("05.000"))
					b.helper.listeners = others
					b.stopsAPart(t, func() func() { return stops(d) })
					places = places[1:]
				}
				return false
			})
			t.Logf("the mover to the %s ends at %s: %q %s", goal, time.Now().UTC().Format("05.000"), end.End, end.Cause)
			require.Contains(t, []rolemove.EndReason{"", rolemove.EndDone, rolemove.EndStops, rolemove.EndUnanswered, rolemove.EndHolderLost}, end.End, "%s", end.Cause)
			require.False(t, end.End == rolemove.EndDone && end.Alarm, "%s", end.Cause)
		}
		b.awaitBack(t)
		b.helper.listeners = every
		require.Empty(t, places, "the places at which the part has not stopped on the way to the %s", goal)
		t.Logf("AID the part is back at %s", time.Now().UTC().Format("05.000"))
		b.finishes(t, b.newMover(t, goal))
		t.Logf("AID the next mover ended at %s", time.Now().UTC().Format("05.000"))
	}
	b.goesOn(t)
	t.Logf("AID the lines went on at %s", time.Now().UTC().Format("05.000"))
	defer func() { t.Logf("AID all is there at %s", time.Now().UTC().Format("05.000")) }()
	t.Logf("%d calls met an outage and were sent again", b.traffic.unanswered.Load())
	b.requireNothingLost(t)
}

func (b *moveBench) stopsAPart(t *testing.T, stops func() (comesBack func())) {
	t.Helper()
	began := time.Now()
	b.traffic.outages.Add(1)
	if b.partIsAServer {
		b.traffic.serversAway = append(b.traffic.serversAway, span{from: began})
	}
	comesBack, back := stops(), make(chan struct{})
	b.back = back
	go func() {
		defer close(back)
		comesBack()
		b.traffic.outages.Add(1)
		if b.partIsAServer {
			b.traffic.serversAway[len(b.traffic.serversAway)-1].until = time.Now()
		}
		t.Logf("the part was away for %s until %s", time.Since(began).Round(time.Millisecond), time.Now().UTC().Format("05.000"))
	}()
}

func (b *moveBench) awaitBack(t *testing.T) {
	t.Helper()
	if b.back != nil {
		testwait.Receive(t, "the part that stopped to be back", b.back)
		b.back = nil
	}
}

func (f *traffic) metAnOutage(before int64) bool { return before%2 == 1 || f.outages.Load() != before }

func (f *traffic) beats(t *testing.T, a *agent) bool {
	t.Helper()
	for {
		before := f.outages.Load()
		status, body := a.by.heartbeat(t, a.session)
		if status == http.StatusOK {
			require.Contains(t, rolesNamed(t, body), a.role, "the roles that a heartbeat of %s names", a.identity)
			return true
		}
		if !f.metAnOutage(before) {
			t.Errorf("a heartbeat of %s answered %d %s", a.identity, status, body)
			return false
		}
		f.unanswered.Add(1)
		select {
		case <-f.stop:
			return false
		case <-time.After(sendPace):
		}
	}
}

func withoutDeadline(t *testing.T) context.Context {
	t.Helper()
	test := testwait.Context(t)
	ctx, cancel := context.WithCancel(context.WithoutCancel(test))
	t.Cleanup(cancel)
	context.AfterFunc(test, cancel)
	return ctx
}
