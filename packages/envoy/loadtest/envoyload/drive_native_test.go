package envoyload

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/harnessdrop"
	"github.com/sjawhar/envoy/internal/listenertest"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
)

func startDriveTestListener(ctx context.Context, t *testing.T, run *workloadTestRun, runID string) *loadWorkload {
	t.Helper()
	host, ports, err := testport.LoopbackPorts(1)
	if err != nil {
		t.Fatal(err)
	}
	program := run.effective.Run.Programs[0]
	program.Generations[0].Address = net.JoinHostPort(host, strconv.Itoa(ports[0]))
	w, _ := startWorkloadTestListeners(ctx, t, run, runID, program)
	return w
}

func runTestDrive(ctx context.Context, w *loadWorkload, name string, bound time.Duration) (EventRecord, error) {
	e := &EventContext{SettleBound: bound}
	sessions := &workloadSessions{work: w, specs: map[string]SessionSpec{}, roles: map[string]string{}}
	return RunEvent(WithDriveHooks(ctx, w.driveHooks(e, sessions)), e, ScheduledEvent{Name: name, Phase: "steady"})
}

func driveTestBound(failure string, bound time.Duration) time.Duration {
	if failure == "" {
		return 30 * time.Second
	}
	return bound
}

func driveTestIssues(t *testing.T, name string, record []byte, clauses ...string) []string {
	t.Helper()
	var d jvDrive
	if err := json.Unmarshal(record, &d); err != nil {
		t.Fatal(err)
	}
	var issues []string
	for _, clause := range clauses {
		issues = append(issues, driveSpecificIssues(clause, name, d)...)
	}
	return issues
}

func requireDrive(t *testing.T, record EventRecord, err error, want string, clauses ...string) {
	t.Helper()
	if want != "" {
		if err == nil || record.Outcome != "failed" || !strings.Contains(err.Error(), want) {
			t.Fatalf("the drive was %s (%v), want it failed for %q\n%s", record.Outcome, err, want, workloadRaw(record))
		}
		return
	}
	if err != nil || record.Outcome != "made" {
		t.Fatalf("the drive was %s: %v\n%s", record.Outcome, err, workloadRaw(record))
	}
	if issues := driveTestIssues(t, record.Name, workloadRaw(record), clauses...); len(issues) > 0 {
		t.Errorf("the drive's record does not pass %v: %q\n%s", clauses, issues, workloadRaw(record))
	}
}

// The listener's role lane loses its live subscription to one change of its grant and is refused a
// new one after another, and comes back after each. A change that NATS never takes ends its wait
// with no line, and the drive is not made, whichever of the changes it is.
func TestTheRoleLaneDriveNeedsEachOfItsChangesToTakeEffect(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(testwait.Context(t))
	defer cancel()
	run := newWorkloadTestRun(ctx, t, nil)
	run.listener = listenertest.Build{X: []string{"main.selfHealthIntervalBuild=250ms"}}
	w := startDriveTestListener(ctx, t, run, "drive-role-lane")
	reload := w.opts.ReloadAuth
	for _, row := range []struct {
		name    string
		ignored int
		want    string
	}{
		{"NATS takes no revocation", 1, "the end of the live lane's subscription"},
		{"NATS takes no restored grant", 2, "the lane to come back"},
		{"NATS takes no refusal", 3, "a refusal of the lane's new subscription"},
		{"NATS takes each change", 0, ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			if err := reload(ctx, w.auth); err != nil {
				t.Fatal(err)
			}
			testwait.Eventually(t, "the role lane to be live", func() bool {
				logs, err := w.programLogs(ctx, "listener")
				if err != nil {
					t.Fatal(err)
				}
				last := laneRebindRead
				for _, line := range parseDriveLogLines(logs[0].Data) {
					last = cmp.Or(roleLaneRead(line), last)
				}
				return last == laneRebindRead
			})
			reloads := 0
			w.opts.ReloadAuth = func(ctx context.Context, auth AuthClusterSpec) error {
				if reloads++; reloads == row.ignored {
					return nil
				}
				return reload(ctx, auth)
			}
			record, err := runTestDrive(ctx, w, "role_lane_refused_revoked", driveTestBound(row.want, 4*time.Second))
			requireDrive(t, record, err, row.want, "drives.refused-role", "drives.revoked-role")
		})
	}
}

type driveTestCluster struct {
	run    *workloadTestRun
	freeze atomic.Bool
	late   atomic.Pointer[lateServer]
}

type lateServer struct {
	name string
	hold func()
}

func newDriveTestCluster(ctx context.Context, t *testing.T) *driveTestCluster {
	t.Helper()
	binary := cmdtest.BuildCommand(t, cmdtest.Command{Name: "natsd", Dir: filepath.Join("..", ".."), Target: "./internal/testnats/cmd/natsd"})
	c := &driveTestCluster{run: newWorkloadTestRun(ctx, t, nil)}
	control := t.TempDir()
	c.run.options.Servers = nil
	for i := range 3 {
		ports, name := workloadTestPorts(t), fmt.Sprintf("nats-%d", i)
		c.run.options.Servers = append(c.run.options.Servers, WorkloadServer{Name: name, ClientPort: ports[0], MonitorPort: ports[1], ProfPort: ports[2],
			ClusterPort: ports[3], ControlDir: filepath.Join(control, name)})
	}
	c.run.options.ReloadAuth = nil
	c.run.options.StartCluster = func(_ context.Context, auth AuthClusterSpec, configs []string) error {
		for i, config := range configs {
			server := &NodeSupervisor{Args: []string{binary, "-a", "127.0.0.1", "-c", config}, Stdout: io.Discard, Stderr: io.Discard, Grace: 5 * time.Second}
			if err := server.Start(); err != nil {
				return err
			}
			t.Cleanup(func() { _, _ = server.Shutdown(context.Background()) })
			configured := c.run.options.Servers[i].Name
			node := &workloadTestNode{dir: c.run.options.Servers[i].ControlDir, answer: func(command string) nodeAnswer {
				answer := nodeAnswer{Command: command}
				var err error
				switch {
				case command == "stop" && c.freeze.Load():
					err = server.Stop()
				case command == "continue":
					if late := c.late.Load(); late != nil && late.name == configured {
						go func() {
							late.hold()
							_ = server.Continue()
						}()
						break
					}
					err = server.Continue()
				}
				if err != nil {
					answer.Error = err.Error()
				}
				return answer
			}}
			go node.serve(ctx, nil)
		}
		user, _ := auth.User(HarnessAdminUser)
		var err error
		c.run.rig.conn, err = nats.Connect(fmt.Sprintf("nats://127.0.0.1:%d", c.run.options.Servers[0].ClientPort), nats.UserInfo(user.Name, user.Password),
			nats.RetryOnFailedConnect(true), nats.MaxReconnects(-1), nats.ReconnectWait(100*time.Millisecond))
		if err != nil {
			return err
		}
		t.Cleanup(c.run.rig.conn.Close)
		c.run.rig.js, err = c.run.rig.conn.JetStream(nats.MaxWait(workloadTestJetStreamWait))
		return err
	}
	return c
}

type lateFirstPublishes struct {
	mu      sync.Mutex
	arrived int
	resent  chan struct{}
}

func (l *lateFirstPublishes) RoundTrip(req *http.Request) (*http.Response, error) {
	if strings.HasSuffix(req.URL.Path, "/messages/publish") {
		l.mu.Lock()
		l.arrived++
		first := l.arrived <= 2
		if l.arrived == 4 {
			close(l.resent)
		}
		l.mu.Unlock()
		if first {
			select {
			case <-l.resent:
			case <-time.After(3 * time.Second):
			case <-req.Context().Done():
				return nil, req.Context().Err()
			}
		}
	}
	return http.DefaultTransport.RoundTrip(req)
}

type answeredFirst struct {
	mu         sync.Mutex
	first      int
	arrived    int
	unanswered int
	answered   chan struct{}
}

func newAnsweredFirst(first int) *answeredFirst {
	return &answeredFirst{first: first, unanswered: first, answered: make(chan struct{})}
}

func (a *answeredFirst) RoundTrip(req *http.Request) (*http.Response, error) {
	if !strings.HasSuffix(req.URL.Path, "/messages/publish") && !strings.HasPrefix(req.URL.Path, "/webhook/") {
		return http.DefaultTransport.RoundTrip(req)
	}
	a.mu.Lock()
	a.arrived++
	first := a.arrived <= a.first
	a.mu.Unlock()
	if !first {
		select {
		case <-a.answered:
		case <-req.Context().Done():
			return nil, req.Context().Err()
		}
		return http.DefaultTransport.RoundTrip(req)
	}
	response, err := http.DefaultTransport.RoundTrip(req)
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.unanswered--; a.unanswered == 0 {
		close(a.answered)
	}
	return response, err
}

// A resend and a webhook's replay are made only while the stream of a real three-server cluster
// holds their first publish in process. Where the stream stores the first at once, or where the
// first has not reached NATS when the resend goes out, there is nothing in process, and the drive
// is not made, although the answers of the resends read alike.
func TestTheInProcessDrivesNeedAPublishInProcess(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(testwait.Context(t))
	defer cancel()
	cluster := newDriveTestCluster(ctx, t)
	w := startDriveTestListener(ctx, t, cluster.run, "drive-in-process")
	for _, row := range []struct {
		name, drive, clause string
		frozen              bool
		transport           http.RoundTripper
		want                string
	}{
		{"a resend of a publish the stream stored at once", "resend_in_process", "drives.resends", false,
			newAnsweredFirst(2), "nothing in process"},
		{"a resend before its first publish reached NATS", "resend_in_process", "drives.resends", true,
			&lateFirstPublishes{resent: make(chan struct{})}, "did not reach"},
		{"a resend of a publish in process", "resend_in_process", "drives.resends", true, http.DefaultTransport, ""},
		{"a replay of a delivery the stream stored at once", "webhook_replay_in_process", "drives.replay-inflight", false,
			newAnsweredFirst(1), "publish in process"},
		{"a replay of a delivery in process", "webhook_replay_in_process", "drives.replay-inflight", true, http.DefaultTransport, ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			cluster.freeze.Store(row.frozen)
			w.opts.HTTP = &http.Client{Transport: workloadTransport{row.transport, w}}
			record, err := runTestDrive(ctx, w, row.drive, driveTestBound(row.want, 3*time.Second))
			requireDrive(t, record, err, row.want, row.clause)
		})
	}
}

func roleDrivesRun(ctx context.Context, t *testing.T) *workloadTestRun {
	t.Helper()
	run := newWorkloadTestRun(ctx, t, []ScheduledEvent{
		{Name: "role_holder_kill", Phase: "steady", At: 300 * time.Millisecond},
		{Name: "undecodable_role_envelope", Phase: "steady", At: 400 * time.Millisecond},
	})
	run.effective.Settle = 10 * time.Second
	run.options.Schedule = func(_ ResolvedProfile, seed int64, _ time.Duration) (Schedule, error) {
		s := Schedule{Seed: seed, Duration: 9 * time.Second, Roles: []ProfileRole{{ID: 0, Session: 0}}}
		for id := range 3 {
			s.Sessions = append(s.Sessions, ProfileSession{ID: id, Topics: 1, RegistrationInterval: time.Hour})
			for at := 2 * time.Second; at < s.Duration; at += 2 * time.Second {
				s.Registrations = append(s.Registrations, ProfileRegistration{At: at, Session: id, Topics: 1})
			}
		}
		slices.SortStableFunc(s.Registrations, func(a, b ProfileRegistration) int { return int(a.At - b.At) })
		return resolvePhysicalSchedule(s)
	}
	driverTestUseRealListeners(t, run, listenertest.Binary(t, listenertest.Build{}))
	return run
}

// Two real listeners and a phase that goes on after each drive: the record of a killed role holder
// and that of an undecodable role frame hold every copy that any session received by the phase's
// end. A copy that comes once each message had already arrived is in the record. A role's next
// holder is owed each message at least once, so its clause still passes; the frame that does not
// decode reaches the role's holder once, so its clause fails. The killed holder is no session of
// the schedule, so nothing registers it again.
func TestADrivesFreezeEndsWhenEveryStreamHasALeader(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(testwait.Context(t))
	defer cancel()
	cluster := newDriveTestCluster(ctx, t)
	w := startDriveTestListener(ctx, t, cluster.run, "drive-late-leader")
	if _, err := w.sampleConsumers(ctx, time.Time{}); err != nil {
		t.Fatal(err)
	}
	replica, _, err := w.driveListener()
	if err != nil {
		t.Fatal(err)
	}
	running, err := w.connectionServer(ctx, replica)
	if err != nil {
		t.Fatal(err)
	}
	var stopped []string
	for _, server := range w.opts.Servers {
		if server.Name != running.Name {
			stopped = append(stopped, server.Name)
		}
	}
	const stream = authKVStream + bus.SessionBucket
	late := stopped[0]
	leaveOneCopy(ctx, t, w, stream, late)
	cluster.freeze.Store(true)

	cluster.late.Store(&lateServer{late, func() { _ = workloadSleep(ctx, 8*time.Second) }})
	record, err := runTestDrive(ctx, w, "webhook_replay_in_process", driveTestBound("", 0))
	requireDrive(t, record, err, "")

	for _, name := range stopped {
		if _, err := w.node(ctx, name, "stop"); err != nil {
			t.Fatal(err)
		}
	}
	outageEnded := make(chan struct{})
	cluster.late.Store(&lateServer{late, func() {
		select {
		case <-outageEnded:
			_ = workloadSleep(ctx, time.Second)
		case <-ctx.Done():
		}
	}})
	freeze := &streamFreeze{w: w, bound: driveMinBound, back: func() { close(outageEnded) }, stopped: stopped}
	if err := freeze.release(ctx); err != nil {
		t.Fatalf("the freeze ended with %v, want its outage to end when the notification stream accepts, before every stream has a leader", err)
	}
	if info, err := w.clusterOf(ctx, stream); err != nil || info == nil || info.Leader == "" {
		t.Errorf("after the freeze %s is led by %+v (%v), want a leader", stream, info, err)
	}

	const absent = authKVStream + "absent"
	short, stop := context.WithTimeout(ctx, 3*time.Second)
	defer stop()
	if err := w.awaitLeaders(short, []string{stream, absent}, time.Now().Add(-time.Hour)); !errors.Is(err, context.DeadlineExceeded) || !strings.Contains(err.Error(), absent) {
		t.Errorf("the wait for a stream that nothing leads ends with %v, want it to name %s", err, absent)
	}
}

func TestAFreezeWaitsForALeaderThatHeardFromEachReplica(t *testing.T) {
	t.Parallel()
	heard := &nats.PeerInfo{Name: "nats-0", Current: true, Active: time.Second}
	for _, row := range []struct {
		name string
		meta *nats.ClusterInfo
		led  bool
	}{
		{"no meta group", nil, false},
		{"no leader", &nats.ClusterInfo{Replicas: []*nats.PeerInfo{heard}}, false},
		{"each replica heard since", &nats.ClusterInfo{Leader: "nats-1", Replicas: []*nats.PeerInfo{heard, heard}}, true},
		{"a replica without lag, last heard before", &nats.ClusterInfo{Leader: "nats-1", Replicas: []*nats.PeerInfo{heard, {Name: "nats-2", Current: true, Active: time.Hour}}}, false},
		{"a replica that lags", &nats.ClusterInfo{Leader: "nats-1", Replicas: []*nats.PeerInfo{heard, {Name: "nats-2", Active: time.Second, Lag: 1}}}, false},
		{"a replica offline", &nats.ClusterInfo{Leader: "nats-1", Replicas: []*nats.PeerInfo{heard, {Name: "nats-2", Current: true, Offline: true, Active: time.Second}}}, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			if !row.led {
				short, stop := context.WithTimeout(ctx, 300*time.Millisecond)
				defer stop()
				ctx = short
			}
			w := &loadWorkload{}
			w.opts.Servers = []WorkloadServer{{Name: "nats-0"}, {Name: "nats-1"}, {Name: "nats-2"}}
			w.opts.HTTP = &http.Client{Transport: fixedAnswer(workloadRaw(map[string]any{"meta_cluster": row.meta}))}
			err := w.awaitLeaders(ctx, nil, time.Now().Add(-2*time.Second))
			if row.led && err != nil || !row.led && (!errors.Is(err, context.DeadlineExceeded) || !strings.Contains(err.Error(), "the meta group")) {
				t.Errorf("the wait ends with %v, want it to find a leader: %t", err, row.led)
			}
		})
	}
}

func leaveOneCopy(ctx context.Context, t *testing.T, w *loadWorkload, stream, server string) {
	t.Helper()
	read := func(ctx context.Context) (*nats.ClusterInfo, error) {
		ctx, cancel := context.WithTimeout(ctx, driveRequestWait)
		defer cancel()
		return w.clusterOf(ctx, stream)
	}
	preferred := workloadRaw(map[string]any{"placement": map[string]string{"preferred": server}})
	if err := w.moveLeader(ctx, driveMinBound, "stream "+stream, authJSAPI+"STREAM.LEADER.STEPDOWN."+stream, preferred, server, read); err != nil {
		t.Fatal(err)
	}
	testwait.Until(t, "the update of "+stream+" to one copy to be answered", func() (string, bool) {
		ctx, cancel := context.WithTimeout(ctx, driveRequestWait)
		defer cancel()
		info, err := w.legacy.StreamInfo(stream, nats.Context(ctx))
		if err == nil {
			info.Config.Replicas = 1
			_, err = w.legacy.UpdateStream(&info.Config, nats.Context(ctx))
		}
		return fmt.Sprint(err), err == nil
	})
	testwait.Until(t, server+" to hold the only copy of "+stream, func() (string, bool) {
		info, err := read(ctx)
		return fmt.Sprintf("%s (%v)", workloadRaw(info), err), err == nil && info != nil && info.Leader == server && len(info.Replicas) == 0
	})
}

func TestTheRoleDrivesReadEveryCopyOfTheirPhase(t *testing.T) {
	t.Parallel()
	for _, second := range []bool{false, true} {
		t.Run(fmt.Sprintf("a second copy %t", second), func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithCancel(testwait.Context(t))
			defer cancel()
			run := roleDrivesRun(ctx, t)
			if second {
				run.options.EventBracketHooks = []EventBracketHook{func(ctx context.Context, _ *EventContext, event ScheduledEvent, maker func(context.Context) (EventRecord, error)) (EventRecord, error) {
					record, err := maker(ctx)
					if err != nil {
						return record, err
					}
					return record, storeAgainLastDriveCopy(ctx, run, map[string]string{"role_holder_kill": "role_holder_kill", "undecodable_role_envelope": harnessdrop.ControlMarker + "-drive-"}[event.Name])
				}}
			}
			end := run.run(ctx, t, fmt.Sprintf("drive-copies-%t", second))
			driverTestComplete(t, end)

			var drives map[string][]json.RawMessage
			if err := json.Unmarshal(end.Drives, &drives); err != nil {
				t.Fatal(err)
			}
			for _, row := range []struct{ drive, clause, twice string }{
				{"role_holder_kill", "drives.role-kill", ""},
				{"undecodable_role_envelope", "drives.bad-envelope", "received 2 copies"},
			} {
				if len(drives[row.drive]) != 1 {
					t.Fatalf("the record holds %d %s, want one: %s", len(drives[row.drive]), row.drive, end.Drives)
				}
				record := drives[row.drive][0]
				issues, refused := driveTestIssues(t, row.drive, record, row.clause), second && row.twice != ""
				if refused != (len(issues) > 0) || refused && !strings.Contains(strings.Join(issues, "\n"), row.twice) {
					t.Errorf("%s reads %q with a second copy %t, want an issue that says %q exactly where it refuses one\n%s", row.clause, issues, second, row.twice, record)
				}
				if repeated := driveCopiesRepeat(t, record); repeated != second {
					t.Errorf("%s records a repeated copy: %t, want %t\n%s", row.drive, repeated, second, record)
				}
			}

			var kill struct {
				Read RoleHolderKillReads `json:"deliveries_to_next_holder"`
				Kept KeptRoleMessage     `json:"kept_role_message"`
			}
			if err := json.Unmarshal(drives["role_holder_kill"][0], &kill); err != nil || len(kill.Read.Received) == 0 {
				t.Fatalf("the kill reads %+v (%v), want copies at the next holder", kill.Read, err)
			}
			if kept := kill.Kept; len(kept.Stored) != 1 || kept.Stored[0].Subject != bus.KeptRoleSubject(kept.Role) || len(kept.Received) == 0 ||
				kept.Received[0].Receiver != kill.Read.NextHolder || kept.Received[0].StreamSeq <= kept.Stored[0].StreamSeq {
				t.Errorf("the message to a role that nobody held reads %+v, want one copy on the kept lane alone and its forward at %s", kept, kill.Read.NextHolder)
			}
			if strings.HasPrefix(kill.Read.FormerHolder, harnessdrop.SessionPrefix) {
				t.Errorf("the killed holder %s is a session of the schedule", kill.Read.FormerHolder)
			}
			var phases []struct {
				Registrations []RegistrationTranscript `json:"registration_transcripts"`
			}
			if err := json.Unmarshal(end.Phases, &phases); err != nil || len(phases) != 1 {
				t.Fatalf("the record holds %d phases (%v), want one", len(phases), err)
			}
			others := 0
			for _, registration := range phases[0].Registrations {
				if own := contracts.LegacyAgentSubject(registration.SessionID); !strings.HasPrefix(registration.SessionID, harnessdrop.SessionPrefix) && !slices.Contains(registration.Topics, own) {
					t.Errorf("%s registered for %q at %s, without its own subject, which every client follows", registration.SessionID, registration.Topics, registration.SentAt)
				}
				switch {
				case registration.SentAt.Before(kill.Read.Received[0].At):
				case registration.SessionID == kill.Read.FormerHolder:
					t.Errorf("the killed holder registered again at %s, answered %d", registration.SentAt, registration.Status)
				default:
					others++
				}
			}
			if others == 0 {
				t.Error("no session registered after the kill, so nothing shows that the killed holder would not have")
			}
			requireStoredRecordSchema(t, run.store, resultsObject)
		})
	}
}

func driveCopiesRepeat(t *testing.T, record json.RawMessage) bool {
	t.Helper()
	var reads struct {
		Kill   RoleHolderKillReads `json:"deliveries_to_next_holder"`
		Kept   KeptRoleMessage     `json:"kept_role_message"`
		Holder []DriveMessage      `json:"kept_lane_copy"`
	}
	if err := json.Unmarshal(record, &reads); err != nil {
		t.Fatal(err)
	}
	type delivery struct{ event, receiver string }
	seen := map[delivery]int{}
	for _, copy := range slices.Concat(reads.Kill.Received, reads.Kept.Received, reads.Holder) {
		seen[delivery{copy.EventID, copy.Receiver}]++
	}
	return slices.ContainsFunc(slices.Collect(maps.Values(seen)), func(n int) bool { return n > 1 })
}

func storeAgainLastDriveCopy(ctx context.Context, run *workloadTestRun, mark string) error {
	info, err := run.rig.js.StreamInfo(bus.Stream, nats.Context(ctx))
	if err != nil {
		return err
	}
	for seq := info.State.LastSeq; seq > 0; seq-- {
		message, err := run.rig.js.GetMsg(bus.Stream, seq, nats.Context(ctx))
		if errors.Is(err, nats.ErrMsgNotFound) {
			continue
		}
		if err != nil {
			return err
		}
		if _, direct := agentSubjectSession(message.Subject); direct && strings.Contains(string(message.Data), mark) {
			_, err := run.rig.js.Publish(message.Subject, message.Data, nats.Context(ctx))
			return err
		}
	}
	return fmt.Errorf("the stream holds no copy of %q on a session's own subject", mark)
}
