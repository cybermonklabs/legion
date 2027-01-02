package cireconcile

import (
	"cmp"
	"context"
	"errors"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"time"

	"github.com/google/go-github/v93/github"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
)

const maxPages = 100

const maxWorkflowRunPages = 10

const runJobsPerPage = 40

const rerunJobsTries = 3

type Writer interface {
	RecordWorkflowRuns(context.Context, contracts.CIHead, []contracts.SuiteEventObservation, []string) (bool, error)
	RecordHeadRuns(context.Context, contracts.CIHead, cistore.HeadListing) (bool, error)
	RecordHeadEvidence(context.Context, contracts.CIHead, []contracts.CIObservation, []contracts.StatusObservation) (bool, error)
	ReadHead(owner, repo, number, sha string) (cistore.HeadRecord, error)
	VerifyRequests(context.Context) ([]contracts.CIVerifyRequest, error)
	VerifyRequest(contracts.CIHead) (contracts.CIVerifyRequest, time.Time, bool, error)
	VerifyPlaces(context.Context, []contracts.CIVerifyRequest) ([]cistore.VerifyPlace, error)
	MarkVerified(context.Context, contracts.CIHead, uint64, int64) (bool, error)
	MarkHeld(context.Context, contracts.CIHead, uint64, int64) (bool, error)
	DoneVerifying(context.Context, contracts.CIVerifyRequest) error
	RetireVerify(context.Context, contracts.CIVerifyRequest) (cistore.Retirement, uint64, error)
	ReadRequests(context.Context) ([]contracts.CIReadRequest, error)
	DoneReading(context.Context, contracts.CIReadRequest) error
}

type (
	headRecord        = cistore.HeadRecord
	retirementOutcome = cistore.Retirement
	verifyPlace       = cistore.VerifyPlace
)

func retirementEndsEpisode(outcome cistore.Retirement) bool {
	return outcome == cistore.RetirementStopped || outcome == cistore.RetirementEnded
}

func retirementAnswered(outcome cistore.Retirement) bool {
	return outcome == cistore.RetirementAnswered
}

func retirementStopped(outcome cistore.Retirement) bool {
	return outcome == cistore.RetirementStopped
}

type pullHead struct {
	token    string
	scope    string
	owner    string
	repo     string
	number   string
	sha      string
	statuses bool
}

func (h pullHead) key() string {
	return h.owner + "/" + h.repo + "#" + h.number + "@" + h.sha
}

func (h pullHead) repository() string {
	return h.owner + "/" + h.repo
}

const errTooManyPages = githubapp.PageLimitError(maxPages)

type headAnswer struct {
	runs         []github.CheckRun
	suites       []github.CheckSuite
	statuses     []github.RepoStatus
	workflowRuns []githubapp.HeadWorkflowRun
	listed       bool
	attempts     map[int64]int
}

// counts is what one read of a head sent, and everyList, set by its caller, whether a list that GitHub
// refuses ends the read. Without it a read goes on with no commit status or no workflow run.
type counts struct {
	restRequests int
	everyList    bool
}

func (r *Reconciler) readWhole(ctx context.Context, head pullHead, c *counts) (headAnswer, error) {
	var answer headAnswer
	var err error
	before := func() { c.restRequests++ }
	answer.runs, err = r.GitHub.CommitCheckRuns(ctx, head.token, head.owner, head.repo, head.sha, maxPages, before)
	if err != nil {
		return headAnswer{}, err
	}
	answer.suites, err = r.GitHub.CommitCheckSuites(ctx, head.token, head.owner, head.repo, head.sha, maxPages, before)
	if err != nil {
		return headAnswer{}, err
	}
	if !head.statuses {
		return answer, nil
	}
	answer.statuses, err = r.GitHub.CommitStatuses(ctx, head.token, head.owner, head.repo, head.sha, maxPages, before)
	if err != nil {
		if c.everyList || r.stopAt(err, head.scope) != nil || ctx.Err() != nil {
			return headAnswer{}, err
		}
		r.Logger.Warn("ci verify read no commit status of a head",
			"repository", head.repository(), "pr", head.number, "sha", head.sha, "error", err)
		answer.statuses = nil
	}
	return answer, nil
}

func (r *Reconciler) readWorkflowRuns(ctx context.Context, head pullHead, held headRecord, answer *headAnswer, c *counts) error {
	if held.Overflowed {
		return nil
	}
	lacking := !held.HoldsEverySuite() || held.LacksAnAttempt(r.VerdictAppID) || held.ReplacesAcrossRuns()
	for _, suite := range actionsSuites(answer.runs) {
		lacking = lacking || !held.HoldsSuite(suite)
	}
	if !lacking {
		return nil
	}
	runs, err := r.GitHub.HeadWorkflowRuns(ctx, head.token, head.owner, head.repo, head.sha, maxWorkflowRunPages, func() { c.restRequests++ })
	if err != nil {
		if c.everyList || r.stopAt(err, head.scope) != nil || ctx.Err() != nil {
			return err
		}
		r.Logger.Warn("ci verify read no workflow run of a head",
			"repository", head.repository(), "pr", head.number, "sha", head.sha, "error", err)
		return nil
	}
	answer.workflowRuns, answer.listed = runs, true
	return nil
}

func (r *Reconciler) readRerunJobs(ctx context.Context, head pullHead, held headRecord, lastTry bool, answer *headAnswer, c *counts) error {
	if held.Overflowed {
		return nil
	}
	short := held.ShortReruns(r.VerdictAppID)
	for _, suite := range slices.Sorted(maps.Keys(short)) {
		run, err := strconv.ParseInt(cmp.Or(short[suite], runOfSuite(answer.workflowRuns, suite)), 10, 64)
		if err != nil {
			continue
		}
		err = r.GitHub.ListWorkflowRunJobs(ctx, head.owner, head.repo, run, runJobsPerPage, nil, func(body []byte) (int, int, error) {
			c.restRequests++
			jobs, total, err := delivery.DecodeJobsPage(body)
			for _, job := range jobs {
				remember(&answer.attempts, job.CheckRunID, job.RunAttempt)
			}
			return len(jobs), total, err
		})
		if err == nil {
			continue
		}
		var refused *githubapp.ActionsPageStatusError
		final := lastTry || permanentVerifyFailure(err) || errors.As(err, &refused) && refused.Status == http.StatusForbidden
		if r.stopAt(err, head.scope) != nil || ctx.Err() != nil || !final {
			return err
		}
		c.restRequests++
		r.Logger.Warn("ci verify did not read the jobs of a head's re-run",
			"repository", head.repository(), "pr", head.number, "sha", head.sha, "suite", suite, "run", run, "error", err)
	}
	return nil
}

func runOfSuite(listed []githubapp.HeadWorkflowRun, suite string) string {
	for _, run := range listed {
		if restGitHubID(run.CheckSuiteID) == suite {
			return restGitHubID(run.ID)
		}
	}
	return ""
}

func (r *Reconciler) record(ctx context.Context, writer Writer, head pullHead, answer headAnswer) (changedRecord, ok bool) {
	if answer.listed {
		changed, landed := r.recordWorkflowRuns(ctx, writer, head, answer.workflowRuns, actionsSuites(answer.runs))
		if !landed {
			return changed, false
		}
		changedRecord = changed
	}
	suites := r.completedSuites(head, answer.suites)
	changedRuns, whole, runsOK := r.recordRuns(ctx, writer, head, answer.runs, suites[head.sha], answer.attempts)
	if !runsOK {
		return changedRecord || changedRuns, false
	}
	if whole {
		delete(suites, head.sha)
	}
	changedEvidence, evidenceOK := r.recordEvidence(ctx, writer, head, suites, answer.statuses)
	return changedRecord || changedRuns || changedEvidence, evidenceOK
}

func (r *Reconciler) recordWorkflowRuns(ctx context.Context, writer Writer, head pullHead, listed []githubapp.HeadWorkflowRun, suites []string) (changedRecord, ok bool) {
	runs := make([]contracts.SuiteEventObservation, 0, len(listed))
	for _, run := range listed {
		suite := restGitHubID(run.CheckSuiteID)
		if suite == "" {
			continue
		}
		runs = append(runs, contracts.SuiteEventObservation{
			Owner: head.owner, Repo: head.repo, Number: head.number, SHA: head.sha,
			SuiteID: suite, Event: run.Event, Name: run.Name, Path: run.Path, RunID: restGitHubID(run.ID),
			Attempt: run.RunAttempt, RunStartedAt: run.RunStartedAt, RunEndedAt: contracts.GithubWorkflowRunEnd(run.Status, run.UpdatedAt),
		})
	}
	changed, err := writer.RecordWorkflowRuns(ctx, contracts.CIHead{Owner: head.owner, Repo: head.repo, Number: head.number, SHA: head.sha}, runs, suites)
	if err != nil {
		r.Logger.Warn("ci verify did not record the workflow runs of a head",
			"runs", len(runs), "repository", head.repository(),
			"pr", head.number, "sha", head.sha, "error", err)
		return false, refused(err)
	}
	return changed, true
}

func actionsSuites(runs []github.CheckRun) []string {
	var suites []string
	for i := range runs {
		suite := restGitHubID(runs[i].GetCheckSuite().GetID())
		if suite != "" && restGitHubID(runs[i].GetApp().GetID()) == contracts.GithubActionsAppID && !slices.Contains(suites, suite) {
			suites = append(suites, suite)
		}
	}
	return suites
}

func (r *Reconciler) recordEvidence(ctx context.Context, writer Writer, head pullHead, suites map[string][]contracts.CIObservation, listed []github.RepoStatus) (changedRecord, ok bool) {
	statuses := make([]contracts.StatusObservation, 0, len(listed))
	for i := range listed {
		if observation, mapped := githubRepoStatusObservation(&listed[i], head.owner, head.repo, head.number, head.sha); mapped {
			statuses = append(statuses, observation)
		}
	}
	ok = true
	for _, sha := range slices.Sorted(maps.Keys(suites)) {
		if sha == head.sha {
			continue
		}
		other := head
		other.sha = sha
		changed, accepted := r.recordHeadEvidence(ctx, writer, other, suites[sha], nil)
		changedRecord, ok = changedRecord || changed, ok && accepted
	}
	changed, accepted := r.recordHeadEvidence(ctx, writer, head, suites[head.sha], statuses)
	return changedRecord || changed, ok && accepted
}

func (r *Reconciler) recordHeadEvidence(ctx context.Context, writer Writer, head pullHead, suites []contracts.CIObservation, statuses []contracts.StatusObservation) (bool, bool) {
	if len(suites) == 0 && len(statuses) == 0 {
		return false, true
	}
	if ctx.Err() != nil {
		return false, false
	}
	record := contracts.CIHead{Owner: head.owner, Repo: head.repo, Number: head.number, SHA: head.sha}
	changed, err := writer.RecordHeadEvidence(ctx, record, suites, statuses)
	if err == nil {
		return changed, true
	}
	r.Logger.Warn("ci verify did not record the suites and commit statuses of a head",
		"suites", len(suites), "statuses", len(statuses), "repository", head.repository(),
		"pr", head.number, "sha", head.sha, "error", err)
	return changed, refused(err)
}

func (r *Reconciler) recordRuns(ctx context.Context, writer Writer, head pullHead, items []github.CheckRun, suites []contracts.CIObservation, attempts map[int64]int) (changedRecord, whole, ok bool) {
	listing := cistore.HeadListing{Runs: make([]contracts.CIObservation, 0, len(items)), Suites: suites}
	for i := range items {
		observation, mapped := githubCheckRunObservation(&items[i], head.owner, head.repo, head.number)
		if !mapped || observation.SHA != head.sha {
			r.Logger.Warn("ci verify did not record an incomplete check-run listing",
				"check_run", items[i].GetID(), "run_sha", items[i].GetHeadSHA(),
				"repository", head.repository(), "pr", head.number, "sha", head.sha)
			return false, false, false
		}
		observation.RunAttempt = attempts[items[i].GetID()]
		if r.recordVerdict(observation, head) {
			listing.Runs = append(listing.Runs, observation)
		} else {
			listing.Dropped = append(listing.Dropped, observation)
		}
	}
	changed, err := writer.RecordHeadRuns(ctx, contracts.CIHead{
		Owner: head.owner, Repo: head.repo, Number: head.number, SHA: head.sha,
	}, listing)
	if err != nil {
		r.Logger.Warn("ci verify did not land every write of a head's check runs",
			"runs", len(listing.Runs), "repository", head.repository(),
			"pr", head.number, "sha", head.sha, "record_changed", changed, "error", err)
		return changed, false, refused(err)
	}
	return changed, true, true
}

func (r *Reconciler) completedSuites(head pullHead, items []github.CheckSuite) map[string][]contracts.CIObservation {
	suites := map[string][]contracts.CIObservation{}
	for i := range items {
		observation, mapped := githubCheckSuiteObservation(&items[i], head.owner, head.repo, head.number)
		if !mapped || observation.Status != "completed" ||
			!contracts.GithubSuiteCanHold(observation.AppID) || contracts.VerdictAppsOwnSuite(observation, r.VerdictAppID) {
			continue
		}
		suites[observation.SHA] = append(suites[observation.SHA], observation)
	}
	return suites
}

func (r *Reconciler) recordVerdict(observation contracts.CIObservation, head pullHead) bool {
	switch contracts.ReviewerVerdictDecision(observation.CheckName, observation.AppID, r.VerdictAppID) {
	case contracts.VerdictNoVerdictApp:
		r.Logger.Warn("ci verify dropped a verdict check: DISPATCH_VERDICT_APP_ID is not set",
			"check", observation.CheckName, "app_id", observation.AppID,
			"repository", head.repository(), "pr", head.number)
		return false
	case contracts.VerdictUntrusted:
		r.Logger.Warn("ci verify ignored a verdict check another App created",
			"check", observation.CheckName, "app_id", observation.AppID,
			"expected_app_id", r.VerdictAppID, "repository", head.repository(), "pr", head.number)
		return false
	case contracts.VerdictAppsOwnRun:
		r.Logger.Debug("ci: left out the verdict App's own legion-verdict run",
			"check_run", observation.CheckRunID, "app_id", observation.AppID,
			"repository", head.repository(), "pr", head.number, "sha", head.sha)
		return false
	}
	return true
}

func refused(err error) bool {
	return errors.Is(err, bus.ErrTooLarge)
}

func githubCheckRunObservation(run *github.CheckRun, owner, repo, number string) (contracts.CIObservation, bool) {
	return contracts.NormalizeCIObservation(contracts.CIObservation{
		Owner: owner, Repo: repo, Number: number, SHA: run.GetHeadSHA(), AppID: restGitHubID(run.App.GetID()),
		Status: run.GetStatus(), Conclusion: run.GetConclusion(), CheckName: run.GetName(),
		CheckRunID: uint64(run.GetID()), SuiteID: restGitHubID(run.GetCheckSuite().GetID()), URL: run.GetHTMLURL(),
		ObservedAt: restGitHubTime(cmp.Or(run.CompletedAt, run.StartedAt)),
		StartedAt:  restGitHubTime(run.StartedAt), CompletedAt: restGitHubTime(run.CompletedAt),
	}, true)
}

func githubCheckSuiteObservation(suite *github.CheckSuite, owner, repo, number string) (contracts.CIObservation, bool) {
	var count any
	if suite.LatestCheckRunsCount != nil {
		count = *suite.LatestCheckRunsCount
	}
	runs, none := contracts.GithubSuiteRunCount(count)
	return contracts.NormalizeCIObservation(contracts.CIObservation{
		Owner: owner, Repo: repo, Number: number, SHA: suite.GetHeadSHA(), AppID: restGitHubID(suite.App.GetID()),
		Status: suite.GetStatus(), Conclusion: suite.GetConclusion(), SuiteID: restGitHubID(suite.GetID()),
		SuiteListsNoPullRequest: suite.PullRequests != nil && len(suite.PullRequests) == 0,
		ObservedAt:              restGitHubTime(suite.UpdatedAt),
		SuiteLatestRuns:         runs,
		SuiteNoRuns:             none,
	}, false)
}

func githubRepoStatusObservation(status *github.RepoStatus, owner, repo, number, sha string) (contracts.StatusObservation, bool) {
	return contracts.NormalizeStatusObservation(contracts.StatusObservation{
		Owner: owner, Repo: repo, Number: number, SHA: sha,
		Context: status.GetContext(), State: status.GetState(),
		CreatedAt: restGitHubTime(status.CreatedAt), URL: status.GetTargetURL(), Description: status.GetDescription(),
	})
}

func restGitHubID(id int64) string {
	if id == 0 {
		return ""
	}
	return strconv.FormatInt(id, 10)
}

func restGitHubTime(at *github.Timestamp) string {
	if at == nil {
		return ""
	}
	return at.Format(time.RFC3339Nano)
}
