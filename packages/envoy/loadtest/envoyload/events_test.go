package envoyload

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/harnessdrop"
	"github.com/sjawhar/envoy/loadtest/listenerclient"
)

type eventTestClock struct {
	mu sync.Mutex
	at time.Time
}

func (c *eventTestClock) Now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.at }
func (c *eventTestClock) Sleep(ctx context.Context, d time.Duration) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	c.mu.Lock()
	c.at = c.at.Add(max(0, d))
	c.mu.Unlock()
	return nil
}

type eventTestSessions struct {
	now                func() time.Time
	sent               func() time.Time
	mu                 sync.Mutex
	callMu             sync.Mutex
	calls              []string
	called             chan struct{}
	specs              map[string]SessionSpec
	frames             []FrameTranscript
	registrations      []RegistrationTranscript
	stops              []StopTranscript
	unanswered         string
	unansweredListener string
	atOnce             int
	moving             int
	together           chan struct{}
	storing            chan struct{}
	storesFirst        sync.Once
	refusals           map[string]int
	epochs             map[string]int
	stored             uint64
	closed             map[string]bool
	waiting            map[string][]FrameTranscript
	deliversAfter      time.Duration
	keepsRegistration  bool
	repeatsEpoch       bool
	ignoresPolicy      bool
	pathEnds           map[string]time.Time
	servesRevoked      bool
	deaf               bool
}

func (s *eventTestSessions) awaitMoved(ids, via []string) {
	for {
		called := s.nextCall()
		s.mu.Lock()
		waits := slices.ContainsFunc(ids, func(id string) bool { return !slices.Contains(via, s.specs[id].Listener) })
		s.mu.Unlock()
		if !waits {
			return
		}
		<-called
	}
}

func (s *eventTestSessions) awaitTogether(ctx context.Context) error {
	s.mu.Lock()
	if s.atOnce == 0 {
		s.mu.Unlock()
		return nil
	}
	if s.together == nil {
		s.together = make(chan struct{})
	}
	together := s.together
	if s.moving++; s.moving == s.atOnce {
		close(together)
		s.moving, s.together = 0, nil
	}
	s.mu.Unlock()
	select {
	case <-together:
		return nil
	case <-time.After(5 * time.Second):
		return fmt.Errorf("%d sessions are not on their way at the same time", s.atOnce)
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (s *eventTestSessions) log(call string) {
	s.callMu.Lock()
	defer s.callMu.Unlock()
	s.calls = append(s.calls, call)
	if s.called != nil {
		close(s.called)
		s.called = nil
	}
}

func (s *eventTestSessions) nextCall() <-chan struct{} {
	s.callMu.Lock()
	defer s.callMu.Unlock()
	if s.called == nil {
		s.called = make(chan struct{})
	}
	return s.called
}

func (s *eventTestSessions) logged(call string) bool {
	s.callMu.Lock()
	defer s.callMu.Unlock()
	return slices.Contains(s.calls, call)
}

func (s *eventTestSessions) StartSession(_ context.Context, spec SessionSpec) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.specs[spec.ID].ID != "" {
		return errors.New("duplicate session")
	}
	s.log("start " + spec.ID + " " + spec.Listener)
	s.specs[spec.ID] = spec
	if s.epochs == nil {
		s.epochs = map[string]int{}
	}
	if !s.repeatsEpoch {
		s.epochs[spec.ID]++
	}
	s.answer(spec, time.Time{})
	return nil
}
func (s *eventTestSessions) receive(f FrameTranscript) {
	s.mu.Lock()
	defer s.mu.Unlock()
	f.ListenerInstance = s.specs[f.SessionID].Listener
	s.frames = append(s.frames, f)
}
func (s *eventTestSessions) storeWaiting(id string) MovedMessage {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.stored++
	stored := StoredMessage{StreamSeq: s.stored, Subject: contracts.LegacyAgentSubject(id), StoredAt: s.now(), Control: true}
	if !s.specs[id].Policy.Absent && !s.deaf {
		s.waiting[id] = append(s.waiting[id], FrameTranscript{SessionID: id, Subject: stored.Subject, StreamSeq: stored.StreamSeq, StoredAt: stored.StoredAt, AnswerWord: "received"})
	}
	if !s.closed[id] {
		s.open(id)
	}
	return MovedMessage{SessionID: id, Stored: stored}
}
func (s *eventTestSessions) open(id string) {
	spec := s.specs[id]
	if spec.ID == s.unanswered && spec.Listener == s.unansweredListener {
		return
	}
	delete(s.closed, id)
	for _, frame := range s.waiting[id] {
		frame.ListenerInstance, frame.ReplyInbox, frame.ReceivedAt = spec.Listener, "inbox."+spec.Listener, s.now().Add(s.deliversAfter)
		frame.AnsweredAt = frame.ReceivedAt
		s.frames = append(s.frames, frame)
	}
	delete(s.waiting, id)
}
func (s *eventTestSessions) answer(spec SessionSpec, sent time.Time) {
	if spec.ID == s.unanswered && spec.Listener == s.unansweredListener {
		return
	}
	at := s.now()
	if sent.IsZero() {
		sent = at
	}
	s.registrations = append(s.registrations, RegistrationTranscript{SessionID: spec.ID, ListenerInstance: spec.Listener, ListenerAddr: "http://" + spec.Listener + ".example", SentAt: sent, At: at, Status: 200, Topics: spec.Topics,
		DeliveryEpoch: fmt.Sprintf("epoch-%d", s.epochs[spec.ID]), ClientInstanceID: fmt.Sprintf("instance-%d", s.epochs[spec.ID])})
}
func (s *eventTestSessions) StopSession(_ context.Context, id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.specs[id]; !ok {
		return errors.New("unknown session")
	}
	s.log("stop " + id)
	s.stops = append(s.stops, StopTranscript{SessionID: id, ListenerInstance: s.specs[id].Listener,
		StartedAt: s.now(), Delete: StopAnswer{Status: 200, AnsweredAt: s.now()}, Deleted: new(!s.keepsRegistration)})
	delete(s.specs, id)
	return nil
}
func (s *eventTestSessions) Stops() []StopTranscript {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.stops)
}
func (s *eventTestSessions) DisconnectSession(ctx context.Context, id string) error {
	if err := s.awaitTogether(ctx); err != nil {
		return err
	}
	s.log("disconnect " + id)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.closed[id] = true
	return nil
}
func (s *eventTestSessions) ReconnectSession(ctx context.Context, id string) error {
	s.log("reconnect " + id)
	return s.MoveSession(ctx, id, s.specs[id].Listener)
}
func (s *eventTestSessions) MoveSession(ctx context.Context, id, listener string) error {
	var sent time.Time
	if s.sent != nil {
		sent = s.sent()
	}
	if err := s.awaitTogether(ctx); err != nil {
		return err
	}
	if s.storing != nil {
		select {
		case <-s.storing:
		case <-time.After(5 * time.Second):
			return errors.New("no message is stored while the sessions move")
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	spec, ok := s.specs[id]
	if !ok {
		return errors.New("unknown moved session")
	}
	s.log("move " + id + " " + listener)
	spec.Listener = listener
	s.specs[id] = spec
	if s.refusals[id] > 0 {
		s.refusals[id]--
		calls(ctx, programListener, listener)
		refusal := &listenerclient.Refusal{Status: http.StatusServiceUnavailable}
		s.registrations = append(s.registrations, RegistrationTranscript{SessionID: id, ListenerInstance: listener, SentAt: s.now(), At: s.now(), Status: refusal.Status, Err: refusal.Error()})
		time.AfterFunc(20*time.Millisecond, func() {
			s.mu.Lock()
			defer s.mu.Unlock()
			s.answer(spec, time.Time{})
			s.open(id)
		})
		return &RefusedRegistration{refusal}
	}
	s.answer(spec, sent)
	s.open(id)
	return nil
}
func (s *eventTestSessions) RegisterListener(id, address, previousInstanceID string) error {
	s.log("listener " + id + " " + address)
	return nil
}
func (s *eventTestSessions) FollowTopics(_ context.Context, id string, topics []string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.log("follow " + id + " " + fmt.Sprint(len(topics)))
	spec := s.specs[id]
	spec.Topics = topics
	s.specs[id] = spec
	s.answer(spec, time.Time{})
	return nil
}
func (s *eventTestSessions) SendDirect(_ context.Context, from, to, text string) error {
	s.log("direct " + from + " " + to)
	return nil
}
func (s *eventTestSessions) SendRole(_ context.Context, from, role, text string) error {
	s.log("role " + from + " " + role)
	return nil
}
func (s *eventTestSessions) SetAnswerPolicy(id string, p AnswerPolicy) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	spec, ok := s.specs[id]
	if !ok {
		return errors.New("unknown policy session")
	}
	if !s.ignoresPolicy {
		spec.Policy = p
	}
	s.specs[id] = spec
	s.log(fmt.Sprintf("policy %s slow=%s absent=%t", id, p.SlowInterval, p.Absent))
	return nil
}
func (s *eventTestSessions) Transcripts() []FrameTranscript {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.frames)
}
func (s *eventTestSessions) Registrations() []RegistrationTranscript {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.registrations)
}
func (s *eventTestSessions) Close() error { s.log("close"); return nil }

type eventTestPaths struct {
	s    *eventTestSessions
	id   string
	sent []PathMessage
}

func (p *eventTestPaths) Send(_ context.Context, path string) error {
	p.s.mu.Lock()
	defer p.s.mu.Unlock()
	p.s.stored++
	message := StoredMessage{StreamSeq: p.s.stored, Subject: contracts.LegacyAgentSubject(p.id), StoredAt: p.s.now(), Control: true}
	switch path {
	case pathRole:
		message.RecipientKind = RecipientRole
	case pathTopic:
		message.Subject = "notifications.team." + p.id
	}
	p.sent = append(p.sent, PathMessage{SessionID: p.id, Path: path, Stored: message})
	reads := p.s.servesRevoked || !p.s.logged("revoke "+p.id)
	if end, set := p.s.pathEnds[path]; set {
		reads = message.StoredAt.Before(end)
	}
	if !p.s.deaf && reads {
		p.s.frames = append(p.s.frames, FrameTranscript{SessionID: p.id, ListenerInstance: p.s.specs[p.id].Listener, StreamSeq: message.StreamSeq, StoredAt: message.StoredAt, ReceivedAt: message.StoredAt})
	}
	return nil
}
func (p *eventTestPaths) Stored(context.Context) ([]PathMessage, error) {
	p.s.mu.Lock()
	defer p.s.mu.Unlock()
	return slices.Clone(p.sent), nil
}
func (p *eventTestPaths) Close() { p.s.log("close paths " + p.id) }

type eventTestReplicas struct {
	s       *eventTestSessions
	running map[string]bool
	killed  map[string]bool
	starts  int

	endsOtherwise bool
	samplesFor    time.Duration
}

func (r *eventTestReplicas) StartReplacement(_ context.Context, old ReplicaProcess, id string) (ReplicaProcess, error) {
	if !r.running[old.InstanceID] || r.killed[id] {
		return ReplicaProcess{}, errors.New("old process is not running alongside replacement")
	}
	r.s.log("start-process " + id + " alongside " + old.InstanceID)
	r.starts++
	r.running[id] = true
	return ReplicaProcess{MachineID: old.MachineID, InstanceID: id, Address: "http://" + id + ".example", InboxPrefix: "inbox." + id}, nil
}
func (r *eventTestReplicas) WaitReady(_ context.Context, p ReplicaProcess) error {
	if !r.running[p.InstanceID] {
		return errors.New("ready process is not running")
	}
	r.s.log("ready-v1 " + p.InstanceID)
	return nil
}
func (r *eventTestReplicas) SampleProcesses(ctx context.Context) error {
	return sleepContext(ctx, r.samplesFor)
}
func (r *eventTestReplicas) SIGKILL(_ context.Context, p ReplicaProcess) error {
	r.s.log("SIGKILL " + p.InstanceID)
	r.running[p.InstanceID] = false
	r.killed[p.InstanceID] = true
	r.s.mu.Lock()
	defer r.s.mu.Unlock()
	for id, spec := range r.s.specs {
		if spec.Listener == p.InstanceID {
			r.s.closed[id] = true
		}
	}
	return nil
}
func (r *eventTestReplicas) SIGTERM(_ context.Context, p ReplicaProcess) error {
	r.s.log("SIGTERM " + p.InstanceID)
	r.running[p.InstanceID] = false
	return nil
}
func (r *eventTestReplicas) Wait(_ context.Context, p ReplicaProcess) (ReplicaWaitResult, error) {
	r.s.log("wait " + p.InstanceID)
	if r.running[p.InstanceID] {
		return ReplicaWaitResult{}, errors.New("process still running")
	}
	result := ReplicaWaitResult{InstanceID: p.InstanceID, StdoutEOF: true, StderrEOF: true}
	if r.killed[p.InstanceID] != r.endsOtherwise {
		result.Signal = syscall.SIGKILL.String()
	}
	return result, nil
}
func (r *eventTestReplicas) AssignedSessions(_ context.Context, p ReplicaProcess) ([]string, error) {
	var ids []string
	for id, spec := range r.s.specs {
		if spec.Listener == p.InstanceID {
			ids = append(ids, id)
		}
	}
	slices.Sort(ids)
	return ids, nil
}

type eventTestNATS struct{ s *eventTestSessions }

func (n eventTestNATS) ServerID(_ context.Context, name string) (string, error) {
	n.s.callMu.Lock()
	defer n.s.callMu.Unlock()
	kills, starts := 0, 0
	for _, call := range n.s.calls {
		switch call {
		case "kill-nats " + name:
			kills++
		case "restart-nats " + name:
			starts++
		}
	}
	if kills > starts {
		return "", syscall.ECONNREFUSED
	}
	return fmt.Sprintf("%s process %d", name, starts), nil
}

func (n eventTestNATS) StreamLeadership(context.Context) (StreamLeadership, error) {
	n.s.callMu.Lock()
	defer n.s.callMu.Unlock()
	leads := StreamLeadership{Stream: "nats-1", Meta: "nats-1"}
	for _, call := range n.s.calls {
		if server, moved := strings.CutPrefix(call, "lead "); moved {
			leads.Stream = server
		}
		if strings.HasPrefix(call, "kill-nats ") {
			leads.Stream = "nats-1"
		}
	}
	return leads, nil
}

func (n eventTestNATS) MoveStreamLeader(ctx context.Context, name string) (string, error) {
	before, err := n.StreamLeadership(ctx)
	n.s.log("lead " + name)
	return before.Stream, err
}

func (n eventTestNATS) KillServer(_ context.Context, name string) error {
	n.s.log("kill-nats " + name)
	return nil
}
func (n eventTestNATS) RestartServer(_ context.Context, name string) error {
	for called := n.s.nextCall(); !n.s.logged("stream-accepts"); called = n.s.nextCall() {
		<-called
	}
	n.s.log("restart-nats " + name)
	return nil
}
func (n eventTestNATS) WaitServer(_ context.Context, name string) error {
	n.s.log("serves " + name)
	return nil
}
func (n eventTestNATS) WaitStreamAccepts(context.Context) (StreamAcceptance, error) {
	n.s.log("stream-accepts")
	return StreamAcceptance{SentAt: time.Now(), AcceptedAt: time.Now()}, nil
}

type outageTestNATS struct {
	eventTestNATS
	acceptsAfter, servesAfter time.Duration
}

func (n outageTestNATS) RestartServer(_ context.Context, name string) error {
	n.s.log("restart-nats " + name)
	return nil
}
func (n outageTestNATS) WaitServer(ctx context.Context, _ string) error {
	return sleepContext(ctx, n.servesAfter)
}
func (n outageTestNATS) WaitStreamAccepts(ctx context.Context) (StreamAcceptance, error) {
	sent := time.Now()
	err := sleepContext(ctx, n.acceptsAfter)
	return StreamAcceptance{SentAt: sent, AcceptedAt: time.Now()}, err
}

func TestAServerKillTimesTheStreamAndTheServerFromTheKill(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name                      string
		acceptsAfter, servesAfter time.Duration
		accepts, serves           float64
	}{
		{"the stream accepts while the server is down", 30 * time.Millisecond, 2 * time.Second, 30, 12000},
		{"the stream accepts only once the server is back", 15 * time.Second, 2 * time.Second, 15000, 12000},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				e, s, _ := newLaneTestContext(t)
				e.NATSController = outageTestNATS{eventTestNATS{s}, row.acceptsAfter, row.servesAfter}
				record, err := RunEvent(t.Context(), e, ScheduledEvent{Name: "kill_nats_server", Params: map[string]any{"server": "nats-0", "down_for": "10s"}})
				if err != nil {
					t.Fatal(err)
				}
				if record.Fields["stream_accepts_again_ms"] != row.accepts || record.Fields["server_serves_again_ms"] != row.serves {
					t.Errorf("the stream accepts again after %v ms and the server serves after %v ms, want %v and %v",
						record.Fields["stream_accepts_again_ms"], record.Fields["server_serves_again_ms"], row.accepts, row.serves)
				}
			})
		})
	}
}

func TestAMoveGoesOnPastARefusedRegistration(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"reconnect_all", "kill_delivering_replica", "rolling_restart"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				e, s, _ := newEventTestContext(t, 6)
				e.Now, e.Sleep, s.now, e.SettleBound = nil, nil, time.Now, time.Second
				e.load.event = ScheduledEvent{Name: name}
				s.refusals = map[string]int{"s3": 1}
				record, err := RunEvent(t.Context(), e, ScheduledEvent{Name: name, Params: map[string]any{"machine_id": "m0", "new_instance_id": "r3"}})
				if err != nil || record.Outcome != "made" {
					t.Fatalf("one refused registration ended the event: %v, %+v", err, record)
				}
				kept, _ := e.load.outages.kept()
				if len(kept) != 1 || kept[0].Event == nil || *kept[0].Event != name || kept[0].Status != "503" || kept[0].SessionID == nil || *kept[0].SessionID != "s3" {
					t.Errorf("the refusals kept are %+v, want s3's 503, which %s explains", kept, name)
				}
				if len(kept) == 1 && kept[0].HandOver != (name != "reconnect_all") {
					t.Errorf("the refusal kept is %+v, want one of the hand-over exactly where a listener went away", kept[0])
				}
			})
		})
	}
}

func newEventTestContext(t *testing.T, population int) (*EventContext, *eventTestSessions, *eventTestReplicas) {
	t.Helper()
	clock := &eventTestClock{at: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)}
	s := &eventTestSessions{now: clock.Now, specs: map[string]SessionSpec{}, closed: map[string]bool{}, waiting: map[string][]FrameTranscript{}}
	r := &eventTestReplicas{s: s, running: map[string]bool{"r0": true, "r1": true, "r2": true}, killed: map[string]bool{}}
	e := &EventContext{Sessions: s, ReplicaController: r, ObserverServer: "nats-2", Now: clock.Now, Sleep: clock.Sleep, SettleBound: 40 * time.Millisecond}
	for i := range 3 {
		e.Replicas = append(e.Replicas, ReplicaProcess{MachineID: fmt.Sprintf("m%d", i), InstanceID: fmt.Sprintf("r%d", i), Address: fmt.Sprintf("http://r%d.example", i), InboxPrefix: fmt.Sprintf("inbox.r%d", i)})
	}
	for i := range population {
		spec := SessionSpec{ID: fmt.Sprintf("s%d", i), Listener: fmt.Sprintf("r%d", i%3), Policy: AnswerPolicy{ReceivedShare: 1}}
		if err := s.StartSession(context.Background(), spec); err != nil {
			t.Fatal(err)
		}
		e.SessionSpecs = append(e.SessionSpecs, spec)
	}
	e.StoreMessages = func(_ context.Context, via, ids []string, count int) ([]MovedMessage, error) {
		if s.storing != nil {
			s.storesFirst.Do(func() { close(s.storing) })
		}
		s.awaitMoved(ids, via)
		s.log("store via " + strings.Join(via, " "))
		s.mu.Lock()
		defer s.mu.Unlock()
		stored, at, turns := make([]MovedMessage, count), e.now(), map[string]time.Time{}
		for i := range count {
			id := ids[i%len(ids)]
			spec := s.specs[id]
			s.stored++
			stored[i] = MovedMessage{SessionID: id, Stored: StoredMessage{StreamSeq: s.stored, Subject: "notifications.agent." + id, StoredAt: at}}
			if spec.Policy.Absent || s.deaf {
				continue
			}
			answered, waits := turns[id]
			if answered = answered.Add(spec.Policy.SlowInterval); !waits {
				answered = at
			}
			turns[id] = answered
			s.frames = append(s.frames, FrameTranscript{SessionID: id, ListenerInstance: spec.Listener, StreamSeq: s.stored, StoredAt: at, ReceivedAt: at, ReplyInbox: "inbox." + spec.Listener, AnswerWord: "received", AnsweredAt: answered})
		}
		return stored, nil
	}
	e.Admits = func(_ context.Context, id string) ([]string, error) {
		if s.logged("revoke " + id) {
			return nil, nil
		}
		return []string{"nats-0", "nats-1", "nats-2"}, nil
	}
	e.StoreForEach = func(ctx context.Context, _, ids []string, then func(context.Context, int) error) ([]MovedMessage, error) {
		s.log("store for " + strings.Join(ids, " "))
		stored := make([]MovedMessage, len(ids))
		return stored, atOnce(ctx, len(ids), func(ctx context.Context, i int) error {
			stored[i] = s.storeWaiting(ids[i])
			if then == nil {
				return nil
			}
			return then(ctx, i)
		})
	}
	e.OpenPaths = func(_ context.Context, id string) (SessionPaths, error) {
		s.log("open paths " + id)
		return &eventTestPaths{s: s, id: id}, nil
	}
	s.calls = nil
	return e, s, r
}

func newLaneTestContext(t *testing.T) (*EventContext, *eventTestSessions, *eventTestReplicas) {
	t.Helper()
	return newRunningTestContext(t, 0)
}

func newRunningTestContext(t *testing.T, population int) (*EventContext, *eventTestSessions, *eventTestReplicas) {
	t.Helper()
	e, s, r := newEventTestContext(t, population)
	e.Now, e.Sleep, s.now = nil, nil, time.Now
	for i := range s.registrations {
		s.registrations[i].SentAt, s.registrations[i].At = time.Now(), time.Now()
	}
	return e, s, r
}

func TestTheMoveEventsMoveEachSessionAsTheirRunFileSays(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name       string
		unanswered bool
		frames     int
	}{{"kill_delivering_replica", false, 6}, {"reconnect_all", false, 0}, {"rolling_restart", false, 5}, {"rolling_restart", true, 0}} {
		t.Run(fmt.Sprintf("%s/unanswered=%t", row.name, row.unanswered), func(t *testing.T) {
			t.Parallel()
			e, s, replicas := newEventTestContext(t, 6)
			e.PreKillHooks = []PreKillHook{func(_ context.Context, _ *EventContext, p ReplicaProcess) error {
				if !replicas.running[p.InstanceID] {
					return errors.New("hook ran after kill")
				}
				s.log("pre-kill " + p.InstanceID)
				return nil
			}}
			e.PreSIGTERMHooks = []PreSIGTERMHook{func(_ context.Context, _ *EventContext, p ReplicaProcess) error {
				if !replicas.running[p.InstanceID] || !replicas.running["r3"] {
					return errors.New("hook did not run between readiness and termination")
				}
				s.log("pre-SIGTERM " + p.InstanceID)
				return nil
			}}
			s.atOnce, s.storing = 2, make(chan struct{})
			if row.name == "reconnect_all" {
				s.atOnce, s.storing = 6, nil
			}
			s.sent, s.now = e.now, func() time.Time { return e.now().Add(time.Microsecond) }
			if row.unanswered {
				s.unanswered, s.unansweredListener = "s3", "r3"
			}
			event := ScheduledEvent{Name: row.name, Params: map[string]any{"machine_id": "m0", "new_instance_id": "r3", "messages_after_move": 4}}
			record, err := RunEvent(context.Background(), e, event)
			if row.unanswered {
				if err == nil || record.Outcome != "failed" || record.Fields["unanswered_within_bound"] != 1 {
					t.Fatalf("a registration with no answer left the event made: %+v %v %v", record, err, s.calls)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if record.Outcome != "made" || record.EndedAt == nil || len(record.Evidence) == 0 {
				t.Fatalf("event has no outside evidence: %+v", record)
			}
			if _, err := json.Marshal(record); err != nil {
				t.Fatal(err)
			}
			if row.name == "reconnect_all" {
				want := []string{"disconnect s0", "disconnect s1", "disconnect s2", "disconnect s3", "disconnect s4", "disconnect s5", "store for s0 s1 s2 s3 s4 s5", "move s0 r1", "move s1 r2", "move s2 r0", "move s3 r1", "move s4 r2", "move s5 r0"}
				slices.Sort(s.calls[:min(6, len(s.calls))])
				slices.Sort(s.calls[min(7, len(s.calls)):])
				if !slices.Equal(s.calls, want) {
					t.Fatalf("reconnect calls: %v, want every disconnect before the first move: %v", s.calls, want)
				}
				if record.Fields["most_registrations_in_flight"] != 6 {
					t.Fatalf("the record holds %v registrations in flight at once, want all 6", record.Fields["most_registrations_in_flight"])
				}
				if record.Fields["sessions"] != 6 || record.Fields["not_current"] != 0 || record.Fields["messages_waiting"] != 6 {
					t.Fatalf("reconnect record: %+v", record.Fields)
				}
				return
			}
			if record.Fields["moved_sessions"] != 2 || record.Fields["messages_after_move"] != 4 || record.Fields["no_delivery"] != 0 || len(s.frames) != row.frames {
				t.Fatalf("move/storage evidence: %+v frames=%+v", record.Fields, s.frames)
			}
			for _, id := range []string{"s1", "s2", "s4", "s5"} {
				if s.specs[id].Listener != fmt.Sprintf("r%d", int(id[1]-'0')%3) {
					t.Fatalf("unaffected session moved: %s", id)
				}
			}
			if row.name == "kill_delivering_replica" {
				want := []string{"pre-kill r0", "SIGKILL r0", "store for s0 s3", "move s0 r1", "move s3 r2", "store via r1 r2", "wait r0"}
				slices.Sort(s.calls[3:min(5, len(s.calls))])
				if !slices.Equal(s.calls, want) || replicas.starts != 0 || !replicas.killed["r0"] || replicas.running["r0"] {
					t.Fatalf("kill sequence or permanent retirement: %v", s.calls)
				}
				if _, err := RunEvent(context.Background(), e, event); err == nil {
					t.Fatal("killed victim became eligible again")
				}
			} else {
				want := []string{"start-process r3 alongside r0", "listener r3 http://r3.example", "ready-v1 r3", "pre-SIGTERM r0", "SIGTERM r0", "move s0 r3", "move s3 r3", "store via r3", "wait r0", "store via r3"}
				slices.Sort(s.calls[5:min(7, len(s.calls))])
				if !slices.Equal(s.calls, want) || replicas.starts != 1 || record.Fields["unanswered_within_bound"] != 0 {
					t.Fatalf("rolling sequence: %v, fields=%+v", s.calls, record.Fields)
				}
				for _, frame := range s.frames {
					if frame.ListenerInstance != "r3" || frame.ReplyInbox != "inbox.r3" {
						t.Fatalf("frame came from old process: %+v", frame)
					}
				}
			}
		})
	}
}

func TestTheWorkloadAndTheEventsRunOnAFakeSessionsDriver(t *testing.T) {
	t.Parallel()
	synctest.Test(t, testWorkloadAndEventsOnAFakeDriver)
}

func testWorkloadAndEventsOnAFakeDriver(t *testing.T) {
	e, s, _ := newLaneTestContext(t)
	e.NATSController = eventTestNATS{s}
	e.RevokeCredential = func(_ context.Context, id string) ([]EventEvidence, error) {
		s.log("revoke " + id)
		return []EventEvidence{{Kind: "authorization_reload", At: e.now(), Detail: "accepted"}}, nil
	}
	sched, err := resolvePhysicalSchedule(Schedule{
		Seed:          71,
		Duration:      time.Second,
		Sessions:      []ProfileSession{{ID: 0, Topics: 1}, {ID: 1, Topics: 2}},
		Roles:         []ProfileRole{{ID: 0, Session: 1}},
		Registrations: []ProfileRegistration{{At: 10 * time.Millisecond, Session: 0, Topics: 3}, {At: 80 * time.Millisecond, Session: 1, Topics: 2}},
		Messages: []ProfileMessage{
			{At: 20 * time.Millisecond, Family: "agent", Recipients: []ProfileRecipients{{Kind: "session", IDs: []int{1}}}},
			{At: 30 * time.Millisecond, Family: "github"},
			{At: 40 * time.Millisecond, Family: "agent", Recipients: []ProfileRecipients{{Kind: RecipientRole, IDs: []int{0}}}},
		},
		Churn:        []ProfileChurn{{At: 50 * time.Millisecond, Session: 1}},
		Webhooks:     []ProfileWebhook{{At: 60 * time.Millisecond, Route: "github", Event: "push"}},
		QuestionMaps: []time.Duration{70 * time.Millisecond},
	})
	if err != nil {
		t.Fatal(err)
	}
	events := []ScheduledEvent{
		{Name: "register", At: 100 * time.Millisecond, Params: map[string]any{"sessions": 1}},
		{Name: "new_delivery_epoch", At: 200 * time.Millisecond, Params: map[string]any{"sessions": 1}},
		{Name: "reconnect", At: 300 * time.Millisecond, Params: map[string]any{"sessions": 1}},
		{Name: "slow_recipients", At: 400 * time.Millisecond, Params: map[string]any{"share": 0.25}},
		{Name: "absent_recipients", At: 500 * time.Millisecond, Params: map[string]any{"share": 0.25}},
		{Name: "kill_nats_server", At: 600 * time.Millisecond, Params: map[string]any{"server": "nats-0", "down_for": "1ms"}},
		{Name: "revoke_credential", At: 700 * time.Millisecond, Params: map[string]any{"sessions": 1}},
		{Name: "clean_stop", At: 800 * time.Millisecond, Params: map[string]any{"sessions": 1}},
		{Name: "run_end_stop", At: 900 * time.Millisecond},
	}
	records, err := RunScheduleOnSessions(context.Background(), sched, s, events, ScheduleRunOptions{
		Events: e,
		BindRole: func(_ context.Context, role, session string) error {
			s.log("bind " + role + " " + session)
			return nil
		},
		Webhook: func(_ context.Context, hook ProfileWebhook) error {
			s.log("webhook " + hook.Route + " " + hook.Event)
			return nil
		},
		QuestionMap: func(context.Context) error { s.log("question-map"); return nil },
		publish: func(_ context.Context, publication resolvedPublication) error {
			s.log("publish " + publication.subject)
			return nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"start load-session-00000000 r0", "start load-session-00000001 r1", "bind load-role-0 load-session-00000001", "follow load-session-00000000 3",
		"direct load-session-00000000 load-session-00000001", "publish " + physicalFamilySubject("github", "github---"), "role load-session-00000000 load-role-0",
		"stop load-session-00000001", "start load-session-00000001 r1", "webhook github push", "question-map",
		"follow load-session-00000001 2",
		"start load-event-00000001 r0", "stop load-session-00000000", "start load-session-00000000 r0",
		"disconnect load-session-00000000", "reconnect load-session-00000000", "move load-session-00000000 r0",
		"policy load-session-00000000 slow=10s absent=false", "store via r0 r1 r2", "policy load-session-00000001 slow=0s absent=true", "store via r0 r1 r2",
		"lead nats-0", "kill-nats nats-0", "stream-accepts", "restart-nats nats-0", "serves nats-0", "open paths load-event-00000001", "revoke load-event-00000001", "close paths load-event-00000001",
		"stop load-session-00000000",
		"SIGTERM r0", "wait r0", "SIGTERM r1", "wait r1", "SIGTERM r2", "wait r2",
	}
	if !reflect.DeepEqual(s.calls, want) {
		t.Fatalf("calls:\n%s\nwant:\n%s", strings.Join(s.calls, "\n"), strings.Join(want, "\n"))
	}
	shared := Schedule{
		Seed: 71, Duration: 100 * time.Millisecond,
		Sessions: []ProfileSession{{ID: 0, Topics: 1}, {ID: 1, Topics: 1}, {ID: 2}},
		Messages: []ProfileMessage{{At: 20 * time.Millisecond, Family: "github",
			Recipients: []ProfileRecipients{{Kind: RecipientSession, IDs: []int{0, 1}}}}},
	}
	shared, err = resolvePhysicalSchedule(shared)
	if err != nil {
		t.Fatal(err)
	}
	sharedContext, sharedSessions, _ := newLaneTestContext(t)
	if _, err := RunScheduleOnSessions(t.Context(), shared, sharedSessions, nil, ScheduleRunOptions{Events: sharedContext,
		publish: func(_ context.Context, publication resolvedPublication) error {
			sharedSessions.log("publish " + publication.subject)
			return nil
		}}); err != nil {
		t.Fatal(err)
	}
	publications, directs := 0, 0
	for _, call := range sharedSessions.calls {
		if strings.HasPrefix(call, "publish ") {
			publications++
		}
		if strings.HasPrefix(call, "direct ") {
			directs++
		}
	}
	if publications != 1 || directs != 0 {
		t.Errorf("the schedule made %d publications and %d direct sends for two followers, want one publication and no direct sends", publications, directs)
	}
	if len(records) != len(events) {
		t.Fatalf("records=%d want %d", len(records), len(events))
	}
	for i, record := range records {
		if record.Name != events[i].Name || record.Outcome != "made" || record.Error != nil || len(record.Evidence) == 0 {
			t.Errorf("event %d: %+v", i, record)
		}
	}
	refused, err := RunEvent(context.Background(), e, ScheduledEvent{Name: "kill_nats_server", Params: map[string]any{"server": "nats-2", "down_for": "1s"}})
	if err == nil || refused.Outcome != "refused" {
		t.Fatalf("observer kill was allowed: %+v %v", refused, err)
	}
}

type undeadTestNATS struct {
	eventTestNATS
	survives bool
}

func (n undeadTestNATS) ServerID(ctx context.Context, name string) (string, error) {
	if n.survives || !n.s.logged("kill-nats "+name) || n.s.logged("restart-nats "+name) {
		return name + " process 0", nil
	}
	return n.eventTestNATS.ServerID(ctx, name)
}

type eventEffect struct {
	*EventContext
	s *eventTestSessions
	r *eventTestReplicas
}

func TestAnEventIsMadeOnlyWhereItsEffectIsSeen(t *testing.T) {
	t.Parallel()
	one := map[string]any{"sessions": 1}
	third := map[string]any{"share": 0.3}
	move := map[string]any{"machine_id": "m0", "new_instance_id": "r3", "messages_after_move": 2}
	kill := map[string]any{"server": "nats-0", "down_for": "1s"}
	unanswered := func(id, listener string) func(eventEffect) {
		return func(e eventEffect) { e.s.unanswered, e.s.unansweredListener = id, listener }
	}
	deaf := func(e eventEffect) { e.s.deaf = true }
	unheard := func(e eventEffect) {
		e.StoreMessages = func(_ context.Context, _, ids []string, count int) ([]MovedMessage, error) {
			stored := make([]MovedMessage, count)
			for i := range stored {
				stored[i] = MovedMessage{SessionID: ids[i%len(ids)], Stored: StoredMessage{StreamSeq: uint64(900 + i), StoredAt: e.now()}}
			}
			return stored, nil
		}
	}
	for _, row := range []struct {
		event  string
		params map[string]any
		what   string
		lose   func(eventEffect)
		want   string
	}{
		{"register", one, "", nil, ""},
		{"register", one, "no listener accepts the registration", unanswered("load-event-00000001", "r0"), "listener r0 accepted no registration of the new session load-event-00000001"},
		{"clean_stop", one, "", nil, ""},
		{"clean_stop", one, "the listener keeps the registration", func(e eventEffect) { e.s.keepsRegistration = true }, "does not answer that s0's registration is gone"},
		{"new_delivery_epoch", one, "", nil, ""},
		{"new_delivery_epoch", one, "the listener keeps the registration", func(e eventEffect) { e.s.keepsRegistration = true }, "does not answer that s0's registration is gone"},
		{"new_delivery_epoch", one, "the session registers with its old epoch", func(e eventEffect) { e.s.repeatsEpoch = true }, "no listener accepted a registration of s0 with a new delivery epoch"},
		{"new_delivery_epoch", one, "no listener accepts the new epoch", unanswered("s0", "r0"), "no listener accepted a registration of s0 with a new delivery epoch"},
		{"reconnect", one, "", nil, ""},
		{"reconnect", one, "no listener accepts the registration", unanswered("s0", "r0"), "1 moved sessions unanswered"},
		{"reconnect_all", nil, "", nil, ""},
		{"reconnect_all", nil, "one session stays away", unanswered("s4", "r2"), "1 moved sessions unanswered"},
		{"reconnect_all", nil, "no message reaches the sessions", deaf, "6 sessions have not received the message that waited for them"},
		{"reconnect_all", nil, "no session runs", func(e eventEffect) { e.setSpecs(nil) }, "no session to reconnect"},
		{"slow_recipients", third, "", nil, ""},
		{"slow_recipients", third, "the sessions answer at once", func(e eventEffect) { e.s.ignoresPolicy = true }, "2 of the slow sessions gave a receipt sooner than 10s after their last one"},
		{"slow_recipients", third, "no message reaches them", deaf, "6 messages of slow sessions have no receipt"},
		{"slow_recipients", map[string]any{"share": 0}, "the share is no session", nil, "is no session"},
		{"absent_recipients", third, "", nil, ""},
		{"absent_recipients", third, "the sessions still receive", func(e eventEffect) { e.s.ignoresPolicy = true }, "2 of the 2 absent sessions received the message stored for them"},
		{"kill_delivering_replica", move, "", nil, ""},
		{"kill_delivering_replica", move, "the process ends by itself", func(e eventEffect) { e.r.endsOtherwise = true }, "not by the kill"},
		{"kill_delivering_replica", move, "no message reaches a moved session", deaf, "2 sessions have not received the message that waited for them"},
		{"kill_delivering_replica", move, "the messages after the move reach nobody", unheard, "2 post-move messages have no delivery"},
		{"kill_delivering_replica", move, "the replica delivers to nobody", func(e eventEffect) {
			for id, spec := range e.s.specs {
				if spec.Listener == "r0" {
					spec.Listener = "r1"
					e.s.specs[id] = spec
					e.setSpec(e.specIndex(id), spec)
				}
			}
		}, "replica r0 delivers to no session"},
		{"rolling_restart", move, "", nil, ""},
		{"rolling_restart", move, "the process has to be killed", func(e eventEffect) { e.r.endsOtherwise = true }, "did not stop on its SIGTERM"},
		{"rolling_restart", move, "the new process delivers nothing once the old one has ended", func(e eventEffect) {
			store := e.StoreMessages
			e.StoreMessages = func(ctx context.Context, via, ids []string, count int) ([]MovedMessage, error) {
				e.s.deaf = e.s.logged("wait r0")
				return store(ctx, via, ids, count)
			}
		}, "the new process does not deliver once the old one has ended"},
		{"kill_nats_server", kill, "", nil, ""},
		{"kill_nats_server", kill, "the server goes on", func(e eventEffect) { e.NATSController = undeadTestNATS{eventTestNATS{e.s}, true} }, "nats-0 still answers as nats-0 process 0 after its kill"},
		{"kill_nats_server", kill, "the same process answers again", func(e eventEffect) { e.NATSController = undeadTestNATS{eventTestNATS{e.s}, false} }, "the process that the event was to kill"},
		{"revoke_credential", one, "", nil, ""},
		{"revoke_credential", one, "a server still admits the credential", func(e eventEffect) {
			e.Admits = func(context.Context, string) ([]string, error) { return []string{"nats-1"}, nil }
		}, "nats-1 still admits s0's credential after its revocation"},
		{"revoke_credential", one, "the credential is revoked already", func(e eventEffect) { e.s.log("revoke s0") }, "no NATS server admits s0's credential before its revocation"},
		{"revoke_credential", one, "the session still receives its messages", func(e eventEffect) { e.s.servesRevoked = true }, "so nothing cut it off"},
		{"revoke_credential", one, "no message reaches the session before its revocation", deaf, "3 paths of s0 delivered no message before its revocation"},
	} {
		t.Run(row.event+"/"+cmp.Or(row.what, "seen"), func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				e, s, r := newRunningTestContext(t, 6)
				e.NATSController = eventTestNATS{s}
				e.RevokeCredential = func(_ context.Context, id string) ([]EventEvidence, error) {
					s.log("revoke " + id)
					return nil, nil
				}
				if row.lose != nil {
					row.lose(eventEffect{e, s, r})
				}
				if err := e.sleep(t.Context(), time.Millisecond); err != nil {
					t.Fatal(err)
				}
				record, err := RunEvent(t.Context(), e, ScheduledEvent{Name: row.event, Params: row.params})
				if row.want == "" {
					if err != nil || record.Outcome != "made" {
						t.Fatalf("the event is %s (%v), want it made", record.Outcome, err)
					}
					return
				}
				if err == nil || !strings.Contains(err.Error(), row.want) || record.Outcome != "failed" {
					t.Errorf("the event is %s (%v), want it failed: %s", record.Outcome, err, row.want)
				}
			})
		})
	}
}

// The slow sessions each have a second and a third message waiting while they answer the first,
// and the absent sessions are others than the slow ones.
func TestSlowSessionsKeepMessagesWaitingAndTheAbsentAreOthers(t *testing.T) {
	t.Parallel()
	e, _, _ := newEventTestContext(t, 9)
	slow, err := RunEvent(t.Context(), e, ScheduledEvent{Name: "slow_recipients", Params: map[string]any{"share": 0.2}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := RunEvent(t.Context(), e, ScheduledEvent{Name: "absent_recipients", Params: map[string]any{"share": 0.3}}); err != nil {
		t.Fatal(err)
	}
	waits, _ := slow.Fields["receipt_waits"].(LatencySummary)
	if slow.Fields["sessions"] != 2 || slow.Fields["not_slowed"] != 0 || waits.Count != 4 || waits.P50MS == nil || *waits.P50MS != 10000 || *waits.MaxMS != 20000 {
		t.Errorf("the record holds %+v, want 2 sessions whose second message waited 10 s and third 20 s", slow.Fields)
	}
	var slowed, absent []string
	for _, spec := range e.SessionSpecs {
		if spec.Policy.SlowInterval > 0 {
			slowed = append(slowed, spec.ID)
		}
		if spec.Policy.Absent {
			absent = append(absent, spec.ID)
		}
	}
	if !slices.Equal(slowed, []string{"s0", "s1"}) || !slices.Equal(absent, []string{"s2", "s3", "s4"}) {
		t.Errorf("the slow sessions are %v and the absent ones %v, want s0 and s1, and s2 to s4", slowed, absent)
	}
}

// An event takes its sessions from those whose messages a listener relays. A session that stopped on
// one listener and started on another can lose its consumer to the first one's late delete, and only
// its next registration gives it a relay again, so its start alone does not make it one of them.
func TestAnEventTakesNoSessionThatHasOnlyStartedAgain(t *testing.T) {
	t.Parallel()
	e, s, _ := newEventTestContext(t, 3)
	taken := func(wantLeftOut int) string {
		t.Helper()
		var record EventRecord
		record.Fields = map[string]any{}
		chosen, held, err := e.takeShare(t.Context(), &record, 1.0/3, func(*AnswerPolicy) {})
		if err != nil || len(chosen) != 1 {
			t.Fatalf("the event took %v (%v), want one session", chosen, err)
		}
		held.release()
		if leftOut := record.Fields["sessions_left_out"]; leftOut != wantLeftOut {
			t.Errorf("the record says %v sessions were left out, want %d", leftOut, wantLeftOut)
		}
		return chosen[0].ID
	}
	step := func(does func() error) {
		t.Helper()
		if err := errors.Join(e.sleep(t.Context(), time.Second), does()); err != nil {
			t.Fatal(err)
		}
	}
	if id := taken(0); id != "s0" {
		t.Fatalf("the event took %s, want s0, which never stopped", id)
	}
	step(func() error { return s.StopSession(t.Context(), "s0") })
	step(func() error { return s.StartSession(t.Context(), e.SessionSpecs[0]) })
	if id := taken(1); id != "s1" {
		t.Errorf("the event took %s, want s1, since s0 has only started again", id)
	}
	step(func() error { return s.FollowTopics(t.Context(), "s0", nil) })
	if id := taken(0); id != "s0" {
		t.Errorf("the event took %s, want s0, which registered again after its start", id)
	}
}

type eventTestCanceledStop struct {
	ReplicaController
	cancel       context.CancelFunc
	beforeSignal bool
}

func (r eventTestCanceledStop) SIGTERM(ctx context.Context, replica ReplicaProcess) error {
	if r.beforeSignal && replica.InstanceID == "r1" {
		r.cancel()
		return ctx.Err()
	}
	return r.ReplicaController.SIGTERM(ctx, replica)
}

func (r eventTestCanceledStop) Wait(ctx context.Context, replica ReplicaProcess) (ReplicaWaitResult, error) {
	if !r.beforeSignal && replica.InstanceID == "r1" {
		r.cancel()
		return ReplicaWaitResult{InstanceID: replica.InstanceID}, ctx.Err()
	}
	return r.ReplicaController.Wait(ctx, replica)
}

func TestRunEndStopKeepsItsPartialListenerEvidence(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name      string
		listeners []string
		waits     int
		canceled  bool
	}{
		{name: "no sessions"},
		{name: "no controller"},
		{name: "before maker"},
		{name: "first hook", canceled: true},
		{name: "second hook", listeners: []string{"r0"}, waits: 1, canceled: true},
		{name: "second signal", listeners: []string{"r0"}, waits: 1, canceled: true},
		{name: "second wait", listeners: []string{"r0", "r1"}, waits: 2, canceled: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			e, s, replicas := newEventTestContext(t, 0)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			switch row.name {
			case "no sessions":
				e.Sessions = nil
			case "no controller":
				e.ReplicaController = nil
			case "before maker":
				e.BracketHooks = []EventBracketHook{func(context.Context, *EventContext, ScheduledEvent, func(context.Context) (EventRecord, error)) (EventRecord, error) {
					return EventRecord{}, errors.New("stop hook refused")
				}}
			case "first hook", "second hook":
				instance := "r0"
				if row.name == "second hook" {
					instance = "r1"
				}
				e.PreSIGTERMHooks = []PreSIGTERMHook{func(ctx context.Context, _ *EventContext, replica ReplicaProcess) error {
					if replica.InstanceID == instance {
						cancel()
						return ctx.Err()
					}
					return nil
				}}
			case "second signal", "second wait":
				e.ReplicaController = eventTestCanceledStop{ReplicaController: replicas, cancel: cancel, beforeSignal: row.name == "second signal"}
			}
			record, err := RunEvent(ctx, e, ScheduledEvent{Name: "run_end_stop"})
			if err == nil || record.Outcome != "failed" || record.Error == nil || *record.Error != err.Error() || record.EndedAt == nil {
				t.Fatalf("stop returned %+v, %v; want a finished failure with its error", record, err)
			}
			if row.canceled && !errors.Is(err, context.Canceled) {
				t.Errorf("stop returned %v; want its cancellation preserved", err)
			}
			listeners, ok := record.Fields["listeners"].([]map[string]any)
			if !ok || listeners == nil || len(listeners) != len(row.listeners) {
				t.Fatalf("listeners = %#v; want %v, as a non-null array", record.Fields["listeners"], row.listeners)
			}
			for i, listener := range listeners {
				if listener["instance_id"] != row.listeners[i] || listener["sigterm_at"] != e.now() {
					t.Errorf("listener %d = %+v; want %s's successful SIGTERM time %v", i, listener, row.listeners[i], e.now())
				}
			}
			waits := 0
			for _, evidence := range record.Evidence {
				if evidence.Kind == "process_wait" {
					waits++
				}
			}
			if waits != row.waits {
				t.Errorf("stop kept %d process waits; want %d", waits, row.waits)
			}
			if s.logged("SIGTERM r2") || s.logged("wait r2") {
				t.Errorf("stop continued past its failure: %v", s.calls)
			}
			if len(row.listeners) > 0 && (!e.retired["r0"] || e.retired["r1"]) {
				t.Errorf("retired = %v; want only the completed r0 stop retired", e.retired)
			}
			requireFaultRecordSchema(t, "run_end_stop_event", record)
		})
	}
}

// A revocation takes sessions that read their messages at once, passing over the ones an earlier
// event made absent or slow. Each one's last message on each path is the one sent before its
// revocation. A session that its credential still serves shows a later one and fails the event. A
// replica's restart after it stores its messages to the one moved session that still reads its own:
// neither the absent one nor the revoked one can show a delivery.
func TestARevokedSessionReceivesNothingAndLaterEventsDoNotCountOnIt(t *testing.T) {
	t.Parallel()
	for _, served := range []bool{false, true} {
		t.Run(fmt.Sprintf("served=%t", served), func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				e, s, _ := newEventTestContext(t, 9)
				e.Now, e.Sleep, s.now, e.SettleBound = nil, nil, time.Now, time.Minute
				s.servesRevoked = served
				e.RevokeCredential = func(_ context.Context, id string) ([]EventEvidence, error) {
					s.log("revoke " + id)
					return nil, nil
				}
				run := func(event ScheduledEvent) EventRecord {
					t.Helper()
					record, err := RunEvent(t.Context(), e, event)
					if cutsNothing := served && event.Name == "revoke_credential"; (err != nil) != cutsNothing || err != nil && !strings.Contains(err.Error(), "nothing cut it off") {
						t.Fatalf("%s: %v", event.Name, err)
					}
					return record
				}
				run(ScheduledEvent{Name: "slow_recipients", Params: map[string]any{"share": 0.2}})
				run(ScheduledEvent{Name: "absent_recipients", Params: map[string]any{"share": 0.1}})
				record := run(ScheduledEvent{Name: "revoke_credential", Params: map[string]any{"sessions": 2}})
				sessions := record.Fields["sessions"].([]R3RevokedSession)
				if len(sessions) != 2 || sessions[0].SessionID != "s3" || sessions[1].SessionID != "s4" {
					t.Fatalf("revoked %+v, want s3 and s4, the first that read at once", sessions)
				}
				for _, session := range sessions {
					last := session.LastMessageByPath
					for path, at := range map[string]*time.Time{"direct": last.Direct, "role": last.Role, "topic": last.Topic} {
						if at == nil || at.After(session.RevokedAt) != served {
							t.Errorf("%s: the last %s message came at %v, revoked at %v, want it after: %t", session.SessionID, path, at, session.RevokedAt, served)
						}
					}
				}
				s.frames = nil
				moved := run(ScheduledEvent{Name: "rolling_restart", Params: map[string]any{"machine_id": "m0", "new_instance_id": "r3", "messages_after_move": 4}})
				if moved.Fields["moved_sessions"] != 3 || moved.Fields["no_delivery"] != 0 {
					t.Errorf("the restart recorded %+v, want its three sessions moved and each message delivered", moved.Fields)
				}
				if i := slices.IndexFunc(s.frames, func(f FrameTranscript) bool { return f.SessionID != "s6" }); i >= 0 || len(s.frames) != 5 {
					t.Errorf("the restart stored to %+v, want its four messages to s6 and the one after the old process ended", s.frames)
				}
			})
		})
	}
}

// Each session a schedule starts, and each one a register event starts, settles every frame. The
// register event's sessions follow their own subject, as every client does.
func TestEachSessionAScheduleOrARegisterEventStartsSettles(t *testing.T) {
	t.Parallel()
	e, s, _ := newEventTestContext(t, 0)
	sched, err := resolvePhysicalSchedule(Schedule{Seed: 71, Duration: time.Second, Sessions: []ProfileSession{{ID: 0, Topics: 1}, {ID: 1, Topics: 2}}})
	if err != nil {
		t.Fatal(err)
	}
	events := []ScheduledEvent{{Name: "register", At: 100 * time.Millisecond, Params: map[string]any{"sessions": 1}}}
	if _, err := RunScheduleOnSessions(context.Background(), sched, s, events, ScheduleRunOptions{Events: e}); err != nil {
		t.Fatal(err)
	}
	policies := map[string]AnswerPolicy{}
	for id, spec := range s.specs {
		policies[id] = spec.Policy
		if !strings.HasPrefix(id, harnessdrop.SessionPrefix) && !slices.Contains(spec.Topics, contracts.LegacyAgentSubject(id)) {
			t.Errorf("%s started with the topics %q, without its own subject", id, spec.Topics)
		}
	}
	settles := AnswerPolicy{Settles: true}
	want := map[string]AnswerPolicy{"load-session-00000000": settles, "load-session-00000001": settles, "load-event-00000001": settles}
	if !maps.Equal(policies, want) {
		t.Errorf("the sessions started with the policies %+v, want %+v", policies, want)
	}
}

type failingRestartNATS struct{ eventTestNATS }

func (n failingRestartNATS) RestartServer(_ context.Context, name string) error {
	n.s.log("restart-nats refused " + name)
	return errors.New("restart refused")
}

func bracketTestReadings(name string, calls *[]string) EventBracketHook {
	kills := func() int {
		n := 0
		for _, call := range *calls {
			if strings.HasPrefix(call, "kill-nats ") {
				n++
			}
		}
		return n
	}
	return func(ctx context.Context, e *EventContext, _ ScheduledEvent, run func(context.Context) (EventRecord, error)) (EventRecord, error) {
		*calls = append(*calls, name+" before")
		var before EventRecord
		e.AddEvidence(&before, name+"_before", kills())
		if err := e.sleep(ctx, time.Millisecond); err != nil {
			return before, err
		}
		record, err := run(ctx)
		if sleepErr := e.sleep(ctx, time.Millisecond); sleepErr != nil {
			return record, errors.Join(err, sleepErr)
		}
		*calls = append(*calls, name+" after")
		record.Evidence = append(record.Evidence, before.Evidence...)
		e.AddEvidence(&record, name+"_after", kills())
		return record, err
	}
}

func evidenceKinds(record EventRecord) []string {
	kinds := make([]string, 0, len(record.Evidence))
	for _, evidence := range record.Evidence {
		kinds = append(kinds, evidence.Kind)
	}
	return kinds
}

// RunEvent runs side A's kill_nats_server inside the context's bracket hooks, the first
// outermost: each hook reads the kills before the maker and after it, and both readings land in
// the maker's record with their times. A failed maker keeps its partial evidence and its error
// with the readings; a hook's own error fails a made event, and joins a failed maker's error,
// which the hook cannot drop. A hook that never calls run fails the event with no kill made; run
// kills once, however often a hook calls it; and a hook that returns another record has the
// maker's kept. A planted fault that makes sessions absent as it arms (count_at_send) runs no hook. A nil hook's registration panics and registers nothing.
func TestBracketHooksRunAroundTheMakerOutermostFirst(t *testing.T) {
	t.Parallel()
	kill := ScheduledEvent{Name: "kill_nats_server", Params: map[string]any{"server": "nats-0", "down_for": "1s"}}
	makerKinds := []string{"nats_kill", "nats_down", "nats_start", "nats_back", "stream_publish_accepted", "registration_transcripts", "recipient_transcripts"}
	t.Run("readings nest outermost first around the maker", func(t *testing.T) {
		t.Parallel()
		e, s, _ := newEventTestContext(t, 0)
		e.NATSController = eventTestNATS{s}
		e.BracketHooks = []EventBracketHook{bracketTestReadings("outer", &s.calls), bracketTestReadings("inner", &s.calls)}
		record, err := RunEvent(context.Background(), e, kill)
		if err != nil || record.Outcome != "made" || record.Error != nil || record.EndedAt == nil {
			t.Fatalf("the bracketed kill was %s (%v), want it made", record.Outcome, err)
		}
		if want := []string{"outer before", "inner before", "lead nats-0", "kill-nats nats-0", "stream-accepts", "restart-nats nats-0", "serves nats-0", "inner after", "outer after"}; !slices.Equal(s.calls, want) {
			t.Fatalf("calls %v, want %v", s.calls, want)
		}
		if want := append(slices.Clone(makerKinds), "inner_before", "inner_after", "outer_before", "outer_after"); !slices.Equal(evidenceKinds(record), want) {
			t.Fatalf("evidence %v, want the maker's and then each hook's readings, inner first: %v", evidenceKinds(record), want)
		}
		readings := record.Evidence[len(makerKinds):]
		outerBefore, innerBefore, innerAfter, outerAfter := readings[2], readings[0], readings[1], readings[3]
		for _, reading := range []EventEvidence{outerBefore, innerBefore} {
			if reading.Detail != "0" {
				t.Errorf("%s read %s kills, want none before the maker", reading.Kind, reading.Detail)
			}
		}
		for _, reading := range []EventEvidence{innerAfter, outerAfter} {
			if reading.Detail != "1" {
				t.Errorf("%s read %s kills, want the maker's one", reading.Kind, reading.Detail)
			}
		}
		if !outerBefore.At.Before(innerBefore.At) || !innerBefore.At.Before(record.StartedAt) {
			t.Errorf("the readings before were at %v (outer) and %v (inner), want both before the maker's start %v, outer first", outerBefore.At, innerBefore.At, record.StartedAt)
		}
		if !record.EndedAt.Before(innerAfter.At) || !innerAfter.At.Before(outerAfter.At) {
			t.Errorf("the readings after were at %v (inner) and %v (outer), want both after the maker's end %v, inner first", innerAfter.At, outerAfter.At, *record.EndedAt)
		}
	})
	t.Run("a failed maker keeps its partial evidence and error with the readings", func(t *testing.T) {
		t.Parallel()
		e, s, _ := newEventTestContext(t, 0)
		e.NATSController = failingRestartNATS{eventTestNATS{s}}
		e.BracketHooks = []EventBracketHook{bracketTestReadings("bracket", &s.calls)}
		record, err := RunEvent(context.Background(), e, kill)
		if err == nil || err.Error() != "restart refused" || record.Outcome != "failed" || record.Error == nil || *record.Error != "restart refused" {
			t.Fatalf("the kill was %s with error %v (record %v), want it failed with the maker's error alone", record.Outcome, err, record.Error)
		}
		if want := []string{"nats_kill", "nats_down", "bracket_before", "bracket_after"}; !slices.Equal(evidenceKinds(record), want) {
			t.Fatalf("evidence %v, want the maker's partial evidence and the readings: %v", evidenceKinds(record), want)
		}
		if before, after := record.Evidence[2].Detail, record.Evidence[3].Detail; before != "0" || after != "1" {
			t.Errorf("the readings were %s and %s kills, want 0 and 1", before, after)
		}
	})
	t.Run("a hook cannot drop the maker's error, and its own fails the event", func(t *testing.T) {
		t.Parallel()
		refused := errors.New("reading refused")
		dropping := func(own error) EventBracketHook {
			return func(ctx context.Context, _ *EventContext, _ ScheduledEvent, run func(context.Context) (EventRecord, error)) (EventRecord, error) {
				record, _ := run(ctx)
				return record, own
			}
		}
		for _, row := range []struct {
			name  string
			fails bool
			own   error
			want  string
			kinds []string
		}{
			{"a made maker and the hook's error", false, refused, "reading refused", makerKinds},
			{"a failed maker and the hook's error", true, refused, "restart refused\nreading refused", []string{"nats_kill", "nats_down"}},
			{"a failed maker and no error from the hook", true, nil, "restart refused", []string{"nats_kill", "nats_down"}},
		} {
			e, s, _ := newEventTestContext(t, 0)
			e.NATSController = eventTestNATS{s}
			if row.fails {
				e.NATSController = failingRestartNATS{eventTestNATS{s}}
			}
			e.BracketHooks = []EventBracketHook{dropping(row.own)}
			record, err := RunEvent(context.Background(), e, kill)
			if err == nil || err.Error() != row.want || (row.own != nil && !errors.Is(err, row.own)) || record.Outcome != "failed" || record.Error == nil || *record.Error != row.want {
				t.Errorf("%s: the kill was %s with error %q (record %v), want it failed with %q", row.name, record.Outcome, err, record.Error, row.want)
			}
			if !slices.Equal(evidenceKinds(record), row.kinds) {
				t.Errorf("%s: evidence %v, want the maker's %v", row.name, evidenceKinds(record), row.kinds)
			}
		}
	})
	t.Run("a hook that never calls run fails the event", func(t *testing.T) {
		t.Parallel()
		e, s, _ := newEventTestContext(t, 0)
		e.NATSController = eventTestNATS{s}
		e.BracketHooks = []EventBracketHook{func(context.Context, *EventContext, ScheduledEvent, func(context.Context) (EventRecord, error)) (EventRecord, error) {
			return EventRecord{}, nil
		}}
		record, err := RunEvent(context.Background(), e, kill)
		if err == nil || !strings.Contains(err.Error(), "never ran") || record.Outcome != "failed" || record.Error == nil || *record.Error != err.Error() {
			t.Fatalf("the kill was %s with error %v (record %v), want it failed saying the maker never ran", record.Outcome, err, record.Error)
		}
		if record.Name != kill.Name || record.EndedAt == nil || len(s.calls) != 0 {
			t.Errorf("record %+v after calls %v, want the event's record, ended, and no kill", record, s.calls)
		}
	})
	t.Run("a second run does not run the maker again", func(t *testing.T) {
		t.Parallel()
		e, s, _ := newEventTestContext(t, 0)
		e.NATSController = eventTestNATS{s}
		var again EventRecord
		var againErr error
		e.BracketHooks = []EventBracketHook{func(ctx context.Context, _ *EventContext, _ ScheduledEvent, run func(context.Context) (EventRecord, error)) (EventRecord, error) {
			record, err := run(ctx)
			again, againErr = run(ctx)
			return record, err
		}}
		record, err := RunEvent(context.Background(), e, kill)
		if want := []string{"lead nats-0", "kill-nats nats-0", "stream-accepts", "restart-nats nats-0", "serves nats-0"}; !slices.Equal(s.calls, want) {
			t.Fatalf("calls %v, want the maker's once: %v", s.calls, want)
		}
		if againErr == nil || !again.StartedAt.Equal(record.StartedAt) || !slices.Equal(evidenceKinds(again), makerKinds) {
			t.Errorf("the second run answered %+v with error %v, want the first run's record and an error", again, againErr)
		}
		if !errors.Is(err, againErr) || record.Outcome != "failed" {
			t.Errorf("the kill was %s with error %v, want it failed with the second run's error", record.Outcome, err)
		}
	})
	t.Run("a hook that returns another record has the maker's kept", func(t *testing.T) {
		t.Parallel()
		e, s, _ := newEventTestContext(t, 0)
		e.NATSController = eventTestNATS{s}
		e.BracketHooks = []EventBracketHook{func(ctx context.Context, _ *EventContext, event ScheduledEvent, run func(context.Context) (EventRecord, error)) (EventRecord, error) {
			_, err := run(ctx)
			return EventRecord{Name: event.Name, Outcome: "made"}, err
		}}
		record, err := RunEvent(context.Background(), e, kill)
		if err == nil || !strings.Contains(err.Error(), "a record other than its maker's") || record.Outcome != "failed" {
			t.Fatalf("the kill was %s with error %v, want it failed naming the other record", record.Outcome, err)
		}
		if !slices.Equal(evidenceKinds(record), makerKinds) || record.EndedAt == nil {
			t.Errorf("record %+v, want the maker's, with its evidence %v", record, makerKinds)
		}
	})
	t.Run("a planted fault that makes sessions absent runs no hook", func(t *testing.T) {
		t.Parallel()
		e, s, _ := newEventTestContext(t, 2)
		e.Faults = &FaultContext{
			CountAtSendBuild: func() (any, error) { return map[string]any{"tags": []string{faultBuildTag}}, nil },
			ReadListenerMetrics: func(context.Context, string) ([]ListenerMetricsRead, error) {
				body := faultTestMetrics(10)
				return []ListenerMetricsRead{{InstanceID: "r1", At: e.now(), Body: body, Object: faultTestRef("r1-before", body)}}, nil
			},
		}
		var hooked []string
		e.BracketHooks = []EventBracketHook{func(ctx context.Context, _ *EventContext, event ScheduledEvent, run func(context.Context) (EventRecord, error)) (EventRecord, error) {
			hooked = append(hooked, event.Name)
			record, err := run(ctx)
			return record, errors.Join(err, errors.New("hook refused"))
		}}
		fault, err := startPlantedFault(e, ScheduledEvent{Name: "count_at_send", Params: map[string]any{"absent_share": 0.5}})
		if err != nil {
			t.Fatal(err)
		}
		armErr := fault.arm(context.Background())
		if err := errors.Join(armErr, fault.disarm()); err != nil || len(hooked) != 0 || !s.specs["s0"].Policy.Absent {
			t.Errorf("arming answered %v, ran the context's hook around %v and made the sessions %+v absent; want it armed with s0 absent and no hook run", err, hooked, s.specs)
		}
	})
	t.Run("a nil hook's registration panics and registers nothing", func(t *testing.T) {
		t.Parallel()
		eventMakers.RLock()
		before := len(eventMakers.bracket)
		eventMakers.RUnlock()
		func() {
			defer func() {
				if recover() == nil {
					t.Error("RegisterEventBracketHook(nil) did not panic")
				}
			}()
			RegisterEventBracketHook(nil)
		}()
		eventMakers.RLock()
		after := len(eventMakers.bracket)
		eventMakers.RUnlock()
		if after != before {
			t.Errorf("the registry holds %d bracket hooks after a nil registration, want %d", after, before)
		}
	})
}

// BeforeClock runs once every session has started and every role is bound, before the schedule's
// clock starts and before its first operation; its error ends the schedule with no operation run.
// An act runs at its offset beside the schedule's other operations, and an act at or past the
// schedule's duration is refused.
func TestBeforeClockRunsBeforeTheFirstOperationAndAnActRunsAtItsOffset(t *testing.T) {
	t.Parallel()
	sched, err := resolvePhysicalSchedule(Schedule{
		Seed:          71,
		Duration:      100 * time.Millisecond,
		Sessions:      []ProfileSession{{ID: 0, Topics: 1}, {ID: 1, Topics: 1}},
		Roles:         []ProfileRole{{ID: 0, Session: 1}},
		Registrations: []ProfileRegistration{{At: 10 * time.Millisecond, Session: 0, Topics: 2}},
		Messages:      []ProfileMessage{{At: 20 * time.Millisecond, Family: "agent", Recipients: []ProfileRecipients{{Kind: "session", IDs: []int{1}}}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	run := func(t *testing.T, beforeClock func(*EventContext, *eventTestSessions) func(context.Context) error, acts func(*EventContext, *eventTestSessions, *time.Time) []ScheduleAct) (*eventTestSessions, []EventRecord, error) {
		t.Helper()
		e, s, _ := newLaneTestContext(t)
		var start time.Time
		records, err := RunScheduleOnSessions(context.Background(), sched, s, nil, ScheduleRunOptions{
			Events: e,
			BindRole: func(_ context.Context, role, session string) error {
				s.log("bind " + role + " " + session)
				return nil
			},
			ScheduleStarted: func(at time.Time) { start = at },
			BeforeClock:     beforeClock(e, s),
			Acts:            acts(e, s, &start),
		})
		return s, records, err
	}
	t.Run("before the clock and an act at its offset", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			var beforeClockAt time.Time
			var actOffset time.Duration
			s, _, err := run(t, func(e *EventContext, s *eventTestSessions) func(context.Context) error {
				return func(context.Context) error {
					s.log("before-clock")
					beforeClockAt = e.now()
					return nil
				}
			}, func(e *EventContext, s *eventTestSessions, start *time.Time) []ScheduleAct {
				return []ScheduleAct{{At: 15 * time.Millisecond, Run: func(context.Context) error {
					s.log("act")
					actOffset = e.now().Sub(*start)
					return nil
				}}}
			})
			if err != nil {
				t.Fatal(err)
			}
			want := []string{
				"start load-session-00000000 r0", "start load-session-00000001 r1", "bind load-role-0 load-session-00000001",
				"before-clock", "follow load-session-00000000 2", "act", "direct load-session-00000000 load-session-00000001",
			}
			if !slices.Equal(s.calls, want) {
				t.Fatalf("calls:\n%s\nwant:\n%s", strings.Join(s.calls, "\n"), strings.Join(want, "\n"))
			}
			if actOffset != 15*time.Millisecond {
				t.Errorf("the act ran %s after the clock started, want 15ms", actOffset)
			}
			if beforeClockAt.IsZero() {
				t.Error("BeforeClock did not run")
			}
		})
	})
	t.Run("an error before the clock runs no operation", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			refused := errors.New("the fault could not be armed")
			actRan := false
			s, records, err := run(t, func(*EventContext, *eventTestSessions) func(context.Context) error {
				return func(context.Context) error { return refused }
			}, func(*EventContext, *eventTestSessions, *time.Time) []ScheduleAct {
				return []ScheduleAct{{At: 0, Run: func(context.Context) error { actRan = true; return nil }}}
			})
			if err != refused {
				t.Fatalf("the schedule returned %v, want BeforeClock's error as it is", err)
			}
			want := []string{"start load-session-00000000 r0", "start load-session-00000001 r1", "bind load-role-0 load-session-00000001"}
			if !slices.Equal(s.calls, want) || actRan || len(records) != 0 {
				t.Fatalf("calls %v, act ran %t, records %v; want only the starts and the bind", s.calls, actRan, records)
			}
		})
	})
	t.Run("an act at the schedule's duration is refused", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			_, _, err := run(t, func(*EventContext, *eventTestSessions) func(context.Context) error { return nil },
				func(*EventContext, *eventTestSessions, *time.Time) []ScheduleAct {
					return []ScheduleAct{{At: sched.Duration, Run: func(context.Context) error { return nil }}}
				})
			if err == nil || !strings.Contains(err.Error(), "outside duration") {
				t.Fatalf("an act at the schedule's duration ran: %v", err)
			}
		})
	})
}

// An event's evidence fields hold the registrations and frames of its own sessions alone, from the
// step's start, those before the event too: an event over two of three sessions and a move of two
// of four sessions record only those two sessions' records. A reconnect_all acts on every session,
// so it records all three.
func TestAnEventRecordsTheTranscriptsOfItsOwnSessionsFromTheStepsStart(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		event      ScheduledEvent
		population int
		want       []string
		moveKinds  bool
	}{
		{event: ScheduledEvent{Name: "new_delivery_epoch", Params: map[string]any{"sessions": 2}}, population: 3, want: []string{"s0", "s1"}},
		{event: ScheduledEvent{Name: "kill_delivering_replica", Params: map[string]any{"machine_id": "m0", "messages_after_move": 2}}, population: 4, want: []string{"s0", "s3"}, moveKinds: true},
		{event: ScheduledEvent{Name: "reconnect_all"}, population: 3, want: []string{"s0", "s1", "s2"}},
	} {
		t.Run(row.event.Name, func(t *testing.T) {
			t.Parallel()
			e, s, _ := newEventTestContext(t, row.population)
			stepStart := e.now()
			for i, spec := range e.SessionSpecs {
				s.frames = append(s.frames, FrameTranscript{SessionID: spec.ID, ListenerInstance: spec.Listener, StreamSeq: uint64(100 + i), StoredAt: stepStart, ReceivedAt: stepStart})
			}
			if err := e.sleep(context.Background(), time.Second); err != nil {
				t.Fatal(err)
			}
			record, err := RunEvent(context.Background(), e, row.event)
			if err != nil {
				t.Fatal(err)
			}
			kinds := []string{"registration_transcripts", "recipient_transcripts"}
			if row.moveKinds {
				kinds = append(kinds, "moved_registration_transcripts", "post_move_recipient_transcripts")
			}
			for _, kind := range kinds {
				i := slices.IndexFunc(record.Evidence, func(ev EventEvidence) bool { return ev.Kind == kind })
				if i < 0 {
					t.Fatalf("the record holds no %s evidence", kind)
				}
				earliest := map[string]time.Time{}
				note := func(id string, at time.Time) {
					if first, ok := earliest[id]; !ok || at.Before(first) {
						earliest[id] = at
					}
				}
				if strings.HasSuffix(kind, "registration_transcripts") {
					var answers []RegistrationTranscript
					if err := json.Unmarshal([]byte(record.Evidence[i].Detail), &answers); err != nil {
						t.Fatalf("%s: %v", kind, err)
					}
					for _, answer := range answers {
						note(answer.SessionID, answer.At)
					}
				} else {
					var frames []FrameTranscript
					if err := json.Unmarshal([]byte(record.Evidence[i].Detail), &frames); err != nil {
						t.Fatalf("%s: %v", kind, err)
					}
					for _, frame := range frames {
						note(frame.SessionID, frame.ReceivedAt)
					}
				}
				if got := slices.Sorted(maps.Keys(earliest)); !slices.Equal(got, row.want) {
					t.Errorf("%s holds the records of sessions %v, want %v", kind, got, row.want)
				}
				for id, first := range earliest {
					if !first.Equal(stepStart) {
						t.Errorf("%s keeps session %s's records from %s, want from the step's start %s", kind, id, first, stepStart)
					}
				}
			}
		})
	}
}

func timingTestRecoveries(t *testing.T, w *loadWorkload, phase map[string]any) {
	t.Helper()
	e, s, _ := newEventTestContext(t, 6)
	clock := &eventTestClock{at: phase["started_at"].(time.Time).Add(time.Nanosecond)}
	e.Now, e.Sleep, s.sent = clock.Now, clock.Sleep, clock.Now
	s.now = func() time.Time {
		if err := clock.Sleep(context.Background(), time.Nanosecond); err != nil {
			t.Fatal(err)
		}
		return clock.Now()
	}
	for i := range s.registrations {
		s.registrations[i].At = clock.Now().Add(-time.Nanosecond)
	}
	timingTestRecoveryEvents(t, w, phase, e, s)
}

func timingTestRecoveryEvents(t *testing.T, w *loadWorkload, phase map[string]any, e *EventContext, s *eventTestSessions) {
	t.Helper()
	e.StoreMessages = func(ctx context.Context, via, ids []string, count int) ([]MovedMessage, error) {
		s.awaitMoved(ids, via)
		if err := e.sleep(ctx, 2*time.Millisecond); err != nil {
			return nil, err
		}
		var messages []MovedMessage
		for i := range count {
			id := ids[i%len(ids)]
			message := MovedMessage{SessionID: id, Stored: StoredMessage{StreamSeq: uint64(1000 + i), StoredAt: e.now()}}
			messages = append(messages, message)
			if err := e.sleep(ctx, time.Millisecond); err != nil {
				return messages, err
			}
			s.receive(FrameTranscript{SessionID: id,
				StreamSeq: message.Stored.StreamSeq, StoredAt: message.Stored.StoredAt, ReceivedAt: e.now(), ReplySubject: "_INBOX.opaque.receipt"})
		}
		return messages, nil
	}
	name, step := phase["name"].(string), phase["step"].(int)
	for _, event := range []ScheduledEvent{
		{Name: "reconnect_all", Phase: name},
		{Name: "kill_delivering_replica", Phase: name, Params: map[string]any{"machine_id": "m0", "messages_after_move": 4}},
	} {
		s.atOnce = 0
		for _, spec := range e.SessionSpecs {
			if event.Name == "reconnect_all" || spec.Listener == "r0" {
				s.atOnce++
			}
		}
		if err := e.sleep(context.Background(), time.Nanosecond); err != nil {
			t.Fatal(err)
		}
		record, err := RunEvent(context.Background(), e, event)
		if err != nil {
			t.Fatal(err)
		}
		completeKillTimings(&record, s.Transcripts(), phase["ended_at"].(time.Time))
		if err := completeOwnMessages(&record, s.Transcripts()); err != nil {
			t.Fatal(err)
		}
		if err := w.writeEventRecord(context.Background(), &record, step); err != nil {
			t.Fatal(err)
		}
		w.events[event.Name] = append(w.events[event.Name], record)
	}
	phase["events"] = []string{"reconnect_all", "kill_delivering_replica"}
	phase["registration_transcripts"], phase["recipient_transcripts"] = s.Registrations(), s.Transcripts()
	phase["session_stops"] = append([]StopTranscript{}, s.stops...)
}

func TestRecoveryTimesRetainEachSessionAndUseTheKillTime(t *testing.T) {
	t.Parallel()
	t.Run("each reconnect including an unanswered session", func(t *testing.T) {
		t.Parallel()
		e, s, _ := newEventTestContext(t, 3)
		s.now = func() time.Time {
			if err := e.sleep(context.Background(), 3*time.Millisecond); err != nil {
				t.Fatal(err)
			}
			return e.now()
		}
		s.unanswered, s.unansweredListener = "s2", "r0"
		record, err := RunEvent(context.Background(), e, ScheduledEvent{Name: "reconnect_all", Phase: "recovery"})
		if err == nil || record.Outcome != "failed" {
			t.Fatalf("the unanswered reconnect did not keep the failure policy: %+v %v", record, err)
		}
		w, store := timingTestWorkload(t)
		if err := w.writeEventRecord(context.Background(), &record, 0); err != nil {
			t.Fatal(err)
		}
		parts := record.Fields["timing_observations"].(*ObservationParts)
		observed := map[string]SessionTiming{}
		var samples []float64
		for _, line := range timingTestLines(t, store, parts.Parts) {
			var observation SessionTiming
			if line.Kind != "current_again" || json.Unmarshal(line.Value, &observation) != nil {
				t.Fatalf("no reconnect observation: %+v", line)
			}
			observed[observation.SessionID] = observation
			if observation.MS != nil {
				samples = append(samples, *observation.MS)
			}
		}
		slices.Sort(samples)
		if len(observed) != 3 || parts.Count != 3 || observed["s0"].MS == nil || observed["s1"].MS == nil ||
			!slices.Equal(samples, []float64{6, 12}) || observed["s2"].MS != nil || observed["s2"].ObservedAt != nil ||
			!sameLatency(latencySummary(samples), record.Fields["current_again"].(LatencySummary)) || record.Fields["not_current"] != 1 {
			t.Fatalf("the reconnect lost a session or its own timing: %+v, %+v", observed, record.Fields)
		}
	})
	t.Run("kill to the message that waited for every recipient through step end", func(t *testing.T) {
		t.Parallel()
		e, s, _ := newEventTestContext(t, 9)
		origin := e.now()
		e.StoreMessages = func(_ context.Context, via, ids []string, count int) ([]MovedMessage, error) {
			s.awaitMoved(ids, via)
			if len(ids) != 3 || count != 1 {
				t.Fatalf("post-move storage changed: %v %d", ids, count)
			}
			if err := e.sleep(context.Background(), 15*time.Millisecond); err != nil {
				return nil, err
			}
			stored := StoredMessage{StreamSeq: 31, StoredAt: e.now()}
			s.receive(FrameTranscript{SessionID: "s0", StreamSeq: 31, StoredAt: stored.StoredAt, ReceivedAt: stored.StoredAt.Add(2 * time.Millisecond), ReplySubject: "_INBOX.opaque.receipt"})
			return []MovedMessage{{SessionID: "s0", Stored: stored}}, nil
		}
		e.StoreForEach = func(ctx context.Context, _, ids []string, then func(context.Context, int) error) ([]MovedMessage, error) {
			for _, frame := range []struct {
				id         string
				seq        uint64
				at, stored time.Duration
			}{{"s0", 1, -time.Millisecond, -3 * time.Millisecond},
				{"s0", 11, 2 * time.Millisecond, -2 * time.Millisecond},
				{"s0", 19, 4 * time.Millisecond, time.Millisecond},
				{"s3", 20, 25 * time.Millisecond, time.Millisecond},
				{"s6", 21, 35 * time.Millisecond, time.Millisecond}} {
				s.receive(FrameTranscript{SessionID: frame.id,
					StreamSeq: frame.seq, ReceivedAt: origin.Add(frame.at), StoredAt: origin.Add(frame.stored), ReplySubject: "_INBOX.opaque.receipt"})
			}
			waiting := map[string]uint64{"s0": 19, "s3": 20, "s6": 21}
			stored := make([]MovedMessage, len(ids))
			for i, id := range ids {
				stored[i] = MovedMessage{SessionID: id, Stored: StoredMessage{StreamSeq: waiting[id], StoredAt: origin.Add(time.Millisecond)}}
			}
			return stored, atOnce(ctx, len(ids), then)
		}
		record, err := RunEvent(context.Background(), e, ScheduledEvent{Name: "kill_delivering_replica", Phase: "recovery",
			Params: map[string]any{"machine_id": "m0", "messages_after_move": 1}})
		if err != nil {
			t.Fatal(err)
		}
		if !record.Fields["killed_at"].(time.Time).Equal(origin) {
			t.Fatalf("kill origin moved to storage: %+v", record.Fields)
		}
		through := origin.Add(30 * time.Millisecond)
		completeKillTimings(&record, s.Transcripts(), through)
		w, store := timingTestWorkload(t)
		if err := w.writeEventRecord(context.Background(), &record, 1); err != nil {
			t.Fatal(err)
		}
		parts := record.Fields["timing_observations"].(*ObservationParts)
		observed := map[string]SessionTiming{}
		var samples []float64
		for _, line := range timingTestLines(t, store, parts.Parts) {
			var observation SessionTiming
			if line.Kind != "next_delivery" || json.Unmarshal(line.Value, &observation) != nil {
				t.Fatalf("no next-delivery observation: %+v", line)
			}
			observed[observation.SessionID] = observation
			if observation.MS != nil {
				samples = append(samples, *observation.MS)
			}
			if observation.OriginAt == nil || !observation.OriginAt.Equal(origin) || !observation.ThroughAt.Equal(through) {
				t.Fatalf("delivery has a storage origin or an early observation boundary: %+v", observation)
			}
		}
		if len(observed) != 3 || parts.Count != 3 || observed["s0"].MS == nil || *observed["s0"].MS != 4 ||
			observed["s3"].MS == nil || *observed["s3"].MS != 25 || observed["s6"].MS != nil || observed["s6"].ObservedAt != nil ||
			observed["s0"].StreamSeq == nil || *observed["s0"].StreamSeq != 19 ||
			!sameLatency(latencySummary(samples), record.Fields["next_delivery"].(LatencySummary)) || record.Fields["no_delivery"] != 1 {
			t.Fatalf("kill timings lost identities, measured storage time, or chose another frame than the waiting one: %+v, %+v", observed, record.Fields)
		}
		data, err := json.Marshal(record)
		if err != nil || strings.Contains(string(data), "\"origin_at\"") || strings.Contains(string(data), "\"session_id\"") {
			t.Fatalf("the aggregate event duplicates individual observations: %s %v", data, err)
		}
	})
}
