package cievents

import (
	"cmp"
	"encoding/json"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/checknames"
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
// name the record holds, by name, which the approval check reads; AppRuns the newest run of each
// name by each App, in the order of name and then App, which decide the four sets and which a check
// the base branch's rules pin to an App is judged by (mergewindow.CheckRun); Statuses each
// context's newest status, in context order. Generation and StreamEpoch describe the newest
// fact's position, not projection order. Evidence comes from the window reader's database snapshot.
type WindowChecks struct {
	Passed      map[string]string `json:"passed"`
	Failed      map[string]string `json:"failed"`
	Running     map[string]string `json:"running"`
	NotPassed   map[string]string `json:"not_passed"`
	Runs        []RunRef          `json:"check_runs"`
	AppRuns     []RunRef          `json:"check_runs_by_app"`
	Statuses    []WindowStatus    `json:"statuses"`
	Generation  uint64            `json:"generation"`
	StreamEpoch int64             `json:"stream_epoch"`
	Evidence    json.RawMessage   `json:"evidence,omitempty"`
	Source      string            `json:"source"`
}

// RunRef is one check run as the window keeps it: its id, name, the App that created it (AppID,
// which AppRuns alone name, 0 in Runs), status and conclusion ("" while it has not concluded), and
// whether the record holds it unresolved (GapUnresolved: two completed states of it differ and no
// read has settled them), so its stored conclusion may be the one that changed.
type RunRef struct {
	ID         int64  `json:"id"`
	Name       string `json:"name"`
	AppID      int64  `json:"app_id,omitempty"`
	Status     string `json:"status"`
	Conclusion string `json:"conclusion"`
	Unresolved bool   `json:"unresolved,omitempty"`
}

func (r RunRef) concluded() string {
	if r.Status != string(cievidence.RunCompleted) {
		return ""
	}
	return r.Conclusion
}

// WindowStatus is one commit status as the window keeps it: its context, state and time. The
// record keeps no creator of a status (INFRA-7179's spec v29), so the window holds none.
type WindowStatus struct {
	Context   string    `json:"context"`
	State     string    `json:"state"`
	CreatedAt time.Time `json:"created_at"`
}

const windowPending = "pending"

// WindowView is the merge window's view of h, a head's record (Read), once the runs
// contracts.ReviewerVerdictDecision drops under verdictAppID are left out. Each name is judged by the
// newest run, the highest id across every workflow, of each App that posts it (decide): a fail or a
// cancellation of any App's newest run fails it, though another App's run of it is newer and
// passed, and it passes only where every App's newest run passed (#11225, #11280); each context's
// newest status merges with the runs of its name (MergeStatuses); and a name a gap of the record
// touches reads unread, whatever its runs and status say. A gap that statuses alone caused
// (Gap.FromStatus), whatever context it names and also where it holds the head as a whole, hides
// nothing of a name checknames.DispatchWritten holds: the window reads no status of such a name
// (spec R32), so no gap in statuses can hide evidence of it. No rule of INFRA-7388's selection
// (cichecks.Select, which the results routes and the settler apply) and no list of the runs
// Dispatch writes apply here: the window leaves out its own checks by its own rule, and takes the
// approval check from the trusted App's run.
func WindowView(h Head, verdictAppID string) WindowChecks {
	view := WindowChecks{
		Passed: map[string]string{}, Failed: map[string]string{}, Running: map[string]string{}, NotPassed: map[string]string{},
		Runs: newestRuns(h.Runs, h.Missing, verdictAppID, false), AppRuns: newestRuns(h.Runs, h.Missing, verdictAppID, true),
		Statuses: []WindowStatus{}, Generation: h.Generation, StreamEpoch: h.StreamEpoch, Source: WindowSourceLane,
	}
	for start := 0; start < len(view.AppRuns); {
		end := start + 1
		for end < len(view.AppRuns) && view.AppRuns[end].Name == view.AppRuns[start].Name {
			end++
		}
		view.decide(view.AppRuns[start:end])
		start = end
	}
	statuses := make([]WindowStatus, len(h.Statuses))
	for i, status := range h.Statuses {
		statuses[i] = WindowStatus{Context: status.Context, State: string(status.State), CreatedAt: status.CreatedAt}
	}
	view.MergeStatuses(statuses)
	names := slices.Concat(slices.Collect(maps.Keys(view.Passed)), slices.Collect(maps.Keys(view.Failed)), slices.Collect(maps.Keys(view.Running)))
	for _, name := range names {
		for _, gap := range h.Touching(name) {
			if gap.FromStatus && checknames.DispatchWritten(name) {
				continue
			}
			delete(view.Passed, name)
			delete(view.Failed, name)
			delete(view.Running, name)
			view.NotPassed[name] = unreadPrefix + gap.words()
			break
		}
	}
	return view
}

const unreadPrefix = "unread: "

// RedecideSelfPosted takes the decision of each name checknames.DispatchWritten holds that v holds
// a status of from that name's runs alone (AppRuns), as WindowView now takes it. A view stored before
// statuses of those names were left out (spec R32) can still hold such a name passed, failed or
// running by its status; a reader of a stored view calls this before it reads the four sets. A name
// that a gap left unread stays unread, the safe side, until the record is projected again (the merge
// window's repair takes each stored view that Unread holds again); a name with no run is in no set.
func (v *WindowChecks) RedecideSelfPosted() {
	for _, status := range v.Statuses {
		name := status.Context
		if !checknames.DispatchWritten(name) || strings.HasPrefix(v.NotPassed[name], unreadPrefix) {
			continue
		}
		for _, set := range []map[string]string{v.Passed, v.Failed, v.Running, v.NotPassed} {
			delete(set, name)
		}
		var runs []RunRef
		for _, run := range v.AppRuns {
			if run.Name == name {
				runs = append(runs, run)
			}
		}
		if len(runs) == 0 {
			continue
		}
		if v.Passed == nil {
			v.Passed = map[string]string{}
		}
		if v.Failed == nil {
			v.Failed = map[string]string{}
		}
		if v.Running == nil {
			v.Running = map[string]string{}
		}
		v.decide(runs)
	}
}

// Unread reports whether v leaves any name unread. A view stored by an older build can leave a name
// unread by a gap that this build reads otherwise (a gap in a status of a name that
// checknames.DispatchWritten holds, or such a status from before the CI lane's activation, which
// held the whole head), and the view does not say which gap it was, so only a new view of the
// record tells; the merge window's repair takes each such stored view again once in each process.
func (v WindowChecks) Unread() bool {
	for _, reason := range v.NotPassed {
		if strings.HasPrefix(reason, unreadPrefix) {
			return true
		}
	}
	return false
}

func (v *WindowChecks) decide(runs []RunRef) {
	var failed, running, passed *RunRef
	newest := func(held **RunRef, run *RunRef) {
		if *held == nil || run.ID > (*held).ID {
			*held = run
		}
	}
	for i := range runs {
		run := &runs[i]
		switch cievidence.Conclusion(run.concluded()).Class() {
		case cievidence.ClassPass:
		case cievidence.ClassNoResult:
			newest(&passed, run)
		case cievidence.ClassFail, cievidence.ClassCancelled:
			newest(&failed, run)
		default:
			newest(&running, run)
		}
	}
	name := runs[0].Name
	switch {
	case failed != nil:
		v.Failed[name] = failed.Conclusion
	case running != nil:
		v.Running[name] = running.Status
	case passed != nil:
		v.Passed[name] = passed.Conclusion
	default:
		v.Passed[name] = string(cievidence.ConclusionSuccess)
	}
}

func verdictRefused(name string, appID int64, verdictAppID string) bool {
	switch contracts.ReviewerVerdictDecision(name, strconv.FormatInt(appID, 10), verdictAppID) {
	case contracts.VerdictNotAVerdict, contracts.VerdictTrusted:
		return false
	}
	return true
}

func newestRuns(runs []cievidence.CheckRun, missing []Gap, verdictAppID string, byApp bool) []RunRef {
	type key struct {
		name string
		app  int64
	}
	newest := map[key]cievidence.CheckRun{}
	for _, run := range runs {
		if verdictRefused(run.Name, run.AppID, verdictAppID) {
			continue
		}
		k := key{name: run.Name}
		if byApp {
			k.app = run.AppID
		}
		if held, found := newest[k]; !found || run.ID > held.ID {
			newest[k] = run
		}
	}
	keys := slices.SortedFunc(maps.Keys(newest), func(a, b key) int {
		return cmp.Or(cmp.Compare(a.name, b.name), cmp.Compare(a.app, b.app))
	})
	refs := make([]RunRef, 0, len(keys))
	for _, k := range keys {
		run := newest[k]
		unresolved := slices.ContainsFunc(missing, func(g Gap) bool {
			return g.Reason == GapUnresolved && g.Name == run.Name && (g.SuiteID == 0 || g.SuiteID == run.CheckSuiteID)
		})
		refs = append(refs, RunRef{ID: run.ID, Name: run.Name, AppID: k.app, Status: string(run.Status), Conclusion: string(run.Conclusion), Unresolved: unresolved})
	}
	return refs
}

// MergeStatuses merges statuses, each context's newest status, into v by name, as GitHub's required
// check reads a status beside the check runs of its name: a failure or an error fails the name,
// whatever its runs say; a pending status runs it where nothing failed it and no read left it
// unread; a success passes a name no run decides and leaves every other as its runs decide it, so a
// name passes only where its runs passed too; and a state GitHub does not document keeps the name
// from passing. A status named for a check that Dispatch's or Legion's own processes post
// (checknames.DispatchWritten) merges into no set, so such a name stands only on its runs (spec R32,
// R11e). v.Statuses becomes statuses, in context order.
func (v *WindowChecks) MergeStatuses(statuses []WindowStatus) {
	for _, status := range statuses {
		name := status.Context
		if checknames.DispatchWritten(name) {
			continue
		}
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
