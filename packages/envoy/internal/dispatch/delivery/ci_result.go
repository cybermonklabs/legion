package delivery

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"sync"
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
	ciResultCatchUp     = time.Hour
	ciResultRetryEvery  = 30 * time.Second
	ciResultTellTimeout = 5 * time.Second
)

// ErrNoCIResultRecipient is the error a CIResultTeller returns when no session may get the
// result yet. The record watch then tries again, as it does after a failed send.
var ErrNoCIResultRecipient = errors.New("no session gets this CI result")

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
	st       cistore.State
	put, due time.Time
}

type ciResults struct {
	teller  CIResultTeller
	mu      sync.Mutex
	told    map[string]toldCIResult
	latest  map[string]time.Time
	pending map[string]pendingCIResult
	wake    chan struct{}
}

func (c *ciResults) attach() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.told == nil {
		c.told, c.latest, c.pending = map[string]toldCIResult{}, map[string]time.Time{}, map[string]pendingCIResult{}
		c.wake = make(chan struct{}, 1)
	}
}

func (c *ciResults) catchUp(key string, st cistore.State, put, now time.Time) {
	if c.teller == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if put.Before(c.latest[key]) {
		return
	}
	c.latest[key] = put
	if now.Sub(put) < ciResultCatchUp {
		c.pending[key] = pendingCIResult{st: st, put: put}
	}
}

func (c *ciResults) queue(key string, st cistore.State, put time.Time) {
	if c.teller == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if put.Before(c.latest[key]) {
		return
	}
	c.latest[key] = put
	c.pending[key] = pendingCIResult{st: st, put: put}
	select {
	case c.wake <- struct{}{}:
	default:
	}
}

func (c *ciResults) forget(now time.Time, maxAge time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for key, told := range c.told {
		if maxAge <= 0 || !told.at.Add(maxAge).After(now) {
			delete(c.told, key)
		}
	}
	for key, put := range c.latest {
		if _, held := c.pending[key]; !held && (maxAge <= 0 || !put.Add(maxAge).After(now)) {
			delete(c.latest, key)
		}
	}
}

func (c *ciResults) settle(key string, put time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if pending, held := c.pending[key]; held && !pending.put.After(put) {
		delete(c.pending, key)
	}
}

func (w *recordWatch) tellCIResults(ctx context.Context) {
	retry := time.NewTicker(ciResultRetryEvery)
	defer retry.Stop()
	for {
		w.tellDue(ctx)
		select {
		case <-ctx.Done():
			return
		case <-w.results.wake:
		case <-retry.C:
		}
	}
}

func (w *recordWatch) tellDue(ctx context.Context) {
	c := &w.results
	now := w.tuning.clock.Now()
	c.mu.Lock()
	due := map[string]pendingCIResult{}
	for key, pending := range c.pending {
		if !pending.due.After(now) {
			due[key] = pending
		}
	}
	c.mu.Unlock()
	for key, pending := range due {
		if ctx.Err() != nil {
			return
		}
		w.tellCIResult(ctx, key, pending)
	}
}

func (w *recordWatch) tellCIResult(ctx context.Context, key string, pending pendingCIResult) {
	c := &w.results
	tellCtx, cancel := context.WithTimeout(ctx, ciResultTellTimeout)
	defer cancel()
	result, judged, err := judgeCIRecord(tellCtx, w.pool, pending.st)
	if err == nil && judged && result.Verdict != "" {
		c.mu.Lock()
		told := c.told[key]
		c.mu.Unlock()
		if told.head == result.Head && told.verdict == result.Verdict {
			c.settle(key, pending.put)
			return
		}
		if err = c.teller.TellCIResult(tellCtx, result); err == nil {
			c.mu.Lock()
			c.told[key] = toldCIResult{head: result.Head, verdict: result.Verdict, at: pending.put}
			c.mu.Unlock()
		}
	}
	if err == nil {
		c.settle(key, pending.put)
		return
	}
	now := w.tuning.clock.Now()
	if now.Sub(pending.put) >= ciResultCatchUp {
		w.tuning.log.Warn("dispatch delivery: the CI result of a pull request head was not told within the catch-up window; the record watch stops trying",
			"key", key, "written_at", pending.put, "window", ciResultCatchUp, "error", err)
		c.settle(key, pending.put)
		return
	}
	if !errors.Is(err, ErrNoCIResultRecipient) && ctx.Err() == nil {
		w.tuning.log.Warn("dispatch delivery: the CI result of a pull request head was not told; the record watch tries again",
			"key", key, "retry_in", ciResultRetryEvery, "error", err)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if held, ok := c.pending[key]; ok && held.put.Equal(pending.put) {
		held.due = now.Add(ciResultRetryEvery)
		c.pending[key] = held
	}
}

const ciResultFacts = `
	select h.repo, h.issue_key, h.url, f.required
	from pull_request_heads h
	left join lateral (
		select f.github_readiness->'rules'->'required' as required
		from pull_request_window_facts f
		where f.repo = any(array[h.repo, lower(h.repo)] ||
				array(select w.repo from merge_window_repositories w where lower(w.repo) = lower(h.repo)))
			and f.number = h.number and f.github_readiness->>'base_ref' = h.base_ref
			and f.github_readiness->>'head' = h.head_sha and f.github_readiness_invalidated_at is null
		order by f.updated_at desc, f.repo
		limit 1
	) f on true
	where lower(h.repo) = any(check_states_repo_spellings($1)) and h.number = $2 and h.head_sha = $3
		and h.state = 'open' and h.issue_key is not null
	order by h.checked_at desc nulls last, h.repo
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
	ciUnresolved
	ciPending
	ciCancelled
	ciFailed
)

func judgeCI(st cistore.State, required []string, result *CIResult) {
	outcomes, links, runLevel := ciOutcomes(st)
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
		case ciUnresolved, ciCancelled:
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
	case !settled || len(counted) == 0 || !result.Required && !(runLevel && cistore.SettlementReady(ciWithoutOwnChecks(st))):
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

func ciWithoutOwnChecks(st cistore.State) cistore.State {
	held := st
	st.Checks = maps.Clone(st.Checks)
	maps.DeleteFunc(st.Checks, func(name string, _ cistore.Check) bool { return ciOwnCheck(held, name) })
	st.Runs = maps.Clone(st.Runs)
	maps.DeleteFunc(st.Runs, func(name string, _ []cistore.Check) bool { return ciOwnCheck(held, name) })
	return st
}

func ciOwnCheck(st cistore.State, name string) bool {
	check, held := st.Checks[name]
	return checknames.DispatchWritten(name) || held && (check.MergeWindow || check.MergeBot)
}

func ciOutcomes(st cistore.State) (map[string]ciOutcome, map[string][]string, bool) {
	sum := cistore.SummaryOf(st)
	outcomes := map[string]ciOutcome{}
	links := map[string][]string{}
	see := func(name string, outcome ciOutcome, link string) {
		if name == "" || ciOwnCheck(st, name) {
			return
		}
		outcomes[name] = max(outcomes[name], outcome)
		if outcome == ciFailed && link != "" && !slices.Contains(links[name], link) {
			links[name] = append(links[name], link)
		}
	}
	runLevel := len(sum.CheckRunDetails) != 0
	if runLevel {
		runs := map[string]int{}
		for _, run := range sum.CheckRunDetails {
			runs[run.Name]++
		}
		for _, run := range sum.CheckRunDetails {
			current := run.Disposition == "current"
			outcome := ciPending
			switch {
			case current && (run.Group == "passed" || run.Group == "skipped"):
				outcome = ciPassed
			case run.Group == "failed" && (current || runs[run.Name] == 1):
				outcome = ciFailed
			case current && run.Group == "cancelled":
				outcome = ciCancelled
			case !current && run.Group != "running" && run.Group != "queued":
				outcome = ciUnresolved
			}
			see(run.Name, outcome, run.URL)
		}
	} else {
		for _, group := range []struct {
			outcome ciOutcome
			names   []string
		}{
			{ciPassed, sum.Passed.Checks}, {ciPassed, sum.Skipped.Checks}, {ciPending, sum.Running.Checks},
			{ciPending, sum.Queued.Checks}, {ciCancelled, sum.Cancelled.Checks}, {ciFailed, sum.Failed.Checks},
		} {
			for _, name := range group.names {
				see(name, group.outcome, "")
			}
		}
		for _, failing := range sum.FailingChecks {
			see(failing.Name, ciFailed, failing.URL)
		}
	}
	for name, status := range st.Statuses {
		switch status.State {
		case "success":
			see(name, ciPassed, "")
		case "failure", "error":
			see(name, ciFailed, status.URL)
		default:
			see(name, ciPending, "")
		}
	}
	for name, outcome := range outcomes {
		if outcome == ciFailed && len(links[name]) == 0 && st.Checks[name].URL != "" {
			links[name] = []string{st.Checks[name].URL}
		}
	}
	return outcomes, links, runLevel
}
