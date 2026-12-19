package delivery

// The merge window's read of the code owners of each pull request's change, for a repository
// whose rules require a code owner's review: the CODEOWNERS file of each base branch a pull request
// targets, the one GitHub takes the pull request's code owners from, at each complete pass
// (window_reconcile.go) and at the refresh that confirms an approval on a branch with none read;
// each pull request's changed files, at a complete pass and at that refresh; and the snapshot's
// reading of them into each pull request's sets of owners (mergewindow.CodeOwners). The window
// reads no team's members, which needs an organization permission: GitHub's review decision
// answers for a set that names a team.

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

// windowCodeOwnersBases bounds the base branches whose CODEOWNERS file one query reads: each asks
// GitHub for four objects, the branch's head and the file at each of windowCodeOwnersPaths.
const windowCodeOwnersBases = 25

// WindowCodeOwners is the reconcile's last read of one base branch's code owners
// (merge_window_base_code_owners): the CODEOWNERS file it found at the branch's head, Path "" and
// Content "" where none exists. Unread says why it is no read, "" where it is one.
type WindowCodeOwners struct {
	Path, Content, Unread string
}

// readCodeOwners reads, for a repository whose rules require a code owner's review in review mode,
// the CODEOWNERS file of each base branch windowBases names for the pull requests the window reads
// (ReadWindow), the default branch, branch, at base, the head this pass read (readBaseCodeOwners),
// and forgets the read of every other branch. Then it reads the changed files of each of those
// pull requests that has none recorded at its head and base (readPullFiles), at most
// windowFileReads of them. A rate limit, or the pass's deadline, ends the repository's read; any
// other failure leaves what it could not read unread and goes on. It first forgets the files of
// each pull request that is no longer open, whatever the rules.
func (r *WindowReconcile) readCodeOwners(ctx context.Context, repo windowRepo, branch, base string, rules windowRulesRead, cost *windowPassCost) error {
	if _, err := r.pool.Exec(ctx, `
		delete from pull_request_window_files f where f.repo = $1
			and not exists (select from pull_request_heads h where lower(h.repo) = lower(f.repo) and h.number = f.number and h.state = 'open')`,
		repo.full); err != nil {
		return err
	}
	if !rules.reviews.CodeOwners || r.approvalCheck.CheckMode(rules.required) {
		return nil
	}
	read, err := ReadWindow(ctx, r.pool, repo.full)
	if err != nil {
		return err
	}
	bases := windowBases(read, branch, base)
	if err := r.readBaseCodeOwners(ctx, repo, bases, cost); err != nil {
		return err
	}
	if _, err := r.pool.Exec(ctx, `delete from merge_window_base_code_owners where repo = $1 and base_ref <> all($2)`,
		repo.full, slices.Collect(maps.Keys(bases))); err != nil {
		return err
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
			return err
		} else if err != nil {
			r.logger.Warn("dispatch: merge window: read a pull request's files", "repo", repo.full, "number", p.Head.Number, "head", p.Head.HeadSHA, "error", err)
		}
	}
	return nil
}

// windowBases is each base branch whose CODEOWNERS file gives the code owners of a pull request
// read answers, by its name, with the head the window holds of it: the default branch, branch, at
// base, whether or not a pull request targets it, and each other base branch at the head of the
// open pull request a chain steps onto there (WindowPullRequest.SelectedLayer), whose head branch
// it is, or "" where read holds no such pull request, so that only GitHub knows the branch's head.
func windowBases(read WindowRead, branch, base string) map[string]string {
	layers := map[string]string{}
	for _, p := range read.PullRequests {
		if p.SelectedLayer {
			layers[p.Head.HeadRef] = p.Head.HeadSHA
		}
	}
	bases := map[string]string{branch: base}
	for _, p := range read.PullRequests {
		if ref := p.Head.BaseRef; ref != branch {
			bases[ref] = layers[ref]
		}
	}
	return bases
}

// windowBase is a base branch, ref, and the head the window holds of it, "" where it holds none.
type windowBase struct{ ref, head string }

// readBaseCodeOwners reads the CODEOWNERS file of each of bases, a branch's name and the head the
// window holds of it (windowBases), that has no whole read recorded at that head, in queries of at
// most windowCodeOwnersBases branches (readCodeOwnersFiles), and records each answer, whole or
// unread, as the branch's last read (merge_window_base_code_owners). A file at a commit never
// changes, so a whole read stands while its branch stays at that head, and a branch costs a read
// only when its head moves. A branch whose head the window does not hold is read at each call, at
// the head GitHub answers. A query that fails leaves each of its branches unread with the failure,
// even one with a whole read at an older head, since the file there may have changed; a rate
// limit, or the end of ctx, ends the reads there.
func (r *WindowReconcile) readBaseCodeOwners(ctx context.Context, repo windowRepo, bases map[string]string, cost *windowPassCost) error {
	rows, err := r.pool.Query(ctx, `select base_ref, base_sha from merge_window_base_code_owners where repo = $1 and unread = ''`, repo.full)
	if err != nil {
		return err
	}
	whole := map[string]string{}
	var ref, head string
	if _, err := pgx.ForEachRow(rows, []any{&ref, &head}, func() error {
		whole[ref] = head
		return nil
	}); err != nil {
		return err
	}
	var due []windowBase
	for _, ref := range slices.Sorted(maps.Keys(bases)) {
		if head := bases[ref]; head == "" || whole[ref] != head {
			due = append(due, windowBase{ref: ref, head: head})
		}
	}
	for chunk := range slices.Chunk(due, windowCodeOwnersBases) {
		reads, err := r.readCodeOwnersFiles(ctx, repo, chunk, cost)
		if windowReadEnds(ctx, err) {
			return err
		}
		for i, base := range chunk {
			read := windowBaseRead{head: base.head}
			if err != nil {
				read.owners.Unread = err.Error()
			} else {
				read = reads[i]
			}
			if read.owners.Unread != "" {
				r.logger.Warn("dispatch: merge window: read the CODEOWNERS file", "repo", repo.full, "base", base.ref, "head", base.head, "error", read.owners.Unread)
			}
			if _, err := r.pool.Exec(ctx, `
				insert into merge_window_base_code_owners (repo, base_ref, base_sha, path, content, unread, read_at)
				values ($1, $2, $3, $4, $5, $6, clock_timestamp())
				on conflict (repo, base_ref) do update set base_sha = excluded.base_sha, path = excluded.path, content = excluded.content,
					unread = excluded.unread, read_at = excluded.read_at`,
				repo.full, base.ref, read.head, read.owners.Path, read.owners.Content, read.owners.Unread); err != nil {
				return err
			}
		}
	}
	return nil
}

// readApprovedFiles reads, at a refresh, the changed files of each of numbers that its writers-only
// read just read (readDirect) and found approved by a writer at any commit, open, with none
// recorded at its head and base, where repo's recorded rules require a code owner's review in
// review mode (readPullFiles), so a new approval's code owners are read at that refresh rather
// than at the next complete pass; and, for the same reason, the CODEOWNERS file of each base
// branch of those pull requests that has no read recorded (readBaseCodeOwners). It wakes the
// evaluator when it recorded any, since neither table notifies anybody. A rate limit, or the end of
// ctx, ends its reads.
func (r *WindowReconcile) readApprovedFiles(ctx context.Context, repo windowRepo, numbers []int, cost *windowPassCost) error {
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
	read, err := r.readMissingBaseCodeOwners(ctx, repo, heads, cost)
	if windowReadEnds(ctx, err) {
		return err
	}
	if err != nil {
		r.logger.Warn("dispatch: merge window: read the CODEOWNERS files of approved pull requests' bases", "repo", repo.full, "error", err)
	}
	if !recorded && !read {
		return nil
	}
	_, err = r.pool.Exec(ctx, `select pg_notify($1, $2)`, mergewindow.MergeWindowChannel, repo.full)
	return err
}

// readMissingBaseCodeOwners reads the CODEOWNERS file of each base branch of heads that has no
// read recorded (readBaseCodeOwners), at the head the window holds of it (windowBases), the
// default branch at the head its push events last recorded, and answers whether it recorded any.
// A branch with a read recorded, at any head, waits for the next complete pass, which reads it
// again where its head moved.
func (r *WindowReconcile) readMissingBaseCodeOwners(ctx context.Context, repo windowRepo, heads []PullRequestHead, cost *windowPassCost) (bool, error) {
	if len(heads) == 0 {
		return false, nil
	}
	refs := make([]string, len(heads))
	for i, head := range heads {
		refs[i] = head.BaseRef
	}
	rows, err := r.pool.Query(ctx, `
		select distinct ref from unnest($2::text[]) ref
		where not exists (select from merge_window_base_code_owners o where o.repo = $1 and o.base_ref = ref)`, repo.full, refs)
	if err != nil {
		return false, err
	}
	missing, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil || len(missing) == 0 {
		return false, err
	}
	read, err := ReadWindow(ctx, r.pool, repo.full)
	if err != nil || read.Repository == nil {
		return false, err
	}
	held := windowBases(read, read.Repository.DefaultBranch, read.Repository.BaseSHA)
	bases := make(map[string]string, len(missing))
	for _, ref := range missing {
		bases[ref] = held[ref]
	}
	return true, r.readBaseCodeOwners(ctx, repo, bases, cost)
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

// windowBaseRead is one base branch's answer in readCodeOwnersFiles: the head GitHub answered, the
// head asked for where it answered none, and the file found there, its Unread set where the answer
// is no read of it.
type windowBaseRead struct {
	head   string
	owners WindowCodeOwners
}

// readCodeOwnersFiles reads, in one query, for each of bases, the first of windowCodeOwnersPaths
// that holds a file at the branch's head, as GitHub reads the file: at the head the window holds
// of the branch, else at refs/heads/<branch>, which GitHub answers at the branch's head now. It
// answers each branch's read in bases' order. A head GitHub answers null, which is how a refused
// object and a branch that no longer exists read too, is no read, never a branch with no
// CODEOWNERS file, and so is a file GitHub answers truncated, binary or with no text. An error is
// the whole query's: no branch of it was read.
func (r *WindowReconcile) readCodeOwnersFiles(ctx context.Context, repo windowRepo, bases []windowBase, cost *windowPassCost) ([]windowBaseRead, error) {
	const blob = `__typename ...on Blob{text isTruncated isBinary}`
	var declared, fields strings.Builder
	vars := map[string]any{"owner": repo.owner, "name": repo.name}
	ask := func(alias, expression, selection string) {
		fmt.Fprintf(&declared, ",$%s:String!", alias)
		fmt.Fprintf(&fields, " %s:object(expression:$%s){%s}", alias, alias, selection)
		vars[alias] = expression
	}
	for i, base := range bases {
		root := cmp.Or(base.head, "refs/heads/"+base.ref)
		ask("r"+strconv.Itoa(i), root, "oid")
		for j, path := range windowCodeOwnersPaths {
			ask(string(rune('a'+j))+strconv.Itoa(i), root+":"+path, blob)
		}
	}
	query := `query($owner:String!,$name:String!` + declared.String() + `){repository(owner:$owner,name:$name){` +
		strings.TrimSpace(fields.String()) + `}rateLimit{cost}}`
	var data struct {
		Repository map[string]json.RawMessage `json:"repository"`
	}
	if _, err := r.query(ctx, repo, query, vars, &data, cost); err != nil {
		return nil, err
	}
	if data.Repository == nil {
		return nil, fmt.Errorf("GitHub answered no repository %s", repo.gitHubName())
	}
	answer := func(alias string, dest any) error {
		raw, ok := data.Repository[alias]
		if !ok {
			return fmt.Errorf("GitHub answered no %s in its read of the CODEOWNERS files of %s", alias, repo.gitHubName())
		}
		return json.Unmarshal(raw, dest)
	}
	reads := make([]windowBaseRead, len(bases))
	for i, base := range bases {
		root := cmp.Or(base.head, "refs/heads/"+base.ref)
		var head *struct{ Oid string }
		if err := answer("r"+strconv.Itoa(i), &head); err != nil {
			return nil, err
		}
		found := make([]*windowBlob, len(windowCodeOwnersPaths))
		for j := range windowCodeOwnersPaths {
			if err := answer(string(rune('a'+j))+strconv.Itoa(i), &found[j]); err != nil {
				return nil, err
			}
		}
		read := &reads[i]
		read.head = base.head
		if head == nil {
			read.owners.Unread = fmt.Sprintf("GitHub answered no commit %s in %s", root, repo.gitHubName())
			continue
		}
		read.head = head.Oid
		for j, file := range found {
			if file == nil || file.Typename != "Blob" {
				continue
			}
			if file.IsTruncated || file.IsBinary || file.Text == nil {
				read.owners.Unread = fmt.Sprintf("%s at %s is binary or too large to read", windowCodeOwnersPaths[j], head.Oid)
			} else {
				read.owners = WindowCodeOwners{Path: windowCodeOwnersPaths[j], Content: *file.Text}
			}
			break
		}
	}
	return reads, nil
}

// readPullFiles reads head's changed files (ListPullRequestFiles) and records them at its head and
// base, a renamed file under both its paths, since its change touches both: or as unread where
// GitHub lists as many as it lists at most (PullRequestFilesMost), which may be a list it cut
// short. The listing answers for GitHub's current head, so the read records it only where a read of
// the pull request after it (GET /pulls/{number}) answers head's head and base; a failed read, or
// one at another head or base, records nothing, so a later read reads the files again.
func (r *WindowReconcile) readPullFiles(ctx context.Context, repo windowRepo, head PullRequestHead) error {
	listed, err := ListPullRequestFiles(ctx, r.clock, r.github, repo.owner, repo.name, head.Number)
	if err != nil {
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
	if len(listed) >= PullRequestFilesMost {
		unread = fmt.Sprintf("GitHub lists %d files, the most it lists", len(listed))
	} else {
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
// the code owners of each of repo's base branches (WindowRead.CodeOwners) and, to each of its pull
// requests, the files recorded at its head row's head and base (WindowPullRequest.files), each in
// a statement of its own, so it works on a transaction too.
func readWindowCodeOwners(ctx context.Context, q store.Queryer, read *WindowRead, repo string) error {
	rows, err := q.Query(ctx, `select base_ref, path, content, unread from merge_window_base_code_owners where repo = $1`, repo)
	if err != nil {
		return err
	}
	read.CodeOwners = map[string]WindowCodeOwners{}
	var ref string
	var owners WindowCodeOwners
	if _, err := pgx.ForEachRow(rows, []any{&ref, &owners.Path, &owners.Content, &owners.Unread}, func() error {
		read.CodeOwners[ref] = owners
		return nil
	}); err != nil {
		return err
	}
	byNumber := make(map[int]int, len(read.PullRequests))
	for i, p := range read.PullRequests {
		byNumber[p.Head.Number] = i
	}
	rows, err = q.Query(ctx, `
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
// its sets of owners from the CODEOWNERS file recorded for its head row's base branch, the file
// GitHub takes them from, and the pull request's recorded files (mergewindow.CodeOwners.Sets), or
// mergewindow.UnreadCodeOwners where either is not read: no record of that branch, an unread
// record, or files not read at its head and base or unread. In check mode no owner is read
// (mergewindow.Ready reads no review there).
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
	owners := make(map[string]mergewindow.CodeOwners, len(read.CodeOwners))
	for ref, recorded := range read.CodeOwners {
		if recorded.Unread == "" {
			owners[ref] = mergewindow.ParseCodeOwners(recorded.Content)
		}
	}
	return func(pr mergewindow.PullRequest, p WindowPullRequest) mergewindow.PullRequest {
		pr.ReviewRules = rules
		if base, recorded := owners[p.Head.BaseRef]; recorded && p.filesRead && p.filesUnread == "" {
			pr.CodeOwners = base.Sets(p.files)
			return pr
		}
		pr.Unread = append(slices.Clone(pr.Unread), mergewindow.UnreadCodeOwners)
		slices.Sort(pr.Unread)
		return pr
	}
}
