package cievents

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/dispatch/cichecks"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// Reader reads Dispatch's CI record of one head (Read).
type Reader interface {
	Read(ctx context.Context, repo, sha string) (Head, error)
}

// HeadsReader also reads the record of many heads in one pass (ReadHeads), as an issue's results do.
type HeadsReader interface {
	Reader
	ReadHeads(ctx context.Context, refs []HeadRef) ([]Head, error)
}

// ErrReceiptCoverage means Dispatch could not read the broker's CI receipt coverage.
var ErrReceiptCoverage = errors.New("CI receipt coverage could not be read")

// StoreReader is the HeadsReader of the record in a database.
type StoreReader struct {
	Queryer         store.Queryer
	receiptBoundary func(context.Context) (receiptCheckpoint, error)
}

// AtReceiptBoundary waits for one receipt coverage result and uses it for this request's head reads.
func (r StoreReader) AtReceiptBoundary(ctx context.Context) (StoreReader, bool, error) {
	if r.receiptBoundary == nil {
		return r, true, nil
	}
	checkpoint, err := r.receiptBoundary(ctx)
	r.receiptBoundary = func(context.Context) (receiptCheckpoint, error) { return checkpoint, err }
	return r, checkpoint.epoch > 0 && err == nil, err
}

// Read is the record of repo at sha in r's database (Read).
func (r StoreReader) Read(ctx context.Context, repo, sha string) (Head, error) {
	heads, err := r.ReadHeads(ctx, []HeadRef{{Repo: repo, SHA: sha}})
	if err != nil {
		return Head{}, err
	}
	return heads[0], nil
}

// ReadHeads reads the record of each ref in one snapshot after checking receipt coverage.
func (r StoreReader) ReadHeads(ctx context.Context, refs []HeadRef) ([]Head, error) {
	if len(refs) == 0 {
		return nil, nil
	}
	if r.receiptBoundary == nil {
		return ReadHeads(ctx, r.Queryer, refs)
	}
	checkpoint, err := r.receiptBoundary(ctx)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrReceiptCoverage, err)
	}
	return readHeadsAtReceiptBoundary(ctx, r.Queryer, refs, checkpoint)
}

// Checks is h as the check selection reads it (SelectionInput): a commit status proves no check,
// so the view holds no commit status, no gap a commit status alone holds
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
// cannot. A name the record holds a commit status of and no check run of reads not known, since a
// commit status proves no check. Else, a head the record holds no row of, or only commit statuses
// of, touches every name, so missing evidence reads unread, never absent; and otherwise the first
// gap that touches the name (Head.Touching) decides, worded, skipping a gap of a suite the record
// names of another App, since no run of that suite proves the name (an App of 0 skips no gap). A
// name whose only runs are Dispatch's own reads as a name with no run in that gap check too, so a
// gap that touches every name with no run touches it. writtenOnly is each name, sorted, whose only
// runs at h are ones Dispatch writes: the selection reads it absent where nothing touches it, and
// its answer says a run Dispatch writes proves no check. The caller sets the CI checks map, whether
// the head is an open pull request's current head, and the words that name the head.
func SelectionInput(h Head, dispatch DispatchChecks) (input cichecks.Head, writtenOnly []string) {
	h = selectionFacts(h, dispatch)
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

func selectionFacts(h Head, dispatch DispatchChecks) Head {
	facts := Head{Known: h.Known, StatusOnly: h.StatusOnly, Missing: slices.Clone(h.Missing)}
	var written []cievidence.CheckRun
	for _, run := range h.Runs {
		if dispatch.Written(run) {
			written = append(written, cievidence.CheckRun{Name: run.Name, AppID: run.AppID, CheckSuiteID: run.CheckSuiteID})
			continue
		}
		facts.Runs = append(facts.Runs, cievidence.CheckRun{ID: run.ID, AppID: run.AppID, AppSlug: run.AppSlug, Name: run.Name,
			Status: run.Status, Conclusion: run.Conclusion, StartedAt: run.StartedAt, CompletedAt: run.CompletedAt, URL: run.URL,
			CheckSuiteID: run.CheckSuiteID})
	}
	slices.SortFunc(written, func(a, b cievidence.CheckRun) int {
		return cmp.Or(cmp.Compare(a.Name, b.Name), cmp.Compare(a.AppID, b.AppID), cmp.Compare(a.CheckSuiteID, b.CheckSuiteID))
	})
	facts.Runs = append(facts.Runs, slices.Compact(written)...)
	for _, suite := range h.Suites {
		kept := Suite{ID: suite.ID, AppID: suite.AppID}
		if suite.Workflow != nil {
			workflow := Workflow{Path: suite.Workflow.Path, Event: suite.Workflow.Event, RunID: suite.Workflow.RunID}
			for _, attempt := range suite.Workflow.Attempts {
				workflow.Attempts = append(workflow.Attempts, Attempt{Number: attempt.Number, StartedAt: attempt.StartedAt})
			}
			kept.Workflow = &workflow
		}
		facts.Suites = append(facts.Suites, kept)
	}
	for _, status := range h.Statuses {
		facts.Statuses = append(facts.Statuses, cievidence.Status{Context: status.Context})
	}
	return facts
}

// SelectionRevision is a digest of what SelectionInput reads of h (selectionFacts) to answer a
// check that is not one Dispatch writes: a change of it can change such a check's answer, and no
// other change of h can. The runs of the merge window and the merge bot (DispatchChecks.Written)
// count only through the App of their suite, which decides whether a gap of that suite touches a
// check, so each gap carries that App and a post of the bot's own check moves nothing else. Of
// the suites, only a GitHub Actions suite's workflow is read beyond its App. The verdict App's
// own run counts here as any run.
func SelectionRevision(h Head) (string, error) {
	facts := selectionFacts(h, DispatchChecks{})
	apps := make(map[int64]int64, len(facts.Runs)+len(facts.Suites))
	for _, run := range facts.Runs {
		if run.CheckSuiteID != 0 && run.AppID != 0 {
			apps[run.CheckSuiteID] = run.AppID
		}
	}
	for _, suite := range facts.Suites {
		if suite.AppID != 0 {
			apps[suite.ID] = suite.AppID
		}
	}
	type suiteGap struct {
		Gap
		App int64
	}
	gaps := make([]suiteGap, len(facts.Missing))
	for i, gap := range facts.Missing {
		gaps[i] = suiteGap{gap, apps[gap.SuiteID]}
	}
	facts.Missing = nil
	facts.Runs = slices.DeleteFunc(facts.Runs, func(run cievidence.CheckRun) bool { return DispatchChecks{}.Written(run) })
	facts.Suites = slices.DeleteFunc(facts.Suites, func(suite Suite) bool { return suite.Workflow == nil })
	encoded, err := json.Marshal(struct {
		Facts Head
		Gaps  []suiteGap
	}{facts, gaps})
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(encoded)
	return hex.EncodeToString(sum[:]), nil
}

func (g Gap) words() string {
	switch g.Reason {
	case GapLaneNotActive:
		return "no activation of the CI lane is recorded, so Dispatch's CI record is not known to hold every delivery"
	case GapLaneSuspended:
		return "the CI lane is suspended, so Dispatch's CI record is not known to hold every delivery"
	case GapHeadBeforeActivation:
		return "the head held a fact made before the CI lane's latest activation, so a delivery of it may have been lost, and no backfill read since has covered it"
	case GapCIReceiptsUnprocessed:
		return "Dispatch has not processed every CI receipt stored at the broker"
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
