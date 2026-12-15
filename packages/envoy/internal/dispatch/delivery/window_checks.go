package delivery

// The merge window's checks of a head: one fact per pull request and head
// (pull_request_window_checks), a view of the head's checks that every observation of them is
// reduced into. Dispatch's one source of CI evidence is its copy of intake's record
// (ci_head_copy.go), so every observation is a view of that copy, read in the transaction that
// writes the row, after the statement that locks the row (recordWindowCopy): at the reconcile's
// read of a head (WindowReconcile.readChecks), and at whichever of a head's two arrivals comes
// second, the consumer's write of a settled revision of the head (CIRevisions.Apply) or a pull
// request's head row naming the head (UpsertPullRequestHead). The release before reduced the
// listener's checks settlements and CI records into the same rows, in the same JSON
// (windowChecks), so a row either release wrote decodes in the other. A view's groups are the
// listener's settlement's, and the reduction keeps the order packages/contracts/README.md gives a
// settlement's consumers, as the Legion daemon's reference implementation applies it
// (packages/daemon/internal/classify: CompareAttemptSets, ClassifySettlement, EffectiveOutcome,
// concludedBy and mergedStatuses), and skills/envoy/references/check-settlement.md describes: each
// name decided by its newest run, and each status by its context's created_at, save that a
// skipped run decides its name only where no other run of that name is there
// (RunRank.DecidesOver).

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/cievidence"
)

// windowChecks is a head's view of its checks as pull_request_window_checks.settlement stores it,
// in the JSON of the listener's checks settlement (the payload of pr.<n>.checks), field for field,
// which the release before stored in the same column: a row either release wrote decodes in the
// other, and testdata/window_checks_previous_release.json holds a row the release before wrote. A
// view this release reduces sets CheckRuns, Generation, Snapshot, Failed, Cancelled and Statuses,
// and leaves the other groups and FailingChecks empty, as the release before left them.
type windowChecks struct {
	Kind                 string               `json:"kind"`
	Repo                 string               `json:"repo"`
	Number               string               `json:"number"`
	SHA                  string               `json:"sha"`
	CheckRuns            []windowCheckRun     `json:"check_runs"`
	Generation           uint64               `json:"generation"`
	Snapshot             string               `json:"snapshot"`
	SupersededSettlement string               `json:"superseded_settlement,omitempty"`
	Failed               windowCheckGroup     `json:"failed"`
	Running              windowCheckGroup     `json:"running"`
	Passed               windowCheckGroup     `json:"passed"`
	Queued               windowCheckGroup     `json:"queued"`
	Cancelled            windowCheckGroup     `json:"cancelled"`
	Skipped              windowCheckGroup     `json:"skipped"`
	FailingChecks        []windowFailingCheck `json:"failing_checks"`
	Statuses             []windowStatus       `json:"statuses,omitempty"`
}

// windowCheckRun is the run that decides one check in a view (RunRank.DecidesOver): the check's
// name, the run's check-run id, and GitHub's conclusion of the run, "" for a run that has not
// concluded.
type windowCheckRun struct {
	Name       string `json:"name"`
	ID         uint64 `json:"id"`
	Conclusion string `json:"conclusion,omitempty"`
}

// rank is r's rank in the one order of a name's runs (RunRank.DecidesOver). A view holds no status
// of a run, only GitHub's conclusion, which GitHub gives a run once it completes, so a run whose
// conclusion is skipped is a skipped run, and one with no conclusion is not.
func (r windowCheckRun) rank() RunRank {
	return RunRank{ID: int64(r.ID), Skipped: cievidence.Conclusion(r.Conclusion) == cievidence.ConclusionSkipped}
}

// windowCheckGroup is one group of a view: its check names, sorted, and how many there are.
type windowCheckGroup struct {
	Count  int      `json:"count"`
	Checks []string `json:"checks"`
}

// windowFailingCheck is a failed check of a listener settlement and its URL, which a row of the
// release before can hold and no view of this release writes.
type windowFailingCheck struct {
	Name string `json:"name"`
	URL  string `json:"url"`
}

// windowStatus is one commit status of a view: its context, its state and GitHub's created_at, RFC
// 3339 text.
type windowStatus struct {
	Context   string `json:"context"`
	State     string `json:"state"`
	CreatedAt string `json:"created_at"`
}

// failedChecks names every check s puts in its failed or cancelled group, and every commit status
// in failure or error, sorted and each once: a check run and a status of one name are one name here.
func (s windowChecks) failedChecks() []string {
	names := append(append([]string{}, s.Failed.Checks...), s.Cancelled.Checks...)
	for _, status := range s.Statuses {
		if status.State == "failure" || status.State == "error" {
			names = append(names, status.Context)
		}
	}
	slices.Sort(names)
	return slices.Compact(names)
}

// windowRunClass is what the run that decides a check came to, as the group of a view that holds it
// says: failed, cancelled, or neither (passed, skipped, or still running, none of which fails the
// head).
type windowRunClass int

const (
	windowRunNeither windowRunClass = iota
	windowRunFailed
	windowRunCancelled
)

// windowRun is the run that decides one check, and what it came to.
type windowRun struct {
	ref   windowCheckRun
	class windowRunClass
}

// windowCheckRuns is s's check runs by name, each with what s's groups say it came to. A name in
// both the failed and the cancelled group, which no writer writes, is failed, as the daemon reads it.
func windowCheckRuns(s windowChecks) map[string]windowRun {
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

// RunRank is what the one order of one check name's runs at one head reads of a run
// (RunRank.DecidesOver): its check-run id, and whether it was skipped (RankOfRun).
type RunRank struct {
	ID      int64
	Skipped bool
}

// RankOfRun is the rank of the run of id in status with conclusion: skipped where it completed
// with the conclusion skipped (cievidence.ConclusionSkipped). A run that has not completed is not
// skipped.
func RankOfRun(id int64, status cievidence.RunStatus, conclusion cievidence.Conclusion) RunRank {
	return RunRank{ID: id, Skipped: status == cievidence.RunCompleted && conclusion == cievidence.ConclusionSkipped}
}

// DecidesOver is the one order of one check name's runs at one head: whether r decides the name
// over other. Every choice of the run that decides a name reads it: the results read's (api's
// newerCIRun), the window's view of the copy (windowChecksOfCopy) and its reduction into the row
// the window holds (reduceWindowCopy, applyWindowChecks). A run that was not skipped decides over
// a skipped one, and of two runs both skipped or both not, the run of the higher id decides, since
// GitHub keeps every attempt of a run and the newest decides. A skipped run proves nothing of the
// work its name names: a workflow run that does not run a job writes one under the job's name,
// which can come after a run of that name another workflow run concluded. So a skipped run decides
// a name only where no other run of that name is there. Neither of two ranks of one id decides
// over the other: they are two reports of one run, and each caller keeps the newer report.
func (r RunRank) DecidesOver(other RunRank) bool {
	switch {
	case r.ID == other.ID:
		return false
	case r.Skipped != other.Skipped:
		return other.Skipped
	}
	return r.ID > other.ID
}

// windowChecksOfCopy is the view of copied, a head as Dispatch's copy holds it: the run of each
// name that decides it (RunRank.DecidesOver), whichever App made it, in the group the listener's
// settlement put such a run in (windowRunOfCopy), and the status of each context the copy holds,
// in any state, pending included, with GitHub's created_at. Its Generation and Snapshot are zero:
// the copy numbers no listener generation, and reduceWindowCopy keeps the generation of the row it
// reduces into.
func windowChecksOfCopy(copied CopiedHead) windowChecks {
	rank := func(check *CopiedCheck) RunRank { return RankOfRun(check.ID, check.Status, check.Conclusion) }
	deciding := make(map[string]int, len(copied.Checks))
	for i := range copied.Checks {
		check := &copied.Checks[i]
		if held, found := deciding[check.Name]; !found || rank(check).DecidesOver(rank(&copied.Checks[held])) {
			deciding[check.Name] = i
		}
	}
	runs := make([]windowCheckRun, 0, len(deciding))
	var failed, cancelled []string
	for name, i := range deciding {
		run, class := windowRunOfCopy(&copied.Checks[i])
		runs = append(runs, run)
		switch class {
		case windowRunFailed:
			failed = append(failed, name)
		case windowRunCancelled:
			cancelled = append(cancelled, name)
		}
	}
	statuses := make([]windowStatus, len(copied.Statuses))
	for i, status := range copied.Statuses {
		statuses[i] = windowStatus{Context: status.Context, State: string(status.State), CreatedAt: status.CreatedAt.UTC().Format(time.RFC3339Nano)}
	}
	return windowView(runs, 0, failed, cancelled, statuses)
}

// windowRunOfCopy classifies a completed run by the contract's conclusion classes, as the
// listener's render.classify does. An incomplete run belongs to neither failure group.
func windowRunOfCopy(check *CopiedCheck) (windowCheckRun, windowRunClass) {
	run := windowCheckRun{Name: check.Name, ID: uint64(check.ID), Conclusion: string(check.Conclusion)}
	if check.Status != cievidence.RunCompleted {
		return run, windowRunNeither
	}
	switch check.Conclusion.Class() {
	case cievidence.ClassFail:
		return run, windowRunFailed
	case cievidence.ClassCancelled:
		return run, windowRunCancelled
	}
	return run, windowRunNeither
}

// reduceWindowCopy is the view of a head's checks once in, a view of the copy
// (windowChecksOfCopy) read after the statement that locks the head's row, is applied to held, the
// view the row holds, nil where there is no row. copied is the copy's checks in was read from.
//
// The copy only gains: a head's revision only rises, and the copy deletes no check a revision
// leaves out, so a view of it read under the row's lock is never older than an earlier view of it
// the row holds, and of two reports of one run the window takes the copy's, as the fence takes in's
// report of an equal id (applyWindowChecks). The row holds each run's conclusion as GitHub gave it
// when the row was written, so a run it holds running can since have completed skipped, and then
// no longer decides its name over a concluded run of a lower id.
// So before anything is compared, the row's report of each run the copy holds under the run's name
// is replaced by the copy's report of it, its conclusion and its group (windowRunOfCopy). in's run
// of a name decides over every other run of that name the copy holds, so only a row's run the copy
// does not hold can decide over in's. So in applies, at the same runs too, unless the row's run of
// some name decides over in's (RunRank.DecidesOver) and in's run of no name decides over the
// row's, which only a row the release before reduced from a listener settlement can hold ahead of
// the copy. Such a row keeps its runs, and of the copy's reports of them only those of a run the
// row holds not yet concluded that the copy holds concluded apply: the copy is behind the row at
// one name, so its report of a run the row holds concluded may be older than the row's, but a
// report of a run concluded is never older than a report of it not yet concluded, and a row that
// kept such a run running would hold its head running for good. Of in's statuses only one created
// after the row's status of its context applies. A row the release before wrote kept each name's
// run of the highest id, so it can hold a skipped run of a higher id than in's concluded run of
// that name: in's run decides over it, and in applies. Applied, it decides every name it reports at
// the run of that name that decides over both (applyWindowChecks), and a failure or cancellation
// held of a name it leaves out stays. The view keeps held's generation, so a process of the release
// before, which orders the listener's settlements by their generations, compares its own alone.
func reduceWindowCopy(held *windowChecks, in windowChecks, copied []CopiedCheck) windowChecks {
	if held == nil {
		return in
	}
	in.Generation = held.Generation
	known := windowCheckRuns(*held)
	concluded := map[string]windowRun{}
	for i := range copied {
		check := &copied[i]
		if run, found := known[check.Name]; found && run.ref.ID == uint64(check.ID) {
			ref, class := windowRunOfCopy(check)
			known[check.Name] = windowRun{ref: ref, class: class}
			if notConcluded(run.ref) && !notConcluded(ref) {
				concluded[check.Name] = windowRun{ref: ref, class: class}
			}
		}
	}
	var ahead, behind bool
	for _, ref := range in.CheckRuns {
		run, found := known[ref.Name]
		switch {
		case !found || ref.rank().DecidesOver(run.ref.rank()):
			ahead = true
		case run.ref.rank().DecidesOver(ref.rank()):
			behind = true
		}
	}
	if ahead || !behind {
		return applyWindowChecks(*held, known, in)
	}
	view := *held
	if len(concluded) > 0 {
		runs := windowCheckRuns(*held)
		maps.Copy(runs, concluded)
		view = applyWindowChecks(*held, runs, windowChecks{Generation: held.Generation})
	}
	if windowStatusNews(held.Statuses, in.Statuses) {
		view.Statuses = mergeWindowStatuses(held.Statuses, in.Statuses, true)
	}
	return view
}

// notConcluded reports whether a view's report of run says GitHub has not concluded it.
func notConcluded(run windowCheckRun) bool {
	return cievidence.Conclusion(run.Conclusion).Class() == cievidence.ClassNotCompleted
}

// windowCheckResults is what the reduced view s says of each check name, as the merge window's
// readiness reads them (mergewindow.PullRequest). failed holds each failed or cancelled check and
// each failed status (windowChecks.failedChecks). passed holds each name whose every check run and
// commit status passed: a run whose conclusion is a pass or no result by the one table of
// conclusion classes (cievidence.Conclusion.Class), success, neutral or skipped, and a status in
// state success. running holds each name with a run whose conclusion has not completed (none,
// pending or waiting) or a status still pending. A name in failed is in neither of the others,
// whatever another run or status of it says. A concluded run that neither passed nor failed does
// not put its name in passed or running, and neither of those holds a name s holds no run or
// status of. strict holds each name whose every producer concluded success, independently of the
// failed-list mask. Neutral and skipped runs can pass the window but never count as strict
// success. Each list is sorted.
func windowCheckResults(s windowChecks) (failed, passed, running, strict []string) {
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
	for _, run := range s.CheckRuns {
		class := cievidence.Conclusion(run.Conclusion).Class()
		r := results[run.Name]
		r.produced = true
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

// applyWindowChecks is held once in, a newer or mixed observation, is applied whole. known is
// held's runs by name, the row's report of each run the copy holds replaced by the copy's report of
// it (reduceWindowCopy), so the fence ranks no run the copy holds on the row's older report.
func applyWindowChecks(held windowChecks, known map[string]windowRun, in windowChecks) windowChecks {
	// The fence: each name's run that decides over both (RunRank.DecidesOver), an equal id the
	// newer report of it.
	fence := known
	for name, run := range windowCheckRuns(in) {
		if kept, found := fence[name]; !found || !kept.ref.rank().DecidesOver(run.ref.rank()) {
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
	refs := make([]windowCheckRun, 0, len(fence))
	for _, run := range fence {
		refs = append(refs, run.ref)
	}
	return windowView(refs, in.Generation,
		decided(kept(in.Failed.Checks, held.Failed.Checks), windowRunFailed),
		decided(kept(in.Cancelled.Checks, held.Cancelled.Checks), windowRunCancelled),
		mergeWindowStatuses(held.Statuses, in.Statuses, false))
}

// windowView is a reduced view: runs sorted by name, each group sorted and each name once. Its
// Snapshot is empty: no view of the copy has one.
func windowView(runs []windowCheckRun, generation uint64, failed, cancelled []string, statuses []windowStatus) windowChecks {
	slices.SortFunc(runs, func(a, b windowCheckRun) int {
		switch {
		case a.Name < b.Name:
			return -1
		case a.Name > b.Name:
			return 1
		}
		return 0
	})
	set := func(names []string) windowCheckGroup {
		slices.Sort(names)
		names = slices.Compact(names)
		if names == nil {
			names = []string{}
		}
		return windowCheckGroup{Count: len(names), Checks: names}
	}
	return windowChecks{Kind: "checks", CheckRuns: runs, Generation: generation,
		Failed: set(failed), Cancelled: set(cancelled), Statuses: statuses}
}

// windowStatusCreated is a status's created_at, the zero time for one that does not parse.
func windowStatusCreated(status windowStatus) time.Time {
	at, err := time.Parse(time.RFC3339Nano, status.CreatedAt)
	if err != nil {
		return time.Time{}
	}
	return at
}

// windowStatusNews is whether incoming names a status held lacks: one of a context held keeps
// none of, or one created after the held one of its context.
func windowStatusNews(held, incoming []windowStatus) bool {
	for _, status := range incoming {
		i := slices.IndexFunc(held, func(h windowStatus) bool { return h.Context == status.Context })
		if i < 0 || windowStatusCreated(status).After(windowStatusCreated(held[i])) {
			return true
		}
	}
	return false
}

// mergeWindowStatuses is held's statuses with incoming's, each context's later created_at kept, in
// context order. On an equal created_at the newer view's stands: incoming's, unless statusesOnly
// says incoming is the older view whose statuses alone apply.
func mergeWindowStatuses(held, incoming []windowStatus, statusesOnly bool) []windowStatus {
	byContext := make(map[string]windowStatus, len(held)+len(incoming))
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
	statuses := make([]windowStatus, 0, len(byContext))
	for _, status := range byContext {
		statuses = append(statuses, status)
	}
	slices.SortFunc(statuses, func(a, b windowStatus) int {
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

// errWindowCopyRead marks a read of the copy that failed (recordWindowCopy), which the reconcile
// takes for a head whose checks it did not read (WindowReconcile.readChecks).
var errWindowCopyRead = errors.New("the read of intake's copy failed")

// The statements of recordWindowCopy, each a statement of its own.
const (
	// lockWindowChecksStatement locks the row and reads what it holds. It reads nothing of the copy:
	// a statement takes its snapshot before it waits for the lock, so a read of the copy in it could
	// read a copy older than the one the writer the wait was for read.
	lockWindowChecksStatement = `
		select settlement, unread from pull_request_window_checks
		where repo = $1 and number = $2 and head_sha = $3 for update`
	// insertWindowChecksStatement makes the row where none is, and makes nothing where another
	// writer made it first.
	insertWindowChecksStatement = `
		insert into pull_request_window_checks (repo, number, head_sha, settlement, failed_checks) values ($1, $2, $3, $4, $5)
		on conflict (repo, number, head_sha) do nothing`
	// updateWindowChecksStatement writes the row's view and takes its checks from unread: a view
	// of the copy was read.
	updateWindowChecksStatement = `
		update pull_request_window_checks set settlement = $4, failed_checks = $5, unread = false, updated_at = now()
		where repo = $1 and number = $2 and head_sha = $3`
	// markWindowChecksUnreadStatement marks the row's checks unread, and leaves its view and its
	// updated_at: the mark is no read of the head's checks. Where $4 is given, a row written at or
	// after it is left as it is.
	markWindowChecksUnreadStatement = `
		update pull_request_window_checks set unread = true
		where repo = $1 and number = $2 and head_sha = $3 and not unread and ($4::timestamptz is null or updated_at < $4)`
)

// recordWindowCopy locks the window-check row, then reads the copy in a separate statement in
// the caller's READ COMMITTED transaction. Combining these statements would take the copy's
// snapshot before a lock wait. It takes no copy-row or advisory lock of its own.
//
// A missing revision marks an existing row unread, subject to unreadBefore where given, and
// creates no row. A held revision is reduced into the row unless settledOnly requires a settled
// revision. An insert conflict retries the lock and copy read, never applying a pre-conflict
// snapshot to a row another writer inserted. Equal content leaves a readable row untouched.
//
// The result is the copied view observed, nil when none was recorded. Read failures are marked
// errWindowCopyRead; SQL and stored-row decode failures abort the caller's transaction.
func recordWindowCopy(ctx context.Context, tx pgx.Tx, ci CIRecords, settledOnly bool, unreadBefore *time.Time, repo string, number int, copyHead CIHead) (*windowChecks, error) {
	head := copyHead.HeadSHA
	if head == "" {
		return nil, errors.New("window checks observation names no head")
	}
	for {
		var raw []byte
		var unread bool
		found := true
		switch err := tx.QueryRow(ctx, lockWindowChecksStatement, repo, number, head).Scan(&raw, &unread); {
		case errors.Is(err, pgx.ErrNoRows):
			found = false
		case err != nil:
			return nil, fmt.Errorf("lock the window checks of %s#%d at %s: %w", repo, number, head, err)
		}
		copied, err := ci.Head(ctx, tx, copyHead)
		if err != nil {
			return nil, fmt.Errorf("%w: %s@%s: %w", errWindowCopyRead, copyHead.Repo, copyHead.HeadSHA, err)
		}
		if !copied.Held {
			if !found || unread {
				return nil, nil
			}
			if _, err := tx.Exec(ctx, markWindowChecksUnreadStatement, repo, number, head, unreadBefore); err != nil {
				return nil, fmt.Errorf("mark the window checks of %s#%d at %s unread: %w", repo, number, head, err)
			}
			return nil, nil
		}
		if settledOnly && !copied.Settled {
			return nil, nil
		}
		in := windowChecksOfCopy(copied)
		if !found {
			encoded, err := json.Marshal(in)
			if err != nil {
				return nil, err
			}
			tag, err := tx.Exec(ctx, insertWindowChecksStatement, repo, number, head, encoded, in.failedChecks())
			if err != nil {
				return nil, fmt.Errorf("write the window checks of %s#%d at %s: %w", repo, number, head, err)
			}
			if tag.RowsAffected() == 1 {
				return &in, nil
			}
			continue
		}
		var held windowChecks
		if err := json.Unmarshal(raw, &held); err != nil {
			return nil, fmt.Errorf("decode the window checks of %s#%d at %s: %w", repo, number, head, err)
		}
		view := reduceWindowCopy(&held, in, copied.Checks)
		encoded, err := json.Marshal(view)
		if err != nil {
			return nil, err
		}
		if !unread {
			previous, err := json.Marshal(held)
			if err != nil {
				return nil, err
			}
			if bytes.Equal(previous, encoded) {
				return &in, nil
			}
		}
		if _, err := tx.Exec(ctx, updateWindowChecksStatement, repo, number, head, encoded, view.failedChecks()); err != nil {
			return nil, fmt.Errorf("write the window checks of %s#%d at %s: %w", repo, number, head, err)
		}
		return &in, nil
	}
}

// recordArrivedWindowCopy is recordWindowCopy at a head's arrival at the window, a revision of it
// applied to the copy (CIRevisions.recordWindowChecks) or a head row naming it
// (recordHeadWindowChecks): it reads the server's copy, records only a settled revision, and marks
// an existing row unread whenever it was written.
func recordArrivedWindowCopy(ctx context.Context, tx pgx.Tx, repo string, number int, head CIHead) (*windowChecks, error) {
	return recordWindowCopy(ctx, tx, CopiedCIRecords{}, true, nil, repo, number, head)
}

// runOf is s's run of the check named name, and whether s holds one.
func (s windowChecks) runOf(name string) (windowCheckRun, bool) {
	i := slices.IndexFunc(s.CheckRuns, func(run windowCheckRun) bool { return run.Name == name })
	if i < 0 {
		return windowCheckRun{}, false
	}
	return s.CheckRuns[i], true
}

// inSavepoint runs write in tx under a savepoint, so a write that fails is rolled back alone and tx
// goes on as without it, and answers write's error.
func inSavepoint(ctx context.Context, tx pgx.Tx, write func(pgx.Tx) error) error {
	savepoint, err := tx.Begin(ctx)
	if err != nil {
		return err
	}
	if err := write(savepoint); err != nil {
		return errors.Join(err, savepoint.Rollback(ctx))
	}
	return savepoint.Commit(ctx)
}
