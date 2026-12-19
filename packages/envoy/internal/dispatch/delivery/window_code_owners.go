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

// WindowCodeOwners holds a branch's CODEOWNERS read and the most recently observed branch head.
// The read is usable only when the two nonempty commit IDs agree.
type WindowCodeOwners struct {
	BaseSHA, ObservedBaseSHA, Path, Content, Unread string
}

// readCodeOwners reads, for a repository whose rules require a code owner's review in review mode,
// the CODEOWNERS file of each base branch windowBases names for the pull requests the window reads
// (ReadWindow), the default branch, branch, at base, the head this pass read (readBaseCodeOwners),
// and forgets the read of every other branch. Then it reads the changed files of each of those
// pull requests that has none recorded at its head and base (readPullFiles), at most
// windowFileReads of them. A rate limit, or the pass's deadline, ends the repository's read; any
// other failure leaves what it could not read unread and goes on. It first forgets the files of
// each pull request that is no longer open, whatever the rules.
func (r *WindowReconcile) readCodeOwners(ctx context.Context, repo windowRepo, branch, base string, generation int64, rules windowRulesRead, cost *windowPassCost) error {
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
	if err := r.readBaseCodeOwners(ctx, repo, bases, branch, generation, cost); err != nil {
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
// read answers, by its name, with the head this pass read of it: the default branch, branch, at
// base, the head the pass's queue read answered, whether or not a pull request targets it, and
// each other base branch at "", since no read of the pass answers its head: the head row of the
// pull request whose head branch it is can trail GitHub, as no pass repairs the row of a pull
// request with no approval, so only a read of the branch itself gives its head.
func windowBases(read WindowRead, branch, base string) map[string]string {
	bases := map[string]string{branch: base}
	for _, p := range read.PullRequests {
		if ref := p.Head.BaseRef; ref != branch {
			bases[ref] = ""
		}
	}
	return bases
}

// windowBase is a base branch, ref, and the head a read of GitHub answered for it, "" where none
// did.
type windowBase struct{ ref, head string }

// readBaseCodeOwners reads the CODEOWNERS file of each of bases, a branch's name and the head a
// read of GitHub answered for it (windowBases), that has no whole read recorded at that head, in
// queries of at most windowCodeOwnersBases branches (readCodeOwnersFiles), and records each
// answer, whole or unread, as the branch's last read (merge_window_base_code_owners). A file at a
// commit never changes, so a whole read stands while its branch stays at that head, and such a
// branch costs a read only when its head moves. A branch whose head no read answered is read at
// each call, at the head GitHub answers for it then. A query that fails leaves each of its
// branches unread with the failure, even one with a whole read at an older head, since the file
// there may have changed; a rate limit, or the end of ctx, ends the reads there.
func (r *WindowReconcile) readBaseCodeOwners(ctx context.Context, repo windowRepo, bases map[string]string, fixedRef string, fixedGeneration int64, cost *windowPassCost) error {
	// A ref's generation fences that ref's file. The default uses the generation taken before
	// the queue read, not one taken afterwards, since its head comes from the queue answer.
	generations := make(map[string]int64, len(bases))
	for ref := range bases {
		generation, _, err := r.windowPushGeneration(ctx, repo.full, ref)
		if err != nil {
			return err
		}
		if ref == fixedRef {
			generation = fixedGeneration
		}
		generations[ref] = generation
		if _, err := r.pool.Exec(ctx, `
			insert into merge_window_base_code_owners (repo, base_ref, base_sha, path, content, unread, read_at)
			values ($1, $2, '', '', '', 'not read', clock_timestamp())
			on conflict (repo, base_ref) do nothing`, repo.full, ref); err != nil {
			return err
		}
	}
	rows, err := r.pool.Query(ctx, `select base_ref, base_sha from merge_window_base_code_owners
		where repo = $1 and unread = '' and base_sha <> '' and base_sha = observed_base_sha`, repo.full)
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
		started, err := r.windowClock(ctx)
		if err != nil {
			return err
		}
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
				with repo_lock as materialized (
					select pg_advisory_xact_lock(hashtextextended('merge-window-codeowners:' || lower($1), 0))
				), gate as materialized (
					select g.generation from merge_window_push_generations g cross join repo_lock
					where g.repo = $1 and g.base_ref = $2 and g.generation = $8 for update of g
				)
				update merge_window_base_code_owners
				set base_sha = $3, observed_base_sha = $3, path = $4, content = $5,
					unread = $6, read_at = clock_timestamp()
				where repo = $1 and base_ref = $2 and read_at < $7 and exists (select from gate)`,
				repo.full, base.ref, read.head, read.owners.Path, read.owners.Content, read.owners.Unread, started, generations[base.ref]); err != nil {
				return err
			}
		}
	}
	return nil
}

// readApprovedFiles reads, at a refresh, for each of numbers that its writers-only read just read
// (readDirect) and found approved by a writer at any commit, and open, where repo's recorded rules
// require a code owner's review in review mode, each apart: its changed files where none are
// recorded at its head and base (readPullFiles), and the CODEOWNERS file of its base branch where
// no current read is recorded (readBaseCodeOwners), at the head GitHub answers for the branch.
// It wakes the evaluator when it recorded any, since neither table notifies anybody. A rate
// limit, or the end of ctx, ends its reads.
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
		select h.number, h.head_sha, h.head_ref, h.base_ref,
			exists (select from pull_request_window_files f
				where f.repo = $1 and f.number = h.number and f.head_sha = h.head_sha and f.base_ref = h.base_ref),
			exists (select from merge_window_base_code_owners o
				join merge_window_repositories w on w.repo = o.repo
				where o.repo = $1 and o.base_ref = h.base_ref and o.unread = ''
					and o.base_sha <> '' and o.base_sha = o.observed_base_sha
					and (o.base_ref <> w.default_branch or o.base_sha = w.base_sha))
		from pull_request_heads h
		where lower(h.repo) = lower($1) and h.number = any($2) and h.state = 'open'
			and exists (select from pull_request_reviews r where r.repo = $1 and r.number = h.number and r.state = 'APPROVED' and r.write_access)
		order by h.number`, repo.full, numbers)
	if err != nil {
		return err
	}
	type approved struct {
		head                PullRequestHead
		filesRead, baseRead bool
	}
	pulls, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (approved, error) {
		a := approved{head: PullRequestHead{Repo: repo.full, State: "open"}}
		return a, row.Scan(&a.head.Number, &a.head.HeadSHA, &a.head.HeadRef, &a.head.BaseRef, &a.filesRead, &a.baseRead)
	})
	if err != nil {
		return err
	}
	recorded := false
	bases := map[string]string{}
	for _, p := range pulls {
		if !p.baseRead {
			bases[p.head.BaseRef] = ""
		}
		if p.filesRead {
			continue
		}
		err := r.readPullFiles(ctx, repo, p.head)
		if windowReadEnds(ctx, err) {
			return err
		}
		if err != nil {
			r.logger.Warn("dispatch: merge window: read a pull request's files", "repo", repo.full, "number", p.head.Number, "head", p.head.HeadSHA, "error", err)
			continue
		}
		recorded = true
	}
	if len(bases) > 0 {
		err := r.readBaseCodeOwners(ctx, repo, bases, "", 0, cost)
		if windowReadEnds(ctx, err) {
			return err
		}
		if err != nil {
			r.logger.Warn("dispatch: merge window: read the CODEOWNERS files of approved pull requests' bases", "repo", repo.full, "error", err)
		} else {
			recorded = true
		}
	}
	if !recorded {
		return nil
	}
	_, err = r.pool.Exec(ctx, `select pg_notify($1, $2)`, mergewindow.MergeWindowChannel, repo.full)
	return err
}

// windowReadEnds is whether err ends the repository's read: a rate limit, which the reads after
// it would meet too, or the end of ctx.
func windowReadEnds(ctx context.Context, err error) bool {
	_, limited := githubapp.AsRateLimit(err)
	return err != nil && (limited || ctx.Err() != nil)
}

// windowCodeOwnersFiles is the alias readCodeOwnersFiles reads each of windowCodeOwnersPaths under,
// in its order, beneath a branch's commit.
var windowCodeOwnersFiles = [3]string{"a", "b", "c"}

const (
	// windowCodeOwnersTextBytes bounds one file's text as GitHub's JSON answer spells it: GitHub
	// cuts a blob's text at 512,000 bytes (isTruncated), each byte is spelled in at most six (a
	// character escaped as \u003c is six bytes for one), and the string has its two quotes.
	windowCodeOwnersTextBytes = 6*512_000 + 2
	// windowCodeOwnersBaseBytes bounds one branch's part of readCodeOwnersFiles' answer: GitHub
	// answers the text of each of windowCodeOwnersPaths that holds a file, whichever of them is
	// the file it reads, and each entry's fields and a NOT_FOUND entry for each path the commit
	// does not hold, which take under 4 KiB.
	windowCodeOwnersBaseBytes = int64(len(windowCodeOwnersPaths))*windowCodeOwnersTextBytes + 4<<10
	// windowCodeOwnersEnvelopeBytes bounds the answer around its branches: the data, repository,
	// rateLimit and errors members.
	windowCodeOwnersEnvelopeBytes = 4 << 10
)

// windowBlob is a CODEOWNERS path's object as GitHub answers it: a Typename other than Blob where
// the commit holds something other than a file there.
type windowBlob struct {
	Typename    string  `json:"__typename"`
	ByteSize    *int64  `json:"byteSize"`
	Text        *string `json:"text"`
	IsTruncated bool    `json:"isTruncated"`
	IsBinary    bool    `json:"isBinary"`
}

// windowTreeEntry is what a commit holds at a path, as GitHub answers its file(path:) field: Type
// is the git object's type, "blob" for a file, "tree" for a directory and "commit" for a submodule.
type windowTreeEntry struct {
	Type   string      `json:"type"`
	Object *windowBlob `json:"object"`
}

// windowCodeOwnersCommit is a branch's commit as readCodeOwnersFiles reads it: its id, and the
// entry at each of windowCodeOwnersPaths in that same commit, null where GitHub answered none.
type windowCodeOwnersCommit struct {
	Oid     string `json:"oid"`
	A, B, C *windowTreeEntry
}

// windowCodeOwnersAnswer is readCodeOwnersFiles' answer: each branch's commit by its alias, and
// each path GitHub answered absent at a commit, by "<branch alias>.<file alias>" (acceptAbsent).
type windowCodeOwnersAnswer struct {
	Repository map[string]json.RawMessage `json:"repository"`
	absent     map[string]bool
}

// acceptAbsent takes e, an entry of GitHub's errors beside the answer's data, as GitHub's answer
// that a commit holds nothing at one of windowCodeOwnersPaths, and answers whether it is one: a
// NOT_FOUND entry whose path names a branch the answer holds and one of the file aliases. GitHub
// answers such a path with a null file and that entry (testdata/window_codeowners.json).
func (a *windowCodeOwnersAnswer) acceptAbsent(e windowGraphQLError) bool {
	if e.Type != "NOT_FOUND" || len(e.Path) != 3 || e.Path[0] != "repository" || a.Repository == nil {
		return false
	}
	branch, _ := e.Path[1].(string)
	file, _ := e.Path[2].(string)
	if _, ok := a.Repository[branch]; !ok || !slices.Contains(windowCodeOwnersFiles[:], file) {
		return false
	}
	if a.absent == nil {
		a.absent = map[string]bool{}
	}
	a.absent[branch+"."+file] = true
	return true
}

// windowBaseRead is one base branch's answer in readCodeOwnersFiles: the head GitHub answered, the
// head asked for where it answered none, and the file found there, its Unread set where the answer
// is no read of it.
type windowBaseRead struct {
	head   string
	owners WindowCodeOwners
}

// readCodeOwnersFiles reads, in one query, for each of bases, the first of windowCodeOwnersPaths
// that holds a file at the branch's head, as GitHub reads the file: the commit of the head a read
// answered for the branch, else of refs/heads/<branch>, which GitHub answers at the branch's head
// now, with each path read in that same commit, so a file and the head it is recorded at are of
// one snapshot of the branch. It reads GitHub's answer within windowCodeOwnersBaseBytes for each
// branch. It answers each branch's read in bases' order. A commit GitHub answers null, which is how
// a refused object and a branch that no longer exists read too, or answers with another id than
// the head asked for, is no read, never a branch with no CODEOWNERS file; so is a path GitHub
// answers neither present nor absent, an entry it answers with no type, a file entry it answers
// with no blob, and a file it answers truncated, binary or with a text that is not its bytes. An
// error is the whole query's: no branch of it was read.
func (r *WindowReconcile) readCodeOwnersFiles(ctx context.Context, repo windowRepo, bases []windowBase, cost *windowPassCost) ([]windowBaseRead, error) {
	var files strings.Builder
	for j, path := range windowCodeOwnersPaths {
		fmt.Fprintf(&files, " %s:file(path:%s){type object{__typename ...on Blob{byteSize text isTruncated isBinary}}}", windowCodeOwnersFiles[j], strconv.Quote(path))
	}
	var declared, fields strings.Builder
	vars := map[string]any{"owner": repo.owner, "name": repo.name}
	for i, base := range bases {
		alias := "r" + strconv.Itoa(i)
		fmt.Fprintf(&declared, ",$%s:String!", alias)
		fmt.Fprintf(&fields, " %s:object(expression:$%s){...on Commit{oid%s}}", alias, alias, files.String())
		vars[alias] = cmp.Or(base.head, "refs/heads/"+base.ref)
	}
	query := `query($owner:String!,$name:String!` + declared.String() + `){repository(owner:$owner,name:$name){` +
		strings.TrimSpace(fields.String()) + `}rateLimit{cost}}`
	var data windowCodeOwnersAnswer
	limit := windowCodeOwnersEnvelopeBytes + int64(len(bases))*windowCodeOwnersBaseBytes
	if _, err := r.queryWithin(ctx, repo, query, vars, &data, cost, limit); err != nil {
		return nil, err
	}
	if data.Repository == nil {
		return nil, fmt.Errorf("GitHub answered no repository %s", repo.gitHubName())
	}
	reads := make([]windowBaseRead, len(bases))
	for i, base := range bases {
		alias := "r" + strconv.Itoa(i)
		raw, ok := data.Repository[alias]
		if !ok {
			return nil, fmt.Errorf("GitHub answered no %s in its read of the CODEOWNERS files of %s", alias, repo.gitHubName())
		}
		var commit *windowCodeOwnersCommit
		if err := json.Unmarshal(raw, &commit); err != nil {
			return nil, fmt.Errorf("window GraphQL: %w", err)
		}
		root := vars[alias]
		read := &reads[i]
		read.head = base.head
		switch {
		case commit == nil:
			read.owners.Unread = fmt.Sprintf("GitHub answered no commit %s in %s", root, repo.gitHubName())
		case commit.Oid == "" || base.head != "" && commit.Oid != base.head:
			read.owners.Unread = fmt.Sprintf("GitHub answered the commit %q for %s in %s", commit.Oid, root, repo.gitHubName())
		default:
			read.head = commit.Oid
			read.owners = commit.codeOwners(alias, data.absent)
		}
	}
	return reads, nil
}

// codeOwners is the CODEOWNERS file c holds as GitHub reads one: the first of
// windowCodeOwnersPaths that holds a file, past each path absent (absent, by alias, the branch's
// alias c is read under) or holding an entry whose type is no blob, a directory or a submodule;
// Path "" where none does. It is no read (Unread) where GitHub answered a path neither present nor
// absent, an entry with no type, or, for the first file, no blob, or one truncated, binary, or with
// a text that is not its bytes: a path it cannot tell is no file stops the read, since the file
// GitHub reads may be that one.
func (c *windowCodeOwnersCommit) codeOwners(alias string, absent map[string]bool) WindowCodeOwners {
	for j, entry := range [3]*windowTreeEntry{c.A, c.B, c.C} {
		path := windowCodeOwnersPaths[j]
		switch {
		case entry == nil && absent[alias+"."+windowCodeOwnersFiles[j]]:
			continue
		case entry == nil:
			return WindowCodeOwners{Unread: fmt.Sprintf("GitHub answered neither %s nor its absence at %s", path, c.Oid)}
		case entry.Type == "":
			return WindowCodeOwners{Unread: fmt.Sprintf("GitHub answered no type of %s at %s", path, c.Oid)}
		case entry.Type != "blob":
			continue
		case entry.Object == nil || entry.Object.Typename != "Blob":
			return WindowCodeOwners{Unread: fmt.Sprintf("GitHub answered no blob of the file %s at %s", path, c.Oid)}
		}
		blob := entry.Object
		if blob.ByteSize == nil || blob.IsTruncated || blob.IsBinary || blob.Text == nil || int64(len(*blob.Text)) != *blob.ByteSize {
			return WindowCodeOwners{Unread: fmt.Sprintf("%s at %s is binary or too large to read", path, c.Oid)}
		}
		return WindowCodeOwners{Path: path, Content: *blob.Text}
	}
	return WindowCodeOwners{}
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
	rows, err := q.Query(ctx, `select base_ref, base_sha, observed_base_sha, path, content, unread from merge_window_base_code_owners where repo = $1`, repo)
	if err != nil {
		return err
	}
	read.CodeOwners = map[string]WindowCodeOwners{}
	var ref string
	var owners WindowCodeOwners
	if _, err := pgx.ForEachRow(rows, []any{&ref, &owners.BaseSHA, &owners.ObservedBaseSHA, &owners.Path, &owners.Content, &owners.Unread}, func() error {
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
		if recorded.Unread == "" && recorded.BaseSHA != "" && recorded.BaseSHA == recorded.ObservedBaseSHA &&
			(read.Repository == nil || ref != read.Repository.DefaultBranch || recorded.BaseSHA == read.Repository.BaseSHA) {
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
