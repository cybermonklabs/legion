package envoyload

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testwait"
)

// plantedKillControl is TestAPlantedKillOfANATSServerIsNeitherAnOOMKillNorALostNode with one
// change: lostAfter, or memory.events counting an OOM kill once the server is killed. It answers
// the first sample error of the down_for.
func plantedKillControl(t *testing.T, lostAfter time.Duration, oomInDownFor bool) error {
	ctx, cancel := context.WithCancel(testwait.Context(t))
	defer cancel()
	cgroup := t.TempDir()
	writeTestFiles(t, cgroup, map[string][]byte{
		"memory.current": capturedBytes(t, "node/memory.current"),
		"memory.stat":    capturedBytes(t, "node/memory.stat"),
		"memory.max":     []byte("10737418240\n"),
		"memory.events":  []byte("low 0\nhigh 0\nmax 0\noom 0\noom_kill 0\n"),
	})
	node := &NodeSupervisor{Args: []string{"/bin/sh", "-c", "GOMEMLIMIT=8192MiB exec sleep 600"}, CgroupDir: cgroup}
	if err := node.Start(); err != nil {
		t.Fatal(err)
	}
	controlDir := t.TempDir()
	var serving sync.WaitGroup
	serving.Go(func() { _ = node.serveControl(ctx, controlDir, "", 200*time.Millisecond) })
	defer func() {
		cancel()
		serving.Wait()
		cleanup, end := context.WithTimeout(context.Background(), DefaultNodeGrace+killGrace)
		defer end()
		_, _ = node.Shutdown(cleanup)
	}()
	testwait.Eventually(t, "the server to exec sleep", func() bool {
		comm, _ := os.ReadFile(filepath.Join("/proc", strconv.Itoa(node.PID()), "comm"))
		return string(comm) == "sleep\n"
	})
	w := &loadWorkload{oc: &ObserverContext{Recorder: startedRecorder(t, newMemoryStore(), "planted-kill-control", "pod-1", time.Now().UTC(), ExecutorLoad)},
		children: map[string]*ProcessSpool{}, resources: map[string]*R3Process{}, hz: 100}
	w.opts.Servers = []WorkloadServer{{Name: "nats-0", ControlDir: controlDir}}
	w.opts.NodeLostAfter = time.Second
	if err := w.sampleProcesses(ctx); err != nil {
		t.Fatalf("before the kill: %v", err)
	}
	if err := (workloadNodes{w}).KillServer(ctx, "nats-0"); err != nil {
		t.Fatal(err)
	}
	w.opts.NodeLostAfter = lostAfter
	if oomInDownFor {
		writeTestFiles(t, cgroup, map[string][]byte{"memory.events": []byte("low 0\nhigh 0\nmax 1\noom 1\noom_kill 1\n")})
	}
	for range 3 {
		if err := workloadSleep(ctx, 600*time.Millisecond); err != nil {
			t.Fatal(err)
		}
		if err := w.sampleProcesses(ctx); err != nil {
			return err
		}
	}
	return nil
}

func TestPlantedKillControlANodeSlowerThanTheLostBound(t *testing.T) {
	err := plantedKillControl(t, 50*time.Millisecond, false)
	if err == nil || !strings.Contains(err.Error(), "is lost") {
		t.Fatalf("CONTROL did not fail as lost: %v", err)
	}
	t.Logf("CONTROL lost bound below the node's poll failed as expected: %v", err)
}

func TestPlantedKillControlAnOOMKillCountedInTheDownFor(t *testing.T) {
	err := plantedKillControl(t, time.Second, true)
	if err == nil || !strings.Contains(err.Error(), "was OOM-killed") {
		t.Fatalf("CONTROL did not fail as an OOM kill: %v", err)
	}
	t.Logf("CONTROL OOM kill counted in the down_for failed as expected: %v", err)
}
