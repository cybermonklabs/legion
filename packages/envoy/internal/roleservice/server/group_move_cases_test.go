package server_test

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/natscred"
)

const sendPace = 250 * time.Millisecond

func TestEachRoleMessageReachesItsHolderOnceWhileItsGroupMovesThereAndBack(t *testing.T) {
	t.Parallel()
	p := startPrograms(t)
	second := p.startSecondListener(t)
	here, there, free := p.newAgent(t, "ses_here"), second.newAgent(t, "ses_there"), p.role(openProject)
	here.takesRole(t, p.role(openProject))
	there.takesRole(t, p.role(openProject))

	traffic := newTraffic(t)
	for _, role := range []string{here.role, there.role, free} {
		traffic.sends(t, p, role)
		traffic.sends(t, second, role)
	}
	traffic.watches(t, here, p, second)
	traffic.watches(t, there, p, second)
	mover := &groupMover{
		p: p, listeners: []*programs{p, second}, agents: []*agent{here, there}, roles: []string{here.role, there.role, free}, inFlight: traffic.open.Load,
	}

	for _, side := range []roles.GroupSide{roles.GroupService, roles.GroupListener} {
		traffic.goesOn(t, here, there)
		there.leaves(t)
		mover.awaitNothingUnconfirmed(t)
		traffic.goesOn(t, here)
		mover.away = []*agent{there}
		mover.moves(t, side)
	}
	traffic.goesOn(t, here, there)
	traffic.ends()

	late := second.newAgent(t, "ses_late")
	late.takesRole(t, free)
	mover.agents = append(mover.agents, late)
	traffic.requireEachOnce(t, mover)
}

func TestAListenerThatComesBackAfterTheMoveReadsBeforeItSendsAgain(t *testing.T) {
	t.Parallel()
	p := startPrograms(t)
	second := p.startSecondListener(t)
	here, there := p.newAgent(t, "ses_here"), second.newAgent(t, "ses_there")
	here.takesRole(t, p.role(openProject))
	there.takesRole(t, p.role(openProject))

	traffic := newTraffic(t)
	traffic.sends(t, p, here.role)
	traffic.sends(t, p, there.role)
	traffic.watches(t, here, p)
	mover := &groupMover{
		p: p, listeners: []*programs{p}, agents: []*agent{here, there}, roles: []string{here.role, there.role}, inFlight: traffic.open.Load,
	}

	for _, side := range []roles.GroupSide{roles.GroupService, roles.GroupListener} {
		traffic.goesOn(t, here, there)
		there.leaves(t)
		mover.awaitNothingUnconfirmed(t)
		second.listener.Terminate(t)
		second.listener.WaitExit(t, "SIGTERM")
		traffic.goesOn(t, here)
		mover.moves(t, side)
		there.listens(t)
		second.startsOnSecondMachine(t)
		there.beats(t, second)
		there.isHolder(t, second)
	}
	traffic.goesOn(t, here, there)
	traffic.ends()
	traffic.requireEachOnce(t, mover)
}

// startSecondListener starts a listener on another machine. What it returns speaks to that one.
func (p *programs) startSecondListener(t *testing.T) *programs {
	t.Helper()
	second := *p
	second.startsOnSecondMachine(t)
	return &second
}

func (p *programs) startsOnSecondMachine(t *testing.T) {
	t.Helper()
	p.startListener(t, "ENVOY_MACHINE_ID="+secondMachine, natscred.ServiceTokenFileEnvVar+"="+p.tokenFile(t, secondAccount, hubAudience, ""))
}

// agent is a session with today's client. It keeps each role message that it is sent, in order.
type agent struct {
	*session
	by    *programs
	role  string
	epoch uint64
	heard *nats.Subscription

	mu   sync.Mutex
	kept []relayed
}

func (p *programs) newAgent(t *testing.T, sessionID string) *agent {
	t.Helper()
	return p.newAgentAs(t, sessionID, openWorkerAccount, daemonAccount)
}

func (p *programs) newAgentAs(t *testing.T, sessionID, account, registrar string) *agent {
	t.Helper()
	a := &agent{session: p.newSession(t, sessionID, account, registrar), by: p}
	a.process, a.modes = "epoch-1", []string{"aside", "btw", "steer"}
	a.listens(t)
	a.beats(t, p)
	return a
}

func (a *agent) listens(t *testing.T) {
	t.Helper()
	var err error
	a.heard, err = a.conn.Subscribe(bus.DeliverSubject(a.identity), func(message *nats.Msg) {
		if message.Header.Get(bus.ConnectionProbeHeader) == "" {
			frame := relayed{sequence: message.Header.Get(bus.RelayHeaderStreamSeq)}
			if err := json.Unmarshal(message.Data, &frame.item); err != nil {
				t.Errorf("%s was sent %s: %v", a.identity, message.Data, err)
			}
			a.mu.Lock()
			a.kept = append(a.kept, frame)
			a.mu.Unlock()
		}
		_ = message.Respond([]byte(bus.RelayReplyDone))
	})
	require.NoError(t, err)
	require.NoError(t, a.conn.FlushWithContext(testnats.Context(t)))
}

func (a *agent) leaves(t *testing.T) {
	t.Helper()
	require.NoError(t, a.heard.Drain())
	testwait.Eventually(t, a.identity+" to have left", func() bool { return !a.heard.IsValid() })
	require.NoError(t, a.conn.FlushWithContext(testnats.Context(t)))
}

func (a *agent) mail() []relayed {
	a.mu.Lock()
	defer a.mu.Unlock()
	return slices.Clone(a.kept)
}

func (a *agent) getsMore(t *testing.T, than int) {
	t.Helper()
	testwait.Eventually(t, a.identity+" to get more of the messages to "+a.role, func() bool { return len(a.mail()) > than || t.Failed() })
}

func (a *agent) takesRole(t *testing.T, role string) {
	t.Helper()
	a.role, a.epoch = role, a.by.takes(t, a.session, role)
}

func (a *agent) beats(t *testing.T, by *programs) {
	t.Helper()
	status, body := by.heartbeat(t, a.session)
	require.Equal(t, http.StatusOK, status, "%s", body)
	if a.role != "" {
		require.Contains(t, rolesNamed(t, body), a.role, "the roles that a heartbeat of %s names", a.identity)
	}
}

// isHolder asks a listener who holds the role of the agent, again while the answer is "try again".
func (a *agent) isHolder(t *testing.T, by *programs) {
	t.Helper()
	testwait.Until(t, "a listener to say who holds "+a.role, func() (string, bool) {
		status, body := by.lookup(t, a.role)
		return string(body), status != http.StatusServiceUnavailable
	})
	by.requireHolder(t, a.role, a.session, a.epoch)
}

// awaitConfirmed returns up to where the log counts the messages of the agent as read, once that covers each one that it got.
func (a *agent) awaitConfirmed(t *testing.T) uint64 {
	t.Helper()
	consumer, ok := bus.SessionConsumerName(a.identity)
	require.True(t, ok)
	return testwait.Until(t, "the log to count what "+a.identity+" got as read", func() (uint64, bool) {
		last := uint64(0)
		for _, frame := range a.mail() {
			sequence, err := strconv.ParseUint(frame.sequence, 10, 64)
			require.NoError(t, err)
			last = max(last, sequence)
		}
		info, err := a.by.stream.ConsumerInfo(bus.Stream, consumer)
		require.NoError(t, err)
		return info.AckFloor.Stream, info.AckFloor.Stream >= last
	})
}

// awaitNothingPending returns once the listener has nothing left to do for the agent.
func (a *agent) awaitNothingPending(t *testing.T) {
	t.Helper()
	consumer, ok := bus.SessionConsumerName(a.identity)
	require.True(t, ok)
	testwait.Until(t, "the listener to end each message to "+a.identity, func() (string, bool) {
		info, err := a.by.stream.ConsumerInfo(bus.Stream, consumer)
		require.NoError(t, err)
		return fmt.Sprintf("%d not sent, %d not ended, read up to %d", info.NumPending, info.NumAckPending, info.AckFloor.Stream), info.NumPending == 0 && info.NumAckPending == 0
	})
}

// awaitNothingUnconfirmed returns once both sides know of each message that an agent got.
func (m *groupMover) awaitNothingUnconfirmed(t *testing.T) {
	t.Helper()
	for _, agent := range m.agents {
		agent.awaitConfirmed(t)
	}
	m.unreadAtTheService(t)
}

// traffic is what goes on beside a move: each sender sends to one role through one listener, each message after the
// answer to the one before it, and each watcher asks who holds a role.
type traffic struct {
	lines []*line
	stop  chan struct{}
	ended sync.Once
	done  sync.WaitGroup
	open  atomic.Int64
	again atomic.Int64
}

type line struct {
	role, name string
	accepted   atomic.Int64
}

func newTraffic(t *testing.T) *traffic {
	f := &traffic{stop: make(chan struct{})}
	t.Cleanup(f.ends)
	return f
}

func (l *line) words(n int64) string { return fmt.Sprintf("%s: %d", l.name, n) }

func (f *traffic) repeats(act func() (goesOn bool)) {
	f.done.Go(func() {
		pace := time.NewTicker(sendPace)
		defer pace.Stop()
		for act() {
			select {
			case <-f.stop:
				return
			case <-pace.C:
			}
		}
	})
}

// call does one act, and does it again each time that the answer is "try again". It is false if the traffic ended first.
func (f *traffic) call(do func() (int, []byte)) (status int, body []byte, answered bool) {
	pace := time.NewTicker(sendPace)
	defer pace.Stop()
	for {
		f.open.Add(1)
		status, body := do()
		f.open.Add(-1)
		if status != http.StatusServiceUnavailable {
			return status, body, true
		}
		f.again.Add(1)
		select {
		case <-f.stop:
			return status, body, false
		case <-pace.C:
		}
	}
}

func (f *traffic) sends(t *testing.T, by *programs, role string) {
	t.Helper()
	l := &line{role: role, name: fmt.Sprintf("line %d", len(f.lines))}
	f.lines = append(f.lines, l)
	f.repeats(func() bool {
		item := messageOf(by.open)(t, role)
		item.PayloadSummary = l.words(l.accepted.Load())
		status, body, answered := f.call(func() (int, []byte) { return by.publish(t, by.open, item) })
		if !answered {
			return false
		}
		if status != http.StatusOK && status != http.StatusAccepted {
			t.Errorf("a send to %s answered %d %s", role, status, body)
			return false
		}
		l.accepted.Add(1)
		return true
	})
}

func (f *traffic) watches(t *testing.T, a *agent, by ...*programs) {
	t.Helper()
	f.repeats(func() bool {
		a.beats(t, a.by)
		for _, listener := range by {
			status, body, answered := f.call(func() (int, []byte) { return listener.lookup(t, a.role) })
			if !answered {
				return false
			}
			var found listenerwire.RoleHolder
			if status != http.StatusOK || json.Unmarshal(body, &found) != nil || found.Holder != a.identity || found.HolderEpoch != a.epoch {
				t.Errorf("a question for the holder of %s answered %d %s, want %s with epoch %d", a.role, status, body, a.identity, a.epoch)
				return false
			}
		}
		return true
	})
}

// goesOn returns once each sender has had three more messages accepted, and each of these agents has got one of them.
func (f *traffic) goesOn(t *testing.T, agents ...*agent) {
	t.Helper()
	for _, a := range agents {
		defer a.getsMore(t, len(a.mail()))
	}
	from := make([]int64, len(f.lines))
	for i, l := range f.lines {
		from[i] = l.accepted.Load()
	}
	for i, l := range f.lines {
		testwait.Until(t, "three more messages to "+l.role+" to be accepted", func() (string, bool) {
			more := l.accepted.Load() - from[i]
			return fmt.Sprintf("%d more", more), more >= 3 || t.Failed()
		})
	}
	if t.Failed() {
		t.FailNow()
	}
}

func (f *traffic) ends() {
	f.ended.Do(func() { close(f.stop) })
	f.done.Wait()
}

// requireEachOnce holds that each agent got each message that was accepted for its role, once and in the order of its
// sender. It ends at the first wrong message, or once nothing is left in the log that an agent can still get.
func (f *traffic) requireEachOnce(t *testing.T, m *groupMover) {
	t.Helper()
	defer func() {
		for _, a := range m.agents {
			if t.Failed() {
				t.Logf("%s got, each with its place in the log: %s", a.identity, a.heardSoFar())
			}
		}
	}()
	sent := map[string]int64{}
	for _, l := range f.lines {
		sent[l.name] = l.accepted.Load()
	}
	read := testwait.Until(t, "each agent to get each message to its role", func() (map[string]reading, bool) {
		all, complete, wrong := map[string]reading{}, true, false
		for _, a := range m.agents {
			r := a.reads(t, f.wanted(a))
			all[a.identity], complete, wrong = r, complete && len(r.Missing) == 0, wrong || len(r.Twice)+len(r.Late)+len(r.Stray) > 0
		}
		return all, complete || wrong
	})
	requireOnceInOrder(t, read)
	m.awaitNothingUnread(t)
	for _, a := range m.agents {
		read[a.identity] = a.reads(t, f.wanted(a))
	}
	requireOnceInOrder(t, read)
	for _, a := range m.agents {
		a.awaitNothingPending(t)
	}
	t.Logf("accepted by sender: %v, and %d answers were \"try again\"", sent, f.again.Load())
}

// wanted are the messages that were accepted for the role of an agent.
func (f *traffic) wanted(a *agent) map[string]bool {
	want := map[string]bool{}
	for _, l := range f.lines {
		if l.role == a.role {
			for n := range l.accepted.Load() {
				want[l.words(n)] = true
			}
		}
	}
	return want
}

// reading is what became of the messages that an agent had to get. Late are those behind a later one of their sender.
type reading struct{ Missing, Twice, Late, Stray []string }

func (a *agent) heardSoFar() string {
	var heard strings.Builder
	for _, frame := range a.mail() {
		fmt.Fprintf(&heard, "%s@%s, ", strings.TrimPrefix(frame.item.PayloadSummary, "line "), frame.sequence)
	}
	return heard.String()
}

func (a *agent) reads(t *testing.T, want map[string]bool) reading {
	t.Helper()
	places, newest := map[string]string{}, map[string]int{}
	var read reading
	for _, frame := range a.mail() {
		words := frame.item.PayloadSummary
		if role := strings.TrimPrefix(frame.item.Topic, contracts.RoleTopicPrefix); role != a.role {
			read.Stray = append(read.Stray, fmt.Sprintf("%q to %s", words, role))
		}
		if !want[words] {
			continue
		}
		if at, got := places[words]; got {
			if at != frame.sequence {
				read.Twice = append(read.Twice, fmt.Sprintf("%q on %s and %s", words, at, frame.sequence))
			}
			continue
		}
		places[words] = frame.sequence
		sender, number, _ := strings.Cut(words, ": ")
		n, err := strconv.Atoi(number)
		require.NoError(t, err)
		if n < newest[sender] {
			read.Late = append(read.Late, fmt.Sprintf("%q after %d", words, newest[sender]))
		}
		newest[sender] = max(newest[sender], n)
	}
	for _, words := range slices.Sorted(maps.Keys(want)) {
		if places[words] == "" {
			read.Missing = append(read.Missing, words)
		}
	}
	return read
}

func requireOnceInOrder(t *testing.T, read map[string]reading) {
	t.Helper()
	for agent, r := range read {
		require.Empty(t, r.Stray, "the messages to other roles that %s got", agent)
		require.Empty(t, r.Twice, "the messages that %s got twice", agent)
		require.Empty(t, r.Late, "the messages that %s got behind a later one of the same sender", agent)
	}
}
