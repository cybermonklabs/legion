//go:build intake_harness && unix

package harness

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/listenertest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/loadtest/envoyload"
	"github.com/sjawhar/envoy/loadtest/listenerclient"
)

// This adapter supplies ScheduleRunOptions' transport-independent callbacks.
// BuildSchedule, RunScheduleOnSessions, ListenerSessions, OfferedTracker,
// RecipientLedger and DeliveryAccounting are the existing shared implementations.
// The callback behavior follows workload.go runStep: one family publish, actual
// direct/role forwards, and the named service durables, rather than replacing the
// one-times profile with a hand-written send loop. Corpus replay substitutes for
// the webhook axis exactly as runStep's replay_rate_per_s does.
//
// Source seam: workload.go's callback builder (loadWorkload.runStep) is private
// and coupled to loadWorkload's own cluster/process owner. ScheduleRunOptions is
// the public seam in envoyload used here to drive the exact resolved one-times
// schedule against the native launcher's stack.
type apartProfileWork struct {
	r           *apartRun
	ctx         context.Context
	cancel      context.CancelFunc
	sessions    *apartProfileSessions
	tracker     *envoyload.OfferedTracker
	ledger      *envoyload.RecipientLedger
	js          nats.JetStreamContext
	started     chan time.Time
	finished    chan struct{}
	err         error
	ended       time.Time
	start       time.Time
	replay      envoyload.ReplayResult
	mu          sync.Mutex
	current     *listenertest.Listener
	instance    string
	generation  int
	clients     map[string]*listenerclient.Client
	failures    []apartOperationFailure
	failedSends []apartFailedSessionSend
}

// apartMigration is one move of the profile's live sessions to a new listener process within
// apartMoveBound, and the sessions a failed churn left stopped that it started again there.
// RefusedAttempts and RetriedMoves are read from the sessions' registration transcript
// (apartMoveRefusals): the move registrations the new listener did not take, and the moved
// sessions that needed at least one more attempt.
type apartMigration struct {
	Instance        string    `json:"instance"`
	StartedAt       time.Time `json:"started_at"`
	Took            string    `json:"took"`
	Bound           string    `json:"bound"`
	BoundReached    bool      `json:"bound_reached"`
	Sessions        int       `json:"sessions"`
	Moved           int       `json:"moved"`
	MoveFailed      int       `json:"move_failed"`
	RefusedAttempts int       `json:"refused_attempts"`
	RetriedMoves    int       `json:"retried_moves"`
	Restores        int       `json:"restores"`
	Restored        int       `json:"restored"`
}

type apartOperationFailure struct {
	At        time.Time `json:"at"`
	Operation string    `json:"operation"`
	Error     string    `json:"error"`
}

type apartFailedSessionSend struct {
	At     time.Time `json:"at"`
	Kind   string    `json:"kind"`
	Target string    `json:"target"`
	Error  string    `json:"error"`
}

type apartProfileSessions struct {
	*envoyload.ListenerSessions
	work        *apartProfileWork
	mu          sync.Mutex
	specs       map[string]envoyload.SessionSpec
	failedChurn map[string]envoyload.SessionSpec
	roles       map[string]string
	roleByIndex map[int]string
	roleByHold  map[string]string
	preparing   bool
}

func apartStartProfile(t *testing.T, ctx context.Context, r *apartRun, listener *listenertest.Listener) *apartProfileWork {
	t.Helper()
	ctx, cancel := context.WithCancel(ctx)
	w := &apartProfileWork{
		r:          r,
		ctx:        ctx,
		cancel:     cancel,
		tracker:    envoyload.NewOfferedTracker(),
		ledger:     envoyload.NewRecipientLedger(),
		started:    make(chan time.Time, 1),
		finished:   make(chan struct{}),
		current:    listener,
		instance:   "apart-listener-1",
		generation: 1,
		clients:    map[string]*listenerclient.Client{},
	}
	conn := apartConnect(t, r, "apart-driver")
	var err error
	w.js, err = conn.JetStream()
	if err != nil {
		t.Fatal(err)
	}
	modern, err := jetstream.New(conn)
	if err != nil {
		t.Fatal(err)
	}
	// The profile publishes its other family on notifications.load.other.<id> and its sessions
	// follow notifications.load.topic.<n>. The stream carries neither until notifications.load.>
	// is added, as the shared workload adds it, so the first such publish has no stream to answer.
	stream, err := modern.Stream(ctx, bus.Stream)
	if err != nil {
		t.Fatalf("read %s: %v", bus.Stream, err)
	}
	if config := stream.CachedInfo().Config; !slices.Contains(config.Subjects, apartLoadSubjects) {
		config.Subjects = append(config.Subjects, apartLoadSubjects)
		if _, err := modern.UpdateStream(ctx, config); err != nil {
			t.Fatalf("add %s to %s: %v", apartLoadSubjects, bus.Stream, err)
		}
	}
	if err := w.tracker.ObserveStream(ctx, modern, bus.Stream); err != nil {
		t.Fatal(err)
	}
	client := &listenerclient.Client{URL: listener.URL, Token: r.token, HTTP: &http.Client{Timeout: 10 * time.Second}}
	w.clients[w.instance] = client
	driver, err := envoyload.NewListenerSessions(envoyload.ListenerSessionsConfig{
		Seed:      apartSeed,
		Listeners: map[string]*listenerclient.Client{w.instance: client},
		Connect: func(id string) (*nats.Conn, error) {
			option, err := nats.NkeyOptionFromSeed(r.stack.SeedFiles["apart-"+id])
			if err != nil {
				return nil, err
			}
			return nats.Connect(r.stack.URLs(), option, nats.Name("apart-session-"+id), nats.Timeout(5*time.Second))
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	w.sessions = &apartProfileSessions{
		ListenerSessions: driver,
		work:             w,
		specs:            map[string]envoyload.SessionSpec{},
		failedChurn:      map[string]envoyload.SessionSpec{},
		roles:            map[string]string{},
		roleByIndex:      map[int]string{},
		roleByHold:       map[string]string{},
		preparing:        true,
	}
	questionURL, err := apartQuestionSeed(ctx, r)
	if err != nil {
		t.Fatal(err)
	}
	services := map[int]*nats.Subscription{}
	for _, message := range r.schedule.Messages {
		for _, group := range message.Recipients {
			if group.Kind != envoyload.RecipientServiceDurable {
				continue
			}
			for _, recipient := range group.IDs {
				if services[recipient] != nil {
					continue
				}
				name := fmt.Sprintf("load-service-%d", recipient)
				if _, err := w.js.AddConsumer(bus.Stream, &nats.ConsumerConfig{Durable: name, AckPolicy: nats.AckExplicitPolicy}, nats.Context(ctx)); err != nil {
					t.Fatal(err)
				}
				sub, err := w.js.PullSubscribe("", name, nats.Bind(bus.Stream, name))
				if err != nil {
					t.Fatal(err)
				}
				services[recipient] = sub
				w.ledger.PutServiceDurable(envoyload.ServiceDurableRecord{Name: name, FilterSubjects: []string{"notifications.>"}, Active: true})
				t.Cleanup(func() { _ = sub.Unsubscribe() })
			}
		}
	}
	events := &envoyload.EventContext{
		Replicas:    []envoyload.ReplicaProcess{{MachineID: r.machine, InstanceID: w.instance, Address: strings.TrimPrefix(listener.URL, "http://")}},
		SettleBound: apartSettle,
	}
	options := envoyload.ScheduleRunOptions{Events: events, StartConcurrency: 4}
	options.BindRole = func(ctx context.Context, role, id string) error {
		if err := w.sessions.ListenerSessions.BindRole(ctx, id, role); err != nil {
			return err
		}
		w.sessions.recordRole(role, id)
		w.ledger.PutRole(envoyload.RoleRecord{Role: role, HolderSessionID: id, KeptCopy: true})
		return nil
	}
	options.QuestionMap = func(ctx context.Context) error {
		w.tracker.RecordQuestionMap(time.Now().UTC())
		_, err := apartDispatchCall(ctx, r, http.MethodGet, questionURL, nil)
		if err != nil {
			w.failed("question-map", err)
		}
		return err
	}
	var messageNumber uint64
	options.Message = func(ctx context.Context, message envoyload.ProfileMessage) error {
		messageNumber++
		id := fmt.Sprintf("load-%d", messageNumber)
		subject := "notifications." + message.Family + ".load." + id
		switch message.Family {
		case "envoy_kept":
			subject = bus.KeptTopicPrefix + "load." + id
		case "agent":
			subject = "notifications.agent.load-" + id
		case "other":
			subject = "notifications.load.other." + id
		}
		envelope := listenerwire.Envelope{
			EventID:        id,
			TraceID:        id,
			Source:         "agent",
			SourceEventID:  id,
			Topic:          subject,
			DedupeKey:      id,
			IssuedAt:       time.Now().UnixMilli(),
			PayloadSummary: "Load workload",
		}
		raw, err := json.Marshal(envelope)
		if err != nil {
			return err
		}
		if _, err := w.js.Publish(subject, raw, nats.Context(ctx)); err != nil {
			w.failed("family-publish", err)
			return err
		}
		client := w.client()
		for _, group := range message.Recipients {
			for _, recipient := range group.IDs {
				var err error
				var target string
				switch group.Kind {
				case envoyload.RecipientSession:
					if recipient >= len(events.SessionSpecs) {
						return fmt.Errorf("profile recipient %d is absent", recipient)
					}
					target = events.SessionSpecs[recipient].ID
					err = client.Send(ctx, listenerwire.SendRequest{
						MessageBody:   listenerwire.MessageBody{Source: "agent", Message: "Load workload"},
						TargetSession: target,
					})
				case envoyload.RecipientRole:
					if recipient >= len(r.schedule.Roles) {
						return fmt.Errorf("profile role %d is absent", recipient)
					}
					holder := events.SessionSpecs[r.schedule.Roles[recipient].Session].ID
					role := w.sessions.roleFor(recipient, holder)
					if role == "" {
						return fmt.Errorf("profile role %d has no bound holder", recipient)
					}
					target = role
					w.tracker.RecordRoleSend(time.Now().UTC())
					err = client.Publish(ctx, listenerwire.PublishRequest{
						MessageBody: listenerwire.MessageBody{Source: "agent", Message: "Load workload"},
						Topic:       "notifications.role." + role,
					})
				case envoyload.RecipientServiceDurable:
					fetchCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
					messages, fetchErr := services[recipient].Fetch(1, nats.Context(fetchCtx))
					cancel()
					for _, received := range messages {
						err = errors.Join(err, received.Ack())
					}
					if fetchErr != nil && !(errors.Is(fetchErr, context.DeadlineExceeded) && ctx.Err() == nil) {
						err = errors.Join(err, fetchErr)
					}
				default:
					return fmt.Errorf("unsupported one-times recipient kind %q", group.Kind)
				}
				if err != nil {
					w.failed("message/"+group.Kind, err)
					if group.Kind == envoyload.RecipientSession || group.Kind == envoyload.RecipientRole {
						w.recordFailedSend(group.Kind, target, err)
					}
					// In baseline mode, a fold restart terminates the listener and
					// breaks HTTP session/role sends. Record the exact failed send
					// rather than aborting the schedule early so the full window
					// measures actual loss across the transition.
					if !r.baseline || group.Kind == envoyload.RecipientServiceDurable {
						return err
					}
				}
			}
		}
		return nil
	}
	// Ordinary corpus replay owns the webhook axis during the steady window,
	// matching loadWorkload.runStep's replay_rate_per_s replacement.
	schedule := r.schedule
	schedule.Webhooks = nil
	replayDone := make(chan struct{})
	stopSampler := make(chan struct{})
	samplerDone := make(chan struct{})
	var replayErr error
	options.ScheduleStarted = func(at time.Time) {
		w.start = at
		w.sessions.mu.Lock()
		w.sessions.preparing = false
		w.sessions.mu.Unlock()
		w.started <- at
		go func() {
			defer close(samplerDone)
			ticker := time.NewTicker(10 * time.Second)
			defer ticker.Stop()
			record := func() {
				w.sessions.mu.Lock()
				live, roles := len(w.sessions.specs), len(w.sessions.roles)
				w.sessions.mu.Unlock()
				w.tracker.RecordGaugeSample(time.Now().UTC(), live, roles)
			}
			record()
			for {
				select {
				case <-stopSampler:
					return
				case <-ctx.Done():
					return
				case <-ticker.C:
					record()
				}
			}
		}()
		go func() {
			defer close(replayDone)
			if err := apartUntil(ctx, at.Add(apartRamp)); err != nil {
				replayErr = err
				return
			}
			base := "http://" + r.stack.Receiver().Address
			var target func() string
			if r.baseline {
				base = w.listener().URL
				target = func() string { return w.listener().URL }
			}
			w.replay, replayErr = envoyload.ReplayCorpus(ctx, r.corpusDir, apartReplayConfig(r, base, apartSteady, target, nil))
			for _, d := range w.replay.Deliveries {
				w.tracker.RecordWebhookDelivery(d.SentAt, strings.TrimPrefix(d.Route, "/webhook/"), d.Event)
			}
		}()
	}
	go func() {
		defer close(w.finished)
		_, w.err = envoyload.RunScheduleOnSessions(ctx, schedule, w.sessions, nil, options)
		w.ended = time.Now().UTC()
		if w.start.IsZero() {
			w.started <- time.Time{}
			return
		}
		close(stopSampler)
		<-samplerDone
		if w.err != nil {
			cancel()
		}
		<-replayDone
		w.err = errors.Join(w.err, replayErr)
	}()
	return w
}

func (s *apartProfileSessions) isPreparing() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.preparing
}

func (s *apartProfileSessions) recordRole(role, holder string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.roles[role] = holder
	s.roleByHold[holder] = role
	if suffix, ok := strings.CutPrefix(role, "load-role-"); ok {
		if idx, err := strconv.Atoi(suffix); err == nil {
			s.roleByIndex[idx] = role
		}
	}
}

func (s *apartProfileSessions) roleFor(index int, holder string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if role, ok := s.roleByIndex[index]; ok {
		return role
	}
	return s.roleByHold[holder]
}

func (s *apartProfileSessions) StartSession(ctx context.Context, spec envoyload.SessionSpec) error {
	s.work.mu.Lock()
	spec.Listener = s.work.instance
	s.work.mu.Unlock()
	start := spec
	start.RegistrationInterval = spec.RegistrationInterval * 3 / 2
	if err := apartRegistrationCall(ctx, func() error { return s.ListenerSessions.StartSession(ctx, start) }); err != nil {
		s.work.failed("session-start", err)
		if !s.isPreparing() && s.work.r.baseline {
			s.mu.Lock()
			s.failedChurn[spec.ID] = spec
			s.mu.Unlock()
			return nil
		}
		return err
	}
	s.mu.Lock()
	delete(s.failedChurn, spec.ID)
	s.specs[spec.ID] = spec
	var roles []string
	for role, holder := range s.roles {
		if holder == spec.ID {
			roles = append(roles, role)
		}
	}
	s.mu.Unlock()
	sort.Strings(roles)
	for _, role := range roles {
		if err := s.ListenerSessions.BindRole(ctx, spec.ID, role); err != nil {
			s.work.failed("session-rebind-role", err)
			if !s.isPreparing() && s.work.r.baseline {
				continue
			}
			return err
		}
	}
	s.work.tracker.RecordSessionStart(time.Now().UTC())
	s.work.ledger.PutSession(envoyload.SessionRecord{SessionID: spec.ID, Topics: spec.Topics, State: envoyload.SessionLive, ValidRow: true})
	return nil
}

func (s *apartProfileSessions) StopSession(ctx context.Context, id string) error {
	err := s.ListenerSessions.StopSession(ctx, id)
	// ListenerSessions.StopSession removes and closes the session even when
	// the HTTP hand-back or delete fails during a baseline listener outage.
	if err == nil || (!s.isPreparing() && s.work.r.baseline) {
		s.mu.Lock()
		spec, had := s.specs[id]
		delete(s.specs, id)
		s.mu.Unlock()
		if had {
			s.work.ledger.PutSession(envoyload.SessionRecord{SessionID: id, Topics: spec.Topics, State: envoyload.SessionStopped, Retained: true, ValidRow: true})
			s.work.tracker.RecordSessionEnd(time.Now().UTC())
		}
	}
	if err != nil {
		s.work.failed("session-stop", err)
		if !s.isPreparing() && s.work.r.baseline {
			return nil
		}
		return err
	}
	return nil
}

func (s *apartProfileSessions) FollowTopics(ctx context.Context, id string, topics []string) error {
	if err := apartRegistrationCall(ctx, func() error { return s.ListenerSessions.FollowTopics(ctx, id, topics) }); err != nil {
		s.work.failed("registration", err)
		if !s.isPreparing() && s.work.r.baseline {
			return nil
		}
		return err
	}
	s.mu.Lock()
	spec := s.specs[id]
	spec.Topics = append([]string(nil), topics...)
	s.specs[id] = spec
	s.mu.Unlock()
	s.work.ledger.PutSession(envoyload.SessionRecord{SessionID: id, Topics: topics, State: envoyload.SessionLive, ValidRow: true})
	return nil
}

func (s *apartProfileSessions) SendRole(ctx context.Context, from, role, text string) error {
	s.work.tracker.RecordRoleSend(time.Now().UTC())
	err := s.ListenerSessions.SendRole(ctx, from, role, text)
	if err != nil {
		s.work.failed("role-send", err)
		s.work.recordFailedSend(envoyload.RecipientRole, role, err)
		if !s.isPreparing() && s.work.r.baseline {
			return nil
		}
	}
	return err
}

// Match workload.go retryTransientListener, including its refusal policy. No
// transport refusal or failed send is retried and called a receipt.
func apartRegistrationCall(ctx context.Context, fn func() error) error {
	var err error
	for attempt := range 6 {
		err = fn()
		if err == nil || !(strings.Contains(err.Error(), ": 503 ") || strings.Contains(err.Error(), "consumer_error") || strings.Contains(err.Error(), "the message bus did not answer")) {
			return err
		}
		if waitErr := apartUntil(ctx, time.Now().Add(time.Duration(attempt+1)*300*time.Millisecond)); waitErr != nil {
			return err
		}
	}
	return err
}

func (w *apartProfileWork) failed(operation string, err error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.failures = append(w.failures, apartOperationFailure{
		At:        time.Now().UTC(),
		Operation: operation,
		Error:     apartClean(w.r, err.Error()),
	})
}

func (w *apartProfileWork) recordFailedSend(kind, target string, err error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.failedSends = append(w.failedSends, apartFailedSessionSend{
		At:     time.Now().UTC(),
		Kind:   kind,
		Target: target,
		Error:  apartClean(w.r, err.Error()),
	})
}

func (w *apartProfileWork) failedSendsIn(start, end time.Time) []apartFailedSessionSend {
	w.mu.Lock()
	defer w.mu.Unlock()
	var out []apartFailedSessionSend
	for _, item := range w.failedSends {
		if !item.At.Before(start) && item.At.Before(end) {
			out = append(out, item)
		}
	}
	return out
}

func (w *apartProfileWork) listener() *listenertest.Listener {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.current
}

func (w *apartProfileWork) client() *listenerclient.Client {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.clients[w.instance]
}

// apartMoveWorkers and apartMoveBound are the pool and the bound a move of the live sessions to a
// new listener process runs with.
const (
	apartMoveWorkers = 4
	apartMoveBound   = 2 * time.Minute
)

// move moves every live session to next and starts again there each session a failed churn left
// stopped, all within apartMoveBound. A move takes the registration retry the profile's other
// registrations take (apartRegistrationCall), as a client retries a listener's transient refusal;
// each refused attempt stays in the sessions' registration transcript, which the migration's
// refusal counts are read from. Each move or start that still fails is recorded as an operation
// failure, and the migration it returns counts them, so a caller's check reads the move whole.
func (w *apartProfileWork) move(t *testing.T, next *listenertest.Listener) apartMigration {
	t.Helper()
	w.mu.Lock()
	previous := w.instance
	w.generation++
	instance := fmt.Sprintf("apart-listener-%d", w.generation)
	w.mu.Unlock()
	if err := w.sessions.RegisterListener(instance, next.URL, previous); err != nil {
		t.Fatal(err)
	}
	w.mu.Lock()
	w.current = next
	w.instance = instance
	w.clients[instance] = &listenerclient.Client{URL: next.URL, Token: w.r.token, HTTP: &http.Client{Timeout: 10 * time.Second}}
	w.mu.Unlock()

	w.sessions.mu.Lock()
	ids := make([]string, 0, len(w.sessions.specs))
	for id := range w.sessions.specs {
		ids = append(ids, id)
	}
	var restore []envoyload.SessionSpec
	for _, spec := range w.sessions.failedChurn {
		restore = append(restore, spec)
	}
	w.sessions.mu.Unlock()
	sort.Strings(ids)

	migration := apartMigration{Instance: instance, StartedAt: time.Now().UTC(), Bound: apartMoveBound.String(), Sessions: len(ids), Restores: len(restore)}
	moveCtx, cancel := context.WithTimeout(context.Background(), apartMoveBound)
	defer cancel()
	ch := make(chan string, len(ids))
	for _, id := range ids {
		ch <- id
	}
	close(ch)
	var wg sync.WaitGroup
	var counted sync.Mutex
	for range apartMoveWorkers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for id := range ch {
				err := apartMoveOne(moveCtx, w.sessions, id, instance)
				counted.Lock()
				if err != nil {
					migration.MoveFailed++
				} else {
					migration.Moved++
				}
				counted.Unlock()
				if err != nil {
					w.failed("session-move", err)
					continue
				}
				w.sessions.mu.Lock()
				if spec, ok := w.sessions.specs[id]; ok {
					spec.Listener = instance
					w.sessions.specs[id] = spec
				}
				w.sessions.mu.Unlock()
			}
		}()
	}
	wg.Wait()
	migration.RefusedAttempts, migration.RetriedMoves = apartMoveRefusals(w.sessions.Registrations(), instance, migration.StartedAt)
	for _, spec := range restore {
		// The wrapper records a failed start, and in a baseline run keeps the session among the
		// failed churn rather than among the live ones.
		if err := w.sessions.StartSession(moveCtx, spec); err != nil {
			continue
		}
		w.sessions.mu.Lock()
		_, live := w.sessions.specs[spec.ID]
		w.sessions.mu.Unlock()
		if live {
			migration.Restored++
		}
	}
	migration.Took = time.Since(migration.StartedAt).String()
	migration.BoundReached = moveCtx.Err() != nil
	return migration
}

// apartMover moves one session to another listener process (envoyload.ListenerSessions.MoveSession).
type apartMover interface {
	MoveSession(ctx context.Context, sessionID, listener string) error
}

// apartMoveOne moves session id to instance, retrying a transient refusal as the profile's other
// registrations do (apartRegistrationCall). A retried MoveSession sends the same session, epoch,
// client instance, roles and resume point, since a failed attempt leaves the session it moves in
// place.
func apartMoveOne(ctx context.Context, sessions apartMover, id, instance string) error {
	return apartRegistrationCall(ctx, func() error { return sessions.MoveSession(ctx, id, instance) })
}

// apartMoveRefusals reads a move to instance that started at started from the registration
// transcript: each session's registrations at instance up to the first one the listener took are
// its move attempts, since a session registers there on its own only after its move succeeded.
// It answers the attempts the listener refused or that got no answer, and the sessions it took
// after at least one of them.
func apartMoveRefusals(registrations []envoyload.RegistrationTranscript, instance string, started time.Time) (refused, retried int) {
	slices.SortStableFunc(registrations, func(a, b envoyload.RegistrationTranscript) int { return a.At.Compare(b.At) })
	taken := map[string]bool{}
	refusedBy := map[string]bool{}
	for _, rec := range registrations {
		if rec.ListenerInstance != instance || rec.At.Before(started) || taken[rec.SessionID] {
			continue
		}
		if rec.Status == http.StatusOK {
			taken[rec.SessionID] = true
			continue
		}
		refused++
		refusedBy[rec.SessionID] = true
	}
	for id := range refusedBy {
		if taken[id] {
			retried++
		}
	}
	return refused, retried
}

func (w *apartProfileWork) snapshot(t *testing.T, start, end time.Time) envoyload.StorageToReceiptSummary {
	t.Helper()
	_, js := w.r.stack.Provisioning(t)
	info, err := js.StreamInfo(bus.Stream)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := w.tracker.DrainTo(ctx, info.State.LastSeq); err != nil {
		t.Fatal(err)
	}
	var stored []envoyload.StoredMessage
	for _, message := range w.tracker.Stored() {
		if !message.StoredAt.Before(start) && message.StoredAt.Before(end) {
			stored = append(stored, message)
		}
	}
	return (envoyload.DeliveryAccounting{Registrations: w.sessions.Registrations()}).CountStorageToReceipt(stored, w.ledger, w.sessions.Transcripts(), nil)
}

func (w *apartProfileWork) settle(t *testing.T) {
	t.Helper()
	testwait.Holds(apartSettle, 200*time.Millisecond, func() bool {
		return w.snapshot(t, w.start, w.ended).Lost == 0
	})
}

func (w *apartProfileWork) write(t *testing.T) {
	t.Helper()
	registrations := w.sessions.Registrations()
	for _, registration := range registrations {
		w.tracker.RecordRegistration(registration.At, len(registration.Topics))
	}
	w.sessions.mu.Lock()
	live, roles := len(w.sessions.specs), len(w.sessions.roles)
	w.sessions.mu.Unlock()
	if w.ended.After(w.start.Add(apartRamp)) {
		w.tracker.RecordGaugeSample(w.ended.Add(-time.Nanosecond), live, roles)
	}
	for _, message := range w.tracker.Stored() {
		w.tracker.RecordEligibleRecipients(message.StreamSeq, w.ledger.EligibleRecipients(message).ByKind)
	}
	w.mu.Lock()
	failures := append([]apartOperationFailure(nil), w.failures...)
	failedSends := append([]apartFailedSessionSend(nil), w.failedSends...)
	w.mu.Unlock()
	counts := w.snapshot(t, w.start.Add(apartRamp), w.ended)
	apartWrite(t, w.r.out, "apart-profile.json", map[string]any{
		"profile":                  w.r.profile,
		"seed":                     apartSeed,
		"started_at":               w.start,
		"ramp_end_at":              w.start.Add(apartRamp),
		"ended_at":                 w.ended,
		"schedule_target":          w.r.schedule.MeasureOffered(),
		"offered":                  w.tracker.MeasureSteadyWindow(w.start.Add(apartRamp), w.ended),
		"counts":                   counts,
		"stored":                   w.tracker.Stored(),
		"observer_consumer_errors": w.tracker.ConsumerErrors(),
		"observer_direct_reads":    w.tracker.DirectReads(),
		"registration_transcripts": registrations,
		"recipient_transcripts":    w.sessions.Transcripts(),
		"session_stops":            w.sessions.Stops(),
		"operation_failures":       failures,
		"failed_session_sends":     failedSends,
		"webhook_replay":           w.replay,
	})
	w.r.verdict.Assert(t, "one-times-observed-stream-readable", w.tracker.UnreadableMessages() == 0, map[string]int{"unreadable": w.tracker.UnreadableMessages()})
	w.r.verdict.Assert(t, "one-times-operations-complete", len(failures) == 0, map[string]any{"count": len(failures), "sample": failures[:min(len(failures), 20)]})
	w.r.verdict.Assert(t, "one-times-steady-window", !w.start.IsZero() && w.ended.Sub(w.start) >= apartRamp+apartSteady, map[string]any{"started_at": w.start, "ended_at": w.ended, "required": (apartRamp + apartSteady).String()})
}

func apartQuestionSeed(ctx context.Context, r *apartRun) (string, error) {
	base := "http://" + r.stack.Dispatch().Address
	if _, err := apartDispatchCall(ctx, r, http.MethodPost, base+"/api/v1/projects", map[string]any{"key": "LOAD", "name": "Load workload"}); err != nil {
		return "", err
	}
	raw, err := apartDispatchCall(ctx, r, http.MethodPost, base+"/api/v1/issues", map[string]any{
		"project": "LOAD",
		"title":   "Load workload question map",
		"force":   true,
		"spec":    "# Load workload\n\n:::ask{urgency=\"med\"}\nWhich delivery reached its recipient?\n:::\n",
	})
	if err != nil {
		return "", err
	}
	var issue struct {
		PrimaryArtifactID string `json:"primary_artifact_id"`
	}
	if err := json.Unmarshal(raw, &issue); err != nil {
		return "", err
	}
	if issue.PrimaryArtifactID == "" {
		return "", errors.New("one-times Dispatch seed has no primary artifact")
	}
	return base + "/api/v1/references/questions?kind=artifact&id=" + url.QueryEscape(issue.PrimaryArtifactID), nil
}

func apartDispatchCall(ctx context.Context, r *apartRun, method, address string, body any) ([]byte, error) {
	var raw []byte
	var err error
	if body != nil {
		raw, err = json.Marshal(body)
		if err != nil {
			return nil, err
		}
	}
	request, err := http.NewRequestWithContext(ctx, method, address, bytes.NewReader(raw))
	if err != nil {
		return nil, err
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("X-Dispatch-User", "load-person@example.invalid")
	response, err := (&http.Client{Timeout: 10 * time.Second}).Do(request)
	if err != nil {
		return nil, err
	}
	defer response.Body.Close()
	raw, err = io.ReadAll(response.Body)
	if err == nil && response.StatusCode/100 != 2 {
		err = fmt.Errorf("Dispatch %s %s: HTTP %d", method, request.URL.Path, response.StatusCode)
	}
	return raw, err
}
