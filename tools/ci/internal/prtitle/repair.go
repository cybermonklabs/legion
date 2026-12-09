// Package prtitle re-runs a pull request head's newest failed or cancelled pr-title.yaml run once
// a title or body edit newer than that run's attempt exists, and refuses every other case.
//
// GitHub keeps a head's newest row of each check name, workflow and event, and a failed or
// cancelled newest pr-title.yaml row blocks the merge beside a passing pr-title row of another
// workflow (docs/solutions/github/a-head-is-green-by-the-newest-run-of-each-check-name-workflow-and-event-INFRA-256.md).
// Once pr-title.yaml no longer runs at an edit of a pull request into main, such a row stays until
// the next push even after the text is corrected. check-pr-text.sh reads the title and body from
// GitHub's API when it runs, so a native re-run of that run judges the text as it now stands and
// clears the row. A failure is re-run only where its attempt and job both started in an earlier
// second than the newest title or body edit.
//
// One selector serves every caller: the edit job of private-names.yaml (Edit), the handler of a
// pr-title.yaml run that ends after the edit's own check (Completion), the sweep (Edit without an
// edit time), and the merge-time cutover (Inventory, then ApplyInventory). Each returns outcomes;
// none parses a webhook event.
package prtitle

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"
)

// Result is what the helper did, or why it did nothing.
type Result string

const (
	// Repaired: the native re-run was requested; NewAttempt is the attempt it started.
	Repaired Result = "repaired"
	// WouldRepair: a run without --apply, or an inventory, selected the run for a re-run.
	WouldRepair Result = "would-repair"
	// AlreadyHandled: another request started the run's next attempt first, or a newer row
	// replaced the frozen one.
	AlreadyHandled Result = "already-handled"
	// Deferred: the attempt has not completed, and GitHub re-runs only a completed one.
	Deferred Result = "deferred"
	// ChangedHead: the pull request's head is no longer the head the caller named.
	ChangedHead Result = "changed-head"
	// Closed: the pull request is not open.
	Closed Result = "closed"
	// NoLegacyRun: no pr-title.yaml pull_request run at the head carries a pr-title row.
	NoLegacyRun Result = "no-legacy-run"
	// LegacyPassed: the newest pr-title.yaml row did not fail and was not cancelled.
	LegacyPassed Result = "legacy-passed"
	// CurrentText: no title or body edit came after the attempt's job started, so its failure is
	// the current text's.
	CurrentText Result = "current-text"
	// Ambiguous: the completed run maps to no open pull request, or to more than one.
	Ambiguous Result = "ambiguous"
	// Budget: the next REST request would have crossed the floor of --keep-calls.
	Budget Result = "budget"
	// Error: GitHub refused a request, or it could not be sent; Error says which and why.
	Error Result = "error"
)

// Outcome is one selection's record: the pull request, the head, the run and attempt it read, the
// edit time it used and what it did.
type Outcome struct {
	Mode        string `json:"mode"`
	Repository  string `json:"repository"`
	PullRequest int    `json:"pull_request,omitempty"`
	Base        string `json:"base,omitempty"`
	Head        string `json:"head,omitempty"`
	// TriggerRun is the completed run the completion handler was started for.
	TriggerRun int64  `json:"trigger_run,omitempty"`
	Run        int64  `json:"run,omitempty"`
	Attempt    int    `json:"attempt,omitempty"`
	Status     string `json:"status,omitempty"`
	Conclusion string `json:"conclusion,omitempty"`
	// AttemptStartedAt is the newest attempt's run_started_at, and JobStartedAt the start of the
	// job that posted its pr-title row: the text it judged was read after both.
	AttemptStartedAt *time.Time `json:"attempt_started_at,omitempty"`
	JobStartedAt     *time.Time `json:"job_started_at,omitempty"`
	// EditedAt is the newest title or body edit the selection used, and EditSource where it came
	// from: "flag" (--edited-at), "body" (the body's newest edit) or "title" (its newest rename).
	EditedAt   *time.Time `json:"edited_at,omitempty"`
	EditSource string     `json:"edit_source,omitempty"`
	Result     Result     `json:"result"`
	NewAttempt int        `json:"new_attempt,omitempty"`
	Reason     string     `json:"reason"`
	Error      *APIError  `json:"error,omitempty"`
	Rate       *Rate      `json:"rate,omitempty"`
}

func (o Outcome) with(result Result, reason string) Outcome {
	o.Result, o.Reason = result, reason
	return o
}

// Unanswered says whether GitHub did not answer the outcome's request: an error, or a stop at the
// budget's floor.
func (o Outcome) Unanswered() bool {
	return o.Result == Error || o.Result == Budget
}

func (o *Outcome) read(run workflowRun) {
	started := run.RunStartedAt
	o.Run, o.Attempt, o.Status, o.Conclusion, o.AttemptStartedAt = run.ID, run.RunAttempt, run.Status, run.Conclusion, &started
}

// failed records why a request did not answer: a budget stop, or an error with GitHub's status and
// message. Neither is a success.
func failed(out Outcome, err error) Outcome {
	var budget *BudgetError
	if errors.As(err, &budget) {
		rate := budget.Rate
		out.Rate = &rate
		return out.with(Budget, budget.Error())
	}
	var refusal *APIError
	if !errors.As(err, &refusal) {
		refusal = &APIError{Message: err.Error()}
	}
	out.Error = refusal
	return out.with(Error, refusal.Error())
}

// Repairer runs the selection for one repository through one client.
type Repairer struct {
	Client     *Client
	Repository string // owner/name
	// Apply requests the native re-run of a selected run; without it a selection only reports.
	Apply bool
}

// policy is who asks: an automatic repair needs a newer text edit for every row; the merge-time
// cutover re-runs a cancelled newest row once without one, since a cancellation gave no verdict.
type policy int

const (
	automatic policy = iota
	cutover
)

// frozen is an inventory's tuple: the run and the attempt the cutover selected.
type frozen struct {
	Run     int64
	Attempt int
}

type selection struct {
	number   int
	head     string
	pr       *pullRequest // the pull request as read at this moment, or nil to read it
	editedAt *time.Time   // the edit's time, or nil to read the newest from its history
	frozen   *frozen
	policy   policy
	apply    bool
}

// EditRequest is an edit job's, or the sweep's: the pull request, the head its event named and,
// where the event gave it, the edit's time.
type EditRequest struct {
	PullRequest int
	Head        string
	EditedAt    *time.Time
}

// Edit repairs the newest pr-title.yaml row of a pull request's head after an edit of its title
// or body. Without an edit time it reads the newest from the pull request's live history.
func (r *Repairer) Edit(ctx context.Context, request EditRequest) Outcome {
	return r.repair(ctx, selection{number: request.PullRequest, head: request.Head, editedAt: request.EditedAt, policy: automatic, apply: r.Apply},
		Outcome{Mode: "edit"})
}

// Completion repairs after a pr-title.yaml run completed: it reads the run, takes its pull request
// and head from it, and selects as Edit does, with the newest edit read from the live history.
func (r *Repairer) Completion(ctx context.Context, runID int64) Outcome {
	return r.done(r.completion(ctx, runID))
}

func (r *Repairer) completion(ctx context.Context, runID int64) Outcome {
	out := Outcome{Mode: "completion", Repository: r.Repository, TriggerRun: runID}
	run, err := r.run(ctx, runID)
	if err != nil {
		return failed(out, err)
	}
	out.Head = run.HeadSHA
	if !run.legacy(r.Repository) {
		return out.with(NoLegacyRun, fmt.Sprintf("run %d is a %s run of %s in %s, not a %s run of %s in %s",
			runID, run.Event, run.Path, run.Repository.FullName, pullRequestEvent, workflowPath, r.Repository))
	}
	if run.HeadRepository == nil || run.HeadBranch == "" {
		return out.with(Ambiguous, fmt.Sprintf("run %d names no head repository and branch to find its pull request by", runID))
	}
	label := run.HeadRepository.Owner.Login + ":" + run.HeadBranch
	var open []pullRequest
	err = r.Client.pages(ctx, fmt.Sprintf("repos/%s/pulls?state=open&head=%s&per_page=100", r.Repository, url.QueryEscape(label)),
		func(body []byte) error {
			var page []restPull
			if err := decodeBody("pulls", body, &page); err != nil {
				return err
			}
			for _, p := range page {
				open = append(open, p.pull())
			}
			return nil
		})
	if err != nil {
		return failed(out, err)
	}
	if len(open) > 1 {
		open = slices.DeleteFunc(open, func(p pullRequest) bool { return p.Head != run.HeadSHA })
	}
	if len(open) != 1 {
		return out.with(Ambiguous, fmt.Sprintf("%d open pull requests have the head %s of run %d, not one", len(open), label, runID))
	}
	return r.selectRun(ctx, selection{number: open[0].Number, head: run.HeadSHA, pr: &open[0], policy: automatic, apply: r.Apply}, out)
}

// done puts the REST budget GitHub last reported in an outcome.
func (r *Repairer) done(out Outcome) Outcome {
	if rate := r.Client.Rate(); rate != nil && out.Rate == nil {
		out.Rate = rate
	}
	return out
}

// repair runs the one selector and puts the REST budget GitHub last reported in its outcome.
func (r *Repairer) repair(ctx context.Context, s selection, out Outcome) Outcome {
	return r.done(r.selectRun(ctx, s, out))
}

// selectRun is the one selector. Before a re-run it verifies that the pull request is open at the
// head named; that the run is this repository's pr-title.yaml pull_request run; that it bears the
// head's newest pr-title row and its newest attempt failed (timed_out included) or was
// cancelled; and that a title or body edit came after that attempt's job started.
func (r *Repairer) selectRun(ctx context.Context, s selection, out Outcome) Outcome {
	out.Repository, out.PullRequest, out.Head = r.Repository, s.number, s.head
	pr := s.pr
	if pr == nil {
		var read restPull
		if err := r.Client.get(ctx, fmt.Sprintf("repos/%s/pulls/%d", r.Repository, s.number), &read); err != nil {
			return failed(out, err)
		}
		current := read.pull()
		pr = &current
	}
	out.Base = pr.Base
	if !pr.Open {
		return out.with(Closed, fmt.Sprintf("pull request #%d is not open", s.number))
	}
	if pr.Head != s.head {
		return out.with(ChangedHead, fmt.Sprintf("pull request #%d's head is now %s", s.number, pr.Head))
	}

	runs, err := r.runs(ctx, s.number, s.head)
	if err != nil {
		return failed(out, err)
	}
	if s.frozen != nil {
		for _, run := range runs {
			if run.ID == s.frozen.Run && run.RunAttempt > s.frozen.Attempt {
				out.read(run)
				out.Attempt, out.NewAttempt = s.frozen.Attempt, run.RunAttempt
				return out.with(AlreadyHandled, fmt.Sprintf("run %d is at attempt %d, past the inventory's %d", run.ID, run.RunAttempt, s.frozen.Attempt))
			}
		}
	}

	// The newest row: GitHub keys a head's rows by check name, workflow and event and keeps the
	// highest run id. A skipped run's job posts no pr-title row, and neither does a run cancelled
	// or failed before its job started, so those are passed over for the run behind them.
	var rows map[int64]checkRun
	var picked *workflowRun
	var row checkRun
	for i := range runs {
		run := &runs[i]
		if run.Status != "completed" {
			out.read(*run)
			return out.with(Deferred, fmt.Sprintf("run %d's attempt %d is %s, and GitHub re-runs only a completed attempt", run.ID, run.RunAttempt, run.Status))
		}
		if run.Conclusion == "skipped" {
			continue
		}
		if run.Conclusion == "success" || run.Conclusion == "neutral" {
			out.read(*run)
			return out.with(LegacyPassed, fmt.Sprintf("run %d's newest attempt concluded %s", run.ID, run.Conclusion))
		}
		if rows == nil {
			if rows, err = r.rows(ctx, s.head); err != nil {
				return failed(out, err)
			}
		}
		if found, ok := rows[run.CheckSuiteID]; ok {
			picked, row = run, found
			break
		}
	}
	if picked == nil {
		return out.with(NoLegacyRun, fmt.Sprintf("no %s %s run at %s carries a %s row", workflowPath, pullRequestEvent, s.head, checkName))
	}
	out.read(*picked)
	out.JobStartedAt = row.StartedAt
	if s.frozen != nil && picked.ID != s.frozen.Run {
		return out.with(AlreadyHandled, fmt.Sprintf("run %d's row replaced the inventory's run %d", picked.ID, s.frozen.Run))
	}
	switch picked.Conclusion {
	case "failure", "timed_out", "cancelled":
	default:
		return out.with(LegacyPassed, fmt.Sprintf("run %d's newest attempt concluded %s, neither failed nor cancelled", picked.ID, picked.Conclusion))
	}

	editedAt, source := s.editedAt, "flag"
	if editedAt == nil {
		if editedAt, source, err = r.lastTextEdit(ctx, s.number); err != nil {
			return failed(out, err)
		}
	}
	out.EditedAt, out.EditSource = editedAt, source

	// Both times are whole seconds, so an edit in the second the job started may have come before
	// or after its read of the text: only a later second counts.
	started := wholeSecond(picked.RunStartedAt)
	if row.StartedAt != nil && wholeSecond(*row.StartedAt).After(started) {
		started = wholeSecond(*row.StartedAt)
	}
	var reason string
	switch {
	case editedAt != nil && started.Before(wholeSecond(*editedAt)):
		reason = fmt.Sprintf("run %d's attempt %d started at %s, before the title or body edit at %s", picked.ID, picked.RunAttempt,
			started.Format(time.RFC3339), editedAt.UTC().Format(time.RFC3339))
	case s.policy == cutover && picked.Conclusion == "cancelled":
		reason = fmt.Sprintf("run %d's attempt %d was cancelled, which gave no verdict on the text, so the cutover re-runs it once", picked.ID, picked.RunAttempt)
	default:
		return out.with(CurrentText, fmt.Sprintf("no title or body edit came after run %d's attempt %d started at %s, so its %s is the current text's",
			picked.ID, picked.RunAttempt, started.Format(time.RFC3339), picked.Conclusion))
	}
	if !s.apply {
		return out.with(WouldRepair, reason)
	}
	return r.rerun(ctx, out, *picked, reason)
}

func wholeSecond(t time.Time) time.Time { return t.UTC().Truncate(time.Second) }

// rerun requests the native re-run of the run's failed job (the workflow has one), then reads the
// run once more for the attempt that holds now. A refusal whose run has advanced is another
// request's re-run; any other refusal is an error.
func (r *Repairer) rerun(ctx context.Context, out Outcome, run workflowRun, reason string) Outcome {
	_, err := r.Client.rest(ctx, http.MethodPost, fmt.Sprintf("repos/%s/actions/runs/%d/rerun", r.Repository, run.ID))
	var budget *BudgetError
	if errors.As(err, &budget) {
		return failed(out, err)
	}
	after, readErr := r.run(ctx, run.ID)
	if err == nil {
		if readErr != nil {
			return out.with(Repaired, fmt.Sprintf("%s; the re-run was requested, and the run could not be read again: %v", reason, readErr))
		}
		if after.RunAttempt > run.RunAttempt {
			out.NewAttempt = after.RunAttempt
		}
		return out.with(Repaired, reason)
	}
	if readErr == nil && after.RunAttempt > run.RunAttempt {
		out.NewAttempt = after.RunAttempt
		return out.with(AlreadyHandled, fmt.Sprintf("GitHub refused the re-run (%v), and run %d is at attempt %d", err, run.ID, after.RunAttempt))
	}
	return failed(out, err)
}

func (r *Repairer) run(ctx context.Context, id int64) (workflowRun, error) {
	var run workflowRun
	err := r.Client.get(ctx, fmt.Sprintf("repos/%s/actions/runs/%d", r.Repository, id), &run)
	return run, err
}

// runs lists the head's pr-title.yaml pull_request runs of this pull request, newest first, out of
// the head's whole run history (history), or fails where that cannot be read whole.
func (r *Repairer) runs(ctx context.Context, number int, head string) ([]workflowRun, error) {
	history, err := r.history(ctx, head, time.Time{}, time.Time{})
	if err != nil {
		return nil, err
	}
	runs := history[:0]
	for _, run := range history {
		if run.legacy(r.Repository) && run.of(number, head) {
			runs = append(runs, run)
		}
	}
	slices.SortFunc(runs, func(a, b workflowRun) int { return cmp.Compare(b.ID, a.ID) })
	return runs, nil
}

// listCap is the most runs GitHub lists for one query that filters a workflow's runs by head_sha
// or created (REST API, "List workflow runs for a workflow"): past it the pages are empty, while
// each page's total_count still counts every run the query selects.
const listCap = 1000

// history reads every pr-title.yaml run at the head created in [lower, upper), whole seconds, a
// zero bound leaving that side open. A list counts as whole only where its pages agree on one
// total_count, that count is below listCap, and they list that many distinct runs, so a run
// behind the cap is never read as absent. The first query is the caller's own, so a history below
// the cap costs the reads it always did. Where a query counts listCap runs or more, the runs it
// lists are its newest, and their oldest and newest creation times split it: the runs from the
// oldest of them to the window's end (past the newest of them where the window has none), a window
// bisected again while it counts listCap or more and spans more than one second; and the runs
// before the oldest of them, read the same way. One second that counts listCap or more, a query
// whose listed runs share one second, and a first query whose windows list fewer distinct runs
// than it counted cannot be read whole, and fail.
func (r *Repairer) history(ctx context.Context, head string, lower, upper time.Time) ([]workflowRun, error) {
	path := fmt.Sprintf("repos/%s/actions/workflows/%s/runs?head_sha=%s&per_page=100", r.Repository, workflowFile, head)
	if created := createdWindow(lower, upper); created != "" {
		path += "&created=" + url.QueryEscape(created)
	}
	incomplete := func(format string, args ...any) error {
		return &APIError{Request: "GET " + path, Message: fmt.Sprintf(format, args...)}
	}
	var total *int
	seen := map[int64]bool{}
	var runs []workflowRun
	err := r.Client.pages(ctx, path, func(body []byte) error {
		var page runList
		if err := decodeBody("runs", body, &page); err != nil {
			return err
		}
		switch {
		case page.TotalCount == nil || *page.TotalCount < 0:
			return incomplete("a page carries no total_count, so the list is not whole")
		case total != nil && *total != *page.TotalCount:
			return incomplete("its pages count %d and %d runs, so the list is not whole", *total, *page.TotalCount)
		}
		total = page.TotalCount
		for _, run := range page.WorkflowRuns {
			if !seen[run.ID] {
				seen[run.ID] = true
				runs = append(runs, run)
			}
		}
		return nil
	})
	switch {
	case err != nil:
		return nil, err
	case total == nil:
		return nil, incomplete("the answer holds no page, so the list is not whole")
	case *total < listCap:
		if len(runs) != *total {
			return nil, incomplete("GitHub counts %d runs, and its pages list %d distinct runs, so the list is not whole", *total, len(runs))
		}
		return runs, nil
	}
	if len(runs) == 0 {
		return nil, incomplete("GitHub counts %d runs and lists none, so the list cannot be split by creation time", *total)
	}
	oldest, newest := wholeSecond(runs[0].CreatedAt), wholeSecond(runs[0].CreatedAt)
	for _, run := range runs {
		created := wholeSecond(run.CreatedAt)
		if run.CreatedAt.IsZero() {
			return nil, incomplete("run %d carries no created_at, so the list cannot be split by creation time", run.ID)
		}
		if created.Before(oldest) {
			oldest = created
		}
		if created.After(newest) {
			newest = created
		}
	}
	switch {
	case (!lower.IsZero() && oldest.Before(lower)) || (!upper.IsZero() && !newest.Before(upper)):
		return nil, incomplete("GitHub lists a run created outside the window it was asked for, so the list is not whole")
	case oldest.Equal(newest):
		return nil, incomplete("GitHub counts %d runs, and the newest it lists were all created at %s: one second holds more runs than one query lists, so the list cannot be read whole",
			*total, oldest.Format(time.RFC3339))
	}
	if !lower.IsZero() && !upper.IsZero() {
		if upper.Sub(lower) <= time.Second {
			return nil, incomplete("GitHub counts %d runs created in one second, and lists at most %d for one query, so the list cannot be read whole", *total, listCap)
		}
		mid := lower.Add(upper.Sub(lower) / 2).Truncate(time.Second)
		return r.histories(ctx, head, [][2]time.Time{{mid, upper}, {lower, mid}})
	}
	top := upper
	if top.IsZero() {
		top = newest.Add(time.Second)
	}
	windows := [][2]time.Time{{oldest, top}}
	if lower.IsZero() || lower.Before(oldest) {
		windows = append(windows, [2]time.Time{lower, oldest})
	}
	all, err := r.histories(ctx, head, windows)
	if err != nil {
		return nil, err
	}
	if upper.IsZero() && len(all) < *total {
		return nil, incomplete("GitHub counts %d runs, and its windows up to %s list %d distinct runs, so a run newer than those it listed is missing",
			*total, newest.Format(time.RFC3339), len(all))
	}
	return all, nil
}

// histories is the history of each window in turn, each run once.
func (r *Repairer) histories(ctx context.Context, head string, windows [][2]time.Time) ([]workflowRun, error) {
	seen := map[int64]bool{}
	var all []workflowRun
	for _, window := range windows {
		runs, err := r.history(ctx, head, window[0], window[1])
		if err != nil {
			return nil, err
		}
		for _, run := range runs {
			if !seen[run.ID] {
				seen[run.ID] = true
				all = append(all, run)
			}
		}
	}
	return all, nil
}

// createdWindow is GitHub's created filter of the runs created in [lower, upper), whole seconds,
// a zero bound leaving that side open: "" where neither is set.
func createdWindow(lower, upper time.Time) string {
	stamp := func(t time.Time) string { return t.UTC().Format(time.RFC3339) }
	switch {
	case !lower.IsZero() && !upper.IsZero():
		return stamp(lower) + ".." + stamp(upper.Add(-time.Second))
	case !lower.IsZero():
		return ">=" + stamp(lower)
	case !upper.IsZero():
		return "<=" + stamp(upper.Add(-time.Second))
	}
	return ""
}

// rows maps each check suite at the head to its newest pr-title check run.
func (r *Repairer) rows(ctx context.Context, head string) (map[int64]checkRun, error) {
	rows := map[int64]checkRun{}
	err := r.Client.pages(ctx, fmt.Sprintf("repos/%s/commits/%s/check-runs?check_name=%s&filter=all&per_page=100", r.Repository, head, checkName),
		func(body []byte) error {
			var page checkRunList
			if err := decodeBody("check runs", body, &page); err != nil {
				return err
			}
			for _, row := range page.CheckRuns {
				if have, ok := rows[row.CheckSuite.ID]; row.Name == checkName && (!ok || row.ID > have.ID) {
					rows[row.CheckSuite.ID] = row
				}
			}
			return nil
		})
	return rows, err
}

// lastTextEdit is the newest of the body's newest edit and the title's newest rename, read live.
// A change of the base, a push or a comment moves a pull request's updated_at, so that is never
// read as an edit.
func (r *Repairer) lastTextEdit(ctx context.Context, number int) (*time.Time, string, error) {
	owner, name, _ := strings.Cut(r.Repository, "/")
	var history editHistory
	if err := r.Client.graphql(ctx, editsQuery, map[string]any{"owner": owner, "name": name, "number": number}, &history); err != nil {
		return nil, "", err
	}
	pr := history.Repository.PullRequest
	if pr == nil {
		return nil, "", &APIError{Request: "POST graphql", Message: fmt.Sprintf("the answer holds no pull request #%d", number)}
	}
	var newest *time.Time
	source := ""
	for _, node := range pr.UserContentEdits.Nodes {
		if node != nil && !node.EditedAt.IsZero() && (newest == nil || node.EditedAt.After(*newest)) {
			at := node.EditedAt
			newest, source = &at, "body"
		}
	}
	for _, node := range pr.TimelineItems.Nodes {
		if node != nil && !node.CreatedAt.IsZero() && (newest == nil || node.CreatedAt.After(*newest)) {
			at := node.CreatedAt
			newest, source = &at, "title"
		}
	}
	return newest, source, nil
}
