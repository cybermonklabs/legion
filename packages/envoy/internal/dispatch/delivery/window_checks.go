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
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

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
func reduceWindowChecks(held *cistore.Summary, in cistore.Summary) cistore.Summary {
	if held == nil {
		return windowView(in.CheckRuns, mergeWindowAppRuns(nil, windowAppRuns(in), true), in.Generation, in.Snapshot, in.Failed.Checks, in.Cancelled.Checks,
			mergeWindowStatuses(nil, in.Statuses, false))
	}
	known := windowCheckRuns(*held)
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
	appRuns := windowViewAppRuns(held.CheckRuns, mergeWindowAppRuns(windowAppRuns(*held), windowAppRuns(in), false))
	statusNews := windowStatusNews(held.Statuses, in.Statuses)
	if !statusNews && slices.Equal(appRuns, held.CheckRunsByApp) {
		return *held
	}
	view := *held
	if statusNews {
		view.Statuses = mergeWindowStatuses(held.Statuses, in.Statuses, true)
	}
	view.CheckRunsByApp = appRuns
	return view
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

// windowStatuses is each commit status of the reduced view s, its context and its state, in
// context order, as mergeWindowStatuses keeps a view's statuses, and nil where s holds none:
// windowCheckResults merges a status's result with the check runs' of the same name, so a reader
// of check runs alone (the merge bot's gate) reads their contexts to tell a name a status shares,
// and R12's running holder reads each status's own state (mergewindow.RunningRequiredChecks).
func windowStatuses(s cistore.Summary) []mergewindow.CommitStatus {
	if len(s.Statuses) == 0 {
		return nil
	}
	statuses := make([]mergewindow.CommitStatus, len(s.Statuses))
	for index, status := range s.Statuses {
		statuses[index] = mergewindow.CommitStatus{Context: status.Context, State: status.State}
	}
	return statuses
}

// windowPullRequestCheckRuns is each run by App of the reduced view s (windowAppRuns) as the
// window's readiness reads one (mergewindow.CheckRun), in the order of name and then App: its App
// (cistore.CheckRunRef.AppID, 0 for none), its conclusion, whether that conclusion failed or
// was cancelled (cievidence.Conclusion.Class), read from the run itself and not from the group of
// its name, which the newest run of the name decides whatever App posted it, and whether it is
// queued or in progress (Running), by the status the settlement carries for a run that has not
// completed (cistore.CheckRunRef.Status). A run that completed with no conclusion, and one whose
// settlement carries no status, as a listener of the release before settles every run, is not
// Running: it shows no CI that still runs. A required check that the rules pin to an App is judged
// by its App's run alone, which the four lists of windowCheckResults, merging every producer of a
// name, cannot tell. nil where s holds no run.
func windowPullRequestCheckRuns(s cistore.Summary) []mergewindow.CheckRun {
	refs := windowAppRuns(s)
	if len(refs) == 0 {
		return nil
	}
	runs := make([]mergewindow.CheckRun, len(refs))
	for k, ref := range refs {
		class := cievidence.Conclusion(ref.Conclusion).Class()
		runs[k] = mergewindow.CheckRun{Name: ref.Name, Conclusion: ref.Conclusion, App: int64(ref.AppID),
			Failed: class == cievidence.ClassFail || class == cievidence.ClassCancelled, Running: ref.Status == "queued" || ref.Status == "in_progress"}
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
// kept, in the order of name and then App. At the same id the newer view's copy stands: incoming's
// where incomingNewer says incoming is the newer view, held's otherwise. A run one report names
// with no App (AppID 0) and another with its App is one run: each copy of it is taken as its App's,
// so it is kept once, under its App, by the newer view's copy, also where that copy names no App.
func mergeWindowAppRuns(held, incoming []cistore.CheckRunRef, incomingNewer bool) []cistore.CheckRunRef {
	type run struct {
		name string
		id   uint64
	}
	apps := make(map[run]uint64, len(held)+len(incoming))
	for _, ref := range slices.Concat(held, incoming) {
		if ref.AppID != 0 {
			apps[run{ref.Name, ref.ID}] = ref.AppID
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
	runs := make(map[key]cistore.CheckRunRef, len(held)+len(incoming))
	for _, ref := range held {
		k, ref := keyOf(ref)
		if kept, found := runs[k]; !found || ref.ID > kept.ID {
			runs[k] = ref
		}
	}
	for _, ref := range incoming {
		k, ref := keyOf(ref)
		if kept, found := runs[k]; !found || ref.ID > kept.ID || ref.ID == kept.ID && incomingNewer {
			runs[k] = ref
		}
	}
	if len(runs) == 0 {
		return nil
	}
	merged := slices.Collect(maps.Values(runs))
	slices.SortFunc(merged, func(a, b cistore.CheckRunRef) int {
		return cmp.Or(strings.Compare(a.Name, b.Name), cmp.Compare(a.AppID, b.AppID))
	})
	return merged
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
func applyWindowChecks(held cistore.Summary, known map[string]windowRun, in cistore.Summary) cistore.Summary {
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
	return windowView(refs, mergeWindowAppRuns(windowAppRuns(held), windowAppRuns(in), true), in.Generation, in.Snapshot,
		decided(kept(in.Failed.Checks, held.Failed.Checks), windowRunFailed),
		decided(kept(in.Cancelled.Checks, held.Cancelled.Checks), windowRunCancelled),
		mergeWindowStatuses(held.Statuses, in.Statuses, false))
}

// windowView is a reduced view: runs sorted by name, each group sorted and each name once, and
// appRuns, its runs by App in the order of name and then App, kept where they are more than runs
// (windowViewAppRuns).
func windowView(runs, appRuns []cistore.CheckRunRef, generation uint64, snapshot string, failed, cancelled []string, statuses []cistore.StatusRef) cistore.Summary {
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
	return cistore.Summary{Kind: "checks", CheckRuns: runs, CheckRunsByApp: windowViewAppRuns(runs, appRuns), Generation: generation, Snapshot: snapshot,
		Failed: set(failed), Cancelled: set(cancelled), Statuses: statuses}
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

// windowCheckRulesOf is repo's required checks and the Apps its rules take each from alone: those
// ctx carries, where a reconcile's read of repo has just read them (withWindowCheckRules), and
// else those repo's last complete read recorded (merge_window_repositories), read in tx; known is
// false where neither holds them.
func windowCheckRulesOf(ctx context.Context, tx pgx.Tx, repo string) (required []string, apps map[string][]int64, known bool, err error) {
	if rules, read := ctx.Value(windowCheckRulesKey{}).(windowCheckRules); read && strings.EqualFold(rules.repo, repo) {
		return rules.required, rules.apps, true, nil
	}
	err = tx.QueryRow(ctx, `select required_checks, coalesce(required_check_apps, '{}'::jsonb) from merge_window_repositories where repo = $1`, repo).Scan(&required, &apps)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil, false, nil
	}
	if err != nil {
		return nil, nil, false, fmt.Errorf("read the required checks of %s: %w", repo, err)
	}
	return required, apps, true, nil
}

// windowCheckRules is repo's required checks and the Apps its rules take each from alone, as a
// reconcile's read of its default branch's rules found them.
type windowCheckRules struct {
	repo     string
	required []string
	apps     map[string][]int64
}

type windowCheckRulesKey struct{}

// withWindowCheckRules is ctx carrying rules a reconcile's read of rules.repo has just read: the
// read records them in merge_window_repositories only once every step of it has succeeded, so its
// reads of that repository's checks judge a head's first required-check start by them.
func withWindowCheckRules(ctx context.Context, rules windowCheckRules) context.Context {
	return context.WithValue(ctx, windowCheckRulesKey{}, rules)
}

// recordWindowObservation reduces one observation of a head's checks into the head's row under
// the row's lock, and answers whether the row changed. now is Dispatch's own time of the read.
//
// Each check fact of the raw observation, before reduction (a run of a name by an App, a commit
// status, a queued or in-progress run by an App), keeps the earliest read of it in the row
// (check_first_reads), so a read whose transaction commits after a later read's keeps its own
// time. The head's first required-check start (required_check_started_at), once the repository's
// rules are known, is the earliest read that counts by the rules in force at the read that writes
// it (mergewindow.RequiredCheckStartedAt): where the row holds none, every first read the row
// holds, also those made before the rules were known; where it holds one, this read alone. The
// stored start only ever moves earlier (least), never to a later read and never by a change of the
// rules (spec R12, "The limit").
func recordWindowObservation(ctx context.Context, pool *store.Pool, repo string, number int, head string, in cistore.Summary, now time.Time, then func(pgx.Tx) error) (bool, error) {
	if head == "" {
		return false, errors.New("window checks observation names no head")
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer rollbackOnItsOwnContext(ctx, tx)
	required, apps, rulesKnown, err := windowCheckRulesOf(ctx, tx, repo)
	if err != nil {
		return false, err
	}
	thisRead := mergewindow.CheckReads{}.Add(windowPullRequestCheckRuns(in), windowStatuses(in), now)
	first := reduceWindowChecks(nil, in)
	encoded, err := json.Marshal(first)
	if err != nil {
		return false, err
	}
	reads, err := json.Marshal(thisRead)
	if err != nil {
		return false, err
	}
	var start *time.Time
	if at, started := mergewindow.RequiredCheckStartedAt(thisRead, required, apps); rulesKnown && started {
		start = &at
	}
	tag, err := tx.Exec(ctx, `
		insert into pull_request_window_checks (repo, number, head_sha, settlement, failed_checks, check_first_reads, required_check_started_at)
		values ($1, $2, $3, $4, $5, $6, $7)
		on conflict (repo, number, head_sha) do nothing`, repo, number, head, encoded, first.FailedChecks(), reads, start)
	if err != nil {
		return false, err
	}
	if tag.RowsAffected() == 1 {
		return true, commitWindowObservation(ctx, tx, then)
	}
	var raw, heldReadsRaw []byte
	var unread bool
	var heldStart *time.Time
	if err := tx.QueryRow(ctx, `
		select settlement, unread, coalesce(check_first_reads, '{}'::jsonb), required_check_started_at from pull_request_window_checks
		where repo = $1 and number = $2 and head_sha = $3 for update`, repo, number, head).Scan(&raw, &unread, &heldReadsRaw, &heldStart); err != nil {
		return false, err
	}
	var held cistore.Summary
	if err := json.Unmarshal(raw, &held); err != nil {
		return false, fmt.Errorf("decode the window checks of %s#%d at %s: %w", repo, number, head, err)
	}
	var heldReads mergewindow.CheckReads
	if err := json.Unmarshal(heldReadsRaw, &heldReads); err != nil {
		return false, fmt.Errorf("decode the first check reads of %s#%d at %s: %w", repo, number, head, err)
	}
	view := reduceWindowChecks(&held, in)
	before, err := json.Marshal(heldReads)
	if err != nil {
		return false, err
	}
	merged := heldReads.Merge(thisRead)
	if reads, err = json.Marshal(merged); err != nil {
		return false, err
	}
	if heldStart == nil {
		start = nil
		if at, started := mergewindow.RequiredCheckStartedAt(merged, required, apps); rulesKnown && started {
			start = &at
		}
	}
	moves := start != nil && (heldStart == nil || start.Before(*heldStart))
	if !unread && !moves && string(before) == string(reads) && windowViewsEqual(held, view) {
		return false, commitWindowObservation(ctx, tx, then)
	}
	if encoded, err = json.Marshal(view); err != nil {
		return false, err
	}
	if _, err := tx.Exec(ctx, `
		update pull_request_window_checks set settlement = $4, failed_checks = $5, unread = false, updated_at = now(), check_first_reads = $6,
			required_check_started_at = least(required_check_started_at, $7::timestamptz)
		where repo = $1 and number = $2 and head_sha = $3`, repo, number, head, encoded, view.FailedChecks(), reads, start); err != nil {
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
func windowViewsEqual(a, b cistore.Summary) bool {
	left, errA := json.Marshal(a)
	right, errB := json.Marshal(b)
	return errA == nil && errB == nil && string(left) == string(right)
}
