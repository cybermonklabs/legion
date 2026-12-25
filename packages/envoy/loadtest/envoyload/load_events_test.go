package envoyload

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/envoy/loadtest/listenerclient"
)

// slowRestartSessions take 2 seconds to start a session again after its churn stopped it.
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

// timedSends logs when each send went.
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

// refusingSessions refuse each registration, and the first starts that follow a stop.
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

// lateAnswerSessions answer a moved session's registration only after a while.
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
