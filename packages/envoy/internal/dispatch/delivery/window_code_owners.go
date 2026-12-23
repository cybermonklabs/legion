package delivery

// The merge window's read of the code owners of each pull request's change, for a repository
// whose rules require a code owner's review: the base's CODEOWNERS file, at each complete pass
// (window_reconcile.go), and each pull request's changed files, at a complete pass and at the
// refresh that confirms its approval; and the snapshot's reading of them into each pull request's
// sets of owners (mergewindow.CodeOwners). The window reads no team's members, which needs an
// organization permission: GitHub's review decision answers for a set that names a team.

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// windowCodeOwnersPaths are where GitHub looks for a repository's CODEOWNERS file, in its order:
// it reads the first that exists.
var windowCodeOwnersPaths = [3]string{".github/CODEOWNERS", "CODEOWNERS", "docs/CODEOWNERS"}

const (
	// windowFileReads bounds the pull requests of a repository whose changed files one complete
	// pass reads, as windowHeadReads bounds its head reads: a pull request past it keeps its code
	// owners unread until a later pass, or the refresh that confirms its approval, reads them.
	windowFileReads = 100
	// An entire 3,000-file listing can take 330 pages across the normal and fallback sizes.
	windowFileBootstrapRequests = 360
	// windowFileReadTimeout bounds one pull request's file read (readPullFiles) on the reconcile's
	// clock: the pages of its list and the read that confirms its head and base. A read it cuts
	// short records nothing, so that pull request alone keeps its code owners unread, and the reads
	// go on to the next. On 2026-12-20 a list near 3,000 files, GitHub's most, was 30 pages of
	// about 0.8 s each, 24 s with the read that confirms its head. It is below windowFileReadsLeast,
	// the least time a pass's file reads have, so the first read of every pass meets its own bound
	// before their end: a list that never fits, such as 300 pages of 10 files or pages GitHub answers
	// slowly, then records its failed read (merge_window_file_failures), and from the next pass on
	// goes behind the pull requests of its part (passFileHeads) whose read never failed at their head.
	windowFileReadTimeout = 30 * time.Second
)

var errWindowFileBootstrapBudgetSpent = errors.New("merge window file-list catch-up request allowance spent")

// Never drip single credits back into a paginated read: after exhaustion the whole allowance
// returns together, once a full hour has elapsed without a catch-up request.
func (r *WindowReconcile) permitBootstrapFileRequest(ctx context.Context) error {
	tag, err := r.pool.Exec(ctx, `
		insert into merge_window_file_bootstrap_budget as budget (singleton, used, last_admitted_at)
		values (true, 1, clock_timestamp())
		on conflict (singleton) do update set
			used = case when budget.last_admitted_at <= clock_timestamp() - interval '1 hour'
				then 1 else budget.used + 1 end,
			last_admitted_at = clock_timestamp()
		where budget.used < $1 or budget.last_admitted_at <= clock_timestamp() - interval '1 hour'`,
		windowFileBootstrapRequests)
	if err == nil && tag.RowsAffected() == 0 {
		return errWindowFileBootstrapBudgetSpent
	}
	return err
}

// WindowCodeOwners is the reconcile's last read of a repository's code owners
// (merge_window_code_owners): the CODEOWNERS file it found at the base's head, Path "" and Content
// "" where none exists. Unread says why it is no read, "" where it is one.
type WindowCodeOwners struct {
	Path, Content, Unread string
}

// readCodeOwners reads, for a repository whose rules require a code owner's review in review mode,
// the CODEOWNERS file at base, the base's head this pass read, where readFile says it is owed, and
// records it whole or as unread; a failed read keeps a whole read recorded at the same base, since
// the file there has not changed. It answers whether it recorded a read of the file, so the caller
// ends what was owed. The pull requests' own changed files are read after every repository's read
// (readPassFiles).
func (r *WindowReconcile) readCodeOwners(ctx context.Context, repo windowRepo, base string, rules windowRulesRead, readFile bool, cost *windowPassCost) (fileRead bool, err error) {
	if !rules.reviews.CodeOwners || r.approvalCheck.CheckMode(rules.required) || !readFile {
		return readFile, nil
	}
	owners, err := r.readCodeOwnersFile(ctx, repo, base, cost)
	if windowReadEnds(ctx, err) {
		return false, err
	}
	if err != nil {
		r.logger.Warn("dispatch: merge window: read the CODEOWNERS file", "repo", repo.full, "base", base, "error", err)
		owners = WindowCodeOwners{Unread: err.Error()}
	}
	if _, err := r.pool.Exec(ctx, `
		insert into merge_window_code_owners (repo, base_sha, path, content, unread, read_at)
		values ($1, $2, $3, $4, $5, clock_timestamp())
		on conflict (repo) do update set base_sha = excluded.base_sha, path = excluded.path, content = excluded.content,
			unread = excluded.unread, read_at = excluded.read_at
		where not (excluded.unread <> '' and merge_window_code_owners.unread = '' and merge_window_code_owners.base_sha = excluded.base_sha)`,
		repo.full, base, owners.Path, owners.Content, owners.Unread); err != nil {
		return false, err
	}
	return owners.Unread == "", nil
}

// Forget closed pull requests and invalidations that can no longer fence a saved or in-flight list.
func (r *WindowReconcile) pruneWindowFiles(ctx context.Context, repo windowRepo) error {
	if _, err := r.pool.Exec(ctx, `
		delete from pull_request_window_files f where f.repo = $1
			and not exists (select from pull_request_heads h where lower(h.repo) = lower(f.repo) and h.number = f.number and h.state = 'open')`,
		repo.full); err != nil {
		return err
	}
	if _, err := r.pool.Exec(ctx, `
		delete from merge_window_file_failures f where f.repo = $1
			and not exists (select from pull_request_heads h where lower(h.repo) = lower(f.repo) and h.number = f.number and h.state = 'open')`,
		repo.full); err != nil {
		return err
	}
	_, err := r.pool.Exec(ctx, `
		delete from merge_window_base_force_pushes p where p.repo = $1
			and p.invalidated_at < clock_timestamp() - $2::interval
			and not exists (select from pull_request_window_files f
				where f.repo = p.repo and f.base_ref = p.base_ref and f.read_at <= p.invalidated_at)`,
		repo.full, windowReplayHorizon)
	return err
}

type windowFileBatch struct {
	repo  windowRepo
	heads []PullRequestHead
}

// readPassFiles reads, after every repository's read of a complete pass, the changed files of the
// pull requests of the repositories the pass read completely. Ordinary reads across all
// repositories precede catch-up. In each group, reads that block a readiness verdict come first.
// Choosing and reading have separate time bounds so repository reads and choosing cannot take the
// file reads' minimum time. A rate limit stops file reads for that repository alone.
func (r *WindowReconcile) readPassFiles(outer context.Context, passEnd time.Time, repos []string, cost *windowPassCost) []error {
	if len(repos) == 0 {
		return nil
	}
	var waitingBatches, restBatches []windowFileBatch
	var errs []error
	start := r.clock.Now()
	choose, cancelChoose := r.clock.WithTimeout(outer, windowFileChooseTimeout)
	var unchosen []string
	for _, full := range repos {
		if r.fileChoosing != nil {
			r.fileChoosing()
		}
		repo, heads, waiting, err := r.passFileHeads(choose, full)
		if err != nil {
			if choose.Err() == nil {
				errs = append(errs, fmt.Errorf("merge window %s: changed files: %w", full, err))
			} else {
				unchosen = append(unchosen, full)
			}
			continue
		}
		if waiting > 0 {
			waitingBatches = append(waitingBatches, windowFileBatch{repo, heads[:waiting]})
		}
		if waiting < len(heads) {
			restBatches = append(restBatches, windowFileBatch{repo, heads[waiting:]})
		}
	}
	if len(unchosen) > 0 && outer.Err() == nil {
		r.logger.Warn("dispatch: merge window: the choosing of the file reads ran out of its time; these repositories' files wait for the next pass",
			"repositories", unchosen, "bound", windowFileChooseTimeout)
	}
	cancelChoose()
	now := r.clock.Now()
	cost.filesChoosing = now.Sub(start)
	end := passEnd
	if least := now.Add(windowFileReadsLeast); least.After(end) {
		end = least
	}
	ctx, cancel := r.clock.WithDeadline(outer, end)
	defer cancel()
	var catchUp []windowFileBatch
	errs = append(errs, r.readFileBatches(ctx, append(waitingBatches, restBatches...), &catchUp, cost)...)
	return append(errs, r.readFileBatches(ctx, catchUp, nil, cost)...)
}

func (r *WindowReconcile) readFileBatches(ctx context.Context, batches []windowFileBatch, catchUp *[]windowFileBatch, cost *windowPassCost) []error {
	var errs []error
	limited := map[string]bool{}
	for _, batch := range batches {
		full := batch.repo.full
		if ctx.Err() != nil || limited[full] {
			cost.filesLeft += len(batch.heads)
			continue
		}
		var deferred []PullRequestHead
		var postpone *[]PullRequestHead
		if catchUp != nil {
			postpone = &deferred
		}
		err := r.readHeadsFiles(cost.requests.Observe(ctx, full), batch.repo, batch.heads, postpone, cost)
		if _, ok := githubapp.AsRateLimit(err); ok {
			limited[full] = true
		}
		if err != nil {
			cost.filesLeft += len(deferred)
			if ctx.Err() == nil {
				errs = append(errs, fmt.Errorf("merge window %s: changed files: %w", full, err))
			}
		} else if len(deferred) != 0 {
			*catchUp = append(*catchUp, windowFileBatch{batch.repo, deferred})
		}
	}
	if catchUp != nil && len(limited) != 0 {
		*catchUp = slices.DeleteFunc(*catchUp, func(batch windowFileBatch) bool {
			if !limited[batch.repo.full] {
				return false
			}
			cost.filesLeft += len(batch.heads)
			return true
		})
	}
	return errs
}

// A matching saved list is catch-up when it predates the upgrade or an uncertain branch move.
// A different head or base needs a read regardless of either fence.
const windowCatchUpFileLists = `
	select f.number, f.head_sha, f.base_ref from pull_request_window_files f
	join merge_window_base_force_pushes p on p.repo = f.repo and p.base_ref = f.base_ref
	where f.repo = $1 and (f.read_at <= p.bootstrap_at or (p.uncertain and f.read_at <= p.invalidated_at))`

// passFileHeads chooses up to windowFileReads missing or invalidated lists for a repository in
// code-owner review mode. Ordinary lists precede catch-up at the selection limit. Within either
// group, readiness-blocking lists go first, then lists that have not failed at that head and base,
// then the least recently failed. The returned slice puts readiness-blocking lists in its prefix
// so the caller can schedule that work across all repositories before the rest.
func (r *WindowReconcile) passFileHeads(ctx context.Context, full string) (windowRepo, []PullRequestHead, int, error) {
	repo, err := settingRepo(full)
	if err != nil {
		return repo, nil, 0, err
	}
	if required, err := r.codeOwnersRequired(ctx, full); err != nil || !required {
		return repo, nil, 0, err
	}
	read, err := ReadWindow(ctx, r.pool, full)
	if err != nil {
		return repo, nil, 0, err
	}
	rows, err := r.pool.Query(ctx, `
		select number, head_sha, base_ref, failed_at from merge_window_file_failures where repo = $1
		union all
		select number, head_sha, base_ref, null from (`+windowCatchUpFileLists+`) catch_up`, full)
	if err != nil {
		return repo, nil, 0, err
	}
	type at struct {
		number     int
		head, base string
	}
	failed := map[at]time.Time{}
	catchingUp := map[at]bool{}
	var key at
	var when *time.Time
	if _, err := pgx.ForEachRow(rows, []any{&key.number, &key.head, &key.base, &when}, func() error {
		if when == nil {
			catchingUp[key] = true
		} else {
			failed[key] = *when
		}
		return nil
	}); err != nil {
		return repo, nil, 0, err
	}
	reviews := windowReviewsOf(read)
	var required []string
	if read.Repository != nil {
		required = read.Repository.RequiredChecks
	}
	// Bucket order is the selection order at the cap. The reads recheck catch-up at dispatch.
	const (
		ordinaryWaiting = iota
		ordinaryRest
		catchUpWaiting
		catchUpRest
	)
	var groups [4][]PullRequestHead
	for _, p := range read.PullRequests {
		if p.filesRead {
			continue
		}
		group := ordinaryWaiting
		if mergewindow.Ready(reviews(windowPullRequest(p), p), required, read.ApprovalCheck).Fact != mergewindow.UnreadCodeOwners {
			group = ordinaryRest
		}
		if catchingUp[at{p.Head.Number, p.Head.HeadSHA, p.Head.BaseRef}] {
			group += catchUpWaiting
		}
		groups[group] = append(groups[group], p.Head)
	}
	// ReadWindow answers in number order, which the stable sort keeps among equal failure times.
	byFailure := func(a, b PullRequestHead) int {
		return failed[at{a.Number, a.HeadSHA, a.BaseRef}].Compare(failed[at{b.Number, b.HeadSHA, b.BaseRef}])
	}
	left := windowFileReads
	for i, group := range groups {
		slices.SortStableFunc(group, byFailure)
		groups[i] = group[:min(left, len(group))]
		left -= len(groups[i])
	}
	waiting := len(groups[ordinaryWaiting]) + len(groups[catchUpWaiting])
	heads := make([]PullRequestHead, 0, windowFileReads-left)
	for _, group := range [...]int{ordinaryWaiting, catchUpWaiting, ordinaryRest, catchUpRest} {
		heads = append(heads, groups[group]...)
	}
	return repo, heads, waiting, nil
}

// readApprovedFiles reads, at a refresh, the changed files of each of numbers that its writers-only
// read just read (readDirect) and found approved by a writer at any commit, open, with none
// recorded at its head and base, where repo's recorded rules require a code owner's review in
// review mode (readHeadsFiles), so a new approval's code owners are read at that refresh rather
// than at the next complete pass.
func (r *WindowReconcile) readApprovedFiles(ctx context.Context, repo windowRepo, numbers []int, postpone *[]PullRequestHead, cost *windowPassCost) error {
	if required, err := r.codeOwnersRequired(ctx, repo.full); err != nil || !required {
		return err
	}
	rows, err := r.pool.Query(ctx, `
		select h.number, h.head_sha, h.head_ref, h.base_ref from pull_request_heads h
		where lower(h.repo) = lower($1) and h.number = any($2) and h.state = 'open'
			and exists (select from pull_request_reviews r where r.repo = $1 and r.number = h.number and r.state = 'APPROVED' and r.write_access)
			and not exists (select from `+windowCurrentFiles+`
				where c.repo = $1 and c.number = h.number and c.head_sha = h.head_sha and c.base_ref = h.base_ref and `+windowFilesCounted+`)
		order by exists (select from (`+windowCatchUpFileLists+`) b
			where b.number = h.number and b.head_sha = h.head_sha and b.base_ref = h.base_ref), h.number`, repo.full, numbers)
	if err != nil {
		return err
	}
	heads, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (PullRequestHead, error) {
		head := PullRequestHead{Repo: repo.full, State: "open"}
		return head, row.Scan(&head.Number, &head.HeadSHA, &head.HeadRef, &head.BaseRef)
	})
	if err != nil {
		return err
	}
	return r.readHeadsFiles(ctx, repo, heads, postpone, cost)
}

// codeOwnersRequired is whether full's recorded rules require a code owner's review in review
// mode, false where no read recorded them.
func (r *WindowReconcile) codeOwnersRequired(ctx context.Context, full string) (bool, error) {
	var codeOwners bool
	var required []string
	switch err := r.pool.QueryRow(ctx, `
		select require_code_owner_review, required_checks from merge_window_repositories where repo = $1`, full).
		Scan(&codeOwners, &required); {
	case errors.Is(err, pgx.ErrNoRows):
		return false, nil
	case err != nil:
		return false, err
	}
	return codeOwners && !r.approvalCheck.CheckMode(required), nil
}

// readHeadsFiles reads the changed files of each of heads in turn (readPullFiles), each within
// windowFileReadTimeout, and wakes the evaluator when it recorded any, since the files table
// notifies nobody; it wakes it after the end of ctx too. A rate limit, or the end of ctx, ends the
// reads with that error; any other failure, a read its own bound cut short among them, leaves that
// pull request's files unread and goes on to the next. cost counts the lists recorded whole, those
// recorded unread (readPullFiles' capped), those whose read failed on its own, and those not read
// once a rate limit or the end of ctx stopped the reads, the one they cut among them, and keeps the
// longest time a read that recorded its list took, so windowFileReadTimeout can be checked against
// the lists it reads.
func (r *WindowReconcile) readHeadsFiles(ctx context.Context, repo windowRepo, heads []PullRequestHead, postpone *[]PullRequestHead, cost *windowPassCost) error {
	recorded := false
	var stop error
	for i, head := range heads {
		begin := r.clock.Now()
		stored, capped, err := r.readPullFiles(ctx, repo, head, postpone)
		if windowReadEnds(ctx, err) {
			cost.filesLeft += len(heads) - i
			stop = err
			break
		}
		if errors.Is(err, errWindowFileBootstrapBudgetSpent) {
			cost.filesLeft++
			continue
		}
		if err != nil {
			cost.filesFailed++
			r.logger.Warn("dispatch: merge window: read a pull request's files", "repo", repo.full, "number", head.Number, "head", head.HeadSHA, "error", err)
			continue
		}
		if !stored {
			continue
		}
		if capped {
			cost.filesCapped++
		} else {
			cost.filesRead++
		}
		cost.filesLongest = max(cost.filesLongest, r.clock.Now().Sub(begin))
		recorded = true
	}
	if recorded {
		writeCtx, cancel := r.clock.WithTimeout(context.WithoutCancel(ctx), time.Second)
		defer cancel()
		if _, err := r.pool.Exec(writeCtx, `select pg_notify($1, $2)`, mergewindow.MergeWindowChannel, repo.full); err != nil {
			r.logger.Warn("dispatch: merge window: wake the evaluator after the file reads", "repo", repo.full, "error", err)
			stop = errors.Join(stop, err)
		}
	}
	return stop
}

// windowReadEnds is whether err ends the reads at hand, a repository's read or its file reads: a
// rate limit, which the reads after it would meet too, or the end of ctx.
func windowReadEnds(ctx context.Context, err error) bool {
	_, limited := githubapp.AsRateLimit(err)
	return err != nil && (limited || ctx.Err() != nil)
}

// windowBlob is a CODEOWNERS path's object as GitHub answers it: null where the base holds nothing
// there, and a Typename other than Blob where it holds something other than a file.
type windowBlob struct {
	Typename    string  `json:"__typename"`
	Text        *string `json:"text"`
	IsTruncated bool    `json:"isTruncated"`
	IsBinary    bool    `json:"isBinary"`
}

// readCodeOwnersFile reads the first of windowCodeOwnersPaths that holds a file at base, in one
// query, as GitHub reads the file, with base's commit itself: a commit GitHub answers null, which
// is how a refused object reads too, is no read, never a base with no CODEOWNERS file. A file
// GitHub answers truncated, binary or with no text is none the window can read.
func (r *WindowReconcile) readCodeOwnersFile(ctx context.Context, repo windowRepo, base string, cost *windowPassCost) (WindowCodeOwners, error) {
	const blob = `__typename ...on Blob{text isTruncated isBinary}`
	query := `query($owner:String!,$name:String!,$root:String!,$a:String!,$b:String!,$c:String!){repository(owner:$owner,name:$name){` +
		`root:object(expression:$root){oid} a:object(expression:$a){` + blob + `} b:object(expression:$b){` + blob + `} c:object(expression:$c){` + blob + `}}rateLimit{cost}}`
	vars := map[string]any{"owner": repo.owner, "name": repo.name, "root": base}
	for i, path := range windowCodeOwnersPaths {
		vars[string(rune('a'+i))] = base + ":" + path
	}
	var data struct {
		Repository *struct {
			Root    *struct{ Oid string } `json:"root"`
			A, B, C *windowBlob
		} `json:"repository"`
	}
	if _, err := r.query(ctx, repo, query, vars, &data, cost); err != nil {
		return WindowCodeOwners{}, err
	}
	if data.Repository == nil {
		return WindowCodeOwners{}, fmt.Errorf("GitHub answered no repository %s", repo.gitHubName())
	}
	if data.Repository.Root == nil {
		return WindowCodeOwners{}, fmt.Errorf("GitHub answered no commit %s in %s", base, repo.gitHubName())
	}
	for i, found := range []*windowBlob{data.Repository.A, data.Repository.B, data.Repository.C} {
		if found == nil || found.Typename != "Blob" {
			continue
		}
		if found.IsTruncated || found.IsBinary || found.Text == nil {
			return WindowCodeOwners{}, fmt.Errorf("%s at %s is binary or too large to read", windowCodeOwnersPaths[i], base)
		}
		return WindowCodeOwners{Path: windowCodeOwnersPaths[i], Content: *found.Text}, nil
	}
	return WindowCodeOwners{}, nil
}

// readPullFiles reads head's changed files (ListPullRequestFiles) and records them at its head and
// base, a renamed file under both its paths, since its change touches both. A list as long as
// GitHub lists at most (PullRequestFilesMost) is whole only if GitHub's count equals the number
// of distinct files named. A count above that limit or a page too large even at the smaller
// page size is recorded as unread. Any other count mismatch records nothing, so a later read
// can try again. The follow-up pull request read must confirm the head and base before the list
// can be stored. The list counts as current only while it passes merge_window_current_file_lists
// (which fences base force pushes) and, if the facts have counts, matches changed_files, additions
// and deletions (windowFilesCounted). The whole read takes at most windowFileReadTimeout; one it
// cuts short records no list. capped is whether it recorded the list as unread. A read that fails
// on its own, its bound among the reasons but neither a rate limit nor the end of outer, records
// its failure at head's head and base (merge_window_file_failures), which puts that pull request
// behind those whose read never failed there (passFileHeads).
func (r *WindowReconcile) readPullFiles(outer context.Context, repo windowRepo, head PullRequestHead, postpone *[]PullRequestHead) (stored, capped bool, err error) {
	ctx, cancel := r.clock.WithTimeout(outer, windowFileReadTimeout)
	defer cancel()
	defer func() {
		if err != nil && !windowReadEnds(outer, err) && !errors.Is(err, errWindowFileBootstrapBudgetSpent) {
			if _, failureErr := r.pool.Exec(outer, `
				insert into merge_window_file_failures (repo, number, head_sha, base_ref, failed_at)
				values ($1, $2, $3, $4, clock_timestamp())
				on conflict (repo, number) do update set head_sha = excluded.head_sha, base_ref = excluded.base_ref,
					failed_at = excluded.failed_at`,
				repo.full, head.Number, head.HeadSHA, head.BaseRef); failureErr != nil {
				err = errors.Join(err, fmt.Errorf("record the failed read: %w", failureErr))
			}
		}
	}()
	// A force push during this read must fence the listing even if the head and base name
	// match at confirmation. Use the same database clock as the invalidation.
	var started time.Time
	var catchUp, current bool
	if err := r.pool.QueryRow(ctx, `
		select clock_timestamp(),
			exists (select from `+windowCurrentFiles+`
				where c.repo = $1 and c.number = $2 and c.head_sha = $3 and c.base_ref = $4 and `+windowFilesCounted+`),
			exists (select from (`+windowCatchUpFileLists+`) b
				where b.number = $2 and b.head_sha = $3 and b.base_ref = $4)`,
		repo.full, head.Number, head.HeadSHA, head.BaseRef).Scan(&started, &current, &catchUp); err != nil {
		return false, false, err
	}
	// Another reader may have repaired the selected list while this caller was queued.
	if current {
		return false, false, nil
	}
	if catchUp {
		if postpone != nil {
			*postpone = append(*postpone, head)
			return false, false, nil
		}
		ctx = githubapp.WithRESTRequestPermit(ctx, r.permitBootstrapFileRequest)
	}
	listed, err := ListPullRequestFiles(ctx, r.clock, r.github, repo.owner, repo.name, head.Number)
	var tooLarge *githubapp.PullRequestFilesPageTooLargeError
	pageTooLarge := errors.As(err, &tooLarge)
	if err != nil && !pageTooLarge {
		return false, false, err
	}
	token, err := r.github.RepositoryToken(ctx, repo.owner, repo.name)
	if err != nil {
		return false, false, err
	}
	pull, err := fetchPullRequestPayload(ctx, r.clock, r.github, token, repo.owner, repo.name, head.Number)
	if err != nil {
		return false, false, err
	}
	if pull.Head.SHA != head.HeadSHA || pull.Base.Ref != head.BaseRef {
		return false, false, fmt.Errorf("GitHub's #%d is at %s on %s after its files were listed, not at %s on %s", head.Number, pull.Head.SHA, pull.Base.Ref, head.HeadSHA, head.BaseRef)
	}
	unread := ""
	var files []string
	switch {
	case pageTooLarge:
		unread = fmt.Sprintf("a page of GitHub's file list passes the %d-byte bound", tooLarge.Limit)
	case len(listed) >= PullRequestFilesMost && pull.ChangedFiles > PullRequestFilesMost:
		unread = fmt.Sprintf("GitHub lists %d of its %d files, the most it lists", len(listed), pull.ChangedFiles)
	default:
		files = make([]string, 0, len(listed))
		for _, f := range listed {
			files = append(files, f.Filename)
		}
		slices.Sort(files)
		files = slices.Compact(files)
		if len(listed) >= PullRequestFilesMost && pull.ChangedFiles != len(files) {
			return false, false, fmt.Errorf("GitHub lists %d entries of #%d, the most it lists, naming %d files, and counts %d", len(listed), head.Number, len(files), pull.ChangedFiles)
		}
		named := len(files)
		for _, f := range listed {
			if f.PreviousFilename != "" {
				files = append(files, f.PreviousFilename)
			}
		}
		if len(files) > named {
			slices.Sort(files)
			files = slices.Compact(files)
		}
	}
	_, err = r.pool.Exec(ctx, `
		insert into pull_request_window_files (repo, number, head_sha, base_ref, files, unread, read_at, changed_files, additions, deletions)
		values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)
		on conflict (repo, number) do update set head_sha = excluded.head_sha, base_ref = excluded.base_ref,
			files = excluded.files, unread = excluded.unread, read_at = excluded.read_at,
			changed_files = excluded.changed_files, additions = excluded.additions, deletions = excluded.deletions`,
		repo.full, head.Number, head.HeadSHA, head.BaseRef, append([]string{}, files...), unread, started, pull.ChangedFiles, pull.Additions, pull.Deletions)
	return err == nil, unread != "", err
}

const (
	windowCurrentFiles = `merge_window_current_file_lists c
		join pull_request_window_files f on f.repo = c.repo and f.number = c.number
		left join pull_request_window_facts w on w.repo = c.repo and w.number = c.number`
	windowFilesCounted = `(w.changed_files is null or (f.changed_files is not distinct from w.changed_files
		and f.additions is not distinct from w.additions and f.deletions is not distinct from w.deletions))`
)

// readWindowCodeOwners adds to read, readWindow's answer for repo, the reconcile's last read of
// repo's code owners (WindowRead.CodeOwners, nil where none is recorded) and, to each of its pull
// requests, the files recorded at its head row's head and base (WindowPullRequest.files), each in
// a statement of its own, so it works on a transaction too.
func readWindowCodeOwners(ctx context.Context, q store.Queryer, read *WindowRead, repo string) error {
	var owners WindowCodeOwners
	switch err := q.QueryRow(ctx, `select path, content, unread from merge_window_code_owners where repo = $1`, repo).
		Scan(&owners.Path, &owners.Content, &owners.Unread); {
	case err == nil:
		read.CodeOwners = &owners
	case !errors.Is(err, pgx.ErrNoRows):
		return err
	}
	byNumber := make(map[int]int, len(read.PullRequests))
	for i, p := range read.PullRequests {
		byNumber[p.Head.Number] = i
	}
	rows, err := q.Query(ctx, `
		select c.number, c.head_sha, c.base_ref, c.files, c.unread from `+windowCurrentFiles+`
		join pull_request_heads h on lower(h.repo) = lower(c.repo) and h.number = c.number and h.state = 'open'
			and h.head_sha = c.head_sha and h.base_ref = c.base_ref
		where c.repo = $1 and `+windowFilesCounted, repo)
	if err != nil {
		return err
	}
	var number int
	var files []string
	var head, base, unread string
	_, err = pgx.ForEachRow(rows, []any{&number, &head, &base, &files, &unread}, func() error {
		if i, ok := byNumber[number]; ok {
			p := &read.PullRequests[i]
			if p.Head.HeadSHA != head || p.Head.BaseRef != base {
				return nil
			}
			p.files, p.filesUnread, p.filesRead = slices.Clone(files), unread, true
		}
		return nil
	})
	return err
}

// windowReviewsOf answers, for read, what each pull request's base requires of its reviews: the
// rules its repository's last complete read recorded (WindowRepository.Reviews), or
// mergewindow.UnreadReviewRules where no complete read of this release recorded them
// (WindowRepository.ReviewsRead), and, where they require a code owner's review in review mode,
// its sets of owners from the recorded CODEOWNERS file and the pull request's recorded files
// (mergewindow.CodeOwners.Sets), or mergewindow.UnreadCodeOwners where either is not read: no
// record, an unread record, or files not read at its head and base or unread. In check mode no
// owner is read (mergewindow.Ready reads no review there).
func windowReviewsOf(read WindowRead) func(mergewindow.PullRequest, WindowPullRequest) mergewindow.PullRequest {
	var rules mergewindow.ReviewRules
	var required []string
	if read.Repository != nil {
		rules, required = read.Repository.Reviews, read.Repository.RequiredChecks
	}
	if read.Repository != nil && !read.Repository.ReviewsRead {
		return func(pr mergewindow.PullRequest, _ WindowPullRequest) mergewindow.PullRequest {
			pr.ReviewRules = rules
			pr.Unread = append(slices.Clone(pr.Unread), mergewindow.UnreadReviewRules)
			slices.Sort(pr.Unread)
			return pr
		}
	}
	if !rules.CodeOwners || read.ApprovalCheck.CheckMode(required) {
		return func(pr mergewindow.PullRequest, _ WindowPullRequest) mergewindow.PullRequest {
			pr.ReviewRules = rules
			return pr
		}
	}
	recorded := read.CodeOwners != nil && read.CodeOwners.Unread == ""
	var owners mergewindow.CodeOwners
	if recorded {
		owners = mergewindow.ParseCodeOwners(read.CodeOwners.Content)
	}
	return func(pr mergewindow.PullRequest, p WindowPullRequest) mergewindow.PullRequest {
		pr.ReviewRules = rules
		if recorded && p.filesRead && p.filesUnread == "" {
			pr.CodeOwners = owners.Sets(p.files)
			return pr
		}
		pr.Unread = append(slices.Clone(pr.Unread), mergewindow.UnreadCodeOwners)
		slices.Sort(pr.Unread)
		return pr
	}
}
