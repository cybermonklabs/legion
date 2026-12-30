// Command pace stages a past day of the notification log, and runs the replica that owns every
// slice reading it (fanouttest's harness), which the pace test (fanouttest/pace) starts in a
// container bounded to 2 CPUs and 8 GiB. `pace run` loads one arrangement into a rig of its own and
// runs the replica inside its own process: a check of the harness where no Docker runs, whose record
// holds no bound and so gives no result. `pace judge` judges a run's record again by this build's rules.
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
	"strings"
	"syscall"
	"time"

	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest/pace"
)

func main() {
	if len(os.Args) < 2 {
		fmt.Fprintln(os.Stderr, "usage: pace stage|run|judge|replica [flags]")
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
	case "judge":
		code = judge(os.Args[2:], os.Stdout, os.Stderr)
	case "replica":
		code = replica(ctx, os.Args[2:], os.Stderr)
	default:
		fmt.Fprintf(os.Stderr, "pace: unknown command %q\n", os.Args[1])
		code = 2
	}
	stop()
	os.Exit(code)
}

func run(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("pace run", flag.ContinueOnError)
	flags.SetOutput(stderr)
	var cfg pace.Config
	var name string
	flags.StringVar(&cfg.Server, "nats-server", "", "the nats-server binary to run (required)")
	flags.StringVar(&cfg.Commit, "server-commit", "", "the start of the source commit that the server must report")
	flags.StringVar(&cfg.Replay, "replay", "", "the staged replay (required)")
	flags.StringVar(&cfg.Dir, "work", "", "the directory of the rig's stores (required)")
	flags.StringVar(&cfg.Out, "out", "", "the directory of the record, result.json, summary.txt, the tables of the times and the rig's logs (required)")
	flags.StringVar(&name, "arrangement", fanouttest.Smoke, "the load to run, by its name in fanouttest.Arrangements")
	flags.StringVar(&cfg.Mailboxes, "mailboxes", pace.EmptyMailboxes, "what ENVOY_MAILBOXES holds before the load")
	flags.IntVar(&cfg.QuietOpen, "quiet-open", 1, "how many copies to quiet sessions the replica writes at a time")
	if err := flags.Parse(args); err != nil {
		return 2
	}
	if cfg.Server == "" || cfg.Replay == "" || cfg.Dir == "" || cfg.Out == "" {
		fmt.Fprintln(stderr, "pace run: -nats-server, -replay, -work and -out are required")
		return 2
	}
	var err error
	if cfg.Arrangement, err = fanouttest.ArrangementOf(name); err != nil {
		fmt.Fprintf(stderr, "pace run: %v\n", err)
		return 2
	}
	fail := func(err error) int {
		fmt.Fprintf(stderr, "pace run: %v\n", err)
		return 1
	}
	if err := os.MkdirAll(cfg.Out, 0o755); err != nil {
		return fail(err)
	}
	rec := &pace.Record{Result: pace.Result{Args: args}}
	pace.Measure(ctx, cfg, pace.GiveUp(cfg.Arrangement), func(ctx context.Context, plan fanouttest.ReplicaConfig) (func() (fanouttest.ReplicaRun, error), error) {
		type result struct {
			run fanouttest.ReplicaRun
			err error
		}
		done := make(chan result, 1)
		go func() {
			run, err := fanouttest.RunReplica(ctx, plan)
			done <- result{run, err}
		}()
		return func() (fanouttest.ReplicaRun, error) { r := <-done; return r.run, r.err }, nil
	}, rec)
	if err := rec.Write(cfg.Out); err != nil {
		return fail(err)
	}
	summary, err := rec.Judge(processes, cfg.Out)
	fmt.Fprint(stdout, summary)
	if err != nil {
		return fail(err)
	}
	return 0
}

var processes = []string{"replica", "nats n1", "nats n2", "nats n3"}

func judge(args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("pace judge", flag.ContinueOnError)
	flags.SetOutput(stderr)
	var record, replay, out string
	flags.StringVar(&record, "record", "", "the record.json.gz of a run (required)")
	flags.StringVar(&replay, "replay", "", "the staged replay that the run read (required)")
	flags.StringVar(&out, "out", "", "the directory of the new result.json, summary.txt and tables of the times (required)")
	if err := flags.Parse(args); err != nil || record == "" || replay == "" || out == "" {
		fmt.Fprintln(stderr, "pace judge: -record, -replay and -out are required")
		return 2
	}
	fail := func(err error) int {
		fmt.Fprintf(stderr, "pace judge: %v\n", err)
		return 1
	}
	rec, err := pace.OpenRecord(record, replay)
	if err != nil {
		return fail(err)
	}
	if err := os.MkdirAll(out, 0o755); err != nil {
		return fail(err)
	}
	summary, err := rec.Judge(processes, out)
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
	const cgroup, status, meminfo = "/sys/fs/cgroup", "/proc/self/status", "/proc/meminfo"
	limits := pace.Limits{Cores: map[string]string{}, Procs: map[string]fanouttest.Procs{"replica": {GOMAXPROCS: runtime.GOMAXPROCS(0), Visible: runtime.NumCPU()}}}
	before, err := pace.ReadCgroup(cgroup)
	if err != nil {
		return fail(err)
	}
	limits.Before = &before
	if limits.Cores["replica"], err = pace.AllowedCores(status); err != nil {
		return fail(err)
	}
	swap, err := pace.ReadSwapTotal(meminfo)
	if err != nil {
		return fail(err)
	}
	limits.SwapTotal = &swap
	fmt.Fprintf(stderr, "pace replica: cpu.max %s, memory.max %s, memory.swap.max %q, host swap %d bytes, GOMAXPROCS %d, cores %s\n",
		before.CPUMax, before.MemoryMax, before.MemorySwapMax, swap, limits.Procs["replica"].GOMAXPROCS, limits.Cores["replica"])
	if err := writeJSON(limitsOut, limits); err != nil {
		return fail(err)
	}
	if lacking := pace.JudgeLimits(limits, []string{"replica"}); len(lacking) > 0 {
		return fail(fmt.Errorf("not started without its bound: %s", strings.Join(lacking, "; ")))
	}
	stopWatch, err := fanouttest.WatchMachine(ctx)
	if err != nil {
		return fail(err)
	}
	run, runErr := fanouttest.RunReplica(ctx, cfg)
	use, err := stopWatch()
	if err != nil {
		return fail(err)
	}
	limits.Use = &use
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
	record, err := json.Marshal(run)
	if err != nil {
		return fail(err)
	}
	if err := os.WriteFile(out, record, 0o644); err != nil {
		return fail(err)
	}
	return 0
}
