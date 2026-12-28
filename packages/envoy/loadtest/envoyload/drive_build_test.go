package envoyload

import (
	"bufio"
	"context"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/listenertest"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testexec"
)

const (
	driveBuildCommit = "3ee4325799214f7590082f5772083c07ec901565"
	driveBuildEntry  = `  - program: dispatch
    drive: takeover_stalled_handback
    commit: ` + driveBuildCommit + `
    before_counters: true
programs:`
	driveBuildEvent = `    events:
      - event: takeover_stalled_handback
        at: 5m
`
)

func driveBuildRun(t *testing.T) *RunFile {
	t.Helper()
	text := strings.Replace(runTestLoadRun, "programs:", driveBuildEntry, 1)
	return runTestFile(t, strings.Replace(text, "    events:\n", driveBuildEvent, 1))
}

// A build that names a drive is one more build of its program: the program's own processes keep the
// entry with no drive, and the drive takes its own. A drive the run gives no build takes the
// program's.
func TestADriveTakesTheBuildItsRunGivesIt(t *testing.T) {
	t.Parallel()
	eff, err := ValidateRunFile(driveBuildRun(t), nil)
	if err != nil {
		t.Fatalf("a run that gives a drive a build of its own is refused: %v", err)
	}
	if len(eff.Builds) != 3 {
		t.Fatalf("the run builds %+v, want its two programs and the drive's own Dispatch", eff.Builds)
	}
	for _, row := range []struct{ program, drive, revision, file string }{
		{programDispatch, "", runTestDigest, "dispatch"},
		{programDispatch, "takeover_stalled_handback", driveBuildCommit, "dispatch.takeover_stalled_handback"},
		{programDispatch, "held_first_delivery_mention", runTestDigest, "dispatch"},
		{programListener, "takeover_stalled_handback", runTestDigest, "listener"},
	} {
		build, ok := buildFor(eff.Builds, row.program, row.drive)
		if !ok || build.revision() != row.revision || build.binaryFile() != row.file {
			t.Errorf("%s in %q runs %s from %s (found %t), want %s from %s", row.program, row.drive, build.revision(), build.binaryFile(), ok, row.revision, row.file)
		}
	}
	if _, ok := buildFor(eff.Builds, programProbe, "takeover_stalled_handback"); ok {
		t.Error("a program the run does not build has a build")
	}
}

func TestADriveBuildThatNoDriveStartsIsRefused(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, want string
		mutate     func(*RunFile)
	}{
		{"a second build for the pair", "program dispatch for drive takeover_stalled_handback has a build already", func(rf *RunFile) {
			rf.Builds = append(rf.Builds, rf.Builds[2])
		}},
		{"a drive the catalogue lacks", "drive no_such_drive starts no dispatch of its own", func(rf *RunFile) { rf.Builds[2].Drive = "no_such_drive" }},
		{"a drive that starts another program", "drive takeover_stalled_handback starts no listener of its own", func(rf *RunFile) { rf.Builds[2].Program = programListener }},
		{"a drive no phase names", "no phase names drive takeover_stalled_handback", func(rf *RunFile) { rf.Phases[0].Events = rf.Phases[0].Events[1:] }},
		{"no build of the program itself", "program dispatch has no build", func(rf *RunFile) { rf.Builds = slices.Delete(rf.Builds, 1, 2) }},
	} {
		rf := driveBuildRun(t)
		row.mutate(rf)
		if _, err := ValidateRunFile(rf, nil); err == nil || !strings.Contains(err.Error(), row.want) {
			t.Errorf("%s: %v, want a refusal naming %q", row.name, err, row.want)
		}
	}
}

// Both builds of one program stand beside each other, and the record tells them apart.
func TestADriveBuildIsBuiltBesideTheProgramsOwn(t *testing.T) {
	t.Parallel()
	attempt := &runAttempt{
		eff: &EffectiveRun{Builds: []BuildSpec{
			{Program: programDispatch, Commit: testHarnessCommit},
			{Program: programDispatch, Drive: "takeover_stalled_handback", Commit: driveBuildCommit},
		}},
		workDir: t.TempDir(),
		build: func(_ context.Context, spec BuildSpec, out string) error {
			return testexec.WriteFile(out, []byte(spec.Commit), 0o755)
		},
	}
	results, err := attempt.buildAll(t.Context())
	if err != nil || len(results) != 2 {
		t.Fatalf("built %+v (%v), want both", results, err)
	}
	for i, spec := range attempt.eff.Builds {
		built, err := os.ReadFile(filepath.Join(attempt.workDir, "builds", spec.binaryFile()))
		if err != nil || string(built) != spec.Commit {
			t.Errorf("the binary of build %d holds %q (%v), want the build of %s", i, built, err, spec.Commit)
		}
		if results[i].Drive != spec.Drive || results[i].Commit == nil || *results[i].Commit != spec.Commit || results[i].BinarySHA256 == nil {
			t.Errorf("the record of build %d is %+v, want drive %q at %s", i, results[i], spec.Drive, spec.Commit)
		}
	}
}

func TestTwoFailedRequestsRefusesABuildWithAnotherStoreWait(t *testing.T) {
	t.Parallel()
	for _, build := range []BuildSpec{
		{Program: programListener, Flags: map[string]string{"storeRequestWaitBuild": "20s"}},
		{Program: programListener, LDFlags: []string{"-X", "main.storeRequestWaitBuild=20s"}},
	} {
		w := &loadWorkload{oc: &ObserverContext{Run: &EffectiveRun{Builds: []BuildSpec{build}}}}
		if _, _, err := w.driveBuild(programListener, failedRequestsDrive); err == nil {
			t.Errorf("the drive accepts another store wait: %+v", build)
		}
	}
}

// startsBehindAStranger is binary, which starts once an outgoing connection of the test has asked
// for the port that the program is told to serve on. A run opens thousands of such connections from
// 127.0.0.1, and the kernel picks a port for each.
func startsBehindAStranger(t *testing.T, binary string) (program *exec.Cmd, asked <-chan error) {
	t.Helper()
	told, tell, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	held, letGo, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	program = exec.Command("/bin/sh", "-c", `echo "${DISPATCH_PORT:-$PORT}" >&3; read -r go <&4; exec "$0" 3>&- 4<&-`, binary)
	program.ExtraFiles = []*os.File{tell, held}
	peer, err := testport.ListenLoopback()
	if err != nil {
		t.Fatal(err)
	}
	answer := make(chan error, 1)
	var stranger net.Conn
	var asking sync.WaitGroup
	asking.Go(func() {
		defer letGo.Close()
		port, err := bufio.NewReader(told).ReadString('\n')
		var from *net.TCPAddr
		if err == nil {
			from, err = net.ResolveTCPAddr("tcp", net.JoinHostPort("127.0.0.1", strings.TrimSpace(port)))
		}
		if err != nil {
			answer <- fmt.Errorf("the program did not say which port it serves on: %w", err)
			return
		}
		stranger, err = (&net.Dialer{LocalAddr: from}).Dial("tcp", peer.Addr().String())
		answer <- err
	})
	t.Cleanup(func() {
		_, _, _, _ = tell.Close(), told.Close(), held.Close(), peer.Close()
		asking.Wait()
		if stranger != nil {
			_ = stranger.Close()
		}
	})
	return program, answer
}

// A drive's program binds its port at the end of its start, seconds after the drive chose it, and
// nothing else gets the port in between.
func TestNothingTakesThePortOfADrivesProgramBeforeItServes(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(testwait.Context(t))
	defer cancel()
	run := newWorkloadTestRun(ctx, t, nil)
	w, _ := startWorkloadTestListeners(ctx, t, run, "load-drive-port")
	w.opts.DirectReadWait = 2 * time.Second
	binary := listenertest.Binary(t, run.listener)
	var asked <-chan error
	w.opts.Command = func(context.Context, string, ...string) (program *exec.Cmd) {
		program, asked = startsBehindAStranger(t, binary)
		return program
	}
	e := &EventContext{}
	sessions := &workloadSessions{work: w, specs: map[string]SessionSpec{}, roles: map[string]string{}}
	record, err := RunEvent(WithDriveHooks(ctx, w.driveHooks(e, sessions)), e, ScheduledEvent{Name: failedRequestsDrive, Phase: "steady"})
	if err != nil {
		var log []byte
		for _, child := range w.children {
			log, _ = child.Snapshot(ctx, run.store)
		}
		t.Errorf("the drive was %s: %v\n%s", record.Outcome, err, log)
	}
	if refused := testwait.Receive(t, "a connection to ask for the program's port", asked); !testport.AddressInUse(refused) {
		t.Errorf("a connection asked for the port before the program served on it and got the answer %v, want the port refused as in use", refused)
	}
}
