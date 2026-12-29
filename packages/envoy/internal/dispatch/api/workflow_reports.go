package api

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/itemblocks"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
	"github.com/sjawhar/envoy/internal/legionclaim"
)

type runReportReturnInput struct {
	Reason string `json:"reason" required:"true"`
}

type runLaunchBindingQuery struct {
	ReportWriteRoute *string `query:"report_write_route" enum:"reports"`
}

type runLaunchRetirementQuery struct {
	Cancel          bool   `query:"cancel"`
	Downgrade       bool   `query:"downgrade"`
	ObsoleteReceipt string `query:"obsolete_receipt"`
	Result          string `query:"result" enum:"checkout_mismatch"`
}

type runReportRecovery struct {
	Receipt string          `json:"receipt"`
	Answer  *report.Receipt `json:"answer,omitempty"`
}

type runReportTarget struct {
	issue, run, receipt string
}

func runReportTargetOf(r *http.Request) (runReportTarget, error) {
	id, err := runReportUUID("run", r.PathValue("run"))
	if err != nil {
		return runReportTarget{}, err
	}
	target := runReportTarget{issue: r.PathValue("key"), run: id}
	if receipt := r.PathValue("receipt"); receipt != "" {
		target.receipt, err = runReportUUID("receipt", receipt)
	}
	return target, err
}

func runReportUUID(name, value string) (string, error) {
	id, err := uuid.Parse(value)
	if err != nil || id == uuid.Nil {
		return "", errorf(apicode.RunReportInput, "%s must be a nonzero UUID", name)
	}
	return id.String(), nil
}

func runReportLaunchNumber(r *http.Request) (int64, error) {
	number, err := strconv.ParseInt(r.PathValue("number"), 10, 64)
	if err != nil || number < 1 {
		return 0, errorf(apicode.RunReportInput, "launch number must be a positive integer")
	}
	return number, nil
}

const (
	reportSessionRefusal = "the report requires the launch's exact worker session, proven by its credential, or forwarding by the issue's own proven daemon"
	reportDaemonRefusal  = "only the issue's own proven daemon can change its launch or a receipt's disposition"
)

var (
	errReportSession    = errorf(apicode.RunReportForbidden, reportSessionRefusal)
	errReportDaemon     = errorf(apicode.RunReportForbidden, reportDaemonRefusal)
	errReportMissing    = errorf(apicode.RunReportMissing, "this issue and run hold no matching launch or report receipt")
	errReportStale      = errorf(apicode.RunReportConflict, "the run or launch is not current")
	errReportHeld       = errorf(apicode.RunReportConflict, "the run already holds a report that has not been returned")
	errReportWriteRoute = errorf(apicode.RunReportConflict, "the launch was not bound for durable report submission")
)

func (writer issueWriter) provesReportSession() bool {
	return writer.credential != nil && !writer.credential.Delegated && writer.caller.Proven &&
		credentialProvesSession(writer.caller) && writer.credential.Session == writer.caller.ID
}

type runReportWrite struct {
	runReportTarget
	request                   *http.Request
	tx                        pgx.Tx
	writer                    issueWriter
	project                   string
	teamProject               string
	teamIssue                 string
	open                      bool
	events                    []model.Event
	defaultHead               taskLaunchHead
	pullRead                  *runReportPullRead
	reviewPullProof           *report.Placement
	reviewComparison          *report.ReviewComparison
	reviewComparisonPullID    int64
	reviewComparisonSupported bool
}

func (s *server) mutateRunReport(w http.ResponseWriter, r *http.Request, daemonOnly bool, run func(*runReportWrite) (any, error)) {
	s.mutateRunReportPrepared(w, r, daemonOnly, nil, run)
}

func (s *server) mutateRunReportPrepared(w http.ResponseWriter, r *http.Request, daemonOnly bool, prepare func(*runReportWrite) error, run func(*runReportWrite) (any, error)) {
	writer, err := s.requestWriter(r, nil)
	if err != nil {
		s.writeAuthenticationError(w, r, err)
		return
	}
	target, err := runReportTargetOf(r)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	ctx := r.Context()
	if hidesIssue(ctx, target.issue) {
		writeError(w, r, apicode.IssueNotFound, "issue not found")
		return
	}
	prepared := runReportWrite{runReportTarget: target, request: r, writer: writer}
	if prepare != nil {
		if err := prepare(&prepared); err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
	}
	answer, events, err := s.commitRunReport(prepared, daemonOnly, run)
	var missing *runReportPullRead
	if errors.As(err, &missing) {
		// The provider call must run after the first transaction releases the issue lock.
		s.readRunReportPull(r.Context(), missing)
		prepared.pullRead = missing
		answer, events, err = s.commitRunReport(prepared, daemonOnly, run)
	}
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if refused, ok := answer.(runReportRefusal); ok {
		writeError(w, r, refused.code, refused.message)
		return
	}
	if len(events) != 0 {
		s.publish(ctx, events...)
	}
	WriteJSON(w, http.StatusOK, answer)
}

func (s *server) commitRunReport(write runReportWrite, daemonOnly bool, run func(*runReportWrite) (any, error)) (any, []model.Event, error) {
	r, writer, target := write.request, write.writer, write.runReportTarget
	ctx := r.Context()
	tx, err := s.begin(ctx)
	if err != nil {
		return nil, nil, err
	}
	defer tx.Rollback(ctx)
	if err := refuseMissingIssue(ctx, tx, target.issue); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			err = errorf(apicode.IssueNotFound, "issue not found")
		}
		return nil, nil, err
	}
	write.tx = tx
	teamProject, teamIssue, err := taskRunAuthority(ctx, tx, target.issue, target.run)
	if err != nil {
		return nil, nil, err
	}
	if daemonOnly && teamProject != "" && !writer.provesProjectDaemon(teamProject) {
		return nil, nil, errReportDaemon
	}
	if err := store.LockDeliveryEvidence(ctx, tx); err != nil {
		return nil, nil, err
	}
	err = store.LockOwnersAndRead(ctx, tx, taskTakeOwners(target.issue, teamIssue),
		`select project_key, closed_at is null from issues where key = $1`, []any{target.issue}, &write.project, &write.open)
	if errors.Is(err, pgx.ErrNoRows) {
		err = errorf(apicode.IssueNotFound, "issue not found")
	}
	if err != nil {
		return nil, nil, err
	}
	write.teamProject, write.teamIssue, err = taskRunAuthority(ctx, tx, target.issue, target.run)
	if err == nil {
		err = taskSourceScope(ctx, tx, writer, target.issue)
	}
	if err != nil {
		return nil, nil, err
	}
	if teamIssue != write.teamIssue {
		return nil, nil, errReportStale
	}
	if daemonOnly && !writer.provesProjectDaemon(write.executingProject()) {
		return nil, nil, errReportDaemon
	}
	if write.pullRead != nil {
		if err := s.recheckBrokerWriter(write.request, tx, writer.caller); err != nil {
			return nil, nil, err
		}
	}
	answer, err := run(&write)
	if err != nil {
		return nil, nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, nil, err
	}
	return answer, write.events, nil
}

type runReportPullRead struct {
	pull report.ResultPullRequest
	id   workflowstore.ReportPullIdentity
	// launch reads the repository and the pull to record a launch's identity. resolve reads both for a
	// report whose launch recorded none, and follows GitHub's redirect from a renamed repository.
	launch, resolve bool
	// conflict is whether GitHub's answers for the repository and the pull named different repositories.
	conflict bool
	// missing is whether GitHub answered that the pull request does not exist.
	missing bool
}

func (*runReportPullRead) Error() string { return "the workflow write needs a GitHub identity read" }

func (s *server) readRunReportPull(ctx context.Context, read *runReportPullRead) {
	client := s.deps.resultsGitHub()
	if client == nil {
		return
	}
	ctx, cancel := context.WithTimeout(githubrate.WithCaller(ctx, "run-report"), 10*time.Second)
	defer cancel()
	if err := s.takeResultsRead(ctx); err != nil {
		return
	}
	defer func() { <-s.resultsReads }()
	if read.launch || read.resolve {
		owner, repo, err := refs.SplitGitHubRepo(read.pull.Repository)
		if err != nil {
			return
		}
		token, err := client.RepositoryToken(ctx, owner, repo)
		if err != nil {
			return
		}
		answer, err := client.Repository(ctx, token, owner, repo)
		// A launch records the repository its placement names now. A later report may follow GitHub's
		// redirect, which names the same repository after a rename or a transfer.
		if err != nil || answer.ID <= 0 || read.launch && !strings.EqualFold(answer.FullName, read.pull.Repository) {
			return
		}
		read.id.RepositoryID = answer.ID
		if read.pull.Number > 0 {
			repositoryID, pullID, err := s.deps.Attributor.ReadPullIdentity(ctx, client, read.pull.Repository, read.pull.Number)
			read.missing = errors.Is(err, delivery.ErrPullRequestNotFound)
			if err == nil {
				if repositoryID != answer.ID {
					read.id, read.conflict = workflowstore.ReportPullIdentity{}, true
					return
				}
				read.id.PullID = pullID
			}
		}
		return
	}
	repositoryID, pullID, err := s.deps.Attributor.ReadPullIdentity(ctx, client, read.pull.Repository, read.pull.Number)
	if err != nil {
		read.missing = errors.Is(err, delivery.ErrPullRequestNotFound)
		slog.InfoContext(ctx, "dispatch: read the identity of a reported pull request", "error", err)
		return
	}
	read.id = workflowstore.ReportPullIdentity{RepositoryID: repositoryID, PullID: pullID}
}

// reportPullIdentity binds a task report's pull request to immutable GitHub IDs. A launch that recorded
// IDs fixes them. A launch that recorded none, because an earlier release launched it or GitHub did not
// answer at launch, has them confirmed now and recorded on it. Only an unreadable identity is refused
// for retry; a conflicting one is refused with its reason.
func (write *runReportWrite) reportPullIdentity(pull *report.ResultPullRequest, launch workflowstore.RunLaunch, requireIdentity bool) (workflowstore.ReportPullIdentity, error) {
	placement := launch.Placement
	if pull == nil && placement != nil && placement.Repository != "" && placement.PullRequest > 0 {
		pull = &report.ResultPullRequest{Repository: placement.Repository, Number: placement.PullRequest}
	}
	if pull == nil {
		return workflowstore.ReportPullIdentity{}, nil
	}
	observed, err := workflowstore.ReadReportPullIdentity(write.request.Context(), write.tx, write.issue, pull.Repository, pull.Number)
	if errors.Is(err, workflowstore.ErrReportPullObservationsDisagree) {
		return workflowstore.ReportPullIdentity{}, conflictingReportPull(pull, "Dispatch holds observations of the pull request, under its spellings, with different IDs")
	}
	if err != nil {
		return workflowstore.ReportPullIdentity{}, err
	}
	expected := workflowstore.ReportPullIdentity{RepositoryID: pull.RepositoryID, PullID: pull.PullID}
	suppliedIdentity := expected.Known()
	placed := placement != nil && strings.EqualFold(placement.Repository, pull.Repository)
	ownPull := placed && placement.PullRequest == pull.Number
	unanchored := requireIdentity && placed && placement.RepositoryID == 0
	switch {
	case placed && placement.RepositoryID == 0 && placement.PullID > 0:
		return workflowstore.ReportPullIdentity{}, conflictingReportPull(pull, "its launch recorded a pull ID without its repository ID")
	case placed && placement.RepositoryID > 0:
		if expected.RepositoryID == 0 {
			expected.RepositoryID = placement.RepositoryID
		}
		if ownPull && expected.PullID == 0 {
			expected.PullID = placement.PullID
		}
		if expected.RepositoryID != placement.RepositoryID || ownPull && placement.PullID > 0 && expected.PullID != placement.PullID {
			return workflowstore.ReportPullIdentity{}, conflictingReportPull(pull, "the repository_id and pull_id this report sends differ from the IDs its launch recorded")
		}
	}
	// The repository ID Dispatch already holds for an unanchored launch's repository: from the attempt's
	// earlier receipts, then from the issue's own attributed pull requests of that repository. A current
	// GitHub lookup by a name that may have been reused does not establish it.
	var heldRepositoryID int64
	if unanchored {
		held, err := workflowstore.HeldRepositoryIDs(write.request.Context(), write.tx, write.issue, write.run, placement.Repository)
		if err != nil {
			return workflowstore.ReportPullIdentity{}, err
		}
		if len(held) > 1 {
			return workflowstore.ReportPullIdentity{}, conflictingReportPull(pull, fmt.Sprintf("Dispatch holds different repository IDs for %s in this attempt and %s", placement.Repository, write.issue))
		}
		if len(held) == 1 {
			heldRepositoryID = held[0]
		}
	}
	if expected.RepositoryID == 0 {
		switch {
		case !requireIdentity:
			return observed, nil
		case placed:
			return write.resolveReportPull(pull, launch, ownPull, observed, heldRepositoryID)
		default:
			return workflowstore.ReportPullIdentity{}, errorf(apicode.RunReportInput,
				"the launch recorded no repository, so the result pull request %s#%d must carry its repository_id and pull_id", pull.Repository, pull.Number)
		}
	}
	if unanchored && observed.Known() && (observed.RepositoryID != expected.RepositoryID || observed.PullID != expected.PullID) {
		return workflowstore.ReportPullIdentity{}, conflictingReportPull(pull, "the repository_id and pull_id this report sends differ from Dispatch's observation of the pull request")
	}
	if heldRepositoryID > 0 && expected.RepositoryID != heldRepositoryID {
		return workflowstore.ReportPullIdentity{}, conflictingReportPull(pull, fmt.Sprintf("the repository_id this report sends differs from the one Dispatch holds for %s", placement.Repository))
	}
	matches := func(id workflowstore.ReportPullIdentity) bool {
		return id.Known() && id.RepositoryID == expected.RepositoryID &&
			(expected.PullID == 0 || id.PullID == expected.PullID)
	}
	read := write.pullRead
	var id workflowstore.ReportPullIdentity
	switch {
	case matches(observed) && (suppliedIdentity || !requireIdentity):
		id = observed
	case read != nil && read.pull == *pull && matches(read.id):
		id = read.id
		id.Attributed = observed.Attributed && observed.RepositoryID == id.RepositoryID && observed.PullID == id.PullID
	case read == nil:
		return workflowstore.ReportPullIdentity{}, &runReportPullRead{pull: *pull}
	case read.id.Known():
		return workflowstore.ReportPullIdentity{}, conflictingReportPull(pull, "GitHub names IDs that differ from the IDs this report must match")
	case read.missing && !observed.Known():
		return workflowstore.ReportPullIdentity{}, missingReportPull(pull)
	default:
		return workflowstore.ReportPullIdentity{}, pendingReportPull(pull, "GitHub did not answer with both IDs")
	}
	if unanchored {
		if err := write.recordLaunchIdentity(launch, id, ownPull); err != nil {
			return workflowstore.ReportPullIdentity{}, err
		}
	}
	return id, nil
}

// resolveReportPull confirms the IDs of a name-only report's pull request when its launch recorded
// none. It binds only within the repository ID Dispatch already holds for the launch's repository,
// and without one it asks GitHub nothing: the refusal names the evidence that is missing and the record
// that supplies it. Within a held repository ID, GitHub's answer must name that repository, and where
// GitHub does not answer, Dispatch's attributed observation of the pull request the launch itself named
// binds. Every observation Dispatch holds of the name and number must agree.
func (write *runReportWrite) resolveReportPull(pull *report.ResultPullRequest, launch workflowstore.RunLaunch, ownPull bool, observed workflowstore.ReportPullIdentity, heldRepositoryID int64) (workflowstore.ReportPullIdentity, error) {
	placement := launch.Placement
	if heldRepositoryID == 0 {
		return workflowstore.ReportPullIdentity{}, pendingReportPull(pull, fmt.Sprintf(
			"its launch recorded no GitHub IDs, and the evidence that would confirm them is missing: Dispatch holds no repository ID for %s "+
				"from this attempt's receipts or from %s's attributed pull requests under that name. A pull request of %s attributed to %s "+
				"and recorded with its IDs under that name supplies it; GitHub's pull_request webhook (/webhook/github) records one at the "+
				"pull request's next new event, such as a push or an edit. After a rename GitHub's new events arrive under the new "+
				"name and supply nothing here",
			placement.Repository, write.issue, placement.Repository, write.issue))
	}
	read := write.pullRead
	if read == nil {
		return workflowstore.ReportPullIdentity{}, &runReportPullRead{pull: *pull, resolve: true}
	}
	if read.pull != *pull || !read.resolve {
		return workflowstore.ReportPullIdentity{}, errReportStale
	}
	if read.conflict {
		return workflowstore.ReportPullIdentity{}, conflictingReportPull(pull, "GitHub's answers for the repository and the pull request name different repositories")
	}
	if read.missing && !observed.Known() {
		return workflowstore.ReportPullIdentity{}, missingReportPull(pull)
	}
	if observed.Known() && (read.id.RepositoryID > 0 && observed.RepositoryID != read.id.RepositoryID ||
		read.id.PullID > 0 && observed.PullID != read.id.PullID) {
		return workflowstore.ReportPullIdentity{}, conflictingReportPull(pull, "Dispatch's observation of the pull request and GitHub's answer name different pull requests")
	}
	if read.id.RepositoryID > 0 && read.id.RepositoryID != heldRepositoryID {
		return workflowstore.ReportPullIdentity{}, conflictingReportPull(pull, fmt.Sprintf("GitHub's answer names a different repository from the one Dispatch holds for %s", placement.Repository))
	}
	id := read.id
	if !id.Known() && !read.missing && ownPull && observed.Known() && observed.Attributed && observed.RepositoryID == heldRepositoryID {
		id = observed
	}
	switch {
	case !id.Known() && read.missing:
		return workflowstore.ReportPullIdentity{}, pendingReportPull(pull,
			"GitHub answers that the pull request does not exist, while Dispatch holds an observation of it, so the report stays pending")
	case !id.Known():
		return workflowstore.ReportPullIdentity{}, pendingReportPull(pull,
			"its launch recorded no GitHub IDs, and neither GitHub nor an attributed observation of the pull request the launch named supplies both")
	}
	id.Attributed = observed.Attributed && observed.RepositoryID == id.RepositoryID && observed.PullID == id.PullID
	if err := write.recordLaunchIdentity(launch, id, ownPull); err != nil {
		return workflowstore.ReportPullIdentity{}, err
	}
	return id, nil
}

// recordLaunchIdentity adds the confirmed IDs to a launch that recorded none, beside the repository
// name, pull number and revision it holds; the pull ID only where the pull request is the launch's own.
// This transaction read the launch after any GitHub read, under the issue lock, and the update writes
// only into a placement that still holds no ID, so another writer's identity stands.
func (write *runReportWrite) recordLaunchIdentity(launch workflowstore.RunLaunch, id workflowstore.ReportPullIdentity, ownPull bool) error {
	pullID := int64(0)
	if ownPull {
		pullID = id.PullID
	}
	recorded, err := workflowstore.RecordTaskLaunchIdentity(write.request.Context(), write.tx, write.issue, write.run, launch.Number, id.RepositoryID, pullID)
	if err != nil {
		return err
	}
	if !recorded {
		return errReportStale
	}
	return nil
}

func pendingReportPull(pull *report.ResultPullRequest, reason string) error {
	return errorf(apicode.RunReportPullIdentityUnavailable,
		"Dispatch cannot confirm the original identity of %s#%d yet: %s. Keep this report pending and retry the same submission.", pull.Repository, pull.Number, reason)
}

func conflictingReportPull(pull *report.ResultPullRequest, reason string) error {
	return errorf(apicode.RunReportConflict, "Dispatch refuses the identity of %s#%d: %s.", pull.Repository, pull.Number, reason)
}

// missingReportPull refuses a pull request GitHub answers does not exist. It is a conflict, not a retry:
// the sender keeps the report, and sends it again naming a pull request GitHub can read.
func missingReportPull(pull *report.ResultPullRequest) error {
	return errorf(apicode.RunReportConflict,
		"Dispatch refuses the identity of %s#%d: GitHub answers that the pull request does not exist. Keep this report and send it again once it names a pull request GitHub can read.",
		pull.Repository, pull.Number)
}

func (write *runReportWrite) executingProject() string {
	if write.teamProject != "" {
		return write.teamProject
	}
	return write.project
}

func (write *runReportWrite) projectedRun() (workflowstore.ReportRun, error) {
	run, err := workflowstore.ReadReportRun(write.request.Context(), write.tx, write.issue, write.run)
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && run.Writer != legionDaemonSessionPrefix+write.project) {
		return workflowstore.ReportRun{}, errReportMissing
	}
	return run, err
}

func (write *runReportWrite) currentRun(startOrdinal int64) (workflowstore.ReportRun, error) {
	if !write.open {
		return workflowstore.ReportRun{}, errIssueClosed
	}
	run, err := write.projectedRun()
	if err != nil {
		return workflowstore.ReportRun{}, err
	}
	if run.StartedAt == nil || run.Ended || run.Result != "" ||
		(run.StartOrdinal != nil && *run.StartOrdinal != startOrdinal) {
		return workflowstore.ReportRun{}, errReportStale
	}
	blocked, err := run.SupersededOrUnresolved(write.request.Context(), write.tx, startOrdinal)
	if blocked {
		return workflowstore.ReportRun{}, errReportStale
	}
	return run, err
}

func (s *server) putRunLaunch(w http.ResponseWriter, r *http.Request) {
	s.mutateRunReportPrepared(w, r, true, s.prepareRunLaunch, s.bindReportLaunch)
}

func (s *server) bindReportLaunch(write *runReportWrite) (any, error) {
	r := write.request
	input := v2Body[report.Binding](r)
	id, err := runReportUUID("binding_id", input.BindingID)
	if err != nil {
		return nil, err
	}
	number, err := runReportLaunchNumber(r)
	if err != nil {
		return nil, err
	}
	if input.TeamRun != "" {
		return s.bindTaskLaunch(write, input, number, id)
	}
	if !write.writer.provesProjectDaemon(write.project) {
		return nil, errReportDaemon
	}
	if input.Start < 1 || !text.IsSessionID(input.Session) {
		return nil, errorf(apicode.RunReportInput, "a launch requires a session ID and positive start ordinal")
	}
	ctx := r.Context()
	launch := workflowstore.RunLaunch{Run: write.run, Session: input.Session, BindingID: id, Number: number, Start: input.Start,
		DurableReports: v2Query[runLaunchBindingQuery](r).ReportWriteRoute != nil}
	bound, err := workflowstore.ReadRunLaunch(ctx, write.tx, write.issue, write.run, number)
	if err == nil {
		if bound.Placement != nil {
			return nil, errReportMissing
		}
		if bound.Session == launch.Session && bound.BindingID == launch.BindingID && bound.Start == launch.Start &&
			bound.DurableReports == launch.DurableReports {
			return struct{}{}, nil
		}
		return nil, errReportStale
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return nil, err
	}
	sealed, err := workflowstore.RunLaunchSealed(ctx, write.tx, write.issue, write.run, number)
	if err != nil {
		return nil, err
	}
	if sealed {
		return nil, errReportStale
	}
	run, err := write.currentRun(input.Start)
	if err != nil {
		return nil, err
	}
	latest, err := run.LatestLaunch(ctx, write.tx)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
	case err != nil:
		return nil, err
	case latest.Run == launch.Run:
		if latest.Start != launch.Start || latest.Number >= launch.Number {
			return nil, errReportStale
		}
	case latest.Start >= launch.Start:
		return nil, errReportStale
	}
	if latest.Run != "" && latest.Run != write.run && !latest.Retired {
		state, err := workflowstore.StandingRunReportState(ctx, write.tx, write.issue, latest.Run)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return nil, err
		}
		if state == report.Accepted {
			previous, err := workflowstore.ReadReportRun(ctx, write.tx, write.issue, latest.Run)
			if err != nil {
				return nil, err
			}
			if previous.Result != "stopped" {
				return nil, errReportHeld
			}
		}
	}
	if _, err := workflowstore.StandingRunReportState(ctx, write.tx, write.issue, write.run); err == nil {
		return nil, errReportHeld
	} else if !errors.Is(err, pgx.ErrNoRows) {
		return nil, err
	}
	if err := run.BindLaunch(ctx, write.tx, launch); err != nil {
		var duplicate *pgconn.PgError
		if errors.As(err, &duplicate) && duplicate.Code == pgerrcode.UniqueViolation {
			return nil, errorf(apicode.RunReportConflict, "the launch binding is already registered")
		}
		return nil, err
	}
	return struct{}{}, nil
}

func (s *server) deleteRunLaunch(w http.ResponseWriter, r *http.Request) {
	s.mutateRunReport(w, r, true, s.retireReportLaunch)
}

func (s *server) retireReportLaunch(write *runReportWrite) (any, error) {
	number, err := runReportLaunchNumber(write.request)
	if err != nil {
		return nil, err
	}
	query := v2Query[runLaunchRetirementQuery](write.request)
	if query.Result != "" && (query.Cancel || query.Downgrade) {
		return nil, errorf(apicode.RunReportInput, "a checkout mismatch requires ordinary retirement")
	}
	if query.Downgrade && query.Cancel {
		return nil, errorf(apicode.RunReportInput, "downgrade retirement cannot force cancellation")
	}
	if query.ObsoleteReceipt != "" && !query.Downgrade {
		return nil, errorf(apicode.RunReportInput, "obsolete_receipt requires downgrade retirement")
	}
	ctx := write.request.Context()
	launch, err := workflowstore.ReadRunLaunch(ctx, write.tx, write.issue, write.run, number)
	if errors.Is(err, pgx.ErrNoRows) {
		if !query.Downgrade || query.ObsoleteReceipt != "" {
			return nil, errReportMissing
		}
		if err := workflowstore.SealRunLaunch(ctx, write.tx, write.issue, write.run, number); err != nil {
			return nil, err
		}
		return report.Retirement{Retired: true}, nil
	}
	if err != nil {
		return nil, err
	}
	if query.Result != "" {
		binding := write.request.Header.Get("X-Dispatch-Task-Binding")
		if launch.Placement == nil || subtle.ConstantTimeCompare([]byte(binding), []byte(launch.BindingID)) != 1 {
			return nil, errReportStale
		}
		if launch.Retired && query.Result != launch.EndResult {
			return nil, errReportStale
		}
	}
	if launch.Retired && !query.Downgrade {
		return report.Retirement{Result: launch.EndResult}, nil
	}
	if query.ObsoleteReceipt != "" {
		if err := write.returnObsoleteReport(launch, query.ObsoleteReceipt); err != nil {
			return nil, err
		}
	}
	if !query.Cancel {
		receipt, err := workflowstore.StandingRunReport(ctx, write.tx, write.issue, write.run)
		if err == nil && receipt.Launch == uint64(number) && (!query.Downgrade || receipt.Status == report.Accepted) {
			if !launch.Retired {
				return report.Retirement{Receipt: &receipt}, nil
			}
			const reason = "The report's launch was already retired when downgrade preparation read it."
			if err := workflowstore.SetRunReportDisposition(ctx, write.tx, receipt, launch, report.Returned, reason); err != nil {
				return nil, taskWriteError(err)
			}
		}
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return nil, err
		}
	}
	if query.Result != "" && (launch.Session != "" || !commitid.Valid(launch.Placement.Revision)) {
		return nil, errReportStale
	}
	if !launch.Retired {
		if err := workflowstore.RetireRunLaunch(ctx, write.tx, write.issue, write.run, number, query.Result); err != nil {
			return nil, err
		}
		if launch.Placement != nil {
			if err := s.releaseMergerCI(write); err != nil {
				return nil, err
			}
		}
	}
	return report.Retirement{Result: query.Result, Retired: query.Downgrade}, nil
}

// releaseMergerCI wakes the owner of work with a CI failure after its merger retires.
func (s *server) releaseMergerCI(write *runReportWrite) error {
	ctx := write.request.Context()
	var key string
	err := write.tx.QueryRow(ctx, `select task_key from workflow_task_attempts where issue_key = $1 and id = $2::uuid`,
		write.issue, write.run).Scan(&key)
	if errors.Is(err, pgx.ErrNoRows) || err == nil && !workflowstore.GeneratedMerger(key) {
		return nil
	}
	if err != nil {
		return err
	}
	workflow, err := workflowstore.ReadTaskWorkflow(taskDependencyContext(ctx, write.writer.callerProject), write.tx, write.issue)
	if err != nil {
		return err
	}
	task, err := workflow.ReleaseMergerCI(ctx, write.tx, write.run)
	if err != nil || task == "" {
		return err
	}
	event, err := s.appendEvent(ctx, write.tx, issueOwner(write.issue).event(
		report.TaskChangedEvent, write.writer.actor, report.TaskChanged{Task: task}))
	if err != nil {
		return err
	}
	write.events = append(write.events, event)
	return nil
}

func (write *runReportWrite) returnObsoleteReport(launch workflowstore.RunLaunch, id string) error {
	id, err := runReportUUID("obsolete_receipt", id)
	if err != nil {
		return err
	}
	ctx := write.request.Context()
	receipt, err := workflowstore.ReadRunReport(ctx, write.tx, write.issue, write.run, id)
	if errors.Is(err, pgx.ErrNoRows) {
		return errReportStale
	}
	if err != nil {
		return err
	}
	if !receipt.ForLaunch(write.issue, write.run, uint64(launch.Number), launch.Session) {
		return errReportStale
	}
	switch receipt.Status {
	case report.Accepted:
		const reason = "The report's original launch no longer runs this step."
		return taskWriteError(workflowstore.SetRunReportDisposition(ctx, write.tx, receipt, launch, report.Returned, reason))
	case report.Returned:
		return nil
	default:
		return errReportStale
	}
}

func reportSubmitter(r *http.Request, writer issueWriter, project string, input report.Submission, session string) (model.Actor, error) {
	if session == "" {
		return model.Actor{}, errReportSession
	}
	if writer.provesProjectDaemon(project) {
		if input.Session != session {
			return model.Actor{}, errReportSession
		}
		return model.Actor{Kind: "session", ID: session, Act: &model.ActorAct{Session: writer.actor.ID, SessionProven: true}}, nil
	}
	if writer.caller.ID != session {
		return model.Actor{}, errReportSession
	}
	if decoded, ok := decodedV2(r); ok {
		for name := range decoded.members {
			if strings.EqualFold(name, "session") {
				return model.Actor{}, errReportSession
			}
		}
	}
	return writer.actor, nil
}

// A request key belongs to the credential owner. Check the report's narrower
// session authority before that key can disclose an earlier answer.
func (s *server) authorizeRunReportKey(w http.ResponseWriter, r *http.Request) bool {
	writer, err := s.requestWriter(r, nil)
	if err != nil {
		s.writeAuthenticationError(w, r, err)
		return false
	}
	if err := s.checkRunReportKeyCaller(r, writer); err != nil {
		s.writeHandlerError(w, r, err)
		return false
	}
	return true
}

func (s *server) checkRunReportKeyCaller(r *http.Request, writer issueWriter) error {
	target, err := runReportTargetOf(r)
	if err != nil {
		return err
	}
	ctx := r.Context()
	if hidesIssue(ctx, target.issue) {
		return errorf(apicode.IssueNotFound, "issue not found")
	}
	pool, err := s.readyPool()
	if err != nil {
		return err
	}
	project, err := readReportProject(ctx, pool, target.issue)
	if err != nil {
		return err
	}
	teamProject, teamIssue, err := taskRunAuthority(ctx, pool, target.issue, target.run)
	if err == nil {
		err = taskSourceScope(ctx, pool, writer, target.issue)
	}
	if err != nil {
		return err
	}
	if teamIssue != "" && writer.callerProject != teamProject {
		return errReportSession
	}
	if teamProject != "" {
		project = teamProject
	}
	input := v2Body[report.Submission](r)
	if input.Launch == 0 || input.Launch > math.MaxInt64 {
		return errorf(apicode.RunReportInput, "launch must be a positive integer")
	}
	launch, err := readReportSubmissionLaunch(ctx, pool, target, int64(input.Launch))
	if err != nil {
		return err
	}
	if _, err := reportSubmitter(r, writer, project, input, launch.Session); err != nil {
		return err
	}
	if !launch.DurableReports {
		return errReportWriteRoute
	}
	return nil
}

func readReportProject(ctx context.Context, q store.Queryer, issue string) (string, error) {
	var project string
	err := q.QueryRow(ctx, `select project_key from issues where key = $1`, issue).Scan(&project)
	if errors.Is(err, pgx.ErrNoRows) {
		err = errorf(apicode.IssueNotFound, "issue not found")
	}
	return project, err
}

func readReportSubmissionLaunch(ctx context.Context, q store.Queryer, target runReportTarget, number int64) (workflowstore.RunLaunch, error) {
	launch, err := workflowstore.ReadRunLaunch(ctx, q, target.issue, target.run, number)
	if errors.Is(err, pgx.ErrNoRows) {
		err = errReportMissing
	}
	return launch, err
}

type runReportRefusal struct {
	code    apicode.Code
	message string
}

func isReportRefusalKey(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.ConstraintName == "workflow_run_report_refusal_key"
}

func isReportAcceptanceKey(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.ConstraintName == "workflow_run_report_acceptance_key"
}

func (write *runReportWrite) keepRefusal(launch int64, decision error) (any, error) {
	ctx := write.request.Context()
	claim, keyed := ctx.Value(requestKeyClaimKey{}).(requestKeyClaim)
	var refusal *apiError
	if !keyed || !errors.As(decision, &refusal) {
		return nil, decision
	}
	code, status := refusalPair(write.request, refusal.code)
	if status != http.StatusConflict && refusal.code != apicode.RunReportInput && refusal.code != apicode.RunReportMissing &&
		refusal.code != apicode.DecisionBlockInBody && refusal.code != apicode.CapExceeded {
		return nil, decision
	}
	held, err := store.ExecLockWaitTag(ctx, write.tx, `
		select request_digest from request_keys
		where login = $1 and idempotency_key = $2 and attempt = $3 and created_at = $4 and status is null
		for update
	`, claim.login, claim.key, claim.attempt, claim.createdAt)
	if err != nil {
		return nil, fmt.Errorf("lock the refused report's request key: %w", err)
	}
	if held.RowsAffected() != 1 {
		return nil, errRequestKeyTakenOver
	}
	tag, err := write.tx.Exec(ctx, `
		insert into workflow_run_report_refusals
			(key_owner, request_key, request_digest, issue_key, run_id, launch, submitter_session, status, code, reason)
		select login, idempotency_key, request_digest, $4, $5, $6, $7, $8, $9, $10
		from request_keys
		where login = $1 and idempotency_key = $2 and attempt = $3 and created_at = $11 and status is null
	`, claim.login, claim.key, claim.attempt, write.issue, write.run, launch, write.writer.caller.ID, status, code, refusal.message, claim.createdAt)
	if err != nil {
		return nil, fmt.Errorf("keep the refused report answer: %w", err)
	}
	if tag.RowsAffected() != 1 {
		return nil, errRequestKeyTakenOver
	}
	return runReportRefusal{code: refusal.code, message: refusal.message}, nil
}

func (write *runReportWrite) keepAcceptance(receipt report.Receipt) error {
	ctx := write.request.Context()
	claim, keyed := ctx.Value(requestKeyClaimKey{}).(requestKeyClaim)
	if !keyed {
		return errRequestKeyTakenOver
	}
	// Binding recovery already locked this claim and checked its attempt.
	answer, err := json.Marshal(receipt)
	if err != nil {
		return fmt.Errorf("encode the accepted report answer: %w", err)
	}
	tag, err := write.tx.Exec(ctx, `
		insert into workflow_run_report_acceptances
			(key_owner, request_key, request_digest, submitter_session, receipt_id, original_reply)
		select login, idempotency_key, request_digest, $4, $5, $6
		from request_keys
		where login = $1 and idempotency_key = $2 and attempt = $3 and created_at = $7 and status is null
	`, claim.login, claim.key, claim.attempt, write.writer.caller.ID, receipt.ID, answer, claim.createdAt)
	if err != nil {
		return fmt.Errorf("keep the accepted report answer: %w", err)
	}
	if tag.RowsAffected() != 1 {
		return errRequestKeyTakenOver
	}
	return nil
}

// The router proves the bound submitter before this lookup. A different launch
// or submitter must not read the original decision even under the same owner.
func (s *server) replayRunReportDecision(w http.ResponseWriter, r *http.Request, owner, key, digest string) bool {
	pool, err := s.readyPool()
	if err != nil {
		s.writeHandlerError(w, r, err)
		return true
	}
	var target runReportTarget
	var launch uint64
	var submitter, keptDigest, receipt string
	var originalReply []byte
	var refusalStatus int
	var refusalBody errorBody
	err = pool.QueryRow(r.Context(), `
		select issue_key, run_id::text, launch, submitter_session, request_digest, status, code, reason, '', null::bytea
		from workflow_run_report_refusals where key_owner = $1 and request_key = $2
		union all
		select receipt.issue_key, receipt.run_id::text, receipt.launch, accepted.submitter_session,
		       accepted.request_digest, 0, '', '', receipt.id::text, accepted.original_reply
		from workflow_run_report_acceptances accepted
		join workflow_run_reports receipt on receipt.id = accepted.receipt_id
		where accepted.key_owner = $1 and accepted.request_key = $2
	`, owner, key).Scan(&target.issue, &target.run, &launch, &submitter, &keptDigest,
		&refusalStatus, &refusalBody.Code, &refusalBody.Error, &receipt, &originalReply)
	if errors.Is(err, pgx.ErrNoRows) {
		return false
	}
	if err != nil {
		s.writeHandlerError(w, r, err)
		return true
	}
	requested, err := runReportTargetOf(r)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return true
	}
	writer, err := s.requestWriter(r, nil)
	if err != nil {
		s.writeAuthenticationError(w, r, err)
		return true
	}
	if writer.caller.ID != submitter {
		s.writeHandlerError(w, r, errReportSession)
		return true
	}
	w.Header().Set(contracts.IdempotencyKeyHeader, key)
	if requested != target || v2Body[report.Submission](r).Launch != launch || digest != keptDigest {
		s.writeHandlerError(w, r, errorf(apicode.KeyReused, "this report key holds a different request: send the changed request under a new key"))
		return true
	}
	w.Header().Set(contracts.IdempotencyReplayedHeader, "?1")
	if receipt != "" {
		s.replayRunReport(w, r, runReportRecovery{Receipt: receipt}, originalReply)
		return true
	}
	WriteJSON(w, refusalStatus, refusalBody)
	return true
}

func (s *server) putRunReport(w http.ResponseWriter, r *http.Request) {
	s.mutateRunReport(w, r, false, func(write *runReportWrite) (any, error) {
		answer, err := s.acceptRunReport(write)
		if receipt, ok := answer.(report.Receipt); ok && err == nil {
			err = write.keepAcceptance(receipt)
		}
		return answer, err
	})
}

func (s *server) acceptRunReport(write *runReportWrite) (any, error) {
	r := write.request
	input := v2Body[report.Submission](r)
	if input.Launch == 0 || input.Launch > math.MaxInt64 {
		return nil, errorf(apicode.RunReportInput, "launch must be a positive integer")
	}
	binding, err := runReportUUID("binding_id", input.BindingID)
	if err != nil {
		return nil, err
	}
	afterReceipt := input.AfterReceipt
	if afterReceipt != "" {
		afterReceipt, err = runReportUUID("after_receipt", afterReceipt)
		if err != nil {
			return nil, err
		}
	}
	ctx := r.Context()
	launch, err := readReportSubmissionLaunch(ctx, write.tx, write.runReportTarget, int64(input.Launch))
	if err != nil {
		return nil, err
	}
	if write.teamIssue != "" && write.writer.callerProject != write.teamProject {
		return nil, errReportSession
	}
	author, err := reportSubmitter(r, write.writer, write.executingProject(), input, launch.Session)
	if err != nil {
		return nil, err
	}
	if !launch.DurableReports {
		return nil, errReportWriteRoute
	}
	if binding != launch.BindingID {
		return write.keepRefusal(launch.Number, errReportStale)
	}
	input.Body = pmdoc.LineFeeds(input.Body)
	input.Summary = pmdoc.LineFeeds(input.Summary)
	if output := input.PullRequest; output != nil {
		owner, repository, err := refs.ParseGitHubRepo(strings.TrimSpace(output.Repository))
		if err != nil || output.Number <= 0 || !commitid.Valid(input.Commit) || launch.Placement == nil {
			return write.keepRefusal(launch.Number, errorf(apicode.RunReportInput, "a task result pull request requires an exact repository, number and reported commit"))
		}
		output.Repository = strings.ToLower(owner + "/" + repository)
		if launch.Placement.Repository != "" && !strings.EqualFold(output.Repository, launch.Placement.Repository) {
			return write.keepRefusal(launch.Number, errorf(apicode.RunReportInput, "the result pull request belongs to a different repository from the task"))
		}
		if (output.RepositoryID == 0) != (output.PullID == 0) || output.RepositoryID < 0 || output.PullID < 0 {
			return nil, errorf(apicode.RunReportInput, "the result pull request's repository_id and pull_id must be positive and supplied together")
		}
	}
	receipt, err := workflowstore.ReportBySubmission(ctx, write.tx, write.issue, write.run, launch.Number, afterReceipt)
	if err == nil {
		if !input.Facts.SameAs(receipt.Facts) {
			return write.keepRefusal(launch.Number, errorf(apicode.RunReportConflict, "this submission already holds different report facts"))
		}
		answer, err := originalRunReportAnswer(ctx, write.tx, receipt)
		if err != nil {
			return nil, err
		}
		return answer, bindRequestKeyRecovery(ctx, write.tx, runReportRecovery{Receipt: receipt.ID, Answer: &answer})
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return nil, err
	}
	if refused := blockBoundError(itemblocks.Check("summary", input.Summary)); refused != nil {
		return write.keepRefusal(launch.Number, refused)
	}
	if handled, receipt, err := s.retainAssignedSideReview(write, launch, input, afterReceipt, author); handled || err != nil {
		return receipt, err
	}
	var taskReport *taskReportWrite
	var role string
	var legacyRetro bool
	if launch.Placement == nil {
		run, err := write.currentRun(launch.Start)
		if err != nil {
			return write.keepRefusal(launch.Number, err)
		}
		latest, err := run.LatestLaunch(ctx, write.tx)
		if err != nil {
			return nil, err
		}
		if latest != launch || launch.Retired {
			return write.keepRefusal(launch.Number, errReportStale)
		}
		role = run.Role
		legacyRetro = run.Kind == contracts.StepKindRetro
		if legacyRetro {
			role = contracts.StepKindRetro
		}
	}
	if afterReceipt != "" {
		prior, err := workflowstore.LatestRunReport(ctx, write.tx, write.issue, write.run)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return nil, err
		}
		if prior.ID != afterReceipt || prior.Launch != input.Launch || prior.Status != report.Returned {
			return write.keepRefusal(launch.Number, errorf(apicode.RunReportConflict, "a correction must identify the latest returned receipt for this launch"))
		}
	}
	if launch.Placement == nil {
		if refused := report.ValidateRating(legacyRetro, input.Facts); refused != nil {
			return write.keepRefusal(launch.Number, errorf(apicode.RunReportInput, "%s", refused.Message))
		}
		if refused := report.Validate(role, !legacyRetro && !slices.Contains(legionclaim.Roles, role), input.Facts); refused != nil {
			return write.keepRefusal(launch.Number, errorf(apicode.RunReportInput, "%s", refused.Message))
		}
	} else {
		taskReport, err = taskReportFor(write, launch, input.Facts)
		if err != nil {
			return write.keepRefusal(launch.Number, err)
		}
		role = taskReport.attempt.Definition.Role
	}
	historical := taskReport != nil && taskReport.historical
	if !historical {
		if _, err := workflowstore.StandingRunReportState(ctx, write.tx, write.issue, write.run); err == nil {
			return write.keepRefusal(launch.Number, errReportHeld)
		} else if !errors.Is(err, pgx.ErrNoRows) {
			return nil, err
		}
	}
	if err := checkReportHandoffText(input.Body); err != nil {
		return write.keepRefusal(launch.Number, err)
	}
	if historical {
		receipt, err := s.historicalTaskReport(write, launch, input, taskReport, afterReceipt, author)
		if errors.Is(err, errReportHeld) {
			return write.keepRefusal(launch.Number, err)
		}
		return receipt, err
	}
	receipt = report.Receipt{Issue: write.issue, Run: write.run, Launch: input.Launch, Session: launch.Session, Status: report.Accepted, Facts: input.Facts}
	var eventBuffer [2]model.Event
	events := eventBuffer[:0]
	needsPullIdentity := taskReport != nil && workflowstore.PlanTask(taskReport.attempt.Definition).ProducesWork()
	identity, err := write.reportPullIdentity(input.PullRequest, launch, needsPullIdentity)
	if err != nil {
		return write.keepRefusal(launch.Number, err)
	}
	if input.Body != "" {
		handoff, err := insertHandoff(ctx, write.tx, write.issue, report.HandoffPhase(role), input.Body, author, &launch.Session)
		if err != nil {
			return nil, err
		}
		receipt.HandoffID, receipt.HandoffVersion = handoff.ID, handoff.Version
		events = append(events, handoffRecordedEvent(handoff, author, input.Body))
	}
	receipt.ID, err = workflowstore.InsertRunReport(ctx, write.tx, receipt, afterReceipt, identity)
	if err != nil {
		return nil, err
	}
	var noticeBasis workflowstore.TaskNoticeBasis
	if taskReport != nil {
		noticeBasis = taskReport.workflow.TaskNoticeBasis()
		if test := taskReport.testing; test != nil {
			if err := taskReport.workflow.RecordTestingBasis(ctx, write.tx, taskReport.attempt, receipt.ID, test.head, test.result.Failed); err != nil {
				return nil, err
			}
		}
		if err := taskReport.workflow.RecordTaskDecision(ctx, write.tx, taskReport.attempt, receipt, taskReport.decision, taskReport.serial, taskReport.failed); err != nil {
			return nil, taskWriteError(err)
		}
		joinOwed := taskReport.decision == report.TaskPass && hasJoinedMerge(taskReport.workflow)
		reviewOwed := taskReport.decision == report.TaskWaiting && receipt.Verdict == "pass" &&
			workflowstore.PlanTask(taskReport.attempt.Definition).ReviewsWork()
		if joinOwed || reviewOwed {
			if _, err := write.tx.Exec(ctx, `select check_states_owe($1)`, write.issue); err != nil {
				return nil, err
			}
		}
	}
	if err := bindRequestKeyRecovery(ctx, write.tx, runReportRecovery{Receipt: receipt.ID, Answer: &receipt}); err != nil {
		return nil, err
	}
	events = append(events, issueOwner(write.issue).event(report.Event, author, report.Wake{Run: write.run, Receipt: receipt.ID}))
	if err := store.RunWrite(ctx, write.tx, func(batch *store.WriteBatch) error {
		for index, event := range events {
			if err := s.deps.Events.QueueAppend(batch, event, func(written model.Event) { events[index] = written }); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		return nil, err
	}
	if taskReport != nil {
		finding := taskFixNoticeSource{receipt: receipt, event: events[len(events)-1]}
		notices, err := appendTaskDependentNotices(ctx, write.tx, s.deps.Events, write.issue, noticeBasis, finding)
		if err != nil {
			return nil, err
		}
		events = append(events, notices...)
		if taskReport.testing != nil {
			notices, err := s.acceptedTestingNotices(ctx, write.tx, taskReport, receipt)
			if err != nil {
				return nil, err
			}
			events = append(events, notices...)
		}
	}
	write.events = events
	return receipt, nil
}

func (s *server) retainAssignedSideReview(write *runReportWrite, launch workflowstore.RunLaunch, input report.Submission, afterReceipt string, author model.Actor) (bool, any, error) {
	pull, place := input.PullRequest, launch.Placement
	if pull == nil || place == nil || place.PullRequest <= 0 || pull.Number == place.PullRequest ||
		!strings.EqualFold(pull.Repository, place.Repository) || !write.writer.provesProjectDaemon(write.executingProject()) {
		return false, nil, nil
	}
	ctx := write.request.Context()
	var imported bool
	err := write.tx.QueryRow(ctx, `select exists (
		select 1 from workflow_task_imports i cross join lateral jsonb_array_elements(i.contents->'attempts') a
		join lateral jsonb_array_elements(a->'launches') l on true
		where i.issue_key = $1 and a->>'id' = $2 and a->>'legacy_task' <> ''
		  and a->>'legacy_place' <> '0' and coalesce(a->>'role', '') in ('', 'reviewer')
		  and l->>'binding_id' = $3 and l->>'session' = $4 and l->'placement' = $5::jsonb
		  and exists (select 1 from jsonb_array_elements(i.contents->'plan'->'tasks') t
		    where t->>'id' = a->>'task' and t->>'role' = 'reviewer')
	)`, write.issue, write.run, launch.BindingID, launch.Session, place).Scan(&imported)
	if err != nil || !imported {
		return false, nil, err
	}
	if afterReceipt != "" || launch.Retired || input.ReturnTo != nil || len(input.FailedTasks) != 0 || pull.MergeCommit != "" ||
		(input.Verdict != "" && input.Verdict != "pass" && input.Verdict != "fail") {
		return true, nil, errorf(apicode.RunReportInput, "an imported side review records its verdict without correcting the report or deciding the task's inputs")
	}
	facts := input.Facts
	facts.Verdict = ""
	if refusal := report.Validate("reviewer", false, facts); refusal != nil {
		return true, nil, errorf(apicode.RunReportInput, "%s", refusal.Message)
	}
	if refusal := report.ValidateRating(false, facts); refusal != nil {
		return true, nil, errorf(apicode.RunReportInput, "%s", refusal.Message)
	}
	receipt := report.Receipt{Issue: write.issue, Run: write.run, Launch: input.Launch, Session: launch.Session, Status: report.Historical, Facts: input.Facts}
	receipt.ID, err = workflowstore.InsertHistoricalRunReport(ctx, write.tx, receipt, "")
	if err != nil {
		return true, nil, err
	}
	if err := workflowstore.RetireRunLaunch(ctx, write.tx, write.issue, write.run, launch.Number, ""); err != nil {
		return true, nil, err
	}
	event, err := s.appendEvent(ctx, write.tx, issueOwner(write.issue).event(report.Event, author, report.Wake{Run: write.run, Receipt: receipt.ID}))
	if err != nil {
		return true, nil, err
	}
	write.events = []model.Event{event}
	return true, receipt, bindRequestKeyRecovery(ctx, write.tx, runReportRecovery{Receipt: receipt.ID, Answer: &receipt})
}

func originalRunReportAnswer(ctx context.Context, tx pgx.Tx, receipt report.Receipt) (report.Receipt, error) {
	var stored []byte
	err := tx.QueryRow(ctx, `
		select original_reply from workflow_run_report_acceptances
		where receipt_id = $1
		order by (convert_from(original_reply, 'UTF8')::jsonb->>'status' = 'accepted') desc nulls last
		limit 1
	`, receipt.ID).Scan(&stored)
	if errors.Is(err, pgx.ErrNoRows) {
		if receipt.Status != report.Historical {
			receipt.Status, receipt.Reason = report.Accepted, ""
		}
		return receipt, nil
	}
	if err != nil {
		return report.Receipt{}, fmt.Errorf("read the original report answer: %w", err)
	}
	if len(stored) == 0 {
		return report.Receipt{}, errors.New("the receipt has no original report answer")
	}
	var answer report.Receipt
	if err := json.Unmarshal(stored, &answer); err != nil {
		return report.Receipt{}, fmt.Errorf("decode the original report answer: %w", err)
	}
	return answer, nil
}

func checkReportHandoffText(body string) error {
	if body != "" {
		for field, prose := range handoffTexts(body) {
			if refused := blockBoundError(itemblocks.Check("body"+field, prose)); refused != nil {
				return refused
			}
		}
	}
	return nil
}

func (s *server) getRunReport(w http.ResponseWriter, r *http.Request) {
	s.readRunReport(w, r, runReportRecovery{})
}

func (s *server) replayRunReport(w http.ResponseWriter, r *http.Request, point runReportRecovery, stored []byte) {
	if point.Answer == nil && len(stored) != 0 {
		var answer report.Receipt
		if err := json.Unmarshal(stored, &answer); err != nil {
			s.writeHandlerError(w, r, fmt.Errorf("read the original report answer: %w", err))
			return
		}
		point.Answer = &answer
	}
	s.readRunReport(w, r, point)
}

func (s *server) readRunReport(w http.ResponseWriter, r *http.Request, point runReportRecovery) {
	writer, err := s.requestWriter(r, nil)
	if err != nil {
		s.writeAuthenticationError(w, r, err)
		return
	}
	target, err := runReportTargetOf(r)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	ctx := r.Context()
	if hidesIssue(ctx, target.issue) {
		writeError(w, r, apicode.IssueNotFound, "issue not found")
		return
	}
	pool, err := s.readyPool()
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	var project string
	if err := pool.QueryRow(ctx, `select project_key from issues where key = $1`, target.issue).Scan(&project); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			err = errorf(apicode.IssueNotFound, "issue not found")
		}
		s.writeHandlerError(w, r, err)
		return
	}
	teamProject, teamIssue, err := taskRunAuthority(ctx, pool, target.issue, target.run)
	if err == nil {
		err = taskSourceScope(ctx, pool, writer, target.issue)
	}
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if teamIssue != "" && writer.callerProject != teamProject {
		s.writeHandlerError(w, r, errReportSession)
		return
	}
	if teamProject != "" {
		project = teamProject
	}
	replay := point.Receipt != ""
	if replay {
		target.receipt = point.Receipt
	}
	var receipt report.Receipt
	if target.receipt == "" {
		receipt, err = workflowstore.LatestRunReport(ctx, pool, target.issue, target.run)
	} else {
		receipt, err = workflowstore.ReadRunReport(ctx, pool, target.issue, target.run, target.receipt)
	}
	if errors.Is(err, pgx.ErrNoRows) {
		err = errReportMissing
	}
	if err == nil {
		if replay {
			input := v2Body[report.Submission](r)
			_, err = reportSubmitter(r, writer, project, input, receipt.Session)
			if err == nil {
				err = checkReportReplayBinding(ctx, pool, input, receipt)
			}
		} else if !writer.provesProjectDaemon(project) && writer.caller.ID != receipt.Session {
			err = errReportSession
		}
	}
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if replay {
		if point.Answer == nil {
			s.writeHandlerError(w, r, errors.New("the request key has no original report answer"))
			return
		}
		receipt = *point.Answer
	}
	WriteJSON(w, http.StatusOK, receipt)
}

func checkReportReplayBinding(ctx context.Context, pool *store.Pool, input report.Submission, receipt report.Receipt) error {
	binding, err := runReportUUID("binding_id", input.BindingID)
	if err != nil {
		return err
	}
	launch, err := workflowstore.ReadRunLaunch(ctx, pool, receipt.Issue, receipt.Run, int64(receipt.Launch))
	if errors.Is(err, pgx.ErrNoRows) {
		return errReportMissing
	}
	if err != nil {
		return err
	}
	if !launch.DurableReports {
		return errReportWriteRoute
	}
	if input.Launch != receipt.Launch || binding != launch.BindingID {
		return errReportStale
	}
	return nil
}

func (s *server) putRunReportReturn(w http.ResponseWriter, r *http.Request) {
	s.mutateRunReport(w, r, true, func(write *runReportWrite) (any, error) {
		reason := pmdoc.LineFeeds(v2Body[runReportReturnInput](r).Reason)
		if strings.TrimSpace(reason) == "" {
			return nil, errorf(apicode.RunReportInput, "reason is required")
		}
		return s.disposition(write, report.Returned, reason)
	})
}

func (s *server) putRunReportApplication(w http.ResponseWriter, r *http.Request) {
	s.mutateRunReport(w, r, true, func(write *runReportWrite) (any, error) {
		return s.disposition(write, report.Applied, "")
	})
}

func (s *server) disposition(write *runReportWrite, state, reason string) (report.Receipt, error) {
	ctx := write.request.Context()
	receipt, err := workflowstore.ReadRunReport(ctx, write.tx, write.issue, write.run, write.receipt)
	if errors.Is(err, pgx.ErrNoRows) {
		return report.Receipt{}, errReportMissing
	}
	if err != nil {
		return report.Receipt{}, err
	}
	repeated := receipt.Status == state && receipt.Reason == reason
	if !repeated && receipt.Status != report.Accepted {
		return report.Receipt{}, errorf(apicode.RunReportConflict, "only an accepted receipt can change disposition")
	}
	if repeated && state != report.Returned {
		return receipt, nil
	}
	launch, err := workflowstore.ReadRunLaunch(ctx, write.tx, write.issue, write.run, int64(receipt.Launch))
	if err != nil {
		return report.Receipt{}, err
	}
	if launch.Placement != nil && state == report.Returned {
		return s.returnNativeTaskReport(write, launch, receipt, reason, repeated)
	}
	if repeated {
		return receipt, nil
	}
	if launch.Placement == nil {
		run, err := write.projectedRun()
		if err != nil {
			return report.Receipt{}, err
		}
		if launch.Retired || run.Result == "stopped" {
			return report.Receipt{}, errReportStale
		}
	}
	if err := workflowstore.SetRunReportDisposition(ctx, write.tx, receipt, launch, state, reason); err != nil {
		return report.Receipt{}, taskWriteError(err)
	}
	receipt.Status, receipt.Reason = state, reason
	return receipt, nil
}

func (s *server) returnNativeTaskReport(write *runReportWrite, launch workflowstore.RunLaunch, receipt report.Receipt, reason string, repeated bool) (report.Receipt, error) {
	ctx := taskDependencyContext(write.request.Context(), write.writer.callerProject)
	if !write.writer.provesProjectDaemon(write.project) {
		return report.Receipt{}, errReportDaemon
	}
	if err := s.recheckBrokerWriter(write.request, write.tx, write.writer.caller); err != nil {
		return report.Receipt{}, err
	}
	workflow, err := workflowstore.ReadTaskWorkflow(ctx, write.tx, write.issue)
	if err != nil {
		return report.Receipt{}, err
	}
	attempt := workflow.Attempt(write.run)
	if attempt == nil || !workflow.Open || !attempt.Current || attempt.Delivered || attempt.Step != nil ||
		attempt.Definition.Role != "implementer" || launch.Retired || !launch.DurableReports || launch.Session == "" {
		return report.Receipt{}, errReportStale
	}
	slot := workflow.Slot(attempt.TaskKey)
	latest := attempt.LatestLaunch()
	if slot == nil || slot.Attempt != attempt.ID || slot.TeamRun != attempt.TeamRun || slot.Cancelled || slot.ClosedAt != nil ||
		latest == nil || latest.Number != launch.Number || latest.Session != launch.Session || latest.EndedAt != nil {
		return report.Receipt{}, errReportStale
	}
	if err := requireCurrentTaskLaunchTeam(ctx, write.tx, workflow, attempt); err != nil {
		return report.Receipt{}, err
	}
	teamIssue := attempt.TeamIssue
	if teamIssue == "" {
		teamIssue = write.issue
	}
	if teamIssue != write.issue {
		return report.Receipt{}, errReportStale
	}
	if err := requireUnstoppedTaskLaunch(ctx, write.tx, write.runReportTarget, launch.Number, teamIssue); err != nil {
		return report.Receipt{}, err
	}
	headers := write.request.Header
	if headers.Get("X-Dispatch-Task-Session") == "" || headers.Get("X-Dispatch-Task-Team") == "" || headers.Get("X-Dispatch-Task-Binding") == "" {
		return report.Receipt{}, errReportSession
	}
	if err := authorizeTaskLaunchSession(ctx, write.tx, write.runReportTarget, launch.Number, write.writer, attempt, latest, true, headers); err != nil {
		return report.Receipt{}, err
	}
	if repeated {
		return receipt, nil
	}
	if attempt.Report == nil || attempt.Report.ID != receipt.ID || !receipt.ForLaunch(write.issue, attempt.ID, uint64(launch.Number), launch.Session) {
		return report.Receipt{}, errReportStale
	}
	for _, dependent := range workflow.Attempts {
		if slices.ContainsFunc(dependent.Inputs, func(input workflowstore.AttemptInput) bool { return input.Attempt == attempt.ID }) {
			return report.Receipt{}, errReportStale
		}
	}
	if err := workflowstore.ReturnTaskRunReport(ctx, write.tx, receipt, reason); err != nil {
		return report.Receipt{}, taskWriteError(err)
	}
	if err := workflowstore.TaskReadinessChanged(ctx, write.tx, workflow.Plan, []string{slot.ID}); err != nil {
		return report.Receipt{}, err
	}
	event, err := s.appendEvent(ctx, write.tx, issueOwner(write.issue).event(report.ReturnEvent, write.writer.actor,
		report.Wake{Run: receipt.Run, Receipt: receipt.ID}))
	if err != nil {
		return report.Receipt{}, err
	}
	write.events = append(write.events, event)
	receipt.Status, receipt.Reason = report.Returned, reason
	return receipt, nil
}

var (
	runReportInputRefusal     = apicode.Refusal{Condition: apicode.RunReportInputInvalid, Code: apicode.RunReportInput}
	runReportForbiddenRefusal = apicode.Refusal{Condition: apicode.RunReportCallerWrong, Code: apicode.RunReportForbidden}
	runReportMissingRefusal   = apicode.Refusal{Condition: apicode.RunReportAbsent, Code: apicode.RunReportMissing}
	runReportConflictRefusal  = apicode.Refusal{Condition: apicode.RunReportDoesNotStand, Code: apicode.RunReportConflict}
)
