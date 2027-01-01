package main

import (
	"bufio"
	"compress/gzip"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
)

const (
	keptLinesFile       = "kept-lines.json"
	keptLinesGzFile     = "kept-lines.jsonl.gz"
	keptPeriodsFile     = "kept-periods.json"
	keptPlannedStop     = "planned_stop"
	keptPlannedRestart  = "planned_restart"
	keptPlannedKill     = "planned_kill"
	keptSwapPeriod      = "swap_index"
	swapLogPrefix       = "swap-"
	keptEdgeSlack       = 2 * time.Minute
	keywordTookMessage  = "dispatch: the keyword index took a write"
	textWrittenMessage  = "dispatch: committed a searchable write"
	requestsLeftMessage = "loadtest: request lines left out"
)

type keptRule struct {
	msg    string
	prefix bool
	fields []string
	needs  string
	leases []string
}

var keptLineRules = []keptRule{
	{msg: "dispatch: request", needs: "near_copy_step", fields: []string{"route", "status", "elapsed_ms", "near_copy_step", "near_copy_ms",
		"related_check_step", "related_check_ms", "related_answer_ms", "related_embed_ms"}},
	{msg: textWrittenMessage, fields: []string{"kind", "id", "committed_at"}},
	{msg: keywordTookMessage, fields: []string{"kind", "id", "committed_at"}},
	{msg: termStatsRefreshedMessage, fields: []string{"duration", "projects", "failed", "items", "changes", "swept"}},
	{msg: leasedPassMessage, leases: lateJobLeases, fields: []string{"lease", "due"}},
	{msg: "dispatch: the search indexes are missing; this process builds them in the background now that it is ready"},
	{msg: "dispatch: dropping a search index a swap of definitions replaced or left", fields: []string{"index", "took"}},
	{msg: "dispatch: dropped a search index a swap of definitions replaced or left", fields: []string{"index", "took"}},
	{msg: "dispatch: the background build of the search indexes failed; trying again later", fields: []string{"error", "built"}},
	{msg: "dispatch: meaning graph builds are running; the search index build waits for them"},
	{msg: "dispatch: another session holds the search index build's advisory lock", prefix: true},
}

type keptPod struct {
	Pod       string     `json:"pod"`
	StartedAt *time.Time `json:"started_at"`
	Restarts  int        `json:"restarts"`
	StoppedAt *time.Time `json:"stopped_at,omitempty"`
}

type keptPeriod struct {
	Name      string    `json:"name"`
	From      time.Time `json:"from"`
	To        time.Time `json:"to"`
	Logs      string    `json:"logs"`
	Starts    string    `json:"starts,omitempty"`
	Ends      string    `json:"ends,omitempty"`
	GapAfterS float64   `json:"gap_after_s"`
	Pods      []keptPod `json:"pods"`
}

type keptGap struct {
	From time.Time `json:"from"`
	To   time.Time `json:"to"`
	Why  string    `json:"why"`
}

type keptPlanned struct {
	At   time.Time `json:"at"`
	What string    `json:"what"`
}

type keptSilence struct {
	From time.Time `json:"from"`
	To   time.Time `json:"to"`
	S    float64   `json:"s"`
}

type keptCoverage struct {
	Period         string        `json:"period"`
	Pod            string        `json:"pod"`
	Log            string        `json:"log"`
	FirstLine      *time.Time    `json:"first_line"`
	LastLine       *time.Time    `json:"last_line"`
	RequestLines   int           `json:"request_lines"`
	LongestSilence *keptSilence  `json:"longest_silence,omitempty"`
	Covers         bool          `json:"covers"`
	Gaps           []keptGap     `json:"gaps"`
	Planned        []keptPlanned `json:"planned"`
}

type keptTaken struct {
	Pod         string    `json:"pod"`
	Kind        string    `json:"kind"`
	ID          string    `json:"id"`
	CommittedAt string    `json:"committed_at"`
	TakenAt     time.Time `json:"taken_at"`
}

type keptPeriodSpan struct {
	Name string    `json:"name"`
	From time.Time `json:"from"`
	To   time.Time `json:"to"`
}

type keptLinesRecord struct {
	Periods           []keptPeriodSpan `json:"periods"`
	File              string           `json:"file"`
	Lines             int              `json:"lines"`
	Bytes             int64            `json:"bytes"`
	CompressedBytes   int64            `json:"compressed_bytes"`
	ByMessage         map[string]int   `json:"by_message"`
	Pods              []keptCoverage   `json:"pods"`
	TakenAfterRestart []keptTaken      `json:"taken_after_restart"`
	ByPeriod          map[string]int   `json:"by_period"`
}

var openKeptLog = openStepLog

type keptLog struct {
	path        string
	first, last time.Time
	lines       int
	err         error
	uses        []*keptUse
}

type keptUse struct {
	log      *keptLog
	pod      keptPod
	from, to time.Time
	quiet    time.Duration
	requests int
	longest  keptSilence
	silences []keptSilence
}

func (u *keptUse) between(a, b time.Time) {
	a = maxTime(a, u.from)
	if b.After(u.to) {
		b = u.to
	}
	d := b.Sub(a)
	if d <= 0 {
		return
	}
	s := keptSilence{From: a, To: b, S: d.Seconds()}
	if s.S > u.longest.S {
		u.longest = s
	}
	if u.quiet > 0 && d > u.quiet {
		u.silences = append(u.silences, s)
	}
}

func (l *keptLog) scan(periods []keptPeriod, keep func(period int, at time.Time, fields map[string]string) error) error {
	base := filepath.Base(l.path)
	var prefixed []int
	for i, p := range periods {
		if strings.HasPrefix(base, p.Logs) {
			prefixed = append(prefixed, i)
		}
	}
	f, err := openKeptLog(l.path)
	if err != nil {
		l.err = err
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 1<<20), 16<<20)
	for sc.Scan() {
		fields, ok := serverLineFields(sc.Text())
		if !ok {
			continue
		}
		at, err := time.Parse(time.RFC3339Nano, fields["time"])
		if err != nil {
			continue
		}
		at = at.UTC()
		requests := 0
		switch fields["msg"] {
		case accesslog.Message:
			requests = 1
		case requestsLeftMessage:
			if requests, err = strconv.Atoi(fields["count"]); err != nil {
				continue
			}
		}
		if l.lines == 0 {
			l.first = at
		}
		for _, u := range l.uses {
			if l.lines > 0 {
				u.between(l.last, at)
			}
			if !at.Before(u.from) && !at.After(u.to) {
				u.requests += requests
			}
		}
		l.last = at
		l.lines++
		for _, i := range prefixed {
			if p := periods[i]; !at.Before(p.From) && !at.After(p.To) {
				if err := keep(i, at, fields); err != nil {
					return err
				}
				break
			}
		}
	}
	if err := sc.Err(); err != nil {
		return fmt.Errorf("%s: %w", l.path, err)
	}
	return nil
}

func keptFieldsOf(f map[string]string) (map[string]string, bool) {
	for _, r := range keptLineRules {
		if (r.prefix && !strings.HasPrefix(f["msg"], r.msg)) || (!r.prefix && f["msg"] != r.msg) || (r.needs != "" && f[r.needs] == "") ||
			(r.leases != nil && !slices.Contains(r.leases, f["lease"])) {
			continue
		}
		out := map[string]string{"time": f["time"], "msg": f["msg"]}
		for _, name := range r.fields {
			if v, ok := f[name]; ok {
				out[name] = v
			}
		}
		return out, true
	}
	return nil, false
}

func coverageOf(p keptPeriod, u *keptUse) keptCoverage {
	l, pod := u.log, u.pod
	c := keptCoverage{Period: p.Name, Pod: pod.Pod, Log: filepath.Base(l.path), RequestLines: u.requests, Gaps: []keptGap{}, Planned: []keptPlanned{}}
	from, to := u.from, u.to
	if p.Starts == keptPlannedRestart {
		at := from
		if pod.StartedAt == nil && l.lines > 0 {
			at = l.first
		}
		c.Planned = append(c.Planned, keptPlanned{At: at, What: keptPlannedRestart})
	}
	switch {
	case pod.StoppedAt != nil:
		c.Planned = append(c.Planned, keptPlanned{At: to, What: keptPlannedKill})
	case p.Ends == keptPlannedStop:
		c.Planned = append(c.Planned, keptPlanned{At: to, What: keptPlannedStop})
	}
	if l.err != nil || l.lines == 0 {
		why := "no line of the pod's log was followed"
		if l.err != nil {
			why = "its log was not read: " + l.err.Error()
		}
		c.Gaps = append(c.Gaps, keptGap{From: from, To: to, Why: why})
		return c
	}
	first, last := l.first, l.last
	c.FirstLine, c.LastLine = &first, &last
	if first.After(from.Add(keptEdgeSlack)) {
		c.Gaps = append(c.Gaps, keptGap{From: from, To: first, Why: "the log starts after the period's start (or the pod's): lines the follow never got, such as those of a log rotated before it began"})
	}
	if p.GapAfterS > 0 && u.longest.S > 0 {
		c.LongestSilence = new(u.longest)
	}
	if u.requests > 0 {
		for _, s := range u.silences {
			c.Gaps = append(c.Gaps, keptGap{From: s.From, To: s.To, Why: fmt.Sprintf("no line for %s in a period of request lines by the second: a rotation of the log the follow missed", s.To.Sub(s.From).Round(time.Second))})
		}
	}
	if last.Before(to.Add(-keptEdgeSlack)) {
		why := "the log ends before the period's end: the follow stopped while the pod went on"
		if pod.Restarts > 0 {
			why = fmt.Sprintf("the pod's container restarted %d times, and its log was followed to its first container's end", pod.Restarts)
		}
		c.Gaps = append(c.Gaps, keptGap{From: last, To: to, Why: why})
	} else if pod.Restarts > 0 {
		c.Gaps = append(c.Gaps, keptGap{From: last, To: to, Why: fmt.Sprintf("the pod's container restarted %d times: the lines of the containers after its first one were not followed", pod.Restarts)})
	}
	c.Covers = len(c.Gaps) == 0
	return c
}

func keepLines(step string, periods []keptPeriod, out string) (keptLinesRecord, error) {
	rec := keptLinesRecord{File: filepath.Base(out), ByMessage: map[string]int{}, Pods: []keptCoverage{}, TakenAfterRestart: []keptTaken{}, ByPeriod: map[string]int{}}
	f, err := os.Create(out)
	if err != nil {
		return rec, err
	}
	defer f.Close()
	zw := gzip.NewWriter(f)
	w := bufio.NewWriter(zw)
	logs := map[string]*keptLog{}
	uses := make([][]*keptUse, len(periods))
	for i, p := range periods {
		rec.Periods = append(rec.Periods, keptPeriodSpan{Name: p.Name, From: p.From, To: p.To})
		pods := slices.Clone(p.Pods)
		found, err := filepath.Glob(filepath.Join(step, p.Logs+"*.log"))
		if err != nil {
			return rec, err
		}
		for _, path := range found {
			name := strings.TrimSuffix(strings.TrimPrefix(filepath.Base(path), p.Logs), ".log")
			if !slices.ContainsFunc(pods, func(k keptPod) bool { return k.Pod == name }) {
				pods = append(pods, keptPod{Pod: name})
			}
		}
		for _, pod := range pods {
			path := filepath.Join(step, p.Logs+pod.Pod+".log")
			l := logs[path]
			if l == nil {
				l = &keptLog{path: path}
				logs[path] = l
			}
			u := &keptUse{log: l, pod: pod, from: p.From, to: p.To, quiet: time.Duration(p.GapAfterS * float64(time.Second))}
			if pod.StartedAt != nil {
				u.from = maxTime(u.from, *pod.StartedAt)
			}
			if pod.StoppedAt != nil && pod.StoppedAt.Before(u.to) {
				u.to = *pod.StoppedAt
			}
			l.uses = append(l.uses, u)
			uses[i] = append(uses[i], u)
		}
	}
	for _, path := range slices.Sorted(maps.Keys(logs)) {
		err := logs[path].scan(periods, func(i int, at time.Time, fields map[string]string) error {
			kept, ok := keptFieldsOf(fields)
			if !ok {
				return nil
			}
			p := periods[i]
			pod := strings.TrimSuffix(strings.TrimPrefix(filepath.Base(path), p.Logs), ".log")
			kept["period"], kept["pod"] = p.Name, pod
			b, err := json.Marshal(kept)
			if err != nil {
				return err
			}
			if _, err := w.Write(append(b, '\n')); err != nil {
				return err
			}
			rec.Lines++
			rec.Bytes += int64(len(b)) + 1
			rec.ByMessage[kept["msg"]]++
			rec.ByPeriod[p.Name]++
			if kept["msg"] == keywordTookMessage && p.Starts == keptPlannedRestart {
				rec.TakenAfterRestart = append(rec.TakenAfterRestart, keptTaken{Pod: pod, Kind: kept["kind"], ID: kept["id"], CommittedAt: kept["committed_at"], TakenAt: at})
			}
			return nil
		})
		if err != nil {
			return rec, err
		}
	}
	for i, p := range periods {
		served := p.GapAfterS == 0 || slices.ContainsFunc(uses[i], func(u *keptUse) bool { return u.requests > 0 })
		for _, u := range uses[i] {
			c := coverageOf(p, u)
			if !served && c.Covers {
				c.Covers = false
				c.Gaps = append(c.Gaps, keptGap{From: u.from, To: u.to, Why: "no pod's log holds a request line in the period: the lines of its requests were lost"})
			}
			rec.Pods = append(rec.Pods, c)
		}
	}
	sort.SliceStable(rec.TakenAfterRestart, func(a, b int) bool { return rec.TakenAfterRestart[a].TakenAt.Before(rec.TakenAfterRestart[b].TakenAt) })
	if err := w.Flush(); err != nil {
		return rec, err
	}
	if err := zw.Close(); err != nil {
		return rec, err
	}
	if err := f.Close(); err != nil {
		return rec, err
	}
	st, err := os.Stat(out)
	if err != nil {
		return rec, err
	}
	rec.CompressedBytes = st.Size()
	return rec, nil
}

func runKeptLinesCommand(args []string) error {
	fs := newCommandFlagSet("kept-lines", "-step <step dir> -periods <file>",
		`Item 4 of a shape run at INFRA-7302's head's build: keeps, from the Dispatch pods' logs the run followed,
the lines INFRA-7302's checks read, with only their named fields, gzipped as `+keptLinesGzFile+`, one JSON object a
line (period, pod, time, msg and the fields), and writes `+keptLinesFile+` beside it. The lines kept: "dispatch:
request" lines that carry near_copy_step (route, status, elapsed_ms, near_copy_step, near_copy_ms,
related_check_step, related_check_ms, related_answer_ms, related_embed_ms); "dispatch: committed a searchable
write" and "`+keywordTookMessage+`" (kind, id, committed_at); and "`+termStatsRefreshedMessage+`"
(duration, projects, failed, items, changes, swept); "`+leasedPassMessage+`" of the leases
`+strings.Join(lateJobLeases, ", ")+`
(lease, and due, when the pass began, where time is its end); and the index swap's lines: "dispatch: the search indexes
are missing; this process builds them in the background now that it is ready", "dispatch: dropping a search
index a swap of definitions replaced or left" and "dispatch: dropped a search index a swap of definitions
replaced or left" (index, took), "dispatch: the background build of the search indexes failed; trying again
later" (error, built), "dispatch: meaning graph builds are running; the search index build waits for them",
and each line whose msg begins "dispatch: another session holds the search index build's advisory lock". A
log line is JSON or logfmt with its own time. Each log is read once, line by line, for every period that
reads it.

-periods is a JSON list, in order, of the periods to keep, each name, from, to, logs (the file-name prefix of
its pods' logs in -step, as final-metrics-, `+afterHourLogPrefix+` or `+swapLogPrefix+`, each <logs><pod>.log), starts ("`+keptPlannedRestart+`":
its pods start in it as planned), ends ("`+keptPlannedStop+`": its pods stop at its end as planned), gap_after_s
(a silence longer than this inside it is a gap in a log that holds "dispatch: request" lines in it; 0, no such
test) and pods (pod, started_at, restarts, and stopped_at where the swap's kill deleted the pod as planned,
its period's end for it). A line is kept in the first period whose logs prefix its file and whose span holds
its time.

kept-lines.json fields: periods (name, from, to); file; lines, bytes (the lines uncompressed) and
compressed_bytes (the file's); by_message; by_period, the lines kept in each period; pods, each period's
coverage by each pod (period, pod, log, first_line, last_line, request_lines (its "dispatch: request" lines in
the period, with those that cluster.sh left out of an index swap's log, by the count in each of its
"`+requestsLeftMessage+`" lines), longest_silence (with gap_after_s: from, to and s; a pod with no request line, as a worker, is
only silent), covers, gaps, each from, to and why: a start after the period's start or the pod's by more than
`+keptEdgeSlack.String()+`, an end before the period's or the pod's planned kill by more, a silence past
gap_after_s between a serving pod's lines, a container's restart, or, of a period with gap_after_s in which no
pod's log holds a request line, the whole period; planned, the planned restart, stop and kill
("`+keptPlannedKill+`"), each at and what, which are no gap); and taken_after_restart, each write whose
"`+keywordTookMessage+`" line came in a period that starts at a planned restart (pod, kind, id, committed_at
and taken_at, the line's time).`)
	step := fs.String("step", "", "the step directory holding the pods' logs (required)")
	periodsFile := fs.String("periods", "", "the periods' list, a file name in -step (required)")
	if err := parseCommandFlags(fs, args); err != nil {
		return err
	}
	switch {
	case fs.NArg() > 0:
		return fmt.Errorf("unexpected argument %q", fs.Arg(0))
	case *step == "" || *periodsFile == "":
		return errors.New("-step and -periods are required: the step directory and its list of periods")
	}
	path, err := stepFilePath(*step, *periodsFile)
	if err != nil {
		return fmt.Errorf("-periods: %w", err)
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("-periods: %w", err)
	}
	var periods []keptPeriod
	if err := json.Unmarshal(b, &periods); err != nil {
		return fmt.Errorf("-periods %s is no list of periods: %w", path, err)
	}
	for _, p := range periods {
		if p.Name == "" || p.Logs == "" || p.From.IsZero() || !p.To.After(p.From) {
			return fmt.Errorf("-periods %s: the period %q needs a name, a logs prefix and a from before its to", path, p.Name)
		}
	}
	rec, err := keepLines(*step, periods, filepath.Join(*step, keptLinesGzFile))
	if err != nil {
		return err
	}
	if err := writeIndentedJSON(filepath.Join(*step, keptLinesFile), rec); err != nil {
		return err
	}
	gaps := 0
	for _, c := range rec.Pods {
		if !c.Covers {
			gaps++
		}
	}
	newLogger("kept-lines").Printf("wrote %s: %d lines, %d bytes, %d compressed; %d of %d pod periods with a gap; %d writes taken after a restart",
		keptLinesGzFile, rec.Lines, rec.Bytes, rec.CompressedBytes, gaps, len(rec.Pods), len(rec.TakenAfterRestart))
	return nil
}
