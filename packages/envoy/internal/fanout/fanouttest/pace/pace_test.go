package pace

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/docker/docker/api/types/container"
	"github.com/testcontainers/testcontainers-go"

	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/testbridge"
	"github.com/sjawhar/envoy/internal/testimage"
)

var (
	full        = flag.Bool("full-measurement", false, "run the load that -arrangement names and judge it; without it the test loads the day's first minute and asks only that every slice passes it under the bound, with each copy stored once")
	arrangement = flag.String("arrangement", "", "with -full-measurement, the load to run, by its name in fanouttest.Arrangements")
	serverInput = flag.String("server-input", "", "the --input that is a release archive of the nats-server to run; without it the rig runs the hub's build")
	serverIs    = flag.String("server-commit", "", "the start of the source commit that the server must report")
	mailboxes   = flag.String("mailboxes", EmptyMailboxes, "what ENVOY_MAILBOXES holds before the load")
	jobEnds     = flag.String("job-ends", "", "with -full-measurement, the earliest time, RFC 3339, at which the run's Job may be ended; no load starts that could last longer")
	shortPlay   = flag.Duration("short-play", 0, "with -full-measurement, play only this much of the window and of the time before it: no trial and no run, which never passes, to see that a run with the same other arguments starts and leaves a record that can be read")
	repeated    = flag.Bool("repeated", false, "this run repeats a window whose run before ended as \"once more\"")
	judgeQuiet  = flag.Bool("judge-quiet", false, "hold the copies to quiet sessions to the same 2 seconds")
	quietOpen   = flag.Int("quiet-open", 1, "how many copies to quiet sessions the replica writes at a time")
)

const (
	replayInput = "pace-replay"
	collect     = 15 * time.Second

	containerPlan   = "/tmp/plan.json"
	containerRun    = "/tmp/replica.json"
	containerLimits = "/tmp/limits.json"
)

var runProcessNames = []string{"replica", "nats n1", "nats n2", "nats n3"}

var runPatches = []struct{ fault, path, reason string }{
	{
		path:   "packages/envoy/internal/fanout/fanouttest/pace/full-run-timeout.patch",
		reason: "the measured runs alone: it raises .bazelrc's ci eternal timeout to 14,700 s and makes pace_test enormous with a deadline of 14,600 s",
	},
	{
		fault:  "one-copy-in-flight",
		path:   "packages/envoy/internal/fanout/copywrite/faults/one-copy-in-flight.patch",
		reason: "the control's run alone: it holds the copy writer to one copy under way, so the replica must miss the pace",
	},
}

// TestPace replays a window of the staged 23 December into three nats-server processes and runs the
// replica that owns every slice in a container of the test's Docker, held to 2 CPUs and 8 GiB on the
// runner's network, where it reaches the rig on loopback. It writes record.json.gz before it judges the
// run, and then result.json, summary.txt, the times of each copy and message, and the logs to the test's
// outputs.
func TestPace(t *testing.T) {
	testbridge.RequireReaperOff(t)
	image := required(t, "PACE_REPLICA_IMAGE", "the target passes the replica image's tag")
	inputs := required(t, "RT_INPUTS", "a run on the build service passes the staged day with --input "+replayInput+"=<object>#<generation>@<sha256>")
	out := required(t, "TEST_UNDECLARED_OUTPUTS_DIR", "Bazel gives every test a directory of outputs")
	cfg := Config{Standing: StandingWithin, Server: testimage.Runfile(t, "PACE_NATS_SERVER"), Commit: *serverIs, Replay: filepath.Join(inputs, replayInput), Dir: t.TempDir(), Out: out, QuietOpen: *quietOpen, Mailboxes: *mailboxes, Repeated: *repeated}
	name := fanouttest.Smoke
	if *full != (*arrangement != "") {
		t.Fatal("-full-measurement and -arrangement=<name> go together")
	} else if *full {
		name = *arrangement
	}
	var err error
	if cfg.Arrangement, err = Arrange(name, *judgeQuiet, *shortPlay); err != nil {
		t.Fatal(err)
	}
	if *full {
		if cfg.Ends, err = time.Parse(time.RFC3339, *jobEnds); err != nil {
			t.Fatalf("-job-ends of a measured run: %v", err)
		}
	}
	if *serverInput != "" {
		cfg.Archive = filepath.Join(inputs, *serverInput)
		if cfg.Server, err = UnpackServer(cfg.Archive, "", t.TempDir()); err != nil {
			t.Fatal(err)
		}
	}
	deadline, ok := t.Deadline()
	if !ok {
		t.Fatal("the test has no deadline: run it with -test.timeout, as Bazel does")
	}
	ctx, cancel := context.WithDeadline(t.Context(), deadline.Add(-collect/3))
	defer cancel()

	rec := &Record{Result: Result{Args: os.Args[1:], Commit: os.Getenv("GITHUB_SHA"), Replica: Replica{Image: image}}}
	r := &rec.Result
	r.Fault, r.Excluded = carried(t)
	giveUp := GiveUp(cfg.Arrangement, cfg.Standing)
	switch end := deadline.Add(-collect); {
	case !*full:
		giveUp = min(giveUp, time.Until(end))
	case !slices.ContainsFunc(r.Excluded, func(e Excluded) bool { return e.Patch == runPatches[0].path }):
		t.Fatalf("a measured run needs the time limits of %s: run it at a commit that carries it", runPatches[0].path)
	case end.Before(cfg.Ends):
		cfg.Ends = end
	}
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
	ended, failed := docker.ContainerWait(ctx, replica.GetContainerID(), container.WaitConditionNotRunning)
	select {
	case <-ended:
	case err := <-failed:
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
