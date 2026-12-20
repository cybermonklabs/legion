package cievents

import (
	"cmp"
	"maps"
	"slices"
	"strconv"
	"time"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/cichecks"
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
//   - Running: the deciding run's status, not_completed where two or more runs of the name stand
//     and one has not concluded, or pending for a status;
//   - NotPassed: why the name reads neither passed nor failed: "unread: <detail>" where a gap of the
//     record touches it, "ambiguous: <detail>" where its runs do not decide.
//
// A name with no run that counts is in none of them. Runs is the newest run (the highest id) of
// each name the record holds, by name, which the approval check reads; Statuses each context's
// newest status, in context order. Generation is the record's Head.Generation, and Source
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
// it has not concluded).
type RunRef struct {
	ID         int64  `json:"id"`
	Name       string `json:"name"`
	Status     string `json:"status"`
	Conclusion string `json:"conclusion"`
}

// WindowStatus is one commit status as the window keeps it: its context, state, creator and time.
type WindowStatus struct {
	Context      string    `json:"context"`
	State        string    `json:"state"`
	CreatorLogin string    `json:"creator_login"`
	CreatorID    int64     `json:"creator_id"`
	CreatedAt    time.Time `json:"created_at"`
}

// WindowInput is what WindowView reads beside the record: the window repository's required checks
// (Required) and, by required check, the Apps a rule of its branch takes it from alone
// (RequiredApps, a check no rule pins to an App absent), as the window's last complete read of the
// rules found them; the repository's CI checks map, by which every other name is decided; whether
// the head is an open pull request's current head; the repository and the words that name the head
// (the commit and the pull request whose head it is) in a detail; the verdict App's id
// (DISPATCH_VERDICT_APP_ID); and the window's own check names, which no view holds.
type WindowInput struct {
	Required     []string
	RequiredApps map[string][]int64
	Map          cichecks.Map
	OpenCurrent  bool
	Repo, Place  string
	VerdictAppID string
	LeftOut      []string
}

// The details of Running that no run's status gives.
const (
	windowNotCompleted = cichecks.CaseNotCompleted
	windowPending      = "pending"
)

// WindowView is the merge window's view of h, a head's record (Read), by in. The runs
// contracts.ReviewerVerdictDecision drops under in.VerdictAppID, and every run of a name in.LeftOut
// holds, are left out first; a name a gap of the record touches reads unread. Each required check
// is then judged as GitHub's required check judges it (windowRequired): by its newest run from the
// Apps a rule pins it to, else from any App. Every other name the record holds a run of is decided
// by the selection (cichecks.Select) under the repository's CI checks map.
func WindowView(h Head, in WindowInput) WindowChecks {
	view := WindowChecks{
		Passed: map[string]string{}, Failed: map[string]string{}, Running: map[string]string{}, NotPassed: map[string]string{},
		Runs: newestRuns(h.Runs, in.VerdictAppID), Statuses: []WindowStatus{}, Generation: h.Generation, Source: WindowSourceLane,
	}
	selection := SelectionInput(h)
	selection.Map, selection.OpenCurrent, selection.Repo, selection.Place = in.Map, in.OpenCurrent, in.Repo, in.Place
	selection.Runs = slices.DeleteFunc(selection.Runs, func(run cichecks.Run) bool {
		return slices.Contains(in.LeftOut, run.Name) || verdictRefused(run.Name, run.AppID, in.VerdictAppID)
	})
	var required, others []string
	for _, run := range selection.Runs {
		switch {
		case slices.Contains(required, run.Name) || slices.Contains(others, run.Name):
		case slices.Contains(in.Required, run.Name):
			required = append(required, run.Name)
		default:
			others = append(others, run.Name)
		}
	}
	for _, name := range required {
		if reason, touched := selection.Unread(name); touched {
			view.NotPassed[name] = "unread: " + reason
			continue
		}
		view.put(name, windowRequired(selection.Runs, name, in.RequiredApps[name]))
	}
	for name, answer := range cichecks.Select(selection, others) {
		view.put(name, answer)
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
// by name.
func newestRuns(runs []cievidence.CheckRun, verdictAppID string) []RunRef {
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
		refs = append(refs, RunRef{ID: run.ID, Name: run.Name, Status: string(run.Status), Conclusion: string(run.Conclusion)})
	}
	return refs
}

// windowRequired judges name, a required check, as GitHub's required check judges it: by the
// newest run of it (the highest id) from each App of apps, the Apps its branch's rules pin it to,
// each of which must pass, or from any App where no rule pins it. It fails where one of those runs
// failed, runs where one has not concluded, has no run where an App has none, and passes otherwise,
// with success where each run concluded success. No workflow, suite, attempt or ci-ok rule applies,
// as none applies to GitHub's.
func windowRequired(runs []cichecks.Run, name string, apps []int64) cichecks.Answer {
	from := apps
	if len(from) == 0 {
		from = []int64{0}
	}
	var decided []cichecks.Run
	for _, app := range from {
		var newest *cichecks.Run
		for i, run := range runs {
			if run.Name == name && (app == 0 || run.AppID == app) && (newest == nil || run.ID > newest.ID) {
				newest = &runs[i]
			}
		}
		if newest == nil {
			return cichecks.Answer{Case: cichecks.CaseAbsent}
		}
		decided = append(decided, *newest)
	}
	var pending []cichecks.Run
	noResult := ""
	for _, run := range decided {
		conclusion := run.Conclusion
		if run.Status != string(cievidence.RunCompleted) {
			conclusion = ""
		}
		switch cievidence.Conclusion(conclusion).Class() {
		case cievidence.ClassFail, cievidence.ClassCancelled:
			return cichecks.Answer{Runs: []cichecks.Run{run}, Conclusion: conclusion}
		case cievidence.ClassNotCompleted:
			pending = append(pending, run)
		case cievidence.ClassNoResult:
			noResult = cmp.Or(noResult, conclusion)
		}
	}
	if len(pending) > 0 {
		return cichecks.Answer{Runs: pending}
	}
	return cichecks.Answer{Runs: decided, Conclusion: cmp.Or(noResult, string(cievidence.ConclusionSuccess))}
}

// put files name under the set its answer gives it.
func (v *WindowChecks) put(name string, answer cichecks.Answer) {
	switch answer.Case {
	case "":
		switch cievidence.Conclusion(answer.Conclusion).Class() {
		case cievidence.ClassPass, cievidence.ClassNoResult:
			v.Passed[name] = answer.Conclusion
		case cievidence.ClassFail, cievidence.ClassCancelled:
			v.Failed[name] = answer.Conclusion
		default:
			status := windowNotCompleted
			if len(answer.Runs) == 1 {
				status = cmp.Or(answer.Runs[0].Status, windowNotCompleted)
			}
			v.Running[name] = status
		}
	case cichecks.CaseNotCompleted:
		v.Running[name] = windowNotCompleted
	case cichecks.CaseAmbiguous:
		v.NotPassed[name] = "ambiguous: " + answer.Detail
	case cichecks.CaseReadFailed:
		v.NotPassed[name] = "unread: " + answer.Detail
	}
}

// MergeStatuses merges statuses, each context's newest status, into v by name, as GitHub's required
// check reads a status beside the check runs of its name: a failure or an error fails the name,
// whatever its runs say; a pending status runs it where nothing failed it and no read left it
// unread or ambiguous; a success passes a name no run decides and leaves every other as its runs
// decide it, so a name passes only where its runs passed too; and a state GitHub does not document
// keeps the name from passing. v.Statuses becomes statuses, in context order.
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
