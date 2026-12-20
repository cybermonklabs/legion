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
	"maps"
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

// windowFileReads bounds the pull requests whose changed files one complete pass reads, as
// windowHeadReads bounds its head reads: a pull request past it keeps its code owners unread until
// a later pass, or the refresh that confirms its approval, reads them.
const windowFileReads = 100

// windowFilesMaxAge is how old a pull request's recorded files get, from the time the stored list
// was read (pull_request_window_files.read_at), before a complete pass may list them again while
// its head and base branch stand (listOldFiles). It is the age at which a row becomes a candidate,
// not a bound on how stale a row gets, nor a time from the move of the base: a row waits past it
// until one of the pass's windowAgedFileReads slots reaches it. GitHub lists the files against the
// merge base of the head and the base branch, which moves under an unchanged head when the base is
// force-pushed (a stacked base rebased) or takes in the head's commits by an ordinary merge; the
// row, keyed by head and base branch, stays the window's answer until it is listed again. Reading
// that move from GitHub's events is the merge window's event consumer's work (INFRA-3663, section
// 5.1), not this read's. The base branch's head commit is no key: some 80 to 120 commits a day on
// cybermonklabs/legion's main would list some 500 rows again several times an hour. Neither are
// GitHub's counts of the change on the window's list read, which cost 4 to 7 s more for each page
// of 100 pull requests GitHub has not computed them for.
const windowFilesMaxAge = 6 * time.Hour

// windowAgedFileReads bounds the rows older than windowFilesMaxAge one complete pass lists again,
// across all its repositories (listOldFiles); each repository's read lists at most windowFileReads
// of its own missing and stale rows besides. The pass's time is the limit: complete passes ran
// 3m38s to 3m58s of their four minutes on 2026-12-20, and a listing takes some 0.6 s, so ten add
// some 6 s. Ten a pass, a pass every five minutes, cover the some 7.4 a pass legion's 530 or so
// rows need to be listed again about every windowFilesMaxAge in the steady state; a backlog of 530
// rows that become candidates together, as after a deploy, takes at least 53 passes, some four and
// a half hours, and more where a listing fails or the pass runs out of time.
const windowAgedFileReads = 10

// windowAgedRetryAfter is how long a row whose listing as an old row failed, for any reason but a
// rate limit or the pass's deadline, waits before a pass lists it as an old row again
// (listOldFiles), so a row GitHub keeps refusing does not hold the windowAgedFileReads slots from
// the rows behind it.
const windowAgedRetryAfter = time.Hour

// windowOldFiles is a pull request whose recorded files answer for its head row, a candidate of
// listOldFiles: its repository, its head row, when its files were recorded, by the database's
// clock (pull_request_window_files.read_at), and started, the database's clock when its
// repository's read of this pass began (its queue read's), which listOldFiles measures the row's
// age against.
type windowOldFiles struct {
	repo            windowRepo
	head            PullRequestHead
	readAt, started time.Time
}

// windowOldFilesKey is the row a listing of an old row failed for: its repository, number, head and
// base branch.
type windowOldFilesKey struct {
	repo, head, base string
	number           int
}

// WindowCodeOwners is the reconcile's last read of a repository's code owners
// (merge_window_code_owners): the CODEOWNERS file it found at the base's head, Path "" and Content
// "" where none exists. Unread says why it is no read, "" where it is one.
type WindowCodeOwners struct {
	Path, Content, Unread string
}

// readCodeOwners reads, for a repository whose rules require a code owner's review in review mode,
// the CODEOWNERS file at base, the base's head this pass read, and records it whole or as unread;
// a failed read keeps a whole read recorded at the same base, since the file there has not changed.
// Then it reads the changed files of each pull request the window reads (ReadWindow) that has none
// recorded at its head and base (readPullFiles), at most windowFileReads of them, and answers each
// whose recorded files answer for its head row, with when they were recorded and started, when the
// repository's read began by the database's clock, for the pass's listing of the old rows after
// every repository's read (listOldFiles); it asks nothing more of the clock, so the old rows cost
// the required read no query that could fail it. A rate limit, or the pass's deadline, ends the
// repository's read; any other failure leaves what it could not read unread and goes on. It first
// forgets the files of each pull request that is no longer open, whatever the rules.
func (r *WindowReconcile) readCodeOwners(ctx context.Context, repo windowRepo, base string, started time.Time, rules windowRulesRead, cost *windowPassCost) ([]windowOldFiles, error) {
	if _, err := r.pool.Exec(ctx, `
		delete from pull_request_window_files f where f.repo = $1
			and not exists (select from pull_request_heads h where lower(h.repo) = lower(f.repo) and h.number = f.number and h.state = 'open')`,
		repo.full); err != nil {
		return nil, err
	}
	if !rules.reviews.CodeOwners || r.approvalCheck.CheckMode(rules.required) {
		return nil, nil
	}
	owners, err := r.readCodeOwnersFile(ctx, repo, base, cost)
	if windowReadEnds(ctx, err) {
		return nil, err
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
		return nil, err
	}
	read, err := ReadWindow(ctx, r.pool, repo.full)
	if err != nil {
		return nil, err
	}
	var unread []PullRequestHead
	var current []windowOldFiles
	for _, p := range read.PullRequests {
		if !p.filesRead {
			unread = append(unread, p.Head)
			continue
		}
		current = append(current, windowOldFiles{repo: repo, head: p.Head, readAt: p.filesReadAt, started: started})
	}
	for _, head := range unread[:min(len(unread), windowFileReads)] {
		if err := r.readPullFiles(ctx, repo, head); windowReadEnds(ctx, err) {
			return nil, err
		} else if err != nil {
			r.logger.Warn("dispatch: merge window: read a pull request's files", "repo", repo.full, "number", head.Number, "head", head.HeadSHA, "error", err)
		}
	}
	return current, nil
}

// listOldFiles lists again, after every repository's complete read of a pass and with the time the
// pass has left, at most windowAgedFileReads of the rows older than windowFilesMaxAge among
// current, the rows whose files answer for their head rows that the repositories whose reads
// succeeded answered (readCodeOwners), the oldest first across all of them, skipping each whose
// listing as an old row failed less than windowAgedRetryAfter before on this process, and wakes
// the evaluator for each repository it recorded a row of, since the files table notifies nobody.
// A row's age is measured against the time its repository's read began, by the database's clock
// that read_at is stamped by: a time the read already holds, at most a pass old, so the stage asks
// the clock nothing, and a row becomes a candidate at most a pass later than against a fresh
// reading, against six hours. It runs after the mergeability repair, which repairs an answer a
// verdict may hold wrong now, where an old row is a list that is most likely still right. A rate
// limit or the pass's deadline ends it; nothing it meets fails the pass or any repository's read,
// whose records are written already, and it logs its own line. The failed listings it remembers
// live on this process alone: a process that takes the lease over tries such a row once more
// before it waits, which costs at most windowAgedFileReads listings a handoff.
//
// Three limits are known. A listing the deadline cuts short records no failure, so that row goes
// first again at the next pass. The stage does not give way when the repair has another batch
// ready (mergeableMore): that batch waits for the next attempt, after this stage. The wake is best
// effort: it is sent after the rows commit, with a second of its own past the deadline, and a
// wake that fails leaves those rows to the evaluator's next wake or timed pass.
func (r *WindowReconcile) listOldFiles(ctx context.Context, current []windowOldFiles, cost *windowPassCost) {
	begin := r.clock.Now()
	for key, failed := range r.oldFilesFailed {
		if begin.Sub(failed) >= windowAgedRetryAfter {
			delete(r.oldFilesFailed, key)
		}
	}
	aged := slices.DeleteFunc(current, func(old windowOldFiles) bool { return !old.readAt.Before(old.started.Add(-windowFilesMaxAge)) })
	slices.SortStableFunc(aged, func(a, b windowOldFiles) int { return a.readAt.Compare(b.readAt) })
	listed, recorded, waiting := 0, 0, 0
	wake := map[string]bool{}
	var err error
	for _, old := range aged {
		if listed == windowAgedFileReads {
			break
		}
		key := windowOldFilesKey{repo: old.repo.full, number: old.head.Number, head: old.head.HeadSHA, base: old.head.BaseRef}
		if _, failed := r.oldFilesFailed[key]; failed {
			waiting++
			continue
		}
		if err = ctx.Err(); err != nil {
			break
		}
		listed++
		readErr := r.readPullFiles(cost.requests.Observe(ctx, old.repo.full), old.repo, old.head)
		if windowReadEnds(ctx, readErr) {
			err = readErr
			break
		}
		if readErr != nil {
			if r.oldFilesFailed == nil {
				r.oldFilesFailed = map[windowOldFilesKey]time.Time{}
			}
			r.oldFilesFailed[key] = r.clock.Now()
			r.logger.Warn("dispatch: merge window: read a pull request's files", "repo", old.repo.full, "number", old.head.Number, "head", old.head.HeadSHA, "error", readErr)
			continue
		}
		recorded++
		wake[old.repo.full] = true
	}
	if len(wake) > 0 {
		// The wake goes out whether or not the deadline has passed: the rows are recorded.
		wakeCtx, cancel := r.clock.WithTimeout(context.WithoutCancel(ctx), time.Second)
		defer cancel()
		for _, repo := range slices.Sorted(maps.Keys(wake)) {
			if _, notifyErr := r.pool.Exec(wakeCtx, `select pg_notify($1, $2)`, mergewindow.MergeWindowChannel, repo); notifyErr != nil {
				err = errors.Join(err, notifyErr)
			}
		}
	}
	r.logger.Info("dispatch: merge window old file listings", "candidates", len(aged), "listed", listed, "recorded", recorded,
		"waiting", waiting, "error", err, "wall", r.clock.Now().Sub(begin))
}

// readApprovedFiles reads, at a refresh, the changed files of each of numbers that its writers-only
// read just read (readDirect) and found approved by a writer at any commit, open, with none
// recorded at its head and base, where repo's recorded rules require a code owner's review in
// review mode (readPullFiles), so a new approval's code owners are read at that refresh rather
// than at the next complete pass. It wakes the evaluator when it recorded any, since the files
// table notifies nobody. A rate limit, or the end of ctx, ends its reads.
func (r *WindowReconcile) readApprovedFiles(ctx context.Context, repo windowRepo, numbers []int) error {
	var codeOwners bool
	var required []string
	switch err := r.pool.QueryRow(ctx, `
		select require_code_owner_review, required_checks from merge_window_repositories where repo = $1`, repo.full).
		Scan(&codeOwners, &required); {
	case errors.Is(err, pgx.ErrNoRows):
		return nil
	case err != nil:
		return err
	}
	if !codeOwners || r.approvalCheck.CheckMode(required) {
		return nil
	}
	rows, err := r.pool.Query(ctx, `
		select h.number, h.head_sha, h.head_ref, h.base_ref from pull_request_heads h
		where lower(h.repo) = lower($1) and h.number = any($2) and h.state = 'open'
			and exists (select from pull_request_reviews r where r.repo = $1 and r.number = h.number and r.state = 'APPROVED' and r.write_access)
			and not exists (select from pull_request_window_files f
				where f.repo = $1 and f.number = h.number and f.head_sha = h.head_sha and f.base_ref = h.base_ref)
		order by h.number`, repo.full, numbers)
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
	recorded := false
	for _, head := range heads {
		err := r.readPullFiles(ctx, repo, head)
		if windowReadEnds(ctx, err) {
			return err
		}
		if err != nil {
			r.logger.Warn("dispatch: merge window: read a pull request's files", "repo", repo.full, "number", head.Number, "head", head.HeadSHA, "error", err)
			continue
		}
		recorded = true
	}
	if recorded {
		_, err = r.pool.Exec(ctx, `select pg_notify($1, $2)`, mergewindow.MergeWindowChannel, repo.full)
	}
	return err
}

// windowReadEnds is whether err ends the repository's read: a rate limit, which the reads after
// it would meet too, or the end of ctx.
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
// base, a renamed file under both its paths, since its change touches both: or as unread where
// GitHub lists as many as it lists at most (PullRequestFilesMost), which may be a list it cut
// short, or where a successful page of the list passes the bound even at the smaller page size
// (*githubapp.PullRequestFilesPageTooLargeError), which the same list meets again at the same
// head. The listing answers for GitHub's current head, so the read records it only where a read of
// the pull request after it (GET /pulls/{number}) answers head's head and base; a failed read, or
// one at another head or base, records nothing, so a later read reads the files again.
func (r *WindowReconcile) readPullFiles(ctx context.Context, repo windowRepo, head PullRequestHead) error {
	listed, err := ListPullRequestFiles(ctx, r.clock, r.github, repo.owner, repo.name, head.Number)
	var tooLarge *githubapp.PullRequestFilesPageTooLargeError
	pageTooLarge := errors.As(err, &tooLarge)
	if err != nil && !pageTooLarge {
		return err
	}
	token, err := r.github.RepositoryToken(ctx, repo.owner, repo.name)
	if err != nil {
		return err
	}
	pull, err := fetchPullRequestPayload(ctx, r.clock, r.github, token, repo.owner, repo.name, head.Number)
	if err != nil {
		return err
	}
	if pull.Head.SHA != head.HeadSHA || pull.Base.Ref != head.BaseRef {
		return fmt.Errorf("GitHub's #%d is at %s on %s after its files were listed, not at %s on %s", head.Number, pull.Head.SHA, pull.Base.Ref, head.HeadSHA, head.BaseRef)
	}
	var files []string
	unread := ""
	switch {
	case pageTooLarge:
		unread = fmt.Sprintf("a page of GitHub's file list passes the %d-byte bound", tooLarge.Limit)
	case len(listed) >= PullRequestFilesMost:
		unread = fmt.Sprintf("GitHub lists %d files, the most it lists", len(listed))
	default:
		for _, f := range listed {
			files = append(files, f.Filename)
			if f.PreviousFilename != "" {
				files = append(files, f.PreviousFilename)
			}
		}
		slices.Sort(files)
		files = slices.Compact(files)
	}
	_, err = r.pool.Exec(ctx, `
		insert into pull_request_window_files (repo, number, head_sha, base_ref, files, unread, read_at)
		values ($1, $2, $3, $4, $5, $6, clock_timestamp())
		on conflict (repo, number) do update set head_sha = excluded.head_sha, base_ref = excluded.base_ref,
			files = excluded.files, unread = excluded.unread, read_at = excluded.read_at`,
		repo.full, head.Number, head.HeadSHA, head.BaseRef, append([]string{}, files...), unread)
	return err
}

// readWindowCodeOwners adds to read, readWindow's answer for repo, the reconcile's last read of
// repo's code owners (WindowRead.CodeOwners, nil where none is recorded) and, to each of its pull
// requests, the files recorded at its head row's head and base and when they were recorded
// (WindowPullRequest.files), each in a statement of its own, so it works on a transaction too.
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
		select f.number, f.files, f.unread, f.read_at from pull_request_window_files f
		join pull_request_heads h on lower(h.repo) = lower(f.repo) and h.number = f.number and h.state = 'open'
			and h.head_sha = f.head_sha and h.base_ref = f.base_ref
		where f.repo = $1`, repo)
	if err != nil {
		return err
	}
	var number int
	var files []string
	var unread string
	var readAt time.Time
	_, err = pgx.ForEachRow(rows, []any{&number, &files, &unread, &readAt}, func() error {
		if i, ok := byNumber[number]; ok {
			p := &read.PullRequests[i]
			p.files, p.filesUnread, p.filesRead, p.filesReadAt = slices.Clone(files), unread, true, readAt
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
