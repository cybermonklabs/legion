package delivery

// The merge window's checks of a head: one fact per pull request head, GitHub's answer to the
// latest read of that head's check runs and commit statuses (readWindowChecks), which a checks
// settlement asks for (recordWindowChecks) and the reconcile makes for each head it reads
// (WindowReconcile.readChecks). A settlement only names the head: anyone who can put a message on
// the GitHub lane can put one there. The answer is rendered as a record holding exactly what it
// listed would be (cistore.ReadOf, cistore.SummaryOf), so its names and groups are the ones
// packages/contracts/README.md gives a settlement's consumers.

import (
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

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// windowCheckResults is what the view s says of each check name, as the merge window's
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

// windowAnswerView is the view GitHub's answer in makes, in the one order a stored view takes, so
// two answers of the same checks store the same bytes.
func windowAnswerView(in cistore.Summary) cistore.Summary {
	statuses := slices.Clone(in.Statuses)
	slices.SortFunc(statuses, func(a, b cistore.StatusRef) int { return strings.Compare(a.Context, b.Context) })
	return windowView(in.CheckRuns, in.Generation, in.Snapshot, in.Failed.Checks, in.Cancelled.Checks, statuses)
}

// windowChecksRow is what a head's checks row stores in its settlement column: GitHub's answer
// (windowAnswerView) and when the read whose answer or failure the row last recorded began, on the
// database's clock. A reader of the view decodes a cistore.Summary and leaves read_began alone.
type windowChecksRow struct {
	cistore.Summary
	ReadBegan time.Time `json:"read_began"`
}

// windowChecksFence is the condition under which a read that began at $began may write a head's
// checks row: GitHub's answers carry nothing to order them by, so the read that began later is the
// newer word. A row an older build wrote names no read_began, and any read is newer than it. The
// row's updated_at stays the time of the write, which a reconcile read compares with its own start
// (WindowReconcile.writePull: the run ids a row written before that start holds were on GitHub
// before it).
const windowChecksFence = `coalesce((pull_request_window_checks.settlement->>'read_began')::timestamptz, '-infinity') < `

// recordWindowRead stores in, GitHub's answer to a read of the checks of repo's pull request number
// at head that began at began on the database's clock (databaseClock), as that head's checks, and
// clears them from unread. It answers whether it stored the answer. An answer to a read that began
// no later than the read whose answer or failure the row last recorded (windowChecksFence,
// markWindowChecksUnread) is discarded, the newer word standing. An answer equal to the view the
// row holds is stored too, so its start fences out an older answer that arrives after it. Where
// then is given, it runs in the same transaction after the row is written, before the commit
// (commitWindowObservation), also where the answer is discarded.
func recordWindowRead(ctx context.Context, pool *store.Pool, repo string, number int, head string, in cistore.Summary, began time.Time, then func(pgx.Tx) error) (bool, error) {
	if head == "" {
		return false, errors.New("window checks read names no head")
	}
	view := windowAnswerView(in)
	encoded, err := json.Marshal(windowChecksRow{Summary: view, ReadBegan: began})
	if err != nil {
		return false, err
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer rollbackOnItsOwnContext(ctx, tx)
	tag, err := tx.Exec(ctx, `
		insert into pull_request_window_checks (repo, number, head_sha, settlement, failed_checks)
		values ($1, $2, $3, $4, $5)
		on conflict (repo, number, head_sha) do update
		set settlement = excluded.settlement, failed_checks = excluded.failed_checks, unread = false, updated_at = clock_timestamp()
		where `+windowChecksFence+`$6`,
		repo, number, head, encoded, view.FailedChecks(), began)
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() == 1, commitWindowObservation(ctx, tx, then)
}

// checksReadCaller is the caller kind of a read of a head's check runs and commit statuses
// (readWindowChecks), by a checks settlement or the window reconcile (githubrate.WithCaller), which
// the rate reading and the GitHub series on /metrics count apart from the intake's and the window's
// other calls.
const checksReadCaller = "checks_read"

// windowCheckPages bounds the pages of one listing a read of a head's checks reads: a listing
// GitHub still answers full past a thousand objects is read as a failed read.
const windowCheckPages = 10

// readWindowChecks reads repo's pull request number's checks at head from GitHub: every check run
// of the commit, and its commit statuses where the token holds Commit statuses, each mapped as the
// listener's record maps them (contracts.GithubCIObservation, contracts.GithubStatusObservation),
// but that a pending status is kept: GitHub's combined status lists each context's newest status,
// so a pending one is GitHub's current word on that context, which holds its name back
// (windowCheckResults), where the listener's record keeps no pending status. It answers the view a
// record holding exactly those would render (cistore.ReadOf, cistore.SummaryOf). A status listing
// the token cannot read leaves the view without statuses, so a check only a status could pass is
// not passed; every other failure is the read's. Each page is read through the client's
// revalidating read (githubapp.Client.RevalidatedCommitCheckRuns), so a head whose listing has not
// changed since the last read of it costs a 304, which GitHub does not charge.
func readWindowChecks(ctx context.Context, github *githubapp.Client, repo string, number int, head string) (cistore.Summary, error) {
	owner, name, err := refs.SplitGitHubRepo(repo)
	if err != nil {
		return cistore.Summary{}, err
	}
	token, statuses, err := github.RepositoryTokenWithStatuses(ctx, owner, name)
	if err != nil {
		return cistore.Summary{}, fmt.Errorf("read the checks of %s at %s: mint a token: %w", repo, head, err)
	}
	pull := strconv.Itoa(number)
	var runs []contracts.CIObservation
	if err := readWindowCheckPages(func(page int) (githubapp.ObjectPage, error) {
		return github.RevalidatedCommitCheckRuns(ctx, token, owner, name, head, page)
	}, func(object map[string]any) {
		if run, ok := contracts.GithubCIObservation("check_run", object, owner, name, pull); ok && run.SHA == head {
			runs = append(runs, run)
		}
	}); err != nil {
		return cistore.Summary{}, fmt.Errorf("read the check runs of %s at %s: %w", repo, head, err)
	}
	var listed []contracts.StatusObservation
	if statuses {
		err := readWindowCheckPages(func(page int) (githubapp.ObjectPage, error) {
			return github.RevalidatedCommitStatuses(ctx, token, owner, name, head, page)
		}, func(object map[string]any) {
			state, _ := object["state"].(string)
			pending := strings.EqualFold(state, "pending")
			if pending {
				object = maps.Clone(object)
				object["state"] = "success"
			}
			if status, ok := contracts.GithubStatusObservation(object, owner, name, pull, head); ok {
				if pending {
					status.State = "pending"
				}
				listed = append(listed, status)
			}
		})
		switch {
		case errors.Is(err, githubapp.ErrRepositoryUnreadable):
			listed = nil
		case err != nil:
			return cistore.Summary{}, fmt.Errorf("read the commit statuses of %s at %s: %w", repo, head, err)
		}
	}
	return cistore.SummaryOf(cistore.ReadOf(owner, name, pull, head, runs, listed)), nil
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

// markWindowChecksUnread records a read of the checks of repo's pull request number at head that
// began at began and failed: it marks them unread and records began as the row's read_began
// (windowChecksFence), unless a read that began later already answered or failed. It keeps the
// view and updated_at, which still date the answer the row holds. A head with no row is read
// unread already (windowPullRequestsQuery), and an answer to an earlier read that lands there
// after this failure is a real answer of GitHub's, no staler than one that landed before it.
func markWindowChecksUnread(ctx context.Context, pool *store.Pool, repo string, number int, head string, began time.Time) error {
	_, err := pool.Exec(ctx, `
		update pull_request_window_checks
		set unread = true, settlement = jsonb_set(settlement, '{read_began}', to_jsonb($4::timestamptz))
		where repo = $1 and number = $2 and head_sha = $3 and `+windowChecksFence+`$4`,
		repo, number, head, began)
	return err
}

// commitWindowObservation commits tx, a read's transaction, which holds the head's checks row
// locked, after then, where one is given, runs in it under a savepoint, so a row then locks is
// locked after the checks row. A then that fails is rolled back alone: the read is committed as
// without it, and then's error answered.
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
