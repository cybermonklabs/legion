package main

import (
	"bufio"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5"
)

// The c-shaped diagnostic samples each start of both sides alike, so the sampling's own load falls
// on head and base pairs the same: the pod's cgroup cpu.stat, the CPU ticks of the running server
// and of each Postgres (its postmaster and the postmaster's children), and the non-idle sessions of
// both Postgres servers with their wait events. One process reads them all every interval, from
// one scan of /proc and one connection to each Postgres.

// cshapedDiagSample is one sample line.
type cshapedDiagSample struct {
	AtMs  int64                `json:"at_ms"`
	CPU   map[string]int64     `json:"cpu"`
	Ticks map[string]float64   `json:"ticks"`
	Waits []cshapedDiagSession `json:"waits"`
	// Failed names the reads of this sample that failed (cpu.stat, a Postgres).
	Failed []string `json:"failed,omitempty"`
}

// cshapedDiagSession is one non-idle session of a Postgres in a sample.
type cshapedDiagSession struct {
	PG           string `json:"pg"`
	PID          int    `json:"pid"`
	DB           string `json:"db"`
	BackendType  string `json:"backend_type"`
	State        string `json:"state"`
	Wait         string `json:"wait"`
	QueryStartMs int64  `json:"query_start_ms"`
	Query        string `json:"query"`
}

// cshapedCPUStat reads cgroup v2 cpu.stat's counters (usage_usec, user_usec, system_usec,
// nr_periods, nr_throttled, throttled_usec, ...).
func cshapedCPUStat(text string) (map[string]int64, error) {
	out := map[string]int64{}
	for line := range strings.Lines(text) {
		key, value, ok := strings.Cut(strings.TrimSpace(line), " ")
		if !ok {
			continue
		}
		n, err := strconv.ParseInt(strings.TrimSpace(value), 10, 64)
		if err != nil {
			return nil, fmt.Errorf("cpu.stat %s %q: %w", key, value, err)
		}
		out[key] = n
	}
	if _, ok := out["usage_usec"]; !ok {
		return nil, errors.New("cpu.stat holds no usage_usec")
	}
	return out, nil
}

// cshapedProcTicks scans root (/proc) once: the utime+stime ticks of each process named in procs,
// and of each Postgres in postmasters, its postmaster's own and reaped children's ticks plus its
// live children's. A process not found is left out.
func cshapedProcTicks(root string, procs, postmasters map[string]int) map[string]float64 {
	out := map[string]float64{}
	children := map[int]float64{}
	ents, _ := os.ReadDir(root)
	for _, e := range ents {
		pid, err := strconv.Atoi(e.Name())
		if err != nil {
			continue
		}
		st, ok := readStatFile(filepath.Join(root, e.Name(), "stat"))
		if !ok {
			continue
		}
		for name, want := range procs {
			if want == pid {
				out[name] = st.utime + st.stime
			}
		}
		for name, pm := range postmasters {
			switch pm {
			case pid:
				out[name] += st.utime + st.stime + st.cutime + st.cstime
			case st.ppid:
				children[pm] += st.utime + st.stime
			}
		}
	}
	for name, pm := range postmasters {
		if _, ok := out[name]; ok {
			out[name] += children[pm]
		}
	}
	return out
}

const cshapedDiagSessionsSQL = `select pid, coalesce(datname, ''), backend_type, coalesce(state, ''),
	coalesce(wait_event_type || ':' || wait_event, ''), coalesce((extract(epoch from query_start) * 1000)::bigint, 0),
	left(regexp_replace(coalesce(query, ''), '\s+', ' ', 'g'), 120)
	from pg_catalog.pg_stat_activity
	where pid <> pg_backend_pid() and coalesce(state, '') <> 'idle'
	and backend_type in ('client backend', 'autovacuum worker', 'parallel worker', 'background worker')`

func cshapedDiagSessions(ctx context.Context, conn *pgx.Conn, pg string) ([]cshapedDiagSession, error) {
	rows, err := conn.Query(ctx, cshapedDiagSessionsSQL)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (cshapedDiagSession, error) {
		s := cshapedDiagSession{PG: pg}
		err := row.Scan(&s.PID, &s.DB, &s.BackendType, &s.State, &s.Wait, &s.QueryStartMs, &s.Query)
		return s, err
	})
}

// cshapedPIDFile reads the first line of a pid file (the server's, or a postmaster.pid), 0 where it
// is not there yet.
func cshapedPIDFile(path string) int {
	b, err := os.ReadFile(path)
	if err != nil {
		return 0
	}
	line, _, _ := strings.Cut(string(b), "\n")
	pid, _ := strconv.Atoi(strings.TrimSpace(line))
	return pid
}

func runCshapedSample(args []string) error {
	fs := flag.NewFlagSet("cshaped-sample", flag.ExitOnError)
	out := fs.String("out", "", "the sample lines' file (required)")
	interval := fs.Duration("interval", 100*time.Millisecond, "the time between samples")
	serverPIDFile := fs.String("server-pid-file", "", "the running server's pid file, read until it is there")
	cgroup := fs.String("cpu-stat", "/sys/fs/cgroup/cpu.stat", "the cgroup's cpu.stat")
	var pgs []string
	fs.Func("pg", "<name>=<postmaster.pid path>=<connection URL>, once for each Postgres", func(v string) error {
		if strings.Count(v, "=") < 2 {
			return fmt.Errorf("want <name>=<postmaster.pid>=<url>, got %q", v)
		}
		pgs = append(pgs, v)
		return nil
	})
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *out == "" || *interval <= 0 {
		return errors.New("-out and a positive -interval are required")
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	type pgTarget struct {
		name, pidFile string
		conn          *pgx.Conn
	}
	var targets []pgTarget
	for _, v := range pgs {
		name, rest, _ := strings.Cut(v, "=")
		pidFile, url, _ := strings.Cut(rest, "=")
		conn, err := pgx.Connect(ctx, url)
		if err != nil {
			return fmt.Errorf("connect to the Postgres %s: %w", name, err)
		}
		defer conn.Close(context.Background())
		targets = append(targets, pgTarget{name, pidFile, conn})
	}
	f, err := os.Create(*out)
	if err != nil {
		return err
	}
	defer f.Close()
	w := bufio.NewWriter(f)
	defer w.Flush()
	enc := json.NewEncoder(w)
	tick := time.NewTicker(*interval)
	defer tick.Stop()
	for {
		s := cshapedDiagSample{AtMs: time.Now().UnixMilli()}
		if b, err := os.ReadFile(*cgroup); err != nil {
			s.Failed = append(s.Failed, "cpu.stat")
		} else if s.CPU, err = cshapedCPUStat(string(b)); err != nil {
			s.Failed = append(s.Failed, "cpu.stat")
		}
		procs := map[string]int{}
		if *serverPIDFile != "" {
			if pid := cshapedPIDFile(*serverPIDFile); pid > 0 {
				procs["server"] = pid
			}
		}
		postmasters := map[string]int{}
		for _, t := range targets {
			if pid := cshapedPIDFile(t.pidFile); pid > 0 {
				postmasters["pg_"+t.name] = pid
			}
		}
		s.Ticks = cshapedProcTicks("/proc", procs, postmasters)
		for _, t := range targets {
			sessions, err := cshapedDiagSessions(ctx, t.conn, t.name)
			if err != nil {
				if ctx.Err() != nil {
					break
				}
				s.Failed = append(s.Failed, "pg_"+t.name)
				continue
			}
			s.Waits = append(s.Waits, sessions...)
		}
		if ctx.Err() != nil {
			return nil
		}
		if err := enc.Encode(s); err != nil {
			return err
		}
		if err := w.Flush(); err != nil {
			return err
		}
		select {
		case <-ctx.Done():
			return nil
		case <-tick.C:
		}
	}
}

// cshapedCommentLag is the time from a comment's write on a head comment start to the first commit
// of its issue's count after it, from that start's server log.
type cshapedCommentLag struct {
	Start string
	Issue string
	LagMs int64 // -1 where no count of the issue committed after the write
}

// cshapedDiagLog is what one start's server log shows: the commits of each issue's count (every
// "stored" or "unchanged" line, in epoch ms), the sweeps it began, the sweeps the definition's
// unended fill held (a head that sweeps only after its fill logs `sweep held` and ranks nothing),
// and the fill passes the server read from its setting ("" where it logged none).
type cshapedDiagLog struct {
	Commits      map[string][]int64
	Sweeps, Held int
	Passes       string
}

func cshapedDiagStart(log io.Reader) (cshapedDiagLog, error) {
	d := cshapedDiagLog{Commits: map[string][]int64{}}
	scanner := bufio.NewScanner(log)
	scanner.Buffer(make([]byte, 0, 1<<16), 1<<24)
	for scanner.Scan() {
		line := scanner.Text()
		switch {
		case strings.Contains(line, `msg="dispatch: backlink count sweep started"`):
			d.Sweeps++
		case strings.Contains(line, `msg="dispatch: backlink count sweep held`):
			d.Held++
		case strings.Contains(line, `msg="dispatch: backlink count fill passes"`):
			d.Passes = cshapedLogFields(line)["passes"]
		case strings.Contains(line, `msg="dispatch: backlink count stored"`), strings.Contains(line, `msg="dispatch: backlink count unchanged"`):
			f := cshapedLogFields(line)
			at, err := time.Parse(time.RFC3339Nano, f["committed_at"])
			if err != nil {
				return cshapedDiagLog{}, fmt.Errorf("a count line's committed_at %q: %w", f["committed_at"], err)
			}
			d.Commits[f["issue"]] = append(d.Commits[f["issue"]], at.UnixMilli())
		}
	}
	return d, scanner.Err()
}

// cshapedCommentLags gives each comment of a head comment start its lag to the first commit of its
// issue's count at or after the write.
func cshapedCommentLags(start cshapedStartRecord, commits map[string][]int64) []cshapedCommentLag {
	var out []cshapedCommentLag
	for _, issue := range slices.Sorted(maps.Keys(start.CommentSentMs)) {
		sent := start.HealthzMs + start.CommentSentMs[issue]
		lag := int64(-1)
		for _, at := range commits[issue] {
			if at >= sent && (lag < 0 || at-sent < lag) {
				lag = at - sent
			}
		}
		out = append(out, cshapedCommentLag{Start: start.Name, Issue: issue, LagMs: lag})
	}
	return out
}

func runCshapedDiag(args []string) error {
	fs := flag.NewFlagSet("cshaped-diag", flag.ExitOnError)
	starts := fs.String("starts", "", "live-starts.jsonl (required)")
	logs := fs.String("logs", "/work", "the directory of the starts' server-<name>.log")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *starts == "" {
		return errors.New("-starts is required")
	}
	records, err := cshapedReadJSONLines[cshapedStartRecord](*starts)
	if err != nil {
		return err
	}
	if len(records) == 0 {
		return fmt.Errorf("%s holds no start", *starts)
	}
	var lags []int64
	byIssue := map[string][]int64{}
	swept, heldStarts, missing := 0, 0, 0
	passes := map[string]map[string]int{}
	for _, r := range records {
		f, err := os.Open(filepath.Join(*logs, "server-"+r.Name+".log"))
		if err != nil {
			return err
		}
		d, err := cshapedDiagStart(f)
		f.Close()
		if err != nil {
			return fmt.Errorf("start %s: %w", r.Name, err)
		}
		if passes[r.Side] == nil {
			passes[r.Side] = map[string]int{}
		}
		passes[r.Side][cmp.Or(d.Passes, "none")]++
		if d.Sweeps > 0 {
			swept++
		}
		if d.Held > 0 {
			heldStarts++
		}
		if d.Sweeps > 0 || d.Held > 0 {
			fmt.Printf("DIAG-SWEEP %s side=%s kind=%s sweeps=%d held=%d\n", r.Name, r.Side, r.Kind, d.Sweeps, d.Held)
		}
		if r.Side != "head" || r.Kind != cshapedComment {
			continue
		}
		for _, l := range cshapedCommentLags(r, d.Commits) {
			fmt.Printf("DIAG-COMMENT-LAG %s issue=%s lag_ms=%d\n", l.Start, l.Issue, l.LagMs)
			if l.LagMs < 0 {
				missing++
				continue
			}
			lags = append(lags, l.LagMs)
			byIssue[l.Issue] = append(byIssue[l.Issue], l.LagMs)
		}
	}
	fmt.Printf("DIAG-SWEEPS starts=%d starts_with_a_sweep=%d starts_with_a_held_sweep=%d\n", len(records), swept, heldStarts)
	for _, side := range slices.Sorted(maps.Keys(passes)) {
		var counts []string
		for _, p := range slices.Sorted(maps.Keys(passes[side])) {
			counts = append(counts, fmt.Sprintf("%s:%d", p, passes[side][p]))
		}
		fmt.Printf("DIAG-PASSES side=%s starts_by_fill_passes=[%s]\n", side, strings.Join(counts, " "))
	}
	summary := func(label string, xs []int64) {
		if len(xs) == 0 {
			fmt.Printf("DIAG-COMMENT-LAG-SUMMARY %s n=0\n", label)
			return
		}
		ints := make([]int, len(xs))
		for i, x := range xs {
			ints[i] = int(x)
		}
		fmt.Printf("DIAG-COMMENT-LAG-SUMMARY %s n=%d median_ms=%d p90_ms=%d max_ms=%d\n", label, len(xs),
			cshapedNearestRank(ints, 50), cshapedNearestRank(ints, 90), slices.Max(ints))
	}
	summary("all", lags)
	for _, issue := range slices.Sorted(maps.Keys(byIssue)) {
		summary(issue, byIssue[issue])
	}
	fmt.Printf("DIAG-COMMENT-LAG-SUMMARY comments_with_no_count_after=%d\n", missing)
	return nil
}
