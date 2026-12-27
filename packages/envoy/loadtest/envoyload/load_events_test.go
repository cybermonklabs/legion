package envoyload

import (
	"context"
	"errors"
	"maps"
	"net/http"
	"slices"
	"strings"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/loadtest/listenerclient"
)

type slowRestartSessions struct {
	*eventTestSessions
	stopped bool
}

func (s *slowRestartSessions) StopSession(ctx context.Context, id string) error {
	s.stopped = true
	return s.eventTestSessions.StopSession(ctx, id)
}

func (s *slowRestartSessions) StartSession(ctx context.Context, spec SessionSpec) error {
	if s.stopped {
		if err := sleepContext(ctx, 2*time.Second); err != nil {
			return err
		}
	}
	return s.eventTestSessions.StartSession(ctx, spec)
}

// A send to a session, a role send to the session that holds the role and a send from the session
// each wait while its churn has it stopped, and go once it has started again. A send between two
// other sessions, and a registration of another, do not wait. The control is the same schedule
// without the churn.
func TestASendWaitsOnlyWhileItsSessionIsStopped(t *testing.T) {
	t.Parallel()
	for _, churns := range []bool{true, false} {
		synctest.Test(t, func(t *testing.T) {
			e, s, _ := newLaneTestContext(t)
			sched := Schedule{Seed: 1, Duration: 10 * time.Second,
				Sessions:      []ProfileSession{{ID: 0, Topics: 1}, {ID: 1, Topics: 1}, {ID: 2, Topics: 1}},
				Roles:         []ProfileRole{{ID: 0, Session: 1}},
				Registrations: []ProfileRegistration{{At: 1500 * time.Millisecond, Session: 2, Topics: 2}},
				RoleSends:     []ProfileRoleSend{{At: 1600 * time.Millisecond, Role: 0}},
				Messages: []ProfileMessage{
					{At: 1200 * time.Millisecond, Family: "agent", Recipients: []ProfileRecipients{{Kind: RecipientSession, IDs: []int{1}}}},
					{At: 1400 * time.Millisecond, Family: "agent", Recipients: []ProfileRecipients{{Kind: RecipientSession, IDs: []int{2}}}},
				}}
			if churns {
				sched.Churn = []ProfileChurn{{At: time.Second, Session: 1}}
			}
			var err error
			sched, err = resolvePhysicalSchedule(sched)
			if err != nil {
				t.Fatal(err)
			}
			var start time.Time
			var kept ScheduleKept
			_, err = RunScheduleOnSessions(t.Context(), sched, &timedSends{slowRestartSessions: &slowRestartSessions{eventTestSessions: s}}, nil, ScheduleRunOptions{Events: e, Kept: &kept,
				BindRole: func(context.Context, string, string) error { return nil }, ScheduleStarted: func(at time.Time) { start = at }})
			if err != nil {
				t.Fatal(err)
			}
			offset := func(call string) time.Duration {
				i := slices.IndexFunc(s.calls, func(c string) bool { return strings.HasPrefix(c, call+" at ") })
				if i < 0 {
					t.Fatalf("no call %q in %v", call, s.calls)
				}
				at, err := time.Parse(time.RFC3339Nano, strings.TrimPrefix(s.calls[i], call+" at "))
				if err != nil {
					t.Fatal(err)
				}
				return at.Sub(start)
			}
			for call, due := range map[string]time.Duration{"direct 1": 1200 * time.Millisecond, "direct 2": 1400 * time.Millisecond, "role 0": 1600 * time.Millisecond} {
				want := due
				if churns && call != "direct 2" {
					want = 3 * time.Second
				}
				if got := offset(call); got != want {
					t.Errorf("with churn %t the %s send went at %s, want %s", churns, call, got, want)
				}
			}
			for i, action := range kept.actions {
				if action.kind == actionRegistration && kept.timings[i].lag != 0 {
					t.Errorf("with churn %t another session's registration ran %s late", churns, kept.timings[i].lag)
				}
			}
		})
	}
}

type timedSends struct{ *slowRestartSessions }

func (s *timedSends) SendDirect(_ context.Context, _, to, _ string) error {
	s.log("direct " + strings.TrimLeft(strings.TrimPrefix(to, scheduleSessionPrefix), "0") + " at " + time.Now().Format(time.RFC3339Nano))
	return nil
}

func (s *timedSends) SendRole(_ context.Context, _, role, _ string) error {
	s.log("role " + strings.TrimPrefix(role, "load-role-") + " at " + time.Now().Format(time.RFC3339Nano))
	return nil
}

func listenerRefusal(status int) error {
	return &listenerclient.Refusal{URL: "http://listener.example/v1/interests/subscribe", Status: status}
}

// A load action the system refused goes on record and ends no step: with the event's name where it
// overlaps the window in which an event has a service away and is one that event explains, and with
// none elsewhere. A server killed for 3 seconds explains a refused connection and a 503 inside
// those seconds, and no error before or after them. A 403 or an answer the harness cannot read is
// no refusal by the system, so it ends the step, unless the event took away that action's right. A revoked credential explains a refusal of its own session alone,
// and the harness's reload of NATS for it an answer that no responder was there, while it lasts.
// Each explained error is kept with the event's name and counted in the event's record.
func TestAnEventExplainsOnlyTheLoadErrorsItCauses(t *testing.T) {
	t.Parallel()
	kill := ScheduledEvent{Name: "kill_nats_server", At: 2 * time.Second, Params: map[string]any{"server": "nats-0", "down_for": "3s"}}
	revoke := ScheduledEvent{Name: "revoke_credential", At: 2 * time.Second, Params: map[string]any{"sessions": 1}}
	noResponder := &listenerclient.Refusal{URL: "http://listener.example/v1/messages/publish", Status: http.StatusServiceUnavailable,
		Body: []byte(`{"error":"envoy: the message bus did not answer: nats: no responders available for request"}`)}
	webhook := func(at time.Duration) func(*Schedule) {
		return func(s *Schedule) { s.Webhooks = []ProfileWebhook{{At: at, Route: "github", Event: "push"}} }
	}
	for _, row := range []struct {
		name   string
		event  ScheduledEvent
		load   func(*Schedule)
		err    error
		action string
		status string
		alone  bool
		ends   bool
	}{
		{"a connection refused while the server is away", kill, webhook(3 * time.Second), syscall.ECONNREFUSED, actionWebhook, "connection_refused", false, false},
		{"a 503 while the server is away", kill, webhook(3 * time.Second), listenerRefusal(http.StatusServiceUnavailable), actionWebhook, "503", false, false},
		{"a 504 of a message the listener could not store while the server is away", kill, webhook(3 * time.Second), listenerRefusal(http.StatusGatewayTimeout), actionWebhook, "504", false, false},
		{"a 500 while the server is away", kill, webhook(3 * time.Second), listenerRefusal(http.StatusInternalServerError), actionWebhook, "500", true, false},
		{"a 403 while the server is away", kill, webhook(3 * time.Second), listenerRefusal(http.StatusForbidden), "", "", false, true},
		{"an answer the harness cannot read while the server is away", kill, webhook(3 * time.Second), errors.New("invalid character 'x'"), "", "", false, true},
		{"a connection refused before the kill", kill, webhook(time.Second), syscall.ECONNREFUSED, actionWebhook, "connection_refused", true, false},
		{"a connection refused once the server is back", kill, webhook(6 * time.Second), syscall.ECONNREFUSED, actionWebhook, "connection_refused", true, false},
		{"no answer in time once the server is back", kill, webhook(6 * time.Second), context.DeadlineExceeded, actionWebhook, "timeout", true, false},
		{"a 503 that found no responder while the harness reloads NATS", revoke, webhook(3 * time.Second), noResponder, actionWebhook, "503", false, false},
		{"a 503 that found no responder once the reload is over", revoke, webhook(6 * time.Second), noResponder, actionWebhook, "503", true, false},
		{"a 403 of an action on no session while a credential is revoked", revoke, webhook(3 * time.Second), listenerRefusal(http.StatusForbidden), "", "", false, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				e, s, _ := newLaneTestContext(t)
				e.NATSController = eventTestNATS{log: s.log}
				e.RevokeCredential = func(ctx context.Context, _ string) ([]EventEvidence, error) {
					defer e.reloading()()
					return nil, sleepContext(ctx, 3*time.Second)
				}
				sched := Schedule{Seed: 1, Duration: 10 * time.Second, Sessions: []ProfileSession{{ID: 0, Topics: 1}, {ID: 1, Topics: 1}}}
				row.load(&sched)
				var err error
				sched, err = resolvePhysicalSchedule(sched)
				if err != nil {
					t.Fatal(err)
				}
				var kept ScheduleKept
				records, err := RunScheduleOnSessions(t.Context(), sched, s, []ScheduledEvent{row.event}, ScheduleRunOptions{Events: e, Kept: &kept,
					Webhook: func(context.Context, ProfileWebhook) error { return row.err }})
				if row.ends {
					if !errors.Is(err, row.err) || len(kept.Errors) != 0 {
						t.Fatalf("the step ended with %v and explained %+v, want it ended by %v", err, kept.Errors, row.err)
					}
					return
				}
				if err != nil {
					t.Fatalf("the step ended with %v, want it to go on", err)
				}
				if len(kept.Errors) != 1 || (kept.Errors[0].Event == nil) != row.alone || !row.alone && *kept.Errors[0].Event != row.event.Name || kept.Errors[0].Action != row.action || kept.Errors[0].Status != row.status {
					t.Errorf("the load errors are %+v, want one %s with status %s, explained by %s: %t", kept.Errors, row.action, row.status, row.event.Name, !row.alone)
				}
				refused := stepLoad(kept, 0, sched.Duration, nil).Refused["webhook_deliveries_per_s/github/push"]
				if refused.Explained[row.status] != 1 && !row.alone || refused.Unexplained[row.status] != 1 && row.alone || len(refused.Explained)+len(refused.Unexplained) != 1 {
					t.Errorf("the step records the refused webhook as %+v, want it unexplained: %t", refused, row.alone)
				}
				if row.alone {
					return
				}
				counts, _ := records[0].Fields["load_errors"].(map[string]map[string]int)
				reloads, _ := records[0].Fields["harness_reloads"].([]HarnessReload)
				if want := row.event.Name == "revoke_credential"; (len(reloads) == 1 && reloads[0].EndedAt.Sub(reloads[0].StartedAt) == 3*time.Second) != want {
					t.Errorf("the event's record holds the reloads %+v, want the revocation's one of 3 s: %t", reloads, want)
				}
				if counts[row.action][row.status] != 1 {
					t.Errorf("the event's record counts %v, want one %s with status %s", counts, row.action, row.status)
				}
			})
		})
	}
}

type refusingSessions struct {
	*eventTestSessions
	refuse        func() error
	stopped       bool
	refusedStarts int
}

func (s *refusingSessions) FollowTopics(context.Context, string, []string) error { return s.refuse() }

func (s *refusingSessions) StopSession(ctx context.Context, id string) error {
	s.stopped = true
	return errors.Join(s.eventTestSessions.StopSession(ctx, id), s.refuse())
}

func (s *refusingSessions) StartSession(ctx context.Context, spec SessionSpec) error {
	if err := s.refuse(); s.stopped && err != nil {
		s.refusedStarts++
		return err
	}
	return s.eventTestSessions.StartSession(ctx, spec)
}

// A session whose churn an outage refuses comes back once the server does, so no later action on
// it fails. The stop counts as made, and each refused call is kept as a load error of its own.
func TestAChurnAnOutageRefusesBringsItsSessionBack(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		e, s, _ := newLaneTestContext(t)
		e.NATSController = eventTestNATS{log: s.log}
		sessions := &refusingSessions{eventTestSessions: s, refuse: func() error {
			if s.logged("kill-nats nats-0") && !s.logged("stream-accepts") {
				return listenerRefusal(http.StatusServiceUnavailable)
			}
			return nil
		}}
		sched, err := resolvePhysicalSchedule(Schedule{Seed: 1, Duration: 10 * time.Second, Sessions: []ProfileSession{{ID: 0, Topics: 1}, {ID: 1, Topics: 1}},
			Churn: []ProfileChurn{{At: 3500 * time.Millisecond, Session: 1}}})
		if err != nil {
			t.Fatal(err)
		}
		var kept ScheduleKept
		_, err = RunScheduleOnSessions(t.Context(), sched, sessions, []ScheduledEvent{{Name: "kill_nats_server", At: 2 * time.Second,
			Params: map[string]any{"server": "nats-0", "down_for": "3s"}}}, ScheduleRunOptions{Events: e, Kept: &kept})
		if err != nil {
			t.Fatal(err)
		}
		if _, running := s.specs["load-session-00000001"]; !running || sessions.refusedStarts != 2 {
			t.Errorf("after %d refused starts the churned session runs: %t, want 2 a second apart and the session back", sessions.refusedStarts, running)
		}
		if len(kept.Errors) != 3 || kept.Errors[0].SessionID == nil || *kept.Errors[0].SessionID != "load-session-00000001" {
			t.Errorf("the load errors are %+v, want the stop's and two starts', each naming the session", kept.Errors)
		}
	})
}

// While reconnect_all moves every session, a session's scheduled registration and its churn wait
// for the event to end, with their lag recorded, and a churn then starts the session where the
// event left it. Load on no session goes on at its time.
func TestAnEventHoldsTheSessionsItChanges(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		e, s, _ := newLaneTestContext(t)
		e.SettleBound = 30 * time.Second
		sessions := &lateAnswerSessions{eventTestSessions: s, after: 3 * time.Second}
		sched, err := resolvePhysicalSchedule(Schedule{Seed: 1, Duration: 10 * time.Second, Sessions: []ProfileSession{{ID: 0, Topics: 1}, {ID: 1, Topics: 1}, {ID: 2, Topics: 1}},
			Registrations: []ProfileRegistration{{At: 2 * time.Second, Session: 0, Topics: 4}},
			Churn:         []ProfileChurn{{At: 2 * time.Second, Session: 1}},
			QuestionMaps:  []time.Duration{2 * time.Second}})
		if err != nil {
			t.Fatal(err)
		}
		var kept ScheduleKept
		records, err := RunScheduleOnSessions(t.Context(), sched, sessions, []ScheduledEvent{{Name: "reconnect_all", At: time.Second}},
			ScheduleRunOptions{Events: e, Kept: &kept, QuestionMap: func(context.Context) error { return nil }})
		if err != nil {
			t.Fatal(err)
		}
		if records[0].EndedAt.Sub(records[0].StartedAt) != 3*time.Second {
			t.Fatalf("the event took %s, want 3s", records[0].EndedAt.Sub(records[0].StartedAt))
		}
		for i, action := range kept.actions {
			want, waited := 2*time.Second, waitedForTurn
			if action.kind == actionQuestionMap {
				want, waited = 0, ""
			}
			if got := kept.timings[i]; got.lag != want || got.waited != waited {
				t.Errorf("the %s ran %s late having waited for %q, want %s and %q", action.kind, got.lag, got.waited, want, waited)
			}
		}
		if spec := e.SessionSpecs[1]; s.specs[spec.ID].Listener != "r2" {
			t.Errorf("the churn started %s on %s, want r2, where the event moved it", spec.ID, s.specs[spec.ID].Listener)
		}
		e.takeSpecs()
		if topics := e.SessionSpecs[0].Topics; len(topics) != 4 {
			t.Errorf("the events read session 0 following %d topics, want the 4 its load registered", len(topics))
		}
	})
}

func TestAnEventHoldExplainsOnlyAKeepClaimWhoseDeadlineItPassed(t *testing.T) {
	t.Parallel()
	const exchangeAt, window = 1500 * time.Millisecond, 2510 * time.Millisecond
	reconnect := ScheduledEvent{Name: "reconnect_all", At: time.Second}
	move := func(name string) ScheduledEvent {
		return ScheduledEvent{Name: name, At: time.Second, Params: map[string]any{"machine_id": "m0", "new_instance_id": "r3", "messages_after_move": 1}}
	}
	for _, row := range []struct {
		name      string
		event     ScheduledEvent
		lasts     time.Duration
		actHolds  time.Duration
		holders   []int
		explained []int
	}{
		{"reconnect_all holds every session past the deadline", reconnect, 5 * time.Second, 0, []int{0}, []int{0}},
		{"rolling_restart holds the moved session past the deadline", move("rolling_restart"), 5 * time.Second, 0, []int{0}, []int{0}},
		{"kill_delivering_replica holds the moved session past the deadline", move("kill_delivering_replica"), 5 * time.Second, 0, []int{0}, []int{0}},
		{"rolling_restart holds the moved session and not the other", move("rolling_restart"), 5 * time.Second, 0, []int{0, 1}, []int{0}},
		{"kill_delivering_replica holds the moved session and not the other", move("kill_delivering_replica"), 5 * time.Second, 0, []int{0, 1}, []int{0}},
		{"reconnect_all releases the session before the deadline", reconnect, 2 * time.Second, 0, []int{0}, nil},
		{"rolling_restart releases the moved session before the deadline", move("rolling_restart"), 2 * time.Second, 0, []int{0}, nil},
		{"kill_delivering_replica releases the moved session before the deadline", move("kill_delivering_replica"), 2 * time.Second, 0, []int{0}, nil},
		{"an act after the event holds the session past the deadline", reconnect, 0, 5 * time.Second, []int{0}, nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				e, s, _ := newLaneTestContext(t)
				e.SettleBound = 30 * time.Second
				sessions := &lateAnswerSessions{eventTestSessions: s}
				if row.event.Name == "reconnect_all" {
					sessions.after = row.lasts
				}
				e.StoreMessages = func(ctx context.Context, ids []string, _ int) ([]MovedMessage, error) {
					if err := sleepContext(ctx, row.lasts); err != nil {
						return nil, err
					}
					s.mu.Lock()
					defer s.mu.Unlock()
					at := time.Now()
					s.frames = append(s.frames, FrameTranscript{SessionID: ids[0], ListenerInstance: s.specs[ids[0]].Listener, StreamSeq: 1, StoredAt: at, ReceivedAt: at})
					return []MovedMessage{{SessionID: ids[0], Stored: StoredMessage{StreamSeq: 1, StoredAt: at}}}, nil
				}
				sched, err := resolvePhysicalSchedule(Schedule{Seed: 1, Duration: 10 * time.Second, Sessions: []ProfileSession{{ID: 0, Topics: 1}, {ID: 1, Topics: 1}, {ID: 2, Topics: 1}}})
				if err != nil {
					t.Fatal(err)
				}
				profile := &peakConstruction{lastPublication: exchangeAt + window}
				sched.resolved.profile = profile
				for i, holder := range row.holders {
					subject := bus.KeptRoleCursorSubject(scheduleRoleID(holder))
					profile.keeps = append(profile.keeps, peakKeep{role: holder, holder: holder, exchangeAt: exchangeAt, claimAt: exchangeAt + 10*time.Millisecond, completedBy: exchangeAt + window})
					sched.Messages = append(sched.Messages, ProfileMessage{At: exchangeAt + window, Family: physicalSubjectFamily(subject)})
					sched.resolved.messages = append(sched.resolved.messages, resolvedPublication{path: publicationObserved, subject: subject, cause: publicationCause{kind: causeKeepClaim, index: i}})
				}
				var acts []ScheduleAct
				if row.actHolds > 0 {
					acts = append(acts, ScheduleAct{At: 1200 * time.Millisecond, Run: func(ctx context.Context) error {
						held, err := e.hold(ctx, scheduleSessionID(0))
						if err != nil {
							return err
						}
						defer held.release()
						return sleepContext(ctx, row.actHolds)
					}})
				}
				var kept ScheduleKept
				records, err := RunScheduleOnSessions(t.Context(), sched, sessions, []ScheduledEvent{row.event}, ScheduleRunOptions{Events: e, Kept: &kept, Acts: acts,
					message:      func(context.Context, ProfileMessage, resolvedPublication) error { return nil },
					profileDrain: func(context.Context) error { return nil },
					profileKeep: func(ctx context.Context, _ int) error {
						due, _ := ctx.Value(scheduledAtKey{}).(time.Time)
						bounded, cancel := context.WithDeadline(ctx, due.Add(window))
						defer cancel()
						<-bounded.Done()
						return &deadlineError{error: bounded.Err(), deadline: due.Add(window)}
					}})
				if err != nil {
					t.Fatal(err)
				}
				for i, action := range kept.actions {
					if action.kind == actionKeepClaim && (kept.timings[i].waited == waitedForTurn) != (action.turn == scheduleSessionID(0)) {
						t.Fatalf("%s's keep claim waited for %q, want the held session's alone to wait for its turn", action.turn, kept.timings[i].waited)
					}
				}
				got, want := map[string]string{}, map[string]string{}
				for _, failed := range kept.Errors {
					if failed.Action != actionKeepClaim || failed.Status != loadTimeout || failed.SessionID == nil {
						t.Errorf("the load error is %+v, want a keep claim's timeout that names its session", failed)
						continue
					}
					got[*failed.SessionID] = ""
					if failed.Event != nil {
						got[*failed.SessionID] = *failed.Event
					}
				}
				for _, holder := range row.holders {
					want[scheduleSessionID(holder)] = ""
				}
				for _, holder := range row.explained {
					want[scheduleSessionID(holder)] = row.event.Name
				}
				if len(kept.Errors) != len(row.holders) || !maps.Equal(got, want) {
					t.Errorf("%d timeouts are explained by %v, want %v", len(kept.Errors), got, want)
				}
				explained, unexplained := len(row.explained), len(row.holders)-len(row.explained)
				if counts, _ := records[0].Fields["load_errors"].(map[string]map[string]int); counts[actionKeepClaim][loadTimeout] != explained {
					t.Errorf("the event's record counts %v, want %d keep claims timed out", counts, explained)
				}
				load := stepLoad(kept, 0, sched.Duration, nil)
				if refused := load.Refused["stored_per_s_by_family/envoy_kept"]; refused.Explained[loadTimeout] != float64(explained) || refused.Unexplained[loadTimeout] != float64(unexplained) {
					t.Errorf("the step records the refused kept stores as %+v, want %d explained and %d not", refused, explained, unexplained)
				}
				status := ClausePass
				if unexplained > 0 {
					status = ClauseFail
				}
				verdict := refusalsVerdict(&EndRecord{Execution: ExecutionRecord{Executor: ExecutorLoad},
					LoadSections: &LoadSections{Phases: workloadRaw([]map[string]any{{"name": "one-times", "load": load}})}}, "events.refusals")
				if verdict.Status != status {
					t.Errorf("events.refusals is %s (%s), want %s", verdict.Status, verdict.Detail, status)
				}
			})
		})
	}
}

func TestARevokedCredentialExplainsOnlyARegistrationOrAChurn(t *testing.T) {
	t.Parallel()
	session := scheduleSessionID(0)
	explains := credentialRevoked(map[string]bool{session: true})
	for action, want := range map[string]bool{actionRegistration: true, actionChurn: true, actionKeepClaim: false} {
		if got := explains(LoadError{Action: action, SessionID: &session, Status: "403"}); got != want {
			t.Errorf("a revoked credential explains its session's refused %s: %t, want %t", action, got, want)
		}
	}
}

type lateAnswerSessions struct {
	*eventTestSessions
	after time.Duration
	moved time.Time
}

func (s *lateAnswerSessions) MoveSession(ctx context.Context, id, listener string) error {
	s.moved = time.Now()
	return s.eventTestSessions.MoveSession(ctx, id, listener)
}

func (s *lateAnswerSessions) Registrations() []RegistrationTranscript {
	answers := s.eventTestSessions.Registrations()
	if time.Since(s.moved) < s.after {
		return nil
	}
	for i := range answers {
		if !answers[i].At.Before(s.moved) {
			answers[i].At = s.moved.Add(s.after)
		}
	}
	return answers
}
