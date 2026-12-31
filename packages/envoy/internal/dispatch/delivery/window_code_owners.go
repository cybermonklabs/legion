package delivery

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var windowCodeOwnersPaths = [3]string{".github/CODEOWNERS", "CODEOWNERS", "docs/CODEOWNERS"}

const (
	windowFileReads             = 100
	windowFileBootstrapRequests = 360
	windowFileReadTimeout       = 30 * time.Second
	windowAgedFileReads         = 10
	windowFileMaxAge            = 6 * time.Hour
)

var errWindowFileBootstrapBudgetSpent = errors.New("merge window file-list catch-up request allowance spent")

func (r *WindowReconcile) permitBootstrapFileRequest(ctx context.Context) error {
	tag, err := duty.ExecFenced(ctx, r.pool, `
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
	if _, err := duty.ExecFenced(ctx, r.pool, `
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

func (r *WindowReconcile) pruneWindowFiles(ctx context.Context, repo windowRepo) error {
	if _, err := duty.ExecFenced(ctx, r.pool, `
		delete from pull_request_window_files f where f.repo = $1
			and not exists (select from pull_request_heads h where lower(h.repo) = lower(f.repo) and h.number = f.number and h.state = 'open')`,
		repo.full); err != nil {
		return err
	}
	if _, err := duty.ExecFenced(ctx, r.pool, `
		delete from merge_window_file_failures f where f.repo = $1
			and not exists (select from pull_request_heads h where lower(h.repo) = lower(f.repo) and h.number = f.number and h.state = 'open')`,
		repo.full); err != nil {
		return err
	}
	_, err := duty.ExecFenced(ctx, r.pool, `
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

func (r *WindowReconcile) readPassFiles(outer context.Context, passEnd time.Time, repos []string, cost *windowPassCost) []error {
	if len(repos) == 0 {
		return nil
	}
	var waitingBatches, restBatches []windowFileBatch
	var errs []error
	start := r.clock.Now()
	choose, cancelChoose := r.clock.WithTimeout(outer, windowFileChooseTimeout)
	var unchosen []string
	chosen := make([]string, 0, len(repos))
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
		chosen = append(chosen, full)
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
	cost.lane = githubapp.GraphQLTargeted
	var catchUp []windowFileBatch
	limited := make(map[string]bool)
	errs = append(errs, r.readFileBatches(ctx, append(waitingBatches, restBatches...), &catchUp, false, limited, cost)...)
	errs = append(errs, r.readFileBatches(ctx, catchUp, nil, false, limited, cost)...)
	r.readAgedPassFiles(ctx, chosen, limited, cost)
	return errs
}

func (r *WindowReconcile) readFileBatches(ctx context.Context, batches []windowFileBatch, catchUp *[]windowFileBatch, aged bool, limited map[string]bool, cost *windowPassCost) []error {
	var errs []error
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
		err := r.readHeadsFiles(cost.requests.Observe(ctx, full), batch.repo, batch.heads, nil, postpone, aged, cost)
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

func (r *WindowReconcile) readAgedPassFiles(ctx context.Context, repos []string, limited map[string]bool, cost *windowPassCost) {
	repos = slices.DeleteFunc(repos, func(repo string) bool { return limited[repo] })
	if len(repos) == 0 || ctx.Err() != nil {
		return
	}
	rows, err := r.pool.Query(ctx, `
		select c.repo, c.number, c.head_sha, c.base_ref from `+windowCurrentFiles+`
		join merge_window_repositories r on r.repo = c.repo
		`+windowOpenFileHead+`
		where c.repo = any($1) and r.require_code_owner_review
			and ($2 = '' or not ($2 = any(r.required_checks)))
			and c.unread = '' and `+windowFilesCounted+`
			and f.read_at <= statement_timestamp() - $3::interval
			and not exists (select from merge_window_file_failures d
				where d.repo = c.repo and d.number = c.number and d.head_sha = c.head_sha and d.base_ref = c.base_ref
					and d.failed_at > statement_timestamp() - interval '1 hour')
		order by f.read_at, c.repo, c.number limit $4`, repos, r.approvalCheck.Name, windowFileMaxAge, windowAgedFileReads)
	if err != nil {
		if ctx.Err() == nil {
			r.logger.Warn("dispatch: merge window: choose old file lists", "error", err)
		}
		return
	}
	var batches []windowFileBatch
	var head PullRequestHead
	if _, err := pgx.ForEachRow(rows, []any{&head.Repo, &head.Number, &head.HeadSHA, &head.BaseRef}, func() error {
		if len(batches) == 0 || batches[len(batches)-1].repo.full != head.Repo {
			repo, err := settingRepo(head.Repo)
			if err != nil {
				return err
			}
			batches = append(batches, windowFileBatch{repo: repo})
		}
		batch := &batches[len(batches)-1]
		batch.heads = append(batch.heads, head)
		return nil
	}); err != nil {
		if ctx.Err() == nil {
			r.logger.Warn("dispatch: merge window: choose old file lists", "error", err)
		}
		return
	}
	if len(batches) != 0 {
		read, failed := cost.filesRead, cost.filesFailed
		errs := r.readFileBatches(ctx, batches, nil, true, limited, cost)
		r.logger.Info("dispatch: merge window old file listings",
			"files_read", cost.filesRead-read, "files_failed", cost.filesFailed-failed, "error", errors.Join(errs...))
	}
}

const windowCatchUpFileLists = `
	select f.number, f.head_sha, f.base_ref from pull_request_window_files f
	join merge_window_base_force_pushes p on p.repo = f.repo and p.base_ref = f.base_ref
	where f.repo = $1 and (f.read_at <= p.bootstrap_at or (p.uncertain and f.read_at <= p.invalidated_at))`

const windowInvalidatedFileLists = `pull_request_window_files f
	join merge_window_base_force_pushes p on p.repo = f.repo and p.base_ref = f.base_ref
	join pull_request_heads h on lower(h.repo) = lower(f.repo) and h.number = f.number
		and h.state = 'open' and h.head_sha = f.head_sha and h.base_ref = f.base_ref
	where f.repo = $1 and f.base_ref = $2 and f.read_at <= p.invalidated_at`

const windowFileRecoverySelection = ` baseRefOid changedFiles additions deletions
	files(first:25){totalCount pageInfo{hasNextPage} nodes{path changeType}}`

type windowFileRecovery struct {
	Number    int       `json:"number"`
	Head      string    `json:"head_sha"`
	Base      string    `json:"base_ref"`
	BaseTip   string    `json:"-"`
	Started   time.Time `json:"started"`
	Paths     []string  `json:"paths"`
	Additions int       `json:"additions"`
	Deletions int       `json:"deletions"`
}

type windowFileRecoveryKey struct{ repo, branch string }

type windowFileRecoveryBatch struct {
	branch, base   string
	through        time.Time
	lists          []windowFileRecovery
	pending        map[int]string
	fallbacks      map[string]int
	baseChanged    bool
	baseMismatches int
	complete       bool
}

func (r *WindowReconcile) pendingWindowFileRecovery(ctx context.Context, repo, branch, base string) (*windowFileRecoveryBatch, error) {
	if r.fileBaseProof == nil {
		return nil, nil
	}
	rows, err := r.pool.Query(ctx, `select f.number, f.head_sha, p.invalidated_at from `+windowInvalidatedFileLists, repo, branch)
	if err != nil {
		return nil, err
	}
	batch := &windowFileRecoveryBatch{branch: branch, base: base, pending: make(map[int]string), fallbacks: make(map[string]int)}
	var number int
	var head string
	var invalidated time.Time
	if _, err := pgx.ForEachRow(rows, []any{&number, &head, &invalidated}, func() error {
		batch.pending[number] = head
		if invalidated.After(batch.through) {
			batch.through = invalidated
		}
		return nil
	}); err != nil {
		return nil, err
	}
	r.fileRecoveryMu.Lock()
	defer r.fileRecoveryMu.Unlock()
	if !batch.through.After(r.fileRecoveryThrough[windowFileRecoveryKey{repo, branch}]) {
		return nil, nil
	}
	return batch, nil
}

func (r *WindowReconcile) finishWindowFileRecovery(repo, branch string, through time.Time) {
	r.fileRecoveryMu.Lock()
	defer r.fileRecoveryMu.Unlock()
	if r.fileRecoveryThrough == nil {
		r.fileRecoveryThrough = make(map[windowFileRecoveryKey]time.Time)
	}
	key := windowFileRecoveryKey{repo, branch}
	if through.After(r.fileRecoveryThrough[key]) {
		r.fileRecoveryThrough[key] = through
	}
}

func (b *windowFileRecoveryBatch) collect(p windowGitHubPull, started time.Time) {
	head, pending := b.pending[p.Number]
	if !pending {
		return
	}
	delete(b.pending, p.Number)
	if p.State != "OPEN" || p.Head != head || p.BaseRef != b.branch {
		b.fallbacks["head_or_branch_changed"]++
		return
	}
	recovered, reason := windowRecoveredFiles(p, started)
	if reason != "" {
		b.fallbacks[reason]++
		return
	}
	b.lists = append(b.lists, recovered)
}

func (r *WindowReconcile) proveWindowFileBases(ctx context.Context, repo string, batch *windowFileRecoveryBatch) {
	if len(batch.pending) > 0 {
		batch.fallbacks["not_read"] += len(batch.pending)
	}
	if len(batch.lists) == 0 {
		return
	}
	if !batch.complete {
		reason := "incomplete_scan"
		if batch.baseChanged {
			reason = "live_base_changed"
		}
		batch.fallbacks[reason] += len(batch.lists)
		return
	}
	req := conflicts.FileListBaseRequest{Repo: repo, LiveBase: batch.base, Pulls: make([]conflicts.FileListBasePair, len(batch.lists))}
	for i, list := range batch.lists {
		req.Pulls[i] = conflicts.FileListBasePair{Base: list.BaseTip, Head: list.Head}
	}
	proofCtx, cancel := r.clock.WithTimeout(ctx, windowFileReadTimeout)
	defer cancel()
	statuses, err := r.fileBaseProof(proofCtx, req)
	if err != nil || len(statuses) != len(batch.lists) {
		batch.complete = false
		batch.fallbacks[string(conflicts.FileListBaseUnavailable)] += len(batch.lists)
		r.logger.Warn("dispatch: merge window file-list base proof unavailable", "repo", repo, "error", err)
		return
	}
	proven := batch.lists[:0]
	for i, status := range statuses {
		if status == conflicts.FileListBaseSame {
			proven = append(proven, batch.lists[i])
		} else {
			batch.fallbacks[string(status)]++
		}
	}
	batch.lists = proven
}

func windowRecoveredFiles(p windowGitHubPull, started time.Time) (windowFileRecovery, string) {
	if !commitid.Valid(p.ReadinessBaseOID) || commitid.Zero(p.ReadinessBaseOID) {
		return windowFileRecovery{}, "base_oid_unavailable"
	}
	files := p.Files
	if files == nil || files.Nodes == nil || files.PageInfo.HasNextPage ||
		p.ChangedFiles != len(files.Nodes) || files.TotalCount != len(files.Nodes) || p.Additions < 0 || p.Deletions < 0 {
		return windowFileRecovery{}, "incomplete_file_list"
	}
	paths := make([]string, 0, len(files.Nodes))
	for _, file := range files.Nodes {
		if file == nil {
			return windowFileRecovery{}, "incomplete_file_list"
		}
		switch file.ChangeType {
		case "ADDED", "CHANGED", "DELETED", "MODIFIED":
		default:
			return windowFileRecovery{}, "rename_copy_or_unknown_status"
		}
		if file.Path == "" {
			return windowFileRecovery{}, "incomplete_file_list"
		}
		paths = append(paths, file.Path)
	}
	slices.Sort(paths)
	if len(slices.Compact(paths)) != len(files.Nodes) {
		return windowFileRecovery{}, "incomplete_file_list"
	}
	return windowFileRecovery{p.Number, p.Head, p.BaseRef, p.ReadinessBaseOID, started, paths, p.Additions, p.Deletions}, ""
}

func storeWindowFileRecovery(ctx context.Context, tx pgx.Tx, repo string, batch *windowFileRecoveryBatch) (recovered, remaining int, current bool, err error) {
	lists := []windowFileRecovery{}
	if batch.complete && batch.lists != nil {
		lists = batch.lists
	}
	err = tx.QueryRow(ctx, `
		with pending as materialized (
			select f.number, f.head_sha, f.base_ref, f.read_at, p.invalidated_at
			from `+windowInvalidatedFileLists+`
		), policy as materialized (
			select from merge_window_repositories r join merge_window_code_owners owners using (repo)
			where r.repo = $1 and r.default_branch = $2 and r.base_sha = $3
				and owners.base_sha = $3 and owners.unread = ''
		), fresh as materialized (
			select distinct on (number) *
			from jsonb_to_recordset($4::jsonb) as listed(number integer, head_sha text, base_ref text,
				started timestamptz, paths text[], additions bigint, deletions bigint)
			order by number, started desc
		), eligible as materialized (
			select old.number, old.head_sha, old.base_ref, old.read_at, old.invalidated_at,
				fresh.paths, fresh.started, cardinality(fresh.paths)::bigint as changed_files, fresh.additions, fresh.deletions
			from pending old join fresh using (number, head_sha, base_ref)
			where old.invalidated_at < fresh.started and exists (select from policy)
		), facts as materialized (
			select w.number, w.head_sha, w.changed_files, w.additions, w.deletions, w.file_counts_read_at
			from pull_request_window_facts w join eligible f on w.number = f.number
			where w.repo = $1
			order by w.number
			for update of w
		), recovered as (
			update pull_request_window_files kept set
				files = f.paths, unread = '', read_at = f.started,
				changed_files = f.changed_files, additions = f.additions, deletions = f.deletions
			from eligible f left join facts w using (number)
			where kept.repo = $1 and (kept.number, kept.head_sha, kept.base_ref, kept.read_at) =
				(f.number, f.head_sha, f.base_ref, f.read_at)
				and (w.changed_files is null or
					(w.head_sha, w.changed_files, w.additions, w.deletions) is not distinct from
						(f.head_sha, f.changed_files, f.additions, f.deletions) or
					(w.head_sha = f.head_sha and w.file_counts_read_at < f.invalidated_at))
			returning f.number, f.head_sha, f.invalidated_at, f.started, f.changed_files, f.additions, f.deletions
		), replaced_counts as (
			update pull_request_window_facts w
			set file_counts_read_at = f.started, changed_files = f.changed_files, additions = f.additions, deletions = f.deletions
			from recovered f
			where w.repo = $1 and w.number = f.number and w.head_sha = f.head_sha
				and w.file_counts_read_at < f.invalidated_at and w.changed_files is not null
				and (w.changed_files, w.additions, w.deletions) is distinct from (f.changed_files, f.additions, f.deletions)
		)
		select (select count(*) from recovered),
			(select count(*) from pending) - (select count(*) from recovered),
			case when exists (select from recovered) then pg_notify($5, $1) end,
			exists (select from policy)`,
		repo, batch.branch, batch.base, lists, mergewindow.MergeWindowChannel).Scan(&recovered, &remaining, nil, &current)
	return
}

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

func (r *WindowReconcile) readApprovedFiles(ctx context.Context, repo windowRepo, numbers []int, names map[int]*windowFileNames, postpone *[]PullRequestHead, cost *windowPassCost) error {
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
	return r.readHeadsFiles(ctx, repo, heads, names, postpone, false, cost)
}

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

func (r *WindowReconcile) readHeadsFiles(ctx context.Context, repo windowRepo, heads []PullRequestHead, names map[int]*windowFileNames, postpone *[]PullRequestHead, aged bool, cost *windowPassCost) error {
	if names == nil {
		names = map[int]*windowFileNames{}
	}
	recorded, left := false, len(heads)
	read := func(heads []PullRequestHead) error {
		for _, head := range heads {
			begin := r.clock.Now()
			stored, capped, err := r.readPullFiles(ctx, repo, head, names[head.Number], postpone, aged, cost)
			if windowReadEnds(ctx, err) {
				return err
			}
			left--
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
		return nil
	}
	var stop error
	for batch := range slices.Chunk(heads, windowPullsPerQuery) {
		r.askFileNames(ctx, repo, batch, names, aged, cost)
		var whole, others []PullRequestHead
		for _, head := range batch {
			if names[head.Number].whole() {
				whole = append(whole, head)
			} else {
				others = append(others, head)
			}
		}
		if stop = read(whole); stop == nil {
			r.askFurtherFileNames(ctx, repo, others, names, cost)
			stop = read(others)
		}
		if stop != nil {
			cost.filesLeft += left
			break
		}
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

func windowReadEnds(ctx context.Context, err error) bool {
	_, limited := githubapp.AsRateLimit(err)
	return err != nil && (limited || ctx.Err() != nil)
}

type windowBlob struct {
	Typename    string  `json:"__typename"`
	Text        *string `json:"text"`
	IsTruncated bool    `json:"isTruncated"`
	IsBinary    bool    `json:"isBinary"`
}

func (r *WindowReconcile) readCodeOwnersFile(ctx context.Context, repo windowRepo, base string, cost *windowPassCost) (WindowCodeOwners, error) {
	const blob = `__typename ...on Blob{text isTruncated isBinary}`
	query := `query($owner:String!,$name:String!,$root:String!,$a:String!,$b:String!,$c:String!){repository(owner:$owner,name:$name){` +
		`root:object(expression:$root){oid} a:object(expression:$a){` + blob + `} b:object(expression:$b){` + blob + `} c:object(expression:$c){` + blob + `}}rateLimit{cost}}`
	vars := windowCodeOwnersVariables{
		A: base + ":" + windowCodeOwnersPaths[0], B: base + ":" + windowCodeOwnersPaths[1],
		C: base + ":" + windowCodeOwnersPaths[2], Name: repo.name, Owner: repo.owner, Root: base,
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

func (r *WindowReconcile) readPullFiles(outer context.Context, repo windowRepo, head PullRequestHead, names *windowFileNames, postpone *[]PullRequestHead, aged bool, cost *windowPassCost) (stored, capped bool, err error) {
	ctx, cancel := r.clock.WithTimeout(outer, windowFileReadTimeout)
	defer cancel()
	defer func() {
		if err != nil && !windowReadEnds(outer, err) && !errors.Is(err, errWindowFileBootstrapBudgetSpent) {
			if _, failureErr := duty.ExecFenced(outer, r.pool, `
				insert into merge_window_file_failures (repo, number, head_sha, base_ref, failed_at)
				values ($1, $2, $3, $4, clock_timestamp())
				on conflict (repo, number) do update set head_sha = excluded.head_sha, base_ref = excluded.base_ref,
					failed_at = excluded.failed_at`,
				repo.full, head.Number, head.HeadSHA, head.BaseRef); failureErr != nil {
				err = errors.Join(err, fmt.Errorf("record the failed read: %w", failureErr))
			}
		}
	}()
	list, byREST := names.list()
	if list == nil {
		if list, err = r.listPullFiles(ctx, repo, head, byREST, postpone, aged, cost); err != nil || list == nil {
			return false, false, err
		}
	}
	stored, err = r.storePullFiles(ctx, repo, head, *list, aged)
	return stored, stored && list.unread != "", err
}

func (r *WindowReconcile) listPullFiles(ctx context.Context, repo windowRepo, head PullRequestHead, byREST string, postpone *[]PullRequestHead, aged bool, cost *windowPassCost) (*windowFileList, error) {
	lists, err := r.savedFileLists(ctx, repo, []PullRequestHead{head}, aged)
	if err != nil {
		return nil, err
	}
	saved := lists[0]
	if !saved.due(aged) {
		return nil, nil
	}
	if saved.catchUp {
		if postpone != nil {
			*postpone = append(*postpone, head)
			return nil, nil
		}
		byREST = windowRESTBaseMoved
		ctx = githubapp.WithRESTRequestPermit(ctx, r.permitBootstrapFileRequest)
	}
	if cost.filesByREST == nil {
		cost.filesByREST = map[string]int{}
	}
	cost.filesByREST[byREST]++
	listed, err := ListPullRequestFiles(ctx, r.clock, r.github, repo.owner, repo.name, head.Number)
	var tooLarge *githubapp.PullRequestFilesPageTooLargeError
	pageTooLarge := errors.As(err, &tooLarge)
	if err != nil && !pageTooLarge {
		return nil, err
	}
	token, err := r.github.RepositoryToken(ctx, repo.owner, repo.name)
	if err != nil {
		return nil, err
	}
	pull, err := fetchPullRequestPayload(ctx, r.clock, r.github, token, repo.owner, repo.name, head.Number)
	if err != nil {
		return nil, err
	}
	if pull.Head.SHA != head.HeadSHA || pull.Base.Ref != head.BaseRef {
		return nil, fmt.Errorf("GitHub's #%d is at %s on %s after its files were listed, not at %s on %s", head.Number, pull.Head.SHA, pull.Base.Ref, head.HeadSHA, head.BaseRef)
	}
	list := &windowFileList{saved: saved, started: saved.asked, open: pull.State == "open",
		changed: pull.ChangedFiles, additions: pull.Additions, deletions: pull.Deletions}
	if pageTooLarge {
		list.unread = fmt.Sprintf("a page of GitHub's file list passes the %d-byte bound", tooLarge.Limit)
		return list, nil
	}
	if len(listed) >= PullRequestFilesMost && pull.ChangedFiles > PullRequestFilesMost {
		list.unread = windowFilesUnlisted(pull.ChangedFiles)
		return list, nil
	}
	files := make([]string, 0, len(listed))
	for _, f := range listed {
		files = append(files, f.Filename)
	}
	slices.Sort(files)
	files = slices.Compact(files)
	if pull.ChangedFiles != len(files) {
		return nil, fmt.Errorf("GitHub lists %d entries of #%d naming %d files, but counts %d", len(listed), head.Number, len(files), pull.ChangedFiles)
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
	list.files = files
	return list, nil
}

func (r *WindowReconcile) storePullFiles(ctx context.Context, repo windowRepo, head PullRequestHead, list windowFileList, aged bool) (bool, error) {
	if aged {
		if list.unread != "" {
			return false, errors.New(list.unread)
		}
		if !list.open {
			return false, nil
		}
		return r.replaceAgedFileList(ctx, head, list)
	}
	_, err := duty.ExecFenced(ctx, r.pool, `
		insert into pull_request_window_files (repo, number, head_sha, base_ref, files, unread, read_at, changed_files, additions, deletions)
		values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)
		on conflict (repo, number) do update set head_sha = excluded.head_sha, base_ref = excluded.base_ref,
			files = excluded.files, unread = excluded.unread, read_at = excluded.read_at,
			changed_files = excluded.changed_files, additions = excluded.additions, deletions = excluded.deletions`,
		repo.full, head.Number, head.HeadSHA, head.BaseRef, append([]string{}, list.files...), list.unread, list.started, list.changed, list.additions, list.deletions)
	return err == nil, err
}

func (r *WindowReconcile) replaceAgedFileList(ctx context.Context, head PullRequestHead, list windowFileList) (bool, error) {
	tx, err := duty.BeginFenced(ctx, r.pool, pgx.TxOptions{})
	if err != nil {
		return false, err
	}
	defer rollbackOnItsOwnContext(ctx, tx)
	if err := lockWindowBase(ctx, tx, head.Repo); err != nil {
		return false, err
	}
	if err := lockWindowFacts(ctx, tx, head.Repo, head.Number); err != nil {
		return false, err
	}
	var wrote bool
	err = tx.QueryRow(ctx, `
		with refreshed as (
			update pull_request_window_files kept set
				files = $5, read_at = $6, changed_files = $7, additions = $8, deletions = $9
			where kept.repo = $1 and kept.number = $2 and kept.head_sha = $3 and kept.base_ref = $4 and kept.read_at = $10
				and exists (select from `+windowCurrentFiles+`
					`+windowOpenFileHead+`
					where c.repo = kept.repo and c.number = kept.number and c.unread = ''
						and (w.changed_files is null or w.head_sha = c.head_sha)
						and array[w.changed_files, w.additions, w.deletions] is not distinct from $11::bigint[]
						and not exists (select from merge_window_base_force_pushes p
							where p.repo = c.repo and p.base_ref = c.base_ref and p.invalidated_at >= $6)
						and `+windowFilesCounted+`)
			returning kept.repo, kept.number, kept.head_sha, kept.changed_files, kept.additions, kept.deletions
		), counted as (
			update pull_request_window_facts w
			set file_counts_read_at = $6, changed_files = f.changed_files, additions = f.additions, deletions = f.deletions
			from refreshed f
			where w.repo = f.repo and w.number = f.number and w.head_sha = f.head_sha and w.changed_files is not null
				and (w.changed_files, w.additions, w.deletions) is distinct from (f.changed_files, f.additions, f.deletions)
		)
		select exists (select from refreshed)`,
		head.Repo, head.Number, head.HeadSHA, head.BaseRef, list.files, list.started, list.changed, list.additions, list.deletions, *list.saved.readAt, list.saved.counts).Scan(&wrote)
	if err != nil || !wrote {
		return false, err
	}
	err = tx.Commit(ctx)
	return err == nil, err
}

const (
	windowCurrentFiles = `merge_window_current_file_lists c
		join pull_request_window_files f on f.repo = c.repo and f.number = c.number
		left join pull_request_window_facts w on w.repo = c.repo and w.number = c.number`
	windowOpenFileHead = `join pull_request_heads h on lower(h.repo) = lower(c.repo) and h.number = c.number and h.state = 'open'
			and h.head_sha = c.head_sha and h.base_ref = c.base_ref`
	windowFilesCounted = `(w.changed_files is null or (f.changed_files is not distinct from w.changed_files
		and f.additions is not distinct from w.additions and f.deletions is not distinct from w.deletions))`
)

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
		`+windowOpenFileHead+`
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
