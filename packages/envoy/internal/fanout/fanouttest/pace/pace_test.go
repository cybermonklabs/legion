package pace

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/docker/docker/api/types/container"
	"github.com/testcontainers/testcontainers-go"

	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/testbridge"
	"github.com/sjawhar/envoy/internal/testimage"
)

var day = flag.Bool("pace.day", false, "load all of 23 December and judge the replica's pace; without it the test loads the day's first minute and asks only that every slice passes it under the bound")

const (
	smokeSpan   = time.Minute
	replayInput = "pace-replay"
	// collect is the time the test keeps, after the replica gives up, to read what it did and stop.
	collect = 15 * time.Second

	containerPlan   = "/tmp/plan.json"
	containerRun    = "/tmp/replica.json"
	containerLimits = "/tmp/limits.json"
)

// runProcessNames are the processes whose cores a result records: the replica and the rig's three
// members, which StartRig names n1 to n3.
var runProcessNames = []string{"replica", "nats n1", "nats n2", "nats n3"}

// runPatches are the patches a measured run applies to its scratch commit. None of them merges.
var runPatches = []struct{ fault, path, reason string }{
	{
		path:   "packages/envoy/internal/fanout/fanouttest/pace/full-run-timeout.patch",
		reason: "the whole day's run alone: it raises .bazelrc's ci eternal timeout to 14,700 s and makes pace_test enormous with a deadline of 14,600 s",
	},
	{
		fault:  "one-copy-in-flight",
		path:   "packages/envoy/internal/fanout/copywrite/faults/one-copy-in-flight.patch",
		reason: "the control's run alone: it holds the copy writer to one copy under way, so the replica's day must miss the pace",
	},
}

// TestPace replays the staged 23 December into three nats-server processes of the hub's build and
// runs the replica that owns every slice in a container of the test's Docker, held to 2 CPUs and
// 8 GiB on the runner's network, where it reaches the rig on loopback. It writes result.json,
// summary.txt and the logs to the test's outputs.
func TestPace(t *testing.T) {
	testbridge.RequireReaperOff(t)
	server := testimage.Runfile(t, "PACE_NATS_SERVER")
	image := required(t, "PACE_REPLICA_IMAGE", "the target passes the replica image's tag")
	replay := filepath.Join(required(t, "RT_INPUTS", "a run on the build service passes the staged day with --input "+replayInput+"=<object>#<generation>@<sha256>"), replayInput)
	out := required(t, "TEST_UNDECLARED_OUTPUTS_DIR", "Bazel gives every test a directory of outputs")
	deadline, ok := t.Deadline()
	if !ok {
		t.Fatal("the test has no deadline: run it with -test.timeout, as Bazel does")
	}
	ctx, cancel := context.WithDeadline(t.Context(), deadline)
	defer cancel()

	r := Result{Mode: SmokeMode, Args: os.Args[1:], Commit: os.Getenv("GITHUB_SHA")}
	span := smokeSpan
	if *day {
		r.Mode, span = DayMode, 0
	}
	r.Fault, r.Excluded = carried(t)

	d, err := StartDay(ctx, server, t.TempDir(), replay, span, &r)
	stopped := false
	stop := func() {
		if d != nil && !stopped {
			stopped = true
			if err := d.Stop(out); err != nil {
				t.Errorf("stop the rig: %v", err)
			}
		}
	}
	t.Cleanup(stop)
	if err != nil {
		t.Fatal(err)
	}
	cores, err := memberCores(server)
	if err != nil {
		t.Fatalf("read the cores of the rig's members: %v", err)
	}
	d.Plan.GiveUp = min(d.Pace, time.Until(deadline)-collect)
	if r.Mode == DayMode && d.Plan.GiveUp < d.Pace {
		t.Fatalf("the day's %d messages take %s at %d a second, and the test has %s left: run the whole day at a commit that carries %s",
			r.Load.Messages, d.Pace, fanouttest.SustainedMessagesASecond, time.Until(deadline).Round(time.Second), runPatches[0].path)
	}
	r.Replica = Replica{Image: image, GiveUpSeconds: d.Plan.GiveUp.Seconds()}

	runReplica(t, ctx, deadline, d.Plan, out, &r)
	for name, list := range cores {
		r.Limits.Cores[name] = list
	}
	stop()
	if len(r.Run.Slices) > 0 {
		r.Judged = fanouttest.Judge(r.Windows, r.Run)
	}
	settled := r.Settle(runProcessNames)
	summary, err := Write(r, out)
	t.Log("\n" + summary)
	if err != nil {
		t.Fatal(err)
	}
	if settled != nil {
		t.Fatalf("pace: %v", settled)
	}
}

func required(t *testing.T, name, why string) string {
	t.Helper()
	value := os.Getenv(name)
	if value == "" {
		t.Fatalf("%s is empty: %s", name, why)
	}
	return value
}

// carried is the planted fault and the measured runs' patches that the tree under test holds,
// each read by its path from the repository's root in the test's runfiles: Bazel runs a Go test
// in its own package's directory, not at the root.
func carried(t *testing.T) (string, []Excluded) {
	t.Helper()
	root := filepath.Join(required(t, "TEST_SRCDIR", "Bazel gives every test its runfiles"), required(t, "TEST_WORKSPACE", "Bazel names the test's workspace"))
	read := func(path string) ([]byte, error) { return os.ReadFile(filepath.Join(root, filepath.FromSlash(path))) }
	fault, excluded := "", []Excluded{}
	for _, p := range runPatches {
		patch, err := read(p.path)
		if err != nil {
			t.Fatalf("read the run patch %s: %v", p.path, err)
		}
		applied, err := Applied(patch, read)
		if err != nil {
			t.Fatalf("judge whether the tree holds %s: %v", p.path, err)
		}
		if !applied {
			continue
		}
		excluded = append(excluded, Excluded{Patch: p.path, Reason: p.reason})
		if p.fault != "" {
			fault = p.fault
		}
	}
	return fault, excluded
}

// memberCores is the cores each rig member may use, by member: the children of the test's process
// that run server, named by their configuration's directory.
func memberCores(server string) (map[string]string, error) {
	tasks, err := filepath.Glob("/proc/self/task/*/children")
	if err != nil {
		return nil, err
	}
	cores := map[string]string{}
	for _, task := range tasks {
		children, err := os.ReadFile(task)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		for _, pid := range strings.Fields(string(children)) {
			cmdline, err := os.ReadFile(filepath.Join("/proc", pid, "cmdline"))
			if errors.Is(err, fs.ErrNotExist) {
				continue
			}
			if err != nil {
				return nil, err
			}
			args := strings.Split(strings.TrimRight(string(cmdline), "\x00"), "\x00")
			if len(args) < 3 || args[0] != server || args[1] != "-c" {
				continue
			}
			list, err := AllowedCores(filepath.Join("/proc", pid, "status"))
			if err != nil {
				return nil, err
			}
			cores["nats "+filepath.Base(filepath.Dir(args[2]))] = list
		}
	}
	return cores, nil
}

// runReplica runs `pace replica` on plan in a container of the replica's image, waits for its end
// until shortly before deadline, and sets r's replica, limits and run from what it left.
func runReplica(t *testing.T, ctx context.Context, deadline time.Time, plan fanouttest.ReplicaConfig, out string, r *Result) {
	t.Helper()
	planPath := filepath.Join(t.TempDir(), "plan.json")
	data, err := json.Marshal(plan)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(planPath, data, 0o644); err != nil {
		t.Fatal(err)
	}
	began := time.Now()
	replica, err := testcontainers.Run(ctx, r.Replica.Image,
		testcontainers.WithCmd("-plan", containerPlan, "-out", containerRun, "-limits", containerLimits),
		testcontainers.WithFiles(testcontainers.ContainerFile{HostFilePath: planPath, ContainerFilePath: containerPlan, FileMode: 0o644}),
		testcontainers.WithHostConfigModifier(func(host *container.HostConfig) {
			host.NanoCPUs = BoundCPUs * 1_000_000_000
			host.Memory = BoundBytes
			host.MemorySwap = BoundBytes
			host.NetworkMode = "host"
		}),
		testbridge.NoPublish(),
	)
	testcontainers.CleanupContainer(t, replica)
	if err != nil {
		t.Fatalf("start the replica's container of %s: %v", r.Replica.Image, err)
	}
	docker, err := testcontainers.NewDockerClientWithOpts(ctx)
	if err != nil {
		t.Fatalf("open the test's Docker: %v", err)
	}
	defer docker.Close()
	waiting, stopWaiting := context.WithDeadline(ctx, deadline.Add(-collect/3))
	defer stopWaiting()
	ended, failed := docker.ContainerWait(waiting, replica.GetContainerID(), container.WaitConditionNotRunning)
	select {
	case <-ended:
	case err := <-failed:
		t.Errorf("the replica did not end by its give-up of %.0f s: %v", r.Replica.GiveUpSeconds, err)
		grace := 5 * time.Second
		if err := replica.Stop(ctx, &grace); err != nil {
			t.Errorf("stop the replica's container: %v", err)
		}
	}
	r.Replica.WallSeconds = time.Since(began).Seconds()
	info, err := replica.Inspect(ctx)
	if err != nil {
		t.Fatalf("inspect the replica's container: %v", err)
	}
	r.Replica.ExitCode, r.Replica.OOMKilled = info.State.ExitCode, info.State.OOMKilled
	r.Replica.NanoCPUs, r.Replica.Memory, r.Replica.MemorySwap = info.HostConfig.NanoCPUs, info.HostConfig.Memory, info.HostConfig.MemorySwap
	r.Replica.NetworkMode = string(info.HostConfig.NetworkMode)
	if logs, err := replica.Logs(ctx); err != nil {
		t.Errorf("read the replica's log: %v", err)
	} else {
		text, err := io.ReadAll(logs)
		_ = logs.Close()
		if err != nil {
			t.Errorf("read the replica's log: %v", err)
		}
		if err := os.WriteFile(filepath.Join(out, "replica.log"), text, 0o644); err != nil {
			t.Errorf("write the replica's log: %v", err)
		}
	}
	for path, into := range map[string]any{containerLimits: &r.Limits, containerRun: &r.Run} {
		if err := readFrom(ctx, replica, path, into); err != nil {
			t.Logf("the replica left no %s: %v", path, err)
		}
	}
	if r.Limits.Cores == nil {
		r.Limits.Cores = map[string]string{}
	}
}

func readFrom(ctx context.Context, ctr testcontainers.Container, path string, into any) error {
	file, err := ctr.CopyFileFromContainer(ctx, path)
	if err != nil {
		return err
	}
	defer file.Close()
	return json.NewDecoder(file).Decode(into)
}
