// Command roundtrips measures Postgres round trips before and during Envoy's CI tests.
package main

import (
	"bufio"
	"cmp"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"regexp"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/clock"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

const query = "select 1"
const concurrentWorkers = 4

var pathName = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)

type probePath struct{ name, url string }

type probe struct {
	clock          clock.Clock
	stdout, stderr io.Writer

	idleTrips  int // Divisible by concurrentWorkers for the concurrent pattern.
	mixedTrips int

	// Notifies a test just before and just after the mixed pattern's SQL loop.
	mixedProgress func(ctx context.Context, trips int)
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	p := probe{
		clock: clock.Real(), stdout: os.Stdout, stderr: os.Stderr,
		idleTrips: 1000, mixedTrips: 15000,
	}
	code := p.run(ctx, os.Args[1:])
	stop()
	os.Exit(code)
}

func (p probe) run(ctx context.Context, args []string) int {
	usage := func() int {
		fmt.Fprintln(p.stderr, "usage: roundtrips idle -out <tsv> [-controls] [-kind idle|delayed] <name>=<url>... | roundtrips sample -out <tsv> [-every <duration>] <name>=<url>...")
		return 2
	}
	if len(args) == 0 {
		return usage()
	}
	flags := flag.NewFlagSet("roundtrips", flag.ContinueOnError)
	// Flag errors can quote arguments; only the fixed usage line is safe to print.
	flags.SetOutput(io.Discard)
	out := flags.String("out", "", "append measurements to this TSV file")
	kind, controls, every := "idle", false, 200*time.Millisecond
	switch args[0] {
	case "idle":
		flags.StringVar(&kind, "kind", kind, "label for the idle burst: idle or delayed")
		flags.BoolVar(&controls, "controls", false, "also run the mixed control")
	case "sample":
		flags.DurationVar(&every, "every", every, "interval between samples")
	default:
		return usage()
	}
	if flags.Parse(args[1:]) != nil || *out == "" || flags.NArg() == 0 || every <= 0 || (kind != "idle" && kind != "delayed") {
		return usage()
	}
	paths := make([]probePath, 0, flags.NArg())
	for _, arg := range flags.Args() {
		name, url, ok := strings.Cut(arg, "=")
		if !ok || !pathName.MatchString(name) || url == "" {
			return usage()
		}
		paths = append(paths, probePath{name, url})
	}

	file, err := os.OpenFile(*out, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0644)
	if err != nil {
		fmt.Fprintln(p.stderr, "pg roundtrips: cannot open output file")
		return 1
	}
	outRows := bufio.NewWriter(file)
	var failed bool
	if args[0] == "idle" {
		failed, err = p.idle(ctx, outRows, paths, kind, controls)
	} else {
		err = p.sample(ctx, outRows, paths, every)
	}
	flushErr, closeErr := outRows.Flush(), file.Close()
	if err != nil || flushErr != nil || closeErr != nil {
		fmt.Fprintln(p.stderr, "pg roundtrips: cannot write probe output")
		return 1
	}
	if failed {
		return 1
	}
	return 0
}

type timing struct {
	start   time.Time
	elapsed time.Duration
}

func (t timing) write(w io.Writer, kind, name, pattern string, failed bool) error {
	micros := t.start.UnixMicro()
	sign := ""
	if micros < 0 {
		sign, micros = "-", -micros
	}
	if failed {
		_, err := fmt.Fprintf(w, "%s%d.%06d\t%s\t%s\t%s\tERR\n", sign, micros/1e6, micros%1e6, kind, name, pattern)
		return err
	}
	_, err := fmt.Fprintf(w, "%s%d.%06d\t%s\t%s\t%s\t%d\n", sign, micros/1e6, micros%1e6, kind, name, pattern, t.elapsed.Microseconds())
	return err
}

// cause is written to stderr. Neither driver error text nor server error text is safe to print.
func connectionCause(err error) string {
	var parseErr *pgconn.ParseConfigError
	var serverErr *pgconn.PgError
	switch {
	case errors.As(err, &parseErr):
		return "invalid Postgres connection settings"
	case errors.Is(err, syscall.ECONNREFUSED):
		return "Postgres connection refused"
	case errors.Is(err, context.Canceled):
		return "Postgres connection canceled"
	case pgconn.Timeout(err):
		return "Postgres connection timed out"
	case errors.As(err, &serverErr) && (serverErr.Code == "28P01" || serverErr.Code == "28000"):
		return "Postgres authentication failed"
	case serverErr != nil && serverErr.Code == "3D000":
		return "Postgres database does not exist"
	default:
		return "could not connect to Postgres"
	}
}

func connect(ctx context.Context, url string) (*pgx.Conn, string) {
	conn, err := pgx.Connect(ctx, url)
	if err != nil {
		return nil, connectionCause(err)
	}
	// Prepare without executing so even the first timed exchange only binds and executes
	// the statement. Using the SQL as the name lets both QueryRow and SendBatch find it.
	if _, err := conn.Prepare(ctx, query, query); err != nil {
		_ = conn.Close(ctx)
		return nil, "could not prepare select 1"
	}
	return conn, ""
}

func checkOne(row pgx.Row) string {
	var got int
	if err := row.Scan(&got); err != nil {
		return "select 1 failed"
	}
	if got != 1 {
		return "select 1 did not return 1"
	}
	return ""
}

type failures struct {
	count int
	cause string
}

func (f *failures) add(count int, cause string) {
	f.count += count
	f.cause = cmp.Or(f.cause, cause)
}

type idleResult struct {
	times []timing
	failures
}

func (p probe) idle(ctx context.Context, rows *bufio.Writer, paths []probePath, kind string, controls bool) (bool, error) {
	failed := false
	for _, path := range paths {
		report := func(pattern string, result idleResult) error {
			if result.count != 0 {
				failed = true
				fmt.Fprintf(p.stderr, "pg roundtrips: path=%s: %s\n", path.name, result.cause)
			}
			return p.reportIdle(rows, kind, path.name, pattern, result)
		}
		if err := report("serial", p.serial(ctx, path.url, 1)); err != nil {
			return failed, err
		}
		if err := report("batch", p.batch(ctx, path.url)); err != nil {
			return failed, err
		}
		if err := report("concurrent", p.serial(ctx, path.url, concurrentWorkers)); err != nil {
			return failed, err
		}
		start := p.clock.Now()
		sleep := idleResult{}
		if err := p.clock.Sleep(ctx, time.Second); err != nil {
			sleep.add(1, "sleep canceled")
		} else {
			sleep.times = []timing{{start, p.clock.Now().Sub(start)}}
		}
		if err := report("sleep", sleep); err != nil {
			return failed, err
		}
		if controls {
			if err := report("mixed", p.mixed(ctx, path.url)); err != nil {
				return failed, err
			}
		}
	}
	return failed, nil
}

func (p probe) serial(ctx context.Context, url string, workers int) idleResult {
	var result idleResult
	var conns [concurrentWorkers]*pgx.Conn
	n := 0
	perConn := p.idleTrips / workers
	for range workers {
		conn, cause := connect(ctx, url)
		if cause != "" {
			result.add(perConn, cause)
			continue
		}
		defer conn.Close(ctx)
		conns[n] = conn
		n++
	}
	result.times = make([]timing, n*perConn)
	if n == 0 {
		return result
	}
	var wg sync.WaitGroup
	var errs [concurrentWorkers]failures
	start := make(chan struct{})
	for i, conn := range conns[:n] {
		wg.Go(func() {
			<-start
			times := result.times[i*perConn : (i+1)*perConn]
			for j := range times {
				start := p.clock.Now()
				cause := checkOne(conn.QueryRow(ctx, query))
				times[j] = timing{start, p.clock.Now().Sub(start)}
				if cause != "" {
					errs[i].add(1, cause)
				}
			}
		})
	}
	close(start)
	wg.Wait()
	for _, f := range errs[:n] {
		result.add(f.count, f.cause)
	}
	return result
}

func (p probe) batch(ctx context.Context, url string) idleResult {
	var result idleResult
	conn, cause := connect(ctx, url)
	if cause != "" {
		result.add(p.idleTrips, cause)
		return result
	}
	defer conn.Close(ctx)
	var batch pgx.Batch
	for range p.idleTrips {
		batch.Queue(query)
	}
	start := p.clock.Now()
	answers := conn.SendBatch(ctx, &batch)
	for range p.idleTrips {
		if cause := checkOne(answers.QueryRow()); cause != "" {
			result.add(1, cause)
		}
	}
	if err := answers.Close(); err != nil && result.count == 0 {
		result.add(1, "could not finish the select 1 batch")
	}
	result.times = []timing{{start, p.clock.Now().Sub(start)}}
	return result
}

func (p probe) mixed(ctx context.Context, url string) idleResult {
	conn, cause := connect(ctx, url)
	if cause != "" {
		return idleResult{failures: failures{p.mixedTrips, cause}}
	}
	defer conn.Close(ctx)

	start := p.clock.Now()
	timer := p.clock.NewTimer(5 * time.Second)
	defer timer.Stop()
	trips := make(chan failures, 1)
	go func() {
		var errs failures
		if p.mixedProgress != nil {
			p.mixedProgress(ctx, 0)
		}
		completed := 0
		for ; completed < p.mixedTrips; completed++ {
			if cause := checkOne(conn.QueryRow(ctx, query)); cause != "" {
				errs.add(1, cause)
			}
		}
		if p.mixedProgress != nil {
			p.mixedProgress(ctx, completed)
		}
		trips <- errs
	}()
	select {
	case <-timer.C():
	case <-ctx.Done():
	}
	result := idleResult{failures: <-trips}
	if ctx.Err() != nil {
		result.add(1, "mixed control canceled")
	} else {
		result.times = []timing{{start, p.clock.Now().Sub(start)}}
	}
	return result
}

func percentileIndex(n, pct int) int {
	return (n*pct+99)/100 - 1 // Nearest rank, converted to a zero-based index.
}

func percentiles[T any](samples []T, elapsed func(T) time.Duration) (int64, int64) {
	n := len(samples)
	if n == 0 {
		return 0, 0
	}
	slices.SortFunc(samples, func(a, b T) int { return cmp.Compare(elapsed(a), elapsed(b)) })
	return elapsed(samples[percentileIndex(n, 50)]).Microseconds(),
		elapsed(samples[percentileIndex(n, 90)]).Microseconds()
}

func (p probe) reportIdle(rows *bufio.Writer, kind, name, pattern string, result idleResult) error {
	var total time.Duration
	for _, t := range result.times {
		if err := t.write(rows, kind, name, pattern, false); err != nil {
			return err
		}
		total += t.elapsed
	}
	if err := rows.Flush(); err != nil {
		return err
	}
	n := len(result.times)
	p50, p90 := percentiles(result.times, func(t timing) time.Duration { return t.elapsed })
	_, err := fmt.Fprintf(p.stdout, "pg roundtrips %s: path=%s pattern=%s n=%d total_ms=%.3f p50_us=%d p90_us=%d errors=%d\n", kind, name, pattern, n, float64(total)/float64(time.Millisecond), p50, p90, result.count)
	return err
}

type samplePath struct {
	probePath
	conn      *pgx.Conn
	latencies []time.Duration
	errors    int
}

func (p probe) sample(ctx context.Context, rows *bufio.Writer, paths []probePath, every time.Duration) error {
	states := make([]samplePath, len(paths))
	defer func() {
		for _, state := range states {
			if state.conn != nil {
				_ = state.conn.Close(ctx)
			}
		}
	}()
	for i, path := range paths {
		states[i].probePath = path
		states[i].conn, _ = connect(ctx, path.url)
	}

	timer := p.clock.NewTimer(every)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			for _, state := range states {
				n := len(state.latencies)
				p50, p90 := percentiles(state.latencies, func(d time.Duration) time.Duration { return d })
				if _, err := fmt.Fprintf(p.stdout, "pg roundtrips load: path=%s n=%d p50_us=%d p90_us=%d errors=%d\n", state.name, n, p50, p90, state.errors); err != nil {
					return err
				}
			}
			return nil
		case <-timer.C():
			for i := range states {
				if err := p.sampleOne(ctx, rows, &states[i]); err != nil {
					return err
				}
			}
			if err := rows.Flush(); err != nil {
				return err
			}
			timer.Reset(every)
		}
	}
}

func (p probe) sampleOne(ctx context.Context, rows *bufio.Writer, state *samplePath) error {
	if state.conn == nil {
		start := p.clock.Now()
		conn, cause := connect(ctx, state.url)
		state.conn = conn
		if ctx.Err() != nil {
			return nil
		}
		if cause != "" {
			state.errors++
			return (timing{start: start}).write(rows, "load", state.name, "sample", true)
		}
	}
	start := p.clock.Now()
	cause := checkOne(state.conn.QueryRow(ctx, query))
	t := timing{start, p.clock.Now().Sub(start)}
	if ctx.Err() != nil {
		return nil
	}
	if cause != "" {
		state.errors++
		_ = state.conn.Close(ctx)
		state.conn = nil
	} else {
		state.latencies = append(state.latencies, t.elapsed)
	}
	return t.write(rows, "load", state.name, "sample", cause != "")
}
