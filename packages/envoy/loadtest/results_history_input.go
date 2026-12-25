package main

import (
	"bufio"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/loadtest/githubfake"
)

const (
	resultsHistoryDispatchLogPrefix = "results-history-dispatch-"
	historyCauseMessage             = "dispatch: a results read could not learn a fact its answer rests on"
	historyBasisBranch              = "branch"
)

var historyResultWriteRoutes = []string{"/api/v1/issues/{key}/results", "/api/v2/issues/{key}/results"}

var historyMovedReadClasses = []string{historyReadComplete, historyReadStale, historyReadWithheld, historyReadMoved}

var historyFullSHA = regexp.MustCompile(`^[0-9a-f]{40}$`)

type resultsHistoryInput struct {
	Unread   string                    `json:"unread,omitempty"`
	FillOnly bool                      `json:"fill_only,omitempty"`
	Counts   historyPlanCounts         `json:"counts"`
	Issues   []historyIssue            `json:"issues"`
	LeftOut  historyLeftOut            `json:"left_out"`
	Withheld map[string][]string       `json:"withheld,omitempty"`
	Whole    []string                  `json:"whole_heads"`
	Watches  []string                  `json:"watches"`
	Refusals []string                  `json:"refusals"`
	Carried  []historyResult           `json:"carried,omitempty"`
	Stale    []historyResult           `json:"stale,omitempty"`
	StaleTip historyStaleTip           `json:"stale_tip"`
	Tips     []historyTipFact          `json:"tips,omitempty"`
	Feed     *historyFeedRecord        `json:"feed,omitempty"`
	Window   *historyWindowRecord      `json:"window,omitempty"`
	Fill     *historyFill              `json:"fill,omitempty"`
	Answers  map[string]historyAnswers `json:"answers,omitempty"`
	Facts    *historyUnreadRecord      `json:"unread_facts,omitempty"`
	Access   historyAccess             `json:"access"`
	Moves    historyMovesFacts         `json:"moves"`
}

type historyStaleTip struct {
	Repo     string    `json:"repo,omitempty"`
	Branch   string    `json:"branch,omitempty"`
	Tip      string    `json:"tip,omitempty"`
	StoredAt time.Time `json:"stored_at,omitzero"`
}

type historyTipFact struct {
	Class  string `json:"class"`
	Read   int64  `json:"read"`
	Result string `json:"result"`
	Branch string `json:"branch"`
	Tip    string `json:"tip"`
	Held   bool   `json:"held"`
}

type historyAccess struct {
	Files       []string                     `json:"files"`
	Reads       map[string]historyAccessLine `json:"reads"`
	Get         historyGetSends              `json:"get"`
	Writes      historyWriteSends            `json:"writes"`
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
	Caused          bool      `json:"caused,omitempty"`
	CauseCommits    []string  `json:"cause_commits,omitempty"`
}

type historyGetSends struct {
	Lines         int    `json:"lines"`
	NoCalls       int    `json:"no_github_calls"`
	Differing     int    `json:"differing"`
	NonComparison int64  `json:"non_comparison_sends"`
	First         string `json:"first,omitempty"`
}

type historyWriteSends struct {
	Lines   int   `json:"lines"`
	NoCalls int   `json:"no_github_calls"`
	Calls   int64 `json:"github_calls"`
}

type historyMovesFacts struct {
	Examined   int      `json:"examined"`
	Reused     []string `json:"reused,omitempty"`
	Unread     string   `json:"unread,omitempty"`
	Unstored   []string `json:"unstored,omitempty"`
	Unexamined []string `json:"unexamined,omitempty"`
}

func historyAnswersFile(label string) string { return fmt.Sprintf(resultsHistoryAnswersFmt, label) }

func historyUnreadFile(label string) string { return fmt.Sprintf(historyUnreadFmt, label) }

func resultsHistoryRequiredFiles() []string {
	return []string{resultsHistoryPlanFile, resultsHistoryFeedFile, resultsHistoryWindowFile,
		historyAnswersFile(historyCaptureBefore), historyAnswersFile(historyCaptureHead)}
}

func readStepResultsHistory(step string, ws, we time.Time) (*resultsHistoryInput, error) {
	plan, found, err := readStepFile[resultsHistoryPlan](filepath.Join(step, resultsHistoryPlanFile), "results history plan", "a results history plan", true)
	if err != nil {
		return nil, err
	}
	if !found {
		return readStepFillAlone(step, ws, we)
	}
	h := &resultsHistoryInput{Counts: plan.Counts, Issues: plan.Issues, LeftOut: plan.LeftOut, Answers: map[string]historyAnswers{}}
	h.planFacts(plan)
	if h.Feed, err = readHistoryRecord[historyFeedRecord](step, resultsHistoryFeedFile, "results history feed record"); err != nil {
		return nil, err
	}
	if h.Window, err = readHistoryRecord[historyWindowRecord](step, resultsHistoryWindowFile, "results history window record"); err != nil {
		return nil, err
	}
	if h.Fill, err = readHistoryRecord[historyFill](step, resultsHistoryFillFile, "results history fill record"); err != nil {
		return nil, err
	}
	if h.Facts, err = readHistoryRecord[historyUnreadRecord](step, historyUnreadFile(historyCaptureHead), "results history unread facts"); err != nil {
		return nil, err
	}
	for _, label := range []string{historyCaptureBefore, historyCaptureHead, historyCaptureMain} {
		a, err := readHistoryRecord[historyAnswers](step, historyAnswersFile(label), "results history answers capture")
		if err != nil {
			return nil, err
		}
		if a != nil {
			h.Answers[label] = *a
		}
	}
	if h.Access, err = readHistoryAccess(step, h.Facts, ws, we); err != nil {
		return nil, err
	}
	timeline := newHistoryTimeline(plan, h.Window)
	h.Moves = timeline.judgedMoves(h.Window)
	h.StaleTip.StoredAt = timeline.storedAt(h.StaleTip.Repo, h.StaleTip.Branch, h.StaleTip.Tip)
	h.Tips = timeline.staleTips(h.Window, h.Stale)
	if h.Window != nil {
		for i := range h.Window.Reads {
			if r := &h.Window.Reads[i]; r.Class != historyReadStale && r.Class != historyReadWithheld {
				r.Answer = nil
			}
		}
	}
	return h, nil
}

func readStepFillAlone(step string, ws, we time.Time) (*resultsHistoryInput, error) {
	for _, f := range append(resultsHistoryRequiredFiles()[1:], historyAnswersFile(historyCaptureMain), historyUnreadFile(historyCaptureHead)) {
		if _, err := os.Stat(filepath.Join(step, f)); err == nil {
			return nil, fmt.Errorf("the step holds %s and no %s", f, resultsHistoryPlanFile)
		}
	}
	fill, err := readHistoryRecord[historyFill](step, resultsHistoryFillFile, "results history fill record")
	if err != nil || fill == nil {
		return nil, err
	}
	access, err := readHistoryAccess(step, nil, ws, we)
	if err != nil {
		return nil, err
	}
	return &resultsHistoryInput{FillOnly: true, Fill: fill, Access: access}, nil
}

func (h *resultsHistoryInput) planFacts(plan resultsHistoryPlan) {
	for _, head := range plan.Heads {
		if head.Whole {
			h.Whole = append(h.Whole, head.SHA)
		}
	}
	for _, w := range plan.Watches {
		h.Watches = append(h.Watches, w.ID)
	}
	refusal := func(r *githubfake.Rule) {
		if r != nil && r.Status != 0 && r.Times > 0 && !slices.Contains(h.Refusals, r.ID) {
			h.Refusals = append(h.Refusals, r.ID)
		}
	}
	for _, r := range plan.Prewindow.Results {
		refusal(r.Refuse)
		if r.Carried != "" {
			h.Carried = append(h.Carried, r)
		}
		if r.Kind == historyResultStaleNo {
			h.Stale = append(h.Stale, r)
		}
	}
	for _, s := range plan.Window {
		refusal(s.Rule)
		if s.Result != nil {
			refusal(s.Result.Refuse)
		}
		if s.Kind == historyStepStaleOpen && s.After != "" {
			h.StaleTip.Tip = s.After
			for _, m := range plan.Window {
				if m.Move != nil && m.Move.Tip == s.After {
					h.StaleTip.Repo, h.StaleTip.Branch = m.Move.Repository, m.Move.Branch
				}
			}
		}
	}
	withheld := map[string]bool{}
	for _, issue := range plan.Issues {
		if issue.Class == historyClassLeftOut {
			withheld[issue.Key] = true
		}
	}
	pulls := map[string]githubfake.Pull{}
	for _, repo := range plan.History.Repositories {
		for _, p := range repo.Pulls {
			pulls[strings.ToLower(repo.Repository)+"#"+strconv.Itoa(p.Number)] = p
		}
	}
	for _, head := range plan.Heads {
		if !withheld[head.IssueKey] {
			continue
		}
		if h.Withheld == nil {
			h.Withheld = map[string][]string{}
		}
		commits := append(h.Withheld[head.IssueKey], head.SHA)
		if p, held := pulls[strings.ToLower(head.Repo)+"#"+strconv.Itoa(head.Number)]; held {
			commits = append(commits, p.Commits...)
			if p.MergeCommit != "" {
				commits = append(commits, p.MergeCommit)
			}
		}
		h.Withheld[head.IssueKey] = commits
	}
}

func readHistoryRecord[T any](step, file, noun string) (*T, error) {
	v, found, err := readStepFile[T](filepath.Join(step, file), noun, "a "+noun, true)
	if err != nil || !found {
		return nil, err
	}
	return &v, nil
}

func readHistoryAccess(step string, facts *historyUnreadRecord, ws, we time.Time) (historyAccess, error) {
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
	scan := historyLogScan{
		mainAgent: historyUserAgentPrefix + historyCaptureClass(historyCaptureMain) + "/",
		failedBy:  failedBy, causes: map[string][]string{}, logged: map[string]bool{}, ws: ws, we: we,
	}
	for _, path := range paths {
		acc.Files = append(acc.Files, filepath.Base(path))
		if err := scan.read(&acc, path); err != nil {
			return acc, err
		}
	}
	acc.Causes = len(scan.causes)
	for ua, line := range acc.Reads {
		if commits, caused := scan.causes[line.LogID]; caused && line.LogID != "" {
			line.Caused, line.CauseCommits = true, commits
			acc.Reads[ua] = line
		}
	}
	return acc, nil
}

type historyLogScan struct {
	mainAgent string
	failedBy  map[string][]string
	causes    map[string][]string
	logged    map[string]bool
	ws, we    time.Time
}

func (s historyLogScan) read(acc *historyAccess, path string) error {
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
		var commits []string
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
			if historyFullSHA.MatchString(field.Value) {
				commits = append(commits, field.Value)
			}
		}
		if msg == historyCauseMessage {
			if logID != "" {
				s.causes[logID] = append(s.causes[logID], commits...)
			}
			continue
		}
		line, err := requestLineOf(time.Time{}, fields)
		if err != nil || strings.HasPrefix(line.UserAgent, s.mainAgent) || (logID != "" && s.logged[logID]) {
			continue
		}
		if logID != "" {
			s.logged[logID] = true
		}
		access := historyAccessLine{At: line.At, Route: line.Route, Status: line.Status, GitHubCalls: calls, ComparisonCalls: comparison, LogID: logID}
		if strings.HasPrefix(line.UserAgent, historyUserAgentPrefix) {
			if _, seen := acc.Reads[line.UserAgent]; !seen {
				acc.Reads[line.UserAgent] = access
			}
		}
		if line.Method == http.MethodPost && slices.Contains(historyResultWriteRoutes, line.Route) && !line.At.Before(s.ws) && !line.At.After(s.we) {
			acc.Writes.Lines++
			if calls == nil {
				acc.Writes.NoCalls++
			} else {
				acc.Writes.Calls += *calls
			}
			continue
		}
		if line.Method != http.MethodGet || !keepResults(map[string]string{"method": line.Method, "route": line.Route}) {
			continue
		}
		acc.Get.Lines++
		if tables, named := s.failedBy[logID]; named && logID != "" {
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

type historyTimelineMove struct {
	record   githubfake.MoveRecord
	storedAt time.Time
}

type historyTimeline struct {
	ancestries map[string]*githubfake.Ancestry
	initial    map[string]string
	byBranch   map[string][]historyTimelineMove
	issueRepo  map[string]string
}

func historyBranchKey(repo, branch string) string { return strings.ToLower(repo) + " " + branch }

func newHistoryTimeline(plan resultsHistoryPlan, window *historyWindowRecord) historyTimeline {
	t := historyTimeline{ancestries: map[string]*githubfake.Ancestry{}, initial: map[string]string{}, byBranch: map[string][]historyTimelineMove{}, issueRepo: map[string]string{}}
	for _, r := range plan.History.Repositories {
		t.ancestries[strings.ToLower(r.Repository)] = githubfake.NewAncestry(r)
		for branch, tip := range r.Branches {
			t.initial[historyBranchKey(r.Repository, branch)] = tip
		}
	}
	for _, issue := range plan.Issues {
		t.issueRepo[issue.Key] = issue.Repo
	}
	if window == nil {
		return t
	}
	for _, m := range window.Moves {
		move := historyTimelineMove{record: m}
		for _, s := range window.Steps {
			if strings.EqualFold(s.Repo, m.Repository) && s.Branch == m.Branch && s.Tip == m.Tip && !s.StoredAt.IsZero() {
				move.storedAt = s.StoredAt
				break
			}
		}
		key := historyBranchKey(m.Repository, m.Branch)
		t.byBranch[key] = append(t.byBranch[key], move)
	}
	return t
}

func (t historyTimeline) storedAt(repo, branch, tip string) time.Time {
	for _, m := range t.byBranch[historyBranchKey(repo, branch)] {
		if m.record.Tip == tip {
			return m.storedAt
		}
	}
	return time.Time{}
}

func (t historyTimeline) latest(key string, at time.Time) (historyTimelineMove, bool) {
	var found historyTimelineMove
	held := false
	for _, m := range t.byBranch[key] {
		if !m.record.At.After(at) {
			found, held = m, true
		}
	}
	return found, held
}

func (t historyTimeline) tipAt(key string, at time.Time) string {
	if m, held := t.latest(key, at); held {
		return m.record.Tip
	}
	return t.initial[key]
}

func (t historyTimeline) basisRepo(b historyBasis, issue string) string {
	if b.Repo != "" {
		return b.Repo
	}
	return t.issueRepo[issue]
}

func (t historyTimeline) judgedMoves(window *historyWindowRecord) historyMovesFacts {
	switch {
	case window == nil:
		return historyMovesFacts{Unread: "the step holds no " + resultsHistoryWindowFile}
	case len(window.Moves) == 0:
		return historyMovesFacts{Unread: resultsHistoryWindowFile + " holds no move the fake took"}
	}
	var facts historyMovesFacts
	examined := map[string]bool{}
	for _, r := range window.Reads {
		if r.Answer == nil || !slices.Contains(historyMovedReadClasses, r.Class) {
			continue
		}
		counted := false
		for _, c := range r.Answer.Checks {
			for _, b := range c.ComparedWith {
				if b.Kind != historyBasisBranch || b.MergeCommit == "" {
					continue
				}
				repo := t.basisRepo(b, r.Issue)
				key := historyBranchKey(repo, b.Branch)
				m, held := t.latest(key, r.At)
				if !held || m.storedAt.IsZero() || m.storedAt.After(r.At) {
					continue
				}
				examined[key+" "+m.record.Tip] = true
				counted = true
				a := t.ancestries[strings.ToLower(repo)]
				for _, s := range c.Results {
					if s.Answer != historyAnswerOtherCommit || (s.Repo != "" && !strings.EqualFold(s.Repo, repo)) || a == nil {
						continue
					}
					if a.Contains(m.record.Tip, s.Commit) && a.Contains(s.Commit, b.MergeCommit) {
						facts.Reused = append(facts.Reused, fmt.Sprintf("%s read %d of %s at %s: result %s at %s stands other_commit, and %s's tip %s then held it and it holds the merge %s",
							r.Class, r.ID, r.Issue, r.At.UTC().Format(time.RFC3339), s.ID, s.Commit, b.Branch, m.record.Tip, b.MergeCommit))
					}
				}
			}
		}
		if counted {
			facts.Examined++
		}
	}
	for _, key := range sortedKeys(t.byBranch) {
		moves := t.byBranch[key]
		for i, m := range moves {
			name := fmt.Sprintf("%s %s to %s", m.record.Repository, m.record.Branch, m.record.Tip)
			switch {
			case m.storedAt.IsZero() && !slices.ContainsFunc(moves[i+1:], func(later historyTimelineMove) bool { return !later.storedAt.IsZero() }):
				facts.Unstored = append(facts.Unstored, name)
			case !m.storedAt.IsZero() && !examined[key+" "+m.record.Tip]:
				facts.Unexamined = append(facts.Unexamined, name)
			}
		}
	}
	return facts
}

func (t historyTimeline) staleTips(window *historyWindowRecord, stale []historyResult) []historyTipFact {
	if window == nil {
		return nil
	}
	commits := map[string]bool{}
	for _, r := range stale {
		commits[r.Issue+" "+r.Commit] = true
	}
	var out []historyTipFact
	for _, r := range window.Reads {
		if r.Class != historyReadStale || r.Answer == nil {
			continue
		}
		for _, c := range r.Answer.Checks {
			for _, b := range c.ComparedWith {
				if b.Kind != historyBasisBranch || b.MergeCommit == "" {
					continue
				}
				repo := t.basisRepo(b, r.Issue)
				a := t.ancestries[strings.ToLower(repo)]
				tip := t.tipAt(historyBranchKey(repo, b.Branch), r.At)
				if a == nil || tip == "" {
					continue
				}
				for _, s := range c.Results {
					if !commits[r.Issue+" "+s.Commit] || (s.Repo != "" && !strings.EqualFold(s.Repo, repo)) {
						continue
					}
					out = append(out, historyTipFact{Class: r.Class, Read: r.ID, Result: s.ID, Branch: b.Branch, Tip: tip,
						Held: a.Contains(tip, s.Commit) && a.Contains(s.Commit, b.MergeCommit)})
				}
			}
		}
	}
	return out
}

func historyMovesOf(plan resultsHistoryPlan, window *historyWindowRecord) historyMovesFacts {
	return newHistoryTimeline(plan, window).judgedMoves(window)
}
