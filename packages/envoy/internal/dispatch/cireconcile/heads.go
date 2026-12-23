//envoyboundary:allow import github.com/sjawhar/envoy/internal/bus dispatch://INFRA-7179
//envoyboundary:allow import github.com/sjawhar/envoy/internal/cistore dispatch://INFRA-7179
package cireconcile

import (
	"cmp"
	"context"
	"errors"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/go-github/v93/github"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/githubreads"
)

const maxPages = 100

const maxWorkflowRunPages = 10

type Writer interface {
	RecordWorkflowRuns(context.Context, contracts.CIHead, []contracts.SuiteEventObservation, []string) (bool, error)
	RecordHeadRuns(context.Context, contracts.CIHead, []contracts.CIObservation) (bool, error)
	RecordSuite(context.Context, contracts.CIObservation) (bool, error)
	RecordStatus(context.Context, contracts.StatusObservation) (bool, error)
	CarriesHead(owner, repo, number, sha string) (cistore.Carriage, error)
	ReadHead(owner, repo, number, sha string) (cistore.HeadRecord, error)
	ReadHeadFromLeader(owner, repo, number, sha string) (cistore.HeadRecord, error)
	HasRecord(ctx context.Context, owner, repo, number, sha string) (exists bool, created time.Time, err error)
	MaxAge() (time.Duration, error)
	ReadMarks(ctx context.Context, now, since time.Time, cursor cistore.MarksCursor) (cistore.Marks, error)
	VerifyRequests(context.Context) ([]contracts.CIVerifyRequest, error)
	MarkVerified(context.Context, contracts.CIHead, uint64, int64) (bool, error)
	MarkHeld(context.Context, contracts.CIHead, uint64, int64) (bool, error)
	DoneVerifying(context.Context, contracts.CIHead, uint64) error
	RetireVerify(context.Context, contracts.CIVerifyRequest) (cistore.Retirement, uint64, error)
	ClearVerifyStop(context.Context, contracts.CIHead, cistore.VerifyStop, int64) (bool, error)
	ReadRequests(context.Context) ([]contracts.CIReadRequest, error)
	DoneReading(context.Context, contracts.CIHead, uint64) error
}

type (
	headRecord   = cistore.HeadRecord
	bucketMarks  = cistore.Marks
	headCarriage = cistore.Carriage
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

// its commit statuses where the read took them and GitHub answered them, and its workflow runs
// where the read listed them and GitHub answered the listing whole (listed, readWorkflowRuns).
type headAnswer struct {
	runs         []github.CheckRun
	suites       []github.CheckSuite
	statuses     []github.RepoStatus
	workflowRuns []githubapp.HeadWorkflowRun
	listed       bool

	statusesUnread bool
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

// readWorkflowRuns lists every page of head's GitHub Actions workflow runs, at most
// maxWorkflowRunPages (githubapp.Client.HeadWorkflowRuns), where the record would lack the facts
// of a GitHub Actions suite once the read's runs are written: held, the head's record under the key
// the read's writes go to, lacks the facts of a suite of its own runs (cistore's
// HeadRecord.HoldsEverySuite), or of the suite of a GitHub Actions run GitHub answered
// (HoldsSuite), as at a head with no record. A check run and a check suite name no workflow file,
// event or attempt: this listing is where GitHub pairs a suite with them. A head whose record holds
// every such suite costs no request, so a head lists at most once for each suite the record lacks.
// answer keeps what the listing gave, which record writes before the head's runs.
// A listing GitHub refuses or fails writes nothing, named at WARN and noted as a failed read on the
// attempt ctx carries (githubreads), as a refused status listing is (statusesUnread): the suites
// stay without their facts, and a check that needs them reads unread. A rate limit or the caller's
// end is answered as the failure it is, for the caller to read (stopAt, ctx.Err), and is the only
// error it answers.
func (r *Reconciler) readWorkflowRuns(ctx context.Context, head pullHead, held headRecord, answer *headAnswer, c *counts) error {
	lacking := !held.HoldsEverySuite()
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
		return nil
	}
	answer.workflowRuns, answer.listed = runs, true
	return nil
}

// The listing of the head's workflow runs, where the read made one, is written first, then the
// runs, as the whole listing they are (RecordHeadRuns), also where GitHub listed none, so the
// record's runs are whole after them. A head whose listing or runs did not land is written nothing
// more: a completed suite or a status written after it would re-arm a record that lacks what GitHub
// holds, and the listener would settle the head on what the record held before.
func (r *Reconciler) record(ctx context.Context, writer Writer, head pullHead, answer headAnswer) (changedRecord, ok bool) {
	if answer.listed {
		changed, landed := r.recordWorkflowRuns(ctx, writer, head, answer.workflowRuns, actionsSuites(answer.runs))
		if !landed {
			return changed, false
		}
		changedRecord = changed
	}
	changedRuns, runsOK := r.recordRuns(ctx, writer, head, answer.runs)
	if !runsOK {
		return changedRecord || changedRuns, false
	}
	changedSuites, suitesOK := r.recordSuites(ctx, writer, head, answer.suites)
	changedStatuses, statusesOK := r.recordStatuses(ctx, writer, head, answer.statuses)
	return changedRecord || changedRuns || changedSuites || changedStatuses, suitesOK && statusesOK
}

// recordWorkflowRuns writes the whole listing of head's workflow runs (readWorkflowRuns) in one
// write of the head's record (cistore.Writer.RecordWorkflowRuns): each run's suite with its
// workflow file, event, run id and attempt, and each GitHub Actions suite the listing did not give
// held as listed with no facts, of the record's runs and of suites, those of the runs the same read
// writes after it, so no suite that read brings in is left for another read. A run that names no
// check suite gives no suite. A write past the record's bound is refused, and cistore writes the
// record marked Overflowed (refused).
func (r *Reconciler) recordWorkflowRuns(ctx context.Context, writer Writer, head pullHead, listed []githubapp.HeadWorkflowRun, suites []string) (changedRecord, ok bool) {
	runs := make([]contracts.SuiteEventObservation, 0, len(listed))
	for _, run := range listed {
		suite := restGitHubID(run.CheckSuiteID)
		if suite == "" {
			continue
		}
		runs = append(runs, contracts.SuiteEventObservation{
			Owner: head.owner, Repo: head.repo, Number: head.number, SHA: head.sha,
			SuiteID: suite, Event: run.Event, Path: run.Path, RunID: restGitHubID(run.ID),
			Attempt: run.RunAttempt, RunStartedAt: run.RunStartedAt,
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

// actionsSuites is the decimal id of each GitHub Actions suite of runs, once each, in the order the
// runs name them.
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

func (r *Reconciler) recordStatuses(ctx context.Context, writer Writer, head pullHead, items []github.RepoStatus) (changedRecord, ok bool) {
	ok = true
	for i := range items {
		observation, mapped := githubRepoStatusObservation(&items[i], head.owner, head.repo, head.number, head.sha)
		if !mapped {
			continue
		}
		changed, err := writer.RecordStatus(ctx, observation)
		if err != nil {
			ok = false
			r.Logger.Warn("ci reconcile did not record a commit status",
				"context", observation.Context, "repository", head.repository(),
				"pr", head.number, "sha", head.sha, "error", err)
			continue
		}
		changedRecord = changedRecord || changed
	}
	return changedRecord, ok
}

// record, as the whole listing of the head's check runs it is (cistore.Writer.RecordHeadRuns),
// which marks the record's runs whole, also where it holds no run.
// settles (refused). The same listing then goes into the head's record under each other spelling
// of the repository's name that the bucket holds; where that write fails after the head's own
// landed, the head's own change still counts, and the head is read again after the wait.
func (r *Reconciler) recordRuns(ctx context.Context, writer Writer, head pullHead, items []github.CheckRun) (changedRecord, ok bool) {
	runs := make([]contracts.CIObservation, 0, len(items))
	for i := range items {
		observation, mapped := githubCheckRunObservation(&items[i], head.owner, head.repo, head.number)
		if !mapped || !r.recordVerdict(observation, head) {
			continue
		}
		runs = append(runs, observation)
	}
	changed, err := writer.RecordHeadRuns(ctx, contracts.CIHead{Owner: head.owner, Repo: head.repo, Number: head.number, SHA: head.sha}, runs)
	if err != nil {
		r.Logger.Warn("ci reconcile did not land every write of a head's check runs",
			"runs", len(runs), "repository", head.repository(),
			"pr", head.number, "sha", head.sha, "record_changed", changed, "error", err)
		return changed, refused(err)
	}
	return changed, true
}

func (r *Reconciler) recordSuites(ctx context.Context, writer Writer, head pullHead, items []github.CheckSuite) (changedRecord, ok bool) {
	ok = true
	for i := range items {
		observation, mapped := githubCheckSuiteObservation(&items[i], head.owner, head.repo, head.number)
		if !mapped || observation.Status != "completed" ||
			!contracts.GithubSuiteCanHold(observation.AppID) || contracts.VerdictAppsOwnSuite(observation, r.VerdictAppID) {
			continue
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

// a write of a head's check runs, of its workflow runs or of a check suite, that would take the
// record or its settlement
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
	return contracts.NormalizeCIObservation(contracts.CIObservation{
		Owner: owner, Repo: repo, Number: number, SHA: suite.GetHeadSHA(), AppID: restGitHubID(suite.App.GetID()),
		Status: suite.GetStatus(), Conclusion: suite.GetConclusion(), SuiteID: restGitHubID(suite.GetID()),
		SuiteListsNoPullRequest: suite.PullRequests != nil && len(suite.PullRequests) == 0,
		ObservedAt:              restGitHubTime(suite.UpdatedAt),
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
