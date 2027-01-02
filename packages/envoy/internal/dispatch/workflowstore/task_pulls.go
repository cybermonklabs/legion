package workflowstore

import (
	"context"
	"errors"
	"iter"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type taskPullID struct {
	repository string
	number     int
}

// taskPullState holds a pull request's delivery facts that the snapshot does not serialize.
type taskPullState struct {
	applicabilityBranch, applicabilityRepository    string
	carriedReceipts, joinedReceipts, landedReceipts []string
	keptReceipts, provedReceipts                    []string
	joinedMerge, pendingJoiner                      string
	repositoryID, pullRequestID                     int64
	stateAt                                         *time.Time
	mergedAt                                        *time.Time
	unownedJoin                                     bool
	currentConflict                                 bool
	namedObservationOnly                            bool
	reviewCheckPolicy                               *taskPullWindowReadiness
	// latest marks the latest observation under its lowercased name, the one Pull returns.
	latest bool
}

// ReviewInputPull finds the current pull named by the review's attested producer results.
// A pull number can narrow the selection to an attested producer's launch-bound result.
func (w *TaskWorkflow) ReviewInputPull(review *TaskAttempt, placement *report.Placement) *TaskPull {
	hint := placement.PullRequest
	if placement.Repository == "" || placement.Revision == "" && hint == 0 {
		return nil
	}
	var target *TaskPull
	for _, edge := range review.Inputs {
		if !edge.Attests {
			continue
		}
		source := w.Attempt(edge.Attempt)
		if source == nil {
			return nil
		}
		task := w.TaskForAttempt(source)
		if !task.ProducesWork() {
			pull := ResultPullRequest(source)
			if !mergeResultMatchesPlacement(source, pull) ||
				source.Report.PullRequest == nil && !report.IsProducerTask(task.Role, task.Type, nil) ||
				w.MergeProducer(pull.Repository, pull.Number) != source {
				continue
			}
		}
		receipt := source.Report
		if receipt == nil {
			return nil
		}
		named := receipt.PullRequest
		if hint > 0 {
			named = ResultPullRequest(source)
		}
		if named == nil || !strings.EqualFold(named.Repository, placement.Repository) ||
			hint > 0 && hint != named.Number || placement.Revision != "" && receipt.Commit != placement.Revision {
			continue
		}
		if w.TaskResultAttempt(w.Slot(source.TaskKey)) != source || !source.PassStands && !source.Delivered {
			return nil
		}
		launch := source.LatestLaunch()
		if launch == nil || launch.Session == "" ||
			!receipt.ForLaunch(w.Issue, source.ID, uint64(launch.Number), launch.Session) {
			return nil
		}
		pull := w.Pull(placement.Repository, named.Number)
		if pull == nil || pull.Head != receipt.Commit || !commitid.Valid(pull.Head) || commitid.Zero(pull.Head) ||
			!strings.EqualFold(pull.HeadRepository, placement.Repository) || pull.State != "open" && pull.State != "merged" {
			return nil
		}
		current := w.pullFacts(pull)
		delivery := w.DeliveryPull(source)
		if !current.latest || delivery == nil {
			return nil
		}
		identity := w.pullFacts(delivery)
		if current.repositoryID != identity.repositoryID || current.pullRequestID != identity.pullRequestID {
			return nil
		}
		if target != nil && target.Number != pull.Number {
			return nil
		}
		target = pull
	}
	return target
}

type ReviewPullIdentity struct {
	Observed ReportPullIdentity
	CanPost  bool
}

// ReviewLaunchPullIdentity binds a comparison to the known current observation.
// Posting also requires the original assignment's immutable identity.
func (w *TaskWorkflow) ReviewLaunchPullIdentity(ctx context.Context, q store.Queryer, review *TaskAttempt,
	placement *report.Placement, opening *report.ResultPullRequest) (*ReviewPullIdentity, error) {
	if placement.PullRequest <= 0 || !commitid.Valid(placement.Revision) || commitid.Zero(placement.Revision) {
		return nil, nil
	}
	pull := w.Pull(placement.Repository, placement.PullRequest)
	if pull == nil || pull.Head != placement.Revision || !strings.EqualFold(pull.HeadRepository, placement.Repository) ||
		pull.State != "open" && pull.State != "merged" {
		return nil, nil
	}
	facts := w.pullFacts(pull)
	if !facts.latest {
		return nil, nil
	}
	current := ReportPullIdentity{RepositoryID: facts.repositoryID, PullID: facts.pullRequestID}
	var original ReportPullIdentity
	switch {
	case opening != nil:
		original = ReportPullIdentity{RepositoryID: opening.RepositoryID, PullID: opening.PullID}
	case review.Definition.PullRequest > 0:
		repository := review.Definition.Repository
		if repository == "" {
			repository = placement.Repository
		}
		var err error
		original, err = TaskBoundPullIdentity(ctx, q, w.Issue, review.TaskKey, repository, review.Definition.PullRequest)
		if errors.Is(err, pgx.ErrNoRows) {
			if review.PreparedPlacement == nil {
				return nil, nil
			}
		} else if err != nil {
			return nil, err
		}
	default:
		if !current.Known() || w.ReviewInputPull(review, placement) != pull {
			return nil, nil
		}
		original = current
	}
	if original != (ReportPullIdentity{}) && (!original.Known() || original != current) {
		return nil, nil
	}
	return &ReviewPullIdentity{Observed: current, CanPost: original.Known()}, nil
}

func (w *TaskWorkflow) PullRequestsForClose() []TaskPull {
	pulls := slices.Clone(w.closeOpenPulls)
	for pull := range w.pullObservations() {
		if pull.State != "open" {
			pulls = append(pulls, *pull)
		}
	}
	return pulls
}

// pullObservations yields each current pull occurrence (PullRequests), then the issue's other
// attributed occurrences of the same pulls (readOtherPullObservations): another spelling of a
// name, or another name with the same immutable IDs. Name and identity checks read them all.
func (w *TaskWorkflow) pullObservations() iter.Seq[*TaskPull] {
	return func(yield func(*TaskPull) bool) {
		for i := range w.PullRequests {
			if !yield(&w.PullRequests[i]) {
				return
			}
		}
		for i := range w.otherPullObservations {
			if !yield(&w.otherPullObservations[i]) {
				return
			}
		}
	}
}

// Pull returns the latest observation stored under the pull's lowercased name; PullRequests can hold
// several spellings of one name, each its own observation.
func (w *TaskWorkflow) Pull(repo string, number int) *TaskPull {
	return w.pullByName(w.PullRequests, repo, number)
}

func (w *TaskWorkflow) pullByName(pulls []TaskPull, repo string, number int) *TaskPull {
	var found *TaskPull
	for i := range pulls {
		p := &pulls[i]
		if strings.EqualFold(p.Repository, repo) && p.Number == number {
			if w.pullFacts(p).latest {
				return p
			}
			if found == nil {
				found = p
			}
		}
	}
	return found
}

// pullFacts answers a pull request's stored delivery facts that the snapshot does not serialize.
func (w *TaskWorkflow) pullFacts(pull *TaskPull) taskPullState {
	if pull == nil {
		return taskPullState{}
	}
	return w.pullState[taskPullID{pull.Repository, pull.Number}]
}

func (w *TaskWorkflow) addPull(pull TaskPull, facts taskPullState) {
	if w.pullState == nil {
		w.pullState = make(map[taskPullID]taskPullState)
	}
	pull.RepositoryID, pull.PullID = facts.repositoryID, facts.pullRequestID
	w.pullState[taskPullID{pull.Repository, pull.Number}] = facts
	if facts.namedObservationOnly {
		w.namedPullObservations = append(w.namedPullObservations, pull)
		return
	}
	w.PullRequests = append(w.PullRequests, pull)
}

func (w *TaskWorkflow) ReportedPull(attempt *TaskAttempt) *TaskPull {
	pull := ResultPullRequest(attempt)
	if pull == nil {
		return nil
	}
	return w.Pull(pull.Repository, pull.Number)
}

// PullAgents names the sessions that work a pull request of the issue: Merger, the session of the
// generated merger whose merged work reports the pull request, and Reporter, the session of the work
// whose report names the pull request at the head. Each is "" where its attempt's latest launch
// ended, retired or had its scope ended.
type PullAgents struct {
	Merger   string
	Reporter string
}

// ReadPullAgents reads the PullAgents of pull request number of repo at head on issue. It reads the
// issue's task facts only where the issue has a launch that has neither ended nor retired, and it
// derives no task standing or delivery readiness.
func ReadPullAgents(ctx context.Context, q store.Queryer, issue, repo string, number int, head string) (PullAgents, error) {
	var live bool
	if err := q.QueryRow(ctx, `select exists (
		select from workflow_run_launches where issue_key = $1 and ended_at is null and not retired
	)`, issue).Scan(&live); err != nil || !live {
		return PullAgents{}, err
	}
	workflow, err := readTaskWorkflowFacts(ctx, q, issue)
	if err != nil {
		return PullAgents{}, err
	}
	return workflow.PullAgents(repo, number, head), nil
}

// PullAgents returns the sessions that work pull request number of repo at head. Of several mergers
// or reporters, the attempt that started last names the session.
func (w *TaskWorkflow) PullAgents(repo string, number int, head string) PullAgents {
	current := w.pullFacts(w.Pull(repo, number))
	if !current.latest {
		if named := w.pullFacts(w.pullByName(w.namedPullObservations, repo, number)); named.latest {
			current = named
		}
	}
	var merger, reporter *TaskAttempt
	for i := range w.Attempts {
		attempt := &w.Attempts[i]
		if source := w.MergerSource(attempt); source != nil && w.reportsPull(source, current, repo, number) {
			merger = newerAttempt(merger, attempt)
		}
		if head != "" && attempt.Report != nil && attempt.Report.Commit == head && w.TaskForAttempt(attempt).ProducesWork() &&
			w.reportsPull(attempt, current, repo, number) {
			reporter = newerAttempt(reporter, attempt)
		}
	}
	return PullAgents{Merger: liveSession(merger), Reporter: liveSession(reporter)}
}

func (w *TaskWorkflow) reportsPull(attempt *TaskAttempt, current taskPullState, repo string, number int) bool {
	pull := w.RecordedResultPull(attempt)
	if pull == nil {
		return false
	}
	if current.repositoryID > 0 && current.pullRequestID > 0 {
		return pull.RepositoryID == current.repositoryID && pull.PullID == current.pullRequestID
	}
	return pull.Number == number && strings.EqualFold(pull.Repository, repo)
}

func newerAttempt(found, attempt *TaskAttempt) *TaskAttempt {
	if found == nil || attempt.StartedAt != nil && (found.StartedAt == nil || attempt.StartedAt.After(*found.StartedAt)) {
		return attempt
	}
	return found
}

func liveSession(attempt *TaskAttempt) string {
	if attempt == nil {
		return ""
	}
	launch := attempt.LatestLaunch()
	if launch == nil || launch.Retired || launch.EndedAt != nil || launch.ScopeEndedAt != nil {
		return ""
	}
	return launch.Session
}

func (w *TaskWorkflow) ReportedPullObservation(attempt *TaskAttempt) *TaskPull {
	pull := ResultPullRequest(attempt)
	if pull == nil {
		return nil
	}
	current := w.Pull(pull.Repository, pull.Number)
	if w.pullFacts(current).latest {
		return current
	}
	if observation := w.pullByName(w.namedPullObservations, pull.Repository, pull.Number); observation != nil {
		return observation
	}
	return current
}

func (w *TaskWorkflow) ReportedPullMergeObserved(attempt *TaskAttempt) bool {
	if attempt == nil {
		return false
	}
	pull := w.ReportedPullObservation(attempt)
	if pull != nil && w.DeliveryMerge(pull) != "" {
		return true
	}
	if w.DeliveryPull(attempt) != nil {
		return false
	}
	if pull == nil {
		if reported := ResultPullRequest(attempt); reported != nil {
			pull = w.pullByName(w.otherPullObservations, reported.Repository, reported.Number)
		}
	}
	return pull != nil && pull.State == "merged" && pull.Merge != ""
}

func (w *TaskWorkflow) DeliveryPull(attempt *TaskAttempt) *TaskPull {
	if attempt == nil || attempt.Report == nil {
		return nil
	}
	state := w.byAttempt[attempt.ID]
	repositoryID, pullID := state.pullRepositoryID, state.pullRequestID
	if repositoryID <= 0 || pullID <= 0 {
		pull, _ := w.legacyNamedPull(attempt)
		if pull == nil {
			return nil
		}
		facts := w.pullFacts(pull)
		repositoryID, pullID = facts.repositoryID, facts.pullRequestID
	} else if !state.identityChecked {
		if _, ambiguous := w.namedDeliveryPull(ResultPullRequest(attempt), true); ambiguous {
			return nil
		}
	}
	var match, delivered *TaskPull
	var firstMergedAt, lastClosedAt *time.Time
	var undatedClosure bool
	var mergedHead, mergeCommit string
	for pull := range w.pullObservations() {
		facts := w.pullFacts(pull)
		if facts.repositoryID != repositoryID || facts.pullRequestID != pullID {
			continue
		}
		switch pull.State {
		case "closed":
			if facts.stateAt == nil {
				undatedClosure = true
			} else if lastClosedAt == nil || facts.stateAt.After(*lastClosedAt) {
				lastClosedAt = facts.stateAt
			}
		case "merged":
			if facts.stateAt != nil && (firstMergedAt == nil || facts.stateAt.Before(*firstMergedAt)) {
				firstMergedAt = facts.stateAt
			}
			if pull.Head != "" {
				if mergedHead != "" && mergedHead != pull.Head {
					return nil
				}
				mergedHead = pull.Head
			}
			if pull.Merge != "" {
				if mergeCommit != "" && mergeCommit != pull.Merge {
					return nil
				}
				mergeCommit = pull.Merge
			}
		}
		merge := w.DeliveryMerge(pull)
		if merge != "" {
			if delivered != nil && w.DeliveryMerge(delivered) != merge {
				return nil
			}
			if delivered == nil {
				delivered = pull
			}
		}
		match = pull
	}
	// A renamed pull can reopen after closing, but a later observation cannot undo a merge.
	if firstMergedAt != nil && lastClosedAt != nil && lastClosedAt.After(*firstMergedAt) {
		return nil
	}
	if delivered != nil {
		// Without both times, a closed observation cannot be placed before the merge.
		if undatedClosure || (lastClosedAt != nil && firstMergedAt == nil) {
			return nil
		}
		return delivered
	}
	return match
}

// AmbiguousLegacyPull returns the reported repository and number when multiple attributed pulls match a legacy receipt.
func (w *TaskWorkflow) AmbiguousLegacyPull(attempt *TaskAttempt) *report.ResultPullRequest {
	_, ambiguous := w.legacyNamedPull(attempt)
	return ambiguous
}

// UnanchoredLegacyPull reports a legacy receipt whose launch recorded no GitHub ids of its pull
// request: no observation can deliver it (R34).
func (w *TaskWorkflow) UnanchoredLegacyPull(attempt *TaskAttempt) bool {
	if !w.legacyReceipt(attempt) {
		return false
	}
	repositoryID, pullID := launchAnchor(attempt)
	return repositoryID <= 0 || pullID <= 0
}

func (w *TaskWorkflow) legacyReceipt(attempt *TaskAttempt) bool {
	if attempt == nil || attempt.Report == nil || attempt.Report.Commit == "" {
		return false
	}
	state := w.byAttempt[attempt.ID]
	return !state.identityChecked && state.pullRepositoryID == 0 && state.pullRequestID == 0
}

// launchAnchor is GitHub's ids of the pull request the reported launch recorded, 0 where none.
func launchAnchor(attempt *TaskAttempt) (repositoryID, pullID int64) {
	for _, launch := range attempt.Launches {
		if uint64(launch.Number) == attempt.Report.Launch && launch.Placement != nil {
			return launch.Placement.RepositoryID, launch.Placement.PullID
		}
	}
	return 0, 0
}

// legacyNamedPull lets a receipt without ids name its pull request, but credits only the
// observation holding the ids its launch recorded: never the name alone (R34).
func (w *TaskWorkflow) legacyNamedPull(attempt *TaskAttempt) (*TaskPull, *report.ResultPullRequest) {
	if !w.legacyReceipt(attempt) {
		return nil, nil
	}
	reported := ResultPullRequest(attempt)
	match, ambiguous := w.namedDeliveryPull(reported, false)
	if ambiguous {
		return nil, reported
	}
	repositoryID, pullID := launchAnchor(attempt)
	if match == nil || repositoryID <= 0 || pullID <= 0 ||
		w.pullFacts(match).repositoryID != repositoryID || w.pullFacts(match).pullRequestID != pullID {
		return nil, nil
	}
	return match, nil
}

func (w *TaskWorkflow) namedDeliveryPull(reported *report.ResultPullRequest, allowSameIdentity bool) (*TaskPull, bool) {
	if reported == nil {
		return nil, false
	}
	var match *TaskPull
	for pull := range w.pullObservations() {
		if pull.Number != reported.Number || !strings.EqualFold(pull.Repository, reported.Repository) {
			continue
		}
		if match != nil {
			held, other := w.pullFacts(match), w.pullFacts(pull)
			if !allowSameIdentity || held.repositoryID <= 0 || held.pullRequestID <= 0 ||
				held.repositoryID != other.repositoryID || held.pullRequestID != other.pullRequestID {
				return nil, true
			}
			continue
		}
		match = pull
	}
	return match, false
}

// ResultPullRequest returns the reported output, or the pull request bound to the launch that
// filed the report.
func ResultPullRequest(attempt *TaskAttempt) *report.ResultPullRequest {
	if attempt.Report == nil {
		return nil
	}
	if output := attempt.Report.PullRequest; output != nil {
		return output
	}
	for _, launch := range slices.Backward(attempt.Launches) {
		if uint64(launch.Number) == attempt.Report.Launch && launch.Placement != nil && launch.Placement.PullRequest > 0 {
			return &report.ResultPullRequest{Repository: launch.Placement.Repository, Number: launch.Placement.PullRequest}
		}
	}
	return nil
}

// RecordedResultPull returns the result's pull with the immutable identity held by its report or matching launch.
func (w *TaskWorkflow) RecordedResultPull(attempt *TaskAttempt) *report.ResultPullRequest {
	ref := ResultPullRequest(attempt)
	if ref == nil {
		return nil
	}
	resolved := *ref
	state := w.byAttempt[attempt.ID]
	if state.pullRepositoryID > 0 || state.pullRequestID > 0 {
		resolved.RepositoryID, resolved.PullID = state.pullRepositoryID, state.pullRequestID
		return &resolved
	}
	for _, launch := range attempt.Launches {
		p := launch.Placement
		if uint64(launch.Number) == attempt.Report.Launch && p != nil && p.PullRequest == resolved.Number &&
			strings.EqualFold(p.Repository, resolved.Repository) && resolved.MatchesIdentity(p.RepositoryID, p.PullID) {
			resolved.RepositoryID, resolved.PullID = p.RepositoryID, p.PullID
			break
		}
	}
	return &resolved
}
