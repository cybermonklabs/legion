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
	historyVerification      = "Verification v29 c-results-load"
)

const (
	measureHistoryCountFormat     = "results.history.%s"
	measureHistoryCounts          = "results.history.counts"
	measureCompleteReadsFormat    = "results.complete_reads.%s"
	measureCompleteReadsCalls     = "results.complete_reads.github_calls"
	measureCompleteReadsNotKnown  = "results.complete_reads.not_known"
	measureGetNonComparisonSends  = "results.get.non_comparison_sends"
	measureGetSendsFormat         = "results.get.sends.%s"
	measureGetComparisonCensus    = "results.get.comparison_census"
	measureAnswersCIUnreadWhole   = "results.answers.ci_unread_whole_heads"
	measureAnswersDifferFromMain  = "results.answers.differ_from_main"
	measureResultsStaleNo         = "results.stale_no"
	measureResultsWithheld        = "results.withheld"
	measureResultsRefusedWrite    = "results.refused_write"
	measureResultsMovesNoReused   = "results.moves.no_reused"
	measureResultsMovesLatePush   = "results.moves.late_push"
	measureResultsMovesSideBase   = "results.moves.side_base"
	measureResultsFill            = "results.fill"
	measureResultsSendsFormat     = "results.sends.%s"
	historyCountsLimit            = 1
	historyCompleteReadsLeast     = 1
	historyFixedComparisonAllowed = "a comparison of two fixed commits as per_page=1&page=2, or the App's token"
)

var historyCites = []struct{ id, quote string }{
	{measureHistoryCounts, "A run with nothing seeded does not count, nor one where the whole heads, the results on the event-fed and filled heads, the nos stored before the moves or the answers the moves changed number 0."},
	{measureCompleteReadsCalls, "every read with complete stored evidence sends zero GitHub requests"},
	{measureCompleteReadsNotKnown, "every read with complete stored evidence sends zero GitHub requests"},
	{"results.complete_reads.", "Record the count of complete-evidence reads for each route and require both counts to be nonzero."},
	{measureGetNonComparisonSends, "Only a required comparison between two fixed commits can cause a GET to send a GitHub request."},
	{measureGetComparisonCensus, "Only a required comparison between two fixed commits can cause a GET to send a GitHub request."},
	{"results.get.sends.", "A GET sends no requests for CI, a commit's pull requests, default branches, merge state or commit messages."},
	{measureAnswersCIUnreadWhole, "After the replay, no CI answer of a whole head reads `unread`"},
	{measureAnswersDifferFromMain, "each merge-hold, on-branch and commit-message answer equals what `main` answers for the same head against the same fake"},
	{measureResultsStaleNo, "Exercise a stale no with no stored answer at the new tip. It answers not known with zero GET sends until intake or delivery reconcile restores the needed evidence. Then require the answer that `main` gives."},
	{measureResultsWithheld, "Each answer of a written issue that needs a missing fact is not known with its cause. The fake counts no read for the missing fact, and the GET queues nothing."},
	{measureResultsRefusedWrite, "The refused result write is refused for now, recorded on the caller's retry, and then answers as `main` does."},
	{measureResultsMovesNoReused, "No move of the default branch reuses a stored no at the old tip"},
	{measureResultsMovesLatePush, "The late push is settled by a comparison, and its answers equal `main`'s."},
	{measureResultsMovesSideBase, "a push to another base branch changes no on-branch answer: at least one result sits at a commit that only such a push brings and that holds its issue's merge, and it answers as `main` does"},
	{measureResultsFill, "Leave one head in ten with no events, for the one-time history fill to fill before the replay"},
	{"results.route.", "`GET /api/v1/issues/{key}/results` and `GET /api/v2/issues/{key}/checks` each have p95 at most 300 ms, p99 at most 1 s, and 5xx answers at most 1 in 1,000"},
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
		out = append(out, h.censusMeasure(), h.ciUnreadMeasure(), h.differFromMainMeasure(), h.staleNoMeasure(), h.withheldMeasure(),
			h.refusedWriteMeasure(), h.movesMeasure(), h.latePushMeasure(), h.sideBaseMeasure(), h.fillMeasure(in.Measured))
	}
	out = append(out, h.sendsMeasures(in.Window)...)
	if h.Unread != "" {
		for i := range out {
			out[i].State, out[i].Reason, out[i].Value, out[i].Basis = measureUnmeasured, h.Unread, nil, nil
		}
	}
	return out
}

func historyCited(m measure) measure {
	for _, c := range historyCites {
		if m.ID != c.id && (!strings.HasSuffix(c.id, ".") || !strings.HasPrefix(m.ID, c.id)) {
			continue
		}
		cite := fmt.Sprintf("%s: %q", historyVerification, c.quote)
		if m.Reason == "" {
			m.Reason = cite
		} else {
			m.Reason += "; " + cite
		}
		break
	}
	return m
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
	if value != nil {
		v := *value
		m.Value, m.State = &v, measurePass
		if (compare == compareAtMost && v > limit) || (compare == compareAtLeast && v < limit) {
			m.State = measureFail
		}
	}
	return historyCited(m)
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
		reason := historyExamplesOf(v.violations)
		if len(v.unknown) > 0 {
			reason += fmt.Sprintf("; and %d items without evidence: %s", len(v.unknown), historyExamplesOf(v.unknown))
		}
		return historyGated(id, 0, compareAtMost, historyCount(len(v.violations)), reason)
	case v.none != "":
		return historyGated(id, 0, compareAtMost, nil, v.none)
	case len(v.unknown) > 0:
		return historyGated(id, 0, compareAtMost, nil, fmt.Sprintf("%d items without evidence: %s", len(v.unknown), historyExamplesOf(v.unknown)))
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
			if r := i.Routes[route]; r.Status == http.StatusOK && r.ParseError == "" {
				for _, s := range historyStandingsAt(r, commit) {
					answers = append(answers, s.Answer)
				}
			}
		}
	}
	return answers
}

func (h *resultsHistoryInput) usableAnswer(label, issue, route string) (historyRouteAnswer, string) {
	a, held := h.Answers[label]
	if !held {
		return historyRouteAnswer{}, historyNoFile(historyAnswersFile(label))
	}
	i := slices.IndexFunc(a.Issues, func(i historyIssueAnswers) bool { return i.Key == issue })
	if i < 0 {
		return historyRouteAnswer{}, fmt.Sprintf("the %s capture holds no answer of %s", label, issue)
	}
	r, held := a.Issues[i].Routes[route]
	switch {
	case !held:
		return r, fmt.Sprintf("the %s capture holds no %s answer of %s", label, route, issue)
	case r.ParseError != "":
		return r, fmt.Sprintf("the %s capture's %s answer of %s is no results read: %s", label, route, issue, r.ParseError)
	case r.Status == 0:
		return r, fmt.Sprintf("the %s capture's %s read of %s did not answer", label, route, issue)
	case r.Status != http.StatusOK:
		return r, fmt.Sprintf("the %s capture's %s read of %s answered %d", label, route, issue, r.Status)
	}
	return r, ""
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
	leftOutIssues := 0
	for _, issue := range h.Issues {
		if issue.Class == historyClassLeftOut {
			leftOutIssues++
		}
	}
	plan("left_out_issues", leftOutIssues, fmt.Sprintf("the plan's issues left out of both the events and the fill, %d of them written by the harness", len(h.Written)))
	if h.Feed == nil {
		out = append(out, historyReported(id("left_out_written"), nil, historyNoFile(resultsHistoryFeedFile)))
	} else {
		reason := fmt.Sprintf("the left-out issues the harness wrote for the run, as the feed records them; %d planned", len(h.Written))
		if h.Feed.WrittenError != "" {
			reason += "; the write failed: " + h.Feed.WrittenError
		}
		out = append(out, historyReported(id("left_out_written"), historyCount(len(h.Feed.Written)), reason))
	}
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

func historyBasisKey(b historyBasis) string {
	pr := ""
	if b.PullRequest != nil {
		pr = strconv.Itoa(*b.PullRequest)
	}
	return strings.Join([]string{b.Kind, strings.ToLower(b.Repo), b.Commit, b.Branch, b.MergeCommit, pr, strconv.FormatBool(b.Merged)}, "|")
}

func historyItems(a historyRouteAnswer) map[string]string {
	items := map[string]string{}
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
	var v historyVerdict
	excluded := map[string]int{}
	for _, x := range h.CIExcluded {
		excluded[x.Reason]++
	}
	var why []string
	for _, reason := range sortedKeys(excluded) {
		why = append(why, fmt.Sprintf("%s %d", reason, excluded[reason]))
	}
	note := ""
	if len(why) > 0 {
		note = fmt.Sprintf("; %d whole heads excluded (%s)", len(h.CIExcluded), strings.Join(why, ", "))
	}
	if len(h.CISubjects) == 0 {
		v.none = "the plan expects no CI subject of a whole head" + note
		return v.measure(measureAnswersCIUnreadWhole)
	}
	examined := 0
	for _, s := range h.CISubjects {
		for _, route := range historyRoutes {
			answer, missing := h.usableAnswer(historyCaptureHead, s.Issue, route)
			if missing != "" {
				v.unknown = append(v.unknown, missing)
				continue
			}
			seen, stated := false, false
			for _, c := range answer.Checks {
				if c.BlockID != s.Check {
					continue
				}
				for _, subject := range c.Subjects {
					if subject.Basis.Commit != s.SHA || (subject.Basis.Repo != "" && !strings.EqualFold(subject.Basis.Repo, s.Repo)) {
						continue
					}
					seen = true
					switch subject.CIState {
					case "":
						v.unknown = append(v.unknown, fmt.Sprintf("the head capture's %s answer of %s holds the subject at %s under check %s with no CI state, which is no answer about its CI", route, s.Issue, s.SHA, s.Check))
					case historyCIUnread:
						stated = true
						v.violations = append(v.violations, fmt.Sprintf("%s %s check %s at %s", s.Issue, route, s.Check, s.SHA))
					default:
						stated = true
					}
				}
			}
			switch {
			case !seen:
				v.unknown = append(v.unknown, fmt.Sprintf("the head capture's %s answer of %s holds no subject at %s under check %s", route, s.Issue, s.SHA, s.Check))
			case stated:
				examined++
			}
		}
	}
	v.passed = fmt.Sprintf("over the %d expected subjects of whole heads on both routes (%d read)", len(h.CISubjects), examined) + note
	return v.measure(measureAnswersCIUnreadWhole)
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
	var v historyVerdict
	compared, planned := 0, 0
	for _, issue := range h.Issues {
		if issue.Class != historyClassFed && issue.Class != historyClassFill {
			continue
		}
		planned++
		for _, route := range historyRoutes {
			head, headMissing := h.usableAnswer(historyCaptureHead, issue.Key, route)
			main, mainMissing := h.usableAnswer(historyCaptureMain, issue.Key, route)
			if headMissing != "" || mainMissing != "" {
				v.unknown = append(v.unknown, strings.TrimPrefix(headMissing+"; "+mainMissing, "; "))
				continue
			}
			compared++
			if diff := historyRouteDiff(head, main); len(diff) > 0 {
				v.violations = append(v.violations, fmt.Sprintf("%s %s: %s", issue.Key, route, historyExamplesOf(diff)))
			}
		}
	}
	if planned == 0 {
		v.none = "the plan holds no fed or filled issue"
	}
	v.passed = fmt.Sprintf("over %d answers, both routes of the plan's %d fed and filled issues", compared, planned)
	return v.measure(measureAnswersDifferFromMain)
}

const historyUnreadReadBound = "read_bound"

// historyAbsentReason is the reason a results read gives for a result the copy holds no answer
// to at the branch's tip, read from the stored state itself. The row's unread reason is read
// first, since an unread row carries no on-branch answer and still names the tip it was
// compared against: a row a failed read of GitHub left behind answers read_failed, and every
// other absence (no row, the row intake's read bound left unread, another unread reason, a row
// compared against another tip, a row with no on-branch answer) answers not_recorded. An empty
// reason means the state holds an answer at its tip.
func historyAbsentReason(s historyStaleState) string {
	switch {
	case !s.Row:
		return historyReasonNotRecorded
	case s.UnreadReason == historyComparedReadFailed:
		return historyComparedReadFailed
	case s.UnreadReason == historyUnreadReadBound:
		return historyReasonNotRecorded
	case s.UnreadReason != "":
		return historyReasonNotRecorded
	case s.OnBranch == nil || s.ComparedTip != s.Tip:
		return historyReasonNotRecorded
	}
	return ""
}

func (h *resultsHistoryInput) staleNoMeasure() measure {
	var v historyVerdict
	switch {
	case len(h.Stale) == 0:
		v.none = "the plan writes no stale no"
	case h.Window == nil:
		v.none = historyNoFile(resultsHistoryWindowFile)
	case h.StaleTip.StoredAt.IsZero():
		v.none = fmt.Sprintf("Dispatch's branch_tips never named the tip %s of the push that leaves the stale nos behind", h.StaleTip.Tip)
	}
	if v.none != "" {
		return v.measure(measureResultsStaleNo)
	}
	from, until := h.StaleTip.StoredAt, h.StaleTip.Until
	interval := until.Sub(from).Round(time.Second)
	stale := map[string]historyResult{}
	for _, r := range h.Stale {
		stale[r.Issue] = r
	}
	before, after, unstated, unsettled, absent := 0, 0, 0, 0, 0
	last, lastAt, doubtAt := map[string]bool{}, map[string]time.Time{}, map[string]time.Time{}
	restored, compared := map[string]bool{}, map[string]bool{}
	for _, r := range h.readsOf(historyReadStale) {
		result, planned := stale[r.Issue]
		switch {
		case !planned:
			continue
		case r.At.Before(from):
			before++
			continue
		case !until.IsZero() && !r.At.Before(until):
			after++
			continue
		case r.StateBefore == nil || r.StateAfter == nil || r.StateBefore.Error != "" || r.StateAfter.Error != "":
			unstated++
			doubtAt[r.Issue] = r.At
			continue
		}
		b, a := *r.StateBefore, *r.StateAfter
		var standings []historyStanding
		if r.Answer != nil {
			standings = historyStandingsAt(*r.Answer, result.Commit)
		}
		wantReason, sameReason := historyAbsentReason(b), historyAbsentReason(b) == historyAbsentReason(a)
		switch {
		case b.Tip == a.Tip && sameReason && wantReason != "":
			absent++
			last[r.Issue], lastAt[r.Issue] = true, r.At
			if len(standings) == 0 {
				v.violations = append(v.violations, fmt.Sprintf("stale read %d (%s) of %s holds no result at %s", r.ID, r.Route, r.Issue, result.Commit))
			}
			for _, s := range standings {
				if s.Answer != historyAnswerUnknown || s.Reason != wantReason {
					v.violations = append(v.violations, fmt.Sprintf("stale read %d (%s) of %s answered the result at %s %s (%s), where the stored state at the tip %s (row %t, unread %q) says unknown %s",
						r.ID, r.Route, r.Issue, result.Commit, s.Answer, s.Reason, b.Tip, b.Row, b.UnreadReason, wantReason))
				}
			}
			switch line, found := h.lineOf(r.Class, r.ID); {
			case !found || line.GitHubCalls == nil:
				v.unknown = append(v.unknown, fmt.Sprintf("stale read %d has no access line with github_calls", r.ID))
			case *line.GitHubCalls != 0:
				v.violations = append(v.violations, fmt.Sprintf("stale read %d (%s) of %s sent %d GitHub requests while no answer was stored", r.ID, r.Route, r.Issue, *line.GitHubCalls))
			}
		case b.Tip == a.Tip && sameReason:
			last[r.Issue], lastAt[r.Issue] = false, r.At
			restored[r.Issue] = true
			key := r.Issue + " " + r.Route
			if compared[key] {
				continue
			}
			compared[key] = true
			main, missing := h.usableAnswer(historyCaptureMain, r.Issue, r.Route)
			if missing != "" {
				v.unknown = append(v.unknown, "the reference failed: "+missing)
				continue
			}
			want := historyStandingsAt(main, result.Commit)
			if len(standings) == 0 || !historyStandingsEqual(standings, want) {
				v.violations = append(v.violations, fmt.Sprintf("stale read %d (%s) of %s, the first once the answer was stored at %s: the result at %s stands %s, main's %s",
					r.ID, r.Route, r.Issue, b.Tip, result.Commit, historyStandingsText(standings), historyStandingsText(want)))
			}
		default:
			unsettled++
			doubtAt[r.Issue] = r.At
		}
	}
	if absent == 0 && len(restored) == 0 && unsettled == 0 {
		v.none = fmt.Sprintf("no stale read in the interval holds both readings of the stored state (%d readings missing or failed)", unstated)
		return v.measure(measureResultsStaleNo)
	}
	if absent == 0 {
		v.unknown = append(v.unknown, "no stale read found the answer unstored at one tip before and after it: the run did not exercise a stale no with no stored answer")
	}
	for _, r := range h.Stale {
		holds, settled := last[r.Issue]
		switch {
		case !settled:
			v.unknown = append(v.unknown, fmt.Sprintf("no settled read of the stale result of %s at %s in the interval", r.Issue, r.Commit))
		case holds && doubtAt[r.Issue].After(lastAt[r.Issue]):
			v.unknown = append(v.unknown, fmt.Sprintf("the stale result of %s at %s had no stored answer at its last settled read, and the stored state of a later read in the interval could not be settled",
				r.Issue, r.Commit))
		case holds:
			v.violations = append(v.violations, fmt.Sprintf("the stale result of %s at %s still had no stored answer at the end of its interval of %s", r.Issue, r.Commit, interval))
		}
	}
	v.passed = fmt.Sprintf("over %d stale results from branch_tips naming %s at %s for %s: %d reads with no stored answer, %d results restored as main answers; %d reads unsettled, %d without the stored state, %d before and %d after the interval not judged",
		len(h.Stale), h.StaleTip.Tip, from.UTC().Format(time.RFC3339), interval, absent, len(restored), unsettled, unstated, before, after)
	return v.measure(measureResultsStaleNo)
}

func (h *resultsHistoryInput) leftOutReads() []historyRead {
	leftOut := map[string]bool{}
	for _, issue := range h.Issues {
		if issue.Class == historyClassLeftOut {
			leftOut[issue.Key] = true
		}
	}
	for _, key := range h.Written {
		leftOut[key] = true
	}
	reads := h.readsOf(historyReadWithheld)
	for _, label := range []string{historyCaptureBefore, historyCaptureHead} {
		a, held := h.Answers[label]
		if !held {
			continue
		}
		for _, r := range a.Reads {
			if !leftOut[r.Issue] {
				continue
			}
			r.Class = historyCaptureClass(label)
			if label == historyCaptureHead {
				if answer, missing := h.usableAnswer(label, r.Issue, r.Route); missing == "" {
					r.Answer = &answer
				}
			}
			reads = append(reads, r)
		}
	}
	return reads
}

func (h *resultsHistoryInput) withheldMeasure() measure {
	var v historyVerdict
	if len(h.Written) == 0 {
		v.violations = append(v.violations, "the plan holds no left-out issue the harness writes for the run: "+h.WrittenWhy)
	}
	switch {
	case h.Feed == nil:
		v.unknown = append(v.unknown, historyNoFile(resultsHistoryFeedFile))
	case h.Feed.WrittenError != "":
		v.violations = append(v.violations, "the harness could not write the left-out issue: "+h.Feed.WrittenError)
	default:
		for _, key := range h.Written {
			if !slices.Contains(h.Feed.Written, key) {
				v.violations = append(v.violations, fmt.Sprintf("the feed record holds no write of the left-out issue %s", key))
			}
		}
	}
	if h.Window == nil {
		v.none = historyNoFile(resultsHistoryWindowFile)
		return v.measure(measureResultsWithheld)
	}
	written := map[string]int{}
	for _, key := range h.Written {
		written[key] = 0
	}
	caused, notKnownReads, ownReads := 0, 0, 0
	reads := h.leftOutReads()
	for _, r := range reads {
		line, found := h.lineOf(r.Class, r.ID)
		switch {
		case !found:
			v.unknown = append(v.unknown, fmt.Sprintf("%s read %d of the left-out issue %s has no access line, so neither its GitHub sends nor its cause line can be read", r.Class, r.ID, r.Issue))
			continue
		case line.GitHubCalls == nil:
			v.unknown = append(v.unknown, fmt.Sprintf("%s read %d of the left-out issue %s has an access line with no github_calls", r.Class, r.ID, r.Issue))
		case *line.GitHubCalls != 0:
			v.violations = append(v.violations, fmt.Sprintf("%s read %d (%s) of the left-out issue %s sent %d GitHub requests", r.Class, r.ID, r.Route, r.Issue, *line.GitHubCalls))
		}
		if r.Answer == nil {
			continue
		}
		notKnown, _ := notKnownOf(*r.Answer)
		cause := line.Caused && slices.ContainsFunc(line.CauseCommits, func(c string) bool { return slices.Contains(h.Withheld[r.Issue], c) })
		if _, isWritten := written[r.Issue]; isWritten {
			written[r.Issue]++
			switch {
			case notKnown == 0:
				v.violations = append(v.violations, fmt.Sprintf("%s read %d (%s) of the written issue %s answered every fact known", r.Class, r.ID, r.Route, r.Issue))
			case !cause:
				v.violations = append(v.violations, fmt.Sprintf("%s read %d (%s) of the written issue %s answered not known with no cause line (%q) under its log_id naming a commit of its head",
					r.Class, r.ID, r.Route, r.Issue, historyCauseMessage))
			}
			continue
		}
		ownReads++
		if notKnown > 0 {
			notKnownReads++
			if cause {
				caused++
			}
		}
	}
	for _, key := range sortedKeys(written) {
		if written[key] == 0 {
			v.unknown = append(v.unknown, fmt.Sprintf("no read of the written issue %s holds an answer", key))
		}
	}
	if ownReads > 0 && caused == 0 {
		v.violations = append(v.violations, fmt.Sprintf("none of the %d reads of the copy's own left-out issues that held a not-known item (of %d) has a cause line (%q) under its log_id that names a commit of its left-out heads",
			notKnownReads, ownReads, historyCauseMessage))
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
	v.passed = fmt.Sprintf("over %d reads of the left-out issues (%d written by the harness), %d watches (%d comparison watches not judged, since a GET may compare two fixed commits)",
		len(reads), len(h.Written), len(h.Watches), len(h.Unwatched))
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
	v.violations = append(v.violations, h.equalsMain(w.Result.Issue, w.Result.Commit, &v.unknown)...)
	v.passed = fmt.Sprintf("refused once by %s, then recorded after %d tries, and both routes stand as main's", ruleIDOf(w.Result.Refuse), len(w.Tries))
	return v.measure(measureResultsRefusedWrite)
}

func (h *resultsHistoryInput) equalsMain(issue, commit string, unknown *[]string) []string {
	var out []string
	for _, route := range historyRoutes {
		got, headMissing := h.usableAnswer(historyCaptureHead, issue, route)
		want, mainMissing := h.usableAnswer(historyCaptureMain, issue, route)
		if headMissing != "" || mainMissing != "" {
			*unknown = append(*unknown, strings.TrimPrefix(headMissing+"; "+mainMissing, "; "))
			continue
		}
		at := historyStandingsAt(got, commit)
		switch {
		case len(at) == 0:
			out = append(out, fmt.Sprintf("the head capture's %s answer of %s holds no result at %s", route, issue, commit))
		case !historyStandingsEqual(at, historyStandingsAt(want, commit)):
			out = append(out, fmt.Sprintf("%s %s: the result at %s stands %s, main's %s", issue, route, commit,
				historyStandingsText(at), historyStandingsText(historyStandingsAt(want, commit))))
		}
	}
	return out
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

var historySendCallers = []struct{ line, caller string }{
	{"intake", "webhook_intake"}, {"get_comparisons", githubResultsCaller},
	{"fill", "results_history_fill"}, {"repair", "results_repair"},
}
