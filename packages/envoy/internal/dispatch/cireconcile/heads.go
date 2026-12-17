package cireconcile

import (
	"cmp"
	"context"
	"errors"
	"fmt"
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

// Writer is the CI record store a read writes through: the listener's bucket bound by
// cistore.OpenWriter, which creates nothing. It is an interface rather than the writer itself so
// that a caller may put its own writer in the read's way, as every other collaborator of a
// Reconciler is its caller's to choose; *cistore.Writer satisfies it. Its record calls answer
// whether what they wrote changed the head's record, which is how a pass knows a record to count;
// RecordRuns writes every check run of one head in one compare-and-swap (recordRuns),
// RecordSuiteEvents the workflow events of the head's check suites in one before it
// (recordSuiteEvents), RecordStatusRead a whole read of the head's commit statuses in one, and
// RecordStatusesUnread, or RecordStatusesUnasked for a read that saw no status fail, a read that
// did not take them whole (recordStatusRead, recordStatusesUnread).
// CarriesHead is what the pass asks before it reads a head and after, and what checkExpired asks
// of a stamped head: whether the head's records carry it on by itself, read under every case
// spelling of the repository's name within one RecordWait. Its answer is the effective one
// (cistore's Writer.CarriesHead), which can leave uncarried a head one record carries, and names
// the stop of a stopped record under the asked key. ReadHead reads the record under the one key the
// read's writes go to, before them and after them, for the repair log (noteRepair) and for the
// suites whose workflow event the record holds (readSuiteEvents), and the start read's records
// (readStart), each judged alone (cistore's HeadRecord). StatusMarks reads, as a whole read begins,
// the count of reads that marked the statuses of the head's record unread under every spelling of
// the repository's name, which orders that read's status write (readWhole). ReadMarks is what the pass
// asks as it begins, to tell the listener it runs beside (Pass). HasRecord is whether the bucket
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
	RecordSuiteEvents(context.Context, []contracts.SuiteEventObservation) (bool, error)
	RecordStatusRead(context.Context, contracts.CIHead, []contracts.StatusObservation, uint64) (bool, error)
	RecordStatusesUnread(context.Context, contracts.CIHead) (bool, error)
	RecordStatusesUnasked(context.Context, contracts.CIHead) (bool, error)
	StatusMarks(owner, repo, number, sha string) (cistore.StatusMarks, error)
	CarriesHead(owner, repo, number, sha string) (cistore.Carriage, error)
	ReadHead(owner, repo, number, sha string) (cistore.HeadRecord, error)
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

// paced is what a listing of a head runs before each of its requests: the pace left between two
// requests, and the request counted among the REST reads of c. Every read is unconditional: a head
// is read when an event or a listener says its record may be behind GitHub, which is the one thing
// an ETag kept from an earlier read could not say.
func (r *Reconciler) paced(ctx context.Context, c *counts) func() {
	return func() {
		r.pace(ctx, c)
		c.restRequests++
	}
}

// headAnswer is what GitHub answered for one head read whole: its check runs and check suites,
// the newest commit status of each context where the read took them and GitHub answered them
// whole (newestStatuses), the count of reads that had marked the statuses of each record of the
// head unread, under every spelling of the repository's name, as the read began, before it took
// any check evidence (statusMarks, cistore's Writer.StatusMarks), whether the read asked for a
// status listing it did not take whole (statusesUnread), the workflow runs that name the events of
// the GitHub Actions suites whose event the head's record lacked, and each Actions suite whose
// event, as the record or that listing gives it, GitHub does not count for the pull request
// (readSuiteEvents).
type headAnswer struct {
	runs           []github.CheckRun
	suites         []github.CheckSuite
	statuses       []contracts.StatusObservation
	statusMarks    cistore.StatusMarks
	statusesUnread bool
	workflowRuns   []githubapp.HeadWorkflowRun
	uncounted      map[string]bool
}

// readWhole reads head from GitHub whole -- every page of its check runs and its check suites,
// and of its commit statuses where its token holds Commit statuses -- and answers what GitHub
// said. Before it reads any of them it takes the count of reads that marked the statuses of the
// head's records unread under every spelling of the repository's name (statusMarks), since the
// spelling the read's writes go to is its caller's to choose: a pass writes under the spelling
// GitHub's suites give, and the verify loop under the one its request names. The write takes the
// count of the record it writes (recordStatusRead), so a read that marks that record after this
// one began, on a check run or a status this one may not see, keeps this one from leaving the
// statuses read.
//
// A failure of the check listings is the read's. So is a check run that names no head commit,
// which the read could not record at its head; that run may be one of a name a commit status would
// otherwise prove, so the read first marks the head's statuses unread (statusesWithdrawn). A status
// listing GitHub refuses, or one holding a status the read cannot keep (newestStatuses), costs the
// head its statuses alone, named at WARN (statusesUnread) and answered as unread, since a commit
// status takes no part in whether a head is ready to settle; so do records writer holds that the
// read cannot read as it begins, which leave it no count to order its write by. A rate limit or the
// caller's end is answered as the failure it is, for the caller to read (stopAt, ctx.Err). The read
// is whole once readSuiteEvents has read the suites' events too, under the key the caller writes
// the head's record at.
func (r *Reconciler) readWhole(ctx context.Context, writer Writer, head pullHead, c *counts) (headAnswer, error) {
	var answer headAnswer
	ordered := false
	if head.statuses {
		var err error
		if answer.statusMarks, err = writer.StatusMarks(head.owner, head.repo, head.number, head.sha); err != nil {
			r.Logger.Warn("ci reconcile read no commit status of a head whose records it could not read",
				"repository", head.repository(), "pr", head.number, "sha", head.sha, "error", err)
		} else {
			ordered = true
		}
	}
	before := r.paced(ctx, c)
	var err error
	answer.runs, err = r.GitHub.CommitCheckRuns(ctx, head.token, head.owner, head.repo, head.sha, maxPages, before)
	if err != nil {
		return headAnswer{}, err
	}
	for i := range answer.runs {
		if answer.runs[i].GetHeadSHA() == "" {
			r.statusesWithdrawn(ctx, writer, head, c)
			return headAnswer{}, fmt.Errorf("the check runs of %s at %s: run %d is missing head_sha", head.repository(), head.sha, answer.runs[i].GetID())
		}
	}
	answer.suites, err = r.GitHub.CommitCheckSuites(ctx, head.token, head.owner, head.repo, head.sha, maxPages, before)
	if err != nil {
		return headAnswer{}, err
	}
	if !head.statuses {
		return answer, nil
	}
	if !ordered {
		answer.statusesUnread = true
		return answer, nil
	}
	listed, err := r.GitHub.CommitStatusList(ctx, head.token, head.owner, head.repo, head.sha, maxPages, before)
	if err != nil {
		if r.stopAt(err, head.scope) != nil || ctx.Err() != nil {
			return headAnswer{}, err
		}
	} else {
		answer.statuses, err = newestStatuses(head, listed)
	}
	if err != nil {
		r.statusesUnread(ctx, head, err)
		answer.statuses, answer.statusesUnread = nil, true
	}
	return answer, nil
}

// statusesWithdrawn marks the head's commit statuses unread for a read that could not take its
// check runs whole (cistore's Writer.RecordStatusesUnread), whatever its token holds: the record
// may hold no status yet while an older read is about to write one, so the mark is written even
// there, and moves the record's count, which that older read began before. It goes under the
// spelling GitHub gives the repository, where a webhook keeps the head's record and a pass's later
// whole read writes and so clears it; the read has not learned that spelling yet, so it lists the
// head's check suites, as a whole read does. Where that listing fails, or names no repository, the
// mark goes under the spelling the read asked by, named at WARN: the reader of the head's records
// folds every spelling in, so no kept status decides. Where that spelling differs from GitHub's,
// the mark there lasts until that record expires or a whole read that writes that key, as a read
// the verify loop's request names it by does, clears it. A write that does not land is named at
// WARN; the read fails either way, and the head is read again.
func (r *Reconciler) statusesWithdrawn(ctx context.Context, writer Writer, head pullHead, c *counts) {
	owner, repo := head.owner, head.repo
	suites, err := r.GitHub.CommitCheckSuites(ctx, head.token, head.owner, head.repo, head.sha, maxPages, r.paced(ctx, c))
	if named, name, ok := suitesRepository(suites); err == nil && ok {
		owner, repo = named, name
	} else {
		r.Logger.Warn("ci reconcile marks a head's commit statuses unread under the spelling it read the head by: no check suite named GitHub's",
			"repository", head.repository(), "pr", head.number, "sha", head.sha, "error", err)
	}
	if _, err := writer.RecordStatusesUnread(ctx, contracts.CIHead{Owner: owner, Repo: repo, Number: head.number, SHA: head.sha}); err != nil {
		r.Logger.Warn("ci reconcile did not mark unread the commit statuses of a head whose check runs it could not take whole",
			"repository", owner+"/"+repo, "pr", head.number, "sha", head.sha, "error", err)
	}
}

// readSuiteEvents lists every page of the workflow runs at head (githubapp.Client.HeadWorkflowRuns)
// where the check suites GitHub answered for it hold a GitHub Actions suite
// (contracts.GithubActionsAppID), in any status, whose workflow event held does not hold
// (cistore's HeadRecord.SuiteEvent); held is the head's record under the key the read's writes go
// to, and one a failed read left empty holds no event. A check run and a check suite name no
// event: this listing is where GitHub pairs a suite with the event that started its workflow run.
// A head whose record holds every such event costs no request. answer keeps the listed runs of
// those suites, whose events record writes before the head's runs, and each Actions suite whose
// event, the record's or the listing's, GitHub does not count, which holds no verify answer
// (judgeSuites).
//
// Each such suite whose event the listing does not give either is named once for the head at INFO:
// it counts, as a suite of a counted event does, since an unknown event is not known to be one
// GitHub leaves out of the pull request's checks. A listing GitHub refuses costs the head those
// events alone, named at WARN and noted as a failed read on the attempt ctx carries (githubreads),
// as a refused status listing is (statusesUnread). A rate limit or the caller's end is answered as
// the failure it is, for the caller to read (stopAt, ctx.Err), and is the only error it answers.
func (r *Reconciler) readSuiteEvents(ctx context.Context, head pullHead, held headRecord, answer *headAnswer, c *counts) error {
	// unlearned is each suite whose event is asked for, true until the listing gives its event.
	unlearned := map[string]bool{}
	for i := range answer.suites {
		suite, mapped := githubCheckSuiteObservation(&answer.suites[i], head.owner, head.repo, head.number)
		if !mapped || suite.AppID != contracts.GithubActionsAppID {
			continue
		}
		event, known := held.SuiteEvent(suite.SuiteID)
		switch {
		case !known:
			unlearned[suite.SuiteID] = true
		case !contracts.CountedWorkflowEvent(event):
			markUncounted(answer, suite.SuiteID)
		}
	}
	if len(unlearned) == 0 {
		return nil
	}
	runs, err := r.GitHub.HeadWorkflowRuns(ctx, head.token, head.owner, head.repo, head.sha, maxPages, r.paced(ctx, c))
	if err != nil {
		if r.stopAt(err, head.scope) != nil || ctx.Err() != nil {
			return err
		}
		r.Logger.Warn("ci reconcile read no workflow event of a head's check suites",
			"repository", head.repository(), "pr", head.number, "sha", head.sha, "error", err)
		githubreads.NoteFailuref(ctx, "ci reconcile read no workflow event of %s#%s at %s: %w", head.repository(), head.number, head.sha, err)
	}
	for _, run := range runs {
		suite := strconv.FormatInt(run.CheckSuiteID, 10)
		if _, asked := unlearned[suite]; asked && run.Event != "" {
			answer.workflowRuns = append(answer.workflowRuns, run)
			unlearned[suite] = false
			if !contracts.CountedWorkflowEvent(run.Event) {
				markUncounted(answer, suite)
			}
		}
	}
	var suites []string
	for suite, left := range unlearned {
		if left {
			suites = append(suites, suite)
		}
	}
	if len(suites) > 0 {
		slices.Sort(suites)
		r.Logger.Info("ci reconcile counts check suites whose workflow event it could not learn",
			"repository", head.repository(), "pr", head.number, "sha", head.sha, "suites", strings.Join(suites, ","))
	}
	return nil
}

// markUncounted notes suite in answer as an Actions suite whose event GitHub does not count.
func markUncounted(answer *headAnswer, suite string) {
	if answer.uncounted == nil {
		answer.uncounted = map[string]bool{}
	}
	answer.uncounted[suite] = true
}

// statusesUnread names at WARN a head whose commit statuses a read took none of, with cause: the
// error of the REST read of the listing, or the status in it the read could not keep
// (newestStatuses). packages/envoy/cmd/dispatch/README.md ("CI reconcile") gives operators the
// line with these four fields; slog writes cause as its Error() text. It notes the failed read on
// the attempt ctx carries (githubreads): the statuses of a head whose token holds Commit statuses
// are part of the read the deployment configured, and the read gave them up.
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
// A head whose suites' events or runs did not land is written no check suite and no status: a run
// written after its suite's event failed could stand as its check's run though GitHub does not
// count it, and a completed suite or a status written after the runs failed would re-arm a record
// that lacks the runs GitHub holds, and the listener would settle the head on what the record held
// before. The statuses of a whole listing are written last, in one write (recordStatusRead), and
// only once the read's suite events, runs and completed suites all landed. A read that took no
// whole listing marks the record's statuses unread before any other write, and one whose whole
// listing is not written, or did not land, marks them unread in its place (recordStatusesUnread),
// so that no failed write leaves a status the record kept from an earlier read standing as its
// context's newest.
func (r *Reconciler) record(ctx context.Context, writer Writer, head pullHead, answer headAnswer) (changedRecord, ok bool) {
	listed := head.statuses && !answer.statusesUnread
	ok = true
	if !listed {
		changedRecord, ok = r.recordStatusesUnread(ctx, writer, head)
	}
	changed, landed := r.recordSuiteEvents(ctx, writer, head, answer.workflowRuns)
	changedRecord = changedRecord || changed
	if landed {
		changed, landed = r.recordRuns(ctx, writer, head, answer.runs)
		changedRecord = changedRecord || changed
	}
	if landed {
		changed, landed = r.recordSuites(ctx, writer, head, answer.suites)
		changedRecord = changedRecord || changed
	}
	if !listed {
		return changedRecord, ok && landed
	}
	if landed {
		changed, landed = r.recordStatusRead(ctx, writer, head, answer.statuses, answer.statusMarks.Of(head.owner, head.repo))
		changedRecord = changedRecord || changed
		if landed {
			return changedRecord, ok
		}
	}
	changed, _ = r.recordStatusesUnread(ctx, writer, head)
	return changedRecord || changed, false
}

// recordStatusRead writes a whole read of head's commit statuses in one write of the head's record
// (cistore.Writer.RecordStatusRead): statuses, the newest of each context GitHub listed, and since,
// the count of reads that had marked the statuses of the record this write goes to unread, under
// head's own spelling, as the read found it when it began (headAnswer.statusMarks), so the
// statuses are left read only where no read marked that record since. The statuses are written as
// head's: a pass lists them under its row's spelling and writes under the one GitHub's suites
// teach it, and both name the same commit. A status of a context a whole listing names in any
// state the record keeps, pending included, is what the context stands at now (newestStatuses),
// and a status named legion-verdict is an ordinary status, not a verdict check run. At the record's
// bounds the store marks the statuses unread rather than refusing the write (refused).
func (r *Reconciler) recordStatusRead(ctx context.Context, writer Writer, head pullHead, statuses []contracts.StatusObservation, since uint64) (changedRecord, ok bool) {
	for i := range statuses {
		statuses[i].Owner, statuses[i].Repo = head.owner, head.repo
	}
	changedRecord, err := writer.RecordStatusRead(ctx, contracts.CIHead{Owner: head.owner, Repo: head.repo, Number: head.number, SHA: head.sha}, statuses, since)
	if err != nil {
		r.Logger.Warn("ci reconcile did not record a read of a head's commit statuses",
			"statuses", len(statuses), "repository", head.repository(), "pr", head.number, "sha", head.sha, "error", err)
		return false, refused(err)
	}
	return changedRecord, true
}

// recordStatusesUnread writes a read of head that did not take its commit statuses whole -- a
// listing it did not take whole, or a write of what it took that did not land -- marking the
// record's statuses unread (cistore.Writer.RecordStatusesUnread). A read whose token holds no
// Commit statuses asks GitHub for none, and marks unread a record that holds statuses from an
// earlier read (cistore.Writer.RecordStatusesUnasked).
func (r *Reconciler) recordStatusesUnread(ctx context.Context, writer Writer, head pullHead) (changedRecord, ok bool) {
	at := contracts.CIHead{Owner: head.owner, Repo: head.repo, Number: head.number, SHA: head.sha}
	var err error
	if head.statuses {
		changedRecord, err = writer.RecordStatusesUnread(ctx, at)
	} else {
		changedRecord, err = writer.RecordStatusesUnasked(ctx, at)
	}
	if err != nil {
		r.Logger.Warn("ci reconcile did not mark a head's commit statuses unread",
			"repository", head.repository(), "pr", head.number, "sha", head.sha, "error", err)
		return false, refused(err)
	}
	return changedRecord, true
}

// recordSuiteEvents writes the workflow event of each suite a listed workflow run names
// (readSuiteEvents) in one write of the head's record (cistore.Writer.RecordSuiteEvents), before
// the head's runs: a run of a suite whose event GitHub does not count, written first, would be its
// check's run until the event's write took it out, and a listener that settled the record between
// the two writes would settle on it. A write past the record's bound is refused, and cistore writes
// the record marked Overflowed (refused).
func (r *Reconciler) recordSuiteEvents(ctx context.Context, writer Writer, head pullHead, runs []githubapp.HeadWorkflowRun) (changedRecord, ok bool) {
	if len(runs) == 0 {
		return false, true
	}
	events := make([]contracts.SuiteEventObservation, len(runs))
	for i, run := range runs {
		events[i] = contracts.SuiteEventObservation{
			Owner: head.owner, Repo: head.repo, Number: head.number, SHA: head.sha,
			SuiteID: strconv.FormatInt(run.CheckSuiteID, 10), Event: run.Event,
		}
	}
	changed, err := writer.RecordSuiteEvents(ctx, events)
	if err != nil {
		r.Logger.Warn("ci reconcile did not record the workflow events of a head's check suites",
			"suites", len(events), "repository", head.repository(),
			"pr", head.number, "sha", head.sha, "error", err)
		return false, refused(err)
	}
	return changed, true
}

// newestStatuses maps each status GitHub listed (githubRepoStatusObservation) and keeps, of each
// context as the record keys it, the one GitHub created last, in the order GitHub listed the kept
// ones. GitHub lists a commit's statuses newest first, so of two created at one moment the one
// listed first is kept: the record takes the later write of two created at one moment (cistore's
// statusMayReplace), so writing both would leave the older. A status the mapping refuses, in a
// state the record does not keep, makes the listing one the read cannot take whole, which it
// answers as an error: it could be its context's newest.
func newestStatuses(head pullHead, listed []github.RepoStatus) ([]contracts.StatusObservation, error) {
	var kept []contracts.StatusObservation
	var created []time.Time
	at := map[string]int{}
	for i := range listed {
		status := &listed[i]
		createdAt := status.GetCreatedAt().Time
		observation, mapped := githubRepoStatusObservation(status, head.owner, head.repo, head.number, head.sha)
		if !mapped {
			return nil, fmt.Errorf("the statuses of %s at %s: status %q in state %q is no status the record keeps",
				head.repository(), head.sha, status.GetContext(), status.GetState())
		}
		i, seen := at[observation.Context]
		if !seen {
			at[observation.Context] = len(kept)
			kept = append(kept, observation)
			created = append(created, createdAt)
			continue
		}
		if createdAt.After(created[i]) {
			kept[i], created[i] = observation, createdAt
		}
	}
	return kept, nil
}

// recordRuns writes every check run GitHub answered, finished or not, in one write of the head's
// record (cistore.Writer.RecordRuns).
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
// settles (refused).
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
// a write of a head's check runs, or of a check suite, that would take the record or its settlement
// past its bound with bus.ErrTooLarge and writes the record marked Overflowed, so the head never
// settles on the checks it could not hold and the listener's own writes leave it exactly there. A
// read of commit statuses never meets this: where its statuses pass the bound cistore records none
// of them and marks the record's statuses unread, and where the record is written Overflowed it
// answers no change and no error, since no reader decides from an Overflowed record.
func refused(err error) bool {
	return errors.Is(err, bus.ErrTooLarge)
}

func githubCheckRunObservation(run *github.CheckRun, owner, repo, number string) (contracts.CIObservation, bool) {
	return contracts.NormalizeCIObservation(contracts.CIObservation{
		Owner: owner, Repo: repo, Number: number, SHA: run.GetHeadSHA(), AppID: restGitHubID(run.App.GetID()),
		Status: run.GetStatus(), Conclusion: run.GetConclusion(), CheckName: run.GetName(),
		CheckRunID: uint64(run.GetID()), SuiteID: restGitHubID(run.GetCheckSuite().GetID()), URL: run.GetHTMLURL(),
		ObservedAt: restGitHubTime(cmp.Or(run.CompletedAt, run.StartedAt)),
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
		CreatorLogin: status.GetCreator().GetLogin(), CreatorID: status.GetCreator().GetID(),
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
