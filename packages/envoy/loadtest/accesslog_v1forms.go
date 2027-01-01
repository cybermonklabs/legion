package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"
)

const (
	largeListIssues  = 5000
	fewReads         = 100
	formEvery        = 10 * time.Second
	largeListEvery   = time.Minute
	everyIssueEvery  = 2 * time.Minute
	priorityListRate = 1.0
	v1RouteRate      = 4.98
)

type v1FormRow struct {
	issueListRow
	paged      bool
	everyIssue bool
	readers    int
	template   listForm
	issues     int64
	sent       int
	whole      int
	wrongReads int
	wrong      []string
	slowestMs  int64
	bytes      int64
	gap        time.Duration
	every      time.Duration
}

func (r *v1FormRow) large() bool { return !r.paged && r.issues > largeListIssues }

type v1Rule struct {
	name  string
	fails []string
}

func (r *v1Rule) fail(format string, args ...any) {
	r.fails = append(r.fails, fmt.Sprintf(format, args...))
}

type v1FormsReport struct {
	from, lastFrom, to time.Time
	route, last        issueListRow
	forms              []v1FormRow
	lines, readerLines []accessLine
	rules              []v1Rule
	notes              []string
	cores              postgresCores
	coresWhy           string
	sharedPool         int
}

type summaryReads struct {
	Count int           `json:"count"`
	Whole *wholeSummary `json:"whole"`
}

func readSummaryReads(path string) (map[string]summaryReads, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var summary struct {
		Requests struct {
			Routes map[string]summaryReads `json:"routes"`
		} `json:"requests"`
	}
	if err := json.Unmarshal(b, &summary); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return summary.Requests.Routes, nil
}

func readFormCounts(path string) (map[string]int64, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	counts := map[string]int64{}
	for line := range strings.Lines(string(b)) {
		form, text, _ := strings.Cut(strings.TrimSuffix(line, "\n"), "\t")
		count, err := strconv.ParseInt(text, 10, 64)
		if err != nil {
			return nil, fmt.Errorf("%s: the count of %q: %w", path, form, err)
		}
		counts[form] = count
	}
	return counts, nil
}

func v1RowOf(rt route, lines []accessLine, sent summaryReads, issues int64, from, to time.Time) v1FormRow {
	r := v1FormRow{issueListRow: issueListRowOf(rt.Caller, lines, sent.Count), readers: rt.Readers, template: templateForm(rt.Template),
		issues: issues, sent: sent.Count, every: formEvery}
	r.Faults += r.Left
	_, query, _ := strings.Cut(rt.Template, "?")
	r.paged = strings.Contains("&"+query, "&limit=")
	r.everyIssue = query == "" || query == "order=rank"
	switch {
	case !r.paged && r.everyIssue:
		r.every = everyIssueEvery
	case r.large():
		r.every = largeListEvery
	}
	starts := []time.Time{from, to}
	for _, l := range lines {
		starts = append(starts, l.started())
		r.slowestMs, r.bytes = max(r.slowestMs, l.judgedMs()), max(r.bytes, l.Bytes)
	}
	slices.SortFunc(starts, time.Time.Compare)
	for at := range starts[1:] {
		r.gap = max(r.gap, starts[at+1].Sub(starts[at]))
	}
	if sent.Whole == nil {
		return r
	}
	for count, reads := range sent.Whole.Counts {
		if count == issues {
			r.whole = reads
			continue
		}
		r.wrongReads += reads
		r.wrong = append(r.wrong, fmt.Sprintf("%d reads hold %d issues where SQL counts %d", reads, count, issues))
	}
	for why, reads := range sent.Whole.Wrong {
		r.wrongReads += reads
		r.wrong = append(r.wrong, fmt.Sprintf("%d reads: %s", reads, why))
	}
	slices.Sort(r.wrong)
	return r
}

func v1FormsReportOf(lines []accessLine, mix *routeMix, sent map[string]summaryReads, counts map[string]int64, from, to time.Time) (v1FormsReport, error) {
	rep := v1FormsReport{from: from, to: to, lastFrom: to.Add(-lastSpan)}
	if rep.lastFrom.Before(from) {
		rep.lastFrom = from
	}
	byForm := map[string][]accessLine{}
	for _, l := range lines {
		if form, ok := issueListFormOf(l.UserAgent); ok && l.routeKey() == issueListV1Route && !l.started().Before(from) {
			byForm[form] = append(byForm[form], l)
		}
	}
	offered := 0
	var last []accessLine
	for _, rt := range mix.Routes {
		if rt.form == nil || !rt.form.whole {
			return rep, fmt.Errorf("route mix %s: %s names no %s. -v1-forms requires %s rows with %s or %s before %s."+
				" The load test checks response keys and records the issue count",
				mix.Source, rt.Name, wholeWord, issueListV1Route, encodingIdentity, encodingGzip, wholeWord)
		}
		issues, counted := counts[rt.Caller]
		if !counted {
			return rep, fmt.Errorf("-counts holds no count of the form %s", rt.Caller)
		}
		of := byForm[rt.Caller]
		rep.forms = append(rep.forms, v1RowOf(rt, of, sent[rt.Name], issues, from, to))
		if rt.Readers > 0 {
			rep.readerLines = append(rep.readerLines, of...)
			continue
		}
		rep.lines = append(rep.lines, of...)
		offered += sent[rt.Name].Count
	}
	for _, l := range rep.lines {
		if !l.started().Before(rep.lastFrom) {
			last = append(last, l)
		}
	}
	rep.route, rep.last = issueListRowOf(issueListV1Route, rep.lines, offered), issueListRowOf(issueListV1Route, last, -1)
	rep.route.Faults += rep.route.Left
	rep.last.Faults += rep.last.Left
	rep.judge()
	return rep, nil
}

func (rep *v1FormsReport) judge() {
	route := v1Rule{name: "the route over the window: p95 at most 300 ms, p99 at most 1 s, at most 1 in 1,000 answered 5xx or ended early"}
	rep.route.judge()
	route.fails = rep.route.Failures
	lastRule := v1Rule{name: "the route over the window's last 5 minutes, on the same limits"}
	rep.last.judge()
	lastRule.fails = rep.last.Failures
	large := v1Rule{name: "each read of a whole list of more than 5,000 issues: no 5xx and no early end"}
	few := v1Rule{name: "each form of fewer than 100 reads: a median of at most 300 ms, and every read whole with its first byte within 1 s"}
	many := v1Rule{name: "each form of 100 reads or more: the route's limits, and no read cut short that the server's lines call whole"}
	body := v1Rule{name: "each body that closed: every key once, and as many issues as SQL counts"}
	readers := v1Rule{name: "the readers of the last 5 minutes: every read whole with its first byte within 1 s"}
	load := v1Rule{name: "the load: the route at 4.98 requests a second or more, the lists of one priority at 1, and each form as often as its list's size asks"}

	priorityReads := 0
	for i := range rep.forms {
		r := &rep.forms[i]
		if r.readers > 0 {
			r.judgeEach(&readers)
			if r.Completed < r.readers {
				readers.fail("%s: %d reads of %d readers", r.Route, r.Completed, r.readers)
			}
			continue
		}
		for _, why := range r.wrong {
			body.fail("%s: %s", r.Route, why)
		}
		if r.large() && r.Faults > 0 {
			large.fail("%s: %d of %d reads", r.Route, r.Faults, r.Completed)
		}
		if unseen := r.sent - r.whole - r.wrongReads - r.Faults; r.Completed >= fewReads && unseen > 0 {
			many.fail("%s: %d of %d reads did not end whole, and no line of the server says so", r.Route, unseen, r.sent)
		}
		if r.Completed < fewReads {
			r.judgeEach(&few)
			if r.P50Ms > limitP95Ms {
				few.fail("%s: median %d ms", r.Route, r.P50Ms)
			}
			if r.P95Ms > limitP95Ms {
				rep.notes = append(rep.notes, fmt.Sprintf("%s: p95 %d ms over %d reads, too few to judge it by: name its cause", r.Route, r.P95Ms, r.Completed))
			}
		} else if r.judge(); len(r.Failures) > 0 {
			many.fail("%s: %s", r.Route, strings.Join(r.Failures, "; "))
			if len(route.fails) == 0 && (r.P95Ms > limitP95Ms || r.P99Ms > limitP99Ms) {
				rep.notes = append(rep.notes, fmt.Sprintf("%s: p95 %d ms and p99 %d ms, where the route meets both: the run passes with that miss only on the architect's answer that the form is left", r.Route, r.P95Ms, r.P99Ms))
			}
		}
		switch {
		case r.template.priorityList && !r.paged:
			priorityReads += r.Completed
		case r.gap > r.every:
			load.fail("%s: %.1f s between two reads, over %g s", r.Route, r.gap.Seconds(), r.every.Seconds())
		}
	}
	window := rep.to.Sub(rep.from).Seconds()
	if rate := float64(rep.route.Offered) / window; rate < v1RouteRate {
		load.fail("%s: %.2f a second", issueListV1Route, rate)
	}
	if rate := float64(priorityReads) / window; rate < limitServedShare*priorityListRate {
		load.fail("the lists of one priority: %.2f a second", rate)
	}
	rep.rules = []v1Rule{route, lastRule, large, few, many, body, readers, load}
}

func (r *v1FormRow) judgeEach(rule *v1Rule) {
	if r.Completed == 0 {
		rule.fail("%s: %s", r.Route, unmeasured)
		return
	}
	if r.whole < r.sent {
		rule.fail("%s", strings.Join(append([]string{fmt.Sprintf("%s: %d of %d reads whole", r.Route, r.whole, r.sent)}, r.wrong...), ", "))
	}
	if r.slowestMs > limitP99Ms {
		rule.fail("%s: a first byte after %d ms", r.Route, r.slowestMs)
	}
}

func waitsOf(lines []accessLine) percentiles {
	waits := make([]int64, len(lines))
	for i, l := range lines {
		waits[i] = l.DBWaitMs
	}
	return percentilesOf(waits)
}

func streamsUnderWay(lines []accessLine) int {
	var spans []lineSpan
	for _, l := range lines {
		if l.Streamed {
			spans = append(spans, lineSpan{l.started(), l.At})
		}
	}
	return mostAtOnce(spans)
}

func (rep *v1FormsReport) write(w io.Writer) error {
	var md markdown
	md.line("## GET /api/v1/issues\n")
	md.line("The reads that started in the window, each read to its end, the readers of the last 5 minutes apart. A line is judged to its `first_byte_ms` where it carries one, which it does where the server read a row after that byte, so where the list took more than one block, and to its `elapsed_ms` otherwise. `5xx and early ends` counts the lines of status 500 or more, those with `aborted=true` and those of status 499, since no client of the run closes a request.\n")
	md.header("span", "offered", "completed", "server ms p50 / p95 / p99", "db_ms p50 / p95 / p99", "5xx and early ends")
	for _, row := range []struct {
		span string
		issueListRow
	}{{"the window", rep.route}, {"its last 5 minutes", rep.last}} {
		md.row(row.span, row.offeredCell(), strconv.Itoa(row.Completed), row.judgedCell(), row.DBMs.cell(), strconv.Itoa(row.Faults))
	}

	md.line("\n## The forms\n")
	md.line("`whole` counts the reads whose body closed and held each key once and as many issues as SQL counts for the form's filters (a page, its `total` and its share of it). `full ms` is the time to the last byte of a list that streamed more than one block, and `body bytes` the largest answer. `longest gap` is the longest time between two reads' starts.\n")
	md.header("form", "issues by SQL", "offered", "completed", "server ms p50 / p95 / p99", "to first byte / last byte", "slowest", "db_ms p50 / p95 / p99", "full ms p50 / p95 / p99", "body bytes", "5xx and early ends", "whole", "longest gap")
	for i := range rep.forms {
		r := &rep.forms[i]
		full, gap := "-", fmt.Sprintf("%.1f s", r.gap.Seconds())
		if r.ToFirstByte > 0 {
			full = r.ElapsedMs.cell()
		}
		if r.readers > 0 {
			gap = "-"
		}
		md.row("`"+r.Route+"`", strconv.FormatInt(r.issues, 10), strconv.Itoa(r.sent), strconv.Itoa(r.Completed), r.judgedCell(),
			fmt.Sprintf("%d / %d", r.ToFirstByte, r.Completed-r.ToFirstByte), strconv.FormatInt(r.slowestMs, 10), r.DBMs.cell(), full,
			strconv.FormatInt(r.bytes, 10), strconv.Itoa(r.Faults), strconv.Itoa(r.whole), gap)
	}

	var before, last []accessLine
	for _, l := range rep.lines {
		if l.started().Before(rep.lastFrom) {
			before = append(before, l)
		} else {
			last = append(last, l)
		}
	}
	md.line("\n## The wait for a connection\n")
	md.header("reads", "completed", "db_wait_ms p50 / p95 / p99")
	for _, row := range []struct {
		name  string
		lines []accessLine
	}{{"the route's other reads before the last 5 minutes", before}, {"the route's other reads in the last 5 minutes", last}, {"the readers' own", rep.readerLines}} {
		md.row(row.name, strconv.Itoa(len(row.lines)), waitsOf(row.lines).cell())
	}

	md.line("\n## The streams' cost\n")
	md.line("The shared pool has %s.\n", sharedPoolText(rep.sharedPool))
	md.header("reads", "most streamed lists under way at one time", "most holding a connection at one time", "longest `stream_hold_ms`")
	for _, row := range []struct {
		name  string
		lines []accessLine
	}{{"the route's other reads", rep.lines}, {"the readers' own", rep.readerLines}, {"together", slices.Concat(rep.lines, rep.readerLines)}} {
		holds := streamHoldsOf(row.lines)
		md.row(row.name, strconv.Itoa(streamsUnderWay(row.lines)), strconv.Itoa(holds.Most), strconv.FormatInt(holds.LongestMs, 10))
	}
	if rep.coresWhy == "" {
		md.line("\nPostgres's cores: a mean of %.2f over %d samples, and a highest 1-minute mean of %.2f.", rep.cores.Mean, rep.cores.Samples, rep.cores.HighestMinute)
	} else {
		md.line("\nPostgres's cores are not known: %s.", rep.coresWhy)
	}

	md.line("\n## The verdict\n")
	failed := 0
	for _, rule := range rep.rules {
		if len(rule.fails) == 0 {
			md.line("PASS: %s", rule.name)
			continue
		}
		failed++
		md.line("FAIL: %s: %s", rule.name, strings.Join(rule.fails, "; "))
	}
	for _, note := range rep.notes {
		md.line("NOTE: %s", note)
	}
	var verdict error
	if failed > 0 {
		verdict = fmt.Errorf("%d of %d rules of the /api/v1 issue list fail", failed, len(rep.rules))
		md.line("\nFAIL: %v.", verdict)
	} else {
		md.line("\nPASS: every one of %d rules of the /api/v1 issue list holds.", len(rep.rules))
	}
	_, err := io.WriteString(w, md.String())
	return errors.Join(verdict, err)
}

func (r *issueListRow) judgedCell() string {
	return percentiles{N: r.Completed, P50: r.P50Ms, P95: r.P95Ms, P99: r.P99Ms}.cell()
}
