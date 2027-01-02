package workflowstore

import (
	"cmp"
	"context"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type taskCheckHead struct{ repository, head string }

type taskCIObservation struct {
	resultID, logURL, jobName *string
}

type taskFailedCheckPublication struct {
	serial  int64
	results []string
}

type taskCheckState struct {
	pullRequests       []int
	ci                 map[string]taskCIObservation
	failed             map[string]taskFailedCheckPublication
	checkArtifact      string
	pullChecks         *PublishedPullChecks
	scopePending       bool
	scopeStampMismatch bool
	basisOwed          bool
}

// PublishedPullChecks records the check scopes at one repository and revision.
// The event cursor binds the projection to the containing check state set.
type PublishedPullChecks struct {
	EventSeq            int64                `json:"event_seq"`
	VerificationVersion int                  `json:"verification_version"`
	Pulls               []PullCheckScope     `json:"pulls"`
	RevisionChecks      []RevisionCheckScope `json:"revision_checks"`
}

// RevisionCheckScope records an ordinary check at the standalone revision.
type RevisionCheckScope struct {
	Check   string   `json:"check"`
	State   string   `json:"state"`
	Reason  string   `json:"reason"`
	Results []string `json:"results"`
}

type PullCheckScope struct {
	Repository string   `json:"repository"`
	Number     int      `json:"number"`
	Branch     string   `json:"branch"`
	Checks     []string `json:"checks"`
}

func (w *TaskWorkflow) readChecks(ctx context.Context, q store.Queryer) error {
	return readTaskRows(ctx, q, w.Issue, `
		select s.repo, s.head_sha, coalesce(v.serial, 0), s.pull_requests, s.pull_checks, s.event_seq, coalesce(s.check_artifact_id::text, ''),
		       exists (select from check_state_pull_scope_owed o where o.issue_key = s.issue_key),
		       coalesce(s.verification_serial <= v.verification_serial and v.basis_owed is null and v.parent_verification_owed is null, false),
		       v.basis_owed is not null or v.parent_verification_owed is not null,
		       ids.id, coalesce(c.state, 'unknown'), coalesce(c.reason, ''), coalesce(c.ci_case, ''), coalesce(c.event_seq, 0),
		       c.ci_result_id, c.ci_log_url, c.ci_job_name,
		       coalesce((e.payload->>'serial')::bigint, 0), e.payload->'results'
		from check_state_sets s left join check_state_serials v using (issue_key)
		left join lateral unnest(s.checks) ids(id) on true
		left join check_states c on c.issue_key = s.issue_key and c.repo = s.repo and c.head_sha = s.head_sha and c.check_block_id = ids.id
		left join events e on e.issue_key = c.issue_key and e.seq = c.event_seq and e.type = 'check.state_changed'
			and c.state = 'no' and c.reason = 'fail' and c.ci_case = ''
			and exists (select from workflow_task_defects where issue_key = $1)
		where s.issue_key = $1 order by s.repo, s.head_sha, ids.id`, func(row pgx.Rows) error {
		var repo, head, artifact string
		var serial int64
		var current, scopePending, basisOwed bool
		var pullRequests []int
		var scope *PublishedPullChecks
		var scopeSeq int64
		var id *string
		var check TaskCheck
		var ci taskCIObservation
		var failure taskFailedCheckPublication
		if err := row.Scan(&repo, &head, &serial, &pullRequests, &scope, &scopeSeq, &artifact, &scopePending, &current, &basisOwed, &id, &check.State, &check.Reason,
			&check.CI, &check.Cursor, &ci.resultID, &ci.logURL, &ci.jobName, &failure.serial, &failure.results); err != nil {
			return err
		}
		if len(w.Checks) == 0 || w.Checks[len(w.Checks)-1].Repository != repo || w.Checks[len(w.Checks)-1].Head != head {
			w.Checks = append(w.Checks, TaskCheckSet{Repository: repo, Head: head, Serial: serial,
				Current: current, Checks: []TaskCheck{}})
			if w.checkState == nil {
				w.checkState = make(map[taskCheckHead]taskCheckState)
			}
			w.checkState[taskCheckHead{repo, head}] = taskCheckState{pullRequests: pullRequests, checkArtifact: artifact, pullChecks: scope,
				scopePending: scopePending, basisOwed: basisOwed, scopeStampMismatch: scope != nil && (scopeSeq == 0 || scope.EventSeq != scopeSeq)}
		}
		if id != nil {
			check.ID = *id
			set := &w.Checks[len(w.Checks)-1]
			set.Checks = append(set.Checks, check)
			if ci.resultID != nil || ci.logURL != nil || ci.jobName != nil {
				key := taskCheckHead{repo, head}
				facts := w.checkState[key]
				if facts.ci == nil {
					facts.ci = make(map[string]taskCIObservation)
				}
				facts.ci[check.ID] = ci
				w.checkState[key] = facts
			}
			if failure.serial > 0 && len(failure.results) != 0 {
				key := taskCheckHead{repo, head}
				facts := w.checkState[key]
				if facts.failed == nil {
					facts.failed = make(map[string]taskFailedCheckPublication)
				}
				facts.failed[check.ID] = failure
				w.checkState[key] = facts
			}
		}
		return nil
	})
}

func (w *TaskWorkflow) checkSet(repository, head string) *TaskCheckSet {
	for i := range w.Checks {
		set := &w.Checks[i]
		if strings.EqualFold(set.Repository, repository) && set.Head == head {
			return set
		}
	}
	return nil
}

// checkFacts answers a check set's stored facts that the snapshot does not serialize.
func (w *TaskWorkflow) checkFacts(set *TaskCheckSet) taskCheckState {
	if set == nil {
		return taskCheckState{}
	}
	return w.checkState[taskCheckHead{set.Repository, set.Head}]
}

// PullChecksAllowMerge reads the publisher's current applicability, then its
// existing verdicts. A present scope with no checks is a known empty scope.
func (w *TaskWorkflow) PullChecksAllowMerge(source *TaskAttempt, pull *TaskPull) bool {
	if w.verificationArtifact == "" {
		return true
	}
	set := w.checkSet(w.pullCheckRepository(pull), pull.Head)
	facts := w.checkFacts(set)
	ids, known := w.scopedPullChecks(set, facts, pull)
	if !known {
		return false
	}
	defects := w.mergeDefectCheckResults(source, pull, facts, ids)
	for _, id := range ids {
		if !slices.ContainsFunc(set.Checks, func(check TaskCheck) bool {
			return check.ID == id && check.Cursor != 0 && check.State == model.PassStandsYes
		}) && len(defects[id]) == 0 {
			return false
		}
	}
	return true
}

// MergeDefectCheckResults gives the exact failed results that no longer hold this pull because
// an independent tester traced the failures to inputs already merged outside the plan.
func (w *TaskWorkflow) MergeDefectCheckResults(source *TaskAttempt, pull *TaskPull, head string) map[string][]string {
	if pull == nil || pull.Head != head {
		return nil
	}
	set := w.checkSet(w.pullCheckRepository(pull), pull.Head)
	facts := w.checkFacts(set)
	ids, known := w.scopedPullChecks(set, facts, pull)
	if !known {
		return nil
	}
	return w.mergeDefectCheckResults(source, pull, facts, ids)
}

func (w *TaskWorkflow) mergeDefectCheckResults(source *TaskAttempt, pull *TaskPull, facts taskCheckState, ids []string) map[string][]string {
	if source == nil || pull.State != "open" || len(facts.failed) == 0 || len(w.Defects) == 0 {
		return nil
	}
	results := make(map[string][]string)
	for i := range w.Attempts {
		tester := &w.Attempts[i]
		if !w.testerFailureAttributedOutsideMerge(tester, source, pull) {
			continue
		}
		for _, id := range ids {
			failure := facts.failed[id]
			if failure.serial <= tester.CheckSerial && slices.Contains(tester.ChecksNotPassed, id) && len(failure.results) != 0 {
				results[id] = failure.results
			}
		}
	}
	return results
}

func (w *TaskWorkflow) testerFailureAttributedOutsideMerge(tester, source *TaskAttempt, pull *TaskPull) bool {
	if !tester.PassStands || tester.Report == nil || tester.Report.Verdict != "fail" ||
		len(tester.Report.FailedTasks) == 0 || tester.CheckSerial <= 0 ||
		!w.TaskForAttempt(tester).Testing() || !slices.Contains(tester.Independent, source.TaskKey) ||
		!slices.Contains(tester.Inputs, AttemptInput{Attempt: source.ID, Attests: true}) {
		return false
	}
	launch := reportingTaskLaunch(tester)
	if launch == nil || launch.Placement == nil || testedHead(tester, launch.Placement) != pull.Head {
		return false
	}
	targets, matching := 0, 0
	bound := w.visitTestingCheckTargets(tester, launch.Placement, pull.Head, func(_ string, candidate *TaskPull, _ int) {
		targets++
		if candidate != nil && candidate.Head == pull.Head && candidate.Number == pull.Number &&
			strings.EqualFold(candidate.Repository, pull.Repository) {
			matching++
		}
	})
	if !bound || targets != 1 || matching != 1 {
		return false
	}
	failed, named := TaskFailureTargets(w, tester, tester.Report.FailedTasks)
	if !named || len(failed) == 0 {
		return false
	}
	for _, id := range failed {
		input := w.Attempt(id)
		merged := w.DeliveryPull(input)
		if input == nil || !input.Delivered || id == source.ID || merged == nil ||
			!merged.Protected || merged.State != "merged" || merged.Merge == "" ||
			merged.Number == pull.Number || merged.Base != pull.Base || !strings.EqualFold(merged.Repository, pull.Repository) ||
			w.SeparatelyMerges(PlanTask(input.Definition)) ||
			!slices.Contains(w.Defects, TaskDefect{Attempt: id, Receipt: tester.Report.ID}) {
			return false
		}
	}
	return true
}

func (w *TaskWorkflow) pullCheckRepository(pull *TaskPull) string {
	return cmp.Or(w.pullFacts(pull).applicabilityRepository, pull.Repository)
}

func scopeCurrent(set *TaskCheckSet, facts taskCheckState) bool {
	return set != nil && set.Current && !facts.scopePending && !facts.scopeStampMismatch
}

func (w *TaskWorkflow) scopedPullChecks(set *TaskCheckSet, facts taskCheckState, pull *TaskPull) ([]string, bool) {
	if !scopeCurrent(set, facts) || facts.pullChecks == nil || pull == nil {
		return nil, false
	}
	applicability := w.pullFacts(pull)
	if w.verificationArtifact != "" && (facts.checkArtifact != w.verificationArtifact ||
		facts.pullChecks.VerificationVersion != w.verificationVersion) {
		return nil, false
	}
	var scope *PullCheckScope
	for i := range facts.pullChecks.Pulls {
		candidate := &facts.pullChecks.Pulls[i]
		if candidate.Number != pull.Number || !strings.EqualFold(candidate.Repository, pull.Repository) ||
			candidate.Branch != applicability.applicabilityBranch {
			continue
		}
		if scope != nil {
			return nil, false
		}
		scope = candidate
	}
	if scope == nil || scope.Checks == nil {
		return nil, false
	}
	return scope.Checks, true
}

// Older publishers retain the head union. It can name a task's evidence only
// when it names one pull; a scoped or pending shared head cannot borrow it.
func (w *TaskWorkflow) taskPullChecks(set *TaskCheckSet, facts taskCheckState, pull *TaskPull, number int) ([]string, bool) {
	if !scopeCurrent(set, facts) || !slices.Contains(facts.pullRequests, number) {
		return nil, false
	}
	if facts.pullChecks == nil || facts.pullChecks.Pulls == nil {
		return nil, w.verificationArtifact == "" && len(facts.pullRequests) == 1
	}
	return w.scopedPullChecks(set, facts, pull)
}

func (w *TaskWorkflow) visitTestingCheckTargets(a *TaskAttempt, placement *report.Placement, head string, visit func(string, *TaskPull, int)) bool {
	if head == "" {
		return false
	}
	repo := placement.Repository
	if number := placement.PullRequest; number > 0 {
		pull := w.Pull(repo, number)
		if pull != nil {
			repo = w.pullCheckRepository(pull)
		}
		visit(repo, pull, number)
		return true
	}
	hasProducer, hasUndelivered := false, false
	var producers []*TaskAttempt
	for _, edge := range a.Inputs {
		if !edge.Attests {
			continue
		}
		input := w.Attempt(edge.Attempt)
		if input == nil {
			return false
		}
		pull := w.ReportedPull(input)
		if !w.suppliesPullOutput(input, pull) {
			continue
		}
		hasProducer = true
		if input.Report == nil {
			return false
		}
		hasUndelivered = hasUndelivered || !input.Delivered && input.Report.Commit != ""
		if input.Report.Commit == head && ResultPullRequest(input) != nil {
			producers = append(producers, input)
		}
	}
	attested := len(producers)
	if hasProducer {
		if head != placement.Revision || !report.InputRevisionCovers(a.Inputs, repo, head, w.testingInputRevision) {
			return false
		}
		for _, edge := range a.Inputs {
			if edge.Attests {
				continue
			}
			input := w.Attempt(edge.Attempt)
			if input != nil && PlanTask(input.Definition).Joins() && input.Report != nil &&
				input.Report.Commit == head && ResultPullRequest(input) != nil {
				producers = append(producers, input)
			}
		}
	}
	matched, matchedAttested := false, false
	for i, input := range producers {
		if hasUndelivered && input.Delivered {
			continue
		}
		pull := w.ReportedPull(input)
		if pull == nil || !strings.EqualFold(repo, pull.Repository) && !strings.EqualFold(repo, w.pullCheckRepository(pull)) {
			if i >= attested && matchedAttested {
				continue
			}
			return false
		}
		matched = true
		matchedAttested = matchedAttested || i < attested
		visit(w.pullCheckRepository(pull), pull, pull.Number)
	}
	if !matched {
		visit(repo, nil, 0)
	}
	return true
}

func (w *TaskWorkflow) testingInputRevision(id string) (report.InputRevision, bool) {
	input := w.Attempt(id)
	if input == nil {
		return report.InputRevision{}, false
	}
	var defaultRepository string
	if w.Repository != nil {
		defaultRepository = *w.Repository
	}
	source := report.InputRevision{Inputs: input.Inputs, Delivered: input.Delivered}
	if input.Report == nil {
		source.Repository = report.ReportingInputRepository(nil, input.Definition.Repository, defaultRepository, nil)
		return source, false
	}
	var placement *report.Placement
	for _, launch := range input.Launches {
		if uint64(launch.Number) == input.Report.Launch {
			placement = launch.Placement
			break
		}
	}
	source.Head = input.Report.Commit
	source.Repository = report.ReportingInputRepository(placement, input.Definition.Repository, defaultRepository, input.Report.PullRequest)
	return source, true
}

// StandaloneTestingBasis identifies a confirmed revision whose checks have no pull scope.
func (w *TaskWorkflow) StandaloneTestingBasis(a *TaskAttempt, placement *report.Placement) bool {
	if !PlanTask(a.Definition).Testing() || placement.Repository == "" || placement.PullRequest != 0 ||
		!commitid.Valid(placement.Revision) || commitid.Zero(placement.Revision) {
		return false
	}
	standalone := false
	bound := w.visitTestingCheckTargets(a, placement, placement.Revision, func(_ string, _ *TaskPull, number int) {
		standalone = number == 0
	})
	return bound && standalone
}

// StandaloneTestingPlacements returns the bound check bases of selected testing attempts.
func (w *TaskWorkflow) StandaloneTestingPlacements() []report.Placement {
	var placements []report.Placement
	for i := range w.Tasks {
		a := w.TaskResultAttempt(&w.Tasks[i])
		if a == nil || w.RevokedByFold(a) {
			continue
		}
		launch := a.LatestLaunch()
		if launch == nil || launch.Placement == nil || launch.Session == "" || launch.Retired ||
			!w.StandaloneTestingBasis(a, launch.Placement) {
			continue
		}
		placements = append(placements, *launch.Placement)
	}
	return placements
}

// TestingDecision judges a tester's launch from the checks published at its tested head. An
// applicable check without a decisive state keeps it waiting, even when another check failed. At a
// failure it also names each applicable check, other than CI, that did not pass, in order, and the
// attested inputs whose own pull requests hold a failed check.
func (w *TaskWorkflow) TestingDecision(a *TaskAttempt, placement *report.Placement, head string) (report.TaskDecision, int64, TestingResult) {
	return w.testingDecision(a, placement, head, false)
}

func (w *TaskWorkflow) testingDecision(a *TaskAttempt, placement *report.Placement, head string, usePublishedScope bool) (report.TaskDecision, int64, TestingResult) {
	var serial int64
	result := TestingResult{Head: head}
	var notPassed, failedInputs []string
	waiting, failed, scopeKnown := false, false, true
	unownedFailure, unownedOpen := false, false
	bound := w.visitTestingCheckTargets(a, placement, head, func(repo string, pull *TaskPull, number int) {
		owners := w.attestedPullOwners(a, pull)
		set := w.checkSet(repo, head)
		if set != nil {
			serial = max(serial, set.Serial)
		}
		facts := w.checkFacts(set)
		if set != nil && usePublishedScope && (number == 0 || pull != nil && pull.Head == head && (pull.State == "open" || pull.State == "merged")) {
			published := *set
			facts.scopePending, published.Current = false, !facts.basisOwed
			set = &published
		}
		if !scopeCurrent(set, facts) || set.Serial == 0 {
			scopeKnown, unownedOpen = false, unownedOpen || len(owners) == 0
			return
		}
		var ids []string
		if number == 0 {
			scope := facts.pullChecks
			if head != placement.Revision || scope == nil || scope.RevisionChecks == nil ||
				facts.checkArtifact != w.verificationArtifact || scope.VerificationVersion != w.verificationVersion {
				scopeKnown, unownedOpen = false, true
				return
			}
			checks := make([]TaskCheck, 0, len(scope.RevisionChecks))
			for _, check := range scope.RevisionChecks {
				checks = append(checks, TaskCheck{ID: check.Check, State: check.State, Reason: check.Reason, Cursor: scope.EventSeq})
			}
			set = &TaskCheckSet{Checks: checks}
		} else {
			var known bool
			ids, known = w.taskPullChecks(set, facts, pull, number)
			if !known {
				scopeKnown, unownedOpen = false, unownedOpen || len(owners) == 0
				return
			}
		}
		pending, failure, names := testingCheckVerdicts(set, ids)
		waiting, failed = waiting || pending, failed || failure
		notPassed = unionTaskIDs(notPassed, names)
		if failure {
			failedInputs = unionTaskIDs(failedInputs, owners)
		}
		unownedFailure = unownedFailure || failure && len(owners) == 0
		unownedOpen = unownedOpen || pending && len(owners) == 0
	})
	result.Traced = !unownedFailure && !unownedOpen
	if !bound || !scopeKnown || waiting {
		return report.TaskWaiting, serial, result
	}
	if failed {
		slices.Sort(notPassed)
		result.NotPassed, result.Failed, result.Traced = notPassed, failedInputs, !unownedFailure
		return report.TaskFail, serial, result
	}
	return report.TaskPass, serial, result
}

// attestedPullOwners names the attested inputs whose reported pull request is pull. Inputs that
// share a branch share its pull request, and a failed check there fails each of them.
func (w *TaskWorkflow) attestedPullOwners(a *TaskAttempt, pull *TaskPull) []string {
	if pull == nil {
		return nil
	}
	var owners []string
	for _, edge := range a.Inputs {
		input := w.Attempt(edge.Attempt)
		if !edge.Attests || input == nil {
			continue
		}
		reported := w.ReportedPull(input)
		if reported != nil && reported.Number == pull.Number && strings.EqualFold(reported.Repository, pull.Repository) {
			owners = unionTaskIDs(owners, []string{input.ID})
		}
	}
	return owners
}

func testingCheckVerdicts(set *TaskCheckSet, ids []string) (waiting, failed bool, notPassed []string) {
	matched := 0
	for _, check := range set.Checks {
		if ids != nil && !slices.Contains(ids, check.ID) {
			continue
		}
		matched++
		switch {
		case check.CI != "":
			// CI drives repair and delivery, not the tester's verdict.
			continue
		case check.Cursor == 0:
			waiting = true
		case check.State == model.PassStandsNo && check.Reason == model.PassSubjectReasonFail:
			failed = true
		case check.State != model.PassStandsYes:
			waiting = true
		default:
			continue
		}
		notPassed = append(notPassed, check.ID)
	}
	for _, id := range ids {
		if !slices.ContainsFunc(set.Checks, func(check TaskCheck) bool { return check.ID == id }) {
			notPassed = append(notPassed, id)
		}
	}
	return waiting || ids != nil && matched != len(ids), failed, notPassed
}
