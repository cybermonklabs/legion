package envoyload

import (
	"bytes"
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

	"github.com/nats-io/nats.go"
	"github.com/santhosh-tekuri/jsonschema/v6"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/harnessdrop"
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
				Messages: []ProfileMessage{
					{At: 1200 * time.Millisecond, Family: "agent", Recipients: []ProfileRecipients{{Kind: RecipientSession, IDs: []int{1}}}},
					{At: 1400 * time.Millisecond, Family: "agent", Recipients: []ProfileRecipients{{Kind: RecipientSession, IDs: []int{2}}}},
					{At: 1600 * time.Millisecond, Family: "agent", Recipients: []ProfileRecipients{{Kind: RecipientRole, IDs: []int{0}}}},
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
	s.log("direct " + strings.TrimLeft(strings.TrimPrefix(to, harnessdrop.SessionPrefix), "0") + " at " + time.Now().Format(time.RFC3339Nano))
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
// no refusal by the system, so it ends the step, unless the event took away that action's right. A
// revoked credential explains a refusal of its own session alone, and the harness's reload of NATS
// for it an answer that no responder was there, and a webhook's 503, which names no cause, while it
// lasts: a webhook refused for the listener's full body budget names that.
// Each explained error is kept with the event's name and counted in the event's record.
func TestAnEventExplainsOnlyTheLoadErrorsItCauses(t *testing.T) {
	t.Parallel()
	kill := ScheduledEvent{Name: "kill_nats_server", At: 2 * time.Second, Params: map[string]any{"server": "nats-0", "down_for": "3s"}}
	revoke := ScheduledEvent{Name: "revoke_credential", At: 2*time.Second - revokeLead, Params: map[string]any{"sessions": 1}}
	noResponder := &listenerclient.Refusal{URL: "http://listener.example/v1/messages/publish", Status: http.StatusServiceUnavailable,
		Body: []byte(`{"error":"envoy: the message bus did not answer: nats: no responders available for request"}`)}
	webhook503 := func(body string) error {
		return &listenerclient.Refusal{URL: "http://listener.example/webhook/github", Status: http.StatusServiceUnavailable, Body: []byte(body)}
	}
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
		{"a 503 that names no cause while the harness reloads NATS", revoke, webhook(3 * time.Second), webhook503("service unavailable\n"), actionWebhook, "503", false, false},
		{"a 503 of the listener's full body budget while the harness reloads NATS", revoke, webhook(3 * time.Second), webhook503("webhook body budget full\n"), actionWebhook, "503", true, false},
		{"a 503 that names no cause once the reload is over", revoke, webhook(6 * time.Second), webhook503("service unavailable\n"), actionWebhook, "503", true, false},
		{"a 504 while the harness reloads NATS", revoke, webhook(3 * time.Second), listenerRefusal(http.StatusGatewayTimeout), actionWebhook, "504", true, false},
		{"a 403 of an action on no session while a credential is revoked", revoke, webhook(3 * time.Second), listenerRefusal(http.StatusForbidden), "", "", false, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				e, s, _ := newLaneTestContext(t)
				e.NATSController, e.leaderSettle, e.revokedWatch = eventTestNATS{s}, time.Millisecond, time.Millisecond
				e.RevokeCredential = func(ctx context.Context, id string) ([]EventEvidence, error) {
					defer e.reloading()()
					s.log("revoke " + id)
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
				refused := stepLoad(kept, 0, sched.Duration, nil, nil).Refused["webhook_deliveries_per_s/github/push"]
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

// An event that takes one listener away excuses the failures at that listener, and, apart from
// them, those at the listener that takes over its sessions. Dispatch and NATS serve on, and so
// does a listener that takes over nothing. Every program depends on a killed NATS server.
func TestAnEventExcusesOnlyTheProgramsItTouches(t *testing.T) {
	t.Parallel()
	restart := ScheduledEvent{Name: "rolling_restart", At: 2 * time.Second, Params: map[string]any{"machine_id": "m0", "new_instance_id": "r3"}}
	kill := ScheduledEvent{Name: "kill_delivering_replica", At: 2 * time.Second, Params: map[string]any{"machine_id": "m0"}}
	server := ScheduledEvent{Name: "kill_nats_server", At: 2 * time.Second, Params: map[string]any{"server": "nats-0", "down_for": "3s"}}
	refused := listenerRefusal(http.StatusServiceUnavailable)
	const away, handOver, alone = "load_errors", "hand_over_errors", ""
	for _, row := range []struct {
		name     string
		event    ScheduledEvent
		program  string
		listener string
		err      error
		want     string
	}{
		{"the restarted listener", restart, programListener, "r0", syscall.ECONNREFUSED, away},
		{"the listener that takes over the restarted one's sessions", restart, programListener, "r3", refused, handOver},
		{"a listener beside a restarted one", restart, programListener, "r1", refused, alone},
		{"Dispatch while a listener restarts", restart, programDispatch, "", refused, alone},
		{"NATS while a listener restarts", restart, programNATS, "", nats.ErrNoResponders, alone},
		{"the killed listener", kill, programListener, "r0", syscall.ECONNREFUSED, away},
		{"a listener that takes over a killed one's sessions", kill, programListener, "r1", refused, handOver},
		{"Dispatch while a listener is down", kill, programDispatch, "", refused, alone},
		{"a listener while a NATS server is down", server, programListener, "r1", refused, away},
		{"Dispatch while a NATS server is down", server, programDispatch, "", refused, away},
		{"NATS while one of its servers is down", server, programNATS, "", nats.ErrNoResponders, away},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				e, s, _ := newLaneTestContext(t)
				e.NATSController, e.SettleBound = eventTestNATS{s}, 30*time.Second
				sched, err := resolvePhysicalSchedule(Schedule{Seed: 1, Duration: 10 * time.Second, Sessions: []ProfileSession{{ID: 0, Topics: 1}, {ID: 1, Topics: 1}, {ID: 2, Topics: 1}},
					Webhooks: []ProfileWebhook{{At: 3 * time.Second, Route: "github", Event: "push"}}})
				if err != nil {
					t.Fatal(err)
				}
				var kept ScheduleKept
				records, err := RunScheduleOnSessions(t.Context(), sched, &lateAnswerSessions{eventTestSessions: s, after: 3 * time.Second}, []ScheduledEvent{row.event}, ScheduleRunOptions{Events: e, Kept: &kept,
					Webhook: func(ctx context.Context, _ ProfileWebhook) error {
						if row.program != programNATS {
							calls(ctx, row.program, row.listener)
						}
						return row.err
					}})
				if err != nil {
					t.Fatal(err)
				}
				if len(kept.Errors) != 1 {
					t.Fatalf("the load errors are %+v, want the webhook's alone", kept.Errors)
				}
				failed := kept.Errors[0]
				if (failed.Event != nil) != (row.want != alone) || failed.HandOver != (row.want == handOver) {
					t.Errorf("the webhook's failure is %+v, want it recorded in %q", failed, row.want)
				}
				if failed.Program != row.program || (failed.Listener == nil) != (row.listener == "") || failed.Listener != nil && *failed.Listener != row.listener {
					t.Errorf("the failure names program %q and listener %v, want %q and %q", failed.Program, failed.Listener, row.program, row.listener)
				}
				for _, field := range []string{away, handOver} {
					counts, _ := records[0].Fields[field].(map[string]map[string]int)
					if want := map[bool]int{true: 1}[field == row.want]; counts[actionWebhook][failed.Status] != want {
						t.Errorf("the event's %s are %v, want %d webhook with status %s", field, counts, want, failed.Status)
					}
				}
				value, err := jsonschema.UnmarshalJSON(bytes.NewReader(workloadRaw(failed)))
				if err != nil {
					t.Fatal(err)
				}
				if err := resultsSchema(t, "#/$defs/load_error").Validate(value); err != nil {
					t.Errorf("the load error violates its schema: %v", err)
				}
			})
		})
	}
}

func TestARequestRecordsTheProgramThatItCalled(t *testing.T) {
	t.Parallel()
	w, _ := timingTestWorkload(t)
	program := func(name, instance, address string) RunProgram {
		return RunProgram{Program: name, Generations: []RunGeneration{{InstanceID: instance, Address: address}}}
	}
	w.oc.Run = &EffectiveRun{}
	for _, row := range []struct {
		programs []RunProgram
		program  string
		listener string
	}{
		{[]RunProgram{program(programListener, "machine-0-a", "127.0.0.1:1"), program(programListener, "machine-1-a", "listener.invalid")}, programListener, "machine-1-a"},
		{[]RunProgram{program(programListener, "machine-0-a", "127.0.0.1:1"), program(programDispatch, "dispatch-a", "listener.invalid")}, programDispatch, ""},
	} {
		w.oc.Run.Run.Programs = row.programs
		ctx := recordingCalls(t.Context())
		if before, _ := lastCalled(ctx); before != programNATS {
			t.Errorf("an action that made no request called %q, want %s", before, programNATS)
		}
		if err := timingTestRequest(t, w, timingTestTransport{}, ctx, "/v1/messages/publish", `{"topic":"notifications.load.topic"}`); err != nil {
			t.Fatal(err)
		}
		called, listener := lastCalled(ctx)
		if called != row.program || (listener == nil) != (row.listener == "") || listener != nil && *listener != row.listener {
			t.Errorf("the request called %q %v, want %q %q", called, listener, row.program, row.listener)
		}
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
		e.NATSController, e.leaderSettle = eventTestNATS{s}, time.Millisecond
		sessions := &refusingSessions{eventTestSessions: s, refuse: func() error {
			if s.logged("kill-nats nats-0") && !s.logged("serves nats-0") {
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
			want, waited := time.Duration(0), ""
			if action.kind == actionRegistration || action.kind == actionChurn {
				want, waited = 2*time.Second, waitedForTurn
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
				store := e.StoreMessages
				e.StoreMessages = func(ctx context.Context, via, ids []string, count int) ([]MovedMessage, error) {
					s.awaitMoved(ids, via)
					if !s.logged("wait r0") {
						if err := sleepContext(ctx, row.lasts); err != nil {
							return nil, err
						}
					}
					return store(ctx, via, ids, count)
				}
				sched, err := resolvePhysicalSchedule(Schedule{Seed: 1, Duration: 10 * time.Second, Sessions: []ProfileSession{{ID: 0, Topics: 1}, {ID: 1, Topics: 1}, {ID: 2, Topics: 1}}})
				if err != nil {
					t.Fatal(err)
				}
				profile := sched.resolved.profile
				profile.lastPublication = exchangeAt + window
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
				load := stepLoad(kept, 0, sched.Duration, nil, nil)
				if refused := load.Refused["stored_per_s_by_family/envoy_kept"]; refused.Explained[loadTimeout] != float64(explained) || refused.Unexplained[loadTimeout] != float64(unexplained) {
					t.Errorf("the step records the refused kept stores as %+v, want %d explained and %d not", refused, explained, unexplained)
				}
				status := ClausePass
				if unexplained > 0 {
					status = ClauseFail
				}
				verdict := refusalsVerdict(readJudgeView(&JudgeInput{Record: &EndRecord{Execution: ExecutionRecord{Executor: ExecutorLoad},
					LoadSections: &LoadSections{Phases: workloadRaw([]map[string]any{{"name": "one-times", "load": load}})}}}), "events.refusals")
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
	for action, want := range map[string]bool{actionRegistration: true, actionKeepAlive: true, actionChurn: true, actionKeepClaim: false} {
		if got := explains(LoadError{Action: action, SessionID: &session, Status: "403"}); got != want {
			t.Errorf("a revoked credential explains its session's refused %s: %t, want %t", action, got, want)
		}
	}
}

// A refused keep-alive is on record as a refused registration is, with its session, its listener
// and its times. The event whose window it overlaps explains it, and one that no event explains
// fails the check. It is no registration of the schedule's, so it takes nothing from that axis.
func TestARefusedKeepAliveIsExplainedByAnEventOrFailsTheCheck(t *testing.T) {
	t.Parallel()
	consumerError := &listenerclient.Refusal{URL: "http://listener.example/v1/interests/subscribe", Status: http.StatusServiceUnavailable,
		Body: []byte(`{"error":"the session consumer could not be read or created","reason":"consumer_error"}`)}
	kill := ScheduledEvent{Name: "kill_nats_server", At: 2 * time.Second, Params: map[string]any{"server": "nats-0", "down_for": "3s"}}
	revoke := ScheduledEvent{Name: "revoke_credential", At: 2 * time.Second, Params: map[string]any{"sessions": 1}}
	for _, row := range []struct {
		name      string
		event     ScheduledEvent
		sent      time.Duration
		err       error
		status    string
		explained bool
	}{
		{"a 503 while a server is away", kill, 3 * time.Second, listenerRefusal(http.StatusServiceUnavailable), "503", true},
		{"a 503 once the server is back", kill, 6 * time.Second, listenerRefusal(http.StatusServiceUnavailable), "503", false},
		{"a 400 while a server is away", kill, 3 * time.Second, listenerRefusal(http.StatusBadRequest), "400", false},
		{"a consumer_error while the harness reloads NATS", revoke, 4 * time.Second, consumerError, "503", true},
		{"a consumer_error once the reload is over", revoke, 7 * time.Second, consumerError, "503", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				e, s, _ := newLaneTestContext(t)
				e.NATSController, e.leaderSettle, e.revokedWatch = eventTestNATS{s}, time.Millisecond, time.Millisecond
				e.RevokeCredential = func(ctx context.Context, id string) ([]EventEvidence, error) {
					defer e.reloading()()
					s.log("revoke " + id)
					return nil, sleepContext(ctx, 3*time.Second)
				}
				sched, err := resolvePhysicalSchedule(Schedule{Seed: 1, Duration: 10 * time.Second, Sessions: []ProfileSession{{ID: 0, Topics: 1}, {ID: 1, Topics: 1}}})
				if err != nil {
					t.Fatal(err)
				}
				sent := time.Now().UTC().Add(row.sent)
				var kept ScheduleKept
				records, err := RunScheduleOnSessions(t.Context(), sched, s, []ScheduledEvent{row.event}, ScheduleRunOptions{Events: e, Kept: &kept})
				if err != nil {
					t.Fatal(err)
				}
				session := scheduleSessionID(1)
				e.keepAlivesRefused(&kept, []refusedKeepAlive{{RegistrationTranscript: RegistrationTranscript{SessionID: session, ListenerInstance: "r1",
					SentAt: sent, At: sent.Add(10 * time.Millisecond), KeepAlive: true}, due: sent.Add(-time.Second), err: row.err}})
				if len(kept.Errors) != 1 {
					t.Fatalf("the load errors are %+v, want the keep-alive's", kept.Errors)
				}
				failed := kept.Errors[0]
				if failed.Action != actionKeepAlive || failed.Status != row.status || failed.SessionID == nil || *failed.SessionID != session || failed.Listener == nil || *failed.Listener != "r1" ||
					!failed.ScheduledAt.Equal(sent.Add(-time.Second)) || !failed.StartedAt.Equal(sent) || !failed.EndedAt.Equal(sent.Add(10*time.Millisecond)) {
					t.Errorf("the load error is %s, want the keep-alive with its session, listener, status and times", workloadRaw(failed))
				}
				if (failed.Event != nil) != row.explained || row.explained && *failed.Event != row.event.Name {
					t.Errorf("the keep-alive is explained by %v, want %s to explain it: %t", failed.Event, row.event.Name, row.explained)
				}
				if counts, _ := records[0].Fields["load_errors"].(map[string]map[string]int); (counts[actionKeepAlive][row.status] == 1) != row.explained {
					t.Errorf("the event's record counts %v, want the keep-alive there: %t", counts, row.explained)
				}
				load := stepLoad(kept, 0, sched.Duration, nil, nil)
				if got := load.RefusedActions[actionKeepAlive]; got.Explained[row.status]+got.Unexplained[row.status] != 1 || (got.Explained[row.status] == 1) != row.explained || len(load.Refused) != 0 || len(load.Steady) != 0 {
					t.Errorf("the step records %+v of the keep-alives, %+v of the axes and %+v sent, want one keep-alive and no axis", got, load.Refused, load.Steady)
				}
				status := ClauseFail
				if row.explained {
					status = ClausePass
				}
				verdict := refusalsVerdict(readJudgeView(&JudgeInput{Record: &EndRecord{Execution: ExecutionRecord{Executor: ExecutorLoad},
					LoadSections: &LoadSections{Phases: workloadRaw([]map[string]any{{"name": "one-times", "load": load}})}}}), "events.refusals")
				if verdict.Status != status {
					t.Errorf("events.refusals is %s (%s), want %s", verdict.Status, verdict.Detail, status)
				}
			})
		})
	}
}

type lateAnswerSessions struct {
	*eventTestSessions
	after time.Duration
	moved time.Time
}

func (s *lateAnswerSessions) MoveSession(ctx context.Context, id, listener string) error {
	s.mu.Lock()
	s.moved = time.Now()
	s.mu.Unlock()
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
