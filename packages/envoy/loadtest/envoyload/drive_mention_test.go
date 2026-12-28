package envoyload

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/listenertest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	mentionFixRun    = "runs/h-v-drive-5f3d552e.yaml"
	mentionParentRun = "runs/h-v-drive-a5fdab4c.yaml"

	mentionFixBuild    = "5f3d552e3706edee7885b891890dc17c03e8090e"
	mentionParentBuild = "a5fdab4c2282fe94a35a5b09304b8336464ac9b6"

	mentionTestHold = time.Second
)

func newMentionDriveRig(t *testing.T, own ...BuildSpec) profileTransitionRig {
	t.Helper()
	rig := newProfileTransitionRig(t, func(effective *EffectiveRun) {
		effective.Builds = append(effective.Builds, own...)
		effective.Phases = append(effective.Phases, EffectivePhase{Name: "drives", Events: []ScheduledEvent{{Name: mentionDrive, Phase: "drives"}}})
	})
	if err := rig.work.seedDispatch(rig.ctx); err != nil {
		t.Fatal(err)
	}
	if err := rig.step(t, profileTransitionSchedule([]int{0, 1}, []ProfileRole{{ID: 0, Session: 1}}), false); err != nil {
		t.Fatal(err)
	}
	return rig
}

func (r profileTransitionRig) makeMentionDrive(t *testing.T, whileHeld ...func()) (record EventRecord, drive jvDrive, err error) {
	t.Helper()
	e := &EventContext{SettleBound: 5 * time.Second, Sleep: func(ctx context.Context, d time.Duration) error {
		switch d {
		case driveHeldMentionHold:
			d = mentionTestHold
			for _, act := range whileHeld {
				act()
			}
		case driveSecondCopyWait:
			d = time.Second
		}
		return workloadSleep(ctx, d)
	}}
	record, err = RunEvent(WithDriveHooks(r.ctx, r.work.driveHooks(e, r.work.sessions)), e, ScheduledEvent{Name: mentionDrive, Phase: "drives"})
	data, encodeErr := json.Marshal(record)
	if encodeErr != nil {
		t.Fatal(encodeErr)
	}
	var value any
	if decodeErr := errors.Join(json.Unmarshal(data, &drive), json.Unmarshal(data, &value)); decodeErr != nil {
		t.Fatal(decodeErr)
	}
	if refused := resultsSchema(t, "#/$defs/drive_record").Validate(value); refused != nil {
		t.Errorf("the schema refuses the drive's record: %v", refused)
	}
	t.Logf("the drive was %s (%v): %s", record.Outcome, err, data)
	return record, drive, err
}

func requireMentionMadeButForTheShortHold(t *testing.T, record EventRecord, err error) {
	t.Helper()
	if err != nil && !(errors.Is(err, errDriveLineMissing) && strings.Contains(err.Error(), "of a minute or more") && strings.Contains(err.Error(), "with 0 refused lines")) {
		t.Fatalf("the drive was %s: %v", record.Outcome, err)
	}
}

func requireMentionSend(t *testing.T, drive jvDrive) {
	t.Helper()
	copies, _ := driveRead(drive, "stored_mention")
	list, _ := copies.([]any)
	if len(list) != 1 {
		t.Fatalf("the session received %d copies of the mention, want one: %v", len(list), copies)
	}
	if copy, _ := list[0].(map[string]any); copy["path"] != "mention_send" {
		t.Errorf("the mention arrived as %v, want mention_send", copy["path"])
	}
	var short []string
	for _, issue := range driveSpecificIssues("drives.first-delivery", mentionDrive, drive) {
		if !strings.Contains(issue, "less than a minute") {
			short = append(short, issue)
		}
	}
	if len(short) > 0 {
		t.Errorf("the clause finds more than the test's short hold: %q", short)
	}
}

func mentionPrograms(t *testing.T, drive jvDrive) map[string]map[string]any {
	t.Helper()
	read, _ := driveRead(drive, "programs")
	list, _ := read.([]any)
	programs := map[string]map[string]any{}
	for _, entry := range list {
		program, _ := entry.(map[string]any)
		name, _ := program["program"].(string)
		programs[name] = program
	}
	if len(programs) != 2 || programs[programDispatch] == nil || programs[programListener] == nil {
		t.Fatalf("the drive names the programs %v, want its Dispatch and its listener", read)
	}
	return programs
}

// The drive holds an event of the run's own Dispatch, and the mention it stores meanwhile reaches
// the session by that Dispatch's own send through the listener, which takes Dispatch's identity,
// once the event has come. The record names Dispatch's build, the program that orders the two.
func TestTheHeldMentionArrivesByDispatchsOwnSend(t *testing.T) {
	t.Parallel()
	rig := newMentionDriveRig(t)
	record, drive, err := rig.makeMentionDrive(t)
	requireMentionMadeButForTheShortHold(t, record, err)
	dispatch, _ := buildFor(rig.work.oc.Run.Builds, programDispatch, "")
	listener, _ := buildFor(rig.work.oc.Run.Builds, programListener, "")
	if drive.Build != dispatch.revision() {
		t.Errorf("the drive's record names build %s, want Dispatch's, %s", drive.Build, dispatch.revision())
	}
	requireMentionSend(t, drive)
	programs := mentionPrograms(t, drive)
	for name, want := range map[string]map[string]any{
		programDispatch: {"program": programDispatch, "instance_id": "transition-dispatch", "build": dispatch.revision(), "own": false},
		programListener: {"program": programListener, "instance_id": "listener-0", "build": listener.revision(), "own": false},
	} {
		if !maps.Equal(programs[name], want) {
			t.Errorf("the drive's %s is %v, want %v", name, programs[name], want)
		}
	}
}

func mentionOwnBuilds() []BuildSpec {
	return []BuildSpec{
		{Program: programDispatch, Drive: mentionDrive, Commit: mentionFixBuild, BeforeCounters: true},
		{Program: programListener, Drive: mentionDrive, Commit: mentionParentBuild, BeforeCounters: true},
	}
}

func (r profileTransitionRig) runOwnPrograms(t *testing.T, dispatch func(binary string) *exec.Cmd) {
	t.Helper()
	binary := cmdtest.BuildCommand(t, cmdtest.Command{Name: "envoy-dispatch", Dir: filepath.Join("..", ".."), Target: "./cmd/dispatch"})
	listener := listenertest.Binary(t, listenertest.Build{})
	r.work.opts.Command = func(_ context.Context, name string, args ...string) *exec.Cmd {
		switch filepath.Base(name) {
		case programDispatch + "." + mentionDrive:
			return dispatch(binary)
		case programListener + "." + mentionDrive:
			return exec.Command(listener, args...)
		}
		return exec.Command(name, args...)
	}
}

// Where the run gives the drive a Dispatch and a listener of its own, the drive starts both beside
// the run's, and they alone make the mention: the record names them with their builds, and both
// have ended when the drive has. The driven session answers that listener on a plain inbox too, the
// one kind a listener of either older build asks on: a frame it cannot answer comes again.
func TestTheHeldMentionIsMadeByTheProgramsTheRunGivesTheDrive(t *testing.T) {
	t.Parallel()
	rig := newMentionDriveRig(t, mentionOwnBuilds()...)
	rig.runOwnPrograms(t, func(binary string) *exec.Cmd { return exec.Command(binary) })
	_, holder := rig.work.sessions.drivenRole()
	target := rig.work.sessions.otherSession(holder)
	before := rig.work.auth.clone()
	record, drive, err := rig.makeMentionDrive(t, func() {
		inbox := nats.NewInbox()
		answers, err := rig.work.conn.SubscribeSync(inbox)
		if err != nil {
			t.Fatal(err)
		}
		probe := &nats.Msg{Subject: bus.DeliverSubject(target), Reply: inbox, Header: nats.Header{bus.ConnectionProbeHeader: {"1"}}}
		if err := rig.work.conn.PublishMsg(probe); err != nil {
			t.Fatal(err)
		}
		if _, err := answers.NextMsg(2 * time.Second); err != nil {
			t.Errorf("%s answered nothing on the plain inbox of an older listener: %v", target, err)
		}
		if err := rig.work.sampleProcesses(t.Context()); err != nil {
			t.Errorf("a sample while the drive's own programs run: %v", err)
		}
	})
	requireMentionMadeButForTheShortHold(t, record, err)
	if drive.Build != mentionFixBuild {
		t.Errorf("the drive's record names build %s, want its own Dispatch's, %s", drive.Build, mentionFixBuild)
	}
	programs := mentionPrograms(t, drive)
	for name, build := range map[string]string{programDispatch: mentionFixBuild, programListener: mentionParentBuild} {
		if programs[name]["build"] != build || programs[name]["own"] != true {
			t.Errorf("the drive's %s is %v, want one of its own at %s", name, programs[name], build)
		}
		instance, _ := programs[name]["instance_id"].(string)
		child := rig.work.children[instance]
		if child == nil {
			t.Fatalf("the run holds no process %q of the drive", instance)
		}
		select {
		case <-child.Done():
		default:
			t.Errorf("the drive's %s still runs after the drive", name)
		}
		i := slices.IndexFunc(rig.work.programs, func(p map[string]any) bool { return p["instance_id"] == instance })
		if i < 0 || rig.work.programs[i]["drive"] != mentionDrive || rig.work.programs[i]["measured"] != false {
			t.Errorf("the record's programs hold no unmeasured row of the drive's %s", name)
		}
		if rig.work.resources[instance] != nil {
			t.Errorf("a process summary counts the drive's %s", name)
		}
	}
	requireMentionSend(t, drive)
	if after := rig.work.auth.clone(); !reflect.DeepEqual(after, before) {
		t.Errorf("the drive left the NATS authorization changed:\n%+v\nit was\n%+v", after, before)
	}
}

// A Dispatch that presents no identity to a listener that needs one sends no mention, so the
// session has it by its comment's event alone. That is no made drive, and its error says why.
func TestAHeldMentionThatDispatchCannotSendIsNotMade(t *testing.T) {
	t.Parallel()
	rig := newMentionDriveRig(t, mentionOwnBuilds()...)
	rig.runOwnPrograms(t, func(binary string) *exec.Cmd {
		return exec.Command("/bin/sh", "-c", `unset ENVOY_ACCOUNT_TOKEN_FILE; exec "$0"`, binary)
	})
	record, drive, err := rig.makeMentionDrive(t)
	if err == nil || record.Outcome != "failed" || drive.Error == nil || !strings.Contains(*drive.Error, "presents no identity to the Envoy listener") {
		t.Fatalf("the drive was %s: %v, want it failed for the identity its Dispatch does not present", record.Outcome, err)
	}
	mentionPrograms(t, drive)
}

func environmentOf(cmd *exec.Cmd) map[string]string {
	env := map[string]string{}
	for _, entry := range cmd.Env {
		name, value, _ := strings.Cut(entry, "=")
		env[name] = value
	}
	return env
}

// Only a run that holds the drive gives its programs an identity: its Dispatch the token file, and
// each listener that takes sends from Dispatch the issuer and the principal. An edge listener
// refuses those settings, so it gets none. Each other setting is the one that a run without the
// drive gives.
func TestOnlyARunThatHoldsTheHeldMentionGivesItsProgramsAnIdentity(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	run := newWorkloadTestRun(ctx, t, nil)
	served := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(`{"ok":true,"nats":true}`)) }))
	t.Cleanup(served.Close)
	run.effective.Run.Programs = append(run.effective.Run.Programs,
		RunProgram{Program: programListener, MachineID: "machine-edge", Edge: true, Generations: []RunGeneration{{InstanceID: "edge-0", Address: strings.TrimPrefix(run.rig.listener(t).URL, "http://"), NATSUser: "listener-edge-0"}}},
		RunProgram{Program: programDispatch, Generations: []RunGeneration{{InstanceID: "dispatch-0", Address: strings.TrimPrefix(served.URL, "http://"), NATSUser: "dispatch-0"}}})
	environments := func(name string) map[string]map[string]string {
		var last *exec.Cmd
		w := newLoadWorkload(&ObserverContext{Run: run.effective, WorkDir: t.TempDir(),
			Recorder: startedRecorder(t, newMemoryStore(), name, "pod-1", time.Now().UTC(), ExecutorLoad)}, run.options)
		w.opts.HTTP, w.opts.Command = http.DefaultClient, func(context.Context, string, ...string) *exec.Cmd {
			last = exec.Command("sleep", "60")
			return last
		}
		for _, program := range run.effective.Run.Programs {
			w.auth.Users = append(w.auth.Users, AuthUserSpec{Name: program.Generations[0].NATSUser, MachineID: program.MachineID})
		}
		stop, err := w.startDispatchIdentity()
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(stop)
		started := map[string]map[string]string{}
		for _, program := range run.effective.Run.Programs {
			instance := program.Generations[0].InstanceID
			t.Cleanup(func() {
				if child := w.children[instance]; child != nil {
					_ = child.Signal(os.Kill)
					testwait.Receive(t, instance+" to end", child.Done())
				}
			})
			if _, err := w.startProgram(ctx, program, program.Generations[0]); err != nil {
				t.Fatalf("start %s: %v", instance, err)
			}
			started[instance] = environmentOf(last)
			for setting, value := range started[instance] {
				started[instance][setting] = strings.ReplaceAll(value, w.oc.WorkDir, "WORK")
			}
		}
		return started
	}
	without := environments("without-the-drive")
	run.effective.Phases[0].Events = []ScheduledEvent{{Name: mentionDrive, Phase: "steady"}}
	with := environments("with-the-drive")
	listener := []string{"ENVOY_DISPATCH_PRINCIPAL", "ENVOY_OIDC_ACCOUNTS", "ENVOY_OIDC_AUDIENCE", "ENVOY_OIDC_ISSUER"}
	for instance, settings := range map[string][]string{"listener-0": listener, "listener-1": listener, "edge-0": nil, "dispatch-0": {"ENVOY_ACCOUNT_TOKEN_FILE"}} {
		var gained []string
		for setting, value := range with[instance] {
			if was, ok := without[instance][setting]; !ok {
				gained = append(gained, setting)
			} else if was != value {
				t.Errorf("%s runs with %s=%q in a run that holds the drive and with %q in one that does not", instance, setting, value, was)
			}
		}
		if slices.Sort(gained); !slices.Equal(gained, settings) || len(with[instance]) != len(without[instance])+len(settings) {
			t.Errorf("a run that holds the drive gives %s the settings %q beside the others, want %q", instance, gained, settings)
		}
	}
}

func TestListenerSettingsReachItsProcessWithoutReplacingTheDrivesIdentity(t *testing.T) {
	for _, name := range []string{oidcIssuerSetting, oidcAudienceSetting} {
		t.Setenv(name, "inherited-host-value")
	}
	for _, drive := range []bool{false, true} {
		t.Run(fmt.Sprintf("drive=%t", drive), func(t *testing.T) {
			rf := runTestFile(t, jobTestLoadRun)
			if drive {
				rf.Phases[0].Events = []PhaseEvent{{Event: mentionDrive, At: "0s"}}
			}
			for _, name := range []string{oidcIssuerSetting, oidcAudienceSetting} {
				rf.Builds[0].Settings = map[string]string{name: "run-file-value"}
				_, err := ValidateRunFile(rf, nil)
				if drive {
					if err == nil || !strings.Contains(err.Error(), name) || !strings.Contains(err.Error(), mentionDrive) {
						t.Errorf("%s with the drive: %v, want a refusal naming both", name, err)
					}
				} else if err != nil {
					t.Errorf("%s without the drive: %v", name, err)
				} else if env := startedProgramEnv(t, rf.Programs[0], rf.Builds[0].Spec(), false); env[name] != "run-file-value" {
					t.Errorf("started listener %s=%q, want the run-file value", name, env[name])
				}
			}
			rf.Builds[0].Settings = nil
			eff, err := ValidateRunFile(rf, nil)
			if err != nil {
				t.Fatal(err)
			}
			var started *exec.Cmd
			w := newLoadWorkload(&ObserverContext{Run: eff, WorkDir: t.TempDir(), Driver: newLoadDriver(eff),
				Recorder: startedRecorder(t, newMemoryStore(), "identity-inheritance", "pod-1", time.Now().UTC(), ExecutorLoad)},
				WorkloadRuntimeOptions{Servers: []WorkloadServer{{Name: "nats-0", ClientPort: 14220}},
					HTTP: &http.Client{Timeout: time.Second}, ReadyTimeout: 5 * time.Second,
					Command: func(context.Context, string, ...string) *exec.Cmd {
						started = exec.Command("/bin/sh", "-c", "exit 1")
						return started
					}})
			stop, err := w.startDispatchIdentity()
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(stop)
			program := eff.Run.Programs[0]
			generation := program.Generations[0]
			w.auth.Users = []AuthUserSpec{{Name: generation.NATSUser, MachineID: program.MachineID}}
			if _, err := w.startProgram(t.Context(), program, generation); err == nil || started == nil {
				t.Fatalf("listener stand-in was not started: %v", err)
			}
			for _, name := range []string{oidcIssuerSetting, oidcAudienceSetting} {
				env := environmentOf(started)
				if env[name] == "inherited-host-value" || drive && env[name] == "" || !drive && env[name] != "" {
					t.Errorf("drive=%t starts listener with %s=%q", drive, name, env[name])
				}
			}
		})
	}
	edge := RunProgram{Program: programListener, MachineID: "machine-1", Edge: true, Generations: []RunGeneration{
		{InstanceID: "edge-0", Address: "127.0.0.1:1", InboxPrefix: "_INBOX.edge-0", NATSUser: "edge-user"}}}
	env := startedProgramEnv(t, edge, BuildSpec{Program: programListener, Settings: map[string]string{
		oidcIssuerSetting: "run-file-value", "ENVOY_SESSION_REAP_INTERVAL": "10s"}}, false)
	if issuer, given := env[oidcIssuerSetting]; given || env["ENVOY_SESSION_REAP_INTERVAL"] != "10s" {
		t.Errorf("the edge listener starts with issuer %q and reap interval %q, want no issuer and the build's interval", issuer, env["ENVOY_SESSION_REAP_INTERVAL"])
	}
}

func mentionTestDrive(m jobj) jobj { return m["drives"].(jobj)[mentionDrive].([]any)[0].(jobj) }

func mentionTestRead(m jobj, name string) jobj {
	for _, read := range mentionTestDrive(m)["reads"].([]any) {
		if read.(jobj)["name"] == name {
			return read.(jobj)
		}
	}
	return nil
}

func mentionTestCopy(m jobj) jobj {
	return mentionTestRead(m, "stored_mention")["value"].([]any)[0].(jobj)
}

func mentionTestProgram(m jobj, name string) jobj {
	for _, program := range mentionTestRead(m, "programs")["value"].([]any) {
		if program.(jobj)["program"] == name {
			return program.(jobj)
		}
	}
	return nil
}

func mentionTestParent(m jobj) {
	order := mentionTestRead(m, "order")
	order["value"] = slices.DeleteFunc(order["value"].([]any), func(o any) bool { return o.(jobj)["step"] == "mention_waiting" })
	for _, moment := range order["value"].([]any) {
		if moment.(jobj)["step"] == "mention_received" {
			moment.(jobj)["at"] = jt(4 * time.Second)
		}
	}
}

// drives.first-delivery takes one arrival of the mention alone: Dispatch's own send of it, by the
// Dispatch that the drive names at the build the run gives it. The copy of the comment's own event
// is another message, and a send of another Dispatch is no evidence of the drive's.
func TestTheHeldMentionClauseTakesOnlyTheDrivesOwnSend(t *testing.T) {
	t.Parallel()
	base := func() jobj { return madeDrives(mentionFixRun).jobj() }
	program := func(name, field string, value any) func(jobj) {
		return func(m jobj) { mentionTestProgram(m, name)[field] = value }
	}
	checkJudgeRows(t, sideAJudges(), "h-v-drive-events", base, JudgeOptions{}, []judgeRow{
		{"the mention as the copy of its comment's event", fails("drives.first-delivery"), func(m jobj) { mentionTestCopy(m)["path"] = "event_copy" }},
		{"a mention with no path", fails("drives.first-delivery"), func(m jobj) { delete(mentionTestCopy(m), "path") }},
		{"no read of the drive's programs", fails("drives.first-delivery"), func(m jobj) { mentionTestRead(m, "programs")["value"] = []any{} }},
		{"a drive on the run's Dispatch", fails("drives.first-delivery"), program(programDispatch, "own", false)},
		{"a drive on the run's listener", fails("drives.first-delivery"), program(programListener, "own", false)},
		{"a listener at another build than the run gives the drive", fails("drives.first-delivery"), program(programListener, "build", testHarnessCommit)},
		{"a record that names the listener's build", fails("drives.first-delivery"), func(m jobj) { mentionTestDrive(m)["build"] = testHarnessCommit }},
		{"a build that sends the mention first", fails("drives.first-delivery"), mentionTestParent},
	}, []string{"drives.first-delivery", "drives.event-exists", "drives.no-loss", "drives.not-served", "drives.refusals"})
}

// The run at the parent build passes only while its drive shows the mention ahead of the event.
func TestTheParentsMentionRunDeclaresTheFailureItsBuildShows(t *testing.T) {
	t.Parallel()
	parent := madeDrives(mentionParentRun).jobj()
	if r := judgeOK(t, sideAJudges(), "h-v-drive-events", parent, JudgeOptions{}); r.Passed {
		t.Errorf("the parent's run passes on a record with the event first\n%s", verdictText(r))
	}
	mentionTestParent(parent)
	r := judgeOK(t, sideAJudges(), "h-v-drive-events", parent, JudgeOptions{})
	if !r.Passed || !slices.Equal(r.ExpectFail, []string{"drives.first-delivery"}) || statusOf(r, "drives.first-delivery") != ClauseFail {
		t.Fatalf("the parent's run reads %s (%s) on the record its build leaves\n%s", r.Status, r.Error, verdictText(r))
	}
	for _, v := range r.Clauses {
		if v.ID == "drives.first-delivery" && !strings.Contains(v.Detail, "came before its event_received") {
			t.Errorf("drives.first-delivery fails for %q, want the mention ahead of the event named", v.Detail)
		}
	}
}

// Both runs give the drive its pair beside the head's programs, and differ in its build alone.
func TestTheTwoMentionRunsDifferOnlyInTheDrivesBuild(t *testing.T) {
	t.Parallel()
	fix, parent := readCommittedRun(t, mentionFixRun), readCommittedRun(t, mentionParentRun)
	for _, row := range []struct {
		run        *RunFile
		commit     string
		expectFail []string
	}{{fix, mentionFixBuild, []string{}}, {parent, mentionParentBuild, []string{"drives.first-delivery"}}} {
		var own []string
		for i, build := range row.run.Builds {
			switch {
			case build.Drive == mentionDrive && build.Commit == row.commit:
				own = append(own, build.Program)
				row.run.Builds[i].Commit = ""
			case build.Drive != "" || build.Commit != "head":
				t.Errorf("the run builds %+v, want the head's programs and the drive's pair at %s", build, row.commit)
			}
		}
		if slices.Sort(own); !slices.Equal(own, []string{programDispatch, programListener}) || !slices.Equal(row.run.ExpectFail, row.expectFail) {
			t.Errorf("the run gives the drive %q at %s and expects %v to fail, want its Dispatch and its listener, and %v", own, row.commit, row.run.ExpectFail, row.expectFail)
		}
		if row.run.DriveCoverage == nil || !slices.Equal(*row.run.DriveCoverage, []string{mentionDrive}) || !slices.Equal(runEventNames(row.run), []string{mentionDrive}) {
			t.Errorf("the run covers %v and names %v, want the drive alone", row.run.DriveCoverage, runEventNames(row.run))
		}
		row.run.ExpectFail = nil
	}
	if a, b := runTestYAML(t, fix), runTestYAML(t, parent); a != b {
		t.Errorf("the two runs differ in more than the drive's build and the expected failure:\n%s\n---\n%s", a, b)
	}
}
