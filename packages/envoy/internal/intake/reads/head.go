package reads

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/intake/github"
)

// maxPages bounds one listing's pages, so a read can never go on for ever: a listing GitHub keeps
// linking past this many pages is read as a failed one. A hundred pages is ten thousand objects of
// one listing, far past any head's check runs.
const maxPages = 100

// perPage is how many objects each page of a listing asks for, GitHub's most.
const perPage = 100

// The routes of a head's whole read, each id by its name (github.Template).
const (
	checkRunsRoute   = "/repos/{owner}/{repo}/commits/{ref}/check-runs"
	checkSuitesRoute = "/repos/{owner}/{repo}/commits/{ref}/check-suites"
	statusesRoute    = "/repos/{owner}/{repo}/commits/{ref}/statuses"
	pullRoute        = "/repos/{owner}/{repo}/pulls/{pull_number}"
)

// errTooManyPages ends a listing GitHub keeps linking past maxPages.
var errTooManyPages = fmt.Errorf("the listing did not end within %d pages", maxPages)

// Object is one GitHub check run, check suite or commit status as its listing answers it, the shape
// contracts.GithubCIObservation and contracts.GithubStatusObservation map.
type Object = map[string]any

// Answer is what GitHub answered for one head read whole: its check runs, its check suites and its
// commit statuses, each list to its last page.
type Answer struct {
	Runs, Suites, Statuses []Object
	// Ordinary reads keep their existing tolerated status failure. A quiet comparison needs
	// both complete snapshots and cannot treat that failure as an empty successful list.
	statusesMissing bool
	read *cievidence.ReadPoint
}

// HeadReader reads a head from GitHub whole and writes what it read through the fold, as Dispatch's
// CI reconcile does (readWhole, record), over the processor's own GitHub client.
type HeadReader struct {
	// VerdictAppID is the listener's ENVOY_VERDICT_APP_ID, the App whose tester and architect runs
	// carry a verdict.
	VerdictAppID string
	Logger       *slog.Logger
}

// headPath is the path of one of head's listings under GitHub's API, with perPage objects a page.
// The check runs are listed with filter=all, not GitHub's default latest, because a run the fold
// never recorded may be an earlier run of a name a later run has taken.
func headPath(head contracts.CIHead, listing string) string {
	filter := ""
	if listing == "check-runs" {
		filter = "filter=all&"
	}
	return fmt.Sprintf("/repos/%s/%s/commits/%s/%s?%sper_page=%d", url.PathEscape(head.Owner), url.PathEscape(head.Repo), url.PathEscape(head.SHA), listing, filter, perPage)
}

// ReadWhole reads head from GitHub whole -- every page of its check runs, of its check suites and of
// its commit statuses, each status in any state with its created_at and its creator -- and answers
// what GitHub said. A failure of the check listings is the read's; a status listing GitHub refuses
// costs the head its statuses alone, named at WARN, since a commit status takes no part in whether
// a head is ready to settle. A limit (HeldError) or the caller's end is answered as the failure it
// is.
func (r HeadReader) ReadWhole(ctx context.Context, client *github.Client, head contracts.CIHead, writer Writer, now func() time.Time) (Answer, error) {
	evidenceHead := cievidence.Head{Owner: head.Owner, Repo: head.Repo, SHA: head.SHA}
	boundary, err := writer.EvidenceSeq(ctx, evidenceHead)
	if err != nil {
		return Answer{}, fmt.Errorf("read the evidence boundary before GitHub: %w", err)
	}
	answer := Answer{read: &cievidence.ReadPoint{Boundary: boundary, ReadAt: now()}}
	answer.Runs, err = readList(ctx, client, checkRunsRoute, head, "check-runs", "check_runs")
	if err != nil {
		return Answer{}, err
	}
	answer.Suites, err = readList(ctx, client, checkSuitesRoute, head, "check-suites", "check_suites")
	if err != nil {
		return Answer{}, err
	}
	answer.Statuses, err = readList(ctx, client, statusesRoute, head, "statuses", "")
	if err != nil {
		if _, held := Held(err); held || ctx.Err() != nil {
			return Answer{}, err
		}
		r.Logger.Warn("intake reads read no commit status of a head",
			"repository", head.Owner+"/"+head.Repo, "pr", head.Number, "sha", head.SHA, "error", err.Error())
		answer.Statuses = nil
		answer.statusesMissing = true
	}
	return answer, nil
}

// readList reads one listing of head whole, page by page to its last (github.Client.Pages), each
// page's objects under field, or the page itself where field is "" (a list of statuses).
func readList(ctx context.Context, client *github.Client, route string, head contracts.CIHead, listing, field string) ([]Object, error) {
	var items []Object
	pages := 0
	err := client.Pages(ctx, route, head.Owner, headPath(head, listing), func(page github.Answer) error {
		if pages++; pages > maxPages {
			return errTooManyPages
		}
		var objects []Object
		if field == "" {
			if err := json.Unmarshal(page.Body, &objects); err != nil {
				return fmt.Errorf("decode a page of %s: %w", route, err)
			}
		} else {
			var wrapped map[string]json.RawMessage
			if err := json.Unmarshal(page.Body, &wrapped); err != nil {
				return fmt.Errorf("decode a page of %s: %w", route, err)
			}
			if raw, ok := wrapped[field]; ok {
				if err := json.Unmarshal(raw, &objects); err != nil {
					return fmt.Errorf("decode the %s of a page of %s: %w", field, route, err)
				}
			}
		}
		items = append(items, objects...)
		return nil
	})
	return items, err
}

// Record writes every observation the record's rules take from what GitHub answered for head, and
// answers whether any write changed head's record. ok is false when a write failed that a later
// read might make land, which is every failure but a refusal for the record's bound. A head whose
// runs did not land is written nothing more: a completed suite or a status written after it would
// re-arm a record that lacks the runs GitHub holds.
func (r HeadReader) Record(ctx context.Context, writer Writer, head contracts.CIHead, answer Answer) (changed, ok bool) {
	if answer.read != nil {
		var runs []contracts.CIObservation
		for _, raw := range answer.Runs {
			observation, mapped := contracts.GithubCIObservation("check_run", raw, head.Owner, head.Repo, head.Number)
			if mapped && r.recordVerdict(observation, head) {
				runs = append(runs, observation)
			}
		}
		var statuses []contracts.StatusObservation
		for _, raw := range answer.Statuses {
			if status, mapped := contracts.GithubStatusObservation(raw, head.Owner, head.Repo, head.Number, head.SHA); mapped {
				statuses = append(statuses, status)
			}
		}
		evidence := cistore.ReadAnswerOf(cievidence.Head{Owner: head.Owner, Repo: head.Repo, SHA: head.SHA}, *answer.read, runs, statuses)
		var err error
		if answer.statusesMissing {
			_, err = writer.RecordPartialAnswer(ctx, evidence, "the head's statuses list was not read")
		} else {
			_, _, err = writer.RecordAnswer(ctx, evidence)
		}
		if err != nil {
			r.Logger.Warn("intake reads did not record the head's evidence answer",
				"repository", head.Owner+"/"+head.Repo, "pr", head.Number, "sha", head.SHA, "error", err.Error())
			return false, refused(err)
		}
	}
	changedRuns, runsOK := r.recordRuns(ctx, writer, head, answer.Runs)
	if !runsOK {
		return changedRuns, false
	}
	changedSuites, suitesOK := r.recordSuites(ctx, writer, head, answer.Suites)
	changedStatuses, statusesOK := r.recordStatuses(ctx, writer, head, answer.Statuses)
	return changedRuns || changedSuites || changedStatuses, suitesOK && statusesOK
}

// recordRuns writes every check run GitHub answered, finished or not, in one write of head's record
// (RecordRuns), so the runs land together or none of them does. A write past the record's bound is
// refused whole, and the fold writes the record marked Overflowed.
func (r HeadReader) recordRuns(ctx context.Context, writer Writer, head contracts.CIHead, items []Object) (changed, ok bool) {
	runs := make([]contracts.CIObservation, 0, len(items))
	for _, raw := range items {
		observation, mapped := contracts.GithubCIObservation("check_run", raw, head.Owner, head.Repo, head.Number)
		if !mapped || !r.recordVerdict(observation, head) {
			continue
		}
		runs = append(runs, observation)
	}
	if len(runs) == 0 {
		return false, true
	}
	changed, err := writer.RecordRuns(ctx, runs)
	if err != nil {
		r.Logger.Warn("intake reads did not record the check runs of a head",
			"runs", len(runs), "repository", head.Owner+"/"+head.Repo, "pr", head.Number, "sha", head.SHA, "error", err.Error())
		return false, refused(err)
	}
	return changed, true
}

// recordSuites writes the completed suites whose App can hold a head (contracts.GithubSuiteCanHold),
// none the verdict App made.
func (r HeadReader) recordSuites(ctx context.Context, writer Writer, head contracts.CIHead, items []Object) (changed, ok bool) {
	ok = true
	for _, raw := range items {
		observation, mapped := contracts.GithubCIObservation("check_suite", raw, head.Owner, head.Repo, head.Number)
		if !mapped || observation.Status != "completed" ||
			!contracts.GithubSuiteCanHold(observation.AppID) || contracts.VerdictAppsOwnSuite(observation, r.VerdictAppID) {
			continue
		}
		suiteChanged, err := writer.RecordSuite(ctx, observation)
		if err != nil {
			if !refused(err) {
				ok = false
			}
			r.Logger.Warn("intake reads did not record a check suite",
				"suite", observation.SuiteID, "repository", head.Owner+"/"+head.Repo, "pr", head.Number, "sha", head.SHA, "error", err.Error())
			continue
		}
		changed = changed || suiteChanged
	}
	return changed, ok
}

// recordStatuses writes each commit status GitHub answered that the fold keeps: the fold of this
// head keeps the newest status of each context in a terminal state (contracts.TerminalStatusState),
// ordered by its created_at, and no pending one.
func (r HeadReader) recordStatuses(ctx context.Context, writer Writer, head contracts.CIHead, items []Object) (changed, ok bool) {
	ok = true
	for _, raw := range items {
		observation, mapped := contracts.GithubStatusObservation(raw, head.Owner, head.Repo, head.Number, head.SHA)
		if !mapped {
			continue
		}
		statusChanged, err := writer.RecordStatus(ctx, observation)
		if err != nil {
			ok = false
			r.Logger.Warn("intake reads did not record a commit status",
				"context", observation.Context, "repository", head.Owner+"/"+head.Repo, "pr", head.Number, "sha", head.SHA, "error", err.Error())
			continue
		}
		changed = changed || statusChanged
	}
	return changed, ok
}

// recordVerdict applies the verdict App's rule to a check run (contracts.ReviewerVerdictDecision).
func (r HeadReader) recordVerdict(observation contracts.CIObservation, head contracts.CIHead) bool {
	switch contracts.ReviewerVerdictDecision(observation.CheckName, observation.AppID, r.VerdictAppID) {
	case contracts.VerdictNoVerdictApp:
		r.Logger.Warn("intake reads dropped a verdict check: ENVOY_VERDICT_APP_ID is not set",
			"check", observation.CheckName, "app_id", observation.AppID, "repository", head.Owner+"/"+head.Repo, "pr", head.Number)
		return false
	case contracts.VerdictUntrusted:
		r.Logger.Warn("intake reads ignored a verdict check another App created",
			"check", observation.CheckName, "app_id", observation.AppID, "expected_app_id", r.VerdictAppID, "repository", head.Owner+"/"+head.Repo, "pr", head.Number)
		return false
	case contracts.VerdictAppsOwnRun:
		return false
	}
	return true
}

// refused reports whether a failed write is one every later read would meet again: the fold refuses
// a write that would take the record past its bound with bus.ErrTooLarge and marks it Overflowed.
func refused(err error) bool {
	return errors.Is(err, bus.ErrTooLarge)
}

// permanent reports whether err is a failure every later read of the head would meet again:
// GitHub answers a listing 404 or 410, a listing does not end within maxPages, or the bound refuses
// the answer's own write (bus.ErrTooLarge).
func permanent(err error) bool {
	var status *github.StatusError
	switch {
	case errors.Is(err, errTooManyPages), errors.Is(err, bus.ErrTooLarge):
		return true
	case errors.As(err, &status):
		return status.Status == http.StatusNotFound || status.Status == http.StatusGone
	}
	return false
}

// runningSuite names a check suite that has not completed and has runs in it
// (latest_check_runs_count above zero), and answers "" when there is none. A suite another App
// leaves queued with no run of its own holds nothing, as it holds nothing in the record.
func runningSuite(suites []Object) string {
	for _, raw := range suites {
		if !suiteStillRunning(raw) {
			continue
		}
		if id, ok := raw["id"].(float64); ok {
			return strconv.FormatFloat(id, 'f', -1, 64)
		}
		return fmt.Sprint(raw["id"])
	}
	return ""
}

// suiteStillRunning is the existing entry condition, shared by the normal hold and its
// verify-only Actions exception. App identity never changes which suites enter the hold.
func suiteStillRunning(raw Object) bool {
	status, _ := raw["status"].(string)
	count, ok := raw["latest_check_runs_count"].(float64)
	return status != "" && status != "completed" && ok && count > 0
}
