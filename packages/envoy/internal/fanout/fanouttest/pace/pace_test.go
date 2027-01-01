package pace

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/client"
	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/wait"

	"github.com/cybermonklabs/legion/packages/envoy/internal/fanout/fanouttest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testbridge"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testimage"
)

const (
	collect = 15 * time.Second

	serverPort      = "4000"
	containerServer = "/nats-server"

	containerPlan   = "/tmp/plan.json"
	containerRun    = "/tmp/replica.json"
	containerLimits = "/tmp/limits.json"
)

var runProcessNames = []string{"replica", "nats n1", "nats n2", "nats n3"}

// TestPace replays one minute of made-up mail into three nats-server processes, each in a container of the
// test's Docker, and runs the replica that owns every slice in a fourth, held to 2 CPUs and 8 GiB. They meet
// on that Docker's bridge, since CI's Docker lets no container reach the runner. Every slice must pass the
// minute, with each copy stored once.
// It writes record.json.gz before it judges the run, and then result.json, summary.txt, the times of each
// copy and message, and the logs to the test's outputs, beside the day that it played. "pace run" plays the
// measured loads.
func TestPace(t *testing.T) {
	testbridge.RequireReaperOff(t)
	image := required(t, "PACE_REPLICA_IMAGE", "the target passes the replica image's tag")
	out := required(t, "TEST_UNDECLARED_OUTPUTS_DIR", "Bazel gives every test a directory of outputs")
	cfg := Config{Standing: StandingWithin, Word: rand.Text(), Replay: madeMinute(t, filepath.Join(out, "made-day.zst")), Out: out, QuietOpen: 1, Mailboxes: EmptyMailboxes}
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

	if cfg.Members, err = serverContainers(ctx, t, image, testimage.Runfile(t, "PACE_NATS_SERVER"), cfg.Word); err != nil {
		t.Fatal(err)
	}
	rec := &Record{Result: Result{Args: os.Args[1:], Replica: Replica{Image: image}}}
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

func bounded(cpus, bytes int64) testcontainers.CustomizeRequestOption {
	return testcontainers.WithHostConfigModifier(func(host *container.HostConfig) {
		host.NanoCPUs, host.Memory, host.MemorySwap = cpus*1_000_000_000, bytes, bytes
	})
}

func serverContainers(ctx context.Context, t *testing.T, image, server, word string) ([]string, error) {
	addresses, errs := make([]string, 3), make([]error, 3)
	var wg sync.WaitGroup
	for i := range addresses {
		wg.Go(func() {
			ctr, err := testcontainers.Run(ctx, image,
				testcontainers.WithEntrypoint("/bin/sh", "-c"),
				testcontainers.WithCmd(`exec /usr/local/bin/pace server -listen="$(hostname -i):`+serverPort+`" -dir=/rig -nats-server=`+containerServer),
				testcontainers.WithEnv(map[string]string{"PACE_WORD": word}),
				testcontainers.WithFiles(testcontainers.ContainerFile{HostFilePath: server, ContainerFilePath: containerServer, FileMode: 0o755}),
				testcontainers.WithWaitStrategy(wait.ForLog("pace server: answers at")),
				bounded(1, 1<<30),
				testbridge.NoPublish(),
			)
			testcontainers.CleanupContainer(t, ctr)
			if err != nil {
				errs[i] = fmt.Errorf("start the container of server %d: %w", i+1, err)
				return
			}
			address, err := testbridge.Address(ctx, ctr, testbridge.DefaultBridge)
			addresses[i], errs[i] = net.JoinHostPort(address, serverPort), err
		})
	}
	wg.Wait()
	return addresses, errors.Join(errs...)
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
		bounded(BoundCPUs, BoundBytes),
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
