package mergewindow

import "slices"

// checkRunOfApp finds one rule's exact check producer. A status or a run from another App
// supplies no result for that rule.
func checkRunOfApp(runs []CheckRun, name string, app int64) (CheckRun, bool) {
	for _, run := range runs {
		if run.Name == name && run.App == app {
			return run, true
		}
	}
	return CheckRun{}, false
}
