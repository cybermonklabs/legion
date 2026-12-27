package envoyload

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/loadtest/listenerclient"
)

func TestProfileRoleRequestsKeepTheirActualCoreAndStoredEffects(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
	defer cancel()
	run := newWorkloadTestRun(ctx, t, nil)
	program := run.effective.Run.Programs[0]
	host, ports, err := testport.LoopbackPorts(1)
	if err != nil {
		t.Fatal(err)
	}
	program.Generations[0].Address = net.JoinHostPort(host, strconv.Itoa(ports[0]))
	run.effective.Run.Programs = []RunProgram{program}
	run.effective.Run.Sessions = []SessionShare{{MachineID: program.MachineID, Share: 1}}
	w, _ := startWorkloadTestListeners(ctx, t, run, "profile-role-effects", program)
	t.Cleanup(w.abandonSessions)
	instance := program.Generations[0].InstanceID
	driver, err := NewListenerSessions(ListenerSessionsConfig{
		Connect: w.connectSession, Listeners: map[string]*listenerclient.Client{instance: w.clients[instance]}, Seed: 731,
	})
	if err != nil {
		t.Fatal(err)
	}
	sessions := &workloadSessions{ListenerSessions: driver, work: w, specs: map[string]SessionSpec{}, roles: map[string]string{}}
	w.sessions = sessions
	for _, id := range []int{0, 1} {
		name := scheduleSessionID(id)
		if err := sessions.StartSession(ctx, SessionSpec{ID: name, Listener: instance, Policy: AnswerPolicy{Settles: true},
			RegistrationInterval: time.Hour, Topics: []string{contracts.LegacyAgentSubject(name), "notifications.load.unused"}}); err != nil {
			t.Fatal(err)
		}
	}
	p := &profileRuntime{work: w, identity: "role-effects", kept: map[string]profileKeptCopy{}}
	vacant := scheduleRoleID(900)
	exceptionSubject := bus.ExceptionTopicPrefix + contracts.RoleTopicPrefix + vacant
	exceptions, err := w.conn.SubscribeSync(exceptionSubject)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = exceptions.Unsubscribe() }()
	if err := w.conn.FlushWithContext(ctx); err != nil {
		t.Fatal(err)
	}
	before, err := w.drainStream(ctx)
	if err != nil {
		t.Fatal(err)
	}
	stream, err := w.legacy.StreamInfo(bus.Stream, nats.Context(ctx))
	if err != nil {
		t.Fatal(err)
	}
	if serviceFilterMatches(stream.Config.Subjects, exceptionSubject) {
		t.Fatal("the actual notification stream captures the role exception")
	}
	if err := p.roleRequest(ctx, sessions, scheduleSessionID(0), vacant, "refused", false, false); err != nil {
		t.Fatal(err)
	}
	exception, err := exceptions.NextMsgWithContext(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var envelope listenerwire.Envelope
	if err := json.Unmarshal(exception.Data, &envelope); err != nil || envelope.Topic != exceptionSubject {
		t.Fatalf("actual core exception = %s (%v)", exception.Data, err)
	}
	if _, err := w.drainStream(ctx); err != nil {
		t.Fatal(err)
	}
	for _, stored := range w.tracker.StoredAfter(before) {
		if stored.Family == "envoy_exceptions" {
			t.Fatalf("role exception unexpectedly became a store: %+v", stored)
		}
	}
	keptRole := scheduleRoleID(901)
	if err := p.roleRequest(ctx, sessions, scheduleSessionID(0), keptRole, "kept", true, false); err != nil {
		t.Fatal(err)
	}
	keep := peakKeep{role: 901, holder: 1, sender: 0, exchangeAt: 0, claimAt: 10 * time.Millisecond, completedBy: 3 * time.Second,
		beforeTopics: []string{contracts.LegacyAgentSubject(scheduleSessionID(1)), "notifications.load.unused"},
		afterTopics:  []string{contracts.LegacyAgentSubject(scheduleSessionID(1)), contracts.RoleTopicPrefix + keptRole}}
	claimCtx := context.WithValue(ctx, scheduledAtKey{}, time.Now().UTC())
	if err := p.claimKept(claimCtx, sessions, keep); err != nil {
		t.Fatal(err)
	}
	if _, err := w.drainStream(ctx); err != nil {
		t.Fatal(err)
	}
	copy := p.kept[keptRole]
	var forwards int
	for _, stored := range w.tracker.StoredAfter(copy.sequence) {
		if stored.Subject == contracts.LegacyAgentSubject(scheduleSessionID(1)) && stored.EventID == copy.eventID {
			forwards++
		}
	}
	if forwards != 1 || !slices.ContainsFunc(sessions.Transcripts(), func(frame FrameTranscript) bool {
		return frame.SessionID == scheduleSessionID(1) && frame.AnswerWord == bus.RelayReplyDone && frame.ReceiptAt != nil && frame.AnswerErr == ""
	}) {
		t.Fatalf("kept copy has %d stored forwards and frames %+v", forwards, sessions.Transcripts())
	}
	holder, err := sessions.running(scheduleSessionID(1))
	if err != nil {
		t.Fatal(err)
	}
	sessions.mu.Lock()
	delete(sessions.roles, keptRole)
	sessions.mu.Unlock()
	entered, resume := make(chan struct{}), make(chan struct{})
	w.opts.HTTP = &http.Client{Transport: profileTransitionTransport{
		base: http.DefaultTransport,
		before: func(req *http.Request) error {
			if req.URL.Path == "/v1/interests/unsubscribe" {
				close(entered)
				select {
				case <-resume:
				case <-req.Context().Done():
					return req.Context().Err()
				}
			}
			return nil
		},
	}}
	released := make(chan error, 1)
	go func() { released <- p.cleanupRoles(ctx, sessions, []peakKeep{keep}) }()
	testwait.Receive(t, "fresh role release to enter the real listener call", entered)
	if len(holder.turn) != 1 {
		close(resume)
		t.Fatal("fresh role release did not serialize with registrations")
	}
	registered := make(chan error, 1)
	go func() {
		if err := holder.takeTurn(ctx); err != nil {
			registered <- err
			return
		}
		defer func() { <-holder.turn }()
		registered <- sessions.register(ctx, holder)
	}()
	close(resume)
	if err := testwait.Receive(t, "fresh role release to confirm vacancy", released); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "registration after role release", registered); err != nil {
		t.Fatal(err)
	}
	claim, err := w.readRoleClaim(ctx, keptRole)
	if err != nil || claim.Found {
		t.Fatalf("fresh role with a missing local entry was not released: %+v (%v)", claim, err)
	}
	raw, _, err := w.call(ctx, http.MethodGet, holder.client.URL+"/v1/interests/"+holder.id, nil)
	if err != nil {
		t.Fatal(err)
	}
	var row listenerwire.InterestRow
	if err := json.Unmarshal(raw, &row); err != nil || slices.Contains(row.Topics, contracts.RoleTopicPrefix+keptRole) {
		t.Fatalf("registration restored a released role topic: %s (%v)", raw, err)
	}
}

func TestKeptClaimAllowsLateCompletionInsideTheScheduleLimitAndRefusesPastIt(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
	defer cancel()
	sched, err := buildRampedSchedule(resolveTestProfile(t, committedTestProfiles(t), "1", nil), 20261201, time.Minute, 5*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	scheduled := sched.resolved.profile.keeps[0]
	window := scheduled.completedBy - scheduled.exchangeAt
	claimOffset := scheduled.claimAt - scheduled.exchangeAt

	run := newWorkloadTestRun(ctx, t, nil)
	program := run.effective.Run.Programs[0]
	host, ports, err := testport.LoopbackPorts(1)
	if err != nil {
		t.Fatal(err)
	}
	program.Generations[0].Address = net.JoinHostPort(host, strconv.Itoa(ports[0]))
	run.effective.Run.Programs = []RunProgram{program}
	run.effective.Run.Sessions = []SessionShare{{MachineID: program.MachineID, Share: 1}}
	w, _ := startWorkloadTestListeners(ctx, t, run, "profile-kept-window", program)
	t.Cleanup(w.abandonSessions)
	instance := program.Generations[0].InstanceID
	driver, err := NewListenerSessions(ListenerSessionsConfig{
		Connect: w.connectSession, Listeners: map[string]*listenerclient.Client{instance: w.clients[instance]}, Seed: 731,
	})
	if err != nil {
		t.Fatal(err)
	}
	sessions := &workloadSessions{ListenerSessions: driver, work: w, specs: map[string]SessionSpec{}, roles: map[string]string{}}
	w.sessions = sessions
	for _, id := range []int{0, 1, 2} {
		name := scheduleSessionID(id)
		if err := sessions.StartSession(ctx, SessionSpec{ID: name, Listener: instance, Policy: AnswerPolicy{Settles: true},
			RegistrationInterval: time.Hour, Topics: []string{contracts.LegacyAgentSubject(name), "notifications.load.unused"}}); err != nil {
			t.Fatal(err)
		}
	}
	p := &profileRuntime{work: w, identity: "kept-window", kept: map[string]profileKeptCopy{}}

	inTimeRole := scheduleRoleID(910)
	if err := p.roleRequest(ctx, sessions, scheduleSessionID(0), inTimeRole, "kept", true, false); err != nil {
		t.Fatal(err)
	}
	inTimeKeep := peakKeep{
		role: 910, holder: 1, sender: 0, exchangeAt: 0, claimAt: claimOffset, completedBy: window,
		beforeTopics: []string{contracts.LegacyAgentSubject(scheduleSessionID(1)), "notifications.load.unused"},
		afterTopics:  []string{contracts.LegacyAgentSubject(scheduleSessionID(1)), contracts.RoleTopicPrefix + inTimeRole},
	}
	exchangeAt := time.Now().UTC().Add(-2100 * time.Millisecond)
	if err := p.claimKept(context.WithValue(ctx, scheduledAtKey{}, exchangeAt), sessions, inTimeKeep); err != nil {
		t.Fatalf("completion 2.1s after exchange failed (window=%v): %v", window, err)
	}
	var foundExchange bool
	for _, part := range w.oc.Recorder.eventParts {
		raw, err := run.store.ReadObject(ctx, part.Object, part.ObjectGeneration)
		if err != nil {
			t.Fatal(err)
		}
		scanner := bufio.NewScanner(bytes.NewReader(raw))
		for scanner.Scan() {
			var line struct {
				Kind  string `json:"kind"`
				Value struct {
					Role       string    `json:"role"`
					ExchangeAt time.Time `json:"exchange_at"`
					ObservedAt time.Time `json:"observed_at"`
					Deadline   time.Time `json:"deadline"`
				} `json:"value"`
			}
			if err := json.Unmarshal(scanner.Bytes(), &line); err != nil {
				t.Fatal(err)
			}
			if line.Kind == "profile_kept_completion" && line.Value.Role == inTimeRole {
				if !line.Value.ExchangeAt.Equal(exchangeAt) {
					t.Fatalf("profile_kept_completion exchange_at = %v, want %v", line.Value.ExchangeAt, exchangeAt)
				}
				if !line.Value.ObservedAt.After(line.Value.ExchangeAt.Add(2*time.Second)) || line.Value.ObservedAt.After(line.Value.Deadline) {
					t.Fatalf("profile_kept_completion timings out of order: exchange=%v observed=%v deadline=%v", line.Value.ExchangeAt, line.Value.ObservedAt, line.Value.Deadline)
				}
				foundExchange = true
			}
		}
		if err := scanner.Err(); err != nil {
			t.Fatal(err)
		}
	}
	if !foundExchange {
		t.Fatal("profile_kept_completion event with exchange_at was not recorded")
	}

	lateRole := scheduleRoleID(911)
	if err := p.roleRequest(ctx, sessions, scheduleSessionID(0), lateRole, "kept", true, false); err != nil {
		t.Fatal(err)
	}
	lateKeep := peakKeep{
		role: 911, holder: 2, sender: 0, exchangeAt: 0, claimAt: claimOffset, completedBy: window,
		beforeTopics: []string{contracts.LegacyAgentSubject(scheduleSessionID(2)), "notifications.load.unused"},
		afterTopics:  []string{contracts.LegacyAgentSubject(scheduleSessionID(2)), contracts.RoleTopicPrefix + lateRole},
	}
	pastLimit := time.Now().UTC().Add(-(window + 50*time.Millisecond))
	if err := p.claimKept(context.WithValue(ctx, scheduledAtKey{}, pastLimit), sessions, lateKeep); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("completion past limit = %v, want context.DeadlineExceeded", err)
	}
}
