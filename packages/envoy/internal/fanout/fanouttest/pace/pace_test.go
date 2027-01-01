package pace

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/client"
	"github.com/testcontainers/testcontainers-go"

	"github.com/cybermonklabs/legion/packages/envoy/internal/fanout/fanouttest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testbridge"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testimage"
)

const (
	replayInput = "pace-replay"
	collect     = 15 * time.Second

	containerPlan   = "/tmp/plan.json"
	containerRun    = "/tmp/replica.json"
	containerLimits = "/tmp/limits.json"
)

var runProcessNames = []string{"replica", "nats n1", "nats n2", "nats n3"}

// TestPace replays the staged day's first minute into three nats-server processes and runs the replica that
// owns every slice in a container of the test's Docker, held to 2 CPUs and 8 GiB on the runner's network,
// where it reaches the rig on loopback. Every slice must pass the minute, with each copy stored once.
// It writes record.json.gz before it judges the run, and then result.json, summary.txt, the times of each
// copy and message, and the logs to the test's outputs. "pace run" plays the measured loads.
func TestPace(t *testing.T) {
	testbridge.RequireReaperOff(t)
	image := required(t, "PACE_REPLICA_IMAGE", "the target passes the replica image's tag")
	inputs := required(t, "RT_INPUTS", "a run on the build service passes the staged day with --input "+replayInput+"=<object>#<generation>@<sha256>")
	out := required(t, "TEST_UNDECLARED_OUTPUTS_DIR", "Bazel gives every test a directory of outputs")
	cfg := Config{Standing: StandingWithin, Server: testimage.Runfile(t, "PACE_NATS_SERVER"), Replay: filepath.Join(inputs, replayInput), Dir: t.TempDir(), Out: out, QuietOpen: 1, Mailboxes: EmptyMailboxes}
	var err error
	if cfg.Arrangement, err = Arrange(fanouttest.Smoke, false, 0); err != nil {
		t.Fatal(err)
	}
	deadline, ok := t.Deadline()
	if !ok {
		t.Fatal("the test has no deadline: run it with -test.timeout, as Bazel does")
	}
	ctx, cancel := context.WithDeadline(t.Context(), deadline.Add(-collect/3))
	defer cancel()

	rec := &Record{Result: Result{Args: os.Args[1:], Commit: os.Getenv("GITHUB_SHA"), Replica: Replica{Image: image}}}
	r := &rec.Result
	giveUp := min(GiveUp(cfg.Arrangement, cfg.Standing), time.Until(deadline.Add(-collect)))
	r.Replica.GiveUpSeconds = giveUp.Seconds()
	replica := containerReplica{t: t, dir: t.TempDir(), out: out, r: r}
	Measure(ctx, cfg, giveUp, replica.start, rec)
	if err := rec.Write(out); err != nil {
		t.Errorf("write the run's record: %v", err)
	}
	summary, err := rec.Judge(runProcessNames, out)
	t.Log("\n" + summary)
	if err != nil {
		t.Fatalf("pace: %v", err)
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

type containerReplica struct {
	t        *testing.T
	dir, out string
	r        *Result
}

func (c containerReplica) start(ctx context.Context, plan fanouttest.ReplicaConfig) (func() (fanouttest.ReplicaRun, error), error) {
	planPath := filepath.Join(c.dir, "plan.json")
	data, err := json.Marshal(plan)
	if err != nil {
		return nil, err
	}
	if err := os.WriteFile(planPath, data, 0o644); err != nil {
		return nil, err
	}
	began := time.Now()
	replica, err := testcontainers.Run(ctx, c.r.Replica.Image,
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
	testcontainers.CleanupContainer(c.t, replica)
	if err != nil {
		return nil, fmt.Errorf("start the replica's container of %s: %w", c.r.Replica.Image, err)
	}
	return func() (fanouttest.ReplicaRun, error) { return c.wait(ctx, replica, began) }, nil
}

func (c containerReplica) wait(ctx context.Context, replica testcontainers.Container, began time.Time) (fanouttest.ReplicaRun, error) {
	var run fanouttest.ReplicaRun
	docker, err := testcontainers.NewDockerClientWithOpts(ctx)
	if err != nil {
		return run, fmt.Errorf("open the test's Docker: %w", err)
	}
	defer docker.Close()
	waited := docker.ContainerWait(ctx, replica.GetContainerID(), client.ContainerWaitOptions{Condition: container.WaitConditionNotRunning})
	select {
	case <-waited.Result:
	case err := <-waited.Error:
		return run, fmt.Errorf("wait for the replica: %w", err)
	}
	c.r.Replica.WallSeconds = time.Since(began).Seconds()
	info, err := replica.Inspect(ctx)
	if err != nil {
		return run, fmt.Errorf("inspect the replica's container: %w", err)
	}
	c.r.Replica.ExitCode, c.r.Replica.OOMKilled = info.State.ExitCode, info.State.OOMKilled
	c.r.Replica.NanoCPUs, c.r.Replica.Memory, c.r.Replica.MemorySwap = info.HostConfig.NanoCPUs, info.HostConfig.Memory, info.HostConfig.MemorySwap
	c.r.Replica.NetworkMode = string(info.HostConfig.NetworkMode)
	logs, err := replica.Logs(ctx)
	if err != nil {
		return run, fmt.Errorf("read the replica's log: %w", err)
	}
	text, err := io.ReadAll(logs)
	if err := errors.Join(err, logs.Close(), os.WriteFile(filepath.Join(c.out, "replica.log"), text, 0o644)); err != nil {
		return run, fmt.Errorf("keep the replica's log: %w", err)
	}
	var limits Limits
	if err := readFrom(ctx, replica, containerLimits, &limits); err != nil {
		return run, fmt.Errorf("the replica left no limits: %w", err)
	}
	c.r.Limits.Program, c.r.Limits.Before, c.r.Limits.After, c.r.Limits.SwapTotal, c.r.Limits.Use = limits.Program, limits.Before, limits.After, limits.SwapTotal, limits.Use
	maps.Copy(c.r.Limits.Cores, limits.Cores)
	maps.Copy(c.r.Limits.Procs, limits.Procs)
	if info.State.ExitCode != 0 || info.State.OOMKilled {
		return run, fmt.Errorf("the replica exited %d", info.State.ExitCode)
	}
	if err := readFrom(ctx, replica, containerRun, &run); err != nil {
		return run, fmt.Errorf("the replica left no record of its run: %w", err)
	}
	return run, nil
}

func readFrom(ctx context.Context, ctr testcontainers.Container, path string, into any) error {
	file, err := ctr.CopyFileFromContainer(ctx, path)
	if err != nil {
		return err
	}
	defer file.Close()
	return json.NewDecoder(file).Decode(into)
}
