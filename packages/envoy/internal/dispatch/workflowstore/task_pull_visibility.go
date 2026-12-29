package workflowstore

import (
	"context"
	"maps"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/dispatchwire/report"
)

// PullReference identifies a pull across the wire shapes that name it.
type PullReference struct {
	Repository string
	Number     int
}

func (p PullReference) normalized() PullReference {
	p.Repository = strings.ToLower(p.Repository)
	return p
}

// PullCutObservation connects a pull to evidence that does not carry its number.
type PullCutObservation struct {
	PullReference
	RepositoryID, PullID int64
	Commits              []string
	Branch               string
	TaskBound            bool
	VisibleCommits       []string
	OpeningPull          *report.TaskPull
	// CheckRepository names the check set of these commits, a fork's name when the pull was read through one.
	CheckRepository string
}

type checkSetKey struct{ repository, head string }

// PullCut cuts copies of answers after their state has been derived.
type PullCut struct {
	hidden         map[PullReference]bool
	bound          map[PullReference]bool
	opening        map[PullReference]report.TaskPull
	commits        map[string][]PullReference
	checkSets      map[checkSetKey][]PullReference
	visibleCommits map[string]bool
	branchVisible  func(string) bool
	retained       map[PullReference]bool
	sourceHidden   map[PullReference]bool
	imported       ImportedPulls
	teamRuns       map[string]bool
}

// NewPullCut keeps a shared commit whenever a visible pull also names it.
func NewPullCut(hidden []PullReference, observations []PullCutObservation, branchVisible func(string) bool) PullCut {
	if len(hidden) == 0 {
		return PullCut{}
	}
	cut := PullCut{hidden: make(map[PullReference]bool), bound: make(map[PullReference]bool), opening: make(map[PullReference]report.TaskPull), commits: make(map[string][]PullReference), checkSets: make(map[checkSetKey][]PullReference), visibleCommits: make(map[string]bool), branchVisible: branchVisible}
	for _, p := range hidden {
		cut.hidden[p.normalized()] = true
	}
	type identity struct{ repository, pull int64 }
	hiddenIDs := make(map[identity]bool)
	for _, p := range observations {
		if cut.hidden[p.PullReference.normalized()] && p.RepositoryID > 0 && p.PullID > 0 {
			hiddenIDs[identity{p.RepositoryID, p.PullID}] = true
		}
	}
	for _, p := range observations {
		ref := p.PullReference.normalized()
		if p.RepositoryID > 0 && p.PullID > 0 && hiddenIDs[identity{p.RepositoryID, p.PullID}] {
			cut.hidden[ref] = true
		}
		cut.bound[ref] = cut.bound[ref] || p.TaskBound
		if p.OpeningPull != nil {
			cut.opening[ref] = *p.OpeningPull
		}
		for _, commit := range p.VisibleCommits {
			cut.visibleCommits[commit] = true
		}
		for _, commit := range p.Commits {
			if commit != "" && !slices.Contains(cut.commits[commit], ref) {
				cut.commits[commit] = append(cut.commits[commit], ref)
			}
			if p.CheckRepository != "" {
				key := checkSetKey{strings.ToLower(p.CheckRepository), commit}
				cut.checkSets[key] = append(cut.checkSets[key], ref)
			}
		}
	}
	return cut
}

// WithSourceHidden denies the daemon exception when the repository itself is hidden.
func (c PullCut) WithSourceHidden(hidden []PullReference, observations []PullCutObservation) PullCut {
	blocked := NewPullCut(hidden, observations, nil)
	c.sourceHidden = blocked.hidden
	c.bound = maps.Clone(c.bound)
	c.opening = maps.Clone(c.opening)
	for ref := range blocked.hidden {
		c.bound[ref] = false
		delete(c.opening, ref)
	}
	return c
}

// ForOwnDaemon admits the opening pull only to the issue's own project daemon.
func (c PullCut) ForOwnDaemon() PullCut {
	c.bound = maps.Clone(c.bound)
	for ref := range c.opening {
		if c.bound == nil {
			c.bound = make(map[PullReference]bool)
		}
		c.bound[ref] = true
	}
	return c
}

func (c PullCut) Empty() bool {
	return len(c.hidden) == 0
}

func (c PullCut) Hidden(repository string, number int) bool {
	return c.hidden[PullReference{repository, number}.normalized()]
}

// SourceHidden says whether the repository of the pull is hidden, which no exception opens.
func (c PullCut) SourceHidden(repository string, number int) bool {
	return c.sourceHidden[PullReference{repository, number}.normalized()]
}

// ForImporter gives a daemon the pull addresses back that its own import sent. It chose the numbers
// itself, and an address left out would tell it that Dispatch stores that pull.
func (c PullCut) ForImporter(imported ImportedPulls) PullCut {
	c.imported = imported
	return c
}

// ForTeam gives a daemon the reports back that its own team's workers sent. It starts the next checker at the
// reported commit, and without that commit the checker would start at the default branch with nothing to say so.
func (c PullCut) ForTeam(attempts []report.TaskAttempt, project string) PullCut {
	c.teamRuns = make(map[string]bool)
	for _, a := range attempts {
		if a.TeamProject == project {
			c.teamRuns[a.ID] = true
		}
	}
	return c
}

func (c PullCut) returnsReport(input report.Receipt) bool {
	if !c.teamRuns[input.Run] {
		return false
	}
	if p := input.PullRequest; p != nil {
		return !c.SourceHidden(p.Repository, p.Number)
	}
	return !slices.ContainsFunc(c.commits[input.Commit], func(pull PullReference) bool { return c.sourceHidden[pull] })
}

func (c PullCut) returns(sent PullReference, repository string, number int) bool {
	return number > 0 && sent.Number == number && (sent.Repository == "" || strings.EqualFold(sent.Repository, repository)) &&
		!c.SourceHidden(repository, number)
}

// ReturnsPlanTask says whether this task of the plan holds the address that the importer sent for it.
func (c PullCut) ReturnsPlanTask(plan string, task report.PlanTask) bool {
	return plan == c.imported.plan && c.returns(c.imported.tasks[task.ID], task.Repository, task.PullRequest)
}

func (c PullCut) keeps(repository string, number int, daemon bool) bool {
	ref := PullReference{repository, number}.normalized()
	return !c.hidden[ref] || daemon && c.bound[ref]
}

func (c PullCut) hiddenCommit(commit string, daemon bool) bool {
	if c.visibleCommits[commit] {
		return false
	}
	pulls := c.commits[commit]
	if len(pulls) == 0 {
		return false
	}
	for _, pull := range pulls {
		if !c.hidden[pull] || daemon && c.bound[pull] {
			return false
		}
	}
	return true
}

// boundFailure compares the repository too, since another one can hold the same commit.
func (c PullCut) boundFailure(failure report.TaskCIFailure) bool {
	return slices.ContainsFunc(c.commits[failure.Head], func(pull PullReference) bool {
		return c.bound[pull] && strings.EqualFold(pull.Repository, failure.Repository)
	})
}

// Dependencies removes each hidden revision as one evidence entry.
func (c PullCut) Dependencies(inputs []report.TaskDependencyResult) []report.TaskDependencyResult {
	if len(c.hidden) == 0 {
		return inputs
	}
	return slices.DeleteFunc(slices.Clone(inputs), func(input report.TaskDependencyResult) bool { return c.hiddenCommit(input.Revision, false) })
}

// Receipt leaves the report author's words intact.
func (c PullCut) Receipt(input report.Receipt, daemon bool) report.Receipt {
	if len(c.hidden) == 0 || c.returnsReport(input) {
		return input
	}
	if daemon && input.PullRequest != nil && c.keeps(input.PullRequest.Repository, input.PullRequest.Number, true) {
		return input
	}
	if p := input.PullRequest; p != nil && !c.keeps(p.Repository, p.Number, daemon) {
		input.PullRequest = nil
	}
	if c.hiddenCommit(input.Commit, daemon) {
		input.Commit = ""
	}
	if input.PullRequest != nil && c.hiddenCommit(input.PullRequest.MergeCommit, daemon) {
		input.PullRequest = nil
	}
	return input
}

// Placement removes a checkout as one record, including imported branch place keys.
func (c PullCut) Placement(input *report.Placement, daemon bool) *report.Placement {
	if input == nil || len(c.hidden) == 0 {
		return input
	}
	if !c.keeps(input.Repository, input.PullRequest, daemon) || !daemon && c.hiddenCommit(input.Revision, false) {
		return nil
	}
	return input
}

// PlanTask cuts structured pull addresses while leaving authored task text intact.
func (c PullCut) PlanTask(input report.PlanTask, daemon bool) report.PlanTask {
	if !c.keeps(input.Repository, input.PullRequest, daemon) {
		input.Repository, input.PullRequest = "", 0
	}
	input.DependencyInputs = c.Dependencies(input.DependencyInputs)
	return input
}

// ResultPull removes a complete address when its pull is hidden.
func (c PullCut) ResultPull(input *report.ResultPullRequest, daemon bool) *report.ResultPullRequest {
	if input != nil && (!c.keeps(input.Repository, input.Number, daemon) || c.hiddenCommit(input.MergeCommit, daemon)) {
		return nil
	}
	return input
}

// Confirmation cuts comparison evidence with the checkout that gives it meaning.
func (c PullCut) Confirmation(input report.Confirmation, attempt *report.TaskAttempt, daemon bool) report.Confirmation {
	if len(c.hidden) == 0 {
		return input
	}
	place := c.Placement(input.Placement, daemon)
	returned := place == nil && c.returnsPreparedLaunch(attempt, input.Placement)
	if returned {
		input.ReviewBase, input.ReviewComparison = unreadReviewEvidence(input, attempt)
	} else {
		input.Placement = place
	}
	if input.Placement == nil || !daemon && c.hiddenCommit(input.ReviewBase, false) {
		input.ReviewBase, input.ReviewComparison = "", nil
	}
	if comparison := input.ReviewComparison; comparison != nil && !returned && (!c.keeps(comparison.Repository, comparison.PullRequest, daemon) ||
		!daemon && (c.hiddenCommit(comparison.Head, false) || c.hiddenCommit(comparison.Previous, false) || c.hiddenCommit(comparison.MergeBase, false))) {
		input.ReviewComparison = nil
	}
	if input.PrecedingReview != nil {
		receipt := c.Receipt(*input.PrecedingReview, daemon)
		input.PrecedingReview = &receipt
		if pull := receipt.PullRequest; pull != nil && c.Hidden(pull.Repository, pull.Number) {
			input.HiddenFromProject = true
		}
	}
	if place := input.Placement; place != nil && c.Hidden(place.Repository, place.PullRequest) {
		input.HiddenFromProject = true
	}
	return input
}

func (c PullCut) returnsPreparedLaunch(attempt *report.TaskAttempt, place *report.Placement) bool {
	if attempt == nil || place == nil {
		return false
	}
	prepared := c.imported.attempts[attempt.ID].prepared
	return prepared.Revision == place.Revision && c.returns(prepared.PullReference, place.Repository, place.PullRequest)
}

// unreadReviewEvidence is what a launch confirms on a pull that Dispatch has not read. A review's base
// and comparison come from the stored pull, and every other task's base from its repository.
func unreadReviewEvidence(input report.Confirmation, attempt *report.TaskAttempt) (string, *report.ReviewComparison) {
	if !report.IsReviewTaskRole(attempt.Definition.Role, attempt.Definition.Type) {
		return input.ReviewBase, input.ReviewComparison
	}
	if comparison := input.ReviewComparison; comparison != nil {
		return "", &report.ReviewComparison{Repository: comparison.Repository, PullRequest: comparison.PullRequest, Head: comparison.Head,
			PreviousReceipt: comparison.PreviousReceipt, Previous: comparison.Previous, State: report.ReviewComparisonUnavailable}
	}
	return "", nil
}

// TaskPulls lists the pulls that the daemon's exception covers for the attempts that holds admits. holds(nil) asks for the
// issue's own daemon, which gets the pulls of every task.
func (c PullCut) TaskPulls(input report.TaskWorkflow, holds func(*report.TaskAttempt) bool) []PullReference {
	pulls, _, _ := c.taskPulls(input, holds)
	return slices.Collect(maps.Keys(pulls))
}

func (c PullCut) taskPulls(input report.TaskWorkflow, holds func(*report.TaskAttempt) bool) (pulls map[PullReference]bool, readReports, heldAttempts map[string]bool) {
	pulls, readReports, heldAttempts = make(map[PullReference]bool), make(map[string]bool), make(map[string]bool)
	if holds == nil {
		return pulls, readReports, heldAttempts
	}
	add := func(repository string, number int) {
		ref := PullReference{repository, number}.normalized()
		if c.bound[ref] {
			pulls[ref] = true
		}
	}
	if holds(nil) {
		for ref, bound := range c.bound {
			if bound {
				pulls[ref] = true
			}
		}
	}
	for i := range input.Attempts {
		a := &input.Attempts[i]
		if !holds(a) {
			continue
		}
		heldAttempts[a.ID] = true
		for _, source := range input.Attempts {
			// A repair names no pull itself, only the attempts of its task before it do.
			sameTask := source.ID == a.ID || a.TaskKey != "" && source.TaskKey == a.TaskKey
			if sameTask {
				add(source.Definition.Repository, source.Definition.PullRequest)
				if p := source.PreparedPlacement; p != nil {
					add(p.Repository, p.PullRequest)
				}
				for _, launch := range source.Launches {
					if p := launch.Placement; p != nil {
						add(p.Repository, p.PullRequest)
					}
				}
			}
			if !sameTask && !slices.ContainsFunc(a.Inputs, func(edge report.AttemptInput) bool { return edge.Attempt == source.ID }) {
				continue
			}
			readReports[source.ID] = true
			if source.Report != nil && source.Report.PullRequest != nil {
				add(source.Report.PullRequest.Repository, source.Report.PullRequest.Number)
			}
		}
	}
	return pulls, readReports, heldAttempts
}

// Workflow preserves custody and standings and removes only the answer's evidence.
// holds(nil) identifies the issue's own daemon; other daemon grants are attempt-local.
func (c PullCut) Workflow(input report.TaskWorkflow, holds func(*report.TaskAttempt) bool) report.TaskWorkflow {
	if len(c.hidden) == 0 {
		return input
	}
	own := holds != nil && holds(nil)
	if own {
		input.PullRequests = slices.Clone(input.PullRequests)
		for ref, pull := range c.opening {
			if c.hidden[ref] && c.bound[ref] && !slices.ContainsFunc(input.PullRequests, func(p report.TaskPull) bool {
				return (PullReference{p.Repository, p.Number}).normalized() == ref
			}) {
				input.PullRequests = append(input.PullRequests, pull)
			}
		}
	}
	retained, readReports, heldAttempts := c.taskPulls(input, holds)
	c.retained = retained
	input.Tasks = slices.Clone(input.Tasks)
	for i := range input.Tasks {
		input.Tasks[i] = c.slot(input.Tasks[i])
	}
	if input.PlanCustody != nil {
		slot := c.slot(*input.PlanCustody)
		input.PlanCustody = &slot
	}
	input.Attempts = slices.Clone(input.Attempts)
	for i := range input.Attempts {
		a := &input.Attempts[i]
		daemon := holds != nil && holds(a)
		sent := c.imported.attempts[a.ID]
		if !c.keeps(a.Definition.Repository, a.Definition.PullRequest, daemon) &&
			!c.returns(sent.definition, a.Definition.Repository, a.Definition.PullRequest) {
			a.Definition.Repository, a.Definition.PullRequest, a.LegacyReviewID = "", 0, 0
		}
		a.Definition.DependencyInputs = c.Dependencies(a.Definition.DependencyInputs)
		a.Launches = slices.Clone(a.Launches)
		for j := range a.Launches {
			place := a.Launches[j].Placement
			if place == nil || c.returns(sent.launches[a.Launches[j].Number], place.Repository, place.PullRequest) ||
				a.Launches[j].Number == 1 && c.returnsPreparedLaunch(a, place) {
				continue
			}
			if c.Hidden(place.Repository, place.PullRequest) && !daemon {
				a.LegacyReviewID = 0
			}
			a.Launches[j].Placement = c.Placement(place, daemon)
		}
		if !c.returnsPreparedLaunch(a, a.PreparedPlacement) {
			a.PreparedPlacement = c.Placement(a.PreparedPlacement, daemon)
		}
		if a.Report != nil {
			receipt := c.Receipt(*a.Report, daemon || own || readReports[a.ID])
			a.Report = &receipt
		}
		a.ReviewChecks = slices.DeleteFunc(slices.Clone(a.ReviewChecks), func(check report.ReviewCheckReadiness) bool {
			return c.Hidden(check.Repository, check.Number) || c.hiddenCommit(check.Head, false)
		})
		if a.Step != nil {
			step := *a.Step
			if step.Repo != nil && step.PullRequest != nil && c.Hidden(*step.Repo, *step.PullRequest) {
				step.Repo, step.PullRequest, step.StartCommit, step.EndCommit = nil, nil, nil, nil
			} else {
				if step.StartCommit != nil && c.hiddenCommit(*step.StartCommit, false) {
					step.StartCommit = nil
				}
				if step.EndCommit != nil && c.hiddenCommit(*step.EndCommit, false) {
					step.EndCommit = nil
				}
			}
			a.Step = &step
		}
	}
	input.PullRequests = slices.Clone(input.PullRequests)
	input.PullRequests = slices.DeleteFunc(input.PullRequests, func(p report.TaskPull) bool {
		return c.Hidden(p.Repository, p.Number) && !c.retained[PullReference{p.Repository, p.Number}.normalized()]
	})
	for i := range input.PullRequests {
		p := &input.PullRequests[i]
		if !c.Hidden(p.Repository, p.Number) {
			continue
		}
		p.HiddenFromProject = true
		p.HeadRepository, p.OriginalAuthor, p.GitHubReadiness = "", "", nil
		if c.branchVisible != nil && !c.branchVisible(p.OriginalBranch) {
			p.OriginalBranch = ""
		}
		if c.branchVisible != nil && !c.branchVisible(p.Base) {
			p.Base = ""
		}
	}
	input.Checks = slices.DeleteFunc(slices.Clone(input.Checks), func(set report.TaskCheckSet) bool {
		return c.hiddenCommit(set.Head, false) && !slices.ContainsFunc(c.checkSets[checkSetKey{strings.ToLower(set.Repository), set.Head}],
			func(pull PullReference) bool { return c.retained[pull] })
	})
	input.CIFailures = slices.DeleteFunc(slices.Clone(input.CIFailures), func(failure report.TaskCIFailure) bool {
		repairs := own || heldAttempts[failure.Fix]
		return c.hiddenCommit(failure.Head, false) && !(repairs && c.boundFailure(failure))
	})
	if p := input.OpeningGitHubReference; p != nil && p.Kind != "issue" && c.Hidden(p.Repository, p.Number) && !c.keeps(p.Repository, p.Number, own) {
		input.OpeningGitHubReference = &report.OpeningGitHubReference{Kind: "pull_request"}
	}
	return input
}

func (c PullCut) slot(input report.TaskSlot) report.TaskSlot {
	input.DependencyInputs = c.Dependencies(input.DependencyInputs)
	if input.DelegatedResult != nil && c.hiddenCommit(input.DelegatedResult.Revision, false) {
		input.DelegatedResult = nil
	}
	if input.Archive != nil && c.hiddenCommit(input.Archive.Commit, false) {
		input.Archive = nil
	}
	return input
}

func dependencyInputsMatch(full, sent []report.TaskDependencyResult, replay, restricted bool, visible func(report.TaskDependencyResult) bool) bool {
	if !restricted {
		return slices.Equal(full, sent)
	}
	at := 0
	for _, input := range full {
		if at < len(sent) && input == sent[at] {
			at++
			continue
		}
		if !replay && visible(input) {
			return false
		}
	}
	return at == len(sent)
}

// WithDependencyInputMatcher keeps a take's stored evidence whole when its answer was cut.
func WithDependencyInputMatcher(ctx context.Context, match func([]report.TaskDependencyResult, []report.TaskDependencyResult, bool) bool) context.Context {
	return context.WithValue(ctx, dependencyInputMatcherKey{}, match)
}

type dependencyInputMatcherKey struct{}

func matchingDependencyInputs(ctx context.Context, full, sent []report.TaskDependencyResult, replay bool) bool {
	if match, ok := ctx.Value(dependencyInputMatcherKey{}).(func([]report.TaskDependencyResult, []report.TaskDependencyResult, bool) bool); ok {
		return match(full, sent, replay)
	}
	return slices.Equal(full, sent)
}

// MatchesDependencyEcho allows only hidden omissions, except that a replay may retain an old cut.
func (c PullCut) MatchesDependencyEcho(full, sent []report.TaskDependencyResult, replay, restricted bool, visible func(report.TaskDependencyResult) bool) bool {
	return dependencyInputsMatch(full, sent, replay, restricted, func(input report.TaskDependencyResult) bool {
		return (visible == nil || visible(input)) && !c.hiddenCommit(input.Revision, false)
	})
}
