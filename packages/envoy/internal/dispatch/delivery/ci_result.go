package delivery

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/checknames"
	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// The CI verdicts of a CIResult.
const (
	CIRed   = "red"
	CIGreen = "green"
)

const (
	ciResultCatchUp    = time.Hour
	ciResultRetryEvery = 30 * time.Second
)

// CIResultTeller tells the sessions that work on an open pull request of a Dispatch issue the CI
// verdict at the pull request's head. It sends a session one message for each head and verdict,
// however often it is asked.
type CIResultTeller interface {
	TellCIResult(ctx context.Context, result CIResult) error
}

// CIResult is the CI verdict at the head of an open pull request of an issue: red at the first
// failed required check, green once every required check passed. Required is false where Dispatch
// holds no branch rules of the pull request, and then every check counts as required. Failed names
// the failed required checks with the links to their logs, Running the required checks that have
// not finished, and OtherFailed the failed checks that are not required.
type CIResult struct {
	Repo        string
	Number      int
	Head        string
	Issue       string
	URL         string
	Verdict     string
	Required    bool
	Failed      []CICheck
	Running     []string
	OtherFailed []CICheck
}

// CICheck is a failed check and the link to its log, empty where the CI record holds none.
type CICheck struct {
	Name string
	URL  string
}

type toldCIResult struct {
	head, verdict string
	at            time.Time
}

type pendingCIResult struct {
	st  cistore.State
	put time.Time
}

type ciResults struct {
	teller  CIResultTeller
	told    map[string]toldCIResult
	pending map[string]pendingCIResult
}

func (c *ciResults) attach() {
	if c.told == nil {
		c.told = map[string]toldCIResult{}
	}
	c.pending = map[string]pendingCIResult{}
}

func (c *ciResults) catchUp(key string, st cistore.State, put, now time.Time) {
	if c.teller != nil && now.Sub(put) < ciResultCatchUp {
		c.pending[key] = pendingCIResult{st: st, put: put}
	}
}

func (c *ciResults) forget(now time.Time, maxAge time.Duration) {
	for key, told := range c.told {
		if maxAge <= 0 || !told.at.Add(maxAge).After(now) {
			delete(c.told, key)
		}
	}
}

func (w *recordWatch) tellPending(ctx context.Context) {
	now := w.tuning.clock.Now()
	for key, pending := range w.results.pending {
		if ctx.Err() != nil {
			return
		}
		if now.Sub(pending.put) >= ciResultCatchUp {
			delete(w.results.pending, key)
			continue
		}
		w.tellCIResult(ctx, key, pending.st, pending.put)
	}
}

func (w *recordWatch) tellCIResult(ctx context.Context, key string, st cistore.State, put time.Time) {
	if w.results.teller == nil {
		return
	}
	result, judged, err := judgeCIRecord(ctx, w.pool, st)
	if err == nil && judged && result.Verdict != "" {
		if told := w.results.told[key]; told.head == result.Head && told.verdict == result.Verdict {
			delete(w.results.pending, key)
			return
		}
		if err = w.results.teller.TellCIResult(ctx, result); err == nil {
			w.results.told[key] = toldCIResult{head: result.Head, verdict: result.Verdict, at: put}
		}
	}
	if err != nil {
		if ctx.Err() == nil {
			w.tuning.log.Warn("dispatch delivery: the CI result of a pull request head was not told; the record watch tries again",
				"key", key, "retry_in", ciResultRetryEvery, "error", err)
		}
		w.results.pending[key] = pendingCIResult{st: st, put: put}
		return
	}
	delete(w.results.pending, key)
}

const ciResultFacts = `
	select h.repo, h.issue_key, h.url, f.github_readiness->'rules'->'required'
	from pull_request_heads h
	left join pull_request_window_facts f on f.repo = any(array[h.repo, lower(h.repo)]) and f.number = h.number
	where lower(h.repo) = any(check_states_repo_spellings($1)) and h.number = $2 and h.head_sha = $3
		and h.state = 'open' and h.issue_key is not null
	limit 1`

func judgeCIRecord(ctx context.Context, q store.Queryer, st cistore.State) (CIResult, bool, error) {
	number, err := strconv.Atoi(st.Number)
	if err != nil || number <= 0 || st.SHA == "" {
		return CIResult{}, false, nil
	}
	result := CIResult{Number: number, Head: st.SHA}
	var required []byte
	err = q.QueryRow(ctx, ciResultFacts, st.Owner+"/"+st.Repo, number, st.SHA).Scan(&result.Repo, &result.Issue, &result.URL, &required)
	if errors.Is(err, pgx.ErrNoRows) {
		return CIResult{}, false, nil
	}
	if err != nil {
		return CIResult{}, false, fmt.Errorf("read the pull request of %s/%s#%d at %s: %w", st.Owner, st.Repo, number, st.SHA, err)
	}
	var names []string
	if len(required) != 0 && json.Unmarshal(required, &names) != nil {
		names = nil
	}
	judgeCI(st, names, &result)
	return result, true, nil
}

type ciOutcome int

const (
	ciPassed ciOutcome = iota + 1
	ciPending
	ciCancelled
	ciFailed
)

func judgeCI(st cistore.State, required []string, result *CIResult) {
	outcomes, links := ciOutcomes(st)
	required = slices.DeleteFunc(slices.Clone(required), func(name string) bool { return ciOwnCheck(st, name) })
	slices.Sort(required)
	required = slices.Compact(required)
	result.Required = len(required) != 0
	counted := required
	if !result.Required {
		counted = slices.Sorted(maps.Keys(outcomes))
	}
	result.Failed, result.Running, result.OtherFailed = nil, nil, nil
	settled := true
	for _, name := range counted {
		switch outcomes[name] {
		case ciFailed:
			result.Failed = append(result.Failed, ciChecksOf(name, links[name])...)
		case ciPassed:
		case ciCancelled:
			settled = false
		default:
			settled = false
			result.Running = append(result.Running, name)
		}
	}
	if result.Required {
		for _, name := range slices.Sorted(maps.Keys(outcomes)) {
			if outcomes[name] == ciFailed && !slices.Contains(required, name) {
				result.OtherFailed = append(result.OtherFailed, ciChecksOf(name, links[name])...)
			}
		}
	}
	switch {
	case len(result.Failed) != 0:
		result.Verdict = CIRed
	case !settled || len(counted) == 0 || !result.Required && !cistore.SettlementReady(st):
		result.Verdict = ""
	default:
		result.Verdict = CIGreen
	}
}

func ciChecksOf(name string, links []string) []CICheck {
	if len(links) == 0 {
		return []CICheck{{Name: name}}
	}
	checks := make([]CICheck, len(links))
	for i, link := range links {
		checks[i] = CICheck{Name: name, URL: link}
	}
	return checks
}

func ciOwnCheck(st cistore.State, name string) bool {
	check, held := st.Checks[name]
	return checknames.DispatchWritten(name) || held && (check.MergeWindow || check.MergeBot)
}

func ciOutcomes(st cistore.State) (map[string]ciOutcome, map[string][]string) {
	sum := cistore.SummaryOf(st)
	outcomes := map[string]ciOutcome{}
	links := map[string][]string{}
	see := func(name string, outcome ciOutcome) {
		if name != "" && !ciOwnCheck(st, name) {
			outcomes[name] = max(outcomes[name], outcome)
		}
	}
	for _, group := range []struct {
		outcome ciOutcome
		names   []string
	}{
		{ciPassed, sum.Passed.Checks}, {ciPassed, sum.Skipped.Checks}, {ciPending, sum.Running.Checks},
		{ciPending, sum.Queued.Checks}, {ciCancelled, sum.Cancelled.Checks}, {ciFailed, sum.Failed.Checks},
	} {
		for _, name := range group.names {
			see(name, group.outcome)
		}
	}
	for _, run := range sum.CheckRunDetails {
		switch {
		case run.Group == "running" || run.Group == "queued":
			see(run.Name, ciPending)
		case run.Disposition != "current":
		case run.Group == "failed":
			see(run.Name, ciFailed)
		case run.Group == "cancelled":
			see(run.Name, ciCancelled)
		}
	}
	for _, failing := range sum.FailingChecks {
		see(failing.Name, ciFailed)
		if failing.URL != "" && !slices.Contains(links[failing.Name], failing.URL) {
			links[failing.Name] = append(links[failing.Name], failing.URL)
		}
	}
	for name, status := range st.Statuses {
		switch status.State {
		case "success":
			see(name, ciPassed)
		case "failure", "error":
			see(name, ciFailed)
			if status.URL != "" {
				links[name] = append(links[name], status.URL)
			}
		default:
			see(name, ciPending)
		}
	}
	for name, outcome := range outcomes {
		if outcome == ciFailed && len(links[name]) == 0 && st.Checks[name].URL != "" {
			links[name] = []string{st.Checks[name].URL}
		}
	}
	return outcomes, links
}
