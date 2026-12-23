package cireconcile

import (
	"cmp"
	"context"
	"errors"
	"net/url"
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

// Writer is the CI record store a read writes through: the listener's bucket bound by
// cistore.OpenWriter, which creates nothing. It is an interface rather than the writer itself so
// that a caller may put its own writer in the read's way, as every other collaborator of a
// Reconciler is its caller's to choose; *cistore.Writer satisfies it. Its three record calls
// answer whether what they wrote changed the head's record, which is how a pass knows a record to
// count, and RecordRuns writes every check run of one head in one compare-and-swap (recordRuns).
// CarriesHead is what the pass asks before it reads a head and after, and what checkExpired asks
// of a stamped head: whether the head's records carry it on by itself, read under every case
// spelling of the repository's name within one RecordWait. Its answer is the effective one
// (cistore's Writer.CarriesHead), which can leave uncarried a head one record carries, and names
// the stop of a stopped record under the asked key. ReadHead reads the record under the one key the
// pass's writes go to, before them and after them, for the repair log (noteRepair), and the start
// read's records (readStart), each judged alone (cistore's HeadRecord). ReadHeadFromLeader reads
// that record after the writes from the bucket's leader where the answer could stamp the head,
// since that read decides the stamp and a copy of the bucket can answer a direct get one write
// behind (takeUpHead). ReadMarks is what the pass asks as it begins, to tell the listener it runs
// beside (Pass). HasRecord is whether the bucket
// holds a record of a head at all, and when its newest key was put, and MaxAge how long after its
// latest put the bucket keeps a key: from the two the pass keeps when a head's record expires
// (ci_record_expires_at, checkExpired), and a head whose record is gone marks its issues
// (markHead). VerifyRequests, MarkVerified and DoneVerifying answer a listener holding a
// settlement until a GitHub read; MarkHeld tells that listener its request is held on a check
// suite GitHub still runs, so the listener logs no ERROR for it. RetireVerify stops an obsolete
// request's episode without answering it, and ClearVerifyStop restores a stopped head proved
// current after a whole read.
// ReadRequests and DoneReading answer a listener holding a head on a run whose end may be lost or
// a workflow run waiting for approval (Reconciler.Verify).
type Writer interface {
	RecordRuns(context.Context, []contracts.CIObservation) (bool, error)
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

type headAnswer struct {
	runs     []github.CheckRun
	suites   []github.CheckSuite
	statuses []github.RepoStatus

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

func (r *Reconciler) record(ctx context.Context, writer Writer, head pullHead, answer headAnswer) (changedRecord, ok bool) {
	changedRuns, runsOK := r.recordRuns(ctx, writer, head, answer.runs)
	if !runsOK {
		return changedRuns, false
	}
	changedSuites, suitesOK := r.recordSuites(ctx, writer, head, answer.suites)
	changedStatuses, statusesOK := r.recordStatuses(ctx, writer, head, answer.statuses)
	return changedRuns || changedSuites || changedStatuses, suitesOK && statusesOK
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

func (r *Reconciler) recordRuns(ctx context.Context, writer Writer, head pullHead, items []github.CheckRun) (changedRecord, ok bool) {
	runs := make([]contracts.CIObservation, 0, len(items))
	for i := range items {
		observation, mapped := githubCheckRunObservation(&items[i], head.owner, head.repo, head.number)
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
		r.Logger.Warn("ci reconcile did not record the check runs of a head",
			"runs", len(runs), "repository", head.repository(),
			"pr", head.number, "sha", head.sha, "error", err)
		return false, refused(err)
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

func refused(err error) bool {
	return errors.Is(err, bus.ErrTooLarge)
}

func githubCheckRunObservation(run *github.CheckRun, owner, repo, number string) (contracts.CIObservation, bool) {
	return contracts.NormalizeCIObservation(contracts.CIObservation{
		Owner: owner, Repo: repo, Number: number, SHA: run.GetHeadSHA(), AppID: restGitHubID(run.App.GetID()),
		Status: run.GetStatus(), Conclusion: run.GetConclusion(), CheckName: run.GetName(),
		CheckRunID: uint64(run.GetID()), URL: run.GetHTMLURL(),
		ObservedAt: restGitHubTime(cmp.Or(run.CompletedAt, run.StartedAt)),
		StartedAt:  restGitHubTime(run.StartedAt),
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
