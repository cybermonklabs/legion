package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// The verdicts of a reading. A reading whose input is missing is Unknown, never a pass or a 0.
const (
	Pass    = "PASS"
	Fail    = "FAIL"
	Unknown = "UNKNOWN"
)

// Reading is one of plan line 787-792's readings: what it measures, its pass rule, the value read,
// and the verdict.
type Reading struct {
	Name    string `json:"name"`
	Rule    string `json:"rule"`
	Value   string `json:"value"`
	Verdict string `json:"verdict"`
	Detail  any    `json:"detail,omitempty"`
}

// Report is report.json: the run's window, why its readings are provisional, and each reading.
type Report struct {
	Provisional string    `json:"provisional"`
	Start       time.Time `json:"start"`
	End         time.Time `json:"end"`
	TenXStart   time.Time `json:"ten_x_start"`
	TenXEnd     time.Time `json:"ten_x_end"`
	Readings    []Reading `json:"readings"`
}

// passInterval is the delivery reconcile's production interval, one repair pass each.
const passInterval = 5 * time.Minute

// repairUserAgent marks the repair step's GitHub requests (cmd/dispatch ciRepairStep).
const repairUserAgent = "envoy-dispatch-ci-repair"

// reportCmd reads a run's files in -dir and Dispatch's log, and writes report.json and report.md.
func reportCmd(args []string) error {
	fs := flag.NewFlagSet("report", flag.ContinueOnError)
	dir := fs.String("dir", "", "the run's -out directory")
	dispatchLog := fs.String("dispatch-log", "", "Dispatch's log of the run")
	askable := fs.String("askable", "", "how the askable heads were counted, named in the report")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *dir == "" {
		return errors.New("report needs -dir")
	}
	var world WorldSummary
	if err := readJSONFile(filepath.Join(*dir, "world.json"), &world); err != nil {
		return err
	}
	r := Report{Start: world.Start, End: world.End, Provisional: skewProvisional(world.Skew) + "; the askable heads are " + orUnknown(*askable)}
	at := world.Start
	for _, p := range world.Phases {
		if p.Scale >= 10 && r.TenXStart.IsZero() {
			r.TenXStart = at
		}
		at = at.Add(p.Duration)
		if p.Scale >= 10 {
			r.TenXEnd = at
		}
	}
	passes, passErr := readPasses(*dispatchLog)
	r.Readings = append(r.Readings,
		endReading(*dir),
		skewReading(world),
		callsReading(*dir, world),
		backlogReading(*dir, world, r),
		rerunReading(*dir),
		precisionReading(*dir),
		recallReading(*dir, r, passes, passErr),
		needNineReading(*dir, world),
		needTenReading(*dir),
		viewReading(*dir),
		lagReading(*dir, r),
		rigReading(*dir),
	)
	if err := writeJSON(filepath.Join(*dir, "report.json"), r); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(*dir, "report.md"), []byte(r.markdown()), 0o644)
}

func orUnknown(s string) string {
	if s == "" {
		return "UNKNOWN"
	}
	return s
}

// endReading is whether the run sent every delivery and observed its tail, from ended.json: a
// stopped run, or a directory with no ended.json, is UNKNOWN, so its report never reads as a pass.
func endReading(dir string) Reading {
	read := Reading{Name: "the run's end", Rule: "every phase and the tail ran to the end (ended.json complete)"}
	var ended struct {
		Complete bool   `json:"complete"`
		Stopped  string `json:"stopped"`
	}
	switch err := readJSONFile(filepath.Join(dir, "ended.json"), &ended); {
	case err != nil:
		read.Verdict, read.Value = Unknown, "no readable ended.json: "+err.Error()
	case !ended.Complete:
		read.Verdict, read.Value = Unknown, "stopped: "+orUnknown(ended.Stopped)
	default:
		read.Verdict, read.Value = Pass, "every phase and the tail ran"
	}
	return read
}

// skewProvisional says how the run drew the skew between related deliveries: until Step 0b
// measures production's, the reason every reading is provisional.
func skewProvisional(s SkewSummary) string {
	if s.MaxSeconds == 0 {
		return "the skew between related deliveries is UNKNOWN: world.json names none, and Step 0b has not measured production's"
	}
	return fmt.Sprintf("the skew between related deliveries is drawn, not measured: each of Step 0b's three pairs arrives 0 to %g "+
		"minutes apart, uniformly, in either order, half each, until Step 0b measures production's; the workflow run's completion "+
		"arrives on the same side of the suite's as the last check run's, so no check run arrives more than %g minutes after "+
		"either completion", s.MaxSeconds/60, s.MaxSeconds/60)
}

// skewReading is the skew the run drew between related deliveries (plan §6 Step 6, "Durations and
// skew"): until Step 0b measures production's, each of Step 0b's pairs at most 2 minutes apart, in
// both arrival orders.
func skewReading(world WorldSummary) Reading {
	read := Reading{Name: "skew between related deliveries (drawn, not measured)",
		Rule: "each of Step 0b's pairs at most 2 minutes apart, each arrival order occurring"}
	if len(world.Skew.Pairs) == 0 {
		read.Verdict, read.Value = Unknown, "world.json names no drawn skew"
		return read
	}
	ok := true
	var parts []string
	for _, p := range world.Skew.Pairs {
		ok = ok && p.BFirst > 0 && p.BFirst < p.Pairs && p.MaxSeconds <= skewMax.Seconds()
		parts = append(parts, fmt.Sprintf("%s and %s: %d pairs, %s first in %.1f %%, p50 %.1f s, p99 %.1f s, largest %.1f s",
			p.A, p.B, p.Pairs, p.B, 100*float64(p.BFirst)/float64(max(p.Pairs, 1)), p.P50Seconds, p.P99Seconds, p.MaxSeconds))
	}
	read.Value = strings.Join(parts, "; ")
	read.Verdict = verdict(ok)
	return read
}

// callsReading is plan line 787's ci_repair calls an hour against the 1,200 cap, from the
// stand-in's log of the requests marked with the repair's User-Agent, cross-checked against
// Dispatch's own counter.
func callsReading(dir string, world WorldSummary) Reading {
	read := Reading{Name: "ci_repair calls an hour", Rule: "at most 1,200 an hour (100 requests a pass, 12 passes)"}
	requests, err := readJSONL[RequestLine](filepath.Join(dir, "requests.jsonl"))
	if err != nil {
		read.Verdict, read.Value = Unknown, err.Error()
		return read
	}
	type hour struct{ Reads, Other int }
	hours := map[int]*hour{}
	for _, q := range requests {
		if q.UserAgent != repairUserAgent {
			continue
		}
		h := int(q.At.Sub(world.Start).Hours())
		if q.At.Before(world.Start) {
			h = -1
		}
		if hours[h] == nil {
			hours[h] = &hour{}
		}
		if isRead(q.Kind) {
			hours[h].Reads++
		} else {
			hours[h].Other++
		}
	}
	most := 0
	for _, h := range hours {
		most = max(most, h.Reads+h.Other)
	}
	counter := counterDelta(dir, "envoy_dispatch_github_requests_total", `caller="ci_repair"`)
	read.Value = fmt.Sprintf("busiest hour %d calls; Dispatch's counter for ci_repair over the run %s", most, counter)
	read.Detail = hours
	read.Verdict = verdict(most <= 1200)
	if len(hours) == 0 {
		read.Verdict, read.Value = Unknown, "the stand-in logged no request with the repair's User-Agent"
	}
	return read
}

func isRead(kind string) bool {
	return slices.Contains([]string{ReadCheckRun, ReadSuite, ReadSuiteRuns, ReadRun, ReadAttempt, ReadStatus}, kind)
}

// backlogReading is plan line 787's due backlog and its oldest age: at 1x the oldest due need waits
// at most 2 passes, and the 10x backlog drains within an hour after the 10x hours.
func backlogReading(dir string, world WorldSummary, r Report) Reading {
	read := Reading{Name: "due backlog", Rule: "at 1x the oldest due need waits at most 2 passes (10 minutes); after the 10x hours " +
		"the backlog is back within 2 passes of age within 1 hour"}
	backlog, err := readJSONL[Backlog](filepath.Join(dir, "backlog.jsonl"))
	if err != nil || len(backlog) == 0 || r.TenXStart.IsZero() {
		read.Verdict, read.Value = Unknown, fmt.Sprintf("backlog readings %d, %v", len(backlog), err)
		return read
	}
	var oneXOldest time.Duration
	var drained time.Time
	peak, peakDue := time.Duration(0), 0
	for _, b := range backlog {
		age := time.Duration(0)
		if b.Oldest != nil {
			age = b.At.Sub(*b.Oldest)
		}
		if b.At.Before(r.TenXStart) && !b.At.Before(world.Start) {
			oneXOldest = max(oneXOldest, age)
		}
		peak, peakDue = max(peak, age), max(peakDue, b.Due)
		if !b.At.Before(r.TenXEnd) && drained.IsZero() && age <= 2*passInterval && b.Error == "" {
			drained = b.At
		}
	}
	drainedIn := "never"
	if !drained.IsZero() {
		drainedIn = drained.Sub(r.TenXEnd).Round(time.Second).String()
	}
	read.Value = fmt.Sprintf("1x oldest %s; peak due %d, peak oldest %s; drained %s after the 10x hours",
		oneXOldest.Round(time.Second), peakDue, peak.Round(time.Second), drainedIn)
	read.Verdict = verdict(oneXOldest <= 2*passInterval && !drained.IsZero() && drained.Sub(r.TenXEnd) <= time.Hour)
	return read
}

// rerunReading is plan line 788's listings per re-run, judged per suite by the run (reruns.jsonl).
func rerunReading(dir string) Reading {
	read := Reading{Name: "listings per re-run", Rule: "none where workflow_job facts placed its runs and nothing was withheld; " +
		"one filter=latest listing where none were fed; one suite read where check_suite completed was withheld; never a listing " +
		"from attempt 1's completion"}
	lines, err := readJSONL[ReRunLine](filepath.Join(dir, "reruns.jsonl"))
	if err != nil {
		read.Verdict, read.Value = Unknown, err.Error()
		return read
	}
	judged, failed, unjudged := 0, []ReRunLine{}, 0
	for _, l := range lines {
		switch {
		case l.Pass == nil:
			unjudged++
		case *l.Pass:
			judged++
		default:
			judged++
			failed = append(failed, l)
		}
	}
	read.Value = fmt.Sprintf("%d re-run suites judged, %d failed, %d at heads no need 1-8 covers (posted, not judged)", judged, len(failed), unjudged)
	read.Detail = failed
	read.Verdict = verdict(len(failed) == 0)
	if judged == 0 {
		read.Verdict = Unknown
	}
	return read
}

// precisionReading is plan line 789's share of the repair's reads that the run owed, with the
// nothing_new share per need from Dispatch's answers counter.
func precisionReading(dir string) Reading {
	read := Reading{Name: "precision", Rule: "at least 97 % of ci_repair reads name an object the run owed"}
	reads, err := readJSONL[ReadLine](filepath.Join(dir, "reads.jsonl"))
	if err != nil || len(reads) == 0 {
		read.Verdict, read.Value = Unknown, fmt.Sprintf("%d reads, %v", len(reads), err)
		return read
	}
	owed, why := 0, map[string]int{}
	for _, r := range reads {
		if r.Owed {
			owed++
		} else {
			why[r.Why]++
		}
	}
	share := float64(owed) / float64(len(reads))
	read.Value = fmt.Sprintf("%.2f %% (%d of %d); nothing_new share by need: %s", 100*share, owed, len(reads), nothingNewShares(dir))
	read.Detail = map[string]any{"not_owed_by_why": why}
	read.Verdict = verdict(share >= 0.97)
	return read
}

// nothingNewShares is each need's nothing_new answers over its answers, from the last sample of
// envoy_dispatch_ci_repair_answers_total.
func nothingNewShares(dir string) string {
	last, ok := lastSample(dir)
	if !ok {
		return "UNKNOWN"
	}
	total, nothing := map[string]float64{}, map[string]float64{}
	needOf := regexp.MustCompile(`need="([^"]*)"`)
	for series, value := range last.Metrics {
		if !strings.HasPrefix(series, "envoy_dispatch_ci_repair_answers_total") || strings.Contains(series, `result="listed"`) {
			continue
		}
		m := needOf.FindStringSubmatch(series)
		v, err := strconv.ParseFloat(value, 64)
		if m == nil || err != nil {
			continue
		}
		total[m[1]] += v
		if strings.Contains(series, `result="nothing_new"`) {
			nothing[m[1]] += v
		}
	}
	if len(total) == 0 {
		return "UNKNOWN"
	}
	var needs []string
	for n := range total {
		needs = append(needs, n)
	}
	slices.Sort(needs)
	var parts []string
	for _, n := range needs {
		parts = append(parts, fmt.Sprintf("%s: %.0f %% of %.0f", n, 100*nothing[n]/total[n], total[n]))
	}
	return strings.Join(parts, ", ")
}

// recallReading is plan line 790: every withheld object a route owes is applied within its bound;
// a bound runs to an hour after the 10x hours where a pass between its start and its end left due
// needs unread.
func recallReading(dir string, r Report, passes []passLine, passErr error) Reading {
	read := Reading{Name: "recall", Rule: "every withheld object at an askable head is applied within its chain's bound (100 %)"}
	items, err := readJSONL[Item](filepath.Join(dir, "withheld.jsonl"))
	if err != nil {
		read.Verdict, read.Value = Unknown, err.Error()
		return read
	}
	if passErr != nil {
		read.Verdict, read.Value = Unknown, "Dispatch's pass lines: "+passErr.Error()
		return read
	}
	owed, applied, extended := 0, 0, 0
	var late []*Item
	byRoute := map[string]int{}
	for i := range items {
		it := &items[i]
		byRoute[it.Route]++
		if it.Route == "none" || it.Route == "" {
			continue
		}
		owed++
		bound := it.Bound
		for _, p := range passes {
			if p.At.After(it.Start) && p.At.Before(it.Bound) && p.Left > 0 {
				if hourAfter := r.TenXEnd.Add(time.Hour); hourAfter.After(bound) {
					bound = hourAfter
					extended++
				}
				break
			}
		}
		if it.Applied != nil && !it.Applied.After(bound) {
			applied++
		} else {
			late = append(late, it)
		}
	}
	read.Value = fmt.Sprintf("%d of %d owed objects applied within their bounds (%d bounds extended for a spent budget); by route %v",
		applied, owed, extended, byRoute)
	read.Detail = late
	read.Verdict = verdict(owed > 0 && applied == owed)
	if owed == 0 {
		read.Verdict = Unknown
	}
	return read
}

// needNineReading is plan line 791's need 9 calls by kind of head, each at most that kind's quiet
// heads times the reads D7's doubling allows in the run.
func needNineReading(dir string, world WorldSummary) Reading {
	read := Reading{Name: "need 9", Rule: "need 9's calls by kind of head, each at most that kind's quiet heads times the reads " +
		"D7's doubling allows in the run"}
	reads, err := readJSONL[ReadLine](filepath.Join(dir, "reads.jsonl"))
	if err != nil {
		read.Verdict, read.Value = Unknown, err.Error()
		return read
	}
	allowed := doublingReads(world.End.Sub(world.Start) + 90*time.Minute)
	calls := map[string]int{}
	for _, r := range reads {
		if r.Need == "9" {
			calls[r.HeadAt]++
		}
	}
	ok := true
	var parts []string
	for kind, n := range calls {
		cap := world.QuietHeads[kind] * allowed
		ok = ok && n <= cap
		parts = append(parts, fmt.Sprintf("%s %d of %d", kind, n, cap))
	}
	slices.Sort(parts)
	read.Value = fmt.Sprintf("%s (quiet heads %v, %d reads each)", strings.Join(parts, ", "), world.QuietHeads, allowed)
	read.Verdict = verdict(ok)
	if len(world.QuietHeads) == 0 {
		read.Verdict, read.Value = Unknown, "the world holds no quiet head, so need 9's bound was not exercised; "+read.Value
	}
	return read
}

// doublingReads is how many reads D7's wait allows one need in span: the first at W plus G, then
// waits of max(W, time since the origin), at most 6 hours.
func doublingReads(span time.Duration) int {
	reads, at := 1, waitW+waitG
	for {
		wait := min(max(waitW, at), longestWait)
		if at+wait > span {
			return reads
		}
		at += wait
		reads++
	}
}

// needTenReading is plan line 791's need 10: each read names a withheld workflow_run completion.
func needTenReading(dir string) Reading {
	read := Reading{Name: "need 10", Rule: "each need-10 call names a withheld workflow_run completion"}
	reads, err := readJSONL[ReadLine](filepath.Join(dir, "reads.jsonl"))
	if err != nil {
		read.Verdict, read.Value = Unknown, err.Error()
		return read
	}
	calls, owed := 0, 0
	for _, r := range reads {
		if r.Need == "10" {
			calls++
			if r.Owed {
				owed++
			}
		}
	}
	read.Value = fmt.Sprintf("%d need-10 calls, %d of them owed", calls, owed)
	read.Verdict = verdict(calls == owed)
	if calls == 0 {
		read.Verdict = Unknown
	}
	return read
}

// viewReading is plan line 792's view query time over the seeded rows, from explain's files: the
// step's own query, and the gave-up gap's query that every read of a head runs.
func viewReading(dir string) Reading {
	read := Reading{Name: "the view's query time", Rule: "the step's query and the gave-up gap's query " +
		"each under 100 ms over the seeded rows"}
	files, _ := filepath.Glob(filepath.Join(dir, "explain-*.json"))
	if len(files) == 0 {
		read.Verdict, read.Value = Unknown, "no explain file"
		return read
	}
	ok, unknown := true, false
	var parts []string
	for _, f := range files {
		var e Explain
		if err := readJSONFile(f, &e); err != nil {
			read.Verdict, read.Value = Unknown, err.Error()
			return read
		}
		ok = ok && e.Pass
		stats := e.Unknown
		if e.Statements != nil {
			stats = fmt.Sprintf("Dispatch ran it %d times, mean %.1f ms, max %.1f ms", e.Statements.Calls, e.Statements.MeanMillis, e.Statements.MaxMillis)
		}
		gaveUp := e.GaveUpUnknown
		switch {
		case e.GaveUp != nil:
			gaveUp = fmt.Sprintf("the gave-up gap's query max %.1f ms of %d runs at %s", e.GaveUp.MaxMillis, len(e.GaveUp.Runs), e.GaveUp.Head)
			ok = ok && e.GaveUp.Pass
		case gaveUp == "":
			gaveUp = "the gave-up gap's query was not timed"
			fallthrough
		default:
			unknown = true
		}
		parts = append(parts, fmt.Sprintf("%s: max %.1f ms of %d runs (%s; %s)", filepath.Base(f), e.MaxMillis, len(e.Runs), stats, gaveUp))
	}
	read.Value = strings.Join(parts, "; ")
	read.Verdict = verdict(ok)
	if unknown {
		read.Verdict = Unknown
	}
	return read
}

// lagReading is plan line 792's intake lag, back to 0 within 10 minutes after each 10x hour.
func lagReading(dir string, r Report) Reading {
	read := Reading{Name: "intake lag", Rule: "envoy_dispatch_ci_intake_lag_messages back to 0 within 10 minutes after each 10x hour"}
	samples, err := readJSONL[Sample](filepath.Join(dir, "samples.jsonl"))
	if err != nil || len(samples) == 0 || r.TenXStart.IsZero() {
		read.Verdict, read.Value = Unknown, fmt.Sprintf("%d samples, %v", len(samples), err)
		return read
	}
	ok := true
	var parts []string
	for h := r.TenXStart.Add(time.Hour); !h.After(r.TenXEnd); h = h.Add(time.Hour) {
		var zero time.Time
		for _, s := range samples {
			if s.At.Before(h) {
				continue
			}
			if lag, found := sumSeries(s, "envoy_dispatch_ci_intake_lag_messages", ""); found && lag == 0 {
				zero = s.At
				break
			}
		}
		if zero.IsZero() {
			ok = false
			parts = append(parts, fmt.Sprintf("after %s never", h.Format("15:04")))
			continue
		}
		ok = ok && zero.Sub(h) <= 10*time.Minute
		parts = append(parts, fmt.Sprintf("after %s in %s", h.Format("15:04"), zero.Sub(h).Round(time.Second)))
	}
	read.Value = strings.Join(parts, ", ")
	read.Verdict = verdict(ok)
	if len(parts) == 0 {
		read.Verdict, read.Value = Unknown, fmt.Sprintf("no whole 10x hour between %s and %s to check", r.TenXStart.Format(time.RFC3339), r.TenXEnd.Format(time.RFC3339))
	}
	return read
}

// rigReading is the rig's own health: no delivery the sender lost, and no message the intake
// parked (a parked message means a body the simulator built wrong).
func rigReading(dir string) Reading {
	read := Reading{Name: "the rig", Rule: "no delivery lost by the sender and no message parked by the intake"}
	var sends struct {
		Losses []string `json:"losses"`
	}
	if err := readJSONFile(filepath.Join(dir, "sends.json"), &sends); err != nil {
		read.Verdict, read.Value = Unknown, err.Error()
		return read
	}
	lost := len(sends.Losses)
	var parked struct {
		Parked *int `json:"parked"`
	}
	if err := readJSONFile(filepath.Join(dir, "parked.json"), &parked); err != nil || parked.Parked == nil {
		read.Verdict, read.Value = Unknown, fmt.Sprintf("%d lost; parked unknown: %v", lost, err)
		return read
	}
	read.Value = fmt.Sprintf("%d deliveries lost, %d messages parked", lost, *parked.Parked)
	if lost > 0 {
		read.Value += "; the first lost: " + sends.Losses[0]
	}
	read.Verdict = verdict(lost == 0 && *parked.Parked == 0)
	return read
}

func verdict(ok bool) string {
	if ok {
		return Pass
	}
	return Fail
}

// passLine is one of Dispatch's "dispatch ci repair: pass" log lines.
type passLine struct {
	At                        time.Time
	Due, Read, Requests, Left int
}

var passFields = regexp.MustCompile(`(time|due|read|requests|left)=("[^"]*"|\S+)`)

// readPasses reads Dispatch's pass lines from its text or JSON log.
func readPasses(path string) ([]passLine, error) {
	if path == "" {
		return nil, errors.New("no Dispatch log given")
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var passes []passLine
	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 1<<20), 1<<24)
	for scanner.Scan() {
		line := scanner.Text()
		if !strings.Contains(line, "dispatch ci repair: pass") {
			continue
		}
		var p passLine
		if strings.HasPrefix(line, "{") {
			var j struct {
				Time                      time.Time `json:"time"`
				Due, Read, Requests, Left int
			}
			if json.Unmarshal([]byte(line), &j) == nil {
				p = passLine{At: j.Time, Due: j.Due, Read: j.Read, Requests: j.Requests, Left: j.Left}
			}
		} else {
			for _, m := range passFields.FindAllStringSubmatch(line, -1) {
				v := strings.Trim(m[2], `"`)
				switch m[1] {
				case "time":
					p.At, _ = time.Parse(time.RFC3339Nano, v)
				case "due":
					p.Due, _ = strconv.Atoi(v)
				case "read":
					p.Read, _ = strconv.Atoi(v)
				case "requests":
					p.Requests, _ = strconv.Atoi(v)
				case "left":
					p.Left, _ = strconv.Atoi(v)
				}
			}
		}
		if !p.At.IsZero() {
			passes = append(passes, p)
		}
	}
	if err := scanner.Err(); err != nil {
		return nil, err
	}
	if len(passes) == 0 {
		return nil, errors.New("the log holds no repair pass line")
	}
	return passes, nil
}

// lastSample is the last sample that read Dispatch's metrics.
func lastSample(dir string) (Sample, bool) {
	samples, err := readJSONL[Sample](filepath.Join(dir, "samples.jsonl"))
	if err != nil {
		return Sample{}, false
	}
	for i := len(samples) - 1; i >= 0; i-- {
		if len(samples[i].Metrics) > 0 {
			return samples[i], true
		}
	}
	return Sample{}, false
}

// sumSeries is the sum of s's series of name whose labels hold want ("" for every series).
func sumSeries(s Sample, name, want string) (float64, bool) {
	var sum float64
	found := false
	for series, value := range s.Metrics {
		if !strings.HasPrefix(series, name) || !strings.Contains(series, want) {
			continue
		}
		if v, err := strconv.ParseFloat(value, 64); err == nil && !math.IsNaN(v) {
			sum += v
			found = true
		}
	}
	return sum, found
}

// counterDelta is name's series holding want, its last sample less its first, as text.
func counterDelta(dir, name, want string) string {
	samples, err := readJSONL[Sample](filepath.Join(dir, "samples.jsonl"))
	if err != nil {
		return "UNKNOWN"
	}
	var first, last float64
	seen := false
	for _, s := range samples {
		if v, ok := sumSeries(s, name, want); ok {
			if !seen {
				first, seen = v, true
			}
			last = v
		}
	}
	if !seen {
		return "UNKNOWN"
	}
	return strconv.FormatFloat(last-first, 'f', 0, 64)
}

func readJSONFile(path string, v any) error {
	b, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	return json.Unmarshal(b, v)
}

func readJSONL[T any](path string) ([]T, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var out []T
	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 1<<20), 1<<26)
	for scanner.Scan() {
		var v T
		if err := json.Unmarshal(scanner.Bytes(), &v); err != nil {
			return nil, fmt.Errorf("%s: %w", path, err)
		}
		out = append(out, v)
	}
	return out, scanner.Err()
}

// markdown is report.md: the provisional note, then one row a reading.
func (r Report) markdown() string {
	var b strings.Builder
	fmt.Fprintf(&b, "# W2-E4 Step 6: ci_repair at 10x (provisional)\n\nRun %s to %s; 10x %s to %s.\n\nProvisional: %s.\n\n",
		r.Start.Format(time.RFC3339), r.End.Format(time.RFC3339), r.TenXStart.Format(time.RFC3339), r.TenXEnd.Format(time.RFC3339), r.Provisional)
	b.WriteString("| Reading | Pass rule | Value | Verdict |\n|---|---|---|---|\n")
	for _, reading := range r.Readings {
		fmt.Fprintf(&b, "| %s | %s | %s | %s |\n", reading.Name, reading.Rule, strings.ReplaceAll(reading.Value, "|", "/"), reading.Verdict)
	}
	return b.String()
}
