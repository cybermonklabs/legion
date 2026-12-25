package main

import (
	"bufio"
	"errors"
	"fmt"
	"net/http"
	"net/url"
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
)

var historyResultWriteRoutes = []string{"/api/v1/issues/{key}/results", "/api/v2/issues/{key}/results"}

var historyAnsweredReadClasses = []string{historyReadStale, historyReadWithheld, historyReadMoved, historyReadSide}

var historyFullSHA = regexp.MustCompile(`^[0-9a-f]{40}$`)

type resultsHistoryInput struct {
	Unread       string                       `json:"unread,omitempty"`
	FillOnly     bool                         `json:"fill_only,omitempty"`
	Counts       historyPlanCounts            `json:"counts"`
	Issues       []historyIssue               `json:"issues"`
	LeftOut      historyLeftOut               `json:"left_out"`
	Withheld     map[string][]string          `json:"withheld,omitempty"`
	Written      []string                     `json:"written,omitempty"`
	WrittenWhy   string                       `json:"written_why,omitempty"`
	Names        map[string]historyIssueNames `json:"names,omitempty"`
	CISubjects   []historyCISubject           `json:"ci_subjects,omitempty"`
	CIExcluded   []historyCIExcluded          `json:"ci_subjects_excluded,omitempty"`
	Watches      []string                     `json:"watches"`
	Unwatched    []string                     `json:"unwatched,omitempty"`
	Refusals     []string                     `json:"refusals"`
	Carried      []historyResult              `json:"carried,omitempty"`
	Stale        []historyResult              `json:"stale,omitempty"`
	StaleTip     historyStaleTip              `json:"stale_tip"`
	Moves        []historyMoveFact            `json:"moves,omitempty"`
	MovesUnread  string                       `json:"moves_unread,omitempty"`
	Late         *historyResult               `json:"late,omitempty"`
	SideNotMoved []historySideBase            `json:"side_bases_not_moved,omitempty"`
	Feed         *historyFeedRecord           `json:"feed,omitempty"`
	Window       *historyWindowRecord         `json:"window,omitempty"`
	Fill         *historyFill                 `json:"fill,omitempty"`
	Answers      map[string]historyAnswers    `json:"answers,omitempty"`
	Facts        *historyUnreadRecord         `json:"unread_facts,omitempty"`
	Access       historyAccess                `json:"access"`
}

type historyIssueNames struct {
	Repo    string   `json:"repo"`
	Commits []string `json:"commits,omitempty"`
	Pulls   []int    `json:"pulls,omitempty"`
}

type historyStaleTip struct {
	Repo     string    `json:"repo,omitempty"`
	Branch   string    `json:"branch,omitempty"`
	Tip      string    `json:"tip,omitempty"`
	StoredAt time.Time `json:"stored_at,omitzero"`
	Until    time.Time `json:"until,omitzero"`
}

type historyMoveFact struct {
	Repo           string         `json:"repo"`
	Branch         string         `json:"branch"`
	Tip            string         `json:"tip"`
	Kind           string         `json:"kind"`
	Default        bool           `json:"default,omitempty"`
	Own            *historyResult `json:"own,omitempty"`
	Issues         []string       `json:"issues,omitempty"`
	TakenAt        time.Time      `json:"taken_at,omitzero"`
	StoredAt       time.Time      `json:"stored_at,omitzero"`
	Until          time.Time      `json:"until,omitzero"`
	LateRedelivery bool           `json:"late_redelivery,omitempty"`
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
	Lines         int               `json:"lines"`
	Routes        map[string]int    `json:"routes"`
	NoCalls       int               `json:"no_github_calls"`
	Differing     int               `json:"differing"`
	NonComparison int64             `json:"non_comparison_sends"`
	First         string            `json:"first,omitempty"`
	InWindow      int               `json:"in_window"`
	Claims        []historyGetClaim `json:"claims,omitempty"`
}

type historyGetClaim struct {
	Issue   string    `json:"issue"`
	Route   string    `json:"route"`
	Start   time.Time `json:"start"`
	End     time.Time `json:"end"`
	Claimed int64     `json:"claimed"`
	LogID   string    `json:"log_id,omitempty"`
}

type historyWriteSends struct {
	Lines   int   `json:"lines"`
	NoCalls int   `json:"no_github_calls"`
	Calls   int64 `json:"github_calls"`
}

func historyAnswersFile(label string) string { return fmt.Sprintf(resultsHistoryAnswersFmt, label) }

func historyUnreadFile(label string) string { return fmt.Sprintf(historyUnreadFmt, label) }

func resultsHistoryRequiredFiles() []string {
	return []string{resultsHistoryPlanFile, resultsHistoryFeedFile, resultsHistoryWindowFile,
		historyAnswersFile(historyCaptureBefore), historyAnswersFile(historyCaptureHead)}
}

func readStepResultsHistory(step string, ws, we time.Time) (*resultsHistoryInput, error) {
	path := filepath.Join(step, resultsHistoryPlanFile)
	if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
		return readStepFillAlone(step, ws, we)
	}
	plan, err := readResultsHistoryPlan(path)
	if err != nil {
		return nil, fmt.Errorf("the run's results history plan: %w", err)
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
	h.windowFacts(plan)
	if h.Window != nil {
		for i := range h.Window.Reads {
			if r := &h.Window.Reads[i]; !slices.Contains(historyAnsweredReadClasses, r.Class) {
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
	h.CISubjects, h.CIExcluded, h.SideNotMoved = plan.CISubjects, plan.CISubjectsExcluded, plan.SideBasesNotMoved
	for _, w := range plan.Watches {
		if w.Class == historyCompareClass {
			h.Unwatched = append(h.Unwatched, w.ID)
			continue
		}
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
		switch r.Kind {
		case historyResultStaleNo:
			h.Stale = append(h.Stale, r)
		case historyResultLatePush:
			h.Late = new(r)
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
	h.WrittenWhy = plan.WrittenWhy
	for _, issue := range plan.Issues {
		if issue.Written {
			h.Written = append(h.Written, issue.Key)
		}
	}
	if plan.Written != nil && plan.Written.Key != "" && !slices.Contains(h.Written, plan.Written.Key) {
		h.Written = append(h.Written, plan.Written.Key)
	}
	h.issueNames(plan)
}

func (h *resultsHistoryInput) issueNames(plan resultsHistoryPlan) {
	leftOut := map[string]bool{}
	h.Names = map[string]historyIssueNames{}
	for _, issue := range plan.Issues {
		h.Names[issue.Key] = historyIssueNames{Repo: issue.Repo, Pulls: slices.Clone(issue.Pulls)}
		if issue.Class == historyClassLeftOut {
			leftOut[issue.Key] = true
		}
	}
	if w := plan.Written; w != nil && w.Key != "" {
		leftOut[w.Key] = true
		if _, held := h.Names[w.Key]; !held {
			h.Names[w.Key] = historyIssueNames{Repo: w.Repo, Pulls: []int{w.Number}}
		}
	}
	pulls := map[string]githubfake.Pull{}
	for _, repo := range plan.History.Repositories {
		for _, p := range repo.Pulls {
			pulls[strings.ToLower(repo.Repository)+"#"+strconv.Itoa(p.Number)] = p
		}
	}
	add := func(key string, commits ...string) {
		n, held := h.Names[key]
		if !held {
			return
		}
		for _, c := range commits {
			if c != "" && !slices.Contains(n.Commits, c) {
				n.Commits = append(n.Commits, c)
			}
		}
		h.Names[key] = n
	}
	withhold := func(key string, commits ...string) {
		if !leftOut[key] {
			return
		}
		if h.Withheld == nil {
			h.Withheld = map[string][]string{}
		}
		for _, c := range commits {
			if c != "" && !slices.Contains(h.Withheld[key], c) {
				h.Withheld[key] = append(h.Withheld[key], c)
			}
		}
	}
	for _, head := range plan.Heads {
		commits := []string{head.SHA}
		if p, held := pulls[strings.ToLower(head.Repo)+"#"+strconv.Itoa(head.Number)]; held {
			commits = append(append(commits, p.Commits...), p.MergeCommit)
		}
		add(head.IssueKey, commits...)
		withhold(head.IssueKey, commits...)
		if n, held := h.Names[head.IssueKey]; held && head.Number != 0 && !slices.Contains(n.Pulls, head.Number) {
			n.Pulls = append(n.Pulls, head.Number)
			h.Names[head.IssueKey] = n
		}
	}
	if w := plan.Written; w != nil && w.Key != "" {
		commits := append(append([]string{w.SHA}, w.Commits...), w.MergeCommit)
		add(w.Key, commits...)
		withhold(w.Key, commits...)
	}
	results := slices.Clone(plan.Prewindow.Results)
	for _, s := range plan.Window {
		for _, r := range []*historyResult{s.Result, s.Own} {
			if r != nil {
				results = append(results, *r)
			}
		}
	}
	for _, r := range results {
		add(r.Issue, r.Commit, r.Merge)
	}
}

func (h *resultsHistoryInput) windowFacts(plan resultsHistoryPlan) {
	switch {
	case h.Window == nil:
		h.MovesUnread = historyNoFile(resultsHistoryWindowFile)
		return
	case len(h.Window.Moves) == 0:
		h.MovesUnread = resultsHistoryWindowFile + " holds no move the fake took"
	}
	defaults := map[string]string{}
	for _, r := range plan.History.Repositories {
		defaults[strings.ToLower(r.Repository)] = r.DefaultBranch
	}
	taken := map[string][]githubfake.MoveRecord{}
	for _, m := range h.Window.Moves {
		key := historyBranchKey(m.Repository, m.Branch)
		taken[key] = append(taken[key], m)
	}
	stored := func(repo, branch, tip string) time.Time {
		for _, s := range h.Window.Steps {
			if strings.EqualFold(s.Repo, repo) && s.Branch == branch && s.Tip == tip && !s.StoredAt.IsZero() {
				return s.StoredAt
			}
		}
		return time.Time{}
	}
	for _, s := range plan.Window {
		if s.Move == nil {
			continue
		}
		m := s.Move
		key := historyBranchKey(m.Repository, m.Branch)
		fact := historyMoveFact{Repo: m.Repository, Branch: m.Branch, Tip: m.Tip, Kind: s.Kind, Own: s.Own, Issues: s.Issues,
			Default: defaults[strings.ToLower(m.Repository)] == m.Branch, StoredAt: stored(m.Repository, m.Branch, m.Tip), Until: h.Window.Ended}
		moves := taken[key]
		if i := slices.IndexFunc(moves, func(t githubfake.MoveRecord) bool { return t.Tip == m.Tip }); i >= 0 {
			fact.TakenAt = moves[i].At
			for _, later := range moves[i+1:] {
				if later.At.After(fact.TakenAt) {
					fact.Until = later.At
					break
				}
			}
		}
		fact.LateRedelivery = s.Kind == historyStepLatePush && s.Own == nil
		h.Moves = append(h.Moves, fact)
		if m.Tip == h.StaleTip.Tip && strings.EqualFold(m.Repository, h.StaleTip.Repo) && m.Branch == h.StaleTip.Branch {
			h.StaleTip.StoredAt, h.StaleTip.Until = fact.StoredAt, fact.Until
		}
	}
}

func historyBranchKey(repo, branch string) string { return strings.ToLower(repo) + " " + branch }

func readHistoryRecord[T any](step, file, noun string) (*T, error) {
	v, found, err := readStepFile[T](filepath.Join(step, file), noun, "a "+noun, true)
	if err != nil || !found {
		return nil, err
	}
	return &v, nil
}

func readHistoryAccess(step string, facts *historyUnreadRecord, ws, we time.Time) (historyAccess, error) {
	acc := historyAccess{Reads: map[string]historyAccessLine{}, Files: []string{}, Get: historyGetSends{Routes: map[string]int{}}}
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

func historyRouteOf(pattern string) string {
	if strings.HasPrefix(pattern, "/api/v1/") {
		return historyRouteV1
	}
	return historyRouteV2
}

func historyIssueOfPath(path string) string {
	parts := strings.Split(path, "/")
	if len(parts) < 5 {
		return ""
	}
	key, err := url.PathUnescape(parts[4])
	if err != nil {
		return parts[4]
	}
	return key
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
		inWindow := !line.At.Before(s.ws) && !line.At.After(s.we)
		if line.Method == http.MethodPost && slices.Contains(historyResultWriteRoutes, line.Route) && inWindow {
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
		route := historyRouteOf(line.Route)
		acc.Get.Lines++
		acc.Get.Routes[route]++
		if inWindow {
			acc.Get.InWindow++
			if comparison != nil && *comparison > 0 {
				end := line.At.UTC()
				acc.Get.Claims = append(acc.Get.Claims, historyGetClaim{Issue: historyIssueOfPath(line.Path), Route: route,
					Start: end.Add(-time.Duration(line.ElapsedMS) * time.Millisecond), End: end, Claimed: *comparison, LogID: logID})
			}
		}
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
