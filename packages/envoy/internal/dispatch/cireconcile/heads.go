package cireconcile

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/githubreads"
)

// maxPages bounds one listing's pages, so a read can never go on for ever: an answer GitHub keeps
// reporting full past this many pages is read as a failed listing. A hundred pages is ten thousand
// objects of one listing, far past any head's check runs.
const maxPages = 100

// Writer is the CI record store a read writes through: the listener's bucket bound by
// cistore.OpenWriter, which creates nothing. It is an interface rather than the writer itself so
// that a caller may put its own writer in the read's way, as every other collaborator of a
// Reconciler is its caller's to choose; *cistore.Writer satisfies it. Its three record calls
// answer whether what they wrote changed the head's record, which is how a pass knows a record to
// count, and RecordRuns writes every check run of one head in one compare-and-swap (recordRuns).
// ReadHead is what the pass asks before it reads a head and after, and CarriesHead answers that
// read's Carriage alone; ReadMarks is what the pass asks as it begins, to tell the listener it runs
// beside (Pass). VerifyRequests, MarkVerified and DoneVerifying answer a listener holding a
// settlement until a GitHub read. RetireVerify stops an obsolete request's episode without
// answering it, and ClearVerifyStop restores a stopped head proved current after a whole read.
// ReadRequests and DoneReading answer a listener holding a head on a run whose end may be lost
// or a workflow run waiting for approval (Reconciler.Verify). Asks, EvidenceSeq, RecordAnswer,
// RecordPartialAnswer, RecordUnreadable and DoneAsking are its answer to a read request of the
// contract, for a head of any age (Reconciler.ask): the head's evidence record is written by the
// read answer alone, at the boundary EvidenceSeq read before the read of GitHub began.
type Writer interface {
	RecordRuns(context.Context, []contracts.CIObservation) (bool, error)
	RecordSuite(context.Context, contracts.CIObservation) (bool, error)
	RecordStatus(context.Context, contracts.StatusObservation) (bool, error)
	CarriesHead(owner, repo, number, sha string) (cistore.Carriage, error)
	ReadHead(owner, repo, number, sha string) (cistore.HeadRecord, error)
	ReadMarks(ctx context.Context, now, since time.Time, cursor cistore.MarksCursor) (cistore.Marks, error)
	VerifyRequests(context.Context) ([]contracts.CIVerifyRequest, error)
	MarkVerified(context.Context, contracts.CIHead, uint64, int64) (bool, error)
	DoneVerifying(context.Context, contracts.CIHead, uint64) error
	RetireVerify(context.Context, contracts.CIVerifyRequest) (cistore.Retirement, uint64, error)
	ClearVerifyStop(context.Context, contracts.CIHead, cistore.VerifyStop, int64) (bool, error)
	ReadRequests(context.Context) ([]contracts.CIReadRequest, error)
	DoneReading(context.Context, contracts.CIHead, uint64) error
	Asks(context.Context) ([]askedRead, error)
	EvidenceSeq(context.Context, cievidence.Head) (uint64, error)
	RecordAnswer(context.Context, cievidence.ReadAnswer) (uint64, bool, error)
	RecordPartialAnswer(context.Context, cievidence.ReadAnswer, string) (uint64, error)
	RecordUnreadable(context.Context, cievidence.Head, uint64, string) (uint64, error)
	DoneAsking(context.Context, cievidence.Head, uint64) error
}

// These boundary helpers keep cistore's package import in heads.go beside Writer,
// so pass.go and verify.go stay inside the boundary linter's allow list without widening it.
type headCarriage = cistore.Carriage
type headRecord = cistore.HeadRecord
type bucketMarks = cistore.Marks

func retirementEndsEpisode(outcome cistore.Retirement) bool {
	return outcome == cistore.RetirementStopped || outcome == cistore.RetirementEnded
}

func streamChanged(err error) bool {
	return cistore.IsStreamChanged(err)
}

// coverageGate is a Writer that sends a write of a head, or a delete of a request, only where its
// repository is not covered at that moment, and refuses it with ErrCovered otherwise (gated). Its
// listings of the verify and read requests leave out each request of a covered repository, so the
// verify loop answers and deletes none of them; its other reads (CarriesHead, ReadMarks) are the
// writer's own. It is here, beside Writer, for the same reason as the helpers above.
type coverageGate struct {
	Writer
	covers func(owner, repo string) bool
}

// refuse is ErrCovered for the head owner/repo#number, or nil where the processor does not cover
// owner/repo.
func (g coverageGate) refuse(owner, repo, number string) error {
	if !g.covers(owner, repo) {
		return nil
	}
	return fmt.Errorf("%s/%s#%s: %w", owner, repo, number, ErrCovered)
}

func (g coverageGate) RecordRuns(ctx context.Context, observations []contracts.CIObservation) (bool, error) {
	for _, observation := range observations {
		if err := g.refuse(observation.Owner, observation.Repo, observation.Number); err != nil {
			return false, err
		}
	}
	return g.Writer.RecordRuns(ctx, observations)
}

func (g coverageGate) RecordSuite(ctx context.Context, observation contracts.CIObservation) (bool, error) {
	if err := g.refuse(observation.Owner, observation.Repo, observation.Number); err != nil {
		return false, err
	}
	return g.Writer.RecordSuite(ctx, observation)
}

func (g coverageGate) RecordStatus(ctx context.Context, observation contracts.StatusObservation) (bool, error) {
	if err := g.refuse(observation.Owner, observation.Repo, observation.Number); err != nil {
		return false, err
	}
	return g.Writer.RecordStatus(ctx, observation)
}

func (g coverageGate) MarkVerified(ctx context.Context, head contracts.CIHead, revision uint64, stream int64) (bool, error) {
	if err := g.refuse(head.Owner, head.Repo, head.Number); err != nil {
		return false, err
	}
	return g.Writer.MarkVerified(ctx, head, revision, stream)
}

func (g coverageGate) DoneVerifying(ctx context.Context, head contracts.CIHead, revision uint64) error {
	if err := g.refuse(head.Owner, head.Repo, head.Number); err != nil {
		return err
	}
	return g.Writer.DoneVerifying(ctx, head, revision)
}

func (g coverageGate) RetireVerify(ctx context.Context, request contracts.CIVerifyRequest) (cistore.Retirement, uint64, error) {
	if err := g.refuse(request.Head.Owner, request.Head.Repo, request.Head.Number); err != nil {
		return cistore.RetirementRefused, 0, err
	}
	return g.Writer.RetireVerify(ctx, request)
}

func (g coverageGate) ClearVerifyStop(ctx context.Context, head contracts.CIHead, stop cistore.VerifyStop, stream int64) (bool, error) {
	if err := g.refuse(head.Owner, head.Repo, head.Number); err != nil {
		return false, err
	}
	return g.Writer.ClearVerifyStop(ctx, head, stop, stream)
}

func (g coverageGate) DoneReading(ctx context.Context, head contracts.CIHead, revision uint64) error {
	if err := g.refuse(head.Owner, head.Repo, head.Number); err != nil {
		return err
	}
	return g.Writer.DoneReading(ctx, head, revision)
}

func (g coverageGate) VerifyRequests(ctx context.Context) ([]contracts.CIVerifyRequest, error) {
	listed, err := g.Writer.VerifyRequests(ctx)
	if err != nil {
		return nil, err
	}
	var uncovered []contracts.CIVerifyRequest
	for _, request := range listed {
		if !g.covers(request.Head.Owner, request.Head.Repo) {
			uncovered = append(uncovered, request)
		}
	}
	return uncovered, nil
}

func (g coverageGate) ReadRequests(ctx context.Context) ([]contracts.CIReadRequest, error) {
	listed, err := g.Writer.ReadRequests(ctx)
	if err != nil {
		return nil, err
	}
	var uncovered []contracts.CIReadRequest
	for _, request := range listed {
		if !g.covers(request.Head.Owner, request.Head.Repo) {
			uncovered = append(uncovered, request)
		}
	}
	return uncovered, nil
}

// askedRead is a read request of the contract (cievidence.ReadRequest, at cievidence.AskKey) as the
// CI store lists it, with the revision it holds it at, which its answer deletes it at
// (Writer.DoneAsking).
type askedRead = cistore.AskedRead

// object is one GitHub check run, check suite or commit status as its listing answers it, the
// shape contracts.GithubCIObservation or contracts.GithubStatusObservation maps.
type object = map[string]any

// pullHead is one pull request's head, as a read takes it: the installation token and the shared
// scope its reads are budgeted under, the owner and name GitHub itself gives the repository, and
// the pull request's number and head commit. reads is what the token holds of the two reads a
// whole read is gated on: the read takes the head's commit statuses where it holds Commit
// statuses, and its workflow runs where it holds Actions.
type pullHead struct {
	token  string
	scope  string
	owner  string
	repo   string
	number string
	sha    string
	reads  githubapp.TokenReads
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

// errTooManyPages ends a listing GitHub keeps reporting full (maxPages).
var errTooManyPages = fmt.Errorf("the listing did not end within %d pages", maxPages)

// readList reads one listing of a head whole: page 1, and while the last page read came back full,
// the page after it. It stops at the first page that is not full. Every read is unconditional: a
// head is read when an event or a listener says its record may be behind GitHub, which is the one
// thing an ETag kept from an earlier read could not say. It counts each request among the REST
// reads of c, which the pace is left between.
func readList(ctx context.Context, r *Reconciler, c *counts, read func(ctx context.Context, page int) (githubapp.ObjectPage, error)) ([]object, error) {
	var items []object
	for number := 1; number <= maxPages; number++ {
		r.pace(ctx, c)
		c.restRequests++
		answer, err := read(ctx, number)
		if err != nil {
			return nil, err
		}
		items = append(items, answer.Objects...)
		if !answer.Full {
			return items, nil
		}
	}
	return nil, errTooManyPages
}

// headAnswer is what GitHub answered for one head read whole: its check runs and check suites,
// its commit statuses where the read took them and GitHub answered them, and its workflow runs
// where the read took them and GitHub answered them, which give each run's suite its event
// (suiteEvents). statusesUnread and workflowRunsUnread are why the answer holds no statuses list
// and no workflow runs, "" where the read listed them: the token holding no Commit statuses or no
// Actions, or the listing's failure.
type headAnswer struct {
	runs, suites, statuses, workflowRuns []object
	statusesUnread, workflowRunsUnread   string
}

// unread names, with why, each of the statuses list and the workflow runs the answer holds none
// of, "" where it holds both: such a read is not whole, so the contract's read answer of it is not
// complete (Reconciler.ask).
func (a headAnswer) unread() string {
	var unread []string
	if a.statusesUnread != "" {
		unread = append(unread, "the head's statuses list was not read: "+a.statusesUnread)
	}
	if a.workflowRunsUnread != "" {
		unread = append(unread, "the head's workflow runs were not read: "+a.workflowRunsUnread)
	}
	return strings.Join(unread, "; ")
}

// readWhole reads head from GitHub whole -- every page of its check runs and its check suites,
// of its commit statuses where its token holds Commit statuses (the statuses list, every status of
// each context, githubapp.Client.CommitStatuses) and of its workflow runs where its token holds
// Actions (githubapp.Client.CommitWorkflowRuns) -- and answers what GitHub said. GitHub refuses
// either list to a token without its permission at every read, so the read asks for neither
// there, and a head read without Actions has no event on its runs. A head GitHub answers no check
// run for has no run whose suite's event a workflow run could give, so the read asks for no
// workflow run there either, and a head with no CI costs a pass no workflow-run request. A failure
// of the check listings is the read's; a status listing GitHub refuses costs the head its statuses
// alone, named at WARN (Reconciler.statusesUnread), since a commit status takes no part in whether
// a head is ready to settle, and a workflow-run listing that fails costs its runs their suites'
// events alone, named at WARN, since an event is no part of a run's result. The answer keeps why
// it holds no statuses list or no workflow runs (headAnswer.unread). A rate limit or the caller's
// end is answered as the failure it is, for the caller to read (stopAt, ctx.Err).
func (r *Reconciler) readWhole(ctx context.Context, head pullHead, c *counts) (headAnswer, error) {
	var answer headAnswer
	var err error
	answer.runs, err = readList(ctx, r, c, func(ctx context.Context, page int) (githubapp.ObjectPage, error) {
		return r.GitHub.CommitCheckRuns(ctx, head.token, head.owner, head.repo, head.sha, page, "")
	})
	if err != nil {
		return headAnswer{}, err
	}
	answer.suites, err = readList(ctx, r, c, func(ctx context.Context, page int) (githubapp.ObjectPage, error) {
		return r.GitHub.CommitCheckSuites(ctx, head.token, head.owner, head.repo, head.sha, page, "")
	})
	if err != nil {
		return headAnswer{}, err
	}
	if head.reads.Statuses {
		answer.statuses, err = readList(ctx, r, c, func(ctx context.Context, page int) (githubapp.ObjectPage, error) {
			return r.GitHub.CommitStatuses(ctx, head.token, head.owner, head.repo, head.sha, page, "")
		})
		if err != nil {
			if r.stopAt(err, head.scope) != nil || ctx.Err() != nil {
				return headAnswer{}, err
			}
			r.statusesUnread(ctx, head, err)
			answer.statuses, answer.statusesUnread = nil, err.Error()
		}
	} else {
		answer.statusesUnread = "the App holds no Commit statuses read on " + head.repository()
	}
	if !head.reads.Actions {
		answer.workflowRunsUnread = "the App holds no Actions read on " + head.repository()
		return answer, nil
	}
	if len(answer.runs) == 0 {
		return answer, nil
	}
	answer.workflowRuns, err = readList(ctx, r, c, func(ctx context.Context, page int) (githubapp.ObjectPage, error) {
		return r.GitHub.CommitWorkflowRuns(ctx, head.token, head.owner, head.repo, head.sha, page, "")
	})
	if err != nil {
		if r.stopAt(err, head.scope) != nil || ctx.Err() != nil {
			return headAnswer{}, err
		}
		r.Logger.Warn("ci reconcile read no workflow run of a head",
			"repository", head.repository(), "pr", head.number, "sha", head.sha, "error", err)
		answer.workflowRuns, answer.workflowRunsUnread = nil, err.Error()
	}
	return answer, nil
}

// suiteEvents is the event of each check suite a workflow run of the answer names, by the suite's
// id as contracts.CIObservation.CheckSuiteID spells it, as a workflow_run delivery gives it
// (contracts.GithubWorkflowRunSuiteEvent).
func (a headAnswer) suiteEvents() map[string]string {
	events := make(map[string]string, len(a.workflowRuns))
	for _, run := range a.workflowRuns {
		if _, _, _, suite, event, _, ok := contracts.GithubWorkflowRunSuiteEvent(object{"workflow_run": run}); ok {
			events[suite] = event
		}
	}
	return events
}

// statusesUnread names at WARN a head whose commit statuses a read took none of, with cause, the
// error of the REST read of the listing. packages/envoy/cmd/dispatch/README.md ("CI reconcile")
// gives operators the line with these four fields; slog writes cause as its Error() text. It
// notes the failed read on the attempt ctx carries (githubreads): the statuses of a head whose
// token holds Commit statuses are part of the read the deployment configured, and the read gave
// them up.
func (r *Reconciler) statusesUnread(ctx context.Context, head pullHead, cause error) {
	r.Logger.Warn("ci reconcile read no commit status of a head",
		"repository", head.repository(), "pr", head.number, "sha", head.sha, "error", cause)
	githubreads.NoteFailuref(ctx, "ci reconcile read no commit status of %s#%s at %s: %w", head.repository(), head.number, head.sha, cause)
}

// record writes every observation the rules say to record from what GitHub answered for a head,
// under the pull request's number and the owner and name GitHub itself gave. changedRecord
// answers whether any of those writes changed this head's record, which is the one record of the
// head (cistore.Key) and so is what a pass counts once; a read of what the listener already holds
// changes none. ok is false when a write failed and a later read might make it land, which is
// every failure but a refusal (refused).
//
// A head whose runs did not land is written nothing more: a completed suite or a status written
// after it would re-arm a record that lacks the runs GitHub holds, and the listener would settle
// the head on what the record held before.
func (r *Reconciler) record(ctx context.Context, writer Writer, head pullHead, answer headAnswer) (changedRecord, ok bool) {
	changedRuns, runsOK := r.recordRuns(ctx, writer, head, r.runObservations(head, answer))
	if !runsOK {
		return changedRuns, false
	}
	changedSuites, suitesOK := r.recordSuites(ctx, writer, head, answer.suites)
	changedStatuses, statusesOK := r.recordStatuses(ctx, writer, head, statusObservations(head, answer.statuses))
	return changedRuns || changedSuites || changedStatuses, suitesOK && statusesOK
}

// runObservations maps every check run GitHub answered for head (contracts.GithubCIObservation),
// each with its suite's event where a workflow run of the answer names the suite (suiteEvents), and
// leaves out the verdict checks the App rule refuses (recordVerdict).
func (r *Reconciler) runObservations(head pullHead, answer headAnswer) []contracts.CIObservation {
	events := answer.suiteEvents()
	runs := make([]contracts.CIObservation, 0, len(answer.runs))
	for _, raw := range answer.runs {
		observation, mapped := contracts.GithubCIObservation("check_run", raw, head.owner, head.repo, head.number)
		if !mapped || !r.recordVerdict(observation, head) {
			continue
		}
		if event, ok := events[observation.CheckSuiteID]; ok {
			observation.WorkflowEvent = event
		}
		runs = append(runs, observation)
	}
	return runs
}

// statusObservations maps every commit status GitHub answered for head
// (contracts.GithubStatusObservation), in any state.
func statusObservations(head pullHead, items []object) []contracts.StatusObservation {
	statuses := make([]contracts.StatusObservation, 0, len(items))
	for _, raw := range items {
		if observation, mapped := contracts.GithubStatusObservation(raw, head.owner, head.repo, head.number, head.sha); mapped {
			statuses = append(statuses, observation)
		}
	}
	return statuses
}

// recordStatuses writes each commit status GitHub answered, in any state: the store keeps every
// state in the head's evidence record, and a pull request's record keeps each context's newest
// terminal status in its statuses (contracts.TerminalStatusState, the rule of statuses alone), so a
// context that stays pending holds no head back. A status named legion-verdict is an ordinary
// status, not a verdict check run. The store reports refused statuses as no change and no error,
// so a write error here is one a later read can retry.
func (r *Reconciler) recordStatuses(ctx context.Context, writer Writer, head pullHead, statuses []contracts.StatusObservation) (changedRecord, ok bool) {
	ok = true
	for _, observation := range statuses {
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
// record (cistore.Writer.RecordRuns).
//
// A run GitHub has not finished is recorded, as the webhook that announced it would have recorded
// it. A read that wrote only a head's finished runs, after the listener had missed the webhooks of
// the others, would leave a record of finished checks alone, and the listener would settle a head
// whose CI GitHub is still running: a settlement that claims the head done. The record's own
// ordering keeps such a write from taking a head back from what it holds: a queued or running run
// never replaces the same run finished, nor a newer run of its name (cistore's applyCheckRun), so a
// read re-arms a settled head only for a run GitHub holds unfinished as the newest of its name.
//
// The runs are one write, so they land together or not at all: a write that fails never leaves
// the record holding some of the head's runs without the rest -- a passed run without the failed
// one beside it, or the finished runs without the unfinished ones -- which the listener would
// settle as a head greener, or further along, than GitHub holds it. A write past the record's
// bound is refused whole, and cistore writes the record marked Overflowed, so the head never
// settles (refused).
func (r *Reconciler) recordRuns(ctx context.Context, writer Writer, head pullHead, runs []contracts.CIObservation) (changedRecord, ok bool) {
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

// readAnswer is what GitHub answered for head, read whole, as the contract's read answer of it
// (cistore.ReadAnswerOf): every check run the App rule records (runObservations) and every commit
// status in any state, with where the read stands, read. Its suites are no part of it: the record
// a read answer writes keeps check runs and statuses alone.
func (r *Reconciler) readAnswer(head pullHead, answer headAnswer, read cievidence.ReadPoint) cievidence.ReadAnswer {
	return cistore.ReadAnswerOf(cievidence.Head{Owner: head.owner, Repo: head.repo, SHA: head.sha}, read,
		r.runObservations(head, answer), statusObservations(head, answer.statuses))
}

// recordSuites writes completed suites whose App can hold a head. An unfinished suite already
// holds the head (suiteHolds). Suites of other Apps add no CI result, and recording one on
// completion would re-arm a settled head. Check runs themselves still come from every App.
func (r *Reconciler) recordSuites(ctx context.Context, writer Writer, head pullHead, items []object) (changedRecord, ok bool) {
	ok = true
	for _, raw := range items {
		observation, mapped := contracts.GithubCIObservation("check_suite", raw, head.owner, head.repo, head.number)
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
// a write of a head's check runs, or of a check suite, that would take the record or its settlement
// past its bound with bus.ErrTooLarge and writes the record marked Overflowed, so the head never
// settles on the checks it could not hold and the listener's own writes leave it exactly there. A
// commit status never meets this: cistore answers a status its bounds refuse with no change and
// no error, and records nothing of it.
func refused(err error) bool {
	return errors.Is(err, bus.ErrTooLarge)
}
