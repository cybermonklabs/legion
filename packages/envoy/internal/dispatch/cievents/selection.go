package cievents

import (
	"context"
	"fmt"
	"slices"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/dispatch/cichecks"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type Reader interface {
	Read(ctx context.Context, repo, sha string) (Head, error)
}

type StoreReader struct {
	Queryer store.Queryer
}

func (r StoreReader) Read(ctx context.Context, repo, sha string) (Head, error) {
	return Read(ctx, r.Queryer, repo, sha)
}

func (h Head) Checks() Head {
	view := h
	view.Statuses = nil
	view.Missing = slices.DeleteFunc(slices.Clone(h.Missing), func(gap Gap) bool { return gap.FromStatus })
	if h.StatusOnly {
		view.Known, view.StatusOnly = false, false
	}
	return view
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

func SelectionInput(h Head, dispatch DispatchChecks) (input cichecks.Head, writtenOnly []string) {
	input = cichecks.Head{Runs: make([]cichecks.Run, 0, len(h.Runs)), Suites: make(map[int64]cichecks.Suite, len(h.Suites))}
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
	switch {
	case !h.Known:
		input.Unread = func(string, int64) (string, bool) {
			return "the record holds no row of the head, since no GitHub delivery, repair or backfill answer of its CI has reached Dispatch", true
		}
		return input, writtenOnly
	case h.StatusOnly:
		input.Unread = func(name string, _ int64) (string, bool) {
			if reason, ok := provesNoCheck(name); ok {
				return reason, true
			}
			return "the record holds no check run, check suite or workflow run of the head, only commit statuses, which prove no check", true
		}
		return input, writtenOnly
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
	input.Unread = func(name string, app int64) (string, bool) {
		if reason, ok := provesNoCheck(name); ok {
			return reason, true
		}
		for _, gap := range read.Touching(name) {
			if suiteApp, known := apps[gap.SuiteID]; known && app > 0 && suiteApp != app {
				continue
			}
			return gap.words(), true
		}
		return "", false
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
