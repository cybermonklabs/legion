package cancel

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/mergegroupcancel"
)

// namedRun reads the run a replacement dispatch's title names ("CI replacement: run <id>, ..."),
// so a named run absent from the listings, such as one that has completed, is read by its ID and
// handed to the decision beside it. Whether the dispatch is a replacement at all is the
// decision's to judge.
var namedRun = regexp.MustCompile(`^CI replacement: run ([0-9]+),`)

// How a pass found the asking run, as its found line names it.
const (
	askingFromHint    = "hint"
	askingFromListing = "listing"
)

// started finds the group's own run for a checks_requested event. Reuse a
// previously confirmed run, then try the workflow_run hints, then list the
// branch and head. Only GitHub's answers reach DecideStarted.
func (p *pass) started(ctx context.Context) result {
	branch := strings.TrimPrefix(p.ev.HeadRef, "refs/heads/")
	start := p.clock.Now()
	bound := p.ev.ReceivedAt.Add(askingBound)
	if start.After(bound) {
		return result{disposition: dispositionDecide, outcome: OutcomeHandedOff, why: "the asking run's three-minute bound passed before this pass could read; CI's own act cancels the older groups"}
	}
	if err := p.readToken(ctx); err != nil {
		return p.failed(err, result{})
	}
	asking, found := p.knownAsking(branch)
	var hints, refused []int64
	var wakes *int64
	source := ""
	if !found {
		hints, wakes = p.hintedRuns(ctx, branch)
		var err error
		asking, found, refused, err = p.hintedAsking(ctx, branch, hints)
		if err != nil {
			return p.failed(err, result{refused: refused})
		}
		source = askingFromHint
	}
	if !found {
		source = askingFromListing
		runs, err := p.listRuns(ctx, "asking_lookup", runQuery{event: "merge_group", branch: branch, headSHA: p.ev.HeadSHA})
		if err != nil {
			return p.failed(err, result{refused: refused})
		}
		asking, found = askingRun(runs, branch, p.ev.HeadSHA)
	}
	if !found {
		next := start.Add(askingEvery)
		if next.After(bound) {
			p.log.Warn("dispatch: merge group cancel: no merge_group run of the group's branch and head was listed by the three-minute bound; the event is handed to CI's own act",
				"branch", branch, "bound", bound)
			return result{disposition: dispositionDecide, outcome: OutcomeHandedOff, why: "the asking run was not listed by the three-minute bound; CI's own act cancels the older groups"}
		}
		return result{disposition: dispositionWait, next: next, why: "the asking run is not listed yet", refused: refused, hintWakes: wakes}
	}
	if source != "" {
		p.log.Info("dispatch: merge group cancel: found the asking run", "asking_source", source, "run_id", asking.ID,
			"run_created_at", asking.CreatedAt, "hints", len(hints))
	}
	r := result{asking: &AskingRun{ID: asking.ID, CreatedAt: asking.CreatedAt}, refused: refused}
	listed, err := p.decisionRuns(ctx, branch, source, &asking, &r)
	if err != nil {
		return p.failed(err, r)
	}
	return p.act(ctx, mergegroupcancel.DecideStarted(mergegroupcancel.Asking{ID: asking.ID, HeadBranch: branch}, listed), r)
}

// knownAsking reuses the immutable ID and creation time verified by an
// earlier pass. The active listing supplies the run's current status.
func (p *pass) knownAsking(branch string) (mergegroupcancel.Run, bool) {
	known := p.ev.Asking
	if known == nil {
		return mergegroupcancel.Run{}, false
	}
	return mergegroupcancel.Run{ID: known.ID, HeadBranch: branch, HeadSha: p.ev.HeadSHA, CreatedAt: known.CreatedAt, Event: "merge_group"}, true
}

// hintedRuns is the IDs of the runs that workflow_run deliveries named for the event's entry,
// branch and head within Retention (RecordRunHint) that GitHub has not refused for the event, and
// the event's HintWakes beside them (eventHints). A read that failed is logged and answers no run
// and the HintWakes the claim read, so the pass lists the asking run as it does with no hint, and a
// hint recorded since the claim still makes the event due at once (Wait).
func (p *pass) hintedRuns(ctx context.Context, branch string) ([]int64, *int64) {
	wakes, hints, err := eventHints(ctx, p.w.DB, p.ev.ID, branch, p.clock.Now().Add(-Retention))
	if err != nil {
		if ctx.Err() == nil {
			p.log.Warn("dispatch: merge group cancel: the run hints could not be read; the asking run is listed", "error", err)
		}
		claimed := p.ev.HintWakes
		return nil, &claimed
	}
	return hints, &wakes
}

// hintedAsking reads each hinted run by its ID and answers the one askingRun chooses of those
// GitHub's answer confirms (hintRefusal), and false where it confirms none, beside the hints
// GitHub's answers refused. Every field of the run it answers is GitHub's.
func (p *pass) hintedAsking(ctx context.Context, branch string, hints []int64) (mergegroupcancel.Run, bool, []int64, error) {
	var confirmed []mergegroupcancel.Run
	var refused []int64
	for _, id := range hints {
		item, found, err := p.readRunItem(ctx, "asking_hint", id)
		if err != nil {
			return mergegroupcancel.Run{}, false, refused, err
		}
		if why := p.hintRefusal(item, found, branch); why != "" {
			p.log.Warn("dispatch: merge group cancel: GitHub's read of a hinted run does not confirm it as the group's; the hint is not used",
				"run_id", id, "why", why)
			refused = append(refused, id)
			continue
		}
		confirmed = append(confirmed, item.run())
	}
	asking, found := askingRun(confirmed, branch, p.ev.HeadSHA)
	return asking, found, refused, nil
}

// hintRefusal is why GitHub's read of a hinted run refuses it as the event's asking run, "" where
// it confirms it: a merge_group run on the group's branch at its head that the listings could name
// (runRefusal), so a hint confirms only a run the asking run's listing names.
func (p *pass) hintRefusal(item runItem, found bool, branch string) string {
	if why := p.runRefusal(item, found); why != "" {
		return why
	}
	switch {
	case item.Event != "merge_group":
		return fmt.Sprintf("the run's event is %q", item.Event)
	case item.HeadBranch != branch || item.HeadSHA != p.ev.HeadSHA:
		return fmt.Sprintf("the run is on the branch %q at the head %q", item.HeadBranch, item.HeadSHA)
	}
	return ""
}

// recordRefusal is why GitHub's read of a run a delivery recorded refuses it as a run the listing
// of the unfinished runs could name, "" where it confirms it: a merge_group run, or a
// workflow_dispatch run on a queue branch, that the listings could name (runRefusal).
func (p *pass) recordRefusal(item runItem, found bool) string {
	if why := p.runRefusal(item, found); why != "" {
		return why
	}
	if item.Event != "merge_group" && (item.Event != "workflow_dispatch" || !strings.HasPrefix(item.HeadBranch, queueBranch)) {
		return fmt.Sprintf("the run's event is %q on the branch %q", item.Event, item.HeadBranch)
	}
	return ""
}

// runRefusal is why GitHub's read of a run a delivery named refuses it as a run of the event's
// workflow file, created within the window the listings read (listedCreation), "" where it is one.
func (p *pass) runRefusal(item runItem, found bool) string {
	since, until := listedCreation(p.clock.Now())
	switch {
	case !found:
		return "GitHub knows no such run"
	case item.Path != WorkflowPath(p.ev.Workflow):
		return fmt.Sprintf("the run is of the workflow %q", item.Path)
	case item.CreatedAt.Before(since) || item.CreatedAt.After(until):
		return fmt.Sprintf("the run was created at %s, outside the creation window the listing reads", item.CreatedAt.UTC().Format(time.RFC3339))
	}
	return ""
}

// askingRun is the merge_group run of branch at head, the earliest created where GitHub lists more
// than one, and false where it lists none.
func askingRun(runs []mergegroupcancel.Run, branch, head string) (mergegroupcancel.Run, bool) {
	var asking mergegroupcancel.Run
	found := false
	for _, run := range runs {
		if run.HeadBranch != branch || run.HeadSha != head || (run.Event != "" && run.Event != "merge_group") {
			continue
		}
		if !found || run.CreatedAt.Before(asking.CreatedAt) || run.CreatedAt.Equal(asking.CreatedAt) && run.ID < asking.ID {
			asking, found = run, true
		}
	}
	return asking, found
}

// decisionRuns is the runs DecideStarted takes for asking: the unfinished runs (unfinishedRuns),
// the asking run where they leave it out, and the runs a replacement's title names that they leave
// out (resolveNamed). Where the asking run came from no listing of the event's own, an earlier run
// of its branch and head among them is the asking run, set on asking and on r. Where they came
// from the worker's recent listing, and that listing is listingFresh old once every read is
// answered, it takes them again from a listing of the pass's own, so no decision rests on an older
// listing. It logs where they came from.
func (p *pass) decisionRuns(ctx context.Context, branch, source string, asking *mergegroupcancel.Run, r *result) ([]mergegroupcancel.Run, error) {
	reuse := true
	for {
		u, err := p.unfinishedRuns(ctx, branch, asking.ID, source != askingFromListing, reuse)
		if err != nil {
			return nil, err
		}
		listed := u.runs
		if !slices.ContainsFunc(listed, func(run mergegroupcancel.Run) bool { return run.ID == asking.ID }) {
			listed = append(listed, *asking)
		}
		if source != askingFromListing {
			// An earlier pass may have persisted a hinted run before it could finish
			// the active listing. In both cases use the earliest confirmed run.
			if earliest, _ := askingRun(listed, branch, p.ev.HeadSHA); earliest.ID != asking.ID {
				p.log.Warn("dispatch: merge group cancel: a merge_group run of the group's branch and head created before the hinted one is the asking run",
					"run_id", earliest.ID, "hinted_run_id", asking.ID)
				*asking = earliest
				r.asking = &AskingRun{ID: asking.ID, CreatedAt: asking.CreatedAt}
			}
		}
		if listed, err = p.resolveNamed(ctx, listed); err != nil {
			return nil, err
		}
		if age := p.clock.Now().Sub(u.began); u.recent && age >= listingFresh {
			p.log.Info("dispatch: merge group cancel: the recent listing aged past 30 seconds during the pass's reads; the unfinished runs are listed",
				"listed_at", u.began, "age", age, "recorded_reads", u.reads)
			reuse = false
			continue
		}
		from := "listing"
		if u.recent {
			from = "recent_listing"
		}
		p.log.Info("dispatch: merge group cancel: the unfinished runs", "source", from, "listed_at", u.began, "runs", len(u.runs),
			"recorded_reads", u.reads)
		return listed, nil
	}
}

// unfinished is the unfinished runs a pass took (unfinishedRuns): when the listing they come from
// began, whether that is the worker's recent listing, and how many recorded runs the pass read by
// their IDs beside it.
type unfinished struct {
	runs   []mergegroupcancel.Run
	began  time.Time
	recent bool
	reads  int
}

// unfinishedRuns is every unfinished merge_group run of the workflow and every unfinished
// workflow_dispatch run on a queue branch: where reuse is set, the worker's last listing of the
// entry, where it began within listingFresh of now, completed by recentRuns; else, or where
// recentRuns cannot complete it, a listing of the pass's own (activeRuns). The worker keeps the
// unfinished runs of either for the passes after it. Where lookup is set, the asking run came from
// no listing of the event's own, and the worker's listing can predate an earlier run of its branch
// and head, which is then the asking run, and no record shows there is none: before it takes that
// listing it lists the branch and head again, and the runs it answers, whatever their status, stay
// with the runs it answers either way.
func (p *pass) unfinishedRuns(ctx context.Context, branch string, asking int64, lookup, reuse bool) (unfinished, error) {
	entry := Entry{Repo: p.ev.Repo, Workflow: p.ev.Workflow}
	var looked []mergegroupcancel.Run
	if recent, ok := p.w.recentListing(entry, p.clock.Now()); reuse && ok {
		if lookup {
			var err error
			if looked, err = p.listRuns(ctx, "asking_lookup", runQuery{event: "merge_group", branch: branch, headSHA: p.ev.HeadSHA}); err != nil {
				return unfinished{}, err
			}
		}
		runs, reads, ok, err := p.recentRuns(ctx, branch, asking, withRuns(recent.runs, looked), recent.began)
		if err != nil {
			return unfinished{}, err
		}
		if ok {
			kept := slices.DeleteFunc(slices.Clone(runs), func(run mergegroupcancel.Run) bool { return run.Status == "completed" })
			p.w.keepListing(entry, listing{began: recent.began, runs: kept})
			return unfinished{runs: runs, began: recent.began, recent: true, reads: reads}, nil
		}
	}
	now := p.clock.Now()
	runs, err := p.activeRuns(ctx)
	if err != nil {
		return unfinished{}, err
	}
	p.w.keepListing(entry, listing{began: now, runs: runs})
	return unfinished{runs: withRuns(runs, looked), began: now}, nil
}

// withRuns is runs with each of more whose ID runs does not hold.
func withRuns(runs, more []mergegroupcancel.Run) []mergegroupcancel.Run {
	for _, run := range more {
		if !slices.ContainsFunc(runs, func(known mergegroupcancel.Run) bool { return known.ID == run.ID }) {
			runs = append(runs, run)
		}
	}
	return runs
}

// recentRuns is runs, a listing that began at began, with each run of the asking pull request
// recorded since read by its ID (recordedRuns). It answers how many records it read, and false
// where the records cannot be read.
func (p *pass) recentRuns(ctx context.Context, branch string, asking int64, runs []mergegroupcancel.Run, began time.Time) ([]mergegroupcancel.Run, int, bool, error) {
	records, err := runRecordsSince(ctx, p.w.DB, p.ev.Repo, p.ev.Workflow, began.Add(-listingSkew))
	if err != nil {
		if ctx.Err() == nil {
			p.log.Warn("dispatch: merge group cancel: the recorded runs could not be read; the unfinished runs are listed", "error", err)
		}
		return nil, 0, false, nil
	}
	read, reads, err := p.recordedRuns(ctx, branch, asking, runs, records)
	if err != nil {
		return nil, reads, false, err
	}
	return append(runs, read...), reads, true, nil
}

// recordedRuns reads by its ID each run of records on a queue branch of the asking pull request
// that listed does not name, other than the asking run, and answers those GitHub's answers confirm
// (recordRefusal) and name unfinished, beside how many it read. A record names no run the decision
// takes: GitHub's answer does. A run of another pull request is none the decision may cancel, and
// is not read.
func (p *pass) recordedRuns(ctx context.Context, branch string, asking int64, listed []mergegroupcancel.Run, records []runRecord) ([]mergegroupcancel.Run, int, error) {
	pr, ok := mergegroupcancel.AskingPullRequest(branch)
	if !ok {
		return nil, 0, nil
	}
	known := map[int64]bool{asking: true}
	for _, run := range listed {
		known[run.ID] = true
	}
	var runs []mergegroupcancel.Run
	reads := 0
	for _, record := range records {
		if known[record.ID] || !mergegroupcancel.OfPullRequest(record.HeadBranch, pr) {
			continue
		}
		known[record.ID] = true
		reads++
		item, found, err := p.readRunItem(ctx, "run_read", record.ID)
		if err != nil {
			return nil, reads, err
		}
		if why := p.recordRefusal(item, found); why != "" {
			p.log.Warn("dispatch: merge group cancel: GitHub's read of a recorded run does not confirm it as a run the listing names; the record is not used",
				"run_id", record.ID, "why", why)
			continue
		}
		if item.Status != "completed" {
			runs = append(runs, item.run())
		}
	}
	return runs, reads, nil
}

// activeRuns is every unfinished merge_group run of the workflow and every unfinished
// workflow_dispatch run on a queue branch: a listing per event and status, each run once.
func (p *pass) activeRuns(ctx context.Context) ([]mergegroupcancel.Run, error) {
	var runs []mergegroupcancel.Run
	seen := map[int64]bool{}
	for _, event := range []string{"merge_group", "workflow_dispatch"} {
		for _, status := range activeStatuses {
			listed, err := p.listRuns(ctx, "run_list", runQuery{event: event, status: status})
			if err != nil {
				return nil, err
			}
			for _, run := range listed {
				if seen[run.ID] || event == "workflow_dispatch" && !strings.HasPrefix(run.HeadBranch, queueBranch) {
					continue
				}
				seen[run.ID] = true
				runs = append(runs, run)
			}
		}
	}
	return runs, nil
}

// resolveNamed is runs with each run a replacement dispatch's title names that runs leave out,
// read by its ID (a run GitHub knows no longer is left out).
func (p *pass) resolveNamed(ctx context.Context, runs []mergegroupcancel.Run) ([]mergegroupcancel.Run, error) {
	have := make(map[int64]bool, len(runs))
	for _, run := range runs {
		have[run.ID] = true
	}
	for _, run := range runs {
		if run.Event != "workflow_dispatch" {
			continue
		}
		named := namedRun.FindStringSubmatch(run.DisplayTitle)
		if named == nil {
			continue
		}
		id, err := strconv.ParseInt(named[1], 10, 64)
		if err != nil || have[id] {
			continue
		}
		have[id] = true
		resolved, found, err := p.readRun(ctx, id)
		if err != nil {
			return nil, fmt.Errorf("read the run replacement %d names: %w", run.ID, err)
		}
		if found {
			runs = append(runs, resolved)
		}
	}
	return runs, nil
}

// removed works a destroyed event. Reason merged keeps every run with no request. Every other
// reason, absent and unknown ones too, reads the removed branch: while it still names the
// destroyed head it reads again refEvery after the start of each read, and keeps the runs once
// refBound has passed; the first read whose branch no longer names that head, with the base read
// right after it, is the first snapshot, and the second, the branch and its base, is taken
// snapshotGap after it. Both are persisted. The runs of the destroyed head on the branch, both
// events and every page, with each run a replacement names that they leave out, each unfinished
// head compared once with the base, and both snapshots go to mergegroupcancel.DecideRemoval, which
// cancels nothing where a snapshot read no base.
func (p *pass) removed(ctx context.Context) result {
	if p.ev.Reason == "merged" {
		return result{disposition: dispositionDecide, outcome: OutcomeKept, why: "the destroyed group merged, so its runs tested the tree that landed and no run is read or cancelled"}
	}
	branch := strings.TrimPrefix(p.ev.HeadRef, "refs/heads/")
	base := strings.TrimPrefix(p.ev.BaseRef, "refs/heads/")
	if base == "" {
		return result{disposition: dispositionDecide, outcome: OutcomeHandedOff, why: "the event names no base ref, so no snapshot can establish a ref change"}
	}
	r := result{first: p.ev.First, second: p.ev.Second}
	if r.first == nil {
		if err := p.readToken(ctx); err != nil {
			return p.failed(err, r)
		}
		read, err := p.readBranch(ctx, branch)
		if err != nil {
			return p.failed(err, r)
		}
		if read.Branch == p.ev.HeadSHA {
			r.last = &read
			if read.At.Add(refEvery).After(p.ev.ReceivedAt.Add(refBound)) {
				r.disposition, r.outcome, r.why = dispositionDecide, OutcomeKept, "the branch still named the destroyed head when the 60 s bound came, so the queue may still hold the group"
				return r
			}
			r.disposition, r.next, r.why = dispositionWait, read.At.Add(refEvery), "the branch still names the destroyed head"
			return r
		}
		if read.Base, err = p.readBase(ctx, base); err != nil {
			return p.failed(err, r)
		}
		r.first = &read
		r.disposition, r.next, r.why = dispositionWait, read.At.Add(snapshotGap), "the first snapshot no longer names the destroyed head; the second follows ten seconds after it"
		return r
	}
	if r.second == nil {
		if due := r.first.At.Add(snapshotGap); p.clock.Now().Before(due) {
			r.disposition, r.next, r.why = dispositionWait, due, "the second snapshot is not due yet"
			return r
		}
	}
	if err := p.readToken(ctx); err != nil {
		return p.failed(err, r)
	}
	if r.second == nil {
		read, err := p.readRefs(ctx, branch, base)
		if err != nil {
			return p.failed(err, r)
		}
		r.second = &read
	}
	var runs []mergegroupcancel.Run
	for _, event := range []string{"merge_group", "workflow_dispatch"} {
		listed, err := p.listRuns(ctx, "run_list", runQuery{event: event, branch: branch, headSHA: p.ev.HeadSHA})
		if err != nil {
			return p.failed(err, r)
		}
		for _, run := range listed {
			if !slices.ContainsFunc(runs, func(have mergegroupcancel.Run) bool { return have.ID == run.ID }) {
				runs = append(runs, run)
			}
		}
	}
	runs, err := p.resolveNamed(ctx, runs)
	if err != nil {
		return p.failed(err, r)
	}
	reads := [2]mergegroupcancel.Read{
		{BranchTip: r.first.Branch, BaseTip: r.first.Base},
		{BranchTip: r.second.Branch, BaseTip: r.second.Base},
	}
	var merged []string
	if r.first.Base != "" && r.second.Base != "" {
		for _, head := range unfinishedHeads(runs, branch) {
			contained, err := p.merged(ctx, head, r.second.Base)
			if err != nil {
				return p.failed(err, r)
			}
			if contained {
				merged = append(merged, head)
			}
		}
	}
	decision := mergegroupcancel.DecideRemoval(mergegroupcancel.Removed{Ref: branch, HeadSha: p.ev.HeadSHA, Reason: p.ev.Reason}, runs, reads, merged)
	if decision.Unknown {
		p.logDecision(decision)
		p.log.Warn("dispatch: merge group cancel: a snapshot read no base, so no ref change is established and no run is cancelled; the event is handed to CI's own act")
		r.disposition, r.outcome, r.why = dispositionDecide, OutcomeHandedOff, "a snapshot read no base, so the decision is unknown and no run is cancelled"
		return r
	}
	return p.act(ctx, decision, r)
}

// unfinishedHeads is each distinct head of a run on branch that has not completed, in the order
// runs lists them: the heads a compare with the base is asked of, once each.
func unfinishedHeads(runs []mergegroupcancel.Run, branch string) []string {
	var heads []string
	for _, run := range runs {
		if run.HeadBranch == branch && run.Status != "completed" && run.HeadSha != "" && !slices.Contains(heads, run.HeadSha) {
			heads = append(heads, run.HeadSha)
		}
	}
	return heads
}

// act carries out decision: it writes a decision line for each judged run, and force-cancels each
// run the decision gives, in its order, that has no accepted force-cancel recorded (Call.Accepted).
// A run whose earlier force-cancel's result is unknown is read first, and asked again only while it
// is unfinished (reconcile). Each POST is recorded attempting before it is sent, a compare-and-set
// on the run's row as the pass read it (RecordAttempt), and its answer after (RecordAnswer); a row
// another pass changed since is judged again as it stands, a row attempting under another pass
// leaves the event to look again, and a 202 and a 409 are done. Any other answer fails the event,
// which a repeated delivery opens again (RecordEvent). A POST the pass's lost claim or its
// process's stop cut before GitHub answered is recorded unknown, and the pass ends there
// (failed). An answer that cannot be recorded leaves the row attempting, and the pass leaves its
// claim to lapse (lapse). It does the same, with no POST sent, where the record of an attempt
// failed other than by ErrNotOwner: that record may have committed, leaving the row attempting.
func (p *pass) act(ctx context.Context, decision mergegroupcancel.Decision, r result) result {
	p.logDecision(decision)
	if len(decision.Cancels) == 0 {
		r.disposition, r.outcome, r.why = dispositionDecide, OutcomeKept, "the decision cancels no run"
		return r
	}
	ids := make([]int64, len(decision.Cancels))
	for i, verdict := range decision.Cancels {
		ids[i] = verdict.Run.ID
	}
	calls, err := ReadCalls(ctx, p.w.DB, p.ev.Repo, ids)
	if err != nil {
		return p.storeFailed(err, r)
	}
	read := make(map[int64]Call, len(calls))
	for _, call := range calls {
		read[call.RunID] = call
	}
	var todo []int64
	for _, id := range ids {
		ask, err := p.reconcile(ctx, id, read[id], &r)
		if err != nil {
			return p.failed(err, r)
		}
		if ask {
			todo = append(todo, id)
		}
	}
	if len(todo) == 0 {
		r.disposition, r.outcome, r.why = dispositionDecide, OutcomeCancelled, "every run the decision cancels has its force-cancel accepted or has completed"
		return r
	}
	if err := p.writeToken(ctx); err != nil {
		var grant *githubapp.ActionsGrantError
		if errors.As(err, &grant) {
			p.log.Warn("dispatch: merge group cancel: the cancel App's installation lacks actions: write, so no run is force-cancelled; the event is handed to CI's own act",
				"installation", grant.InstallationID, "runs", todo)
			r.disposition, r.outcome, r.why = dispositionDecide, OutcomeHandedOff, "the cancel App's installation lacks actions: write"
			return r
		}
		return p.failed(err, r)
	}
	failed := false
runs:
	for _, id := range todo {
		for observed, tries := read[id], 1; ; tries++ {
			now := p.clock.Now()
			if !now.Before(p.deadline) {
				return p.failed(errDeadline, r)
			}
			call, attempting, err := RecordAttempt(ctx, p.w.DB, p.ev.ID, p.token, id, observed, now)
			if errors.Is(err, ErrNotOwner) {
				r.disposition = dispositionLost
				return r
			}
			if err != nil {
				// The statement may have committed with only its answer lost. RecordAttempt refuses
				// such a row to every pass, and MarkUnknown marks it only once another token holds
				// the event, so the pass lapses even while its process stops: a release would let
				// the next claim take the event with no takeover to mark the row.
				p.log.Error("dispatch: merge group cancel: record the attempt of a force-cancel; its row may stand attempting until a pass taking the event over marks it unknown",
					"run_id", id, "error", err)
				return p.lapse(r, fmt.Sprintf("the record of the attempt to force-cancel run %d failed and may have committed", id))
			}
			if attempting {
				break
			}
			if call.State == CallAttempting {
				p.log.Info("dispatch: merge group cancel: another delivery's pass is force-cancelling the run; this event looks again",
					"run_id", id, "by_delivery_guid", call.GUID)
				r.disposition, r.next, r.why = dispositionWait, now.Add(storeRetry), fmt.Sprintf("another delivery's pass is force-cancelling run %d", id)
				return r
			}
			if tries == attemptTries {
				p.log.Info("dispatch: merge group cancel: the run's force-cancel record changed again before this pass could record its attempt; this event looks again",
					"run_id", id, "state", call.State, "attempt_owner", call.Owner, "attempted_at", call.AttemptedAt)
				r.disposition, r.next, r.why = dispositionWait, now.Add(storeRetry), fmt.Sprintf("run %d's force-cancel record kept changing as this pass recorded its attempt", id)
				return r
			}
			ask, err := p.reconcile(ctx, id, call, &r)
			if err != nil {
				return p.failed(err, r)
			}
			if !ask {
				continue runs
			}
			observed = call
		}
		status, err := p.forceCancel(ctx, id)
		if errors.Is(err, errStopped) || errors.Is(err, errShutdown) {
			// No answer was read: the row is unknown, so the pass that works the event next
			// reads the run before it asks again.
			if !p.recordAnswer(ctx, id, 0) {
				return p.lapse(r, fmt.Sprintf("the force-cancel of run %d got no answer, and its row could not be recorded unknown", id))
			}
			return p.failed(err, r)
		}
		recorded := p.recordAnswer(ctx, id, status)
		accepted := err == nil && acceptedStatus(status)
		p.log.Info("dispatch: merge group cancel force-cancel", "run_id", id, "status", known(status, status != 0), "accepted", accepted, "error", errText(err))
		r.answers = append(r.answers, fmt.Sprintf("%d=%v", id, known(status, status != 0)))
		if !recorded {
			return p.lapse(r, fmt.Sprintf("the answer to the force-cancel of run %d could not be recorded", id))
		}
		if _, limited := githubapp.AsRateLimit(err); limited {
			return p.failed(err, r)
		}
		failed = failed || !accepted
	}
	if failed {
		r.disposition, r.outcome, r.why = dispositionDecide, OutcomeFailed, "a force-cancel had an answer other than 202 or 409, or none; a repeated delivery tries it again"
		return r
	}
	r.disposition, r.outcome, r.why = dispositionDecide, OutcomeCancelled, "every force-cancel the decision gives was accepted"
	return r
}

// reconcile reports whether the pass asks GitHub to force-cancel run id, given call, the run's
// row as the pass last read it (the zero Call for none): never where GitHub accepted a
// force-cancel of it already (Call.Accepted), and, where an earlier force-cancel's result is
// unknown, only once the run's read by its ID finds it unfinished. A run it does not ask for is
// added to r's answers. A row attempting is asked for, so its record, which RecordAttempt refuses,
// leaves the event to look again in the decision's order.
func (p *pass) reconcile(ctx context.Context, id int64, call Call, r *result) (bool, error) {
	switch {
	case call.Accepted():
		p.log.Info("dispatch: merge group cancel: the run's force-cancel is recorded as accepted already; no call is made",
			"run_id", id, "status", call.Status, "by_delivery_guid", call.GUID)
		r.answers = append(r.answers, fmt.Sprintf("%d=%d recorded", id, call.Status))
		return false, nil
	case call.State == CallUnknown:
		run, found, err := p.readRun(ctx, id)
		if err != nil {
			return false, err
		}
		if !found || run.Status == "completed" {
			p.log.Info("dispatch: merge group cancel: the earlier force-cancel's result is unknown and the run has completed; no call is made",
				"run_id", id, "run_found", found, "run_status", run.Status, "attempted_at", call.AttemptedAt)
			r.answers = append(r.answers, fmt.Sprintf("%d=unknown, completed", id))
			return false, nil
		}
		p.log.Info("dispatch: merge group cancel: the earlier force-cancel's result is unknown and the run is unfinished; it is force-cancelled again",
			"run_id", id, "run_status", run.Status, "attempted_at", call.AttemptedAt)
	}
	return true, nil
}

// forceCancel is the force-cancel of run id with the write token, sent while the pass holds its
// claim, and GitHub's status, 0 where it gave none.
func (p *pass) forceCancel(ctx context.Context, id int64) (int, error) {
	attemptCtx, cancel, err := p.request(ctx, "force_cancel")
	if err != nil {
		return 0, err
	}
	defer cancel()
	status, err := p.w.GitHub.ForceCancel(attemptCtx, p.owner, p.name, id)
	if err != nil && status == 0 {
		if ended := p.ended(); ended != nil {
			return 0, ended
		}
	}
	return status, err
}

// recordAnswer records the answer to the pass's force-cancel of run id: status, or unknown for 0.
// It is written past the end of the pass's context, bounded by recordTimeout, so an answer GitHub
// gave is kept by a pass its shutdown or its lost claim ends. It answers false where the record
// failed, which leaves the row attempting under the pass's owner token: the pass must then leave
// its claim to lapse (lapse) rather than release or decide the event and forget that token.
func (p *pass) recordAnswer(ctx context.Context, id int64, status int) bool {
	recording, cancel := context.WithTimeout(context.WithoutCancel(ctx), recordTimeout)
	defer cancel()
	written, err := RecordAnswer(recording, p.w.DB, p.ev.Repo, id, p.token, status, p.clock.Now())
	switch {
	case err != nil:
		p.log.Error("dispatch: merge group cancel: record the answer to a force-cancel; its row stays attempting until a pass taking the event over marks it unknown",
			"run_id", id, "status", status, "error", err)
		return false
	case !written:
		p.log.Warn("dispatch: merge group cancel: another pass attempted the run since; its row stands", "run_id", id, "status", status)
	}
	return true
}

// readToken and writeToken take the read token and the write token of the event's repository,
// minting one where the client caches none, and write its scope line (logScope).
func (p *pass) readToken(ctx context.Context) error {
	return p.takeToken(ctx, "actions: read, contents: read", p.w.GitHub.ReadToken)
}

func (p *pass) writeToken(ctx context.Context) error {
	return p.takeToken(ctx, "actions: write", p.w.GitHub.WriteToken)
}

func (p *pass) takeToken(ctx context.Context, permissions string, take func(context.Context, string, string) (time.Time, error)) error {
	attemptCtx, cancel, err := p.request(ctx, "token")
	if err != nil {
		return err
	}
	expires, err := take(attemptCtx, p.owner, p.name)
	cancel()
	if err != nil {
		if ended := p.ended(); ended != nil {
			return ended
		}
		return fmt.Errorf("take the %s token of %s: %w", permissions, p.ev.Repo, err)
	}
	p.w.logScope(p.log, p.ev.Repo, permissions, expires)
	return nil
}

// failed is r once a read or a request failed with err: a pass whose process is stopping releases
// the event (shutdown), whatever err is; a pass that lost its claim stops; a rate limit delays the
// event until it ends, unless it ends past the event's deadline; anything else, the event's
// deadline among them, hands the event to CI's own act, never deciding on what was read so far.
func (p *pass) failed(err error, r result) result {
	limited, isLimit := githubapp.AsRateLimit(err)
	switch {
	case p.stopping():
		return p.shutdown(err, r)
	case errors.Is(err, errStopped):
		r.disposition = dispositionLost
	case isLimit:
		until := p.clock.Now().Add(limited.Wait)
		if until.After(p.deadline) {
			p.log.Warn("dispatch: merge group cancel: a GitHub rate limit holds the cancel's requests past the event's deadline; the event is handed to CI's own act",
				"scope", limited.Scope, "wait", limited.Wait, "deadline", p.deadline, "error", err)
			r.disposition, r.outcome, r.why = dispositionDecide, OutcomeHandedOff, "a GitHub rate limit holds the cancel's requests past the event's deadline"
			return r
		}
		r.disposition, r.next, r.why = dispositionWait, until, "a GitHub rate limit holds the cancel's requests"
	default:
		p.log.Warn("dispatch: merge group cancel: the event could not be decided on complete reads; it is handed to CI's own act", "error", err)
		r.disposition, r.outcome, r.why = dispositionDecide, OutcomeHandedOff, err.Error()
	}
	return r
}

// storeFailed is r once a store statement failed: the event is looked at again storeRetry on,
// still held for this worker, or at once by another process where this one is stopping
// (shutdown).
func (p *pass) storeFailed(err error, r result) result {
	if p.stopping() {
		return p.shutdown(err, r)
	}
	p.log.Error("dispatch: merge group cancel: a store statement failed; the event is looked at again", "error", err)
	r.disposition, r.next, r.why = dispositionWait, p.clock.Now().Add(storeRetry), "a store statement failed"
	return r
}

// shutdown is r once err ended the pass while its process is stopping: nothing read so far decides
// the event. finish persists the snapshots r holds and releases the event (dispositionRelease),
// due at once, and Release's notification wakes another process to resume it.
func (p *pass) shutdown(err error, r result) result {
	p.log.Info("dispatch: merge group cancel: the process is stopping; the event is released, due at once, for another process to resume", "error", err)
	r.disposition, r.next, r.why = dispositionRelease, p.clock.Now(), "the process is stopping; another process resumes the event"
	return r
}

// lapse is r once the pass cannot settle a force-cancel row left attempting, for the reason why
// (dispositionLapse): the pass makes no further request, and finish leaves its claim to lapse.
func (p *pass) lapse(r result, why string) result {
	r.disposition, r.why = dispositionLapse, why
	return r
}

// logDecision writes one decision line for each run the decision judged: the cancels in their act
// order, then the runs kept.
func (p *pass) logDecision(decision mergegroupcancel.Decision) {
	for _, judged := range []struct {
		verdict  string
		verdicts []mergegroupcancel.Verdict
	}{{"cancel", decision.Cancels}, {"keep", decision.Kept}} {
		verdict := judged.verdict
		for _, v := range judged.verdicts {
			event := v.Run.Event
			if event == "" {
				event = "merge_group"
			}
			p.log.Info("dispatch: merge group cancel decision", "run_id", v.Run.ID, "run_event", event,
				"run_head_branch", v.Run.HeadBranch, "run_head_sha", v.Run.HeadSha, "run_status", v.Run.Status,
				"run_created_at", v.Run.CreatedAt, "verdict", verdict, "why", v.Reason, "unknown", decision.Unknown)
		}
	}
}

func errText(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}
