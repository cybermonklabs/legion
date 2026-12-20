package cievents

import (
	"cmp"
	"maps"
	"slices"
	"strconv"
	"time"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/contracts"
)

// WindowSourceLane is the Source of a view WindowView took from Dispatch's CI record. A stored view
// with another Source, or none, was written by an older build from the listener's record.
const WindowSourceLane = "lane"

// WindowChecks is the merge window's view of one head's checks (WindowView). Each check name is in
// at most one of Passed, Failed, Running and NotPassed, with a detail:
//
//   - Passed: the deciding conclusion, success, neutral or skipped, and success for a status, so
//     the strict successes are the names whose detail is success;
//   - Failed: the failing conclusion, or the failing status's state;
//   - Running: the deciding run's status, or pending for a status;
//   - NotPassed: why the name reads neither passed nor failed: "unread: <detail>" where a gap of the
//     record touches it.
//
// A name with no run or status is in none of them. Runs is the newest run (the highest id) of each
// name the record holds, by name, which the approval check reads; Statuses each context's newest
// status, in context order. Generation is the record's Head.Generation, and Source
// WindowSourceLane.
type WindowChecks struct {
	Passed     map[string]string `json:"passed"`
	Failed     map[string]string `json:"failed"`
	Running    map[string]string `json:"running"`
	NotPassed  map[string]string `json:"not_passed"`
	Runs       []RunRef          `json:"check_runs"`
	Statuses   []WindowStatus    `json:"statuses"`
	Generation uint64            `json:"generation"`
	Source     string            `json:"source"`
}

// RunRef is one check run as the window keeps it: its id, name, status and conclusion ("" while
// it has not concluded), and whether the record holds it unresolved (GapUnresolved: two completed
// states of it differ and no read has settled them), so its stored conclusion may be the one that
// changed.
type RunRef struct {
	ID         int64  `json:"id"`
	Name       string `json:"name"`
	Status     string `json:"status"`
	Conclusion string `json:"conclusion"`
	Unresolved bool   `json:"unresolved,omitempty"`
}

// WindowStatus is one commit status as the window keeps it: its context, state, creator and time.
type WindowStatus struct {
	Context      string    `json:"context"`
	State        string    `json:"state"`
	CreatorLogin string    `json:"creator_login"`
	CreatorID    int64     `json:"creator_id"`
	CreatedAt    time.Time `json:"created_at"`
}

// windowPending is the Running detail of a name a pending status runs.
const windowPending = "pending"

// WindowView is the merge window's view of h, a head's record (Read), judged as GitHub judges a
// required check: each name's newest run, the highest id across every workflow and App, decides,
// once the runs contracts.ReviewerVerdictDecision drops under verdictAppID are left out; each
// context's newest status merges with the runs of its name (MergeStatuses); and a name a gap of the
// record touches reads unread, whatever its runs and status say. No rule of INFRA-7388's selection
// (cichecks.Select, which the results routes and the settler apply) and no list of the runs
// Dispatch writes apply here: the window leaves out its own checks by its own rule, and takes the
// approval check from the trusted App's run.
func WindowView(h Head, verdictAppID string) WindowChecks {
	view := WindowChecks{
		Passed: map[string]string{}, Failed: map[string]string{}, Running: map[string]string{}, NotPassed: map[string]string{},
		Runs: newestRuns(h.Runs, h.Missing, verdictAppID), Statuses: []WindowStatus{}, Generation: h.Generation, Source: WindowSourceLane,
	}
	for _, run := range view.Runs {
		conclusion := run.Conclusion
		if run.Status != string(cievidence.RunCompleted) {
			conclusion = ""
		}
		switch cievidence.Conclusion(conclusion).Class() {
		case cievidence.ClassPass, cievidence.ClassNoResult:
			view.Passed[run.Name] = conclusion
		case cievidence.ClassFail, cievidence.ClassCancelled:
			view.Failed[run.Name] = conclusion
		default:
			view.Running[run.Name] = run.Status
		}
	}
	statuses := make([]WindowStatus, len(h.Statuses))
	for i, status := range h.Statuses {
		statuses[i] = WindowStatus{Context: status.Context, State: string(status.State), CreatorLogin: status.CreatorLogin,
			CreatorID: status.CreatorID, CreatedAt: status.CreatedAt}
	}
	view.MergeStatuses(statuses)
	names := slices.Concat(slices.Collect(maps.Keys(view.Passed)), slices.Collect(maps.Keys(view.Failed)), slices.Collect(maps.Keys(view.Running)))
	for _, name := range names {
		if gap, touched := h.Touched(name); touched {
			delete(view.Passed, name)
			delete(view.Failed, name)
			delete(view.Running, name)
			view.NotPassed[name] = "unread: " + gap.words()
		}
	}
	return view
}

// verdictRefused says whether contracts.ReviewerVerdictDecision drops the run named name that the
// App appID created.
func verdictRefused(name string, appID int64, verdictAppID string) bool {
	switch contracts.ReviewerVerdictDecision(name, strconv.FormatInt(appID, 10), verdictAppID) {
	case contracts.VerdictNotAVerdict, contracts.VerdictTrusted:
		return false
	}
	return true
}

// newestRuns is the newest run, the highest id, of each name of runs that the verdict rule keeps,
// by name, each marked unresolved where a gap of missing says so.
func newestRuns(runs []cievidence.CheckRun, missing []Gap, verdictAppID string) []RunRef {
	newest := map[string]cievidence.CheckRun{}
	for _, run := range runs {
		if verdictRefused(run.Name, run.AppID, verdictAppID) {
			continue
		}
		if held, found := newest[run.Name]; !found || run.ID > held.ID {
			newest[run.Name] = run
		}
	}
	refs := make([]RunRef, 0, len(newest))
	for _, name := range slices.Sorted(maps.Keys(newest)) {
		run := newest[name]
		unresolved := slices.ContainsFunc(missing, func(g Gap) bool {
			return g.Reason == GapUnresolved && g.Name == run.Name && (g.SuiteID == 0 || g.SuiteID == run.CheckSuiteID)
		})
		refs = append(refs, RunRef{ID: run.ID, Name: run.Name, Status: string(run.Status), Conclusion: string(run.Conclusion), Unresolved: unresolved})
	}
	return refs
}

// MergeStatuses merges statuses, each context's newest status, into v by name, as GitHub's required
// check reads a status beside the check runs of its name: a failure or an error fails the name,
// whatever its runs say; a pending status runs it where nothing failed it and no read left it
// unread; a success passes a name no run decides and leaves every other as its runs decide it, so a
// name passes only where its runs passed too; and a state GitHub does not document keeps the name
// from passing. v.Statuses becomes statuses, in context order.
func (v *WindowChecks) MergeStatuses(statuses []WindowStatus) {
	for _, status := range statuses {
		name := status.Context
		_, failed := v.Failed[name]
		_, notPassed := v.NotPassed[name]
		_, running := v.Running[name]
		_, passed := v.Passed[name]
		switch status.State {
		case string(cievidence.StateFailure), string(cievidence.StateError):
			delete(v.Passed, name)
			delete(v.Running, name)
			delete(v.NotPassed, name)
			v.Failed[name] = status.State
		case string(cievidence.StatePending):
			if failed || notPassed {
				continue
			}
			delete(v.Passed, name)
			if !running {
				v.Running[name] = windowPending
			}
		case string(cievidence.StateSuccess):
			if !failed && !notPassed && !running && !passed {
				v.Passed[name] = status.State
			}
		default:
			delete(v.Passed, name)
		}
	}
	v.Statuses = slices.SortedFunc(slices.Values(statuses), func(a, b WindowStatus) int { return cmp.Compare(a.Context, b.Context) })
}
