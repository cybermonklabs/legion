package main

import (
	"bufio"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/loadtest/githubfake"
)

const (
	resultsHistoryDispatchLogPrefix = "results-history-dispatch-"
	historyCauseMessage             = "dispatch: a results read could not learn a fact its answer rests on"
	historyMoveSettle               = 30 * time.Second
	historyReasonNotRecorded        = "not_recorded"
	historyUnreadableCode           = "GITHUB_UNREADABLE"
	historyBasisBranch              = "branch"
	historyExamples                 = 5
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
	historyFixedComparisonAllowed = "a fixed-commit comparison or the App's token"
)

var historyGetSendDependencies = []string{
	githubfake.DependencyCI, githubfake.DependencyCommitPulls, githubfake.DependencyDefaultBranch,
	githubfake.DependencyMergeState, githubfake.DependencyCommitMessages, githubfake.DependencyOnBranch,
}

var historySendCallers = []struct{ line, caller string }{
	{"result_writes", "api"}, {"intake", "webhook_intake"}, {"get_comparisons", githubResultsCaller},
	{"fill", "results_history_fill"}, {"repair", "results_repair"},
}

var historyMovedReadClasses = []string{historyReadComplete, historyReadStale, historyReadWithheld, historyReadMoved}

// resultsHistoryInput is what judge-input keeps of the results history part: the plan's counts,
// issues, whole heads, watches, refusal rules and stale result; the feed, window, fill and answers
// records; the unread facts' failed_by; the Dispatch access lines of the history's reads and the
// sums over every results GET's line; and the moves' reuse facts, which need the plan's history.
type resultsHistoryInput struct {
	Unread   string                    `json:"unread,omitempty"`
	Counts   historyPlanCounts         `json:"counts"`
	Issues   []historyIssue            `json:"issues"`
	Whole    []string                  `json:"whole_heads"`
	Watches  []string                  `json:"watches"`
	Refusals []string                  `json:"refusals"`
	Stale    *historyResult            `json:"stale,omitempty"`
	Feed     *historyFeedRecord        `json:"feed,omitempty"`
	Window   *historyWindowRecord      `json:"window,omitempty"`
	Fill     *historyFill              `json:"fill,omitempty"`
	Answers  map[string]historyAnswers `json:"answers,omitempty"`
	Facts    *historyUnreadRecord      `json:"unread_facts,omitempty"`
	Access   historyAccess             `json:"access"`
	Moves    historyMovesFacts         `json:"moves"`
}

// historyAccess is what the step's Dispatch logs hold of the build under test's results reads: each
// history read's access line by its User-Agent, the sums over every results GET's line, how many
// cause lines Dispatch logged, and each results GET log id an unread fact's failed_by names.
type historyAccess struct {
	Files       []string                     `json:"files"`
	Reads       map[string]historyAccessLine `json:"reads"`
	Get         historyGetSends              `json:"get"`
	Causes      int                          `json:"causes"`
	UnreadNamed []string                     `json:"unread_named,omitempty"`
}

type historyAccessLine struct {
	At              time.Time `json:"at"`
	Route           string    `json:"route"`
	Status          int       `json:"status"`
	GitHubCalls     *int64    `json:"github_calls,omitempty"`
	ComparisonCalls *int64    `json:"github_comparison_calls,omitempty"`
	LogID           string    `json:"log_id,omitempty"`
	Cause           bool      `json:"cause,omitempty"`
}

// historyGetSends sums the build under test's results GET access lines: how many, how many write no
// github_calls, how many send other than comparisons (github_calls is not github_comparison_calls,
// a missing github_comparison_calls read as 0), those sends, and the first such line.
type historyGetSends struct {
	Lines         int    `json:"lines"`
	NoCalls       int    `json:"no_github_calls"`
	Differing     int    `json:"differing"`
	NonComparison int64  `json:"non_comparison_sends"`
	First         string `json:"first,omitempty"`
}

// historyMovesFacts is what the window's reads answered after a move: how many reads made after a
// pushed move (its stored time, or 30 s after its push) answered, and each result that stood
// other_commit though, on the fake's tip timeline, its commit was on the check's basis branch then
// and held the basis's merge commit.
type historyMovesFacts struct {
	Examined int      `json:"examined"`
	Reused   []string `json:"reused,omitempty"`
	Unread   string   `json:"unread,omitempty"`
}

func historyAnswersFile(label string) string { return fmt.Sprintf(resultsHistoryAnswersFmt, label) }

func resultsHistoryRequiredFiles() []string {
	return []string{resultsHistoryPlanFile, resultsHistoryFeedFile, resultsHistoryWindowFile,
		historyAnswersFile(historyCaptureBefore), historyAnswersFile(historyCaptureHead)}
}

func readStepResultsHistory(step string) (*resultsHistoryInput, error) {
	plan, found, err := readStepFile[resultsHistoryPlan](filepath.Join(step, resultsHistoryPlanFile), "results history plan", "a results history plan", true)
	if err != nil {
		return nil, err
	}
	if !found {
		for _, f := range append(resultsHistoryRequiredFiles()[1:], resultsHistoryFillFile, historyAnswersFile(historyCaptureMain), historyUnreadFile) {
			if _, err := os.Stat(filepath.Join(step, f)); err == nil {
				return nil, fmt.Errorf("the step holds %s and no %s", f, resultsHistoryPlanFile)
			}
		}
		return nil, nil
	}
	h := &resultsHistoryInput{Counts: plan.Counts, Issues: plan.Issues, Answers: map[string]historyAnswers{}}
	for _, head := range plan.Heads {
		if head.Whole {
			h.Whole = append(h.Whole, head.SHA)
		}
	}
	for _, w := range plan.Watches {
		h.Watches = append(h.Watches, w.ID)
	}
	refusal := func(r *githubfake.Rule) {
		if r != nil && r.Status != 0 && !slices.Contains(h.Refusals, r.ID) {
			h.Refusals = append(h.Refusals, r.ID)
		}
	}
	for i, r := range plan.Prewindow.Results {
		refusal(r.Refuse)
		if r.Kind == historyResultStaleNo {
			h.Stale = &plan.Prewindow.Results[i]
		}
	}
	for _, s := range plan.Window {
		refusal(s.Rule)
		if s.Result != nil {
			refusal(s.Result.Refuse)
		}
	}
	if h.Feed, err = readHistoryRecord[historyFeedRecord](step, resultsHistoryFeedFile, "results history feed record"); err != nil {
		return nil, err
	}
	if h.Window, err = readHistoryRecord[historyWindowRecord](step, resultsHistoryWindowFile, "results history window record"); err != nil {
		return nil, err
	}
	if h.Fill, err = readHistoryRecord[historyFill](step, resultsHistoryFillFile, "results history fill record"); err != nil {
		return nil, err
	}
	if h.Facts, err = readHistoryRecord[historyUnreadRecord](step, historyUnreadFile, "results history unread facts"); err != nil {
		return nil, err
	}
	for _, label := range []string{historyCaptureBefore, historyCaptureHead, historyCaptureMain} {
		a, err := readHistoryRecord[historyAnswers](step, historyAnswersFile(label), "results history answers")
		if err != nil {
			return nil, err
		}
		if a != nil {
			h.Answers[label] = *a
		}
	}
	if h.Access, err = readHistoryAccess(step, h.Facts); err != nil {
		return nil, err
	}
	h.Moves = historyMovesOf(plan, h.Window)
	if h.Window != nil {
		for i := range h.Window.Reads {
			if r := &h.Window.Reads[i]; r.Class != historyReadStale && r.Class != historyReadWithheld {
				r.Answer = nil
			}
		}
	}
	return h, nil
}

func readHistoryRecord[T any](step, file, noun string) (*T, error) {
	v, found, err := readStepFile[T](filepath.Join(step, file), noun, "a "+noun, true)
	if err != nil || !found {
		return nil, err
	}
	return &v, nil
}

func readHistoryAccess(step string, facts *historyUnreadRecord) (historyAccess, error) {
	acc := historyAccess{Reads: map[string]historyAccessLine{}, Files: []string{}}
	var paths []string
	for _, pattern := range []string{finalLogPrefix + "*" + finalLogSuffix, resultsHistoryDispatchLogPrefix + "*.log"} {
		matches, err := filepath.Glob(filepath.Join(step, pattern))
		if err != nil {
			return acc, err
		}
		for _, m := range matches {
			if filepath.Base(m) != resultsHistoryDispatchLogPrefix+historyCaptureMain+".log" {
				paths = append(paths, m)
			}
		}
	}
	failedBy := map[string][]string{}
	if facts != nil {
		for _, table := range sortedKeys(facts.FailedBy) {
			for _, id := range facts.FailedBy[table] {
				failedBy[id] = append(failedBy[id], table)
			}
		}
	}
	mainAgent := historyUserAgentPrefix + historyCaptureClass(historyCaptureMain) + "/"
	causes, logged := map[string]bool{}, map[string]bool{}
	for _, path := range paths {
		acc.Files = append(acc.Files, filepath.Base(path))
		if err := acc.read(path, mainAgent, failedBy, causes, logged); err != nil {
			return acc, err
		}
	}
	acc.Causes = len(causes)
	for ua, line := range acc.Reads {
		if line.LogID != "" && causes[line.LogID] {
			line.Cause = true
			acc.Reads[ua] = line
		}
	}
	return acc, nil
}

func (acc *historyAccess) read(path, mainAgent string, failedBy map[string][]string, causes, logged map[string]bool) error {
	f, err := os.Open(path)
	if err != nil {
		return fmt.Errorf("the step's Dispatch log: %w", err)
	}
	defer func() { _ = f.Close() }()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<16), 1<<22)
	for sc.Scan() {
		text := sc.Text()
		if !strings.Contains(text, "/issues/{key}/results") && !strings.Contains(text, "/issues/{key}/checks") &&
			!strings.Contains(text, historyUserAgentPrefix) && !strings.Contains(text, historyCauseMessage) {
			continue
		}
		fields, err := parseLineFields(strings.TrimSpace(text))
		if err != nil {
			continue
		}
		var logID, msg string
		var calls, comparison *int64
		for _, field := range fields {
			switch field.Key {
			case "log_id":
				logID = field.Value
			case "msg":
				msg = field.Value
			case "github_calls", "github_comparison_calls":
				n, err := strconv.ParseInt(field.Value, 10, 64)
				if err != nil {
					continue
				}
				if field.Key == "github_calls" {
					calls = &n
				} else {
					comparison = &n
				}
			}
		}
		if msg == historyCauseMessage {
			if logID != "" {
				causes[logID] = true
			}
			continue
		}
		line, err := requestLineOf(time.Time{}, fields)
		if err != nil || strings.HasPrefix(line.UserAgent, mainAgent) || (logID != "" && logged[logID]) {
			continue
		}
		if logID != "" {
			logged[logID] = true
		}
		access := historyAccessLine{At: line.At, Route: line.Route, Status: line.Status, GitHubCalls: calls, ComparisonCalls: comparison, LogID: logID}
		if strings.HasPrefix(line.UserAgent, historyUserAgentPrefix) {
			if _, seen := acc.Reads[line.UserAgent]; !seen {
				acc.Reads[line.UserAgent] = access
			}
		}
		if line.Method != http.MethodGet || !keepResults(map[string]string{"method": line.Method, "route": line.Route}) {
			continue
		}
		acc.Get.Lines++
		if tables, named := failedBy[logID]; named && logID != "" {
			acc.UnreadNamed = append(acc.UnreadNamed, fmt.Sprintf("%s names the log id %s of GET %s at %s", strings.Join(tables, " and "), logID, line.Path, line.At.UTC().Format(time.RFC3339)))
		}
		if calls == nil {
			acc.Get.NoCalls++
			continue
		}
		var compared int64
		if comparison != nil {
			compared = *comparison
		}
		if d := *calls - compared; d != 0 {
			acc.Get.Differing++
			acc.Get.NonComparison += max(d, -d)
			if acc.Get.First == "" {
				acc.Get.First = fmt.Sprintf("GET %s at %s (%s): github_calls %d, github_comparison_calls %d",
					line.Path, line.At.UTC().Format(time.RFC3339), line.UserAgent, *calls, compared)
			}
		}
	}
	if err := sc.Err(); err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	return nil
}

func historyMovesOf(plan resultsHistoryPlan, window *historyWindowRecord) historyMovesFacts {
	switch {
	case window == nil:
		return historyMovesFacts{Unread: "the step holds no " + resultsHistoryWindowFile}
	case len(window.Moves) == 0:
		return historyMovesFacts{Unread: resultsHistoryWindowFile + " holds no move the fake took"}
	}
	branchKey := func(repo, branch string) string { return strings.ToLower(repo) + " " + branch }
	ancestries := map[string]*githubfake.Ancestry{}
	tips := map[string]string{}
	for _, r := range plan.History.Repositories {
		ancestries[strings.ToLower(r.Repository)] = githubfake.NewAncestry(r)
		for branch, tip := range r.Branches {
			tips[branchKey(r.Repository, branch)] = tip
		}
	}
	type effective struct {
		key, tip string
		at       time.Time
	}
	var timeline []effective
	var first time.Time
	for _, m := range window.Moves {
		var at time.Time
		for _, s := range window.Steps {
			if !strings.EqualFold(s.Repo, m.Repository) || s.Branch != m.Branch || s.Tip != m.Tip {
				continue
			}
			switch {
			case !s.StoredAt.IsZero():
				at = s.StoredAt
			case !s.PushedAt.IsZero():
				at = s.PushedAt.Add(historyMoveSettle)
			}
			break
		}
		if at.IsZero() {
			continue
		}
		timeline = append(timeline, effective{key: branchKey(m.Repository, m.Branch), tip: m.Tip, at: at})
		if first.IsZero() || at.Before(first) {
			first = at
		}
	}
	if len(timeline) == 0 {
		return historyMovesFacts{Unread: "no move the fake took has a window step that pushed it"}
	}
	tipAt := func(key string, t time.Time) string {
		tip := tips[key]
		for _, e := range timeline {
			if e.key == key && !e.at.After(t) {
				tip = e.tip
			}
		}
		return tip
	}
	issueRepo := map[string]string{}
	for _, issue := range plan.Issues {
		issueRepo[issue.Key] = issue.Repo
	}
	var facts historyMovesFacts
	for _, r := range window.Reads {
		if r.Answer == nil || !slices.Contains(historyMovedReadClasses, r.Class) || r.At.Before(first) {
			continue
		}
		facts.Examined++
		for _, c := range r.Answer.Checks {
			for _, s := range c.Results {
				if s.Answer != historyAnswerOtherCommit {
					continue
				}
				for _, b := range c.ComparedWith {
					if b.Kind != historyBasisBranch || b.MergeCommit == "" {
						continue
					}
					repo := b.Repo
					if repo == "" {
						repo = issueRepo[r.Issue]
					}
					if s.Repo != "" && !strings.EqualFold(s.Repo, repo) {
						continue
					}
					a := ancestries[strings.ToLower(repo)]
					tip := tipAt(branchKey(repo, b.Branch), r.At)
					if a == nil || tip == "" || !a.Contains(tip, s.Commit) || !a.Contains(s.Commit, b.MergeCommit) {
						continue
					}
					facts.Reused = append(facts.Reused, fmt.Sprintf("%s read %d of %s at %s: result %s at %s stands other_commit, and %s's tip %s then held it and it holds the merge %s",
						r.Class, r.ID, r.Issue, r.At.UTC().Format(time.RFC3339), s.ID, s.Commit, b.Branch, tip, b.MergeCommit))
					break
				}
			}
		}
	}
	return facts
}

func resultsHistoryMeasures(in judgeInput) []measure {
	h := in.ResultsHistory
	if h == nil {
		return nil
	}
	var out []measure
	out = append(out, h.countMeasures()...)
	out = append(out, h.completeReadMeasures()...)
	out = append(out, h.nonComparisonMeasure())
	out = append(out, h.getSendMeasures()...)
	out = append(out, h.ciUnreadMeasure(), h.differFromMainMeasure(), h.staleNoMeasure(), h.withheldMeasure(),
		h.refusedWriteMeasure(), h.movesMeasure(), h.fillMeasure())
	out = append(out, historySendsMeasures(in.Window)...)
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

// historyVerdict is a line of violations: it fails on any, is unmeasured where nothing it judges
// ran (none) or where something it needs it could not read (unknown), and passes at 0 otherwise.
type historyVerdict struct {
	violations, unknown []string
	none                string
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
	return historyGated(id, 0, compareAtMost, historyCount(0), "")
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

func historyRecorded(w historyWrite) bool {
	return slices.ContainsFunc(w.Tries, func(t historyTry) bool { return t.Status/100 == 2 })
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
	plan("left_out_heads", h.Counts.LeftOutHeads, "")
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
		if !historyRecorded(w) {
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
	before, hasBefore := h.Answers[historyCaptureBefore]
	head, hasHead := h.Answers[historyCaptureHead]
	var nos, changed *float64
	nosReason, changedReason := "", ""
	if hasBefore {
		nos = historyCount(historyNos(before))
	} else {
		nosReason = historyNoFile(historyAnswersFile(historyCaptureBefore))
	}
	if hasBefore && hasHead {
		changed = historyCount(len(historyChanged(before, head)))
	} else {
		changedReason = "the step holds no " + historyAnswersFile(historyCaptureBefore) + " or no " + historyAnswersFile(historyCaptureHead)
	}
	out = append(out, historyReported(id("nos_before_moves"), nos, nosReason), historyReported(id("answers_moves_changed"), changed, changedReason))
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
	case len(zero) > 0:
		out = append(out, historyGated(measureHistoryCounts, historyCountsLimit, compareAtLeast, nil, "the run does not count: its "+strings.Join(zero, ", ")+" number 0"))
	case len(unread) > 0:
		out = append(out, historyGated(measureHistoryCounts, historyCountsLimit, compareAtLeast, nil, "the run's "+strings.Join(unread, ", ")+" are not counted"))
	default:
		out = append(out, historyGated(measureHistoryCounts, historyCountsLimit, compareAtLeast, &least, "the least of seeded heads, whole heads, results on fed and filled heads, nos before the moves and answers the moves changed"))
	}
	return out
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

func (h *resultsHistoryInput) fillMeasure() measure {
	if h.Fill == nil {
		return measure{ID: measureResultsFill, State: measureUnmeasured, Reason: historyNoFile(resultsHistoryFillFile)}
	}
	return measure{ID: measureResultsFill, State: measurePass, Reason: h.fillReason()}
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

func (h *resultsHistoryInput) completeReadMeasures() []measure {
	reads := h.readsOf(historyReadComplete)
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
	lines, noCalls := 0, 0
	for _, r := range reads {
		line, found := h.lineOf(r.Class, r.ID)
		switch {
		case !found:
		case line.GitHubCalls == nil:
			noCalls++
		default:
			lines++
			calls += *line.GitHubCalls
		}
	}
	callsReason := fmt.Sprintf("over the access lines of %d of the %d complete-evidence reads", lines, len(reads))
	switch {
	case lines == 0 && noCalls > 0:
		out = append(out, historyGated(measureCompleteReadsCalls, 0, compareAtMost, nil, fmt.Sprintf("the access lines of %d complete-evidence reads write no github_calls", noCalls)))
	case lines == 0:
		out = append(out, historyGated(measureCompleteReadsCalls, 0, compareAtMost, nil, fmt.Sprintf("the step's Dispatch logs (%s) hold the access line of none of the %d complete-evidence reads", strings.Join(h.Access.Files, ", "), len(reads))))
	default:
		m := historyGated(measureCompleteReadsCalls, 0, compareAtMost, new(float64(calls)), callsReason)
		m.Basis = &measureBasis{AtOrBelow: int64(lines), Total: int64(len(reads))}
		out = append(out, m)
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

func (h *resultsHistoryInput) captureSends(label string) (sends map[string]int, unknown []string, examined int) {
	a, held := h.Answers[label]
	if !held {
		return nil, []string{historyNoFile(historyAnswersFile(label))}, 0
	}
	sends = map[string]int{}
	for _, r := range a.Reads {
		examined++
		line, found := h.lineOf(historyCaptureClass(label), r.ID)
		switch {
		case found && line.GitHubCalls != nil && *line.GitHubCalls == 0:
			continue
		case r.Fake == nil:
			why := "no access line"
			if found {
				why = "an access line that writes no github_calls"
				if line.GitHubCalls != nil {
					why = fmt.Sprintf("github_calls %d", *line.GitHubCalls)
				}
			}
			unknown = append(unknown, fmt.Sprintf("%s capture read %d (%s %s) has %s and no fake count by dependency", label, r.ID, r.Issue, r.Route, why))
			continue
		case !found || line.GitHubCalls == nil:
			if slices.ContainsFunc(historyGetSendDependencies, func(d string) bool { return r.Fake[d] != 0 }) || r.Fake[githubfake.DependencyOther] != 0 {
				unknown = append(unknown, fmt.Sprintf("%s capture read %d (%s %s) has no access line with github_calls, and the fake counted requests while it was in flight", label, r.ID, r.Issue, r.Route))
			}
			continue
		}
		for d, n := range r.Fake {
			sends[d] += n
		}
	}
	return sends, unknown, examined
}

func (h *resultsHistoryInput) nonComparisonMeasure() measure {
	g := h.Access.Get
	if g.Lines == 0 {
		return historyGated(measureGetNonComparisonSends, 0, compareAtMost, nil, fmt.Sprintf("the step's Dispatch logs (%s) hold no access line of a results GET", strings.Join(h.Access.Files, ", ")))
	}
	other := 0
	var named, unknown []string
	for _, label := range []string{historyCaptureBefore, historyCaptureHead} {
		sends, _, _ := h.captureSends(label)
		for _, d := range sortedKeys(sends) {
			if d == githubfake.DependencyFixedComparison || d == githubfake.DependencyToken || sends[d] == 0 {
				continue
			}
			other += sends[d]
			named = append(named, fmt.Sprintf("%s %s %d", label, d, sends[d]))
		}
	}
	value := g.NonComparison + int64(other)
	reason := fmt.Sprintf("%d of %d results GET access lines send other than comparisons (%d sends)", g.Differing, g.Lines, g.NonComparison)
	if g.First != "" {
		reason += ", first " + g.First
	}
	reason += fmt.Sprintf("; the fake counted %d requests other than %s while a capture read that sent requests was in flight", other, historyFixedComparisonAllowed)
	if len(named) > 0 {
		reason += ": " + strings.Join(named, ", ")
	}
	if value == 0 && g.NoCalls > 0 {
		unknown = append(unknown, fmt.Sprintf("%d of %d results GET access lines write no github_calls", g.NoCalls, g.Lines))
		return historyGated(measureGetNonComparisonSends, 0, compareAtMost, nil, strings.Join(unknown, "; "))
	}
	m := historyGated(measureGetNonComparisonSends, 0, compareAtMost, new(float64(value)), reason)
	m.Basis = &measureBasis{AtOrBelow: int64(g.Lines - g.Differing - g.NoCalls), Total: int64(g.Lines)}
	return m
}

func (h *resultsHistoryInput) getSendMeasures() []measure {
	sends, unknown, examined := h.captureSends(historyCaptureHead)
	var out []measure
	for _, d := range historyGetSendDependencies {
		id := fmt.Sprintf(measureGetSendsFormat, d)
		switch {
		case sends == nil:
			out = append(out, historyGated(id, 0, compareAtMost, nil, unknown[0]))
		case sends[d] > 0:
			out = append(out, historyGated(id, 0, compareAtMost, historyCount(sends[d]), fmt.Sprintf("the fake counted %d %s requests while the head capture's reads that sent requests were in flight", sends[d], d)))
		case examined == 0:
			out = append(out, historyGated(id, 0, compareAtMost, nil, "the head capture holds no read"))
		case len(unknown) > 0:
			out = append(out, historyGated(id, 0, compareAtMost, nil, historyExamplesOf(unknown)))
		default:
			out = append(out, historyGated(id, 0, compareAtMost, historyCount(0), fmt.Sprintf("over the head capture's %d reads", examined)))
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

func historyNos(a historyAnswers) int {
	seen := map[string]bool{}
	for _, issue := range a.Issues {
		for _, route := range sortedKeys(issue.Routes) {
			for _, c := range issue.Routes[route].Checks {
				if c.PassAnswer == historyAnswerNo {
					seen[issue.Key+" "+c.BlockID+" pass"] = true
				}
				for _, s := range c.Subjects {
					if s.Answer == historyAnswerNo {
						seen[issue.Key+" "+c.BlockID+" subject "+historyBasisKey(s.Basis)] = true
					}
				}
				for _, r := range c.Results {
					if r.Answer == historyAnswerOtherCommit {
						seen[issue.Key+" "+c.BlockID+" result "+r.ID] = true
					}
				}
			}
		}
	}
	return len(seen)
}

func historyChanged(before, after historyAnswers) []string {
	held := map[string]historyIssueAnswers{}
	for _, issue := range after.Issues {
		held[issue.Key] = issue
	}
	seen := map[string]bool{}
	var out []string
	for _, issue := range before.Issues {
		later, ok := held[issue.Key]
		if !ok {
			continue
		}
		for _, route := range sortedKeys(issue.Routes) {
			afterRoute, ok := later.Routes[route]
			if !ok {
				continue
			}
			was, is := historyItems(issue.Routes[route]), historyItems(afterRoute)
			for _, k := range sortedKeys(was) {
				if v, ok := is[k]; ok && v != was[k] && !seen[issue.Key+" "+k] {
					seen[issue.Key+" "+k] = true
					out = append(out, issue.Key+" "+k)
				}
			}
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
	examined := map[string]bool{}
	var unread []string
	for _, issue := range head.Issues {
		for _, route := range sortedKeys(issue.Routes) {
			for _, c := range issue.Routes[route].Checks {
				for _, s := range c.Subjects {
					if !whole[s.Basis.Commit] {
						continue
					}
					key := issue.Key + " " + c.BlockID + " " + s.Basis.Commit
					if s.CIState == historyCIUnread && !examined[key] {
						unread = append(unread, fmt.Sprintf("%s check %s at %s (%s)", issue.Key, c.BlockID, s.Basis.Commit, route))
					}
					examined[key] = true
				}
			}
		}
	}
	if len(examined) == 0 {
		return historyGated(measureAnswersCIUnreadWhole, 0, compareAtMost, nil, "the head capture holds no subject at a whole head")
	}
	reason := fmt.Sprintf("of %d subjects at whole heads", len(examined))
	if len(unread) > 0 {
		reason += ": " + historyExamplesOf(unread)
	}
	return historyGated(measureAnswersCIUnreadWhole, 0, compareAtMost, historyCount(len(unread)), reason)
}

func (h *resultsHistoryInput) differFromMainMeasure() measure {
	head, hasHead := h.Answers[historyCaptureHead]
	main, hasMain := h.Answers[historyCaptureMain]
	switch {
	case !hasHead:
		return historyGated(measureAnswersDifferFromMain, 0, compareAtMost, nil, historyNoFile(historyAnswersFile(historyCaptureHead)))
	case !hasMain:
		return historyGated(measureAnswersDifferFromMain, 0, compareAtMost, nil, historyNoFile(historyAnswersFile(historyCaptureMain)))
	}
	mainOf := map[string]historyIssueAnswers{}
	for _, issue := range main.Issues {
		mainOf[issue.Key] = issue
	}
	class := h.issueClass()
	var v historyVerdict
	compared := 0
	for _, issue := range head.Issues {
		if c := class[issue.Key]; c != historyClassFed && c != historyClassFill {
			continue
		}
		for _, route := range sortedKeys(issue.Routes) {
			m, ok := mainOf[issue.Key].Routes[route]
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
	return v.measure(measureAnswersDifferFromMain)
}

func (h *resultsHistoryInput) mainAnswer(issue, route string) (historyRouteAnswer, bool) {
	main, held := h.Answers[historyCaptureMain]
	if !held {
		return historyRouteAnswer{}, false
	}
	for _, i := range main.Issues {
		if i.Key == issue {
			a, ok := i.Routes[route]
			return a, ok
		}
	}
	return historyRouteAnswer{}, false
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

func (h *resultsHistoryInput) staleNoMeasure() measure {
	reads := h.readsOf(historyReadStale)
	if h.Stale == nil {
		return historyGated(measureResultsStaleNo, 0, compareAtMost, nil, "the plan writes no stale_no result")
	}
	if len(reads) == 0 {
		why := "no stale read ran"
		if h.Window == nil {
			why = historyNoFile(resultsHistoryWindowFile)
		}
		return historyGated(measureResultsStaleNo, 0, compareAtMost, nil, why)
	}
	var v historyVerdict
	before := 0
	known := -1
	for i, r := range reads {
		if r.Answer == nil {
			v.unknown = append(v.unknown, fmt.Sprintf("stale read %d records no answer", r.ID))
			continue
		}
		standing := historyStandingsAt(*r.Answer, h.Stale.Commit)
		if len(standing) == 0 {
			v.violations = append(v.violations, fmt.Sprintf("stale read %d (%s) holds no result at %s", r.ID, r.Route, h.Stale.Commit))
			continue
		}
		if !slices.ContainsFunc(standing, func(s historyStanding) bool { return s.Answer == historyAnswerUnknown }) {
			known = i
			break
		}
		before++
		for _, s := range standing {
			if s.Answer != historyAnswerUnknown || s.Reason != historyReasonNotRecorded {
				v.violations = append(v.violations, fmt.Sprintf("stale read %d (%s) before the answer was known: result %s stands %s (%s), not unknown (%s)",
					r.ID, r.Route, s.ID, s.Answer, s.Reason, historyReasonNotRecorded))
			}
		}
		line, found := h.lineOf(r.Class, r.ID)
		switch {
		case !found || line.GitHubCalls == nil:
			v.unknown = append(v.unknown, fmt.Sprintf("stale read %d has no access line with github_calls", r.ID))
		case *line.GitHubCalls != 0:
			v.violations = append(v.violations, fmt.Sprintf("stale read %d (%s) before the answer was known sent %d GitHub requests", r.ID, r.Route, *line.GitHubCalls))
		}
	}
	if before == 0 && len(v.violations) == 0 {
		v.violations = append(v.violations, fmt.Sprintf("no stale read answered the result at %s not known: the first read already knew it", h.Stale.Commit))
	}
	if known < 0 {
		v.violations = append(v.violations, fmt.Sprintf("the result at %s stood not known at each of the %d stale reads", h.Stale.Commit, len(reads)))
		return v.measure(measureResultsStaleNo)
	}
	first := reads[known]
	main, held := h.mainAnswer(first.Issue, first.Route)
	if !held {
		v.unknown = append(v.unknown, fmt.Sprintf("the main capture holds no %s answer of %s", first.Route, first.Issue))
	} else if diff := historyRouteDiff(*first.Answer, main); len(diff) > 0 {
		v.violations = append(v.violations, fmt.Sprintf("the first known stale read %d (%s) differs from main's: %s", first.ID, first.Route, historyExamplesOf(diff)))
	}
	return v.measure(measureResultsStaleNo)
}

func (h *resultsHistoryInput) withheldMeasure() measure {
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
		if line, found := h.lineOf(r.Class, r.ID); found && line.Cause {
			caused++
		}
	}
	if caused == 0 {
		v.violations = append(v.violations, fmt.Sprintf("none of the %d left-out reads that held a not-known item (of %d) has a cause line (%q) under its access line's log_id",
			notKnown, len(reads), historyCauseMessage))
	}
	if len(h.Watches) == 0 {
		v.unknown = append(v.unknown, "the plan names no watch of a withheld fact")
		reads = nil
	}
	for _, r := range reads {
		if r.Rules == nil {
			v.unknown = append(v.unknown, fmt.Sprintf("left-out read %d records no watch's matches while it was in flight", r.ID))
			continue
		}
		for _, rule := range h.Watches {
			if n := r.Rules[rule]; n > 0 {
				v.violations = append(v.violations, fmt.Sprintf("the fake counted %d reads of the withheld fact the watch %s names while left-out read %d of %s was in flight", n, rule, r.ID, r.Issue))
			}
		}
	}
	v.violations = append(v.violations, h.Access.UnreadNamed...)
	if h.Facts == nil {
		v.unknown = append(v.unknown, historyNoFile(historyUnreadFile))
	}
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
	if len(w.Tries) < 2 || !historyRecorded(historyWrite{Tries: w.Tries[1:]}) {
		v.violations = append(v.violations, fmt.Sprintf("no try after the first was recorded (%d tries)", len(w.Tries)))
	}
	head, hasHead := h.Answers[historyCaptureHead]
	if !hasHead {
		v.unknown = append(v.unknown, historyNoFile(historyAnswersFile(historyCaptureHead)))
		return v.measure(measureResultsRefusedWrite)
	}
	compared := 0
	for _, issue := range head.Issues {
		if issue.Key != w.Result.Issue {
			continue
		}
		for _, route := range sortedKeys(issue.Routes) {
			main, held := h.mainAnswer(issue.Key, route)
			if !held {
				v.unknown = append(v.unknown, fmt.Sprintf("the main capture holds no %s answer of %s", route, issue.Key))
				continue
			}
			got, want := historyStandingsAt(issue.Routes[route], w.Result.Commit), historyStandingsAt(main, w.Result.Commit)
			if len(got) == 0 {
				v.violations = append(v.violations, fmt.Sprintf("the head capture's %s answer of %s holds no result at %s", route, issue.Key, w.Result.Commit))
				continue
			}
			compared++
			if !historyStandingsEqual(got, want) {
				v.violations = append(v.violations, fmt.Sprintf("%s %s: the result at %s stands %s, main's %s", issue.Key, route, w.Result.Commit, historyStandingsText(got), historyStandingsText(want)))
			}
		}
	}
	if compared == 0 && len(v.violations) == 0 && len(v.unknown) == 0 {
		v.violations = append(v.violations, fmt.Sprintf("the head capture holds no answer of %s", w.Result.Issue))
	}
	return v.measure(measureResultsRefusedWrite)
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
	switch {
	case len(f.Reused) > 0:
		return historyGated(measureResultsMovesNoReused, 0, compareAtMost, historyCount(len(f.Reused)), historyExamplesOf(f.Reused))
	case f.Unread != "":
		return historyGated(measureResultsMovesNoReused, 0, compareAtMost, nil, f.Unread)
	case f.Examined == 0:
		return historyGated(measureResultsMovesNoReused, 0, compareAtMost, nil, "no window read answered after a pushed move")
	}
	return historyGated(measureResultsMovesNoReused, 0, compareAtMost, historyCount(0), fmt.Sprintf("over %d window reads after a pushed move", f.Examined))
}

func historySendsMeasures(window windowSeries) []measure {
	var out []measure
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
