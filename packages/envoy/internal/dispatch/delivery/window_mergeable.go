package delivery

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

func writeWindowMergeableRead(ctx context.Context, tx pgx.Tx, repo string, number int, head, base, answer string, started time.Time) error {
	_, err := tx.Exec(ctx, `
		update pull_request_window_facts
		set conflicting_head = case $5::text when 'CONFLICTING' then $3 when 'MERGEABLE' then null else conflicting_head end,
			conflicting_base_ref = case $5::text when 'CONFLICTING' then $4 when 'MERGEABLE' then null else conflicting_base_ref end,
			mergeable_head = case $5::text when 'MERGEABLE' then $3 else null end,
			mergeable_base_ref = case $5::text when 'MERGEABLE' then $4 else null end,
			mergeable_read_at = $6
		where repo = $1 and number = $2 and head_sha = $3`, repo, number, head, base, answer, started)
	return err
}

const (
	windowMergeableReads      = 20
	windowFirstMergeableReads = 5
)

// MergeableReadCaller is the caller kind of the REST reads that ask GitHub for the first time
// whether a pull request merges without a conflict (githubrate.WithCaller).
const MergeableReadCaller = "merge_window_mergeable"

type windowMergeableTarget struct {
	repo     string
	number   int
	head     string
	base     string
	answered bool
	kept     bool
}

func (r *WindowReconcile) WithMergeableReadSince(since time.Time, liveWindow time.Duration) *WindowReconcile {
	r.mergeableReadSince, r.mergeableLiveWindow = since, liveWindow
	return r
}

func (r *WindowReconcile) readBoundedStaleMergeability(ctx context.Context, cost *windowPassCost) error {
	repairCtx, cancel := r.clock.WithTimeout(ctx, windowMergeableTimeout)
	defer cancel()
	return r.readStaleMergeability(repairCtx, cost)
}

func (r *WindowReconcile) readStaleMergeability(ctx context.Context, cost *windowPassCost) error {
	r.mergeableMore = false
	if r.mergeableLiveWindow <= 0 {
		return errors.New("mergeability refresh needs a positive process liveness window")
	}
	targets, err := r.staleMergeables(ctx, r.repos, windowMergeableReads+1)
	if err != nil {
		return err
	}
	r.mergeableMore = len(targets) > windowMergeableReads
	targets = targets[:min(len(targets), windowMergeableReads)]
	byRepo := make(map[string][]windowMergeableTarget)
	var order, long []string
	for _, target := range targets {
		if _, seen := byRepo[target.repo]; !seen {
			parts, err := r.listTakesParts(ctx, target.repo)
			if err != nil {
				return err
			}
			if parts {
				long = append(long, target.repo)
			} else {
				order = append(order, target.repo)
			}
		}
		byRepo[target.repo] = append(byRepo[target.repo], target)
	}
	order = append(order, long...)
	var errs []error
	for _, full := range order {
		repo, err := settingRepo(full)
		if err == nil {
			err = r.readStaleTargets(cost.requests.Observe(ctx, full), repo, byRepo[full], slices.Contains(long, full), cost)
		}
		if err != nil {
			errs = append(errs, fmt.Errorf("mergeability refresh %s: %w", full, err))
		}
		if ctx.Err() != nil {
			break
		}
	}
	if len(errs) > 0 {
		r.mergeableMore = false
	}
	return errors.Join(errs...)
}

func (r *WindowReconcile) readStaleTargets(ctx context.Context, repo windowRepo, targets []windowMergeableTarget, long bool, cost *windowPassCost) error {
	if !long || r.fillsFailed >= windowFillsFailed || neverAnswered(targets) {
		return r.readMergeableTargets(ctx, repo, targets, cost)
	}
	filled, err := r.staleMergeables(ctx, []string{repo.full}, r.list.conflicts)
	if err != nil {
		return err
	}
	if len(filled) <= len(targets) {
		return r.readMergeableTargets(ctx, repo, targets, cost)
	}
	if err := r.recordMergeableAttempts(ctx, repo, targets); err != nil {
		return err
	}
	fillCtx, cancel := r.clock.WithTimeout(ctx, windowFillTimeout)
	defer cancel()
	answered, err := r.askMergeables(fillCtx, repo, filled, cost, false)
	if answered || windowReadEnds(ctx, err) {
		return err
	}
	r.fillsFailed++
	r.logger.Warn("dispatch: merge window: a filled read of mergeability failed; a query asks for the stalest alone",
		"repo", repo.full, "asked", len(filled), "error", err)
	_, err = r.askMergeables(ctx, repo, targets, cost, true)
	return err
}

func (r *WindowReconcile) staleMergeables(ctx context.Context, repos []string, most int) ([]windowMergeableTarget, error) {
	var ownCutoff *time.Time
	if !r.mergeableReadSince.IsZero() {
		ownCutoff = &r.mergeableReadSince
	}
	rows, err := r.pool.Query(ctx, `
		with cutoff as materialized (
			select greatest($2::timestamptz, (
				select max(b.read_since) from server_processes p
				join server_process_mergeable_barriers b on b.instance = p.instance
				where p.heartbeat_at > now() - make_interval(secs => $4))) as read_since
		)
		select f.repo, h.number, h.head_sha, h.base_ref, f.mergeable_read_at is not null
		from pull_request_heads h
		join pull_request_window_facts f on lower(f.repo) = lower(h.repo) and f.number = h.number
		left join merge_window_mergeable_attempts a on a.repo = f.repo and a.number = f.number
			and a.head_sha = f.head_sha
		cross join cutoff
		where cutoff.read_since is not null
			and lower(h.repo) in (select lower(unnest($1::text[]))) and h.state = 'open'
			and f.head_sha = h.head_sha
			and (f.mergeable_read_at is null or f.mergeable_read_at < cutoff.read_since)
		-- The stalest observation or repair attempt first, so an answer GitHub omitted waits
		-- behind heads nobody tried since, and an ordinary head keeps its observation's place.
		-- Every head row of one facts row shares its rank.
		order by greatest(a.attempted_at, f.mergeable_read_at) nulls first, f.repo, h.number limit $3`,
		repos, ownCutoff, most, r.mergeableLiveWindow.Seconds())
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (windowMergeableTarget, error) {
		var target windowMergeableTarget
		err := row.Scan(&target.repo, &target.number, &target.head, &target.base, &target.answered)
		return target, err
	})
}

const (
	windowFillsFailed = 2
	windowFillTimeout = 30 * time.Second

	windowApprovedMergeableReads   = 200
	windowApprovedMergeableQueries = 5
	windowUnansweredQueries        = 3
)

func (r *WindowReconcile) readApprovedMergeability(ctx context.Context, repos []string, cost *windowPassCost) {
	for _, full := range repos {
		if ctx.Err() != nil {
			return
		}
		if err := r.readApprovedMergeabilityOf(ctx, full, cost); err != nil {
			r.logger.Warn("dispatch: merge window: ask again about the conflicts of approved pull requests", "repo", full, "error", err)
		}
	}
}

func (r *WindowReconcile) readApprovedMergeabilityOf(ctx context.Context, full string, cost *windowPassCost) error {
	repo, err := settingRepo(full)
	if err != nil {
		return err
	}
	if parts, err := r.listTakesParts(ctx, full); err != nil || !parts {
		return err
	}
	most := r.list.conflicts * windowApprovedMergeableQueries
	rows, err := r.pool.Query(ctx, `
		with asked as (
			select h.number, h.head_sha, h.base_ref, f.mergeable_read_at, greatest(a.attempted_at, f.mergeable_read_at) as asked_at,
				coalesce(f.mergeable_head = h.head_sha and f.mergeable_base_ref = h.base_ref, false)
					or coalesce(f.conflicting_head = h.head_sha and f.conflicting_base_ref = h.base_ref, false) as kept
			from pull_request_heads h
			join pull_request_window_facts f on f.repo = $1 and f.number = h.number and f.head_sha = h.head_sha
			left join merge_window_mergeable_attempts a on a.repo = f.repo and a.number = f.number and a.head_sha = f.head_sha
			where lower(h.repo) = lower($1) and h.state = 'open' and `+windowApprovedHead+`
		), due as (
			select asked.*, row_number() over (partition by kept order by asked_at nulls first, number) as place
			from asked
			left join merge_window_repositories w on w.repo = $1
			left join merge_window_reconcile_attempts p on p.repo = $1
			where not kept or base_ref = w.default_branch and mergeable_read_at < greatest(w.base_moved_at, p.list_base_moved_at)
		)
		select $1::text, number, head_sha, base_ref, mergeable_read_at is not null, kept from due where place <= $2 order by kept, place`, full, most)
	if err != nil {
		return err
	}
	targets, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (windowMergeableTarget, error) {
		var target windowMergeableTarget
		err := row.Scan(&target.repo, &target.number, &target.head, &target.base, &target.answered, &target.kept)
		return target, err
	})
	if err != nil {
		return err
	}
	unanswered := targets
	var older []windowMergeableTarget
	if i := slices.IndexFunc(targets, func(target windowMergeableTarget) bool { return target.kept }); i >= 0 {
		unanswered, older = targets[:min(i, windowUnansweredQueries*r.list.conflicts)], targets[i:]
	}
	batches := slices.AppendSeq(slices.Collect(slices.Chunk(unanswered, r.list.conflicts)), slices.Chunk(older, r.list.conflicts))
	var errs []error
	for _, batch := range batches[:min(len(batches), windowApprovedMergeableQueries)] {
		err := r.readMergeableTargets(cost.requests.Observe(ctx, full), repo, batch, cost)
		errs = append(errs, err)
		if windowReadEnds(ctx, err) {
			break
		}
	}
	return errors.Join(errs...)
}

func (r *WindowReconcile) listTakesParts(ctx context.Context, full string) (bool, error) {
	var parts bool
	err := r.pool.QueryRow(ctx, `
		select exists (select from merge_window_reconcile_attempts a left join merge_window_repositories w on w.repo = a.repo
				where a.repo = $1 and a.list_started_at > coalesce(w.complete_read_at, '-infinity'))
			or (select count(*) from (select from pull_request_heads where lower(repo) = lower($1) and state = 'open' limit $2::integer + 1) open) > $2`,
		full, r.list.whole).Scan(&parts)
	return parts, err
}

func (r *WindowReconcile) readMergeableTargets(ctx context.Context, repo windowRepo, targets []windowMergeableTarget, cost *windowPassCost) error {
	if err := r.recordMergeableAttempts(ctx, repo, targets); err != nil {
		return err
	}
	if neverAnswered(targets) {
		left, err := r.readFirstMergeables(ctx, repo, targets)
		if err != nil || len(left) == 0 {
			return err
		}
		targets = left
	}
	_, err := r.askMergeables(ctx, repo, targets, cost, true)
	return err
}

func neverAnswered(targets []windowMergeableTarget) bool {
	return len(targets) <= windowFirstMergeableReads && !slices.ContainsFunc(targets, func(target windowMergeableTarget) bool { return target.answered })
}

func (r *WindowReconcile) recordMergeableAttempts(ctx context.Context, repo windowRepo, targets []windowMergeableTarget) error {
	numbers := make([]int, len(targets))
	heads := make([]string, len(targets))
	for i, target := range targets {
		numbers[i], heads[i] = target.number, target.head
	}
	if _, err := duty.ExecFenced(ctx, r.pool, `
		insert into merge_window_mergeable_attempts (repo, number, head_sha, attempted_at)
		select distinct on (target.number) $1, target.number, target.head, clock_timestamp()
		from unnest($2::integer[], $3::text[]) as target(number, head)
		order by target.number
		on conflict (repo, number) do update set head_sha = excluded.head_sha,
			attempted_at = excluded.attempted_at`,
		repo.full, numbers, heads); err != nil {
		return fmt.Errorf("record mergeability attempts: %w", err)
	}
	return nil
}

func (r *WindowReconcile) askMergeables(ctx context.Context, repo windowRepo, targets []windowMergeableTarget, cost *windowPassCost, again bool) (answered bool, err error) {
	numbers := make([]int, len(targets))
	for i, target := range targets {
		numbers[i] = target.number
	}
	vars := windowPullVariables{Owner: repo.owner, Name: repo.name, Numbers: numbers}
	var declared, fields strings.Builder
	for i := range targets {
		fmt.Fprintf(&declared, ",$n%d:Int!", i)
		fmt.Fprintf(&fields, " p%d:pullRequest(number:$n%d){number state headRefOid baseRefName mergeable}", i, i)
	}
	var data windowDirectRead
	started, err := r.send(ctx, repo, `query($owner:String!,$name:String!`+declared.String()+`){repository(owner:$owner,name:$name){nameWithOwner`+fields.String()+`}rateLimit{cost}}`, vars, &data, cost, again)
	if err != nil {
		return false, err
	}
	if data.Repository == nil {
		return false, errors.New("the mergeability read answered no repository")
	}
	if _, err := repo.spelledAs(data.Repository.NameWithOwner); err != nil {
		return false, err
	}
	var failed []error
	for i, target := range targets {
		alias := "p" + strconv.Itoa(i)
		p, present := data.Repository.Pulls[alias]
		if !present {
			cost.missingPullAliases++
			continue
		}
		if failure := data.Repository.failures[alias]; failure != nil {
			failed = append(failed, fmt.Errorf("the mergeability read of #%d: %w", target.number, failure))
			continue
		}
		answer := ""
		if p != nil && p.Number == target.number && p.State == "OPEN" && p.Head == target.head && p.BaseRef == target.base {
			answer = p.Mergeable
		}
		if target.kept && answer != "MERGEABLE" && answer != "CONFLICTING" {
			continue
		}
		if err := r.writeMergeableTarget(ctx, target, answer, started); err != nil {
			return true, errors.Join(append(failed, err)...)
		}
	}
	return true, errors.Join(failed...)
}

func (r *WindowReconcile) readFirstMergeables(ctx context.Context, repo windowRepo, targets []windowMergeableTarget) ([]windowMergeableTarget, error) {
	ctx = githubrate.WithCaller(ctx, MergeableReadCaller)
	token, err := r.github.RepositoryToken(ctx, repo.owner, repo.name)
	if err != nil {
		return nil, err
	}
	for i, target := range targets {
		started, err := r.windowClock(ctx)
		if err != nil {
			return nil, err
		}
		answer, err := r.askMergeable(ctx, token, repo, target)
		if err != nil {
			r.logger.Warn("dispatch: merge window: the first read of a pull request's mergeability failed; a query asks for each one left",
				"repo", repo.full, "number", target.number, "left", len(targets)-i, "error", err)
			return targets[i:], nil
		}
		if err := r.writeMergeableTarget(ctx, target, answer, started); err != nil {
			return nil, err
		}
	}
	return nil, nil
}

func (r *WindowReconcile) askMergeable(ctx context.Context, token string, repo windowRepo, target windowMergeableTarget) (string, error) {
	path := githubapp.RepoPath(repo.owner, repo.name) + "/pulls/" + strconv.Itoa(target.number)
	body, status, header, err := r.github.Read(githubapp.Unconditional(ctx), token, path)
	if err == nil {
		err = githubapp.CheckRepositoryResponse(status, header, body, repo.full, path)
	}
	if err != nil {
		return "", err
	}
	var pull pullRequestPayload
	if err := json.Unmarshal(body, &pull); err != nil {
		return "", fmt.Errorf("decode GET %s: %w", path, err)
	}
	if _, err := repo.spelledAs(pull.Base.Repo.FullName); err != nil {
		return "", err
	}
	if pull.Number != target.number || pull.State != "open" || pull.Head.SHA != target.head || pull.Base.Ref != target.base || pull.Mergeable == nil {
		return mergewindow.MergeableUnknown, nil
	}
	if *pull.Mergeable {
		return mergewindow.MergeableYes, nil
	}
	return mergewindow.MergeableConflicting, nil
}

func (r *WindowReconcile) writeMergeableTarget(ctx context.Context, target windowMergeableTarget, answer string, started time.Time) error {
	tx, err := duty.BeginFenced(ctx, r.pool, pgx.TxOptions{})
	if err != nil {
		return err
	}
	defer rollbackOnItsOwnContext(ctx, tx)
	var older bool
	var head string
	switch err := tx.QueryRow(ctx, `
		select updated_at < $3, head_sha from pull_request_window_facts
		where repo = $1 and number = $2 for update`, target.repo, target.number, started).Scan(&older, &head); {
	case errors.Is(err, pgx.ErrNoRows):
		return nil
	case err != nil:
		return err
	}
	if !older || head != target.head {
		return tx.Commit(ctx)
	}
	var current bool
	if err := tx.QueryRow(ctx, `
		select exists (select from pull_request_heads where lower(repo) = lower($1) and number = $2
			and state = 'open' and head_sha = $3 and base_ref = $4)`,
		target.repo, target.number, target.head, target.base).Scan(&current); err != nil {
		return err
	}
	if current {
		if err := writeWindowMergeableRead(ctx, tx, target.repo, target.number, target.head, target.base, answer, started); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `select pg_notify($1, $2)`, mergewindow.MergeWindowChannel, target.repo); err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}
