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
	// about 0.8 s each. It is below windowFileReadsLeast, the least time a pass's file reads have,
	// so the first read of every pass meets its own bound before their end: a list that never fits,
	// such as 300 pages of 10 files or pages GitHub answers slowly, then records its failed read
	// (merge_window_file_failures) and goes behind the pull requests whose read never failed at their
	// head, rather than taking the whole of the file reads' time in every pass.
	windowFileReadTimeout = 40 * time.Second
)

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

// pruneWindowFiles forgets the files, and the failed file reads, of each pull request of repo that
// is no longer open, whatever the rules.
func (r *WindowReconcile) pruneWindowFiles(ctx context.Context, repo windowRepo) error {
	if _, err := r.pool.Exec(ctx, `
		delete from pull_request_window_files f where f.repo = $1
			and not exists (select from pull_request_heads h where lower(h.repo) = lower(f.repo) and h.number = f.number and h.state = 'open')`,
		repo.full); err != nil {
		return err
	}
	_, err := r.pool.Exec(ctx, `
		delete from merge_window_file_failures f where f.repo = $1
			and not exists (select from pull_request_heads h where lower(h.repo) = lower(f.repo) and h.number = f.number and h.state = 'open')`,
		repo.full)
	return err
}

// windowFileTarget names the pull requests of one repository whose changed files a pass's one file
// step reads (readPassFiles): every pull request the window reads where the pass read the
// repository whole (all), and otherwise the pull requests the pass read by name (numbers). Each
// path of a pass that reads pull requests adds its own to the pass's set (WindowReconcile.sweep);
// no path reads files of its own.
type windowFileTarget struct {
	full    string
	all     bool
	numbers []int
}

// readPassFiles is a pass's one file step: after every repository's read, it reads the changed
// files of the pull requests of targets, the set the pass's reads built, in their order
// (passFileHeads, readHeadsFiles). It first chooses each target's pull requests, within
// windowFileChooseTimeout, so cost counts those of a repository the end of the reads left
// unreached among those not read, and the time the choosing took; then it reads until the later of
// passEnd, the pass's deadline, and windowFileReadsLeast from the end of the choosing. outer, the
// pass's context before its deadline, bounds both, so a repository read that took the whole pass
// still leaves them time, and the choosing takes none of the reads' least time. Their end is no
// failure, nor is the choosing's; any other error is the repository's, named for its changed files.
func (r *WindowReconcile) readPassFiles(outer context.Context, passEnd time.Time, targets []windowFileTarget, cost *windowPassCost) []error {
	if len(targets) == 0 {
		return nil
	}
	type chosen struct {
		repo  windowRepo
		heads []PullRequestHead
	}
	var batches []chosen
	var errs []error
	start := r.clock.Now()
	choose, cancelChoose := r.clock.WithTimeout(outer, windowFileChooseTimeout)
	var unchosen []string
	for _, target := range targets {
		if r.fileChoosing != nil {
			r.fileChoosing()
		}
		repo, heads, err := r.passFileHeads(choose, target)
		if err != nil {
			if choose.Err() == nil {
				errs = append(errs, fmt.Errorf("merge window %s: changed files: %w", target.full, err))
			} else {
				unchosen = append(unchosen, target.full)
			}
			continue
		}
		batches = append(batches, chosen{repo, heads})
	}
	if len(unchosen) > 0 {
		r.logger.Warn("dispatch: merge window: the choosing of the file reads ran out of its time; these repositories' files wait for the next pass",
			"repositories", unchosen, "bound", windowFileChooseTimeout)
	}
	cancelChoose()
	if r.filesChosen != nil {
		r.filesChosen()
	}
	now := r.clock.Now()
	cost.filesChoosing = now.Sub(start)
	end := passEnd
	if least := now.Add(windowFileReadsLeast); least.After(end) {
		end = least
	}
	ctx, cancel := r.clock.WithDeadline(outer, end)
	defer cancel()
	for i, b := range batches {
		if ctx.Err() != nil {
			for _, rest := range batches[i:] {
				cost.filesLeft += len(rest.heads)
			}
			break
		}
		if err := r.readHeadsFiles(cost.requests.Observe(ctx, b.repo.full), b.repo, b.heads, cost); err != nil && ctx.Err() == nil {
			errs = append(errs, fmt.Errorf("merge window %s: changed files: %w", b.repo.full, err))
		}
	}
	return errs
}

// passFileHeads chooses the pull requests of target whose changed files a pass reads: each the
// window reads (ReadWindow) with none recorded at its head and base, of every pull request where
// target reads the repository whole and of target's numbers otherwise, at most windowFileReads of
// them, where the repository's recorded rules require a code owner's review in review mode; first
// those whose own read never failed at that head and base, in number order, then the least
// recently failed (merge_window_file_failures). A pull request the end of the reads leaves unread
// keeps its code owners unread until a later read, and its place.
func (r *WindowReconcile) passFileHeads(ctx context.Context, target windowFileTarget) (windowRepo, []PullRequestHead, error) {
	full := target.full
	repo, err := settingRepo(full)
	if err != nil {
		return repo, nil, err
	}
	if required, err := r.codeOwnersRequired(ctx, full); err != nil || !required {
		return repo, nil, err
	}
	read, err := ReadWindow(ctx, r.pool, full)
	if err != nil {
		return repo, nil, err
	}
	rows, err := r.pool.Query(ctx, `select number, head_sha, base_ref, failed_at from merge_window_file_failures where repo = $1`, full)
	if err != nil {
		return repo, nil, err
	}
	type at struct {
		number     int
		head, base string
	}
	failed := map[at]time.Time{}
	var key at
	var when time.Time
	if _, err := pgx.ForEachRow(rows, []any{&key.number, &key.head, &key.base, &when}, func() error {
		failed[key] = when
		return nil
	}); err != nil {
		return repo, nil, err
	}
	var unread []PullRequestHead
	for _, p := range read.PullRequests {
		if !p.filesRead && (target.all || slices.Contains(target.numbers, p.Head.Number)) {
			unread = append(unread, p.Head)
		}
	}
	// The zero time, no failed read at that head and base, sorts first; ReadWindow answers in number
	// order, which the stable sort keeps among equals.
	slices.SortStableFunc(unread, func(a, b PullRequestHead) int {
		return failed[at{a.Number, a.HeadSHA, a.BaseRef}].Compare(failed[at{b.Number, b.HeadSHA, b.BaseRef}])
	})
	return repo, unread[:min(len(unread), windowFileReads)], nil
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
// windowFileReadTimeout, and wakes the evaluator when it recorded any, since the files table
// notifies nobody; it wakes it after the end of ctx too. A rate limit, or the end of ctx, ends the
// reads with that error; any other failure, a read its own bound cut short among them, leaves that
// pull request's files unread and goes on to the next. cost counts the lists recorded whole, those
// recorded unread (readPullFiles' capped), those whose read failed on its own, and those not read
// once a rate limit or the end of ctx stopped the reads, the one they cut among them.
func (r *WindowReconcile) readHeadsFiles(ctx context.Context, repo windowRepo, heads []PullRequestHead, cost *windowPassCost) error {
	recorded := false
	var stop error
	for i, head := range heads {
		capped, err := r.readPullFiles(ctx, repo, head)
		if windowReadEnds(ctx, err) {
			cost.filesLeft += len(heads) - i
			stop = err
			break
		}
		if err != nil {
			cost.filesFailed++
			r.logger.Warn("dispatch: merge window: read a pull request's files", "repo", repo.full, "number", head.Number, "head", head.HeadSHA, "error", err)
			continue
		}
		if capped {
			cost.filesCapped++
		} else {
			cost.filesRead++
		}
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
// base, a renamed file under both its paths, since its change touches both: or as unread where
// GitHub lists as many as it lists at most (PullRequestFilesMost), which may be a list it cut
// short, or where a successful page of the list passes the bound even at the smaller page size
// (*githubapp.PullRequestFilesPageTooLargeError), which the same list meets again at the same
// head. The listing answers for GitHub's current head, so the read records it only where a read of
// the pull request after it (GET /pulls/{number}) answers head's head and base; a failed read, or
// one at another head or base, records nothing, so a later read reads the files again. That read's
// counts of the change (changed_files, additions, deletions) are recorded with the files: the file
// list moves with the merge base, so the files count as read only while a pull_request body gives
// the same counts (windowFilesCounted). The whole read takes at most windowFileReadTimeout; one it
// cuts short records no list. capped is whether it recorded the list as unread. A read that fails
// on its own, its bound among the reasons but neither a rate limit nor the end of outer, records
// its failure at head's head and base (merge_window_file_failures), which puts that pull request
// behind those whose read never failed there (passFileHeads).
func (r *WindowReconcile) readPullFiles(outer context.Context, repo windowRepo, head PullRequestHead) (capped bool, err error) {
	ctx, cancel := r.clock.WithTimeout(outer, windowFileReadTimeout)
	defer cancel()
	defer func() {
		if err != nil && !windowReadEnds(outer, err) {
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
	listed, err := ListPullRequestFiles(ctx, r.clock, r.github, repo.owner, repo.name, head.Number)
	var tooLarge *githubapp.PullRequestFilesPageTooLargeError
	pageTooLarge := errors.As(err, &tooLarge)
	if err != nil && !pageTooLarge {
		return false, err
	}
	token, err := r.github.RepositoryToken(ctx, repo.owner, repo.name)
	if err != nil {
		return false, err
	}
	pull, err := fetchPullRequestPayload(ctx, r.clock, r.github, token, repo.owner, repo.name, head.Number)
	if err != nil {
		return false, err
	}
	if pull.Head.SHA != head.HeadSHA || pull.Base.Ref != head.BaseRef {
		return false, fmt.Errorf("GitHub's #%d is at %s on %s after its files were listed, not at %s on %s", head.Number, pull.Head.SHA, pull.Base.Ref, head.HeadSHA, head.BaseRef)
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
	return unread != "", err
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
