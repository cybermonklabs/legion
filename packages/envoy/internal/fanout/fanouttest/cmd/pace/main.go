// Command pace stages a past day of the notification log, and runs the replica that owns every
// slice reading it (fanouttest's harness), which the pace test (fanouttest/pace) starts in a
// container bounded to 2 CPUs and 8 GiB. `pace run` does the same where neither Bazel nor Docker runs:
// it takes its servers, three or with -log-members six, from the `pace server` beside each, which can be on
// other machines, and gives the replica's plan to a `pace replica -shared` that waits in a bounded container
// beside its own. Without these it runs both itself, and the record then holds no bound and gives no result.
// `pace play` starts neither servers nor a replica: it plays a window into the log of servers that run already,
// with the real fan-out beside them, and judges the copies. It signs in there as Envoy's other programs do, by
// what the environment names (bus.Dial), so no secret is in its arguments.
// `pace judge` judges a run's or a play's record again by this build's rules.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"os"
	"os/signal"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest/pace"
	"github.com/sjawhar/envoy/internal/fanout/records"
)

func main() {
	if len(os.Args) < 2 {
		fmt.Fprintln(os.Stderr, "usage: pace stage|run|play|server|replica|judge [flags]")
		os.Exit(2)
	}
	ctx, stop := untilSignal(context.Background())
	defer stop()
	var code int
	switch os.Args[1] {
	case "stage":
		code = stage(os.Args[2:], os.Stdout, os.Stderr)
	case "run":
		code = run(ctx, os.Args[2:], os.Stdout, os.Stderr)
	case "play":
		code = play(ctx, os.Args[2:], os.Stdout, os.Stderr)
	case "server":
		code = server(ctx, os.Args[2:], os.Stderr)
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

const controlLoad = "busiest-2m"

func untilSignal(ctx context.Context) (context.Context, func()) {
	ctx, end := context.WithCancelCause(ctx)
	signals := make(chan os.Signal, 1)
	signal.Notify(signals, os.Interrupt, syscall.SIGTERM)
	go func() {
		select {
		case got := <-signals:
			signal.Stop(signals)
			end(pace.Signal{Name: got.String(), At: time.Now()})
		case <-ctx.Done():
		}
	}()
	return ctx, func() { signal.Stop(signals); end(nil) }
}

func run(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("pace run", flag.ContinueOnError)
	flags.SetOutput(stderr)
	var cfg pace.Config
	var result pace.Result
	var log fanouttest.RigConfig
	var name, members, archiveSum, logMembers, logSum, slow, ends, shared string
	var judgeQuiet bool
	var short time.Duration
	flags.StringVar(&members, "members", "", "the addresses of the three \"pace server\" that run the servers, with a comma between them; each wants to hear the word in "+wordVariable+"; without them this process runs the servers")
	flags.StringVar(&cfg.Server, "nats-server", "", "without -members, the nats-server binary to run (this or -server-archive is required)")
	flags.StringVar(&cfg.Archive, "server-archive", "", "without -members, the release archive that holds the nats-server to run")
	flags.StringVar(&archiveSum, "server-sha256", "", "the sha256 of -server-archive, which it needs")
	flags.StringVar(&cfg.Commit, "server-commit", "", "the start of the source commit that the server must report")
	flags.BoolVar(&cfg.Lacks.LeaderWait, "without-leader-wait", false, "allow a build of the servers that hold the mailboxes whose leaders do not wait between two entries of a stream; it is recorded, and a build that does wait is then refused")
	flags.BoolVar(&cfg.Lacks.NewestNumbers, "without-newest-numbers", false, "record that the build of those servers keeps no newest number of a subject in memory, so that a write to a session that was quiet reads an old block; nothing checks this")
	flags.Func("store-limit", "how much each of those servers may store, as a whole number of GiB such as 300GiB (1024GiB unless it is set); the log's own servers keep 1024GiB", func(text string) error {
		number, _ := strings.CutSuffix(text, "GiB")
		limit, err := strconv.ParseInt(number, 10, 32)
		if number == text || err != nil {
			return errors.New("want a whole number of GiB, such as 300GiB")
		}
		const least = pace.MailboxMaxBytes + fanouttest.FanoutMaxBytes
		if cfg.StoreLimit = limit << 30; cfg.StoreLimit < least {
			return fmt.Errorf("want at least %dGiB, for the %d bytes of the mailboxes and of fan-out's bucket", (least+1<<30-1)>>30, least)
		}
		return nil
	})
	flags.StringVar(&logMembers, "log-members", "", "as -members, for three more servers that hold the log alone; those of -members then hold the mailboxes and fan-out's bucket. Without this, -log-nats-server and -log-server-archive one set of three servers holds everything")
	flags.StringVar(&log.Server, "log-nats-server", "", "without members, the nats-server binary to run as the log's own three servers")
	flags.StringVar(&log.Archive.Path, "log-server-archive", "", "without members, the release archive that holds it")
	flags.StringVar(&logSum, "log-server-sha256", "", "the sha256 of -log-server-archive, which it needs")
	flags.StringVar(&cfg.LogCommit, "log-server-commit", "", "the start of the source commit that the log's own servers must report")
	flags.StringVar(&cfg.Replay, "replay", "", "the staged replay (required)")
	flags.StringVar(&cfg.Dir, "work", "", "without -members, a new directory for the servers' files (required)")
	flags.DurationVar(&cfg.Steady.P99, "steady-p99", 0, "start no server before one whole window in which 99% of the synced writes of 4 KiB took at most this on each server's disk; without it the servers start at once")
	flags.IntVar(&cfg.Steady.PerSecond, "steady-rate", 300, "how many such writes a second each disk gets")
	flags.DurationVar(&cfg.Steady.Clocks, "steady-clocks", 20*time.Millisecond, "how far the clocks of two machines can differ after such a window, and just before the first message")
	flags.DurationVar(&cfg.Steady.Window, "steady-window", time.Minute, "how long such a window is")
	flags.DurationVar(&cfg.Steady.Median, "steady-median", 0, "and half of them at most this; 0 leaves that out")
	flags.StringVar(&slow, "slow", "", "the servers among n1 to n3, with a comma between them, whose synced writes are made to wait before they start, from the end of the filling until the disks were timed once more after the window; it needs -slow-by and -steady-p99")
	flags.DurationVar(&cfg.Slow.By, "slow-by", 0, "how long each of these writes waits; half of the timed writes on such a server's disk must take at least this before the first message, or nothing is played")
	flags.DurationVar(&cfg.Steady.Within, "steady-within", 20*time.Minute, "how long to wait for such a window; without one nothing is played, and the exit code is 3")
	flags.StringVar(&cfg.Out, "out", "", "the directory of the record, result.json, summary.txt, the tables of the times and the rig's logs (required)")
	flags.StringVar(&name, "arrangement", fanouttest.Smoke, "the load to run, by its name in fanouttest.Arrangements")
	flags.StringVar(&cfg.Lead, "lead", "", "the server, n1 to n3, that gets the lead of the log, the mailboxes and fan-out's bucket before anything is written; nothing is played where it lacks one, and a play in which one moved gives no result; without it the leads stay where the servers put them. The lead of a log with its own servers stays where they put it")
	flags.DurationVar(&cfg.Standing, "standing-within", pace.StandingWithin, "how long the replica may take to its start: its take of the slices, of the rows and of the lists in force")
	flags.StringVar(&cfg.Mailboxes, "mailboxes", pace.EmptyMailboxes, "what the stores hold before the load: "+pace.EmptyMailboxes+", or "+pace.FilledMailboxes+" for old mail and a row for each session, on disk and out of the servers' machines' file caches")
	flags.IntVar(&cfg.QuietOpen, "quiet-open", 1, "how many copies to quiet sessions the replica writes at a time")
	flags.BoolVar(&judgeQuiet, "judge-quiet", false, "hold the copies to quiet sessions to the same 2 seconds")
	flags.BoolVar(&cfg.Repeated, "repeated", false, "this run repeats a window whose run before ended as \"once more\"")
	flags.BoolVar(&cfg.Control, "control", false, "this is the control run: it has no bar, and shows by its quiet copies' answers and by the blocks read that they find their sessions' newest copies in old blocks; it needs -arrangement="+controlLoad+", -mailboxes="+pace.FilledMailboxes+" and -judge-quiet")
	flags.DurationVar(&short, "short-play", 0, "play only this much of the window and of the time before it: no trial and no run, and never a pass")
	flags.StringVar(&ends, "job-ends", "", "the earliest time, RFC 3339, at which the run may be ended (required for a measured load); no load starts that could last longer")
	flags.StringVar(&shared, "shared", "", "the directory of the \"pace replica -shared\" that waits in a container beside this one; without it the replica runs in this process")
	flags.StringVar(&result.Commit, "commit", "", "the commit that this program was built from, for the record")
	flags.StringVar(&result.Node, "node", "", "the name of this machine, for the record")
	flags.StringVar(&result.MachineType, "machine-type", "", "the type of this machine, for the record")
	flags.Func("disk-writes", "a figure of writes a second to stand beside the busiest second of each server's disk, as <number>:<name>; may be given several times", func(text string) error {
		number, name, _ := strings.Cut(text, ":")
		limit := pace.DiskWrites{Name: name}
		var err error
		if limit.PerSecond, err = strconv.Atoi(number); err != nil || limit.PerSecond <= 0 || name == "" {
			return fmt.Errorf("want <number above 0>:<name>")
		}
		result.DiskWrites = append(result.DiskWrites, limit)
		return nil
	})
	flags.Float64Var(&result.ServerCores, "server-cores", 0, "how many cores each server may use, for the summary")
	flags.Float64Var(&result.ServerCoresHigh, "server-cores-high", 0, "how many of -server-cores a server must take in one second for the summary to point it out")
	if err := flags.Parse(args); err != nil {
		return 2
	}
	refuse := func(format string, args ...any) int {
		fmt.Fprintf(stderr, "pace run: "+format+"\n", args...)
		return 2
	}
	ofLog := logMembers+log.Server+log.Archive.Path != ""
	switch {
	case flags.NArg() > 0:
		return refuse("%q is no argument of it", flags.Arg(0))
	case cfg.Replay == "" || cfg.Out == "":
		return refuse("-replay and -out are required")
	case members != "" && cfg.Server+cfg.Archive+archiveSum+cfg.Dir != "":
		return refuse("-members run their own servers, so -nats-server, -server-archive, -server-sha256 and -work do not go with them")
	case members != "" && os.Getenv(wordVariable) == "":
		return refuse("%s is empty: -members want to hear their word", wordVariable)
	case members == "" && cfg.Dir == "":
		return refuse("-work is required without -members")
	case members == "" && (cfg.Server == "") == (cfg.Archive == ""):
		return refuse("one of -nats-server and -server-archive is required without -members")
	case (cfg.Archive == "") != (archiveSum == ""):
		return refuse("-server-archive and -server-sha256 go together")
	case ofLog && (members == "") != (logMembers == ""):
		return refuse("-members and -log-members go together: this process runs both sets of servers or none")
	case logMembers != "" && log.Server+log.Archive.Path+logSum != "":
		return refuse("-log-members run their own servers, so -log-nats-server, -log-server-archive and -log-server-sha256 do not go with them")
	case log.Server != "" && log.Archive.Path != "":
		return refuse("only one of -log-nats-server and -log-server-archive names the log's servers")
	case (log.Archive.Path == "") != (logSum == ""):
		return refuse("-log-server-archive and -log-server-sha256 go together")
	case !ofLog && cfg.LogCommit != "":
		return refuse("-log-server-commit is of the log's own servers, and none are named")
	case (result.ServerCores == 0) != (result.ServerCoresHigh == 0):
		return refuse("-server-cores and -server-cores-high go together")
	case cfg.Lead != "" && !slices.Contains([]string{"n1", "n2", "n3"}, cfg.Lead):
		return refuse("-lead names the server %q, want n1, n2 or n3", cfg.Lead)
	case cfg.QuietOpen < 1:
		return refuse("-quiet-open is %d, want at least 1", cfg.QuietOpen)
	case cfg.Standing <= 0:
		return refuse("-standing-within is %s, want a time above 0", cfg.Standing)
	case cfg.Control && (name != controlLoad || cfg.Mailboxes != pace.FilledMailboxes || !judgeQuiet || cfg.Repeated):
		return refuse("-control needs -arrangement=%s, -mailboxes=%s and -judge-quiet, and does not go with -repeated", controlLoad, pace.FilledMailboxes)
	case ends == "" && name != fanouttest.Smoke:
		return refuse("-job-ends is required for the measured load %s", name)
	}
	if cfg.Mailboxes == pace.FilledMailboxes {
		fill := fanouttest.DefaultFill
		cfg.Fill = &fill
	}
	var err error
	if cfg.Arrangement, err = pace.Arrange(name, judgeQuiet, short); err != nil {
		return refuse("%v", err)
	}
	if cfg.Steady.Clocks <= 0 {
		return refuse("-steady-clocks is %s, want a time above 0", cfg.Steady.Clocks)
	}
	if slow != "" {
		cfg.Slow.Servers = strings.Split(slow, ",")
	}
	for i, server := range cfg.Slow.Servers {
		if !slices.Contains([]string{"n1", "n2", "n3"}, server) || slices.Contains(cfg.Slow.Servers[:i], server) {
			return refuse("-slow names %q, want some of n1, n2 and n3, each once", slow)
		}
	}
	if given := slow != ""; given != (cfg.Slow.By > 0) || given && cfg.Steady.P99 == 0 {
		return refuse("-slow, a time above 0 for -slow-by and -steady-p99 go together")
	}
	if cfg.Steady.P99 != 0 || cfg.Steady.Median != 0 {
		if _, err := cfg.Steady.Writers(); err != nil {
			return refuse("-steady-p99, -steady-median, -steady-rate, -steady-clocks, -steady-window and -steady-within: %v", err)
		}
	}
	if members != "" {
		if cfg.Members, cfg.Word = strings.Split(members, ","), os.Getenv(wordVariable); len(cfg.Members) != 3 {
			return refuse("-members names %d addresses, want 3", len(cfg.Members))
		}
	}
	if ofLog {
		cfg.Log = &log
		if log.Dir = cfg.Dir; logMembers != "" {
			if log.Members, log.Word = strings.Split(logMembers, ","), cfg.Word; len(log.Members) != 3 {
				return refuse("-log-members names %d addresses, want 3", len(log.Members))
			}
			if i := slices.IndexFunc(log.Members, func(at string) bool { return slices.Contains(cfg.Members, at) }); i >= 0 {
				return refuse("%s is in both -members and -log-members", log.Members[i])
			}
		}
	}
	if ends != "" {
		if cfg.Ends, err = time.Parse(time.RFC3339, ends); err != nil {
			return refuse("-job-ends: %v", err)
		}
		var stop context.CancelFunc
		ctx, stop = context.WithDeadline(ctx, cfg.Ends)
		defer stop()
	}
	fail := func(err error) int {
		fmt.Fprintf(stderr, "pace run: %v\n", err)
		return 1
	}
	if err := os.MkdirAll(cfg.Out, 0o755); err != nil {
		return fail(err)
	}
	for _, from := range []struct {
		archive, sum string
		into         *string
	}{{cfg.Archive, archiveSum, &cfg.Server}, {log.Archive.Path, logSum, &log.Server}} {
		if from.archive == "" {
			continue
		}
		unpacked, err := os.MkdirTemp("", "pace-server")
		if err != nil {
			return fail(err)
		}
		defer os.RemoveAll(unpacked)
		if *from.into, err = pace.UnpackServer(from.archive, from.sum, unpacked); err != nil {
			return fail(err)
		}
	}
	program, err := os.Executable()
	if err != nil {
		return fail(err)
	}
	if result.Program, err = fanouttest.HashFile(program); err != nil {
		return fail(err)
	}
	result.Args = args
	giveUp := pace.GiveUp(cfg.Arrangement, cfg.Standing)
	result.Replica.GiveUpSeconds = giveUp.Seconds()
	rec := &pace.Record{Result: result}
	start := pace.StartReplica(inProcess)
	if shared != "" {
		start = pace.Neighbour{Dir: shared, Out: cfg.Out, Result: &rec.Result}.Start
	}
	pace.Measure(ctx, cfg, giveUp, start, rec)
	if err := rec.Write(cfg.Out); err != nil {
		return fail(err)
	}
	if clocks := rec.Clocks(); clocks != "" {
		fmt.Fprintln(stdout, clocks)
	}
	summary, err := rec.Judge(processes, cfg.Out)
	fmt.Fprint(stdout, summary)
	if err != nil {
		code := fail(err)
		if rec.Result.NotPlayed {
			code = notPlayed
		}
		return code
	}
	return 0
}

func play(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("pace play", flag.ContinueOnError)
	flags.SetOutput(stderr)
	cfg := pace.PlayConfig{Lists: records.Decoder{}}
	result := pace.Result{Args: args}
	var servers, logServers, name, ends string
	var given []string
	var short time.Duration
	var judgeQuiet bool
	addresses := func(into *string) func(string) error {
		return func(value string) error {
			*into, given = value, append(given, value)
			return nil
		}
	}
	flags.Func("servers", "the addresses of the servers that hold the mailboxes, and the log too without -log-servers, with a comma between them (required)", addresses(&servers))
	flags.Func("log-servers", "the addresses of the log's own servers, where it has some", addresses(&logServers))
	flags.StringVar(&cfg.Replay, "replay", "", "the staged replay (required)")
	flags.StringVar(&cfg.Out, "out", "", "the directory of the record, result.json, summary.txt and the tables of the times (required)")
	flags.StringVar(&name, "arrangement", "", "the load to play, by its name in fanouttest.Arrangements (required)")
	flags.StringVar(&ends, "job-ends", "", "the earliest time, RFC 3339, at which the play may be ended (required); no load starts that could last longer")
	flags.BoolVar(&judgeQuiet, "judge-quiet", false, "hold the copies to quiet sessions to the same 2 seconds")
	flags.DurationVar(&short, "short-play", 0, "play only this much of the window and of the time before it: never a pass")
	flags.StringVar(&result.Commit, "commit", "", "the commit that this program was built from, for the record")
	if err := flags.Parse(args); err != nil {
		return 2
	}
	refuse := func(format string, args ...any) int {
		fmt.Fprintf(stderr, "pace play: "+format+"\n", args...)
		return 2
	}
	switch {
	case flags.NArg() > 0:
		return refuse("%q is no argument of it", flags.Arg(0))
	case servers == "" || cfg.Replay == "" || cfg.Out == "" || name == "" || ends == "":
		return refuse("-servers, -replay, -out, -arrangement and -job-ends are required")
	case strings.Contains(strings.Join(given, ","), "@"):
		return refuse("an address in -servers or -log-servers holds a login: name its file in the environment")
	}
	var err error
	if cfg.Arrangement, err = pace.Arrange(name, judgeQuiet, short); err != nil {
		return refuse("%v", err)
	}
	if err := pace.RequirePlayable(cfg.Arrangement); err != nil {
		return refuse("-arrangement=%v", err)
	}
	if cfg.Ends, err = time.Parse(time.RFC3339, ends); err != nil {
		return refuse("-job-ends: %v", err)
	}
	ctx, stop := context.WithDeadline(ctx, cfg.Ends)
	defer stop()
	fail := func(err error) int {
		fmt.Fprintf(stderr, "pace play: %v\n", err)
		return 1
	}
	if err := os.MkdirAll(cfg.Out, 0o755); err != nil {
		return fail(err)
	}
	for _, at := range []struct {
		servers string
		into    **nats.Conn
	}{{servers, &cfg.Mailboxes}, {logServers, &cfg.Log}} {
		if at.servers == "" {
			cfg.Log = cfg.Mailboxes
			continue
		}
		conn, err := bus.DialContext(ctx, "fanout-pace play", strings.Split(at.servers, ","), os.LookupEnv, bus.WithRemoteNATSAuthorization(true))
		if err != nil {
			return fail(fmt.Errorf("sign in at the servers: %w", err))
		}
		defer conn.Close()
		*at.into = conn
	}
	rec := &pace.Record{Result: result}
	pace.Play(ctx, cfg, rec)
	if err := rec.Write(cfg.Out); err != nil {
		return fail(err)
	}
	code := judged(rec, cfg.Out, stdout, fail)
	if code != 0 && rec.Result.NotPlayed {
		return notPlayed
	}
	return code
}

func judged(rec *pace.Record, out string, stdout io.Writer, fail func(error) int) int {
	summary, err := rec.Judge(processes, out)
	fmt.Fprint(stdout, summary)
	if err != nil {
		return fail(err)
	}
	return 0
}

const notPlayed = 3

const wordVariable = "PACE_WORD"

func server(ctx context.Context, args []string, stderr io.Writer) int {
	flags := flag.NewFlagSet("pace server", flag.ContinueOnError)
	flags.SetOutput(stderr)
	cfg := fanouttest.MemberConfig{Word: os.Getenv(wordVariable)}
	var listen, archive, archiveSum string
	var idle time.Duration
	flags.StringVar(&listen, "listen", "", "the address and port at which runs ask it, of which the address is also the server's (required)")
	flags.StringVar(&cfg.Dir, "dir", "", "the directory of the servers' configurations, logs and stores, on the disk that is measured (required)")
	flags.StringVar(&cfg.Server, "nats-server", "", "the nats-server binary to run (this or -server-archive is required)")
	flags.StringVar(&archive, "server-archive", "", "the release archive that holds the nats-server to run")
	flags.StringVar(&archiveSum, "server-sha256", "", "the sha256 of -server-archive, which it needs")
	flags.StringVar(&cfg.Node, "node", "", "the name of this machine, for the record")
	flags.StringVar(&cfg.MachineType, "machine-type", "", "the type of this machine, for the record")
	flags.DurationVar(&idle, "idle", 5*time.Minute, "how long after the last time that a run asked for anything it stops its server and ends")
	if err := flags.Parse(args); err != nil {
		return 2
	}
	host, _, err := net.SplitHostPort(listen)
	if err != nil || host == "" || cfg.Dir == "" || cfg.Word == "" || idle <= 0 || flags.NArg() > 0 ||
		(cfg.Server == "") == (archive == "") || (archive == "") != (archiveSum == "") {
		fmt.Fprintf(stderr, "pace server: -listen=<address>:<port>, -dir, a time above 0 for -idle, a word in %s, and either -nats-server or both -server-archive and -server-sha256 are required\n", wordVariable)
		return 2
	}
	cfg.Host = host
	fail := func(err error) int {
		fmt.Fprintf(stderr, "pace server: %v\n", err)
		return 1
	}
	if archive != "" {
		unpacked, err := os.MkdirTemp("", "pace-server")
		if err != nil {
			return fail(err)
		}
		defer os.RemoveAll(unpacked)
		if cfg.Archive, err = fanouttest.HashFile(archive); err != nil {
			return fail(err)
		}
		if cfg.Server, err = pace.UnpackServer(archive, archiveSum, unpacked); err != nil {
			return fail(err)
		}
	}
	if err := fanouttest.ServeMember(ctx, listen, cfg, idle, stderr); err != nil {
		return fail(err)
	}
	return 0
}

func inProcess(ctx context.Context, plan fanouttest.ReplicaConfig) (func() (fanouttest.ReplicaRun, error), error) {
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
}

var processes = []string{"replica", "nats n1", "nats n2", "nats n3"}

func judge(args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("pace judge", flag.ContinueOnError)
	flags.SetOutput(stderr)
	var record, replay, out, hosts, stop string
	flags.StringVar(&record, "record", "", "the record.json.gz of a run or a play (required)")
	flags.StringVar(&hosts, "driver-record", "", "the directories of the load driver's record of a play, one for each of its shares, with a comma between them, by which the sessions' rights, and what reached their hosts and when, are judged; the driver has to have run on the machine of the play, and to have ended")
	flags.StringVar(&stop, "server-stop", "", "a server that was stopped during the load and started again, as <name>,<when it was stopped>,<when it was back>, both RFC 3339: the result then tells how many copies were late after it")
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
	if err := rec.FindLists(records.Decoder{}); err != nil {
		return fail(err)
	}
	if hosts != "" {
		if err := rec.ReadHosts(strings.Split(hosts, ",")); err != nil {
			return fail(err)
		}
	}
	if stop != "" {
		if err := rec.NoteStop(stop); err != nil {
			return fail(err)
		}
	}
	if err := os.MkdirAll(out, 0o755); err != nil {
		return fail(err)
	}
	return judged(rec, out, stdout, fail)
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
	var shared, plan, out, limitsOut string
	flags.StringVar(&shared, "shared", "", "wait in this directory for the plan of a run beside this container, and write everything there; without it the other three are required")
	flags.StringVar(&plan, "plan", "", "the replica's configuration")
	flags.StringVar(&out, "out", "", "where the replica writes what it did")
	flags.StringVar(&limitsOut, "limits", "", "where the replica writes the bound it ran under")
	if err := flags.Parse(args); err != nil {
		return 2
	}
	if given := plan != "" && out != "" && limitsOut != ""; given == (shared != "") || !given && plan+out+limitsOut != "" {
		fmt.Fprintln(stderr, "pace replica: either -shared, or -plan, -out and -limits")
		return 2
	}
	if shared != "" {
		code, err := pace.ServeBeside(ctx, shared, stderr, runReplica)
		if err != nil {
			fmt.Fprintf(stderr, "pace replica: %v\n", err)
			return 1
		}
		return code
	}
	return runReplica(ctx, plan, out, limitsOut, stderr)
}

func runReplica(ctx context.Context, plan, out, limitsOut string, stderr io.Writer) int {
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
	const cgroup, status, meminfo = fanouttest.Cgroup, "/proc/self/status", "/proc/meminfo"
	limits := pace.Limits{Cores: map[string]string{}, Procs: map[string]fanouttest.Procs{"replica": {GOMAXPROCS: runtime.GOMAXPROCS(0), Visible: runtime.NumCPU()}}}
	before, err := pace.ReadCgroup(cgroup)
	if err != nil {
		return fail(err)
	}
	limits.Before = &before
	program, err := os.Executable()
	if err != nil {
		return fail(err)
	}
	if limits.Program, err = fanouttest.HashFile(program); err != nil {
		return fail(err)
	}
	if limits.Cores["replica"], err = fanouttest.AllowedCores(status); err != nil {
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
	if lacking := pace.JudgeStart(limits, []string{"replica"}); len(lacking) > 0 {
		return fail(fmt.Errorf("not started without its bound: %s", strings.Join(lacking, "; ")))
	}
	stopWatch, err := fanouttest.WatchMachine(ctx, cgroup)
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
