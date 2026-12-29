// Command pace stages a past day of the notification log, and runs the replica that owns every
// slice reading it (fanouttest's harness), which the pace test (fanouttest/pace) starts in a
// container bounded to 2 CPUs and 8 GiB. `pace run` replays a span of the day into a rig of its
// own and runs the replica inside its own process: a check of the harness where no Docker runs,
// whose record holds no bound and so is never a pass.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"runtime"
	"syscall"
	"time"

	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest/pace"
)

func main() {
	if len(os.Args) < 2 {
		fmt.Fprintln(os.Stderr, "usage: pace stage|run|replica [flags]")
		os.Exit(2)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	var code int
	switch os.Args[1] {
	case "stage":
		code = stage(os.Args[2:], os.Stdout, os.Stderr)
	case "run":
		code = run(ctx, os.Args[2:], os.Stdout, os.Stderr)
	case "replica":
		code = replica(ctx, os.Args[2:], os.Stderr)
	default:
		fmt.Fprintf(os.Stderr, "pace: unknown command %q\n", os.Args[1])
		code = 2
	}
	stop()
	os.Exit(code)
}

// run exits 0 once it has written its record, and 1 where it could not measure.
func run(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("pace run", flag.ContinueOnError)
	flags.SetOutput(stderr)
	var server, replay, work, out string
	var until, giveUp time.Duration
	flags.StringVar(&server, "nats-server", "", "the nats-server binary of the hub's build (required)")
	flags.StringVar(&replay, "replay", "", "the staged replay (required)")
	flags.StringVar(&work, "work", "", "the directory of the rig's stores (required)")
	flags.StringVar(&out, "out", "", "the directory of result.json, summary.txt and the rig's logs (required)")
	flags.DurationVar(&until, "until", 0, "load only the day's first span of this length; 0 loads the whole day")
	flags.DurationVar(&giveUp, "give-up", 0, "end the slices this long after they start; 0 is the time the loaded messages take at 290 a second, and a minute")
	if err := flags.Parse(args); err != nil {
		return 2
	}
	if server == "" || replay == "" || work == "" || out == "" {
		fmt.Fprintln(stderr, "pace run: -nats-server, -replay, -work and -out are required")
		return 2
	}
	fail := func(err error) int {
		fmt.Fprintf(stderr, "pace run: %v\n", err)
		return 1
	}
	if err := os.MkdirAll(out, 0o755); err != nil {
		return fail(err)
	}
	r := pace.Result{Mode: pace.DayMode, Args: args}
	d, err := pace.StartDay(ctx, server, work, replay, until, &r)
	stopDay := func() {
		if d != nil {
			if err := d.Stop(out); err != nil {
				fmt.Fprintf(stderr, "pace run: stop the rig: %v\n", err)
			}
			d = nil
		}
	}
	defer stopDay()
	if err != nil {
		return fail(err)
	}
	d.Plan.GiveUp = d.Pace
	if giveUp > 0 {
		d.Plan.GiveUp = giveUp
	}
	fmt.Fprintf(stderr, "pace run: loaded %d messages and %d list entries in %.1f s; the replica runs, giving up after %s\n", r.Load.Messages, r.Load.Lists, r.Load.Seconds, d.Plan.GiveUp)
	if r.Run, err = fanouttest.RunReplica(ctx, d.Plan); err != nil {
		return fail(err)
	}
	stopDay()
	r.Judged = fanouttest.Judge(r.Windows, r.Run)
	// The record keeps the failures; with no bound read, it is never a pass.
	_ = r.Settle([]string{"replica"})
	summary, err := pace.Write(r, out)
	fmt.Fprint(stdout, summary)
	if err != nil {
		return fail(err)
	}
	return 0
}

func stage(args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("pace stage", flag.ContinueOnError)
	flags.SetOutput(stderr)
	var in fanouttest.StageInputs
	var from, to, out string
	flags.StringVar(&in.Stream, "stream", "", "the stream copy's directory (required)")
	flags.StringVar(&in.Prepared, "prepared", "", "the prepared files' directory (required)")
	flags.StringVar(&in.Logs, "logs", "", "the log read's directory, which holds lifetime-*.jsonl (required)")
	flags.StringVar(&in.Monitoring, "monitoring", "", "the gauge and entries reads' directory (required)")
	flags.StringVar(&from, "from", "2026-12-23T00:00:00Z", "the start of the day, RFC 3339")
	flags.StringVar(&to, "to", "2026-12-24T00:00:00Z", "the end of the day, RFC 3339, not included")
	flags.StringVar(&out, "out", "", "the replay file to write (required)")
	if err := flags.Parse(args); err != nil {
		return 2
	}
	var err error
	if in.From, err = time.Parse(time.RFC3339, from); err == nil {
		in.To, err = time.Parse(time.RFC3339, to)
	}
	if err != nil || in.Stream == "" || in.Prepared == "" || in.Logs == "" || in.Monitoring == "" || out == "" || !in.From.Before(in.To) {
		fmt.Fprintln(stderr, "pace stage: -stream, -prepared, -logs, -monitoring and -out are required, and -from must be an RFC 3339 time before -to")
		return 2
	}
	file, err := os.Create(out)
	if err != nil {
		fmt.Fprintf(stderr, "pace stage: %v\n", err)
		return 1
	}
	began := time.Now()
	report, err := fanouttest.Stage(in, file)
	if closeErr := file.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		fmt.Fprintf(stderr, "pace stage: %v\n", err)
		_ = os.Remove(out)
		return 1
	}
	encoder := json.NewEncoder(stdout)
	encoder.SetIndent("", "  ")
	if err := encoder.Encode(report); err != nil {
		fmt.Fprintf(stderr, "pace stage: %v\n", err)
		return 1
	}
	fmt.Fprintf(stderr, "pace stage: %d messages of log [%d, %d), %d sessions (%d listed), %d list entries, %d copies (%d of the topics' union) in %s\n",
		report.Messages, report.LogFirstSeq, report.LogEndSeq, report.Sessions, report.SessionsListed, report.Lists, report.Copies, report.CopiesUnion, time.Since(began).Round(time.Millisecond))
	return 0
}

func writeJSON(path string, v any) error {
	data, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, append(data, '\n'), 0o644)
}

// replica runs its plan and writes what it did to -out, and the bound it ran under to -limits:
// its own cgroup read before and after the run, its GOMAXPROCS and the cores it may use. It writes
// the bound also when the run fails.
func replica(ctx context.Context, args []string, stderr io.Writer) int {
	flags := flag.NewFlagSet("pace replica", flag.ContinueOnError)
	flags.SetOutput(stderr)
	var plan, out, limitsOut string
	flags.StringVar(&plan, "plan", "", "the replica's configuration (required)")
	flags.StringVar(&out, "out", "", "where the replica writes what it did (required)")
	flags.StringVar(&limitsOut, "limits", "", "where the replica writes the bound it ran under (required)")
	if err := flags.Parse(args); err != nil || plan == "" || out == "" || limitsOut == "" {
		fmt.Fprintln(stderr, "pace replica: -plan, -out and -limits are required")
		return 2
	}
	fail := func(err error) int {
		fmt.Fprintf(stderr, "pace replica: %v\n", err)
		return 1
	}
	data, err := os.ReadFile(plan)
	if err != nil {
		return fail(err)
	}
	var cfg fanouttest.ReplicaConfig
	if err := json.Unmarshal(data, &cfg); err != nil {
		return fail(err)
	}
	const cgroup, status = "/sys/fs/cgroup", "/proc/self/status"
	limits := pace.Limits{GOMAXPROCS: runtime.GOMAXPROCS(0), Cores: map[string]string{}}
	before, err := pace.ReadCgroup(cgroup)
	if err != nil {
		return fail(err)
	}
	limits.Before = &before
	if limits.Cores["replica"], err = pace.AllowedCores(status); err != nil {
		return fail(err)
	}
	fmt.Fprintf(stderr, "pace replica: cpu.max %s, memory.max %s, GOMAXPROCS %d, cores %s\n", before.CPUMax, before.MemoryMax, limits.GOMAXPROCS, limits.Cores["replica"])
	run, runErr := fanouttest.RunReplica(ctx, cfg)
	after, err := pace.ReadCgroup(cgroup)
	if err != nil {
		return fail(err)
	}
	limits.After = &after
	if err := writeJSON(limitsOut, limits); err != nil {
		return fail(err)
	}
	if runErr != nil {
		return fail(runErr)
	}
	if err := writeJSON(out, run); err != nil {
		return fail(err)
	}
	return 0
}
