package main

import (
	"bufio"
	"cmp"
	"fmt"
	"io"
	"math"
	"net/http"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
)

const (
	measureClosesCount   = "closes.count"
	measureClosesP50     = "closes.p50"
	measureClosesP95     = "closes.p95"
	measureClosesP99     = "closes.p99"
	measureClosesSlowest = "closes.slowest"
	measureCloses5xx     = "closes.5xx_rate"
	measureClosesNoEvent = "closes.without_event"
	measureClosesRefused = "closes.refused"
	measureClosesGitHub  = "closes.github_reads"
)

const (
	closesP95LimitS     = 0.5
	closesP99LimitS     = 2
	gitHubCallsField    = "github_calls"
	closesOtherChanges  = "The rest of the requests of `" + mixBoardMoveRoute + "` is sent as the day's other changes of an issue."
	closesCountedAsWhat = "A close is a request that answered 200 and wrote `" + evIssueClosed + "`, timed at the replay."
)

func (s mixCloseSent) closed() bool { return s.Status == http.StatusOK && s.Events > 0 }

type reportCloses struct {
	Fault        string          `json:"fault,omitempty"`
	Unmeasured   string          `json:"unmeasured,omitempty"`
	Share        float64         `json:"share"`
	ShareOf      string          `json:"share_of,omitempty"`
	Planned      float64         `json:"planned"`
	Sent         int             `json:"sent"`
	Closed       int             `json:"closed"`
	P50S         *float64        `json:"p50_s,omitempty"`
	P95S         *float64        `json:"p95_s,omitempty"`
	P99S         *float64        `json:"p99_s,omitempty"`
	SlowestS     *float64        `json:"slowest_s,omitempty"`
	Failed       int             `json:"failed"`
	WithoutEvent int             `json:"without_event"`
	Refused      map[string]int  `json:"refused,omitempty"`
	GitHubReads  *int            `json:"github_reads,omitempty"`
	GitHubUnread string          `json:"github_unread,omitempty"`
	GitHubShare  *float64        `json:"production_github_share,omitempty"`
	Slow         []mixCloseSent  `json:"over_2s,omitempty"`
	Run          *mixCloseRecord `json:"run,omitempty"`
}

func (in judgeInput) closesReport() *reportCloses {
	agents, _, why := in.agentsPlan()
	switch {
	case why != "" && in.Closes == nil:
		return nil
	case why != "":
		return &reportCloses{Fault: why}
	}
	if err := agents.Closes.check(); err != nil {
		return &reportCloses{Fault: fmt.Sprintf("%s: %v", in.Plan.Name, err)}
	}
	c := agents.Closes
	out := &reportCloses{Share: c.Share, ShareOf: c.text(), GitHubShare: c.GitHubShare, Refused: map[string]int{}}
	if c.Share == 0 {
		out.Unmeasured = "the mix file says that the run sends no close of an issue: this decides nothing about the run at ten times"
		return out
	}
	perSecond, err := in.Plan.Doc.plannedCloses(in.Load.MixChanges, cmp.Or(in.Load.Share, 1))
	switch {
	case err != nil:
		out.Fault = err.Error()
		return out
	case perSecond == 0:
		return nil
	case in.Load.WindowSeconds <= 0:
		out.Fault = "the run names no measured window"
		return out
	}
	out.Planned = perSecond * in.Load.WindowSeconds
	if in.Closes == nil {
		out.GitHubUnread = "the run sent no close"
		return out
	}
	run := *in.Closes
	sent := run.Sent
	run.Sent = nil
	out.Run, out.Sent, out.GitHubUnread = &run, len(sent), run.GitHubUnread
	if run.EventsUnread != "" {
		out.Unmeasured = "the events that the closes wrote were not read: " + run.EventsUnread
	}
	reads, unread := 0, 0
	var seconds []float64
	for _, s := range sent {
		switch {
		case s.closed():
			seconds = append(seconds, s.LatencyMs/1000)
		case s.Status == http.StatusOK:
			out.WithoutEvent++
		case s.Status == 0 || s.Status/100 == 5:
			out.Failed++
		default:
			out.Refused[strings.TrimSpace(fmt.Sprintf("%d %s", s.Status, s.Code))]++
		}
		if s.LatencyMs/1000 > closesP99LimitS {
			out.Slow = append(out.Slow, s)
		}
		switch {
		case s.GitHubCalls == nil:
			unread++
		case *s.GitHubCalls > 0:
			reads++
		}
	}
	slices.SortFunc(out.Slow, func(a, b mixCloseSent) int { return cmp.Compare(b.LatencyMs, a.LatencyMs) })
	if out.Closed = len(seconds); out.Closed > 0 {
		slices.Sort(seconds)
		out.P50S, out.P95S, out.P99S = new(nearestRank(seconds, 0.5)), new(nearestRank(seconds, 0.95)), new(nearestRank(seconds, 0.99))
		out.SlowestS = new(seconds[len(seconds)-1])
	}
	switch {
	case out.GitHubUnread != "" || len(sent) == 0:
	case unread == len(sent):
		out.GitHubUnread = "no request line of a close in the Dispatch pods' logs has the field " + gitHubCallsField
	default:
		out.GitHubReads = &reads
		if unread > 0 {
			out.GitHubUnread = fmt.Sprintf("%d of the %d closes have no request line with the field %s", unread, len(sent), gitHubCallsField)
		}
	}
	return out
}

func (c *reportCloses) refusedText() string {
	var codes []string
	for _, code := range sortedKeys(c.Refused) {
		codes = append(codes, fmt.Sprintf("%d of %s", c.Refused[code], code))
	}
	return strings.Join(codes, ", ")
}

func (c *reportCloses) productionsReads() string {
	if c.GitHubShare == nil {
		return "production's share is not known: the mix file was made without -" + mixClosesGitHubFlag
	}
	return fmt.Sprintf("production's share is %.4g%%", 100**c.GitHubShare)
}

func (in judgeInput) closeMeasures() []measure {
	c := in.closesReport()
	if c == nil {
		return nil
	}
	fewest := max(0, c.Planned-plannedCountDeviations*math.Sqrt(c.Planned))
	count := measure{ID: measureClosesCount, Unit: unitCount, Comparison: compareAtLeast, Gated: true, State: measureFail, Reason: c.Fault}
	switch {
	case c.Fault != "":
		return []measure{count}
	case c.Unmeasured != "":
		count.State, count.Reason = measureUnmeasured, c.Unmeasured
		return []measure{count}
	}
	count.Value, count.Limit = new(float64(c.Closed)), &fewest
	if float64(c.Closed) >= fewest {
		count.State = measurePass
	}
	count.Reason = fmt.Sprintf("%d requests to close an issue were sent, and %d answered 200 and wrote %s; %.1f are planned, since %s; the fewest is %.1f - %d × √%.1f = %.1f",
		c.Sent, c.Closed, evIssueClosed, c.Planned, c.ShareOf, c.Planned, plannedCountDeviations, c.Planned, fewest)
	timed := func(id string, value *float64, limit float64) measure {
		if value == nil {
			return measure{ID: id, Unit: unitSeconds, Limit: &limit, Comparison: compareAtMost, Gated: true, State: measureUnmeasured, Reason: "the run closed no issue"}
		}
		m := atMostMeasure(id, *value, limit, unitSeconds)
		m.Reason = fmt.Sprintf("over %d closes, timed at the replay", c.Closed)
		return m
	}
	reported := func(id string, value *float64, unit, reason string) measure {
		if value == nil {
			return unmeasuredReport(id, unit, reason)
		}
		m := diagnostic(id, *value, unit)
		m.Reason = reason
		return m
	}
	p99 := timed(measureClosesP99, c.P99S, closesP99LimitS)
	if above := c.Closed - int(math.Ceil(0.99*float64(c.Closed))); c.Closed > 0 {
		p99.Reason = fmt.Sprintf("this p99 rests on %d closes, of which %d were slower; timed at the replay", c.Closed, above)
	}
	failed := measure{ID: measureCloses5xx, Unit: unitRatio, Limit: new(errorShareLimitFamily), Comparison: compareAtMost, Gated: true, State: measureUnmeasured, Reason: "the run sent no close"}
	if c.Sent > 0 {
		failed = atMostMeasure(measureCloses5xx, float64(c.Failed)/float64(c.Sent), errorShareLimitFamily, unitRatio)
		failed.Reason = fmt.Sprintf("%d of %d requests to close an issue had a 5xx answer or none", c.Failed, c.Sent)
	}
	without := atMostMeasure(measureClosesNoEvent, float64(c.WithoutEvent), 0, unitCount)
	without.Reason = fmt.Sprintf("the requests to close an issue that answered 200 and wrote no %s", evIssueClosed)
	refused := reported(measureClosesRefused, new(float64(c.Sent-c.Closed-c.WithoutEvent-c.Failed)), unitCount, joinReasons("the requests to close an issue that Dispatch refused, by code", c.refusedText()))
	var reads *float64
	if c.GitHubReads != nil {
		reads = new(float64(*c.GitHubReads))
	}
	return []measure{count, reported(measureClosesP50, c.P50S, unitSeconds, "timed at the replay"),
		timed(measureClosesP95, c.P95S, closesP95LimitS), p99, reported(measureClosesSlowest, c.SlowestS, unitSeconds, "timed at the replay"), failed, without, refused,
		reported(measureClosesGitHub, reads, unitCount, joinReasons(c.GitHubUnread, fmt.Sprintf("of %d requests to close an issue, those whose request line has %s over 0", c.Sent, gitHubCallsField), c.productionsReads()))}
}

func renderClosesMarkdown(b *strings.Builder, c *reportCloses) {
	if c == nil {
		return
	}
	fmt.Fprint(b, "\n## The closes of issues\n\n")
	if why := cmp.Or(c.Fault, c.Unmeasured); why != "" {
		fmt.Fprintf(b, "%s.\n", why)
		return
	}
	seconds := func(v *float64) string {
		if v == nil {
			return "none"
		}
		return fmt.Sprintf("%.3f s", *v)
	}
	reads := "not known"
	if c.GitHubReads != nil {
		reads = strconv.Itoa(*c.GitHubReads)
	}
	fmt.Fprintf(b, "%s %s\n\n", closesCountedAsWhat, closesOtherChanges)
	fmt.Fprint(b, "| closes | planned | p50 | p95 | p99 | slowest | 5xx or no answer | answered 200 with no event | refused | read GitHub |\n| --- | --- | --- | --- | --- | --- | --- | --- | --- | --- |\n")
	fmt.Fprintf(b, "| %d | %.1f | %s | %s | %s | %s | %d | %d | %s | %s |\n\n", c.Closed, c.Planned, seconds(c.P50S), seconds(c.P95S), seconds(c.P99S), seconds(c.SlowestS),
		c.Failed, c.WithoutEvent, mdEscape(cmp.Or(c.refusedText(), "0")), reads)
	fmt.Fprintf(b, "The p99 rests on %d closes. %s.\n", c.Closed, upperFirst(joinReasons(c.productionsReads(), c.GitHubUnread)))
	fmt.Fprintf(b, "%s.\n", upperFirst(c.ShareOf))
	if run := c.Run; run != nil {
		of := "the seed's closed issues"
		if !run.ClosedFrom.IsZero() {
			of = fmt.Sprintf("the issues closed from %s to %s in the copy's time, the last full week before its snapshot", run.ClosedFrom.UTC().Format(time.RFC3339), run.ClosedTo.UTC().Format(time.RFC3339))
		}
		fmt.Fprintf(b, "\nEach close takes an open issue like one of %s. Dry runs before the window: %d.\n\n", of, run.DryRuns)
		fmt.Fprint(b, "| issues | count | with an open question | documents and files p50 | p95 | p99 | most |\n| --- | --- | --- | --- | --- | --- | --- |\n")
		for _, row := range []struct {
			name string
			mixCloseSizes
		}{{"that production closed", run.Closed}, {"that the run held for its closes", run.Held}} {
			d := row.Documents
			fmt.Fprintf(b, "| %s | %d | %d | %g | %g | %g | %g |\n", row.name, d.N, row.OpenQuestions, d.P50, d.P95, d.P99, d.Max)
		}
		if len(run.LeftOut) > 0 {
			fmt.Fprint(b, "\n| the dry run's refusal | issues left out |\n| --- | --- |\n")
			for _, code := range sortedKeys(run.LeftOut) {
				fmt.Fprintf(b, "| %s | %d |\n", mdCell(code), run.LeftOut[code])
			}
		}
	}
	if len(c.Slow) > 0 {
		fmt.Fprint(b, "\n| request to close over 2 s | time | answer | documents and files | GitHub calls |\n| --- | --- | --- | --- | --- |\n")
		for _, s := range c.Slow {
			calls := "not known"
			if s.GitHubCalls != nil {
				calls = strconv.Itoa(*s.GitHubCalls)
			}
			fmt.Fprintf(b, "| %s | %.3f s | %s | %d | %s |\n", mdCell(s.Key), s.LatencyMs/1000, mdCell(fmt.Sprintf("%d %s", s.Status, s.Code)), s.Documents, calls)
		}
	}
}

func upperFirst(s string) string { return strings.ToUpper(s[:1]) + s[1:] }

func readStepCloses(step string, sum summary) (*mixCloseRecord, error) {
	if sum.Mix == nil || sum.Mix.Closes == nil {
		return nil, nil
	}
	rec := *sum.Mix.Closes
	rec.Sent = slices.Clone(rec.Sent)
	logs, err := filepath.Glob(filepath.Join(step, finalLogPrefix+"*"+finalLogSuffix))
	if err != nil {
		return nil, err
	}
	if len(logs) == 0 {
		rec.GitHubUnread = "the step holds no " + finalLogPrefix + "<pod>" + finalLogSuffix + ", whose request lines have the field " + gitHubCallsField
		return &rec, nil
	}
	byKey := map[string]*mixCloseSent{}
	for i := range rec.Sent {
		byKey[rec.Sent[i].Key] = &rec.Sent[i]
	}
	for _, path := range logs {
		f, err := openStepLog(path)
		if err != nil {
			return nil, fmt.Errorf("the closes' request lines: %w", err)
		}
		err = readCloseCalls(f, byKey)
		_ = f.Close()
		if err != nil {
			return nil, fmt.Errorf("the closes' request lines: %s: %w", path, err)
		}
	}
	return &rec, nil
}

func closedAt(method, route string) bool {
	return mixCloseFields[mixKey{method, route}] != "" || method == http.MethodPatch && route == "/api/v2/issues/{key}"
}

func readCloseCalls(r io.Reader, byKey map[string]*mixCloseSent) error {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 1<<16), 1<<20)
	for sc.Scan() {
		text := strings.TrimSpace(sc.Text())
		if !strings.Contains(text, accesslog.Message) || !strings.Contains(text, gitHubCallsField) {
			continue
		}
		fields, err := parseLineFields(text)
		if err != nil {
			continue
		}
		line, err := requestLineOf(time.Time{}, fields)
		if err != nil || !closedAt(line.Method, line.Route) {
			continue
		}
		key, _, _ := strings.Cut(strings.TrimPrefix(line.Path, line.Route[:strings.Index(line.Route, "{key}")]), "/")
		sent := byKey[key]
		if sent == nil {
			continue
		}
		i := slices.IndexFunc(fields, func(f lineField) bool { return f.Key == gitHubCallsField })
		if i < 0 {
			continue
		}
		if calls, err := strconv.Atoi(fields[i].Value); err == nil {
			sent.GitHubCalls = &calls
		}
	}
	return sc.Err()
}
