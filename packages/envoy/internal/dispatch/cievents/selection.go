package cievents

import (
	"context"
	"fmt"
	"slices"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/dispatch/cichecks"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// Reader reads Dispatch's CI record of one head (Read): the one read of CI evidence the results
// routes, the check states settler and the merge bot gate make.
type Reader interface {
	Read(ctx context.Context, repo, sha string) (Head, error)
}

// StoreReader is the Reader of the record in a database.
type StoreReader struct {
	Queryer store.Queryer
}

// Read is the record of repo at sha in r's database (Read).
func (r StoreReader) Read(ctx context.Context, repo, sha string) (Head, error) {
	return Read(ctx, r.Queryer, repo, sha)
}

// Checks is h as the check selection reads it (SelectionInput): a commit status proves no check
// (INFRA-7179 spec v28), so the view holds no commit status, no gap a commit status alone holds
// (Gap.FromStatus) and, where the record holds only statuses of the head (StatusOnly), no row of it.
// It is the one view of the record the results routes, the merge gate's choice of a check's CI and
// the check states settler read; the merge window and the backfill read h whole, statuses and their
// gaps included.
func (h Head) Checks() Head {
	view := h
	view.Statuses = nil
	view.Missing = slices.DeleteFunc(slices.Clone(h.Missing), func(gap Gap) bool { return gap.FromStatus })
	if h.StatusOnly {
		view.Known, view.StatusOnly = false, false
	}
	return view
}

// AbsenceFailedReads names the distinct failed reads that prevent the record from proving a job
// absent, including status gaps that keep the whole record incomplete.
func (h Head) AbsenceFailedReads() []cichecks.FailedRead {
	var failed []cichecks.FailedRead
	for _, gap := range h.Missing {
		if read, holds := gap.failedRead(); holds {
			failed = append(failed, read)
		}
	}
	return cichecks.DistinctFailedReads(failed)
}

func (g Gap) failedRead() (cichecks.FailedRead, bool) {
	if g.Reason != GapGone && g.Reason != GapRepairGaveUp {
		return cichecks.FailedRead{}, false
	}
	return cichecks.FailedRead{
		Kind: g.ObjectKind, ObjectID: g.ObjectID, Attempt: g.Attempt,
		ObjectName: g.ObjectName, Reason: g.words(),
	}, true
}

func (h Head) statusContexts() map[string]bool {
	contexts := make(map[string]bool, len(h.Statuses))
	for _, status := range h.Statuses {
		contexts[status.Context] = true
	}
	for _, gap := range h.Missing {
		if gap.FromStatus && gap.SuiteID == 0 && gap.Name != "" {
			contexts[gap.Name] = true
		}
	}
	return contexts
}

// SelectionInput is what the selection (cichecks.Select) reads of h in the event mode, built here
// for each event-mode caller of the selection (the results routes and the check states settler, and
// the merge bot gate through the results read). It reads h's check-only view (Head.Checks):
// each run the record holds, with its App, suite, start, end, status, conclusion and URL, but each
// run Dispatch writes itself (dispatch.Written), which is no CI evidence; each GitHub Actions
// suite's workflow file, event, workflow run and attempts; and Unread, which answers, for a
// check-run name and the App its runs must carry, why the record cannot decide the name, if it
// cannot, and each read of GitHub the record holds as failed that touches the name: one GitHub
// answered 404 or 410 (GapGone) or one the CI repair gave up (GapRepairGaveUp). A name the record
// holds a commit status of and no check run of reads not known, since a commit status proves no
// check. Else, a head the record holds no row of, or only commit statuses of, touches every name,
// so missing evidence reads unread, never absent; and otherwise the first gap that touches the
// name (Head.Touching) supplies the display reason. Every applicable failed read is retained,
// skipping a gap of a suite the record names of another App, since no run of that suite proves the
// name (an App of 0 skips no gap). A name whose only runs are Dispatch's own reads as a name with
// no run in that gap check too, so a gap that touches every name with no run touches it.
// writtenOnly is each name, sorted, whose only runs at h are ones Dispatch writes: the selection
// reads it absent where nothing touches it, and its answer says a run Dispatch writes proves no
// check. The caller sets the CI checks map, whether the head is an open pull request's current
// head, and the words that name the head.
func SelectionInput(h Head, dispatch DispatchChecks) (input cichecks.Head, writtenOnly []string) {
	input = cichecks.Head{Runs: make([]cichecks.Run, 0, len(h.Runs)), Suites: make(map[int64]cichecks.Suite, len(h.Suites)), RunsWhole: true}
	written, kept := map[string]bool{}, map[string]bool{}
	read := h.Checks()
	read.Runs = make([]cievidence.CheckRun, 0, len(h.Runs))
	for _, run := range h.Runs {
		if dispatch.Written(run) {
			written[run.Name] = true
			continue
		}
		kept[run.Name] = true
		read.Runs = append(read.Runs, run)
		input.Runs = append(input.Runs, cichecks.Run{
			ID: run.ID, Name: run.Name, AppID: run.AppID, AppSlug: run.AppSlug, SuiteID: run.CheckSuiteID,
			Status: string(run.Status), Conclusion: string(run.Conclusion), StartedAt: run.StartedAt,
			CompletedAt: run.CompletedAt, URL: run.URL,
		})
	}
	for name := range written {
		if !kept[name] {
			writtenOnly = append(writtenOnly, name)
		}
	}
	slices.Sort(writtenOnly)
	for _, suite := range h.Suites {
		if suite.Workflow == nil {
			continue
		}
		facts := cichecks.Suite{State: cichecks.SuiteKnown, Path: suite.Workflow.Path, Event: suite.Workflow.Event,
			WorkflowRunID: suite.Workflow.RunID, Attempts: make([]cichecks.Attempt, 0, len(suite.Workflow.Attempts))}
		for _, attempt := range suite.Workflow.Attempts {
			facts.Attempts = append(facts.Attempts, cichecks.Attempt{Number: attempt.Number, StartedAt: attempt.StartedAt})
		}
		input.Suites[suite.ID] = facts
	}
	statuses := h.statusContexts()
	provesNoCheck := func(name string) (string, bool) {
		if kept[name] || !statuses[name] {
			return "", false
		}
		return fmt.Sprintf("a commit status proves no check: the record holds a commit status of %q at the head and no check run of that name", name), true
	}
	apps := make(map[int64]int64, len(h.Suites)+len(h.Runs))
	for _, run := range h.Runs {
		if run.CheckSuiteID != 0 && run.AppID != 0 {
			apps[run.CheckSuiteID] = run.AppID
		}
	}
	for _, suite := range h.Suites {
		if suite.AppID != 0 {
			apps[suite.ID] = suite.AppID
		}
	}
	input.Unread = func(name string, app int64) (reason string, failedReads []cichecks.FailedRead, touched bool) {
		for _, gap := range read.Touching(name) {
			if suiteApp, known := apps[gap.SuiteID]; known && app > 0 && suiteApp != app {
				continue
			}
			if !touched {
				reason, touched = gap.words(), true
			}
			if failed, holds := gap.failedRead(); holds {
				failedReads = append(failedReads, failed)
			}
		}
		switch {
		case !h.Known:
			return "the record holds no row of the head, since no GitHub delivery, repair or backfill answer of its CI has reached Dispatch", failedReads, true
		case h.StatusOnly:
			if statusReason, ok := provesNoCheck(name); ok {
				return statusReason, failedReads, true
			}
			return "the record holds no check run, check suite or workflow run of the head, only commit statuses, which prove no check", failedReads, true
		default:
			if statusReason, ok := provesNoCheck(name); ok {
				return statusReason, failedReads, true
			}
			return reason, failedReads, touched
		}
	}
	return input, writtenOnly
}

func (g Gap) words() string {
	switch g.Reason {
	case GapLaneNotActive:
		return "no activation of the CI lane is recorded, so Dispatch's CI record is not known to hold every delivery"
	case GapLaneSuspended:
		return "the CI lane is suspended, so Dispatch's CI record is not known to hold every delivery"
	case GapHeadBeforeActivation:
		return "the head held a fact made before the CI lane's latest activation, so a delivery of it may have been lost, and no backfill read since has covered it"
	}
	if g.SuiteID == 0 && g.Name != "" {
		switch g.Reason {
		case GapStatusBeforeLaneGap:
			return fmt.Sprintf("the newest status of the context %q the record holds is older than a gap of the CI lane, so a newer one may have been lost", g.Name)
		case GapBodyOmitted:
			return fmt.Sprintf("the CI lane carried a status of the context %q without its body, and no read of GitHub has filled it", g.Name)
		case GapRepairGaveUp:
			return fmt.Sprintf("the CI repair gave up its read of %q a day after it fell due", g.Name)
		case GapBeforeActivation:
			return fmt.Sprintf("the newest status of the context %q the record holds was made before the CI lane's latest activation, so a newer one may have been lost", g.Name)
		}
		return fmt.Sprintf("the record lacks a fact of %q", g.Name)
	}
	suite := "a check suite the record does not know"
	if g.SuiteID != 0 {
		suite = fmt.Sprintf("check suite %d", g.SuiteID)
	}
	switch g.Reason {
	case GapUnresolved:
		return fmt.Sprintf("two completed states of a run of %s differ, and no read of GitHub has settled them", suite)
	case GapBodyOmitted:
		return fmt.Sprintf("the CI lane carried a delivery of %s or of one of its runs without its body, and no read of GitHub has filled it", suite)
	case GapGone:
		return fmt.Sprintf("GitHub answered 404 or 410 to a read of %s or of one of its runs", suite)
	case GapSuiteMissing:
		return fmt.Sprintf("the record holds no completion of %s, whose workflow run completed", suite)
	case GapSuiteRunning:
		return fmt.Sprintf("%s has not completed, so the record does not yet hold every run of it", suite)
	case GapNoWorkflowRun:
		return fmt.Sprintf("the record holds no workflow run of %s, a GitHub Actions suite", suite)
	case GapAttemptMissing:
		return fmt.Sprintf("the record lacks an attempt of the workflow run of %s below its newest", suite)
	case GapSuiteShort:
		return fmt.Sprintf("%s counts more runs of its newest attempt than the record holds", suite)
	case GapRepairGaveUp:
		return fmt.Sprintf("the CI repair gave up its read of %s or of one of its runs a day after it fell due", suite)
	case GapBeforeActivation:
		return fmt.Sprintf("the record's newest fact of %s or of one of its runs was made before the CI lane's latest activation, so a newer one may have been lost", suite)
	}
	return fmt.Sprintf("the record lacks a fact of %s", suite)
}
