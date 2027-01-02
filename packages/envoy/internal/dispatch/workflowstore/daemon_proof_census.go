package workflowstore

import "slices"

// DaemonProofSelections are the facts the census needs before consulting merge history.
// HistoricalNames is nonempty only when every daemon record naming this pull request lacks proof.
// The live per-pull-request selector never treats those records as Legion history.
type DaemonProofSelections struct {
	Current, Cutover []StepRead
	HistoricalNames  []StepRead
	Assignee         Step
}

func SelectDaemonProofCensus(plan *Plan, runs []StepRead, issueKey, issueDaemon, repo string, number int, branch string) DaemonProofSelections {
	current := plannedAcceptance(plan)
	cutover := slices.Clone(current)
	fillAcceptanceSlots(current, runs, func(step Step) bool {
		return issueDaemon != "" && step.MadeBy.Kind == "session" && step.MadeBy.ID == issueDaemon
	})
	fillAcceptanceSlots(cutover, runs, Step.madeByDaemonSession)
	selections := DaemonProofSelections{Current: current, Cutover: cutover}
	if !IsLegionBranch(issueKey, branch) && !hasProvenDaemonRun(runs, repo, number) {
		selections.Assignee, _ = acceptanceFromRuns(runs, plan, false, repo, number)
		for i := range runs {
			run := &runs[i]
			if namesPullRequest(run.PullRequest, repo, number) && run.madeByDaemonSession() {
				selections.HistoricalNames = append(selections.HistoricalNames, *run)
			}
		}
	}
	return selections
}
