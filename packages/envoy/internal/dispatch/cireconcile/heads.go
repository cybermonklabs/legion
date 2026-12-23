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

// maxPages bounds a head's check or status listing. A next page past it fails the listing.
const maxPages = 100

// maxWorkflowRunPages bounds a head's listing of its workflow runs (readWorkflowRuns): 1,000 runs,
// ten times the runs at the busiest head read on 2026-12-11. A next page past it fails the listing.
const maxWorkflowRunPages = 10

// Writer is the CI record store a read writes through: the listener's bucket bound by
// cistore.OpenWriter, which creates nothing. It is an interface rather than the writer itself so
// that a caller may put its own writer in the read's way, as every other collaborator of a
// Reconciler is its caller's to choose; *cistore.Writer satisfies it. Its record calls answer
// whether what they wrote changed the head's record, which is how a pass knows a record to count;
// RecordWorkflowRuns writes a whole listing of one head's workflow runs in one compare-and-swap
// (recordWorkflowRuns), and RecordHeadRuns the whole listing of its check runs in one, which marks
// the record's runs whole (recordRuns).
// CarriesHead is what the pass asks before it reads a head and after, and what checkExpired asks
// of a stamped head: whether the head's records carry it on by itself, read under every case
// spelling of the repository's name within one RecordWait. Its answer is the effective one
// (cistore's Writer.CarriesHead), which can leave uncarried a head one record carries, and names
// the stop of a stopped record under the asked key. ReadHead reads the record under the one key the
// read's writes go to, before them and after them, for the repair log (noteRepair) and for the
// GitHub Actions suites whose facts the record holds (readWorkflowRuns), and the start read's
// records (readStart), each judged alone (cistore's HeadRecord). ReadHeadFromLeader reads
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

// headRecord, bucketMarks and headCarriage are what the Writer's ReadHead, ReadMarks and
// CarriesHead answer (cistore's HeadRecord, Marks and Carriage), and the two functions below read
// cistore's retirement outcomes and stream refusal. These boundary helpers keep cistore's package
// import in heads.go beside Writer, so pass.go, start.go and verify.go stay inside the boundary
// linter's allow list (packages/envoy/.golangci-boundaries.yml) without widening it.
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

// pullHead is one pull request's head, as a read takes it: the installation token and the shared
// scope its reads are budgeted under, the owner and name GitHub itself gives the repository, and
// the pull request's number and head commit. statuses says the read takes the head's commit
// statuses, which it does where the token holds Commit statuses.
type pullHead struct {
	token    string
	scope    string
	owner    string
	repo     string
	number   string
	sha      string
	statuses bool
}

// key is what the verify loop remembers a head's failures under. It is the head's own identity,
// the same four parts cistore keys its record by.
func (h pullHead) key() string {
	return h.owner + "/" + h.repo + "#" + h.number + "@" + h.sha
}

// repository is the `owner/name` GitHub itself spells this head's repository, which every line
// a read writes about the head names it by.
func (h pullHead) repository() string {
	return h.owner + "/" + h.repo
}

// errTooManyPages is the listing cap that the verify loop handles as a final refusal.
const errTooManyPages = githubapp.PageLimitError(maxPages)

// headAnswer is what GitHub answered for one head read whole: its check runs and check suites,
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

// namesPull reports whether GitHub's answer shows the listener's webhook route of repository
// owner/repo attributing every one of this head's later check deliveries to its pull request
// number: the answer holds a check run or a check suite, and each of them names that pull request.
// Each is read in the listener's order (contracts' GithubCIObservations): the pull requests it
// lists first, and its head branch only where it lists none. A check suite names the pull request
// where it lists a pull request of that number whose base repository is owner/repo, or where it
// lists no pull request and its head branch is refs/pull/<number>/head, a ref only the pull
// request's own base repository holds; a check run names it where it lists such a pull request, or
// where it lists no pull request and its own suite, found by id among the answer's suites, is on
// that ref, whatever that suite lists: the listener reads a run's own pull_requests and then its
// check_suite.head_branch, never its suite's pull requests, and GitHub's listing of check runs
// names a run's suite by its id alone. A suite or run that lists pull requests, none of them this
// one, does not name it, whatever its head branch: the listener records its deliveries under the
// pull requests it lists. That is the listener's attribution rule (contracts' githubCIPullRequests
// and githubCIHeadBranchPullRequest), narrowed to the repository read: on a fork GitHub lists the
// parent repository's pull request on the fork's suites, and no delivery of the parent reaches the
// listener, so only a pull request whose base is the repository the pass read counts. It asks every
// run and suite, not one: a fork's head can hold a suite on refs/pull/<number>/head beside GitHub
// Actions' suite on the fork's branch, which names no pull request, so a rerun there reaches the
// listener attributed to nothing. owner/repo is the name GitHub gives the repository
// (learnGitHubName); a base is compared with it without letter case, and a pull request with no
// base repository URL does not count.
func (a headAnswer) namesPull(owner, repo string, number int) bool {
	branch := "refs/pull/" + strconv.Itoa(number) + "/head"
	// names reports whether a run or a suite that lists pulls, on headBranch, names the pull
	// request, in the listener's order.
	names := func(pulls []*github.PullRequest, headBranch string) bool {
		if len(pulls) > 0 {
			return listsPullOf(pulls, owner, repo, number)
		}
		return headBranch == branch
	}
	// suiteBranch is the head branch of the answer's suite of that id, and "" where the answer
	// holds no suite of that id.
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

// listsPullOf reports whether pulls, the pull requests GitHub listed on a check run or a check
// suite, holds pull request number of repository owner/repo: one of that number whose base
// repository's API URL has a path that ends /repos/<owner>/<repo>, compared without letter case.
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

// empty reports whether GitHub answered no check run, no check suite and no commit status, the
// statuses counted only where the read asked for them: a token that holds no Commit statuses asks
// none (readWhole). A failed status listing is takeUpHead's own condition (statusesUnread), not
// empty's.
func (a headAnswer) empty() bool {
	return len(a.runs) == 0 && len(a.suites) == 0 && len(a.statuses) == 0
}

// pending reports whether a commit status GitHub answered is pending: an end the record does not
// hold, since the record keeps no pending status (recordStatuses), and which no webhook brings,
// since the listener records no status.
func (a headAnswer) pending() bool {
	for i := range a.statuses {
		if a.statuses[i].GetState() == "pending" {
			return true
		}
	}
	return false
}

// readWhole reads head from GitHub whole -- every page of its check runs and its check suites,
// and of its commit statuses where its token holds Commit statuses -- and answers what GitHub
// said. A failure of the check listings is the read's; a status listing GitHub refuses costs the
// head its statuses alone, named at WARN (statusesUnread), since a commit status takes no part in
// whether a head is ready to settle. A rate limit or the caller's end is answered as the failure
// it is, for the caller to read (stopAt, ctx.Err).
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

// statusesUnread names at WARN a head whose commit statuses a read took none of, with cause, the
// error of the REST read of the listing. docs/site/src/content/docs/dispatch/server/ci-reconcile.md
// names the line, which carries these four fields; slog writes cause as its Error() text. It
// notes the failed read on the attempt ctx carries (githubreads): the statuses of a head whose
// token holds Commit statuses are part of the read the deployment configured, and the read gave
// them up.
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
//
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

// record writes every observation the rules say to record from what GitHub answered for a head,
// under the pull request's number and the owner and name GitHub itself gave. changedRecord
// answers whether any of those writes changed this head's record, which is the one record of the
// head (cistore.Key) and so is what a pass counts once; a read of what the listener already holds
// changes none. ok is false when a write failed and a later read might make it land, which is
// every failure but a refusal (refused).
//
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

// recordStatuses writes each commit status GitHub answered whose state the record keeps. A pending
// status maps to no observation (contracts.NormalizeStatusObservation) and is not recorded, so a
// context that stays pending holds no head back. A status named legion-verdict is an
// ordinary status, not a verdict check run. The store reports refused statuses as no
// change and no error, so a write error here is one a later read can retry.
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

// recordRuns writes every check run GitHub answered, finished or not, in one write of the head's
// record, as the whole listing of the head's check runs it is (cistore.Writer.RecordHeadRuns),
// which marks the record's runs whole, also where it holds no run.
//
// A run GitHub has not finished is recorded, as the webhook that announced it would have recorded
// it. A read that wrote only a head's finished runs, after the listener had missed the webhooks of
// the others, would leave a record of finished checks alone, and the listener would settle a head
// whose CI GitHub is still running: a settlement that claims the head done. The record's own
// ordering keeps such a write from taking a head back from what it holds: a queued or running run
// never replaces the same run finished, nor a newer run of its name (cistore's applyCheckRun).
//
// The runs are one write, so they land together or not at all: a write that fails never leaves
// the record holding some of the head's runs without the rest -- a passed run without the failed
// one beside it, or the finished runs without the unfinished ones -- which the listener would
// settle as a head greener, or further along, than GitHub holds it. A write past the record's
// bound is refused whole, and cistore writes the record marked Overflowed, so the head never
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

// recordSuites writes completed suites whose App can hold a head. An unfinished suite already
// holds the head (suiteHolds). Suites of other Apps add no CI result, and recording one on
// completion would re-arm a settled head. Check runs themselves still come from every App.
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

// recordVerdict applies the App rule to check runs, not commit statuses.
// Warn when a verdict run is untrusted or the App is unset.
// The daemon's own legion-verdict run is expected output, so log its exclusion at DEBUG.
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

// refused reports whether a failed write is one every later read would meet again: cistore refuses
// a write of a head's check runs, of its workflow runs or of a check suite, that would take the
// record or its settlement
// past its bound with bus.ErrTooLarge and writes the record marked Overflowed, so the head never
// settles on the checks it could not hold and the listener's own writes leave it exactly there. A
// commit status never meets this: cistore answers a status its bounds refuse with no change and
// no error, and records nothing of it.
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
