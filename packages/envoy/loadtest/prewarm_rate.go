package main

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/clock"
)

const (
	prewarmDoneMessage    = "dispatch: prewarmed meaning vector partitions; a search walks their graphs"
	prewarmStartMessage   = "dispatch: prewarming meaning vector partitions"
	prewarmSessionMessage = "dispatch: meaning vector prewarm session read"
)

const (
	prewarmFormPassEnd = "pass-end"
	prewarmFormSession = "session"
)

const prewarmBlockBytes = 8192

var errPrewarmBothForms = errors.New("the log holds both forms of the prewarm's reads")

const prewarmBothFormsStatus = 4

type prewarmRateOut struct {
	Log            string                  `json:"log"`
	Form           string                  `json:"form"`
	Message        string                  `json:"message"`
	BlockBytes     int64                   `json:"block_bytes"`
	Passes         []prewarmPass           `json:"passes,omitempty"`
	Totals         *prewarmTotals          `json:"totals,omitempty"`
	SessionReads   []prewarmSessionRead    `json:"session_reads,omitempty"`
	SessionTotals  *prewarmScope           `json:"session_totals,omitempty"`
	Scopes         map[string]prewarmScope `json:"scopes,omitempty"`
	SessionsSeen   int                     `json:"sessions_seen,omitempty"`
	FirstPassStart time.Time               `json:"first_pass_start,omitzero"`
	LastPassEnd    time.Time               `json:"last_pass_end,omitzero"`
	ElapsedS       float64                 `json:"elapsed_s"`
	RateBytesPerS  *float64                `json:"rate_bytes_per_s"`
	Since          string                  `json:"since,omitempty"`
	WaitLimitS     float64                 `json:"wait_limit_s,omitempty"`
	WaitedS        float64                 `json:"waited_s,omitempty"`
	NoLineFrom     []string                `json:"no_line_from,omitempty"`
}

type prewarmPass struct {
	Line        int       `json:"line"`
	Pod         string    `json:"pod,omitempty"`
	Start       time.Time `json:"start"`
	Time        time.Time `json:"time"`
	Warmed      []string  `json:"warmed"`
	Cold        []string  `json:"cold"`
	Blocks      int64     `json:"blocks"`
	Windows     int64     `json:"windows"`
	Took        string    `json:"took"`
	TookS       float64   `json:"took_s"`
	BoundPassed bool      `json:"bound_passed"`
	ReadBytes   int64     `json:"read_bytes"`
}

type prewarmTotals struct {
	Passes      int     `json:"passes"`
	Warmed      int     `json:"warmed"`
	Cold        int     `json:"cold"`
	Blocks      int64   `json:"blocks"`
	Windows     int64   `json:"windows"`
	TookS       float64 `json:"took_s"`
	BoundPassed int     `json:"bound_passed"`
	ReadBytes   int64   `json:"read_bytes"`
}

type prewarmSessionRead struct {
	Line              int       `json:"line"`
	Pod               string    `json:"pod,omitempty"`
	Start             time.Time `json:"start"`
	Time              time.Time `json:"time"`
	Pass              int64     `json:"pass"`
	Session           int64     `json:"session"`
	Scope             string    `json:"scope"`
	SequentialBytes   int64     `json:"sequential_bytes"`
	SequentialSeconds float64   `json:"sequential_seconds"`
	ProbeBytes        int64     `json:"probe_bytes"`
	ProbeSeconds      float64   `json:"probe_seconds"`
	ReadBytes         int64     `json:"read_bytes"`
	ReadMs            float64   `json:"read_ms"`
	GraphsRecorded    int64     `json:"graphs_recorded"`
	GraphsLeft        int64     `json:"graphs_left"`
	ReadError         string    `json:"read_error,omitempty"`
}

type prewarmScope struct {
	Lines             int       `json:"lines"`
	Sessions          int       `json:"sessions"`
	SequentialBytes   int64     `json:"sequential_bytes"`
	SequentialSeconds float64   `json:"sequential_seconds"`
	ProbeBytes        int64     `json:"probe_bytes"`
	ProbeSeconds      float64   `json:"probe_seconds"`
	ReadBytes         int64     `json:"read_bytes"`
	ReadMs            float64   `json:"read_ms"`
	GraphsRecorded    int64     `json:"graphs_recorded"`
	FirstStart        time.Time `json:"first_start"`
	LastEnd           time.Time `json:"last_end"`
	ElapsedS          float64   `json:"elapsed_s"`
	RateBytesPerS     *float64  `json:"rate_bytes_per_s"`
}

type prewarmFields interface {
	msg() string
	has(key string) bool
	time(key string) (time.Time, error)
	list(key string) ([]string, error)
	count(key string, least int64) (int64, error)
	took(key string) (string, float64, error)
	flag(key string) (bool, error)
	text(key string) (string, error)
	number(key string) (float64, error)
}

type prewarmLog struct {
	passes   []prewarmPass
	sessions []prewarmSessionRead
}

func readPrewarmLog(r io.Reader, blockBytes int64) (prewarmLog, error) {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 64<<10), 16<<20)
	var l prewarmLog
	starts := map[string]time.Time{}
	for n := 1; sc.Scan(); n++ {
		line := sc.Text()
		if !strings.Contains(line, prewarmDoneMessage) && !strings.Contains(line, prewarmStartMessage) && !strings.Contains(line, prewarmSessionMessage) {
			continue
		}
		pod, rest := splitPrewarmLinePod(line)
		var f prewarmFields
		if strings.HasPrefix(rest, "{") {
			var fields prewarmJSONFields
			if err := json.Unmarshal([]byte(rest), &fields); err != nil {
				return l, fmt.Errorf("line %d is not slog's JSON form: %w", n, err)
			}
			f = fields
		} else {
			f = prewarmTextFields(openDocsParseLogfmt(rest))
		}
		switch f.msg() {
		case prewarmStartMessage:
			at, err := f.time("time")
			if err != nil {
				return l, fmt.Errorf("line %d: %w", n, err)
			}
			starts[pod] = at
		case prewarmDoneMessage:
			p, err := prewarmPassOf(f)
			if err != nil {
				return l, fmt.Errorf("line %d: %w", n, err)
			}
			p.Start = p.Time.Add(-time.Duration(p.TookS * float64(time.Second)))
			if at, ok := starts[pod]; ok {
				p.Start = at
				delete(starts, pod)
			}
			p.Line, p.Pod, p.ReadBytes = n, pod, p.Blocks*blockBytes
			l.passes = append(l.passes, p)
		case prewarmSessionMessage:
			s, err := prewarmSessionReadOf(f)
			if err != nil {
				return l, fmt.Errorf("line %d: %w", n, err)
			}
			s.Line, s.Pod = n, pod
			l.sessions = append(l.sessions, s)
		}
		if len(l.passes) > 0 && len(l.sessions) > 0 {
			return l, fmt.Errorf("line %d: %w, pass-end lines (%q, first at line %d) and session lines (%q, first at line %d), which count their reads apart",
				n, errPrewarmBothForms, prewarmDoneMessage, l.passes[0].Line, prewarmSessionMessage, l.sessions[0].Line)
		}
	}
	return l, sc.Err()
}

func splitPrewarmLinePod(line string) (pod, rest string) {
	if i := strings.Index(line, ": "); i > 0 && !strings.ContainsAny(line[:i], " =\"{") {
		return line[:i], line[i+2:]
	}
	return "", line
}

func prewarmPassOf(f prewarmFields) (prewarmPass, error) {
	var p prewarmPass
	var err error
	if p.Time, err = f.time("time"); err != nil {
		return p, err
	}
	if p.Warmed, err = f.list("warmed"); err != nil {
		return p, err
	}
	if p.Cold, err = f.list("cold"); err != nil {
		return p, err
	}
	if p.Blocks, err = f.count("blocks", 0); err != nil {
		return p, err
	}
	if p.Windows, err = f.count("windows", 0); err != nil {
		return p, err
	}
	if p.Took, p.TookS, err = f.took("took"); err != nil {
		return p, err
	}
	p.BoundPassed, err = f.flag("bound_passed")
	return p, err
}

func prewarmSessionReadOf(f prewarmFields) (prewarmSessionRead, error) {
	var s prewarmSessionRead
	var err error
	if s.Time, err = f.time("time"); err != nil {
		return s, err
	}
	if s.Scope, err = f.text("scope"); err != nil {
		return s, err
	}
	counted := !f.has("read_error")
	if !counted {
		if s.ReadError, err = f.text("read_error"); err != nil {
			return s, err
		}
	}
	for _, c := range []struct {
		key   string
		to    *int64
		least int64
	}{
		{"pass", &s.Pass, 0}, {"session", &s.Session, 0}, {"sequential_bytes", &s.SequentialBytes, 0}, {"probe_bytes", &s.ProbeBytes, 0},
		{"read_bytes", &s.ReadBytes, 0}, {"graphs_recorded", &s.GraphsRecorded, 0}, {"graphs_left", &s.GraphsLeft, -1},
	} {
		if c.key == "read_bytes" && !counted {
			continue
		}
		if *c.to, err = f.count(c.key, c.least); err != nil {
			return s, err
		}
	}
	for _, n := range []struct {
		key string
		to  *float64
	}{
		{"sequential_seconds", &s.SequentialSeconds}, {"probe_seconds", &s.ProbeSeconds}, {"read_ms", &s.ReadMs},
	} {
		if n.key == "read_ms" && !counted {
			continue
		}
		if *n.to, err = f.number(n.key); err != nil {
			return s, err
		}
	}
	s.Start = s.Time.Add(-time.Duration((s.SequentialSeconds + s.ProbeSeconds) * float64(time.Second)))
	return s, nil
}

func prewarmTookSeconds(s string) (float64, error) {
	seconds := math.NaN()
	if d, err := time.ParseDuration(s); err == nil {
		seconds = d.Seconds()
	} else if v, err := strconv.ParseFloat(s, 64); err == nil {
		seconds = v
	}
	if !finite(seconds) || seconds < 0 {
		return 0, fmt.Errorf("its took %q is neither a Go duration nor a number of seconds, of 0 or more", s)
	}
	return seconds, nil
}

type prewarmTextFields map[string]string

func (f prewarmTextFields) msg() string { return f["msg"] }

func (f prewarmTextFields) has(key string) bool { return f[key] != "" }

func (f prewarmTextFields) get(key string) (string, error) {
	v, ok := f[key]
	if !ok {
		return "", fmt.Errorf("the line has no %s", key)
	}
	return v, nil
}

func (f prewarmTextFields) time(key string) (time.Time, error) {
	v, err := f.get(key)
	if err != nil {
		return time.Time{}, err
	}
	at, err := time.Parse(time.RFC3339Nano, v)
	if err != nil {
		return time.Time{}, fmt.Errorf("its %s %q is not an RFC 3339 time", key, v)
	}
	return at, nil
}

func (f prewarmTextFields) list(key string) ([]string, error) {
	v, err := f.get(key)
	if err != nil {
		return nil, err
	}
	if !strings.HasPrefix(v, "[") || !strings.HasSuffix(v, "]") {
		return nil, fmt.Errorf("its %s %q is not a list [a b]", key, v)
	}
	return append([]string{}, strings.Fields(v[1:len(v)-1])...), nil
}

func (f prewarmTextFields) count(key string, least int64) (int64, error) {
	v, err := f.get(key)
	if err != nil {
		return 0, err
	}
	n, err := strconv.ParseInt(v, 10, 64)
	if err != nil || n < least {
		return 0, fmt.Errorf("its %s %q is not a whole number of %d or more", key, v, least)
	}
	return n, nil
}

func (f prewarmTextFields) took(key string) (string, float64, error) {
	v, err := f.get(key)
	if err != nil {
		return "", 0, err
	}
	seconds, err := prewarmTookSeconds(v)
	return v, seconds, err
}

func (f prewarmTextFields) flag(key string) (bool, error) {
	v, err := f.get(key)
	if err != nil {
		return false, err
	}
	b, err := strconv.ParseBool(v)
	if err != nil {
		return false, fmt.Errorf("its %s %q is not true or false", key, v)
	}
	return b, nil
}

func (f prewarmTextFields) text(key string) (string, error) {
	v, err := f.get(key)
	if err == nil && v == "" {
		err = fmt.Errorf("its %s is empty", key)
	}
	return v, err
}

func (f prewarmTextFields) number(key string) (float64, error) {
	v, err := f.get(key)
	if err != nil {
		return 0, err
	}
	n, err := strconv.ParseFloat(v, 64)
	if err != nil || !finite(n) || n < 0 {
		return 0, fmt.Errorf("its %s %q is not a number of 0 or more", key, v)
	}
	return n, nil
}

type prewarmJSONFields map[string]json.RawMessage

func (f prewarmJSONFields) msg() string {
	var m string
	_ = json.Unmarshal(f["msg"], &m)
	return m
}

func (f prewarmJSONFields) has(key string) bool {
	_, ok := f[key]
	return ok
}

func (f prewarmJSONFields) decode(key, kind string, v any) error {
	raw, ok := f[key]
	if !ok {
		return fmt.Errorf("the line has no %s", key)
	}
	if err := json.Unmarshal(raw, v); err != nil {
		return fmt.Errorf("its %s %s is not %s", key, raw, kind)
	}
	return nil
}

func (f prewarmJSONFields) time(key string) (time.Time, error) {
	var at time.Time
	err := f.decode(key, "an RFC 3339 time", &at)
	return at, err
}

func (f prewarmJSONFields) list(key string) ([]string, error) {
	var l []string
	if err := f.decode(key, "a list of strings", &l); err != nil {
		return nil, err
	}
	return append([]string{}, l...), nil
}

func (f prewarmJSONFields) count(key string, least int64) (int64, error) {
	var n int64
	if err := f.decode(key, fmt.Sprintf("a whole number of %d or more", least), &n); err != nil {
		return 0, err
	}
	if n < least {
		return 0, fmt.Errorf("its %s %d is not a whole number of %d or more", key, n, least)
	}
	return n, nil
}

func (f prewarmJSONFields) took(key string) (string, float64, error) {
	var written string
	if err := f.decode(key, "a Go duration or a number of seconds", &written); err != nil {
		var seconds json.Number
		if f.decode(key, "a Go duration or a number of seconds", &seconds) != nil {
			return "", 0, err
		}
		written = seconds.String()
	}
	seconds, err := prewarmTookSeconds(written)
	return written, seconds, err
}

func (f prewarmJSONFields) flag(key string) (bool, error) {
	var b bool
	err := f.decode(key, "true or false", &b)
	return b, err
}

func (f prewarmJSONFields) text(key string) (string, error) {
	var s string
	err := f.decode(key, "a string", &s)
	if err == nil && s == "" {
		err = fmt.Errorf("its %s is empty", key)
	}
	return s, err
}

func (f prewarmJSONFields) number(key string) (float64, error) {
	var n float64
	if err := f.decode(key, "a number of 0 or more", &n); err != nil {
		return 0, err
	}
	if n < 0 {
		return 0, fmt.Errorf("its %s %v is not a number of 0 or more", key, n)
	}
	return n, nil
}

func (f *prewarmRateOut) summarizePasses() {
	t := &prewarmTotals{}
	f.Totals = t
	for i, p := range f.Passes {
		t.Passes++
		t.Warmed += len(p.Warmed)
		t.Cold += len(p.Cold)
		t.Blocks += p.Blocks
		t.Windows += p.Windows
		t.TookS += p.TookS
		t.ReadBytes += p.ReadBytes
		if p.BoundPassed {
			t.BoundPassed++
		}
		if i == 0 || p.Start.Before(f.FirstPassStart) {
			f.FirstPassStart = p.Start
		}
		if i == 0 || p.Time.After(f.LastPassEnd) {
			f.LastPassEnd = p.Time
		}
	}
	f.ElapsedS = f.LastPassEnd.Sub(f.FirstPassStart).Seconds()
	if f.ElapsedS > 0 {
		f.RateBytesPerS = new(float64(t.ReadBytes) / f.ElapsedS)
	}
}

func (f *prewarmRateOut) summarizeSessions() {
	all := summarizePrewarmScope(f.SessionReads)
	byScope := map[string][]prewarmSessionRead{}
	for _, s := range f.SessionReads {
		byScope[s.Scope] = append(byScope[s.Scope], s)
	}
	f.Scopes = make(map[string]prewarmScope, len(byScope))
	for scope, reads := range byScope {
		f.Scopes[scope] = summarizePrewarmScope(reads)
	}
	f.SessionTotals, f.SessionsSeen = &all, all.Sessions
	f.FirstPassStart, f.LastPassEnd, f.ElapsedS, f.RateBytesPerS = all.FirstStart, all.LastEnd, all.ElapsedS, all.RateBytesPerS
}

func summarizePrewarmScope(reads []prewarmSessionRead) prewarmScope {
	var s prewarmScope
	type sessionKey struct {
		pod     string
		session int64
	}
	sessions := map[sessionKey]bool{}
	timed := slices.DeleteFunc(slices.Clone(reads), func(r prewarmSessionRead) bool {
		return r.SequentialBytes+r.ProbeBytes+r.ReadBytes+r.GraphsRecorded == 0
	})
	if len(timed) == 0 {
		timed = reads
	}
	for i, r := range timed {
		if i == 0 || r.Start.Before(s.FirstStart) {
			s.FirstStart = r.Start
		}
		if i == 0 || r.Time.After(s.LastEnd) {
			s.LastEnd = r.Time
		}
	}
	for _, r := range reads {
		s.Lines++
		sessions[sessionKey{r.Pod, r.Session}] = true
		s.SequentialBytes += r.SequentialBytes
		s.SequentialSeconds += r.SequentialSeconds
		s.ProbeBytes += r.ProbeBytes
		s.ProbeSeconds += r.ProbeSeconds
		s.ReadBytes += r.ReadBytes
		s.ReadMs += r.ReadMs
		s.GraphsRecorded += r.GraphsRecorded
	}
	s.Sessions = len(sessions)
	s.ElapsedS = s.LastEnd.Sub(s.FirstStart).Seconds()
	if s.ElapsedS > 0 {
		s.RateBytesPerS = new(float64(s.ReadBytes) / s.ElapsedS)
	}
	return s
}

const prewarmWaitPoll = time.Second

type prewarmWait struct {
	since time.Time
	limit time.Duration
	pods  []string
}

func (w prewarmWait) read(ctx context.Context, clk clock.Clock, path string, blockBytes int64) (l prewarmLog, waited time.Duration, silent []string, err error) {
	began := clk.Now()
	for {
		raw, err := os.ReadFile(path)
		if err != nil {
			return l, waited, nil, fmt.Errorf("-log: %w", err)
		}
		if len(w.pods) > 0 {
			raw = raw[:bytes.LastIndexByte(raw, '\n')+1]
		}
		if l, err = readPrewarmLog(bytes.NewReader(raw), blockBytes); err != nil {
			return l, waited, nil, fmt.Errorf("%s: %w", path, err)
		}
		l.passes = slices.DeleteFunc(l.passes, func(p prewarmPass) bool { return p.Start.Before(w.since) })
		l.sessions = slices.DeleteFunc(l.sessions, func(s prewarmSessionRead) bool { return s.Start.Before(w.since) })
		silent = slices.DeleteFunc(slices.Clone(w.pods), func(pod string) bool {
			return slices.ContainsFunc(l.passes, func(p prewarmPass) bool { return p.Pod == pod }) ||
				slices.ContainsFunc(l.sessions, func(s prewarmSessionRead) bool { return s.Pod == pod })
		})
		if waited = clk.Now().Sub(began); len(silent) == 0 || waited >= w.limit {
			return l, waited, silent, nil
		}
		if err := clk.Sleep(ctx, min(prewarmWaitPoll, w.limit-waited)); err != nil {
			return l, waited, silent, err
		}
	}
}

func runPrewarmRate(args []string) error { return prewarmRateCommand(args, clock.Real()) }

func prewarmRateCommand(args []string, clk clock.Clock) error {
	fs := newCommandFlagSet("prewarm-rate", "", "")
	logPath := fs.String("log", "", "file of the Dispatch pods' log lines, such as a step's prewarm-log.txt (required)")
	out := fs.String("out", "", "where the JSON is written (required)")
	sinceFlag := fs.String("since", "", "leave out each read that began before this time, RFC3339, such as the last start of a database that a step restarted: the pods and their log are older (default: every read of -log)")
	pods := fs.String("pods", "", "comma-separated pods that read: wait, at most -wait, until -log holds a line of each one's read that began at or after -since (needs -since)")
	wait := fs.Duration("wait", 0, "the most that it waits for the lines of -pods")
	blockBytes := fs.Int64("block-bytes", prewarmBlockBytes, "the bytes of one block a pass-end line counts, the server's block_size")
	fs.Usage = func() {
		_, _ = fmt.Fprintln(fs.Output(), "usage: loadgen prewarm-rate -log <file> -out <file> [-since <t> [-pods <a,b> -wait <d>]] [-block-bytes <n>]")
		_, _ = fmt.Fprintln(fs.Output(), `Reads the rate at which Dispatch's meaning-vector prewarm read its partitions and graphs into
shared buffers, from the prewarm's own lines in -log: the bytes every pod read over the time from
the earliest read's start to the latest read's end. A line is in slog's text form (key=value
pairs, as Dispatch's default handler writes it) or in its JSON form (a line that begins with {),
as Dispatch wrote it or after its pod's name and ": ", as cluster.sh's prewarm-log.txt holds it.
The prewarm writes its reads in one of two forms, one build one form:
  - pass-end (form "pass-end"), the prewarm at pull request #9339's head (d1c6e72b), whose
    names #10524 will change. Each line whose msg is
      "`+prewarmDoneMessage+`"
    is one pass. A pass starts at its start line's time ("`+prewarmStartMessage+`"),
    the latest of its pod's before it and after its pod's last pass, or, where the log holds
    none, at its end less took. Of each pass it reads warmed and cold (project keys), blocks
    (pg_prewarm's count of the blocks of the partitions, their TOAST and their graphs it read),
    windows, took (a Go duration, or a number of seconds) and bound_passed. Its read bytes are
    blocks times -block-bytes. A pass's took also holds the time of the rows it read beside its
    partitions, whose blocks it does not count.
  - session (form "session"), the prewarm after it. Each line whose msg is
      "`+prewarmSessionMessage+`"
    is one session's reads in one pass, written also when it read nothing. Of each it reads
    pass, session, scope, sequential_bytes and sequential_seconds, probe_bytes and
    probe_seconds, read_bytes, read_ms, graphs_recorded and graphs_left; it starts at its time
    less its sequential and probe seconds, and its read bytes are read_bytes. A pass
    that fell into a restart of the database has graphs_left -1, where it ended before it counted
    the graphs, and read_error in place of read_bytes and read_ms, where its connection broke
    before it read them: its read_bytes and read_ms are then 0 here.
    A line that read
    nothing and recorded no graph moves neither the first read's start nor the last read's end,
    unless the log holds no other.
A line of either that lacks one of these, or holds one that is not its kind of value, is refused
by its line, exit 1. A file with neither is refused, naming both msgs it looked for, exit 1. A
file holding both forms is refused, naming both and the first line of each, exit 4: a fault of
the run, not a log that holds no read.

A session's line comes at the end of its pass, and a server begins a pass once a minute, so just
after a restart -log can lack the lines of the reads that warmed the graphs. With -pods the command
reads -log, which is then still being written, once a second until it holds each pod's first line.
It writes its file where a pod's line, or every pod's, does not come within -wait.

The file's fields:
  log, form, message (the msg of the lines read), block_bytes, first_pass_start (the earliest
  read's start), last_pass_end (the latest read's end), elapsed_s (the seconds from the one to
  the other) and rate_bytes_per_s: the read bytes of every read over elapsed_s, null where
  elapsed_s is not above 0. The reads of several pods and sessions run at once, so their own
  times summed give the rate of one of them, not of all.
  The pass-end form has passes and totals. Each passes entry has line (its line in -log), pod
  (where the line names one), start, time (its end), warmed, cold, blocks, windows, took (as
  written), took_s, bound_passed and read_bytes. totals has passes, warmed and cold (the
  partitions each pass warmed or left cold, summed over the passes, so a partition two passes
  left cold counts twice), blocks, windows, took_s (summed), bound_passed (how many passes'
  bound passed) and read_bytes.
  The session form has session_reads, session_totals, scopes and sessions_seen. Each
  session_reads entry has line, pod, start, time and the line's fields. session_totals, and
  each scopes entry by its scope, has lines, sessions (how many, a pod's session number each),
  sequential_bytes, sequential_seconds, probe_bytes, probe_seconds, read_bytes, read_ms and
  graphs_recorded summed, first_start, last_end, elapsed_s and rate_bytes_per_s (read_bytes
  over elapsed_s). sessions_seen is session_totals.sessions.
  since is -since as given. With -pods, wait_limit_s and waited_s are the seconds that it could
  wait and waited, and no_line_from names the pods without a line; where every pod is without
  one, form and message are empty and the file holds no read.`)
		fs.PrintDefaults()
	}
	if err := parseCommandFlags(fs, args); err != nil {
		return err
	}
	switch {
	case fs.NArg() > 0:
		return fmt.Errorf("unexpected argument %q", fs.Arg(0))
	case *logPath == "":
		return errors.New("-log is required: the file of the Dispatch pods' log lines")
	case *out == "":
		return errors.New("-out is required: where the rate is written")
	case *blockBytes <= 0:
		return fmt.Errorf("-block-bytes must be above 0, not %d", *blockBytes)
	case *wait < 0 || *wait > 0 && *pods == "":
		return fmt.Errorf("-wait %s must be 0 or more, and above 0 only with -pods", *wait)
	case *pods != "" && *sinceFlag == "":
		return errors.New("-pods needs -since: from when each pod's first line counts")
	}
	w := prewarmWait{limit: *wait}
	if *pods != "" {
		w.pods = strings.Split(*pods, ",")
	}
	if *sinceFlag != "" {
		var err error
		if w.since, err = time.Parse(time.RFC3339, *sinceFlag); err != nil {
			return fmt.Errorf("-since: %w", err)
		}
	}
	l, waited, silent, err := w.read(context.Background(), clk, *logPath, *blockBytes)
	if errors.Is(err, errPrewarmBothForms) {
		return exitStatusError{prewarmBothFormsStatus, err}
	}
	if err != nil {
		return err
	}
	f := prewarmRateOut{Log: *logPath, BlockBytes: *blockBytes, Since: *sinceFlag, WaitLimitS: wait.Seconds(), WaitedS: waited.Seconds(), NoLineFrom: silent}
	switch {
	case len(l.passes) > 0:
		f.Form, f.Message, f.Passes = prewarmFormPassEnd, prewarmDoneMessage, l.passes
		f.summarizePasses()
	case len(l.sessions) > 0:
		f.Form, f.Message, f.SessionReads = prewarmFormSession, prewarmSessionMessage, l.sessions
		f.summarizeSessions()
	case len(silent) == 0:
		return fmt.Errorf("%s holds no line of the prewarm's reads: no line whose msg is %q or %q of a read since %s", *logPath, prewarmDoneMessage, prewarmSessionMessage, cmp.Or(*sinceFlag, "its first line"))
	}
	if err := writeIndentedJSON(*out, f); err != nil {
		return err
	}
	logger := newLogger("prewarm-rate")
	if len(silent) > 0 {
		logger.Printf("no line within %s of a read since %s from %s", *wait, *sinceFlag, strings.Join(silent, ", "))
	}
	if f.Form == "" {
		logger.Printf("wrote %s, which holds no read", *out)
		return nil
	}
	rate := "no rate: no time passed from the first read's start to the last read's end"
	if f.RateBytesPerS != nil {
		rate = fmt.Sprintf("%.0f bytes/s", *f.RateBytesPerS)
	}
	logger.Printf("wrote %s: %d %s lines read over %.1f s from %s to %s, %s",
		*out, len(f.Passes)+len(f.SessionReads), f.Form, f.ElapsedS, f.FirstPassStart.Format(time.RFC3339Nano), f.LastPassEnd.Format(time.RFC3339Nano), rate)
	return nil
}
