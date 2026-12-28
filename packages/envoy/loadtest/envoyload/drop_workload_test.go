package envoyload

import (
	"context"
	"encoding/json"
	"maps"
	"net"
	"net/http"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/eventline"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/harnessdrop"
	"github.com/sjawhar/envoy/internal/listenertest"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/loadtest/listenerclient"
)

// The run's two listeners are real builds of the drop fault that drop every delivery they count, so
// what they dropped is what they counted. A step offers each kind of load beside the harness's own
// control messages, and frames that are no envelope. The deliveries the listeners counted are then
// the ones the harness counts for the fault, every load delivery of the window and no other, and
// each control message arrives.
func TestTheHarnessAndTheDropFaultsListenersCountTheSameDeliveries(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	binary := listenertest.Binary(t, listenertest.Build{Tags: []string{dropBuildTag}, X: []string{"main.harnessDropEveryBuild=1"}})
	run := newWorkloadTestRun(ctx, t, nil)
	run.effective.Settle = time.Second
	run.effective.Builds[0].Tags = []string{dropBuildTag}
	run.effective.Builds[0].Flags = map[string]string{"harnessDropEveryBuild": "1"}
	phase := &run.effective.Phases[0]
	phase.Ramp = time.Second
	phase.Fault = &ScheduledEvent{Name: "drop_after_storage", Phase: phase.Name, Params: map[string]any{"every": 1}}
	phase.Profiles[0].Axes.LiveSessions.Value = 4

	pull, slack := peakWebhookSubject("pull_request", "opened", 1), contracts.SlackSubject("TPROFILE", "C1", "message")
	run.options.Schedule = func(_ ResolvedProfile, seed int64, _ time.Duration) (Schedule, error) {
		s := Schedule{Seed: seed, Duration: 4 * time.Second, Roles: []ProfileRole{{ID: 0, Session: 0}}}
		for id := range 4 {
			s.Sessions = append(s.Sessions, ProfileSession{ID: id, Topics: 2, RegistrationInterval: time.Hour})
		}
		message := func(at time.Duration, family, kind string, ids ...int) {
			s.Messages = append(s.Messages, ProfileMessage{At: at, Family: family, Recipients: []ProfileRecipients{{Kind: kind, IDs: ids}}})
		}
		message(100*time.Millisecond, "agent", RecipientSession, 0)
		message(150*time.Millisecond, "agent", RecipientSession, 1)
		for id := range 4 {
			message(1300*time.Millisecond+time.Duration(id)*20*time.Millisecond, "agent", RecipientSession, id)
		}
		message(1400*time.Millisecond, "agent", RecipientRole, 0)
		message(1420*time.Millisecond, "agent", RecipientRole, 0)
		message(1440*time.Millisecond, "github", RecipientSession, 0, 1)
		message(1460*time.Millisecond, "dispatch", RecipientSession, 1, 2)
		message(1480*time.Millisecond, "team", RecipientSession, 2)
		s.Webhooks = []ProfileWebhook{
			{At: 1500 * time.Millisecond, Route: "github", Event: "pull_request", recipe: &peakWebhook{action: "opened", notifying: true, target: 1, serial: 1}},
			{At: 1520 * time.Millisecond, Route: "slack", Event: "event_callback", recipe: &peakWebhook{notifying: true, target: 1, serial: 2}},
		}
		s, err := resolvePhysicalSchedule(s)
		if err != nil {
			return Schedule{}, err
		}
		for id, topic := range map[int]string{1: pull, 2: slack, 3: pull} {
			s.resolved.sessionTopics[id] = append(s.resolved.sessionTopics[id], topic)
			s.Sessions[id].Topics++
		}
		return s, nil
	}
	var control sync.WaitGroup
	var controlErr error
	control.Add(1)
	sendControl := sync.OnceFunc(func() {
		go func() {
			defer control.Done()
			controlErr = func() error {
				w := run.work
				sessions := w.currentSessions()
				if err := sendOnEachPath(ctx, w, sessions, scheduleSessionID(3)); err != nil {
					return err
				}
				for range 2 {
					if err := sessions.SendDirect(ctx, scheduleSessionID(0), scheduleSessionID(3), w.eventMarker("a direct send")); err != nil {
						return err
					}
				}
				for _, frame := range []string{"a frame that is no JSON", `{"kind":"JSON that is no envelope"}`} {
					if err := run.rig.conn.Publish(contracts.LegacyAgentSubject(scheduleSessionID(1)), []byte(frame)); err != nil {
						return err
					}
				}
				return run.rig.conn.FlushWithContext(ctx)
			}()
		}()
	})
	run.options.HTTP = &http.Client{Transport: profileTransitionTransport{base: http.DefaultTransport, before: func(req *http.Request) error {
		if req.URL.Path == "/webhook/slack" {
			sendControl()
		}
		return nil
	}}}
	driverTestUseRealListeners(t, run, binary)
	end := run.run(ctx, t, "drop-every-kind")
	control.Wait()
	if controlErr != nil {
		t.Fatal(controlErr)
	}

	record, recorded := storedFaultRecord(t, run.store, "drop_after_storage")
	if record.Outcome != "made" {
		t.Fatalf("the fault is %s: %s; the run's failures %s", record.Outcome, record.Error, workloadRaw(end.Failures))
	}
	var faults map[string][]struct {
		Reconciliation DropReconciliation `json:"reconciliation"`
	}
	if err := json.Unmarshal(recorded.LoadSections.Faults, &faults); err != nil {
		t.Fatal(err)
	}
	counted := faults["drop_after_storage"][0].Reconciliation
	phaseRecord := storedFaultPhase(t, recorded)
	const load, controls, ramp = 16, 5, 2
	if counts := phaseRecord.Counts; counts.Lost != load || counts.Delivered != controls || counted.Eligible != load || counted.Dropped != load {
		t.Errorf("the window lost %d and delivered %d; the harness counts %d deliveries for the fault and the listeners dropped %d; want the %d load deliveries counted and dropped, and the %d control deliveries received",
			counts.Lost, counts.Delivered, counted.Eligible, counted.Dropped, load, controls)
	}
	families := map[string]int{}
	for _, lost := range phaseRecord.Lost {
		families[eventline.SubjectFamily(lost.Subject)]++
	}
	if want := map[string]int{"agent": 8, "github": 4, "dispatch": 2, "team": 1, "slack": 1}; !maps.Equal(families, want) {
		t.Errorf("the dropped deliveries by subject family are %v, want each kind of load: %v", families, want)
	}
	eligible, dropped, outside := 0, 0, 0
	processes := map[string]bool{}
	for _, process := range counted.Processes {
		if process.Eligible != process.Dropped {
			t.Errorf("%s counts %d eligible deliveries and dropped %d, want each one dropped", process.InstanceID, process.Eligible, process.Dropped)
		}
		eligible, dropped, outside = eligible+process.Eligible, dropped+process.Dropped, outside+process.OutsideWindow
		processes[process.ProcessID] = true
	}
	if len(processes) != 2 || processes[""] || counted.ProcessesDropped != 2 || eligible != load || dropped != load || outside != ramp {
		t.Errorf("the processes hold %+v, want two processes that share the window's %d deliveries and the ramp's %d", counted.Processes, load, ramp)
	}
	requireStoredRecordSchema(t, run.store, resultsObject)
}

// The harness's senders for its events, faults, drives and probes run against a real listener, but
// those that need Dispatch or a cluster to freeze, whose marks are read as a message would hold
// them. Every message the stream stores for the others carries the marker by which the drop fault
// leaves control traffic out, the listener's kept copies and forwards of them included.
func TestEveryMessageTheHarnessSendsForControlCarriesTheMarker(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(testwait.Context(t), 90*time.Second)
	defer cancel()
	run := newWorkloadTestRun(ctx, t, []ScheduledEvent{{Name: "role_holder_kill", Phase: "steady", At: time.Second}})
	host, ports, err := testport.LoopbackPorts(1)
	if err != nil {
		t.Fatal(err)
	}
	run.effective.Phases[0].Profiles[0].Axes.LiveSessions.Value = 4
	program := run.effective.Run.Programs[0]
	program.Generations[0].Address = net.JoinHostPort(host, strconv.Itoa(ports[0]))
	run.effective.Run.Programs = []RunProgram{program}
	run.effective.Run.Sessions = []SessionShare{{MachineID: program.MachineID, Share: 1}}
	w, _ := startWorkloadTestListeners(ctx, t, run, "control-marker", program)
	t.Cleanup(w.abandonSessions)
	instance := program.Generations[0].InstanceID
	driver, err := NewListenerSessions(ListenerSessionsConfig{
		Connect: w.connectSession, Listeners: map[string]*listenerclient.Client{instance: w.clients[instance]}, Seed: 731, recipients: w.ledger,
	})
	if err != nil {
		t.Fatal(err)
	}
	sessions := &workloadSessions{ListenerSessions: driver, work: w, specs: map[string]SessionSpec{}, roles: map[string]string{}}
	w.sessions = sessions
	for id := range 4 {
		name := scheduleSessionID(id)
		if err := sessions.StartSession(ctx, SessionSpec{ID: name, Listener: instance, Policy: AnswerPolicy{Settles: true},
			RegistrationInterval: time.Hour, Topics: []string{contracts.LegacyAgentSubject(name)}}); err != nil {
			t.Fatal(err)
		}
	}
	role := scheduleRoleID(0)
	if err := w.bindRole(ctx, sessions, role, scheduleSessionID(0)); err != nil {
		t.Fatal(err)
	}
	e := &EventContext{Replicas: w.liveReplicas()}
	hooks := w.driveHooks(e, sessions)
	fault := func(injector StoreFaultInjector) func() error {
		return func() error {
			act := StoreFaultAct{ActedAt: time.Now()}
			if err := injector.Steps[0].Run(ctx, &act); err != nil {
				return err
			}
			if injector.Restore != nil {
				return injector.Restore(ctx, act)
			}
			return nil
		}
	}
	frame := func(subject string, build func(mark string, id int64) ([]byte, error)) func() error {
		return func() error {
			id := time.Now().UnixNano()
			data, err := build(driveFrameMark(id), id)
			if err != nil {
				return err
			}
			_, err = hooks.Publish(ctx, subject, driveFrameMark(id), data)
			return err
		}
	}
	for _, sender := range []struct {
		name   string
		stores int
		send   func() error
	}{
		{"an event's three paths", 3, func() error { return sendOnEachPath(ctx, w, sessions, scheduleSessionID(1)) }},
		{"a recovery probe", 1, func() error { _, err := workloadNodes{w}.WaitStreamAccepts(ctx); return err }},
		{"lost_publish_answer", 1, fault(w.losePublishAnswer(sessions, e))},
		{"paused_former_holder", 2 * faultMessages, fault(w.pauseFormerHolder(sessions, e))},
		{"role_transfer_unread_mail", faultMessages, fault(w.transferUnreadMail(sessions, e))},
		{"role_holder_kill", driveRoleMessages, func() error { _, _, err := hooks.RoleHolderKill(ctx); return err }},
		{"undecodable_role_envelope", 1, frame(contracts.LegacyAgentSubject(scheduleSessionID(3)), func(_ string, id int64) ([]byte, error) { return undecodableRoleFrame(role, id) })},
		{"unreadable_role_frame_kept", 1, frame(bus.KeptRoleSubject(role), func(mark string, _ int64) ([]byte, error) { return unreadableRoleFrame(mark) })},
		{"webhook_replay_in_process", 1, func() error {
			hook, at := ProfileWebhook{Route: "github", Event: "push"}, time.Now().UTC()
			id := w.driveMark("webhook")
			raw, err := webhookPayload(hook, id, w.readID.Add(1), at)
			if err != nil {
				return err
			}
			_, _, err = w.postWebhook(ctx, w.clients[instance], hook, id, raw, at, 0)
			return err
		}},
		{"expired_or_restored_stream", faultMessages, fault(w.expireStream(sessions, e))},
	} {
		fence, err := w.drainStream(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if err := sender.send(); err != nil {
			t.Errorf("%s: %v", sender.name, err)
		}
		if _, err := w.drainStream(ctx); err != nil {
			t.Fatal(err)
		}
		marked := 0
		for _, m := range w.tracker.StoredAfter(fence) {
			_, _, kept := bus.ParseKeptRoleSubject(m.Subject)
			if !kept && bus.ListenerOwnLaneOf(m.Subject) != "" || m.Subject == bus.LegionWakeTopic {
				continue
			}
			if !m.Control {
				t.Errorf("%s stored message %d on %s, event %s, without the control marker", sender.name, m.StreamSeq, m.Subject, m.EventID)
				continue
			}
			marked++
		}
		if marked < sender.stores {
			t.Errorf("%s stored %d marked messages, want at least its own %d", sender.name, marked, sender.stores)
		}
	}
	for _, mark := range []string{w.driveMark("resend"), w.driveMark("exception"), w.eventMarker("held_first_delivery_mention")} {
		if data := workloadRaw(map[string]string{"payload": mark + ": the stored mention"}); !harnessdrop.Control(data) {
			t.Errorf("the message %s is no control message", data)
		}
	}
}

func sendOnEachPath(ctx context.Context, w *loadWorkload, sessions *workloadSessions, id string) error {
	paths, err := w.openPaths(ctx, sessions, id)
	if err != nil {
		return err
	}
	defer paths.Close()
	for _, path := range sessionPathNames {
		if err := paths.Send(ctx, path); err != nil {
			return err
		}
	}
	_, err = paths.Stored(ctx)
	return err
}
