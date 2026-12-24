package delivery

// The merge window's checks of a head: one fact per pull request head, reduced from every
// observation of that head's checks, a checks settlement the intake records (recordWindowChecks)
// and a read of the listener's CI record the reconcile makes (WindowReconcile.readChecks). Both
// are the same kind of observation, a settlement and the record it is rendered from
// (cistore.SummaryOf), and both reduce by the one rule here, so the two cannot disagree. The rule
// is the order packages/contracts/README.md gives a settlement's consumers, as the Legion daemon's
// reference implementation applies it (packages/daemon/internal/classify: CompareAttemptSets,
// ClassifySettlement, EffectiveOutcome, concludedBy and mergedStatuses), and
// skills/envoy/references/check-settlement.md describes.

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/checknames"
	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// windowChecksView is the stored reduction of a head's checks. Raw verification copies
// stay beside the projected settlement so the next fold can compare them by record.
type windowChecksView struct {
	cistore.Summary
	VerificationRecords []cistore.VerificationResult `json:"verification_records,omitempty"`
}

// windowRunClass is what a check's newest run came to, as the settlement that reported it
// grouped it: failed, cancelled, or neither (passed, skipped, or still running in a record that
// has not settled, none of which fails the head).
type windowRunClass int

const (
	windowRunNeither windowRunClass = iota
	windowRunFailed
	windowRunCancelled
)

// windowRun is one check's newest run: the run GitHub reported and what it came to.
type windowRun struct {
	ref   cistore.CheckRunRef
	class windowRunClass
}

// windowCheckRuns is s's check runs by name, each with what s's groups say it came to. A name in both
// the failed and the cancelled group, which no listener writes, is failed, as the daemon reads it.
func windowCheckRuns(s cistore.Summary) map[string]windowRun {
	runs := make(map[string]windowRun, len(s.CheckRuns))
	for _, ref := range s.CheckRuns {
		class := windowRunNeither
		switch {
		case slices.Contains(s.Failed.Checks, ref.Name):
			class = windowRunFailed
		case slices.Contains(s.Cancelled.Checks, ref.Name):
			class = windowRunCancelled
		}
		runs[ref.Name] = windowRun{ref: ref, class: class}
	}
	return runs
}

// reduceWindowChecks is the view of a head's checks once the observation in is applied to held,
// the view kept so far (nil before the first). An observation can be an incomplete view of the
// head: a webhook the listener missed, or a record its bucket's TTL removed and the reconcile
// wrote again.
//
//   - Its check runs are compared with the held ones by the names it reports alone: a higher run id
//     of some name and a lower one of none makes it newer, a lower one of some and a higher one of
//     none older, both together a mixed view, applied with each name decided by its newest run.
//     At the same runs, a higher generation is newer and a lower one older; the same generation
//     and snapshot is the same observation again, and the same generation with another snapshot a
//     conflict, which only a recreated record makes, and which changes nothing.
//   - Applied, it decides every name it reports, and a failed or cancelled check it leaves out
//     stays as held; the newest run of each name, over every observation applied, then decides
//     whether that name failed, whatever an older run of it came to.
//   - Its commit statuses are ordered apart, by each context's created_at, since a status has no
//     run id and a recreated record numbers its generations afresh: an observation that is
//     otherwise older still applies a status created after the held one of its context, and
//     changes nothing else.
//   - Its runs by App, the newest run of each check name by each App (windowAppRuns), are kept
//     apart too, the highest id of each name and App over every observation, since a base
//     branch's rules take a required check from its App's run alone: an observation that is
//     otherwise older still applies a run of a name and App the view holds none of, or one of a
//     higher id, and at the same id the newer observation's copy stands.
func reduceWindowChecks(held *windowChecksView, in cistore.Summary) windowChecksView {
	if held == nil {
		appRuns, updates, alternates := mergeWindowAppRuns(windowChecksView{}, in, true)
		view := windowView(in.CheckRuns, appRuns, in.Generation, in.Snapshot, in.Failed.Checks, in.Cancelled.Checks,
			mergeWindowStatuses(nil, in.Statuses, false))
		view.VerificationUpdates = updates
		view.VerificationRecords = alternates
		return view
	}
	known := windowCheckRuns(held.Summary)
	var higher, lower bool
	for _, ref := range in.CheckRuns {
		run, found := known[ref.Name]
		switch {
		case !found || ref.ID > run.ref.ID:
			higher = true
		case ref.ID < run.ref.ID:
			lower = true
		}
	}
	if higher || (!lower && in.Generation > held.Generation) {
		return applyWindowChecks(*held, known, in)
	}
	appRuns, updates, alternates := mergeWindowAppRuns(*held, in, false)
	appRuns = windowViewAppRuns(held.CheckRuns, appRuns)
	statusNews := windowStatusNews(held.Statuses, in.Statuses)
	if !statusNews && slices.Equal(appRuns, held.CheckRunsByApp) && maps.Equal(updates, held.VerificationUpdates) &&
		slices.Equal(alternates, held.VerificationRecords) {
		return *held
	}
	view := *held
	if statusNews {
		view.Statuses = mergeWindowStatuses(held.Statuses, in.Statuses, true)
	}
	view.CheckRunsByApp = appRuns
	view.VerificationUpdates = updates
	view.VerificationRecords = alternates
	return view
}

// refreshWindowVerificationGroup changes the presentation of the same marked run after
// a direct CI record read. The App setting is not part of the snapshot or generation.
func refreshWindowVerificationGroup(view *cistore.Summary, in cistore.Summary) {
	const name = checknames.DispatchVerificationCheck
	i := slices.IndexFunc(in.CheckRuns, func(run cistore.CheckRunRef) bool { return run.Name == name })
	if i < 0 || !slices.Contains(view.CheckRuns, in.CheckRuns[i]) {
		return
	}
	view.Failed = withWindowCheck(view.Failed, name, slices.Contains(in.Failed.Checks, name))
	view.Cancelled = withWindowCheck(view.Cancelled, name, slices.Contains(in.Cancelled.Checks, name))
}

func withWindowCheck(group cistore.StatusGroup, name string, include bool) cistore.StatusGroup {
	i, found := slices.BinarySearch(group.Checks, name)
	if include == found {
		return group
	}
	count := len(group.Checks) - 1
	if include {
		count = len(group.Checks) + 1
	}
	checks := make([]string, 0, count)
	checks = append(checks, group.Checks[:i]...)
	if include {
		checks = append(checks, name)
	} else {
		i++
	}
	checks = append(checks, group.Checks[i:]...)
	return cistore.StatusGroup{Count: count, Checks: checks}
}

// Filter before reduction so a run from an unlisted App cannot set the run-ID fence.
func filterForeignWindowVerification(view *cistore.Summary, apps []string) {
	if len(apps) == 0 {
		return
	}
	const name = checknames.DispatchVerificationCheck
	foreign := func(run cistore.CheckRunRef) bool {
		return windowForeignVerification(run, apps)
	}
	if slices.ContainsFunc(view.CheckRuns, foreign) {
		view.CheckRuns = slices.DeleteFunc(slices.Clone(view.CheckRuns), foreign)
		view.Failed = withWindowCheck(view.Failed, name, false)
		view.Cancelled = withWindowCheck(view.Cancelled, name, false)
	}
	if slices.ContainsFunc(view.CheckRunsByApp, foreign) {
		view.CheckRunsByApp = slices.DeleteFunc(slices.Clone(view.CheckRunsByApp), foreign)
	}
}

func windowForeignVerification(run cistore.CheckRunRef, apps []string) bool {
	return run.Name == checknames.DispatchVerificationCheck && !slices.Contains(apps, strconv.FormatUint(run.AppID, 10))
}

func (view *windowChecksView) filterForeignVerification(apps []string) {
	if len(apps) == 0 {
		return
	}
	filterForeignWindowVerification(&view.Summary, apps)
	foreignRecord := func(record cistore.VerificationResult) bool {
		return windowForeignVerification(record.Run, apps)
	}
	if slices.ContainsFunc(view.VerificationRecords, foreignRecord) {
		view.VerificationRecords = slices.DeleteFunc(slices.Clone(view.VerificationRecords), foreignRecord)
	}
}

// windowCheckResults is what the reduced view s says of each check name, as the merge window's
// readiness reads them (mergewindow.PullRequest). failed holds each failed or cancelled check,
// each run of a name by another App than its newest run's that failed or was cancelled by its own
// conclusion, which no group names, and each failed status (cistore.Summary.FailedChecks). passed
// holds each name whose every check run, the newest run of the name by each App (windowAppRuns),
// and every commit status passed: a run whose conclusion is a pass or no result by the one table
// of conclusion classes (cievidence.Conclusion.Class), success, neutral or skipped, and a status
// in state success. running holds each name with such a run whose conclusion has not completed
// (none, pending or waiting) or a status still pending. A name in failed is in neither of the
// others, whatever another run or status of it says. A concluded run that neither passed nor
// failed does not put its name in passed or running, and neither of those holds a name s holds no
// run or status of. strict holds each name whose every producer concluded success, independently
// of the failed-list mask. Neutral and skipped runs can pass the window but never count as strict
// success. Each list is sorted. So a check that no rule pins to an App counts from every producer
// of its name, each App's newest run and each status, and each must pass.
func windowCheckResults(s cistore.Summary) (failed, passed, running, strict []string) {
	type result struct {
		produced, failed, notPassed, notStrict, running bool
	}
	results := make(map[string]result, len(s.CheckRuns)+len(s.Statuses)+len(s.Failed.Checks)+len(s.Cancelled.Checks))
	for _, name := range s.Failed.Checks {
		results[name] = result{failed: true}
	}
	for _, name := range s.Cancelled.Checks {
		results[name] = result{failed: true}
	}
	newest := make(map[string]uint64, len(s.CheckRuns))
	for _, run := range s.CheckRuns {
		newest[run.Name] = run.ID
	}
	for _, run := range windowAppRuns(s) {
		class := cievidence.Conclusion(run.Conclusion).Class()
		r := results[run.Name]
		r.produced = true
		if id, found := newest[run.Name]; !found || id != run.ID {
			r.failed = r.failed || class == cievidence.ClassFail || class == cievidence.ClassCancelled
		}
		r.notPassed = r.notPassed || !(class == cievidence.ClassPass || class == cievidence.ClassNoResult)
		r.notStrict = r.notStrict || class != cievidence.ClassPass
		r.running = r.running || class == cievidence.ClassNotCompleted
		results[run.Name] = r
	}
	for _, status := range s.Statuses {
		r := results[status.Context]
		r.produced = true
		r.failed = r.failed || status.State == "failure" || status.State == "error"
		r.notPassed = r.notPassed || status.State != "success"
		r.notStrict = r.notStrict || status.State != "success"
		r.running = r.running || status.State == "pending"
		results[status.Context] = r
	}
	failed = []string{}
	for _, name := range slices.Sorted(maps.Keys(results)) {
		r := results[name]
		switch {
		case r.failed:
			failed = append(failed, name)
		case r.running:
			running = append(running, name)
		case !r.notPassed:
			passed = append(passed, name)
		}
		if r.produced && !r.notStrict {
			strict = append(strict, name)
		}
	}
	return failed, passed, running, strict
}

// windowStatusContexts is the context of each commit status of the reduced view s, sorted, each
// once, as mergeWindowStatuses keeps a view's statuses, and nil where s holds none:
// windowCheckResults merges a status's result with the check runs' of the same name, so a reader
// of check runs alone (the merge bot's gate) reads these to tell a name a status shares.
func windowStatusContexts(s cistore.Summary) []string {
	if len(s.Statuses) == 0 {
		return nil
	}
	contexts := make([]string, len(s.Statuses))
	for index, status := range s.Statuses {
		contexts[index] = status.Context
	}
	return contexts
}

// windowPullRequestCheckRuns is each run by App of the reduced view s (windowAppRuns) as the
// window's readiness reads one (mergewindow.CheckRun), in the order of name and then App: its App
// (cistore.CheckRunRef.AppID, 0 for none), its conclusion, and whether that conclusion failed or
// was cancelled (cievidence.Conclusion.Class), read from the run itself and not from the group of
// its name, which the newest run of the name decides whatever App posted it. A required check that
// the rules pin to an App is judged by its App's run alone, which the four lists of
// windowCheckResults, merging every producer of a name, cannot tell. nil where s holds no run.
func windowPullRequestCheckRuns(s cistore.Summary) []mergewindow.CheckRun {
	refs := windowAppRuns(s)
	if len(refs) == 0 {
		return nil
	}
	runs := make([]mergewindow.CheckRun, len(refs))
	for k, ref := range refs {
		conclusion := ref.Conclusion
		if ref.Name == checknames.DispatchVerificationCheck {
			conclusion = s.VerificationUpdates[ref.ID].PinnedConclusion(conclusion)
		}
		class := cievidence.Conclusion(conclusion).Class()
		runs[k] = mergewindow.CheckRun{Name: ref.Name, Conclusion: conclusion, App: int64(ref.AppID),
			Failed: class == cievidence.ClassFail || class == cievidence.ClassCancelled}
	}
	return runs
}

// windowAppRuns is the newest run of each check name by each App that s, an observation or a
// reduced view, names: its check_runs_by_app, and where it names none, its check_runs, which then
// name them, as on a head where every name has runs of one App, which the listener settles without
// the field (cistore.Summary.CheckRunsByApp), and on every head a listener of the release before
// settles, whose record keeps one run per name.
func windowAppRuns(s cistore.Summary) []cistore.CheckRunRef {
	if len(s.CheckRunsByApp) > 0 {
		return s.CheckRunsByApp
	}
	return s.CheckRuns
}

// mergeWindowAppRuns is held's runs by App with incoming's, the highest id of each name and App
// kept, in the order of name and then App. At the same ID a marked verification result uses
// its own observation order. Generations fence results from the same physical CI record only.
// Other results use the aggregate order. A run named with no App and also with an App is one run.
func mergeWindowAppRuns(held windowChecksView, incoming cistore.Summary, incomingNewer bool) ([]cistore.CheckRunRef, map[uint64]cistore.VerificationUpdate, []cistore.VerificationResult) {
	heldRuns, incomingRuns := windowAppRuns(held.Summary), windowAppRuns(incoming)
	type run struct {
		name string
		id   uint64
	}
	apps := make(map[run]uint64, len(heldRuns)+len(incomingRuns))
	for _, refs := range [][]cistore.CheckRunRef{heldRuns, incomingRuns} {
		for _, ref := range refs {
			if ref.AppID != 0 {
				apps[run{ref.Name, ref.ID}] = ref.AppID
			}
		}
	}
	type key struct {
		name string
		app  uint64
	}
	keyOf := func(ref cistore.CheckRunRef) (key, cistore.CheckRunRef) {
		if ref.AppID == 0 {
			ref.AppID = apps[run{ref.Name, ref.ID}]
		}
		return key{ref.Name, ref.AppID}, ref
	}
	runs := make(map[key]cistore.CheckRunRef, len(heldRuns)+len(incomingRuns))
	type source struct {
		run  uint64
		repo string
	}
	var records map[source]cistore.VerificationResult
	keepRecord := func(ref cistore.CheckRunRef, order cistore.VerificationUpdate) {
		if ref.Name != checknames.DispatchVerificationCheck || order.Repo == "" {
			return
		}
		if records == nil {
			records = make(map[source]cistore.VerificationResult)
		}
		k := source{ref.ID, order.Repo}
		prior, found := records[k]
		if !found || order.CompareInRecord(prior.Order, ref.Conclusion, prior.Run.Conclusion) > 0 {
			records[k] = cistore.VerificationResult{Run: ref, Order: order}
		}
	}
	for _, alt := range held.VerificationRecords {
		_, ref := keyOf(alt.Run)
		keepRecord(ref, alt.Order)
	}
	for _, ref := range heldRuns {
		k, ref := keyOf(ref)
		if kept, found := runs[k]; !found || ref.ID > kept.ID {
			runs[k] = ref
		}
		if len(held.VerificationRecords) == 0 {
			keepRecord(ref, held.VerificationUpdates[ref.ID])
		}
	}
	for _, ref := range incomingRuns {
		k, ref := keyOf(ref)
		if kept, found := runs[k]; !found || ref.ID > kept.ID || ref.ID == kept.ID && incomingNewer {
			runs[k] = ref
		}
		keepRecord(ref, incoming.VerificationUpdates[ref.ID])
	}
	if len(runs) == 0 {
		return nil, nil, nil
	}
	var winners map[uint64]cistore.VerificationResult
	var dated map[uint64]bool
	for _, result := range records {
		k, ref := keyOf(result.Run)
		if runs[k].ID != ref.ID {
			continue
		}
		if result.Order.Dated() {
			if dated == nil {
				dated = make(map[uint64]bool)
			}
			dated[ref.ID] = true
		}
		if winners == nil {
			winners = make(map[uint64]cistore.VerificationResult)
		}
		prior, found := winners[ref.ID]
		if !found || cmp.Or(result.Order.Compare(prior.Order, ref.Conclusion, prior.Run.Conclusion),
			strings.Compare(result.Order.Repo, prior.Order.Repo)) > 0 {
			winners[ref.ID] = result
			runs[k] = ref
		}
	}
	var updates map[uint64]cistore.VerificationUpdate
	if len(winners) > 0 {
		updates = make(map[uint64]cistore.VerificationUpdate, len(winners))
		for id, winner := range winners {
			updates[id] = winner.Order
			k, ref := keyOf(winner.Run)
			ref.Conclusion = winner.Order.ReadConclusion(ref.Conclusion, dated[id])
			runs[k] = ref
		}
	}
	var alternates []cistore.VerificationResult
	for _, result := range records {
		if _, ok := winners[result.Run.ID]; ok {
			alternates = append(alternates, result)
		}
	}
	slices.SortFunc(alternates, func(a, b cistore.VerificationResult) int {
		return cmp.Or(cmp.Compare(a.Run.ID, b.Run.ID), strings.Compare(a.Order.Repo, b.Order.Repo))
	})
	merged := make([]cistore.CheckRunRef, 0, len(runs))
	for _, run := range runs {
		merged = append(merged, run)
	}
	slices.SortFunc(merged, func(a, b cistore.CheckRunRef) int {
		return cmp.Or(strings.Compare(a.Name, b.Name), cmp.Compare(a.AppID, b.AppID))
	})
	return merged, updates, alternates
}

// windowViewAppRuns is appRuns, a view's runs by App in the order of name and then App, as the
// view keeps them beside runs, its newest run of each name in name order. A run named by no App
// (AppID 0) is kept only where it is its name's newest run: any other may be an App's older run
// the window saw named both ways, which no other entry still names once that App's newer run took
// its place, and it counts for no App. nil where they are runs alone, so the view of a head whose
// every name has runs of one App is stored in the bytes of the release before, which ignores the
// field and drops it at its next write of the view.
func windowViewAppRuns(runs, appRuns []cistore.CheckRunRef) []cistore.CheckRunRef {
	appRuns = slices.DeleteFunc(slices.Clone(appRuns), func(ref cistore.CheckRunRef) bool {
		return ref.AppID == 0 && !slices.Contains(runs, ref)
	})
	if slices.Equal(runs, appRuns) || len(appRuns) == 0 {
		return nil
	}
	return appRuns
}

// applyWindowChecks is held once in, a newer or mixed observation, is applied whole.
func applyWindowChecks(held windowChecksView, known map[string]windowRun, in cistore.Summary) windowChecksView {
	// The fence: each name's run of highest id over both, an equal id the newer report of it.
	fence := known
	for name, run := range windowCheckRuns(in) {
		if kept, found := fence[name]; !found || run.ref.ID >= kept.ref.ID {
			fence[name] = run
		}
	}
	// What the lists say, the held failures and cancellations of names in leaves out kept.
	reported := map[string]bool{}
	for _, ref := range in.CheckRuns {
		reported[ref.Name] = true
	}
	for _, name := range slices.Concat(in.Failed.Checks, in.Cancelled.Checks) {
		reported[name] = true
	}
	kept := func(incoming, stored []string) []string {
		names := slices.Clone(incoming)
		for _, name := range stored {
			if !reported[name] {
				names = append(names, name)
			}
		}
		return names
	}
	// Then the fence decides every name it holds a run of.
	decided := func(listed []string, class windowRunClass) []string {
		var names []string
		for _, name := range listed {
			if run, found := fence[name]; !found || run.class == class {
				names = append(names, name)
			}
		}
		for name, run := range fence {
			if run.class == class {
				names = append(names, name)
			}
		}
		return names
	}
	refs := make([]cistore.CheckRunRef, 0, len(fence))
	for _, run := range fence {
		refs = append(refs, run.ref)
	}
	appRuns, updates, alternates := mergeWindowAppRuns(held, in, true)
	view := windowView(refs, appRuns, in.Generation, in.Snapshot,
		decided(kept(in.Failed.Checks, held.Failed.Checks), windowRunFailed),
		decided(kept(in.Cancelled.Checks, held.Cancelled.Checks), windowRunCancelled),
		mergeWindowStatuses(held.Statuses, in.Statuses, false))
	view.VerificationUpdates = updates
	view.VerificationRecords = alternates
	return view
}

// windowView is a reduced view: runs sorted by name, each group sorted and each name once, and
// appRuns, its runs by App in the order of name and then App, kept where they are more than runs
// (windowViewAppRuns).
func windowView(runs, appRuns []cistore.CheckRunRef, generation uint64, snapshot string, failed, cancelled []string, statuses []cistore.StatusRef) windowChecksView {
	runs = slices.Clone(runs)
	slices.SortFunc(runs, func(a, b cistore.CheckRunRef) int {
		switch {
		case a.Name < b.Name:
			return -1
		case a.Name > b.Name:
			return 1
		}
		return 0
	})
	set := func(names []string) cistore.StatusGroup {
		names = slices.Compact(slices.Sorted(slices.Values(names)))
		if names == nil {
			names = []string{}
		}
		return cistore.StatusGroup{Count: len(names), Checks: names}
	}
	return windowChecksView{Summary: cistore.Summary{
		Kind: "checks", CheckRuns: runs, CheckRunsByApp: windowViewAppRuns(runs, appRuns), Generation: generation, Snapshot: snapshot,
		Failed: set(failed), Cancelled: set(cancelled), Statuses: statuses,
	}}
}

// windowStatusCreated is a status's created_at, the zero time for one that does not parse.
func windowStatusCreated(status cistore.StatusRef) time.Time {
	at, err := time.Parse(time.RFC3339Nano, status.CreatedAt)
	if err != nil {
		return time.Time{}
	}
	return at
}

// windowStatusNews is whether incoming names a status held lacks: one of a context held keeps
// none of, or one created after the held one of its context.
func windowStatusNews(held, incoming []cistore.StatusRef) bool {
	for _, status := range incoming {
		i := slices.IndexFunc(held, func(h cistore.StatusRef) bool { return h.Context == status.Context })
		if i < 0 || windowStatusCreated(status).After(windowStatusCreated(held[i])) {
			return true
		}
	}
	return false
}

// mergeWindowStatuses is held's statuses with incoming's, each context's later created_at kept, in
// context order. On an equal created_at the newer view's stands: incoming's, unless statusesOnly
// says incoming is the older view whose statuses alone apply.
func mergeWindowStatuses(held, incoming []cistore.StatusRef, statusesOnly bool) []cistore.StatusRef {
	byContext := make(map[string]cistore.StatusRef, len(held)+len(incoming))
	for _, status := range held {
		byContext[status.Context] = status
	}
	for _, status := range incoming {
		if kept, found := byContext[status.Context]; found {
			created, keptCreated := windowStatusCreated(status), windowStatusCreated(kept)
			if keptCreated.After(created) || (statusesOnly && keptCreated.Equal(created)) {
				continue
			}
		}
		byContext[status.Context] = status
	}
	if len(byContext) == 0 {
		return nil
	}
	statuses := make([]cistore.StatusRef, 0, len(byContext))
	for _, status := range byContext {
		statuses = append(statuses, status)
	}
	slices.SortFunc(statuses, func(a, b cistore.StatusRef) int {
		switch {
		case a.Context < b.Context:
			return -1
		case a.Context > b.Context:
			return 1
		}
		return 0
	})
	return statuses
}

// recordWindowObservation reduces one observation of a head's checks into the head's row, in one
// transaction under the row's lock, and clears the head's checks from unread: an observation was
// read. It answers whether the reduced view changed. A head with no row yet gets the observation
// reduced into nothing; one with a row, an earlier observation's or one another writer has just
// inserted, is locked, reduced into and written again. Where then is given, it runs in the same
// transaction after the checks row is written, before the commit (commitWindowObservation).
// The observation has already been filtered by the process's verification App list; apply
// that same list to the held row. A direct read may also regroup its stored marked run.
func recordWindowObservation(ctx context.Context, pool *store.Pool, repo string, number int, head string, in cistore.Summary, verificationApps []string, regroupVerification bool, then func(pgx.Tx) error) (bool, error) {
	if head == "" {
		return false, errors.New("window checks observation names no head")
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer rollbackOnItsOwnContext(ctx, tx)
	first := reduceWindowChecks(nil, in)
	encoded, err := json.Marshal(first)
	if err != nil {
		return false, err
	}
	tag, err := tx.Exec(ctx, `
		insert into pull_request_window_checks (repo, number, head_sha, settlement, failed_checks) values ($1, $2, $3, $4, $5)
		on conflict (repo, number, head_sha) do nothing`, repo, number, head, encoded, first.FailedChecks())
	if err != nil {
		return false, err
	}
	if tag.RowsAffected() == 1 {
		return true, commitWindowObservation(ctx, tx, then)
	}
	var raw []byte
	var unread bool
	if err := tx.QueryRow(ctx, `
		select settlement, unread from pull_request_window_checks
		where repo = $1 and number = $2 and head_sha = $3 for update`, repo, number, head).Scan(&raw, &unread); err != nil {
		return false, err
	}
	var held windowChecksView
	if err := json.Unmarshal(raw, &held); err != nil {
		return false, fmt.Errorf("decode the window checks of %s#%d at %s: %w", repo, number, head, err)
	}
	kept := held
	kept.filterForeignVerification(verificationApps)
	view := reduceWindowChecks(&kept, in)
	if regroupVerification && held.Generation == in.Generation && held.Snapshot == in.Snapshot {
		refreshWindowVerificationGroup(&view.Summary, in)
	}
	if !unread && windowViewsEqual(held, view) {
		return false, commitWindowObservation(ctx, tx, then)
	}
	if encoded, err = json.Marshal(view); err != nil {
		return false, err
	}
	if _, err := tx.Exec(ctx, `
		update pull_request_window_checks set settlement = $4, failed_checks = $5, unread = false, updated_at = now()
		where repo = $1 and number = $2 and head_sha = $3`, repo, number, head, encoded, view.FailedChecks()); err != nil {
		return false, err
	}
	return true, commitWindowObservation(ctx, tx, then)
}

// commitWindowObservation commits tx, an observation's transaction, which holds the head's
// checks row locked, after then, where one is given, runs in it under a savepoint, so a row then
// locks is locked after the checks row. A then that fails is rolled back alone: the observation is
// committed as without it, and then's error answered.
func commitWindowObservation(ctx context.Context, tx pgx.Tx, then func(pgx.Tx) error) error {
	if then == nil {
		return tx.Commit(ctx)
	}
	savepoint, err := tx.Begin(ctx)
	if err != nil {
		return err
	}
	if thenErr := then(savepoint); thenErr != nil {
		if err := savepoint.Rollback(ctx); err != nil {
			return errors.Join(thenErr, err)
		}
		return errors.Join(thenErr, tx.Commit(ctx))
	}
	if err := savepoint.Commit(ctx); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// windowViewsEqual is whether two reduced views are the same view.
func windowViewsEqual(a, b windowChecksView) bool {
	left, errA := json.Marshal(a)
	right, errB := json.Marshal(b)
	return errA == nil && errB == nil && string(left) == string(right)
}
