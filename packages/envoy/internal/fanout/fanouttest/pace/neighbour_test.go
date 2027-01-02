package pace

import (
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/fanout/fanouttest"
)

const besideDir = "PACE_TEST_BESIDE_DIR"

func writeLimits(t *testing.T, path string) {
	t.Helper()
	if err := putJSON(path, boundLimits()); err != nil {
		t.Error(err)
	}
}

func newResult() *Result {
	return &Result{Limits: Limits{Cores: map[string]string{}, Procs: map[string]fanouttest.Procs{}}}
}

type besideReplica func(ctx context.Context, plan, run, limits string, stderr io.Writer) int

func serve(t *testing.T, dir string, replica besideReplica) (ended chan int) {
	t.Helper()
	ended = make(chan int, 1)
	go func() {
		code, err := ServeBeside(t.Context(), dir, io.Discard, replica)
		if err != nil {
			t.Errorf("ServeBeside: %v", err)
		}
		ended <- code
	}()
	return ended
}

func TestARunTakesTheRecordOfTheReplicaBesideIt(t *testing.T) {
	dir, out, r := t.TempDir(), t.TempDir(), newResult()
	ended := serve(t, dir, func(_ context.Context, plan, run, limits string, stderr io.Writer) int {
		writeLimits(t, limits)
		var got fanouttest.ReplicaConfig
		if err := getJSON(plan, &got); err != nil {
			t.Error(err)
		}
		_, _ = io.WriteString(stderr, "ran "+got.Process)
		if err := putJSON(run, fanouttest.ReplicaRun{Seconds: 42}); err != nil {
			t.Error(err)
		}
		return 0
	})
	wait, err := Neighbour{Dir: dir, Out: out, Result: r}.Start(t.Context(), fanouttest.ReplicaConfig{Process: "the plan"})
	if err != nil {
		t.Fatal(err)
	}
	run, err := wait()
	if err != nil || run.Seconds != 42 || !r.Replica.Beside || r.Replica.ExitCode != 0 || r.Limits.Before == nil || len(r.Limits.Cores) == 0 {
		t.Fatalf("the run took %+v with %+v, %v; want the replica's record and bound", run, r, err)
	}
	if code := <-ended; code != 0 {
		t.Fatalf("the replica's container exits %d, want 0", code)
	}
	if text, err := os.ReadFile(filepath.Join(out, sharedLog)); err != nil || string(text) != "ran the plan" {
		t.Fatalf("the replica's log %q, %v; want it kept with the run's records", text, err)
	}
	if _, err := (Neighbour{Dir: dir, Out: out, Result: r}).Start(t.Context(), fanouttest.ReplicaConfig{}); err == nil || !strings.Contains(err.Error(), "a replica of its own") {
		t.Fatalf("a second run with the same replica: %v, want it refused", err)
	}
	if code, err := ServeBeside(t.Context(), dir, io.Discard, nil); code == 0 || err == nil || !strings.Contains(err.Error(), "took a run") {
		t.Fatalf("a second replica in the same directory: exit code %d, %v; want it refused", code, err)
	}
}

func TestARunTakesTheReplicasExitCode(t *testing.T) {
	dir, r := t.TempDir(), newResult()
	ended := serve(t, dir, func(_ context.Context, _, _, limits string, _ io.Writer) int {
		writeLimits(t, limits)
		return 1
	})
	wait, err := Neighbour{Dir: dir, Out: t.TempDir(), Result: r}.Start(t.Context(), fanouttest.ReplicaConfig{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := wait(); err == nil || r.Replica.ExitCode != 1 {
		t.Fatalf("a replica that exits 1: %v with exit code %d, want an error and 1", err, r.Replica.ExitCode)
	}
	if code := <-ended; code != 1 {
		t.Fatalf("the replica's container exits %d, want the replica's 1", code)
	}
}

func TestAKilledReplicaBesideTheRunLeavesNoWord(t *testing.T) {
	if dir := os.Getenv(besideDir); dir != "" {
		_, _ = ServeBeside(t.Context(), dir, io.Discard, func(ctx context.Context, _, _, limits string, _ io.Writer) int {
			writeLimits(t, limits)
			<-ctx.Done()
			return 0
		})
		return
	}
	dir, r := t.TempDir(), newResult()
	replica := exec.Command(os.Args[0], "-test.run=^"+t.Name()+"$")
	replica.Env = append(os.Environ(), besideDir+"="+dir)
	if err := replica.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = replica.Process.Kill() }()
	wait, err := Neighbour{Dir: dir, Out: t.TempDir(), Result: r}.Start(t.Context(), fanouttest.ReplicaConfig{})
	if err != nil {
		t.Fatal(err)
	}
	started, stop := context.WithTimeout(t.Context(), time.Minute)
	defer stop()
	if err := await(started, present(filepath.Join(dir, sharedLimits))); err != nil {
		t.Fatalf("the replica did not start: %v", err)
	}
	if err := replica.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = replica.Wait()
	if _, err := wait(); err == nil || !strings.Contains(err.Error(), "no word") || r.Replica.ExitCode != NoWord {
		t.Fatalf("a killed replica: %v with exit code %d, want an error and %d", err, r.Replica.ExitCode, NoWord)
	}
}

func TestARunThatIsStoppedStopsTheReplicaBesideIt(t *testing.T) {
	dir, r := t.TempDir(), newResult()
	running := make(chan struct{})
	ended := serve(t, dir, func(ctx context.Context, _, _, limits string, _ io.Writer) int {
		writeLimits(t, limits)
		close(running)
		<-ctx.Done()
		return 1
	})
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	wait, err := Neighbour{Dir: dir, Out: t.TempDir(), Result: r}.Start(ctx, fanouttest.ReplicaConfig{})
	if err != nil {
		t.Fatal(err)
	}
	<-running
	stop()
	if _, err := wait(); !errors.Is(err, context.Canceled) || r.Replica.ExitCode != 0 || r.Limits.Before == nil {
		t.Fatalf("a run stopped from outside: %v with exit code %d, want the stop, and not the end of the replica that it caused", err, r.Replica.ExitCode)
	}
	if code := <-ended; code != 1 {
		t.Fatalf("the replica's container exits %d, want 1", code)
	}
}

func TestARunWithoutAReplicaBesideItStartsNone(t *testing.T) {
	dir := t.TempDir()
	ctx, stop := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer stop()
	if _, err := (Neighbour{Dir: dir, Out: t.TempDir(), Result: newResult()}).Start(ctx, fanouttest.ReplicaConfig{}); err == nil || !strings.Contains(err.Error(), "no replica waits") {
		t.Fatalf("a run whose replica never came: %v, want an error", err)
	}
	if _, err := os.Stat(filepath.Join(dir, sharedPlan)); !os.IsNotExist(err) {
		t.Fatalf("the plan of a run without a replica: %v, want none written", err)
	}
}

func TestAReplicaThatIsToldToStopBeforeItsPlanEndsWell(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, sharedStop), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	ended := serve(t, dir, func(context.Context, string, string, string, io.Writer) int {
		t.Error("the replica ran without a plan")
		return 1
	})
	if code := <-ended; code != 0 {
		t.Fatalf("the replica's container exits %d, want 0", code)
	}
}
