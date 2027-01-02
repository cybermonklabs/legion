package server_test

import (
	"cmp"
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
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/natscred"
)

const sendPace = 250 * time.Millisecond

func TestAListenerThatComesBackAfterTheMoveReadsBeforeItSendsAgain(t *testing.T) {
	t.Parallel()
	b := startStillBench(t, startSingleHub(t), allOtherRoles)
	b.helper.listeners = []*programs{b.p}
	b.traffic.sends(t, b.p, b.here.role)
	b.traffic.sends(t, b.p, b.there.role)
	b.traffic.watches(t, b.here, b.p)

	for _, goal := range bothWays {
		b.goesOn(t)
		b.there.leaves(t)
		b.helper.awaitNothingUnconfirmed(t)
		b.second.listener.Terminate(t)
		b.second.listener.WaitExit(t, "SIGTERM")
		b.traffic.goesOn(t, b.here)
		b.finishes(t, b.newMover(t, goal))
		b.there.listens(t)
		b.second.startsOnSecondMachine(t)
		b.there.beats(t, b.second)
		b.there.isHolder(t, b.second)
	}
	b.goesOn(t)
	b.requireNothingLost(t)
}

func (p *programs) startSecondListener(t *testing.T) *programs {
	t.Helper()
	second := *p
	second.startsOnSecondMachine(t)
	return &second
}

func (p *programs) startsOnSecondMachine(t *testing.T) {
	t.Helper()
	p.startListener(t, "NATS_URLS="+cmp.Or(p.secondHub, p.hub), "ENVOY_MACHINE_ID="+secondMachine, natscred.ServiceTokenFileEnvVar+"="+p.tokenFile(t, secondAccount, hubAudience, ""))
}

type agent struct {
	*session
	by    *programs
	role  string
	epoch uint64
	heard *nats.Subscription
	stops []span

	mu    sync.Mutex
	kept  []relayed
	waits bool
	owed  []*nats.Msg

	leaving   bool
	takesUpTo uint64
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

type span struct{ from, until time.Time }

func (s span) meets(from, until time.Time) bool {
	return !until.Before(s.from) && (s.until.IsZero() || !from.After(s.until))
}

func (a *agent) stopsServing(from time.Time) {
	if n := len(a.stops); n == 0 || !a.stops[n-1].until.IsZero() {
		a.stops = append(a.stops, span{from: from})
	}
}

func (a *agent) servesAgain() {
	if n := len(a.stops); n > 0 && a.stops[n-1].until.IsZero() {
		a.stops[n-1].until = time.Now()
	}
}

func (a *agent) listens(t *testing.T) {
	t.Helper()
	a.mu.Lock()
	a.leaving = false
	a.mu.Unlock()
	var err error
	a.heard, err = a.conn.Subscribe(bus.DeliverSubject(a.identity), func(message *nats.Msg) {
		if message.Header.Get(bus.ConnectionProbeHeader) == "" {
			frame := relayed{sequence: message.Header.Get(bus.RelayHeaderStreamSeq), storedAt: message.Header.Get(bus.RelayHeaderStoredAt), cameAt: time.Now()}
			if err := json.Unmarshal(message.Data, &frame.item); err != nil {
				t.Errorf("%s was sent %s: %v", a.identity, message.Data, err)
			}
			if a.keeps(t, frame, message) {
				return
			}
		}
		_ = message.Respond([]byte(bus.RelayReplyDone))
	})
	require.NoError(t, err)
	require.NoError(t, a.conn.FlushWithContext(testnats.Context(t)))
}

func (a *agent) keeps(t *testing.T, frame relayed, message *nats.Msg) (withoutAnswer bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.leaving && frame.place(t) > a.takesUpTo {
		return true
	}
	a.kept = append(a.kept, frame)
	if a.waits {
		a.owed = append(a.owed, message)
	}
	return a.waits
}

func (a *agent) waitsWithItsAnswers(t *testing.T) {
	t.Helper()
	a.mu.Lock()
	a.waits = true
	a.mu.Unlock()
	testwait.Eventually(t, a.identity+" to owe the answer to a message", func() bool {
		a.mu.Lock()
		defer a.mu.Unlock()
		return len(a.owed) > 0
	})
}

func (a *agent) answers() {
	a.mu.Lock()
	owed := a.owed
	a.owed, a.waits = nil, false
	a.mu.Unlock()
	for _, message := range owed {
		_ = message.Respond([]byte(bus.RelayReplyDone))
	}
}

func (a *agent) leaves(t *testing.T) {
	t.Helper()
	a.mu.Lock()
	a.leaving, a.takesUpTo = true, newestPlace(t, a.kept)
	a.mu.Unlock()
	a.awaitConfirmed(t)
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

func (a *agent) isHolder(t *testing.T, by *programs) {
	t.Helper()
	testwait.Until(t, "a listener to say who holds "+a.role, func() (string, bool) {
		status, body := by.lookup(t, a.role)
		return string(body), status != http.StatusServiceUnavailable
	})
	by.requireHolder(t, a.role, a.session, a.epoch)
}

func (a *agent) confirmed() (uint64, error) {
	consumer, _ := bus.SessionConsumerName(a.identity)
	info, err := a.by.stream.ConsumerInfo(bus.Stream, consumer)
	if err != nil {
		return 0, fmt.Errorf("read how far %s has confirmed: %w", a.identity, err)
	}
	return info.AckFloor.Stream, nil
}

func (f relayed) place(t *testing.T) uint64 {
	t.Helper()
	place, err := strconv.ParseUint(f.sequence, 10, 64)
	if err != nil {
		t.Errorf("the relay named no place in the log for %q: %v", f.item.PayloadSummary, err)
	}
	return place
}

func newestPlace(t *testing.T, mail []relayed) uint64 {
	t.Helper()
	newest := uint64(0)
	for _, frame := range mail {
		newest = max(newest, frame.place(t))
	}
	return newest
}

func (a *agent) awaitConfirmed(t *testing.T) uint64 {
	t.Helper()
	return testwait.Until(t, "the log to count what "+a.identity+" got as read", func() (uint64, bool) {
		last := newestPlace(t, a.mail())
		floor, err := a.confirmed()
		require.NoError(t, err)
		return floor, floor >= last
	})
}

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

func (m *groupMover) awaitNothingUnconfirmed(t *testing.T) {
	t.Helper()
	for _, agent := range m.agents {
		agent.awaitConfirmed(t)
	}
	m.unreadAtTheService(t)
}

type traffic struct {
	pace    time.Duration
	lines   []*line
	single  []*line
	stop    chan struct{}
	ended   sync.Once
	done    sync.WaitGroup
	again   atomic.Int64
	longest atomic.Int64

	serversAway []span

	outages, unanswered atomic.Int64
	refusals            sync.Map
}

type line struct {
	role, name string
	accepted   atomic.Int64
}

func newTraffic(t *testing.T, pace time.Duration) *traffic {
	f := &traffic{pace: pace, stop: make(chan struct{})}
	t.Cleanup(f.ends)
	return f
}

func (l *line) words(n int64) string { return fmt.Sprintf("%s: %d", l.name, n) }

func (f *traffic) repeats(act func() (goesOn bool)) {
	f.done.Go(func() {
		pace := time.NewTicker(f.pace)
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

func (f *traffic) call(do func() (int, []byte)) (status int, body []byte, answered bool) {
	pace := time.NewTicker(sendPace)
	defer pace.Stop()
	asked := time.Now()
	for {
		before := f.outages.Load()
		status, body := do()
		f.waited(time.Since(asked))
		if status != http.StatusServiceUnavailable && status != nobodyAnswered {
			return status, body, true
		}
		if f.metAnOutage(before) {
			f.unanswered.Add(1)
		} else {
			f.again.Add(1)
			f.refused(body)
		}
		select {
		case <-f.stop:
			return status, body, false
		case <-pace.C:
		}
	}
}

func (f *traffic) waited(wait time.Duration) {
	for {
		longest := f.longest.Load()
		if int64(wait) <= longest || f.longest.CompareAndSwap(longest, int64(wait)) {
			return
		}
	}
}

type refusal struct {
	times       atomic.Int64
	first, last atomic.Int64
}

func (f *traffic) refused(body []byte) {
	noted, _ := f.refusals.LoadOrStore(string(body), &refusal{})
	r, now := noted.(*refusal), time.Now().UnixMilli()
	r.times.Add(1)
	r.first.CompareAndSwap(0, now)
	r.last.Store(now)
}

func (f *traffic) sends(t *testing.T, by *programs, role string) {
	t.Helper()
	l := &line{role: role, name: fmt.Sprintf("line %d", len(f.lines))}
	f.lines = append(f.lines, l)
	f.repeats(func() bool { return f.sendsNext(t, by, l) })
}

func (f *traffic) sendsNext(t *testing.T, by *programs, l *line) (accepted bool) {
	t.Helper()
	item := messageOf(by.open)(t, l.role)
	item.PayloadSummary = l.words(l.accepted.Load())
	status, body, answered := f.call(func() (int, []byte) { return by.publish(t, by.open, item) })
	if !answered {
		return false
	}
	if status != http.StatusOK && status != http.StatusAccepted {
		t.Errorf("a send to %s answered %d %s", l.role, status, body)
		return false
	}
	l.accepted.Add(1)
	return true
}

const burst = 16

func (f *traffic) sendsAtOnce(t *testing.T, by *programs, name string, roles ...string) (awaitAccepted func()) {
	t.Helper()
	var sends sync.WaitGroup
	for n := range burst {
		l := &line{role: roles[n%len(roles)], name: fmt.Sprintf("%s message %d", name, n)}
		f.single = append(f.single, l)
		sends.Add(1)
		f.done.Go(func() {
			defer sends.Done()
			f.sendsNext(t, by, l)
		})
	}
	return sends.Wait
}

func (f *traffic) watches(t *testing.T, a *agent, by ...*programs) {
	t.Helper()
	f.repeats(func() bool {
		if !f.beats(t, a) {
			return false
		}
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
			r := f.reads(t, a, m.openings)
			all[a.identity], complete, wrong = r, complete && len(r.Missing) == 0, wrong || len(r.Twice)+len(r.Late)+len(r.Stray) > 0
		}
		return all, complete || wrong
	})
	requireOnceInOrder(t, read)
	m.awaitNothingUnread(t)
	for _, a := range m.agents {
		read[a.identity] = f.reads(t, a, m.openings)
		t.Logf("%s got again: %q", a.identity, read[a.identity].Again)
		t.Logf("%s got late what was on its way as a server stopped: %q", a.identity, read[a.identity].CutOff)
	}
	requireOnceInOrder(t, read)
	for _, a := range m.agents {
		a.awaitNothingPending(t)
	}
	t.Logf("accepted by sender: %v, %d answers were \"try again\", and the longest call took %s with every try", sent, f.again.Load(), time.Duration(f.longest.Load()).Round(time.Millisecond))
	f.refusals.Range(func(body, noted any) bool {
		r := noted.(*refusal)
		t.Logf("accepted not: %d times from %s to %s: %s", r.times.Load(), time.UnixMilli(r.first.Load()).UTC().Format("05.000"), time.UnixMilli(r.last.Load()).UTC().Format("05.000"), body)
		return true
	})
}

func (f *traffic) reads(t *testing.T, a *agent, openings []opening) reading {
	t.Helper()
	r := a.reads(t, f.wanted(a), openings, f.serversAway)
	if f.outages.Load() > 0 {
		r.Again, r.Twice = append(r.Again, r.Twice...), nil
	}
	return r
}

func (f *traffic) wanted(a *agent) map[string]bool {
	want := map[string]bool{}
	for _, l := range slices.Concat(f.lines, f.single) {
		if l.role == a.role {
			for n := range l.accepted.Load() {
				want[l.words(n)] = true
			}
		}
	}
	return want
}

type reading struct{ Missing, Twice, Again, Late, CutOff, Stray []string }

type opening struct {
	confirmed map[string]uint64
	heard     map[string]int
}

type arrival struct {
	at       int
	time     time.Time
	sequence uint64
	openings int
}

func (a *agent) unconfirmedAt(openings []opening, got arrival) (after int, unconfirmed bool) {
	for i, o := range openings[got.openings:] {
		if got.at < o.heard[a.identity] && got.sequence > o.confirmed[a.identity] {
			return got.openings + i + 1, true
		}
	}
	return 0, false
}

func (a *agent) heardSoFar() string {
	var heard strings.Builder
	for _, frame := range a.mail() {
		fmt.Fprintf(&heard, "%s@%s, ", strings.TrimPrefix(frame.item.PayloadSummary, "line "), frame.sequence)
	}
	return heard.String()
}

func (a *agent) reads(t *testing.T, want map[string]bool, openings []opening, serversAway []span) reading {
	t.Helper()
	places, newest := map[string]arrival{}, map[string]int{}
	var read reading
	for at, frame := range a.mail() {
		words := frame.item.PayloadSummary
		if role := strings.TrimPrefix(frame.item.Topic, contracts.RoleTopicPrefix); role != a.role {
			read.Stray = append(read.Stray, fmt.Sprintf("%q to %s", words, role))
		}
		if !want[words] {
			continue
		}
		sequence, err := strconv.ParseUint(frame.sequence, 10, 64)
		require.NoError(t, err)
		if before, got := places[words]; got {
			if before.sequence == sequence {
				continue
			}
			twice := fmt.Sprintf("%q on %d and %d", words, before.sequence, sequence)
			if after, unconfirmed := a.unconfirmedAt(openings, before); unconfirmed {
				places[words] = arrival{at: at, sequence: sequence, openings: after}
				read.Again = append(read.Again, twice)
				continue
			}
			read.Twice = append(read.Twice, twice)
			continue
		}
		places[words] = arrival{at: at, time: frame.cameAt, sequence: sequence}
		sender, number, _ := strings.Cut(words, ": ")
		n, err := strconv.Atoi(number)
		require.NoError(t, err)
		if n < newest[sender] {
			stored, err := time.Parse(time.RFC3339Nano, frame.storedAt)
			require.NoError(t, err)
			inOrder, overtaken := true, frame.cameAt
			for over := n + 1; over <= newest[sender]; over++ {
				if before, got := places[fmt.Sprintf("%s: %d", sender, over)]; got {
					inOrder = inOrder && sequence < before.sequence
					if before.time.Before(overtaken) {
						overtaken = before.time
					}
				}
			}
			cutOff := slices.ContainsFunc(serversAway, func(s span) bool { return s.meets(stored, overtaken) })
			stopped := slices.ContainsFunc(a.stops, func(s span) bool { return s.meets(time.UnixMilli(frame.item.IssuedAt), stored) })
			late := fmt.Sprintf("%q on %d after %d, stored at %s", words, sequence, newest[sender], stored.Format("05.000"))
			if inOrder && cutOff && !stopped {
				read.CutOff = append(read.CutOff, late)
			} else {
				read.Late = append(read.Late, late)
			}
			continue
		}
		newest[sender] = n
	}
	for _, words := range slices.Sorted(maps.Keys(want)) {
		if _, got := places[words]; !got {
			read.Missing = append(read.Missing, words)
		}
	}
	return read
}

func TestALateMessageFailsWhereAMoveCanHaveAPartInIt(t *testing.T) {
	t.Parallel()
	at := func(seconds int) time.Time { return time.Date(2027, time.January, 1, 0, 0, seconds, 0, time.UTC) }
	away := []span{{from: at(6), until: at(8)}}
	for name, c := range map[string]struct {
		lateOn      uint64
		overtakenAt int
		serversAway []span
		stops       []span
		late        bool
	}{
		"a server stopped before it was overtaken": {lateOn: 11, overtakenAt: 7, serversAway: away},
		"no server stopped":                        {lateOn: 11, overtakenAt: 7, late: true},
		"a server stopped once it was overtaken":   {lateOn: 11, overtakenAt: 5, serversAway: away, late: true},
		"a server was back before it was stored":   {lateOn: 11, overtakenAt: 7, serversAway: []span{{from: at(1), until: at(3)}}, late: true},
		"the log has it behind what overtook it":   {lateOn: 13, overtakenAt: 7, serversAway: away, late: true},
		"its role was stopped as it was sent":      {lateOn: 11, overtakenAt: 7, serversAway: away, stops: []span{{from: at(2), until: at(4)}}, late: true},
		"its role is stopped still":                {lateOn: 11, overtakenAt: 7, serversAway: away, stops: []span{{from: at(2)}}, late: true},
		"its role served again before it was sent": {lateOn: 11, overtakenAt: 7, serversAway: away, stops: []span{{from: at(1), until: at(2)}}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			a := &agent{role: "ACME.reviewer", stops: c.stops}
			gets := func(n int, sequence uint64, stored, came int) {
				a.kept = append(a.kept, relayed{
					sequence: strconv.FormatUint(sequence, 10), storedAt: at(stored).Format(time.RFC3339Nano), cameAt: at(came),
					item: contracts.Envelope{Topic: contracts.RoleTopicPrefix + a.role, PayloadSummary: fmt.Sprintf("line 0: %d", n), IssuedAt: at(stored - 1).UnixMilli()},
				})
			}
			gets(0, 10, 3, 3)
			gets(2, 12, 4, c.overtakenAt)
			gets(1, c.lateOn, 4, 9)
			read := a.reads(t, map[string]bool{"line 0: 0": true, "line 0: 1": true, "line 0: 2": true}, nil, c.serversAway)
			require.Len(t, slices.Concat(read.Late, read.CutOff), 1)
			require.Equal(t, c.late, len(read.Late) == 1, "%q", read.Late)
		})
	}
}

func requireOnceInOrder(t *testing.T, read map[string]reading) {
	t.Helper()
	for agent, r := range read {
		require.Empty(t, r.Stray, "the messages to other roles that %s got", agent)
		require.Empty(t, r.Twice, "the messages that %s got twice", agent)
		require.Empty(t, r.Late, "the messages that %s got behind a later one of the same sender", agent)
	}
}
