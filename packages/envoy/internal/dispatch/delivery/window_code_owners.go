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
	// windowFileReadTimeout bounds one pull request's file read (readPullFiles) on the reconcile's
	// clock: the pages of its list and the read that confirms its head and base. A read it cuts
	// short records nothing, so that pull request alone keeps its code owners unread, and the reads
	// go on to the next. On 2026-12-20 a list near 3,000 files, GitHub's most, was 30 pages of
	// about 0.8 s each. A list that never fits, such as 300 pages of 10 files or pages GitHub
	// answers slowly, stays unread at that head; its attempt (merge_window_file_attempts) puts it
	// behind the pull requests not yet tried, so it costs each pass no more than one bound.
	windowFileReadTimeout = time.Minute
)

// WindowCodeOwners is the reconcile's last read of a repository's code owners
// (merge_window_code_owners): the CODEOWNERS file it found at the base's head, Path "" and Content
// "" where none exists. Unread says why it is no read, "" where it is one.
type WindowCodeOwners struct {
	Path, Content, Unread string
}

// readCodeOwners reads, for a repository whose rules require a code owner's review in review mode,
// the CODEOWNERS file at base, the base's head this pass read, and records it whole or as unread;
// a failed read keeps a whole read recorded at the same base, since the file there has not changed.
// It first forgets the files, and the file read attempts, of each pull request that is no longer
// open, whatever the rules. The pull requests' own changed files are read after every repository's
// read (readPassFiles).
func (r *WindowReconcile) readCodeOwners(ctx context.Context, repo windowRepo, base string, rules windowRulesRead, cost *windowPassCost) error {
	for _, table := range []string{"pull_request_window_files", "merge_window_file_attempts"} {
		if _, err := r.pool.Exec(ctx, `
			delete from `+table+` f where f.repo = $1
				and not exists (select from pull_request_heads h where lower(h.repo) = lower(f.repo) and h.number = f.number and h.state = 'open')`,
			repo.full); err != nil {
			return err
		}
	}
	if !rules.reviews.CodeOwners || r.approvalCheck.CheckMode(rules.required) {
		return nil
	}
	owners, err := r.readCodeOwnersFile(ctx, repo, base, cost)
	if windowReadEnds(ctx, err) {
		return err
	}
	if err != nil {
		r.logger.Warn("dispatch: merge window: read the CODEOWNERS file", "repo", repo.full, "base", base, "error", err)
		owners = WindowCodeOwners{Unread: err.Error()}
	}
	_, err = r.pool.Exec(ctx, `
		insert into merge_window_code_owners (repo, base_sha, path, content, unread, read_at)
		values ($1, $2, $3, $4, $5, clock_timestamp())
		on conflict (repo) do update set base_sha = excluded.base_sha, path = excluded.path, content = excluded.content,
			unread = excluded.unread, read_at = excluded.read_at
		where not (excluded.unread <> '' and merge_window_code_owners.unread = '' and merge_window_code_owners.base_sha = excluded.base_sha)`,
		repo.full, base, owners.Path, owners.Content, owners.Unread)
	return err
}

// readPassFiles reads, after every repository's read of a complete pass, the changed files of each
// pull request the window reads of full (ReadWindow) that has none recorded at its head and base,
// at most windowFileReads of them, where full's recorded rules require a code owner's review in
// review mode (readHeadsFiles): first those with no attempt at that head and base, in number
// order, then the least recently tried. It comes after those reads so that a backlog of file lists
// takes only the time they leave: a pull request the pass's end leaves unread keeps its code owners
// unread until a later read.
func (r *WindowReconcile) readPassFiles(ctx context.Context, full string, cost *windowPassCost) error {
	repo, err := settingRepo(full)
	if err != nil {
		return err
	}
	if required, err := r.codeOwnersRequired(ctx, full); err != nil || !required {
		return err
	}
	read, err := ReadWindow(ctx, r.pool, full)
	if err != nil {
		return err
	}
	rows, err := r.pool.Query(ctx, `select number, head_sha, base_ref, attempted_at from merge_window_file_attempts where repo = $1`, full)
	if err != nil {
		return err
	}
	type attempt struct {
		head, base string
		at         time.Time
	}
	attempts := map[int]attempt{}
	var number int
	var tried attempt
	if _, err := pgx.ForEachRow(rows, []any{&number, &tried.head, &tried.base, &tried.at}, func() error {
		attempts[number] = tried
		return nil
	}); err != nil {
		return err
	}
	type candidate struct {
		head  PullRequestHead
		tried *time.Time
	}
	var unread []candidate
	for _, p := range read.PullRequests {
		if p.filesRead {
			continue
		}
		c := candidate{head: p.Head}
		if a, ok := attempts[p.Head.Number]; ok && a.head == p.Head.HeadSHA && a.base == p.Head.BaseRef {
			c.tried = &a.at
		}
		unread = append(unread, c)
	}
	// ReadWindow answers in number order, which the stable sort keeps among equals.
	slices.SortStableFunc(unread, func(a, b candidate) int {
		switch {
		case a.tried == nil && b.tried == nil:
			return 0
		case a.tried == nil:
			return -1
		case b.tried == nil:
			return 1
		default:
			return a.tried.Compare(*b.tried)
		}
	})
	heads := make([]PullRequestHead, 0, min(len(unread), windowFileReads))
	for _, c := range unread[:min(len(unread), windowFileReads)] {
		heads = append(heads, c.head)
	}
	return r.readHeadsFiles(cost.requests.Observe(ctx, full), repo, heads, cost)
}

// readApprovedFiles reads, at a refresh, the changed files of each of numbers that its writers-only
// read just read (readDirect) and found approved by a writer at any commit, open, with none
// recorded at its head and base, where repo's recorded rules require a code owner's review in
// review mode (readHeadsFiles), so a new approval's code owners are read at that refresh rather
// than at the next complete pass.
func (r *WindowReconcile) readApprovedFiles(ctx context.Context, repo windowRepo, numbers []int, cost *windowPassCost) error {
	if required, err := r.codeOwnersRequired(ctx, repo.full); err != nil || !required {
		return err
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
	return r.readHeadsFiles(ctx, repo, heads, cost)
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
// windowFileReadTimeout and each after recording its attempt at its head and base, and wakes the
// evaluator when it recorded any, since the files table notifies nobody; it wakes it after the end
// of ctx too. A rate limit, or the end of ctx, ends the reads with that error; any other failure, a
// read the bound cut short among them, leaves that pull request's files unread and goes on to the
// next. cost counts the lists recorded, those left unread and those not reached.
func (r *WindowReconcile) readHeadsFiles(ctx context.Context, repo windowRepo, heads []PullRequestHead, cost *windowPassCost) error {
	recorded := false
	var err error
	for i, head := range heads {
		if _, err = r.pool.Exec(ctx, `
			insert into merge_window_file_attempts (repo, number, head_sha, base_ref, attempted_at)
			values ($1, $2, $3, $4, clock_timestamp())
			on conflict (repo, number) do update set head_sha = excluded.head_sha, base_ref = excluded.base_ref,
				attempted_at = excluded.attempted_at`,
			repo.full, head.Number, head.HeadSHA, head.BaseRef); err == nil {
			err = r.readPullFiles(ctx, repo, head)
		}
		if windowReadEnds(ctx, err) {
			cost.filesUnread++
			cost.filesLeft += len(heads) - i - 1
			break
		}
		if err != nil {
			cost.filesUnread++
			r.logger.Warn("dispatch: merge window: read a pull request's files", "repo", repo.full, "number", head.Number, "head", head.HeadSHA, "error", err)
			err = nil
			continue
		}
		cost.filesRead++
		recorded = true
	}
	if recorded {
		writeCtx, cancel := r.clock.WithTimeout(context.WithoutCancel(ctx), time.Second)
		defer cancel()
		if _, notifyErr := r.pool.Exec(writeCtx, `select pg_notify($1, $2)`, mergewindow.MergeWindowChannel, repo.full); notifyErr != nil {
			r.logger.Warn("dispatch: merge window: wake the evaluator after the file reads", "repo", repo.full, "error", notifyErr)
			err = errors.Join(err, notifyErr)
		}
	}
	return err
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
// base, a renamed file under both its paths, since its change touches both: or as unread where
// GitHub lists as many as it lists at most (PullRequestFilesMost), which may be a list it cut
// short, or where a successful page of the list passes the bound even at the smaller page size
// (*githubapp.PullRequestFilesPageTooLargeError), which the same list meets again at the same
// head. The listing answers for GitHub's current head, so the read records it only where a read of
// the pull request after it (GET /pulls/{number}) answers head's head and base; a failed read, or
// one at another head or base, records nothing, so a later read reads the files again. The whole
// read takes at most windowFileReadTimeout; one it cuts short records nothing.
func (r *WindowReconcile) readPullFiles(ctx context.Context, repo windowRepo, head PullRequestHead) error {
	ctx, cancel := r.clock.WithTimeout(ctx, windowFileReadTimeout)
	defer cancel()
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
		select f.number, f.files, f.unread from pull_request_window_files f
		join pull_request_heads h on lower(h.repo) = lower(f.repo) and h.number = f.number and h.state = 'open'
			and h.head_sha = f.head_sha and h.base_ref = f.base_ref
		where f.repo = $1`, repo)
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
