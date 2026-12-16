package delivery

// The merge window's checks of a head: one fact per pull request head, reduced from every
// observation of that head's checks: a read of GitHub that a checks settlement asks for
// (recordWindowChecks, readWindowChecks) and a read of the listener's CI record the reconcile
// makes (WindowReconcile.readChecks). A settlement is never an observation: anyone who can put a
// message on the GitHub lane can put one there. GitHub's answer is rendered as a record holding
// exactly what it listed would be (cistore.ReadOf, cistore.SummaryOf), so both kinds reduce by the
// one rule here and cannot disagree. The rule is the order packages/contracts/README.md gives a
// settlement's consumers, as the Legion daemon's reference implementation applies it
// (packages/daemon/internal/classify: CompareAttemptSets, ClassifySettlement, EffectiveOutcome,
// concludedBy and mergedStatuses), and skills/envoy/references/check-settlement.md describes.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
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
func reduceWindowChecks(held *cistore.Summary, in cistore.Summary) cistore.Summary {
	if held == nil {
		return windowView(in.CheckRuns, in.Generation, in.Snapshot, in.Failed.Checks, in.Cancelled.Checks, mergeWindowStatuses(nil, in.Statuses, false))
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
	switch {
	case higher || (!lower && in.Generation > held.Generation):
		return applyWindowChecks(*held, known, in)
	case windowStatusNews(held.Statuses, in.Statuses):
		view := *held
		view.Statuses = mergeWindowStatuses(held.Statuses, in.Statuses, true)
		return view
	}
	return *held
}

// windowCheckResults is what the reduced view s says of each check name, as the merge window's
// readiness reads them (mergewindow.PullRequest). failed holds each failed or cancelled check and
// each failed status (cistore.Summary.FailedChecks). passed holds each name whose every check run
// and commit status passed: a run whose conclusion is a pass or no result by the one table of
// conclusion classes (cievidence.Conclusion.Class), success, neutral or skipped, and a status in
// state success. running holds each name with a run whose conclusion has not completed (none,
// pending or waiting) or a status still pending. A name in failed is in neither of the others,
// whatever another run or status of it says. A concluded run that neither passed nor failed does
// not put its name in passed or running, and neither of those holds a name s holds no run or
// status of. strict holds each name whose every producer concluded success, independently of the
// failed-list mask. Neutral and skipped runs can pass the window but never count as strict
// success. Each list is sorted.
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
	return windowView(refs, in.Generation, in.Snapshot,
		decided(kept(in.Failed.Checks, held.Failed.Checks), windowRunFailed),
		decided(kept(in.Cancelled.Checks, held.Cancelled.Checks), windowRunCancelled),
		mergeWindowStatuses(held.Statuses, in.Statuses, false))
}

// windowView is a reduced view: runs sorted by name, each group sorted and each name once.
func windowView(runs []cistore.CheckRunRef, generation uint64, snapshot string, failed, cancelled []string, statuses []cistore.StatusRef) cistore.Summary {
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
	return cistore.Summary{Kind: "checks", CheckRuns: runs, Generation: generation, Snapshot: snapshot,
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

// recordWindowObservation reduces one observation of a head's checks into the head's row, in one
// transaction under the row's lock, and clears the head's checks from unread: an observation was
// read. It answers whether the reduced view changed. A head with no row yet gets the observation
// reduced into nothing; one with a row, an earlier observation's or one another writer has just
// inserted, is locked, reduced into and written again. Where then is given, it runs in the same
// transaction after the checks row is written, before the commit (commitWindowObservation).
//
// read is the read of GitHub the observation is the answer to. GitHub's answer carries no
// generation of the listener's record to order it by, so it is ordered by time: an answer to a read
// that began after the row's last write is newer than every observation the row holds and replaces
// the view (windowChecksRead.over), and one to a read that began before it is reduced as an
// observation older than the view, which adds only a newer run or a newer status.
func recordWindowObservation(ctx context.Context, pool *store.Pool, repo string, number int, head string, in cistore.Summary, read windowChecksRead, then func(pgx.Tx) error) (bool, error) {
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
	var written time.Time
	if err := tx.QueryRow(ctx, `
		select settlement, unread, updated_at from pull_request_window_checks
		where repo = $1 and number = $2 and head_sha = $3 for update`, repo, number, head).Scan(&raw, &unread, &written); err != nil {
		return false, err
	}
	var held cistore.Summary
	if err := json.Unmarshal(raw, &held); err != nil {
		return false, fmt.Errorf("decode the window checks of %s#%d at %s: %w", repo, number, head, err)
	}
	view := reduceWindowChecks(&held, in)
	if written.Before(read.began) {
		view = read.over(held, in)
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

// windowChecksRead is one read of a head's checks from GitHub (readWindowChecks): when it began, on
// the database's clock, which stamps a checks row's updated_at, and whether it read the head's
// commit statuses, which a token without Commit statuses reads none of.
type windowChecksRead struct {
	began    time.Time
	statuses bool
}

// over is the view of a head that in, GitHub's answer to r, makes of held, a view no write changed
// after r began: GitHub's answer whole, and its statuses only where r read them, with held's
// generation and snapshot, by which a later read of the listener's record is ordered against it
// (reduceWindowChecks): a record that has moved on since applies, and one that has not changes
// nothing.
func (r windowChecksRead) over(held, in cistore.Summary) cistore.Summary {
	statuses := held.Statuses
	if r.statuses {
		statuses = in.Statuses
	}
	return windowView(in.CheckRuns, held.Generation, held.Snapshot, in.Failed.Checks, in.Cancelled.Checks, statuses)
}

// checksReadCaller is the caller kind of the read of a head's check runs and commit statuses a
// checks settlement asks for (githubrate.WithCaller), which the rate reading and the GitHub series
// on /metrics count apart from the intake's own calls (intakeCaller).
const checksReadCaller = "checks_read"

// windowCheckPages bounds the pages of one listing a read of a head's checks reads: a listing
// GitHub still answers full past a thousand objects is read as a failed read.
const windowCheckPages = 10

// readWindowChecks reads repo's pull request number's checks at head from GitHub: every check run
// of the commit, and its commit statuses where the token holds Commit statuses, each mapped as the
// listener's record maps them (contracts.GithubCIObservation, contracts.GithubStatusObservation).
// It answers the view a record holding exactly those would render (cistore.ReadOf,
// cistore.SummaryOf), and whether it read the statuses: a status listing GitHub refuses costs the
// read its statuses alone, as it costs Dispatch's CI reconcile. Every other failure is the read's.
// Each read is unconditional: no ETag of a head's listing is kept, and the settlement that asks
// for the read says the head's checks changed.
func readWindowChecks(ctx context.Context, github *githubapp.Client, repo string, number int, head string) (cistore.Summary, bool, error) {
	owner, name, err := refs.SplitGitHubRepo(repo)
	if err != nil {
		return cistore.Summary{}, false, err
	}
	token, statuses, err := github.RepositoryTokenWithStatuses(ctx, owner, name)
	if err != nil {
		return cistore.Summary{}, false, fmt.Errorf("read the checks of %s at %s: mint a token: %w", repo, head, err)
	}
	pull := strconv.Itoa(number)
	var runs []contracts.CIObservation
	if err := readWindowCheckPages(func(page int) (githubapp.ObjectPage, error) {
		return github.CommitCheckRuns(ctx, token, owner, name, head, page, "")
	}, func(object map[string]any) {
		if run, ok := contracts.GithubCIObservation("check_run", object, owner, name, pull); ok && run.SHA == head {
			runs = append(runs, run)
		}
	}); err != nil {
		return cistore.Summary{}, false, fmt.Errorf("read the check runs of %s at %s: %w", repo, head, err)
	}
	var listed []contracts.StatusObservation
	if statuses {
		err := readWindowCheckPages(func(page int) (githubapp.ObjectPage, error) {
			return github.CommitStatuses(ctx, token, owner, name, head, page, "")
		}, func(object map[string]any) {
			if status, ok := contracts.GithubStatusObservation(object, owner, name, pull, head); ok {
				listed = append(listed, status)
			}
		})
		switch {
		case errors.Is(err, githubapp.ErrRepositoryUnreadable):
			statuses, listed = false, nil
		case err != nil:
			return cistore.Summary{}, false, fmt.Errorf("read the commit statuses of %s at %s: %w", repo, head, err)
		}
	}
	return cistore.SummaryOf(cistore.ReadOf(owner, name, pull, head, runs, listed)), statuses, nil
}

// readWindowCheckPages reads one listing of a head whole, page by page through read, handing each
// object it lists to each, until a page that is not full, and fails a listing still full at
// windowCheckPages.
func readWindowCheckPages(read func(page int) (githubapp.ObjectPage, error), each func(map[string]any)) error {
	for page := 1; page <= windowCheckPages; page++ {
		answer, err := read(page)
		if err != nil {
			return err
		}
		for _, object := range answer.Objects {
			each(object)
		}
		if !answer.Full {
			return nil
		}
	}
	return fmt.Errorf("the listing did not end within %d pages", windowCheckPages)
}

// markWindowChecksUnread marks the checks of repo's pull request number at head unread, unless a
// write reached the row after began: a read that began before that write says nothing of what
// the write stored. A head with no row is read unread already (windowPullRequestsQuery).
func markWindowChecksUnread(ctx context.Context, pool *store.Pool, repo string, number int, head string, began time.Time) error {
	_, err := pool.Exec(ctx, `
		update pull_request_window_checks set unread = true
		where repo = $1 and number = $2 and head_sha = $3 and updated_at < $4 and not unread`,
		repo, number, head, began)
	return err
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
