package main

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testpg"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/jackc/pgx/v5"
)

const testIdleTrips = 48

func TestIdleTimesEachPatternAndPrintsItsLine(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"idle", "delayed"} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			url := testpg.URL(t)
			args := []string{"idle"}
			if kind == "delayed" {
				args = append(args, "-kind", "delayed")
			}
			run := startProbe(t, probe{idleTrips: testIdleTrips}, args, "local="+url)
			at := run.fake.AwaitArmed(t, "idle sleep", 1)[0]
			if want := run.fake.Now().Add(time.Second); !at.Equal(want) {
				t.Fatalf("idle sleep armed for %s, want %s", at, want)
			}
			run.requireRunning(t)
			checkIdleRows(t, run.rows(t), kind, "serial", "batch", "concurrent")
			run.fake.Set(at.Add(time.Microsecond))
			out := run.finish(t)
			checkIdleRows(t, run.rows(t), kind, "serial", "batch", "concurrent", "sleep")
			checkIdleSummary(t, out, kind, "serial", "batch", "concurrent", "sleep")
		})
	}
}

func TestControlsTimeTheMixedPatternToItsLaterEnd(t *testing.T) {
	t.Parallel()
	const mixedTrips = 200
	for _, timerFirst := range []bool{true, false} {
		name := "trips-first"
		if timerFirst {
			name = "timer-first"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			url := testpg.URL(t)
			started, release := make(chan struct{}), make(chan struct{})
			tripsEnded := make(chan int, 1)
			progress := func(ctx context.Context, trips int) {
				if trips == 0 {
					close(started)
					select {
					case <-release:
					case <-ctx.Done():
					}
				} else {
					tripsEnded <- trips
				}
			}
			p := probe{idleTrips: testIdleTrips, mixedTrips: mixedTrips, mixedProgress: progress}
			run := startProbe(t, p, []string{"idle", "-controls"}, "local="+url)
			at := run.fake.AwaitArmed(t, "idle sleep", 1)[0]
			run.fake.Set(at.Add(time.Microsecond))
			mixedEnd := run.fake.AwaitArmed(t, "mixed sleep", 1)[0]
			if want := run.fake.Now().Add(5 * time.Second); !mixedEnd.Equal(want) {
				t.Fatalf("mixed sleep armed for %s, want %s", mixedEnd, want)
			}
			testwait.Receive(t, "mixed SQL loop ready", started)
			advanceSleep := func() { run.fake.Set(mixedEnd.Add(time.Microsecond)) }
			finishTrips := func() {
				t.Helper()
				close(release)
				if got := testwait.Receive(t, "mixed SQL loop ended", tripsEnded); got != mixedTrips {
					t.Fatalf("mixed SQL loop ran %d trips, want %d", got, mixedTrips)
				}
			}
			if timerFirst {
				advanceSleep()
			} else {
				finishTrips()
			}
			run.requireRunning(t)
			checkIdleRows(t, run.rows(t), "idle", "serial", "batch", "concurrent", "sleep")
			if timerFirst {
				finishTrips()
			} else {
				advanceSleep()
			}
			out := run.finish(t)
			checkIdleRows(t, run.rows(t), "idle", "serial", "batch", "concurrent", "sleep", "mixed")
			checkIdleSummary(t, out, "idle", "serial", "batch", "concurrent", "sleep", "mixed")
		})
	}
}

func TestSampleKeepsEveryRoundTripUntilStopped(t *testing.T) {
	t.Parallel()
	t.Run("one row per path and interval", func(t *testing.T) {
		t.Parallel()
		url := testpg.URL(t)
		run := startProbe(t, probe{}, []string{"sample"}, "first="+url, "second="+url)
		for i := 1; i <= 4; i++ {
			run.tick(t, 200*time.Millisecond)
			checkSamples(t, run.rows(t), map[string]int{"first": i, "second": i}, nil)
		}
		run.stop()
		out := run.finish(t)
		checkSamples(t, run.rows(t), map[string]int{"first": 4, "second": 4}, nil)
		checkSummaries(t, out,
			`pg roundtrips load: path=first n=4 p50_us=\d+ p90_us=\d+ errors=0`,
			`pg roundtrips load: path=second n=4 p50_us=\d+ p90_us=\d+ errors=0`)
	})

	t.Run("lost connection records ERR and reconnects", func(t *testing.T) {
		t.Parallel()
		url := testpg.URL(t)
		run := startProbe(t, probe{}, []string{"sample", "-every", "37ms"}, "local="+url)
		run.tick(t, 37*time.Millisecond)
		checkSamples(t, run.rows(t), map[string]int{"local": 1}, nil)
		terminateSampler(t, url)
		run.tick(t, 37*time.Millisecond)
		rows := run.rows(t)
		checkSamples(t, rows, map[string]int{"local": 1}, map[string]int{"local": 1})
		if got := rows[1].value; got != "ERR" {
			t.Fatalf("sample following termination = %q, want ERR", got)
		}
		run.tick(t, 37*time.Millisecond)
		run.stop()
		out := run.finish(t)
		checkSamples(t, run.rows(t), map[string]int{"local": 2}, map[string]int{"local": 1})
		checkSummaries(t, out, `pg roundtrips load: path=local n=2 p50_us=\d+ p90_us=\d+ errors=1`)
	})

	t.Run("cancellation does not record a sample", func(t *testing.T) {
		t.Parallel()
		url := testpg.URL(t)
		conn, cause := connect(testwait.Context(t), url)
		if cause != "" {
			t.Fatalf("connect to the test database: %s", cause)
		}
		defer conn.Close(t.Context())

		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		p := probe{clock: clocktest.New(time.Unix(0, 0))}
		for _, state := range []samplePath{
			{probePath: probePath{name: "connected", url: url}, conn: conn},
			{probePath: probePath{name: "reconnecting", url: url}},
		} {
			var out bytes.Buffer
			rows := bufio.NewWriter(&out)
			if err := p.sampleOne(ctx, rows, &state); err != nil {
				t.Fatalf("%s: sampleOne returned %v", state.name, err)
			}
			if err := rows.Flush(); err != nil {
				t.Fatal(err)
			}
			if out.Len() != 0 || state.errors != 0 || len(state.latencies) != 0 {
				t.Errorf("%s: canceled sample wrote %q and counted %d successes, %d errors; want none", state.name, &out, len(state.latencies), state.errors)
			}
		}
	})
}

func terminateSampler(t *testing.T, url string) {
	t.Helper()
	ctx := testwait.Context(t)
	conn, err := pgx.Connect(ctx, url)
	if err != nil {
		t.Fatalf("connect to the test database: %s", connectionCause(err))
	}
	defer conn.Close(ctx)

	const samplerBackends = ` from pg_stat_activity where datname = current_database() and pid <> pg_backend_pid()`
	rows, err := conn.Query(ctx, `select pg_terminate_backend(pid)`+samplerBackends)
	if err != nil {
		t.Fatal("could not ask Postgres to terminate the sampler backend")
	}
	terminated, err := pgx.CollectRows(rows, pgx.RowTo[bool])
	if err != nil || len(terminated) != 1 || !terminated[0] {
		t.Fatalf("termination results = %v, want [true]", terminated)
	}
	testwait.Eventually(t, "sampler backend to leave the test database", func() bool {
		var absent bool
		if err := conn.QueryRow(ctx, `select not exists (select 1`+samplerBackends+`)`).Scan(&absent); err != nil {
			t.Fatal("could not read the test database's backends")
		}
		return absent
	})
}

type probeRun struct {
	fake           *clocktest.Fake
	out            string
	stop           context.CancelFunc
	done           chan struct{}
	stdout, stderr bytes.Buffer
	code           int
}

func startProbe(t *testing.T, p probe, args []string, paths ...string) *probeRun {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	r := &probeRun{
		fake: clocktest.New(time.Unix(1700000000, 123456000)),
		out:  filepath.Join(t.TempDir(), "probe.tsv"),
		stop: cancel,
		done: make(chan struct{}),
	}
	args = append(append(args, "-out", r.out), paths...)
	p.clock, p.stdout, p.stderr = r.fake, &r.stdout, &r.stderr
	go func() {
		r.code = p.run(ctx, args)
		close(r.done)
	}()
	t.Cleanup(func() {
		cancel()
		testwait.Receive(t, "probe to stop", r.done)
	})
	return r
}

func (r *probeRun) requireRunning(t *testing.T) {
	t.Helper()
	select {
	case <-r.done:
		t.Fatalf("probe returned before its work finished: exit %d; stderr: %s", r.code, &r.stderr)
	default:
	}
}

func (r *probeRun) finish(t *testing.T) string {
	t.Helper()
	testwait.Receive(t, "probe to finish", r.done)
	if r.code != 0 || r.stderr.Len() != 0 {
		t.Fatalf("probe exit = %d, stderr = %q, want 0 and empty stderr", r.code, &r.stderr)
	}
	return r.stdout.String()
}

func (r *probeRun) tick(t *testing.T, every time.Duration) {
	t.Helper()
	at := r.fake.AwaitArmed(t, "sampler interval", 1)[0]
	if want := r.fake.Now().Add(every); !at.Equal(want) {
		t.Fatalf("sample timer armed for %s, want %s", at, want)
	}
	r.fake.Set(at.Add(time.Microsecond))
	// The sampler rearms only after it has flushed the rows for this interval.
	r.fake.AwaitArmed(t, "sampler to flush the interval and rearm", 1)
}

type tsvRow struct{ kind, path, pattern, value string }

var unixSeconds = regexp.MustCompile(`^-?\d+\.\d{6}$`)

func (r *probeRun) rows(t *testing.T) []tsvRow {
	t.Helper()
	data, err := os.ReadFile(r.out)
	if err != nil {
		t.Fatal(err)
	}
	var rows []tsvRow
	for line := range strings.SplitSeq(strings.TrimSuffix(string(data), "\n"), "\n") {
		fields := strings.Split(line, "\t")
		if len(fields) != 5 || !unixSeconds.MatchString(fields[0]) {
			t.Fatalf("invalid TSV row %q", line)
		}
		rows = append(rows, tsvRow{fields[1], fields[2], fields[3], fields[4]})
	}
	return rows
}

func checkIdleRows(t *testing.T, rows []tsvRow, kind string, patterns ...string) {
	t.Helper()
	counts := make(map[string]int)
	for _, row := range rows {
		if row.kind != kind || row.path != "local" {
			t.Fatalf("got %+v, want a %s row for local", row, kind)
		}
		if _, err := strconv.ParseUint(row.value, 10, 64); err != nil {
			t.Fatalf("got %+v, want integer microseconds", row)
		}
		counts[row.pattern]++
	}
	want := make(map[string]int, len(patterns))
	for _, pattern := range patterns {
		want[pattern] = idleRowCount(pattern)
	}
	if !maps.Equal(counts, want) {
		t.Fatalf("%s rows = %v, want %v", kind, counts, want)
	}
}

func checkSamples(t *testing.T, rows []tsvRow, wantNumeric, wantErrors map[string]int) {
	t.Helper()
	numeric, errors := make(map[string]int), make(map[string]int)
	for _, row := range rows {
		if row.kind != "load" || row.pattern != "sample" {
			t.Fatalf("got %+v, want a load sample", row)
		}
		if row.value == "ERR" {
			errors[row.path]++
		} else if _, err := strconv.ParseUint(row.value, 10, 64); err != nil {
			t.Fatalf("got %+v, want integer microseconds or ERR", row)
		} else {
			numeric[row.path]++
		}
	}
	if !maps.Equal(numeric, wantNumeric) || !maps.Equal(errors, wantErrors) {
		t.Fatalf("numeric rows = %v, ERR rows = %v; want %v and %v", numeric, errors, wantNumeric, wantErrors)
	}
}

func idleRowCount(pattern string) int {
	if pattern == "serial" || pattern == "concurrent" {
		return testIdleTrips
	}
	return 1
}

func checkIdleSummary(t *testing.T, out, kind string, patterns ...string) {
	t.Helper()
	want := make([]string, 0, len(patterns))
	for _, pattern := range patterns {
		want = append(want, fmt.Sprintf(`pg roundtrips %s: path=local pattern=%s n=%d total_ms=\d+\.\d{3} p50_us=\d+ p90_us=\d+ errors=0`, kind, pattern, idleRowCount(pattern)))
	}
	checkSummaries(t, out, want...)
}

func checkSummaries(t *testing.T, out string, want ...string) {
	t.Helper()
	lines := strings.Split(strings.TrimSuffix(out, "\n"), "\n")
	if len(lines) != len(want) {
		t.Fatalf("got %d summary lines, want %d:\n%s", len(lines), len(want), out)
	}
	for i, line := range lines {
		if !regexp.MustCompile("^" + want[i] + "$").MatchString(line) {
			t.Errorf("summary line = %q, want /%s/", line, want[i])
		}
	}
}
