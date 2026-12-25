package main

import (
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/loadtest/githubfake"
)

const (
	historyReasonNotRecorded = "not_recorded"
	historyUnreadableCode    = "GITHUB_UNREADABLE"
	historyFillOff           = "off"
	historyFillAtMinute      = "at-minute:"
	historyExamples          = 5
)

const (
	measureHistoryCountFormat     = "results.history.%s"
	measureHistoryCounts          = "results.history.counts"
	measureCompleteReadsFormat    = "results.complete_reads.%s"
	measureCompleteReadsCalls     = "results.complete_reads.github_calls"
	measureCompleteReadsNotKnown  = "results.complete_reads.not_known"
	measureGetNonComparisonSends  = "results.get.non_comparison_sends"
	measureGetSendsFormat         = "results.get.sends.%s"
	measureAnswersCIUnreadWhole   = "results.answers.ci_unread_whole_heads"
	measureAnswersDifferFromMain  = "results.answers.differ_from_main"
	measureResultsStaleNo         = "results.stale_no"
	measureResultsWithheld        = "results.withheld"
	measureResultsRefusedWrite    = "results.refused_write"
	measureResultsMovesNoReused   = "results.moves.no_reused"
	measureResultsFill            = "results.fill"
	measureResultsSendsFormat     = "results.sends.%s"
	historyCountsLimit            = 1
	historyCompleteReadsLeast     = 1
	historyFixedComparisonAllowed = "a comparison of two fixed commits as per_page=1&page=2, or the App's token"
)

var historyGetSendDependencies = []string{
	githubfake.DependencyCI, githubfake.DependencyCommitPulls, githubfake.DependencyDefaultBranch,
	githubfake.DependencyMergeState, githubfake.DependencyCommitMessages, githubfake.DependencyOnBranch,
}

var historySendCallers = []struct{ line, caller string }{
	{"intake", "webhook_intake"}, {"get_comparisons", githubResultsCaller},
	{"fill", "results_history_fill"}, {"repair", "results_repair"},
}

func resultsHistoryMeasures(in judgeInput) []measure {
	h := in.ResultsHistory
	if h == nil {
		return nil
	}
	var out []measure
	if h.FillOnly {
		out = append(out, h.fillMeasure(in.Measured))
	} else {
		out = append(out, h.countMeasures()...)
		out = append(out, h.completeReadMeasures()...)
		out = append(out, h.nonComparisonMeasure())
		out = append(out, h.getSendMeasures()...)
		out = append(out, h.ciUnreadMeasure(), h.differFromMainMeasure(), h.staleNoMeasure(), h.withheldMeasure(),
			h.refusedWriteMeasure(), h.movesMeasure(), h.fillMeasure(in.Measured))
	}
	out = append(out, h.sendsMeasures(in.Window)...)
	if h.Unread != "" {
		for i := range out {
			out[i].State, out[i].Reason, out[i].Value, out[i].Basis = measureUnmeasured, h.Unread, nil, nil
		}
	}
	return out
}

func historyReported(id string, value *float64, reason string) measure {
	if value == nil {
		return measure{ID: id, Unit: unitCount, State: measureUnmeasured, Reason: reason}
	}
	v := *value
	return measure{ID: id, Value: &v, Unit: unitCount, State: measurePass, Reason: reason}
}

func historyGated(id string, limit float64, compare measureComparison, value *float64, reason string) measure {
	l := limit
	m := measure{ID: id, Unit: unitCount, Limit: &l, Comparison: compare, Gated: true, State: measureUnmeasured, Reason: reason}
	if value == nil {
		return m
	}
	v := *value
	m.Value, m.State = &v, measurePass
	if (compare == compareAtMost && v > limit) || (compare == compareAtLeast && v < limit) {
		m.State = measureFail
	}
	return m
}

func historyCount(n int) *float64 { return new(float64(n)) }

func historyNoFile(file string) string { return "the step holds no " + file }

func historyExamplesOf(items []string) string {
	if len(items) <= historyExamples {
		return strings.Join(items, "; ")
	}
	return strings.Join(items[:historyExamples], "; ") + fmt.Sprintf("; and %d more", len(items)-historyExamples)
}

type historyVerdict struct {
	violations, unknown []string
	none                string
	passed              string
}

func (v historyVerdict) measure(id string) measure {
	switch {
	case len(v.violations) > 0:
		return historyGated(id, 0, compareAtMost, historyCount(len(v.violations)), historyExamplesOf(v.violations))
	case v.none != "":
		return historyGated(id, 0, compareAtMost, nil, v.none)
	case len(v.unknown) > 0:
		return historyGated(id, 0, compareAtMost, nil, historyExamplesOf(v.unknown))
	}
	return historyGated(id, 0, compareAtMost, historyCount(0), v.passed)
}

func (h *resultsHistoryInput) issueClass() map[string]string {
	out := make(map[string]string, len(h.Issues))
	for _, issue := range h.Issues {
		out[issue.Key] = issue.Class
	}
	return out
}

func (h *resultsHistoryInput) writes() []historyWrite {
	var out []historyWrite
	if h.Feed != nil {
		out = append(out, h.Feed.Results...)
	}
	if h.Window != nil {
		out = append(out, h.Window.Results...)
	}
	return out
}

func historyStandingsAt(a historyRouteAnswer, commit string) []historyStanding {
	var out []historyStanding
	for _, c := range a.Checks {
		for _, r := range c.Results {
			if r.Commit == commit {
				out = append(out, r)
			}
		}
	}
	return out
}

func (h *resultsHistoryInput) standingOf(label, issue, commit string) (answers []string) {
	a, held := h.Answers[label]
	if !held {
		return nil
	}
	for _, i := range a.Issues {
		if i.Key != issue {
			continue
		}
		for _, route := range sortedKeys(i.Routes) {
			for _, s := range historyStandingsAt(i.Routes[route], commit) {
				answers = append(answers, s.Answer)
			}
		}
	}
	return answers
}

func (h *resultsHistoryInput) countMeasures() []measure {
	id := func(name string) string { return fmt.Sprintf(measureHistoryCountFormat, name) }
	var out []measure
	plan := func(name string, n int, reason string) {
		out = append(out, historyReported(id(name), historyCount(n), reason))
	}
	plan("seeded_heads", h.Counts.SeededHeads, "")
	plan("whole_heads", h.Counts.WholeHeads, "")
	plan("runs", h.Counts.Runs, "")
	events, byKind := 0, []string{}
	for _, kind := range sortedKeys(h.Counts.Events) {
		events += h.Counts.Events[kind]
		byKind = append(byKind, fmt.Sprintf("%s %d", kind, h.Counts.Events[kind]))
	}
	eventsReason := "planned: " + strings.Join(byKind, ", ")
	if h.Feed != nil {
		sent, answered := 0, 0
		for _, d := range h.Feed.Deliveries {
			sent += d.Sent
			for status, n := range d.Answered {
				if strings.HasPrefix(status, "2") {
					answered += n
				}
			}
		}
		eventsReason += fmt.Sprintf("; the feed posted %d deliveries, %d answered 2xx", sent, answered)
	}
	plan("events", events, eventsReason)
	plan("fill_heads", h.Counts.FillHeads, h.fillReason())
	plan("left_out_heads", h.Counts.LeftOutHeads, h.LeftOut.Rule)
	if h.Window == nil {
		out = append(out, historyReported(id("branch_moves"), nil, historyNoFile(resultsHistoryWindowFile)),
			historyReported(id("late_pushes"), nil, historyNoFile(resultsHistoryWindowFile)))
	} else {
		late := 0
		for _, s := range h.Window.Steps {
			if s.Kind == historyStepLatePush && s.Error == "" {
				late++
			}
		}
		out = append(out, historyReported(id("branch_moves"), historyCount(len(h.Window.Moves)), fmt.Sprintf("the moves the fake took; %d planned", h.Counts.BranchMoves)),
			historyReported(id("late_pushes"), historyCount(late), fmt.Sprintf("the late-push steps that ran without an error; %d planned", h.Counts.LatePushes)))
	}
	class := h.issueClass()
	written, onFedFilled := 0, 0
	for _, w := range h.writes() {
		if !w.Recorded {
			continue
		}
		written++
		if c := class[w.Result.Issue]; c == historyClassFed || c == historyClassFill {
			onFedFilled++
		}
	}
	var recordedValue, onValue *float64
	recordedReason := ""
	if h.Feed == nil || h.Window == nil {
		recordedReason = "the step holds no " + resultsHistoryFeedFile + " or no " + resultsHistoryWindowFile
	} else {
		recordedValue, onValue = historyCount(written), historyCount(onFedFilled)
	}
	out = append(out, historyReported(id("results_recorded"), recordedValue, recordedReason),
		historyReported(id("results_on_fed_and_filled"), onValue, recordedReason))
	nos, changed, unrecorded, carriedReason := h.carriedCounts()
	out = append(out, historyReported(id("nos_before_moves"), nos, carriedReason), historyReported(id("answers_moves_changed"), changed, carriedReason))
	if h.Window == nil {
		out = append(out, historyReported(id("refused_reads"), nil, historyNoFile(resultsHistoryWindowFile)),
			historyReported(id("refused_retries"), nil, historyNoFile(resultsHistoryWindowFile)))
	} else {
		refused, retries := 0, 0
		var named []string
		for _, rule := range h.Refusals {
			counts, held := h.Window.Rules[rule]
			if !held {
				named = append(named, rule+" not reported by the fake")
				continue
			}
			refused += counts.Refused
			if counts.Refused > 0 {
				retries += counts.Matched - counts.Refused
			}
			named = append(named, fmt.Sprintf("%s refused %d of %d", rule, counts.Refused, counts.Matched))
		}
		reason := "the refusal rules: " + strings.Join(named, "; ")
		out = append(out, historyReported(id("refused_reads"), historyCount(refused), reason), historyReported(id("refused_retries"), historyCount(retries), reason))
	}
	gate := []struct {
		name  string
		value *float64
	}{
		{"seeded heads", historyCount(h.Counts.SeededHeads)}, {"whole heads", historyCount(h.Counts.WholeHeads)},
		{"results on fed and filled heads", onValue}, {"nos before the moves", nos}, {"answers the moves changed", changed},
	}
	var zero, unread []string
	least := -1.0
	for _, g := range gate {
		switch {
		case g.value == nil:
			unread = append(unread, g.name)
		case *g.value == 0:
			zero = append(zero, g.name)
		case least < 0 || *g.value < least:
			least = *g.value
		}
	}
	switch {
	case len(unrecorded) > 0:
		out = append(out, historyGated(measureHistoryCounts, historyCountsLimit, compareAtLeast, nil,
			"the run does not count: the writes of results on commits a window move carries were not recorded: "+historyExamplesOf(unrecorded)))
	case len(zero) > 0:
		out = append(out, historyGated(measureHistoryCounts, historyCountsLimit, compareAtLeast, nil, "the run does not count: its "+strings.Join(zero, ", ")+" number 0"))
	case len(unread) > 0:
		out = append(out, historyGated(measureHistoryCounts, historyCountsLimit, compareAtLeast, nil, "the run's "+strings.Join(unread, ", ")+" are not counted"))
	default:
		out = append(out, historyGated(measureHistoryCounts, historyCountsLimit, compareAtLeast, &least, "the least of seeded heads, whole heads, results on fed and filled heads, nos before the moves and answers the moves changed"))
	}
	return out
}

func (h *resultsHistoryInput) carriedCounts() (nos, changed *float64, unrecorded []string, reason string) {
	_, hasBefore := h.Answers[historyCaptureBefore]
	_, hasHead := h.Answers[historyCaptureHead]
	switch {
	case h.Feed == nil:
		return nil, nil, nil, historyNoFile(resultsHistoryFeedFile)
	case !hasBefore || !hasHead:
		return nil, nil, nil, "the step holds no " + historyAnswersFile(historyCaptureBefore) + " or no " + historyAnswersFile(historyCaptureHead)
	}
	n, c := 0, 0
	for _, r := range h.Carried {
		if !slices.ContainsFunc(h.Feed.Results, func(w historyWrite) bool {
			return w.Recorded && w.Result.Issue == r.Issue && w.Result.Commit == r.Commit && w.Result.Kind == r.Kind
		}) {
			unrecorded = append(unrecorded, fmt.Sprintf("%s at %s", r.Issue, r.Commit))
			continue
		}
		if !slices.Contains(h.standingOf(historyCaptureBefore, r.Issue, r.Commit), historyAnswerOtherCommit) {
			continue
		}
		n++
		if slices.Contains(h.standingOf(historyCaptureHead, r.Issue, r.Commit), historyAnswerAtBasis) {
			c++
		}
	}
	return historyCount(n), historyCount(c), unrecorded, fmt.Sprintf("of the %d results the plan put on commits a window move carries", len(h.Carried))
}

func (h *resultsHistoryInput) fillReason() string {
	f := h.Fill
	switch {
	case f == nil:
		return historyNoFile(resultsHistoryFillFile)
	case f.Absent:
		return fmt.Sprintf("the fill (%s) is absent from the build: %s", f.Placement, f.Why)
	case f.Exit == nil:
		return fmt.Sprintf("the fill (%s) records no exit", f.Placement)
	}
	return fmt.Sprintf("the fill (%s) exited %d: %s", f.Placement, *f.Exit, f.LastLine)
}

func (h *resultsHistoryInput) fillMeasure(window reportWindow) measure {
	f := h.Fill
	var v historyVerdict
	switch {
	case f == nil:
		v.none = historyNoFile(resultsHistoryFillFile)
	case f.Placement == historyFillOff:
		v.passed = "the fill is off"
	case f.Absent:
		v.none = h.fillReason()
	case f.Started.IsZero():
		v.violations = append(v.violations, fmt.Sprintf("the fill (%s) never started: %s", f.Placement, f.Why))
	case f.Exit == nil:
		v.violations = append(v.violations, fmt.Sprintf("the fill (%s) records no exit", f.Placement))
	case *f.Exit != 0:
		v.violations = append(v.violations, h.fillReason())
	}
	if f != nil && strings.HasPrefix(f.Placement, historyFillAtMinute) && !window.To.IsZero() && (f.Ended.IsZero() || f.Ended.After(window.To)) {
		v.violations = append(v.violations, fmt.Sprintf("the fill (%s) ended at %s, not before the window's end %s",
			f.Placement, f.Ended.UTC().Format(time.RFC3339), window.To.UTC().Format(time.RFC3339)))
	}
	if v.passed == "" {
		v.passed = h.fillReason()
	}
	return v.measure(measureResultsFill)
}

func (h *resultsHistoryInput) fillEnded() (time.Time, bool) {
	f := h.Fill
	if f == nil || f.Absent || f.Exit == nil || *f.Exit != 0 || f.Ended.IsZero() {
		return time.Time{}, false
	}
	return f.Ended, true
}

func (h *resultsHistoryInput) readsOf(class string) []historyRead {
	if h.Window == nil {
		return nil
	}
	var out []historyRead
	for _, r := range h.Window.Reads {
		if r.Class == class {
			out = append(out, r)
		}
	}
	slices.SortStableFunc(out, func(a, b historyRead) int {
		if c := a.At.Compare(b.At); c != 0 {
			return c
		}
		return int(a.ID - b.ID)
	})
	return out
}

func (h *resultsHistoryInput) lineOf(class string, id int64) (historyAccessLine, bool) {
	line, found := h.Access.Reads[historyUserAgent(class, id)]
	return line, found
}

func (h *resultsHistoryInput) completeReads() (reads []historyRead, before int) {
	class := h.issueClass()
	ended, filled := h.fillEnded()
	for _, r := range h.readsOf(historyReadComplete) {
		if class[r.Issue] == historyClassFill && (!filled || r.At.Before(ended)) {
			before++
			continue
		}
		reads = append(reads, r)
	}
	return reads, before
}

func (h *resultsHistoryInput) completeReadMeasures() []measure {
	reads, beforeFill := h.completeReads()
	var out []measure
	for _, route := range historyRoutes {
		id := fmt.Sprintf(measureCompleteReadsFormat, route)
		if h.Window == nil {
			out = append(out, historyGated(id, historyCompleteReadsLeast, compareAtLeast, nil, historyNoFile(resultsHistoryWindowFile)))
			continue
		}
		n := historyCountReads(reads, func(r historyRead) bool { return r.Route == route && r.Status == http.StatusOK })
		out = append(out, historyGated(id, historyCompleteReadsLeast, compareAtLeast, historyCount(n), fmt.Sprintf("%d complete-evidence reads of %s answered 200", n, route)))
	}
	if len(reads) == 0 {
		why := "no complete-evidence read ran"
		if h.Window == nil {
			why = historyNoFile(resultsHistoryWindowFile)
		}
		return append(out, historyGated(measureCompleteReadsCalls, 0, compareAtMost, nil, why), historyGated(measureCompleteReadsNotKnown, 0, compareAtMost, nil, why))
	}
	var calls int64
	var missing []string
	for _, r := range reads {
		line, found := h.lineOf(r.Class, r.ID)
		switch {
		case !found:
			missing = append(missing, fmt.Sprintf("%s read %d of %s has no access line", r.Route, r.ID, r.Issue))
		case line.GitHubCalls == nil:
			missing = append(missing, fmt.Sprintf("%s read %d of %s has an access line with no github_calls", r.Route, r.ID, r.Issue))
		default:
			calls += *line.GitHubCalls
		}
	}
	reason := fmt.Sprintf("over the access lines of the %d complete-evidence reads", len(reads))
	if beforeFill > 0 {
		reason += fmt.Sprintf("; %d reads of filled issues before the fill ended are left out", beforeFill)
	}
	switch {
	case calls > 0:
		out = append(out, historyGated(measureCompleteReadsCalls, 0, compareAtMost, new(float64(calls)), reason))
	case len(missing) > 0:
		out = append(out, historyGated(measureCompleteReadsCalls, 0, compareAtMost, nil, fmt.Sprintf("%d of the %d complete-evidence reads are not counted: %s", len(missing), len(reads), historyExamplesOf(missing))))
	default:
		out = append(out, historyGated(measureCompleteReadsCalls, 0, compareAtMost, new(float64(calls)), reason))
	}
	notKnown := 0
	var reasons []string
	for _, r := range reads {
		notKnown += r.NotKnown
		for _, reason := range r.Reasons {
			reasons = append(reasons, fmt.Sprintf("%s %s read %d: %s", r.Issue, r.Route, r.ID, reason))
		}
	}
	return append(out, historyGated(measureCompleteReadsNotKnown, 0, compareAtMost, historyCount(notKnown), historyExamplesOf(reasons)))
}

type historyCaptureSends struct {
	sends     map[string]int
	ambiguous map[string][]string
	unknown   []string
	examined  int
}

func (h *resultsHistoryInput) captureSends(labels ...string) historyCaptureSends {
	out := historyCaptureSends{sends: map[string]int{}, ambiguous: map[string][]string{}}
	for _, label := range labels {
		a, held := h.Answers[label]
		if !held {
			out.unknown = append(out.unknown, historyNoFile(historyAnswersFile(label)))
			continue
		}
		for _, r := range a.Reads {
			if r.Fake == nil {
				continue
			}
			out.examined++
			for _, d := range sortedKeys(r.Fake) {
				n := r.Fake[d]
				switch {
				case n <= 0:
				case r.Baseline == nil:
					out.ambiguous[d] = append(out.ambiguous[d], fmt.Sprintf("%s capture read %d (%s %s): the fake counted %d %s requests and no baseline", label, r.ID, r.Issue, r.Route, n, d))
				case r.Baseline[d] > 0:
					out.ambiguous[d] = append(out.ambiguous[d], fmt.Sprintf("%s capture read %d (%s %s): the fake counted %d %s requests, and %d in the baseline beside it", label, r.ID, r.Issue, r.Route, n, d, r.Baseline[d]))
				default:
					out.sends[d] += n
				}
			}
		}
	}
	return out
}

func historyPermitted(dependency string) bool {
	return dependency == githubfake.DependencyFixedComparison || dependency == githubfake.DependencyToken
}

func (h *resultsHistoryInput) nonComparisonMeasure() measure {
	g := h.Access.Get
	if g.Lines == 0 {
		return historyGated(measureGetNonComparisonSends, 0, compareAtMost, nil, fmt.Sprintf("the step's Dispatch logs (%s) hold no access line of a results GET", strings.Join(h.Access.Files, ", ")))
	}
	captured := h.captureSends(historyCaptureBefore, historyCaptureHead)
	other := 0
	var named, unknown []string
	for _, d := range sortedKeys(captured.sends) {
		if !historyPermitted(d) && captured.sends[d] > 0 {
			other += captured.sends[d]
			named = append(named, fmt.Sprintf("%s %d", d, captured.sends[d]))
		}
	}
	for _, d := range sortedKeys(captured.ambiguous) {
		if !historyPermitted(d) {
			unknown = append(unknown, captured.ambiguous[d]...)
		}
	}
	value := g.NonComparison + int64(other)
	reason := fmt.Sprintf("%d of %d results GET access lines send other than comparisons (%d sends)", g.Differing, g.Lines, g.NonComparison)
	if g.First != "" {
		reason += ", first " + g.First
	}
	reason += fmt.Sprintf("; over %d capture reads the fake counted %d requests other than %s", captured.examined, other, historyFixedComparisonAllowed)
	if len(named) > 0 {
		reason += ": " + strings.Join(named, ", ")
	}
	if value == 0 && g.NoCalls > 0 {
		unknown = append(unknown, fmt.Sprintf("%d of %d results GET access lines write no github_calls", g.NoCalls, g.Lines))
	}
	if value == 0 && len(unknown) > 0 {
		return historyGated(measureGetNonComparisonSends, 0, compareAtMost, nil, historyExamplesOf(unknown))
	}
	m := historyGated(measureGetNonComparisonSends, 0, compareAtMost, new(float64(value)), reason)
	m.Basis = &measureBasis{AtOrBelow: int64(g.Lines - g.Differing - g.NoCalls), Total: int64(g.Lines)}
	return m
}

func (h *resultsHistoryInput) getSendMeasures() []measure {
	captured := h.captureSends(historyCaptureHead)
	var out []measure
	for _, d := range historyGetSendDependencies {
		id := fmt.Sprintf(measureGetSendsFormat, d)
		switch {
		case captured.sends[d] > 0:
			out = append(out, historyGated(id, 0, compareAtMost, historyCount(captured.sends[d]),
				fmt.Sprintf("the fake counted %d %s requests while the head capture's reads were in flight", captured.sends[d], d)))
		case len(captured.unknown) > 0:
			out = append(out, historyGated(id, 0, compareAtMost, nil, captured.unknown[0]))
		case captured.examined == 0:
			out = append(out, historyGated(id, 0, compareAtMost, nil, "the head capture holds no read with the fake's count by dependency"))
		case len(captured.ambiguous[d]) > 0:
			out = append(out, historyGated(id, 0, compareAtMost, nil, historyExamplesOf(captured.ambiguous[d])))
		default:
			out = append(out, historyGated(id, 0, compareAtMost, historyCount(0), fmt.Sprintf("over the head capture's %d reads with the fake's count by dependency", captured.examined)))
		}
	}
	return out
}

func historyBasisKey(b historyBasis) string {
	pr := ""
	if b.PullRequest != nil {
		pr = strconv.Itoa(*b.PullRequest)
	}
	return strings.Join([]string{b.Kind, strings.ToLower(b.Repo), b.Commit, b.Branch, b.MergeCommit, pr, strconv.FormatBool(b.Merged)}, "|")
}

func historyItems(a historyRouteAnswer) map[string]string {
	items := map[string]string{"status": strconv.Itoa(a.Status)}
	for _, c := range a.Checks {
		bases := make([]string, 0, len(c.ComparedWith))
		for _, b := range c.ComparedWith {
			bases = append(bases, historyBasisKey(b))
		}
		items[c.BlockID+" pass"] = c.PassAnswer + "|" + c.PassReason
		items[c.BlockID+" compared_with"] = strings.Join(bases, ",")
		items[c.BlockID+" compared_nothing"] = c.ComparedNothing
		for _, s := range c.Subjects {
			items[c.BlockID+" subject "+historyBasisKey(s.Basis)] = s.Answer + "|" + s.Reason + "|" + s.CIState
		}
		for _, r := range c.Results {
			basis := ""
			if r.Basis != nil {
				basis = historyBasisKey(*r.Basis)
			}
			items[c.BlockID+" result "+r.ID] = r.Answer + "|" + r.Commit + "|" + basis + "|" + r.Reason + "|" + strings.ToLower(r.Repo)
		}
	}
	return items
}

func historyRouteDiff(a, b historyRouteAnswer) []string {
	ai, bi := historyItems(a), historyItems(b)
	var out []string
	for _, k := range sortedKeys(ai) {
		if v, held := bi[k]; !held || v != ai[k] {
			out = append(out, fmt.Sprintf("%s %q against %q", k, ai[k], v))
		}
	}
	for _, k := range sortedKeys(bi) {
		if _, held := ai[k]; !held {
			out = append(out, fmt.Sprintf("%s missing against %q", k, bi[k]))
		}
	}
	return out
}

func (h *resultsHistoryInput) ciUnreadMeasure() measure {
	head, held := h.Answers[historyCaptureHead]
	if !held {
		return historyGated(measureAnswersCIUnreadWhole, 0, compareAtMost, nil, historyNoFile(historyAnswersFile(historyCaptureHead)))
	}
	whole := map[string]bool{}
	for _, sha := range h.Whole {
		whole[sha] = true
	}
	examined := 0
	var unread []string
	for _, issue := range head.Issues {
		for _, route := range sortedKeys(issue.Routes) {
			for _, c := range issue.Routes[route].Checks {
				for _, s := range c.Subjects {
					if !whole[s.Basis.Commit] {
						continue
					}
					examined++
					if s.CIState == historyCIUnread {
						unread = append(unread, fmt.Sprintf("%s %s check %s at %s", issue.Key, route, c.BlockID, s.Basis.Commit))
					}
				}
			}
		}
	}
	if examined == 0 {
		return historyGated(measureAnswersCIUnreadWhole, 0, compareAtMost, nil, "the head capture holds no subject at a whole head")
	}
	reason := fmt.Sprintf("of %d subjects at whole heads over both routes", examined)
	if len(unread) > 0 {
		reason += ": " + historyExamplesOf(unread)
	}
	return historyGated(measureAnswersCIUnreadWhole, 0, compareAtMost, historyCount(len(unread)), reason)
}

func (h *resultsHistoryInput) issueAnswers(label, issue string) (historyIssueAnswers, bool) {
	a, held := h.Answers[label]
	if !held {
		return historyIssueAnswers{}, false
	}
	for _, i := range a.Issues {
		if i.Key == issue {
			return i, true
		}
	}
	return historyIssueAnswers{}, false
}

func (h *resultsHistoryInput) differFromMainMeasure() measure {
	head, hasHead := h.Answers[historyCaptureHead]
	_, hasMain := h.Answers[historyCaptureMain]
	switch {
	case !hasHead:
		return historyGated(measureAnswersDifferFromMain, 0, compareAtMost, nil, historyNoFile(historyAnswersFile(historyCaptureHead)))
	case !hasMain:
		return historyGated(measureAnswersDifferFromMain, 0, compareAtMost, nil, historyNoFile(historyAnswersFile(historyCaptureMain)))
	}
	class := h.issueClass()
	var v historyVerdict
	compared := 0
	for _, issue := range head.Issues {
		if c := class[issue.Key]; c != historyClassFed && c != historyClassFill {
			continue
		}
		main, _ := h.issueAnswers(historyCaptureMain, issue.Key)
		for _, route := range sortedKeys(issue.Routes) {
			m, ok := main.Routes[route]
			if !ok {
				v.unknown = append(v.unknown, fmt.Sprintf("the main capture holds no %s answer of %s", route, issue.Key))
				continue
			}
			compared++
			if diff := historyRouteDiff(issue.Routes[route], m); len(diff) > 0 {
				v.violations = append(v.violations, fmt.Sprintf("%s %s: %s", issue.Key, route, historyExamplesOf(diff)))
			}
		}
	}
	if compared == 0 && len(v.violations) == 0 {
		v.none = "the head capture holds no answer of a fed or filled issue that the main capture also holds"
	}
	v.passed = fmt.Sprintf("over %d answers of fed and filled issues", compared)
	return v.measure(measureAnswersDifferFromMain)
}

func (h *resultsHistoryInput) staleNoMeasure() measure {
	switch {
	case len(h.Stale) == 0:
		return historyGated(measureResultsStaleNo, 0, compareAtMost, nil, "the plan writes no stale no")
	case h.Window == nil:
		return historyGated(measureResultsStaleNo, 0, compareAtMost, nil, historyNoFile(resultsHistoryWindowFile))
	case h.StaleTip.StoredAt.IsZero():
		return historyGated(measureResultsStaleNo, 0, compareAtMost, nil, fmt.Sprintf("Dispatch's branch_tips never named the tip %s of the push that leaves the stale nos behind", h.StaleTip.Tip))
	}
	reads := h.readsOf(historyReadStale)
	if len(reads) == 0 {
		return historyGated(measureResultsStaleNo, 0, compareAtMost, nil, "no stale read ran")
	}
	staleCommits := map[string]bool{}
	for _, r := range h.Stale {
		staleCommits[r.Issue+" "+r.Commit] = true
	}
	tips := map[string]historyTipFact{}
	for _, f := range h.Tips {
		tips[fmt.Sprintf("%s/%d %s", f.Class, f.Read, f.Result)] = f
	}
	var v historyVerdict
	known, turned := map[string]bool{}, map[string]bool{}
	notKnown := 0
	for _, r := range reads {
		line, found := h.lineOf(r.Class, r.ID)
		switch {
		case !found || line.GitHubCalls == nil:
			v.unknown = append(v.unknown, fmt.Sprintf("stale read %d has no access line with github_calls", r.ID))
		case *line.GitHubCalls != 0:
			v.violations = append(v.violations, fmt.Sprintf("stale read %d (%s) sent %d GitHub requests", r.ID, r.Route, *line.GitHubCalls))
		}
		if r.At.Before(h.StaleTip.StoredAt) {
			v.violations = append(v.violations, fmt.Sprintf("stale read %d at %s came before branch_tips named the tip, at %s", r.ID, r.At.UTC().Format(time.RFC3339), h.StaleTip.StoredAt.UTC().Format(time.RFC3339)))
		}
		if r.Answer == nil {
			v.unknown = append(v.unknown, fmt.Sprintf("stale read %d records no answer", r.ID))
			continue
		}
		held := 0
		for _, c := range r.Answer.Checks {
			for _, s := range c.Results {
				if !staleCommits[r.Issue+" "+s.Commit] {
					continue
				}
				held++
				key := r.Issue + " " + s.Commit
				if s.Answer == historyAnswerUnknown {
					notKnown++
					if s.Reason != historyReasonNotRecorded {
						v.violations = append(v.violations, fmt.Sprintf("stale read %d (%s): the result at %s stands unknown (%s), not %s", r.ID, r.Route, s.Commit, s.Reason, historyReasonNotRecorded))
					}
					if known[key] {
						v.violations = append(v.violations, fmt.Sprintf("stale read %d (%s): the result at %s stands unknown again after a read knew it", r.ID, r.Route, s.Commit))
					}
					continue
				}
				known[key], turned[key] = true, true
				fact, judged := tips[fmt.Sprintf("%s/%d %s", r.Class, r.ID, s.ID)]
				if !judged {
					v.unknown = append(v.unknown, fmt.Sprintf("stale read %d: the result at %s has no basis branch with a merge to judge it on", r.ID, s.Commit))
					continue
				}
				want := historyAnswerOtherCommit
				if fact.Held {
					want = historyAnswerAtBasis
				}
				if s.Answer != want {
					v.violations = append(v.violations, fmt.Sprintf("stale read %d (%s): the result at %s stands %s, where %s's tip %s at the read's time says %s",
						r.ID, r.Route, s.Commit, s.Answer, fact.Branch, fact.Tip, want))
				}
			}
		}
		if held == 0 {
			v.violations = append(v.violations, fmt.Sprintf("stale read %d (%s) of %s holds no stale result", r.ID, r.Route, r.Issue))
		}
	}
	if notKnown == 0 {
		v.violations = append(v.violations, fmt.Sprintf("none of the %d stale reads answered a stale result unknown (%s)", len(reads), historyReasonNotRecorded))
	}
	for _, r := range h.Stale {
		if !turned[r.Issue+" "+r.Commit] {
			v.violations = append(v.violations, fmt.Sprintf("the stale result of %s at %s never turned known", r.Issue, r.Commit))
		}
	}
	v.passed = fmt.Sprintf("over %d stale reads of %d stale results after branch_tips named %s at %s", len(reads), len(h.Stale), h.StaleTip.Tip, h.StaleTip.StoredAt.UTC().Format(time.RFC3339))
	return v.measure(measureResultsStaleNo)
}

func (h *resultsHistoryInput) withheldMeasure() measure {
	if h.LeftOut.Issues == 0 {
		refused := make([]string, 0, len(h.LeftOut.Refused))
		for _, name := range sortedKeys(h.LeftOut.Refused) {
			refused = append(refused, fmt.Sprintf("%s %d", name, h.LeftOut.Refused[name]))
		}
		return historyGated(measureResultsWithheld, 0, compareAtMost, nil, fmt.Sprintf("no head qualified to be left out (%s); issues failing each condition: %s",
			h.LeftOut.Rule, strings.Join(refused, ", ")))
	}
	reads := h.readsOf(historyReadWithheld)
	if len(reads) == 0 {
		why := "no left-out read ran"
		if h.Window == nil {
			why = historyNoFile(resultsHistoryWindowFile)
		}
		return historyGated(measureResultsWithheld, 0, compareAtMost, nil, why)
	}
	var v historyVerdict
	caused, notKnown := 0, 0
	for _, r := range reads {
		n := r.NotKnown
		if r.Answer != nil {
			n, _ = notKnownOf(*r.Answer)
		}
		if n == 0 {
			continue
		}
		notKnown++
		line, found := h.lineOf(r.Class, r.ID)
		if found && line.Caused && slices.ContainsFunc(line.CauseCommits, func(c string) bool { return slices.Contains(h.Withheld[r.Issue], c) }) {
			caused++
		}
	}
	if caused == 0 {
		v.violations = append(v.violations, fmt.Sprintf("none of the %d left-out reads that held a not-known item (of %d) has a cause line (%q) under its access line's log_id that names a commit of its left-out heads",
			notKnown, len(reads), historyCauseMessage))
	}
	if len(h.Watches) == 0 {
		v.unknown = append(v.unknown, "the plan names no watch of a withheld fact")
	}
	for _, rule := range h.Watches {
		counts, held := h.Window.Rules[rule]
		switch {
		case !held:
			v.unknown = append(v.unknown, fmt.Sprintf("the fake reports no count of the watch %s", rule))
		case counts.Matched > 0:
			v.violations = append(v.violations, fmt.Sprintf("the fake counted %d reads of the withheld fact the watch %s names since it was armed", counts.Matched, rule))
		}
	}
	v.violations = append(v.violations, h.Access.UnreadNamed...)
	switch {
	case h.Facts == nil:
		v.unknown = append(v.unknown, historyNoFile(historyUnreadFile(historyCaptureHead)))
	case h.Facts.Label != historyCaptureHead:
		v.unknown = append(v.unknown, fmt.Sprintf("%s holds the %s capture's unread facts, not the head's", historyUnreadFile(historyCaptureHead), h.Facts.Label))
	default:
		for _, table := range historyUnreadTables {
			if _, read := h.Facts.FailedBy[table]; !read {
				v.unknown = append(v.unknown, fmt.Sprintf("the head capture did not read the unread home %s", table))
			}
		}
	}
	v.passed = fmt.Sprintf("over %d left-out reads of the heads %s", len(reads), h.LeftOut.Rule)
	return v.measure(measureResultsWithheld)
}

func (h *resultsHistoryInput) refusedWriteMeasure() measure {
	if h.Window == nil {
		return historyGated(measureResultsRefusedWrite, 0, compareAtMost, nil, historyNoFile(resultsHistoryWindowFile))
	}
	i := slices.IndexFunc(h.Window.Results, func(w historyWrite) bool { return w.Result.Kind == historyResultRefusedWrite })
	if i < 0 {
		return historyGated(measureResultsRefusedWrite, 0, compareAtMost, nil, "the window wrote no refused result")
	}
	w := h.Window.Results[i]
	var v historyVerdict
	switch first := w.Tries; {
	case len(first) == 0:
		v.violations = append(v.violations, "the refused write records no try")
	case first[0].Status != http.StatusServiceUnavailable || first[0].Code != historyUnreadableCode || first[0].RetryAfter == "":
		v.violations = append(v.violations, fmt.Sprintf("its first try answered %d code %q Retry-After %q, not 503 %s with a Retry-After",
			first[0].Status, first[0].Code, first[0].RetryAfter, historyUnreadableCode))
	}
	if len(w.Tries) < 2 || !slices.ContainsFunc(w.Tries[1:], func(t historyTry) bool { return t.Status/100 == 2 }) {
		v.violations = append(v.violations, fmt.Sprintf("no try after the first was recorded (%d tries)", len(w.Tries)))
	}
	switch counts, held := h.Window.Rules[ruleIDOf(w.Result.Refuse)]; {
	case w.Result.Refuse == nil:
		v.unknown = append(v.unknown, "the refused write names no refusal rule")
	case !held:
		v.unknown = append(v.unknown, fmt.Sprintf("the fake reports no count of the refusal rule %s", w.Result.Refuse.ID))
	case counts.Refused != 1:
		v.violations = append(v.violations, fmt.Sprintf("the fake refused the write's pair read %d times under %s, not once", counts.Refused, w.Result.Refuse.ID))
	}
	for _, label := range []string{historyCaptureHead, historyCaptureMain} {
		if _, held := h.Answers[label]; !held {
			v.unknown = append(v.unknown, historyNoFile(historyAnswersFile(label)))
		}
	}
	if len(v.unknown) > 0 {
		return v.measure(measureResultsRefusedWrite)
	}
	head, _ := h.issueAnswers(historyCaptureHead, w.Result.Issue)
	main, _ := h.issueAnswers(historyCaptureMain, w.Result.Issue)
	for _, route := range historyRoutes {
		got, inHead := head.Routes[route]
		want, inMain := main.Routes[route]
		switch {
		case !inHead || !inMain:
			v.violations = append(v.violations, fmt.Sprintf("the %s answer of %s is missing from the head capture (%t) or main's (%t)", route, w.Result.Issue, !inHead, !inMain))
			continue
		case len(historyStandingsAt(got, w.Result.Commit)) == 0:
			v.violations = append(v.violations, fmt.Sprintf("the head capture's %s answer of %s holds no result at %s", route, w.Result.Issue, w.Result.Commit))
		case !historyStandingsEqual(historyStandingsAt(got, w.Result.Commit), historyStandingsAt(want, w.Result.Commit)):
			v.violations = append(v.violations, fmt.Sprintf("%s %s: the result at %s stands %s, main's %s", w.Result.Issue, route, w.Result.Commit,
				historyStandingsText(historyStandingsAt(got, w.Result.Commit)), historyStandingsText(historyStandingsAt(want, w.Result.Commit))))
		}
	}
	v.passed = fmt.Sprintf("refused once by %s, then recorded after %d tries, and both routes stand as main's", w.Result.Refuse.ID, len(w.Tries))
	return v.measure(measureResultsRefusedWrite)
}

func ruleIDOf(r *githubfake.Rule) string {
	if r == nil {
		return ""
	}
	return r.ID
}

func historyStandingsEqual(a, b []historyStanding) bool {
	return slices.EqualFunc(a, b, func(x, y historyStanding) bool {
		bx, by := "", ""
		if x.Basis != nil {
			bx = historyBasisKey(*x.Basis)
		}
		if y.Basis != nil {
			by = historyBasisKey(*y.Basis)
		}
		return x.ID == y.ID && x.Commit == y.Commit && x.Answer == y.Answer && x.Reason == y.Reason && strings.EqualFold(x.Repo, y.Repo) && bx == by
	})
}

func historyStandingsText(s []historyStanding) string {
	parts := make([]string, 0, len(s))
	for _, r := range s {
		parts = append(parts, r.ID+" "+r.Answer+" "+r.Reason)
	}
	if len(parts) == 0 {
		return "nothing"
	}
	return strings.Join(parts, ", ")
}

func (h *resultsHistoryInput) movesMeasure() measure {
	f := h.Moves
	var v historyVerdict
	v.violations = f.Reused
	switch {
	case f.Unread != "":
		v.none = f.Unread
	case f.Examined == 0:
		v.none = "no window read answered after a stored move"
	}
	for _, m := range f.Unstored {
		v.unknown = append(v.unknown, "branch_tips never named the move "+m)
	}
	for _, m := range f.Unexamined {
		v.unknown = append(v.unknown, "no window read answered while the fake's tip was the stored move "+m)
	}
	v.passed = fmt.Sprintf("over %d window reads after a stored move", f.Examined)
	return v.measure(measureResultsMovesNoReused)
}

func (h *resultsHistoryInput) sendsMeasures(window windowSeries) []measure {
	w := h.Access.Writes
	writes := fmt.Sprintf(measureResultsSendsFormat, "result_writes")
	var out []measure
	switch {
	case w.Lines == 0:
		out = append(out, historyReported(writes, nil, "the step's Dispatch logs hold no result write's access line in the window"))
	case w.NoCalls > 0:
		out = append(out, historyReported(writes, nil, fmt.Sprintf("%d of the window's %d result writes' access lines write no github_calls", w.NoCalls, w.Lines)))
	default:
		out = append(out, historyReported(writes, new(float64(w.Calls)), fmt.Sprintf("the github_calls of the window's %d result writes' access lines", w.Lines)))
	}
	byCaller := map[string]float64{}
	counted := false
	if !window.Unmeasured {
		for key, v := range window.Delta {
			name, labels := splitMetricKey(key)
			if name != githubRequestsMetric {
				continue
			}
			counted = true
			byCaller[labels["caller"]] += v
		}
	}
	for _, s := range historySendCallers {
		id := fmt.Sprintf(measureResultsSendsFormat, s.line)
		switch {
		case window.Unmeasured:
			out = append(out, historyReported(id, nil, window.Reason))
		case !counted:
			out = append(out, historyReported(id, nil, "the server serves no GitHub call counter"))
		default:
			out = append(out, historyReported(id, new(byCaller[s.caller]), fmt.Sprintf("the window's %s{caller=%q}", githubRequestsMetric, s.caller)))
		}
	}
	return out
}
