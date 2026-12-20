package delivery

// The merge window's read of the code owners of each pull request's change, for a repository
// whose rules require a code owner's review: the base's CODEOWNERS file, at a cold start's complete
// read and at the repair pass after a push to the base owes it a read (code_owners_owed,
// recordWindowPush), and each pull request's changed files, keyed by its head, its base and
// GitHub's counts of its change, read where none are recorded at those, at a repair pass and at the
// refresh that confirms its approval; and the snapshot's reading of them into each pull request's
// sets of owners (mergewindow.CodeOwners). The window reads no team's members, which needs an
// organization permission: GitHub's review decision answers for a set that names a team.

import (
	"context"
	"errors"
	"fmt"
	"slices"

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
// ends what was owed. Then it reads the changed files of each pull request the window reads
// (ReadWindow) that has none recorded at its head, base and counts (readPullFiles), at most
// windowFileReads of them. A rate limit, or the pass's deadline, ends the repository's read; any
// other failure leaves what it could not read unread and goes on. It first forgets the files of
// each pull request that is no longer open, whatever the rules.
func (r *WindowReconcile) readCodeOwners(ctx context.Context, repo windowRepo, base string, rules windowRulesRead, readFile bool, cost *windowPassCost) (fileRead bool, err error) {
	if _, err := r.pool.Exec(ctx, `
		delete from pull_request_window_files f where f.repo = $1
			and not exists (select from pull_request_heads h where lower(h.repo) = lower(f.repo) and h.number = f.number and h.state = 'open')`,
		repo.full); err != nil {
		return false, err
	}
	if !rules.reviews.CodeOwners || r.approvalCheck.CheckMode(rules.required) {
		return readFile, nil
	}
	if readFile {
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
		fileRead = owners.Unread == ""
	}
	read, err := ReadWindow(ctx, r.pool, repo.full)
	if err != nil {
		return fileRead, err
	}
	reads := 0
	for _, p := range read.PullRequests {
		if p.filesRead {
			continue
		}
		if reads == windowFileReads {
			break
		}
		reads++
		if err := r.readPullFiles(ctx, repo, p.Head); windowReadEnds(ctx, err) {
			return fileRead, err
		} else if err != nil {
			r.logger.Warn("dispatch: merge window: read a pull request's files", "repo", repo.full, "number", p.Head.Number, "head", p.Head.HeadSHA, "error", err)
		}
	}
	return fileRead, nil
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
				left join pull_request_window_facts w on w.repo = f.repo and w.number = f.number
				where f.repo = $1 and f.number = h.number and f.head_sha = h.head_sha and f.base_ref = h.base_ref and `+windowFilesCounted+`)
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
// one at another head or base, records nothing, so a later read reads the files again. That read's
// counts of the change (changed_files, additions, deletions) are recorded with the files: the
// file list moves with the merge base, so the files count as read only while a pull_request body
// gives the same counts (windowFilesCounted).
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
		insert into pull_request_window_files (repo, number, head_sha, base_ref, files, unread, read_at, changed_files, additions, deletions)
		values ($1, $2, $3, $4, $5, $6, clock_timestamp(), $7, $8, $9)
		on conflict (repo, number) do update set head_sha = excluded.head_sha, base_ref = excluded.base_ref,
			files = excluded.files, unread = excluded.unread, read_at = excluded.read_at,
			changed_files = excluded.changed_files, additions = excluded.additions, deletions = excluded.deletions`,
		repo.full, head.Number, head.HeadSHA, head.BaseRef, append([]string{}, files...), unread, pull.ChangedFiles, pull.Additions, pull.Deletions)
	return err
}

// windowFilesCounted is the SQL test that the files row f was read at the counts of the change
// that the pull request's facts w hold from its last pull_request body: any counts where the facts
// hold none, as after an event that carried no body.
const windowFilesCounted = `(w.changed_files is null or (f.changed_files is not distinct from w.changed_files
	and f.additions is not distinct from w.additions and f.deletions is not distinct from w.deletions))`

// readWindowCodeOwners adds to read, readWindow's answer for repo, the reconcile's last read of
// repo's code owners (WindowRead.CodeOwners, nil where none is recorded) and, to each of its pull
// requests, the files recorded at its head row's head and base and at the counts its facts hold
// (windowFilesCounted; WindowPullRequest.files), each in a statement of its own, so it works on a
// transaction too.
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
		select f.number, f.files, f.unread from pull_request_window_files f
		join pull_request_heads h on lower(h.repo) = lower(f.repo) and h.number = f.number and h.state = 'open'
			and h.head_sha = f.head_sha and h.base_ref = f.base_ref
		left join pull_request_window_facts w on w.repo = f.repo and w.number = f.number
		where f.repo = $1 and `+windowFilesCounted, repo)
	if err != nil {
		return err
	}
	var number int
	var files []string
	var unread string
	_, err = pgx.ForEachRow(rows, []any{&number, &files, &unread}, func() error {
		if i, ok := byNumber[number]; ok {
			p := &read.PullRequests[i]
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
