//envoyboundary:allow import github.com/sjawhar/envoy/internal/bus dispatch://INFRA-7179
//envoyboundary:allow import github.com/sjawhar/envoy/internal/cistore dispatch://INFRA-7179
package cireconcile

import (
	"cmp"
	"context"
	"errors"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/go-github/v93/github"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/githubreads"
)

const maxPages = 100

const maxWorkflowRunPages = 10

const runJobsPerPage = 40

const rerunJobsTries = 3

type Writer interface {
	RecordWorkflowRuns(context.Context, contracts.CIHead, []contracts.SuiteEventObservation, []string) (bool, error)
	RecordHeadRuns(context.Context, contracts.CIHead, cistore.HeadListing) (bool, error)
	RecordHeadEvidence(context.Context, contracts.CIHead, []contracts.CIObservation, []contracts.StatusObservation) (bool, error)
	RecordSuite(context.Context, contracts.CIObservation) (bool, error)
	RecordStatus(context.Context, contracts.StatusObservation) (bool, error)
	CarriesHead(owner, repo, number, sha string) (cistore.Carriage, error)
	ReadHead(owner, repo, number, sha string) (cistore.HeadRecord, error)
	ReadHeadFromLeader(owner, repo, number, sha string) (cistore.HeadRecord, error)
	HasRecord(ctx context.Context, owner, repo, number, sha string) (exists bool, created time.Time, err error)
	MaxAge() (time.Duration, error)
	ReadMarks(ctx context.Context, now, since time.Time, cursor cistore.MarksCursor) (cistore.Marks, error)
	VerifyRequests(context.Context) ([]contracts.CIVerifyRequest, error)
	VerifyRequest(contracts.CIHead) (contracts.CIVerifyRequest, time.Time, bool, error)
	VerifyPlaces(context.Context, []contracts.CIVerifyRequest) ([]cistore.VerifyPlace, error)
	MarkVerified(context.Context, contracts.CIHead, uint64, int64) (bool, error)
	MarkHeld(context.Context, contracts.CIHead, uint64, int64) (bool, error)
	DoneVerifying(context.Context, contracts.CIVerifyRequest) error
	RetireVerify(context.Context, contracts.CIVerifyRequest) (cistore.Retirement, uint64, error)
	ClearVerifyStop(context.Context, contracts.CIHead, cistore.VerifyStop, int64) (bool, error)
	ReadRequests(context.Context) ([]contracts.CIReadRequest, error)
	DoneReading(context.Context, contracts.CIReadRequest) error
}

type (
	headRecord        = cistore.HeadRecord
	bucketMarks       = cistore.Marks
	headCarriage      = cistore.Carriage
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

func streamChanged(err error) bool {
	return cistore.IsStreamChanged(err)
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

	statusesUnread  bool
	workflowsUnread bool
}

func (a headAnswer) namesPull(owner, repo string, number int) bool {
	branch := "refs/pull/" + strconv.Itoa(number) + "/head"
	names := func(pulls []*github.PullRequest, headBranch string) bool {
		if len(pulls) > 0 {
			return listsPullOf(pulls, owner, repo, number)
		}
		return headBranch == branch
	}
	suiteBranch := func(id int64) string {
		for i := range a.suites {
			if a.suites[i].GetID() == id {
				return a.suites[i].GetHeadBranch()
			}
		}
		return ""
	}
	named, unnamed := 0, 0
	for i := range a.suites {
		if names(a.suites[i].PullRequests, a.suites[i].GetHeadBranch()) {
			named++
		} else {
			unnamed++
		}
	}
	for i := range a.runs {
		if names(a.runs[i].PullRequests, suiteBranch(a.runs[i].GetCheckSuite().GetID())) {
			named++
		} else {
			unnamed++
		}
	}
	return named > 0 && unnamed == 0
}

func listsPullOf(pulls []*github.PullRequest, owner, repo string, number int) bool {
	suffix := "/repos/" + owner + "/" + repo
	for _, pull := range pulls {
		if pull.GetNumber() != number {
			continue
		}
		base, err := url.Parse(pull.GetBase().GetRepo().GetURL())
		if err != nil {
			continue
		}
		if path := base.Path; len(path) >= len(suffix) && strings.EqualFold(path[len(path)-len(suffix):], suffix) {
			return true
		}
	}
	return false
}

func (a headAnswer) empty() bool {
	return len(a.runs) == 0 && len(a.suites) == 0 && len(a.statuses) == 0
}

func (a headAnswer) pending() bool {
	for i := range a.statuses {
		if a.statuses[i].GetState() == "pending" {
			return true
		}
	}
	return false
}

func (r *Reconciler) readWhole(ctx context.Context, head pullHead, c *counts) (headAnswer, error) {
	var answer headAnswer
	var err error
	before := func() {
		r.pace(ctx, c)
		c.restRequests++
	}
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
		if r.stopAt(err, head.scope) != nil || ctx.Err() != nil {
			return headAnswer{}, err
		}
		r.statusesUnread(ctx, head, err)
		answer.statuses = nil
		answer.statusesUnread = true
	}
	return answer, nil
}

func (r *Reconciler) statusesUnread(ctx context.Context, head pullHead, cause error) {
	r.Logger.Warn("ci reconcile read no commit status of a head",
		"repository", head.repository(), "pr", head.number, "sha", head.sha, "error", cause)
	githubreads.NoteFailuref(ctx, "ci reconcile read no commit status of %s#%s at %s: %w", head.repository(), head.number, head.sha, cause)
}

func (r *Reconciler) readWorkflowRuns(ctx context.Context, head pullHead, held headRecord, answer *headAnswer, c *counts) error {
	lacking := !held.HoldsEverySuite() || held.LacksAnAttempt(r.VerdictAppID) || held.ReplacesAcrossRuns()
	for _, suite := range actionsSuites(answer.runs) {
		lacking = lacking || !held.HoldsSuite(suite)
	}
	if !lacking {
		return nil
	}
	runs, err := r.GitHub.HeadWorkflowRuns(ctx, head.token, head.owner, head.repo, head.sha, maxWorkflowRunPages, func() {
		r.pace(ctx, c)
		c.restRequests++
	})
	if err != nil {
		if r.stopAt(err, head.scope) != nil || ctx.Err() != nil {
			return err
		}
		r.Logger.Warn("ci reconcile read no workflow run of a head",
			"repository", head.repository(), "pr", head.number, "sha", head.sha, "error", err)
		githubreads.NoteFailuref(ctx, "ci reconcile read no workflow run of %s#%s at %s: %w", head.repository(), head.number, head.sha, err)
		answer.workflowsUnread = true
		return nil
	}
	answer.workflowRuns, answer.listed = runs, true
	return nil
}

func (r *Reconciler) readRerunJobs(ctx context.Context, head pullHead, held headRecord, lastTry bool, answer *headAnswer, c *counts) error {
	short := held.ShortReruns(r.VerdictAppID)
	for _, suite := range slices.Sorted(maps.Keys(short)) {
		run, err := strconv.ParseInt(short[suite], 10, 64)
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
		r.Logger.Warn("ci reconcile did not read the jobs of a head's re-run",
			"repository", head.repository(), "pr", head.number, "sha", head.sha, "suite", suite, "run", run, "error", err)
		githubreads.NoteFailuref(ctx, "ci reconcile did not read the jobs of run %d of %s#%s at %s: %w", run, head.repository(), head.number, head.sha, err)
	}
	return nil
}

func (r *Reconciler) record(ctx context.Context, writer Writer, head pullHead, answer headAnswer) (changedRecord, ok bool) {
	if answer.listed {
		changed, landed := r.recordWorkflowRuns(ctx, writer, head, answer.workflowRuns, actionsSuites(answer.runs))
		if !landed {
			return changed, false
		}
		changedRecord = changed
	}
	suites, otherSuites := r.completedSuites(head, answer.suites)
	changedRuns, whole, runsOK := r.recordRuns(ctx, writer, head, answer.runs, suites, answer.attempts)
	if !runsOK {
		return changedRecord || changedRuns, false
	}
	if whole {
		suites = nil
	}
	changedEvidence, evidenceOK := r.recordEvidence(ctx, writer, head, suites, otherSuites, answer.statuses)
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
		r.Logger.Warn("ci reconcile did not record the workflow runs of a head",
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

func (r *Reconciler) recordEvidence(ctx context.Context, writer Writer, head pullHead, suites, otherSuites []contracts.CIObservation, listed []github.RepoStatus) (changedRecord, ok bool) {
	statuses := make([]contracts.StatusObservation, 0, len(listed))
	for i := range listed {
		if observation, mapped := githubRepoStatusObservation(&listed[i], head.owner, head.repo, head.number, head.sha); mapped {
			statuses = append(statuses, observation)
		}
	}
	changedRecord, ok = r.recordSuites(ctx, writer, head, otherSuites)
	if len(suites) == 0 && len(statuses) == 0 {
		return changedRecord, ok
	}
	if ctx.Err() != nil {
		return changedRecord, false
	}
	changed, err := writer.RecordHeadEvidence(ctx, contracts.CIHead{
		Owner: head.owner, Repo: head.repo, Number: head.number, SHA: head.sha,
	}, suites, statuses)
	if err == nil {
		return changedRecord || changed, ok
	}
	if refused(err) {
		changedSuites, suitesOK := r.recordSuites(ctx, writer, head, suites)
		changedStatuses, statusesOK := r.recordStatuses(ctx, writer, head, statuses)
		return changedRecord || changedSuites || changedStatuses, ok && suitesOK && statusesOK
	}
	r.Logger.Warn("ci reconcile did not record the suites and commit statuses of a head",
		"suites", len(suites), "statuses", len(statuses), "repository", head.repository(),
		"pr", head.number, "sha", head.sha, "error", err)
	return changedRecord || changed, false
}

func (r *Reconciler) recordStatuses(ctx context.Context, writer Writer, head pullHead, items []contracts.StatusObservation) (changedRecord, ok bool) {
	ok = true
	for _, observation := range items {
		if ctx.Err() != nil {
			return changedRecord, false
		}
		changed, err := writer.RecordStatus(ctx, observation)
		if err != nil {
			if !refused(err) {
				ok = false
			}
			r.Logger.Warn("ci reconcile did not record a commit status",
				"context", observation.Context, "repository", head.repository(),
				"pr", head.number, "sha", head.sha, "error", err)
			continue
		}
		changedRecord = changedRecord || changed
	}
	return changedRecord, ok
}

func (r *Reconciler) recordRuns(ctx context.Context, writer Writer, head pullHead, items []github.CheckRun, suites []contracts.CIObservation, attempts map[int64]int) (changedRecord, whole, ok bool) {
	listing := cistore.HeadListing{Runs: make([]contracts.CIObservation, 0, len(items)), Suites: suites}
	for i := range items {
		observation, mapped := githubCheckRunObservation(&items[i], head.owner, head.repo, head.number)
		if !mapped || observation.SHA != head.sha {
			r.Logger.Warn("ci reconcile did not record an incomplete check-run listing",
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
		r.Logger.Warn("ci reconcile did not land every write of a head's check runs",
			"runs", len(listing.Runs), "repository", head.repository(),
			"pr", head.number, "sha", head.sha, "record_changed", changed, "error", err)
		return changed, false, refused(err)
	}
	return changed, true, true
}

func (r *Reconciler) completedSuites(head pullHead, items []github.CheckSuite) (suites, otherSuites []contracts.CIObservation) {
	for i := range items {
		observation, mapped := githubCheckSuiteObservation(&items[i], head.owner, head.repo, head.number)
		if !mapped || observation.Status != "completed" ||
			!contracts.GithubSuiteCanHold(observation.AppID) || contracts.VerdictAppsOwnSuite(observation, r.VerdictAppID) {
			continue
		}
		if observation.SHA == head.sha {
			suites = append(suites, observation)
		} else {
			otherSuites = append(otherSuites, observation)
		}
	}
	return suites, otherSuites
}

func (r *Reconciler) recordSuites(ctx context.Context, writer Writer, head pullHead, items []contracts.CIObservation) (changedRecord, ok bool) {
	ok = true
	for _, observation := range items {
		if ctx.Err() != nil {
			return changedRecord, false
		}
		changed, err := writer.RecordSuite(ctx, observation)
		if err != nil {
			if !refused(err) {
				ok = false
			}
			r.Logger.Warn("ci reconcile did not record a check suite",
				"suite", observation.SuiteID, "repository", head.repository(),
				"pr", head.number, "sha", head.sha, "error", err)
			continue
		}
		changedRecord = changedRecord || changed
	}
	return changedRecord, ok
}

func (r *Reconciler) recordVerdict(observation contracts.CIObservation, head pullHead) bool {
	switch contracts.ReviewerVerdictDecision(observation.CheckName, observation.AppID, r.VerdictAppID) {
	case contracts.VerdictNoVerdictApp:
		r.Logger.Warn("ci reconcile dropped a verdict check: DISPATCH_VERDICT_APP_ID is not set",
			"check", observation.CheckName, "app_id", observation.AppID,
			"repository", head.repository(), "pr", head.number)
		return false
	case contracts.VerdictUntrusted:
		r.Logger.Warn("ci reconcile ignored a verdict check another App created",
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
