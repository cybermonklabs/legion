package mergewindow

import "slices"

// pinnedRun is, where apps (BranchRules.CheckApps) pins the check name to one App or more
// (pinned), the run of name at pr's ChecksHead that one of those Apps posted (found). GitHub's
// rules take a pinned check from those Apps alone, so a commit status of that name, and a run of
// it by another App, never pass it. A check that no rule pins (pinned false) counts from every
// producer of its name, as GitHub counts it, by the lists that merge them.
func pinnedRun(pr PullRequest, name string, apps map[string][]int64) (run CheckRun, found, pinned bool) {
	pins := apps[name]
	if len(pins) == 0 {
		return CheckRun{}, false, false
	}
	for _, run := range pr.CheckRuns {
		if run.Name == name && slices.Contains(pins, run.App) {
			return run, true, true
		}
	}
	return CheckRun{}, false, true
}
