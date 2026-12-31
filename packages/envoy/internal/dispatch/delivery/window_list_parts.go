package delivery

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

const (
	windowListWhole  = 2000
	windowListPages  = 20
	windowListPoints = 40
	windowListTime   = 150 * time.Second

	windowAfterParts = 30 * time.Second
	windowBeforePart = 30 * time.Second
	windowViewsOver  = 10 * time.Second

	windowRoundRepairs    = 400
	windowRepairsPerQuery = 50

	windowTurnPages = 4

	windowFirstRoundHeads        = 50
	windowFirstRoundWaitingHeads = 25
)

type windowListLimits struct {
	whole, pages int
	conflicts    int
	points       int64
	time         time.Duration
}

type windowTurn struct {
	parts   bool
	through *windowEventsThrough
	end     time.Time
}

func (r *WindowReconcile) turnShares(ctx context.Context, repos []string) ([]int, error) {
	shares := make([]int, len(repos))
	var errs []error
	for i, repo := range repos {
		var owed, approvals int
		if err := r.pool.QueryRow(ctx, `select (select count(*) from merge_window_repairs where repo = $1), cardinality(array(`+windowApprovalsDue+`))`,
			repo, mergewindow.UnreadReviews).Scan(&owed, &approvals); err != nil {
			errs = append(errs, fmt.Errorf("merge window %s: count what waits: %w", repo, err))
		}
		perQuery := r.repairsPerQuery(repo)
		shares[i] = (approvals+windowPullsPerQuery-1)/windowPullsPerQuery + (min(owed, windowRoundRepairs)+perQuery-1)/perQuery + windowTurnPages
	}
	return shares, errors.Join(errs...)
}

func (r *WindowReconcile) repairsPerQuery(repo string) int {
	if r.repairsFailed[repo] {
		return windowPullsPerQuery
	}
	return windowRepairsPerQuery
}

func (r *WindowReconcile) turnOf(passEnd time.Time, shares []int, through *windowEventsThrough) windowTurn {
	now, all := r.clock.Now(), 0
	for _, share := range shares {
		all += share
	}
	return windowTurn{parts: true, through: through, end: now.Add((passEnd.Sub(now) - windowAfterParts) * time.Duration(shares[0]) / time.Duration(all))}
}

func (t windowTurn) waitingEnd() time.Time { return t.end.Add(-windowBeforePart) }

type windowRound struct {
	cursor  *string
	after   int
	started time.Time
	base    string
	moved   *time.Time

	pass  time.Time
	first bool
	last  bool
	owed  []int
	read  map[int]bool
}

func (round *windowRound) uncounted() []string {
	switch {
	case len(round.owed) > windowRoundRepairs:
		return []string{windowLeftBound}
	case slices.ContainsFunc(round.owed, func(n int) bool { return !round.read[n] }):
		return []string{windowLeftFailed}
	}
	return nil
}

type windowOpenList struct {
	begun, withClaims bool
	files             *windowFileRecoveryBatch
	page              *windowOpenPage
	cursor            *string
	high              int
	ended             bool
	full              func(windowOpenPage) bool
}

type windowOpenPage struct {
	data    windowOpenRead
	started time.Time
	points  int64
	err     error
}

func (p windowOpenPage) total() int {
	if p.err != nil || p.data.Repository == nil || p.data.Repository.PullRequests == nil {
		return 0
	}
	return p.data.Repository.PullRequests.TotalCount
}

func (r *WindowReconcile) nextOpenPage(ctx context.Context, repo windowRepo, list *windowOpenList, cost *windowPassCost) windowOpenPage {
	if page := list.page; page != nil {
		list.page = nil
		return *page
	}
	if !list.begun {
		withClaims, err := r.listBringsClaims(ctx, repo)
		if err != nil {
			return windowOpenPage{err: err}
		}
		list.begun, list.withClaims = true, withClaims
	}
	before := cost.points
	data, started, err := r.queryOpenPage(ctx, repo, list.cursor, list.withClaims, list.files != nil, cost)
	if _, limited := githubapp.AsRateLimit(err); err != nil && list.files != nil && !limited && ctx.Err() == nil {
		r.logger.Warn("dispatch: merge window file-list recovery query failed", "repo", repo.full, "error", err)
		list.files.complete, list.files = false, nil
		data, started, err = r.queryOpenPage(ctx, repo, list.cursor, list.withClaims, false, cost)
	}
	return windowOpenPage{data: data, started: started, points: cost.points - before, err: err}
}

type windowHeadBudget struct {
	left       int
	part, ends bool
}

var errWindowHeadReadsSpent = errors.New("this pass has read as many head rows by REST as the first read of a repository may")

func (r *WindowReconcile) takeHeadRead(ctx context.Context, repo windowRepo, number int, heads *windowHeadBudget) (take, spent bool, err error) {
	if heads == nil {
		return true, false, nil
	}
	if heads.part {
		var tried bool
		if err := r.pool.QueryRow(ctx, `
			select exists (select from pull_request_window_facts where repo = $1 and number = $2 and $3 = any(unread))`,
			repo.full, number, mergewindow.UnreadState).Scan(&tried); err != nil || tried {
			return false, false, err
		}
	}
	if heads.left == 0 {
		return false, true, nil
	}
	heads.left--
	return true, false, nil
}

func (r *WindowReconcile) takePartFiles(full string, round *windowRound) bool {
	kept := round.started.Equal(round.pass) || r.partFiles[full].Equal(round.started)
	delete(r.partFiles, full)
	return kept
}

func (r *WindowReconcile) keepPartFiles(full string, round *windowRound) {
	if r.partFiles == nil {
		r.partFiles = map[string]time.Time{}
	}
	r.partFiles[full] = round.started
}

const windowListPlaceClear = `list_cursor = null, list_after = null, list_started_at = null, list_base_sha = null, list_base_moved_at = null`

func (r *WindowReconcile) loadRound(ctx context.Context, full string, round *windowRound) (bool, error) {
	place := *round
	err := r.pool.QueryRow(ctx, `
		select a.list_cursor, a.list_after, a.list_started_at, a.list_base_sha, a.list_base_moved_at
		from merge_window_reconcile_attempts a left join merge_window_repositories w on w.repo = a.repo
		where a.repo = $1 and a.list_started_at > coalesce(w.complete_read_at, '-infinity')
			and not exists (select from merge_window_event_gaps g where (g.repo is null or g.repo = a.repo) and g.recorded_at >= a.list_started_at)`,
		full).Scan(&place.cursor, &place.after, &place.started, &place.base, &place.moved)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if place.base != round.base {
		place.base, place.moved = round.base, &round.pass
	}
	*round = place
	return true, nil
}

func (r *WindowReconcile) storeListPlace(ctx context.Context, full string, round *windowRound) error {
	_, err := duty.ExecFenced(ctx, r.pool, `
		update merge_window_reconcile_attempts set list_cursor = $2, list_after = $3, list_started_at = $4, list_base_sha = $5, list_base_moved_at = $6
		where repo = $1`, full, round.cursor, round.after, round.started, round.base, round.moved)
	return err
}

func (r *WindowReconcile) dropListPlace(ctx context.Context, full string, at time.Time) error {
	_, err := duty.ExecFenced(ctx, r.pool, `
		with dropped as (update merge_window_reconcile_attempts set `+windowListPlaceClear+` where repo = $1)
		update merge_window_repositories set base_moved_at = greatest(base_moved_at, $2) where repo = $1`, full, at)
	return err
}

func (r *WindowReconcile) readRound(ctx context.Context, repo windowRepo, round *windowRound, list *windowOpenList, turn windowTurn, checkMode bool, repairs *windowRepairBatch, cost *windowPassCost) (stage string, err error) {
	begin, pages, points := r.clock.Now(), cost.openPages, cost.points
	round.read = map[int]bool{}
	if round.first {
		cost.heads = &windowHeadBudget{left: windowFirstRoundWaitingHeads}
		defer func() { cost.heads = nil }()
	}
	stage = "waiting pull requests"
	if err = r.readWaiting(githubrate.WithCaller(ctx, mergewindow.GitHubCaller), repo, round, turn, checkMode, cost); err == nil {
		stage, err = r.readPart(ctx, repo, round, list, turn, checkMode, repairs, cost)
	}
	checksBegin := r.clock.Now()
	checks, checksErr := r.readApprovedChecks(ctx, repo, turn, cost)
	if checksErr != nil {
		checksErr = fmt.Errorf("checks of approved pull requests: %w", checksErr)
	}
	now := r.clock.Now()
	cost.listParts++
	r.logger.Info("dispatch: merge window list part", "repo", repo.full, "round", round.started, "last", round.last, "after", round.after,
		"pages", cost.openPages-pages, "points", cost.points-points, "repairs_owed", len(round.owed),
		"checks", checks, "checks_time", now.Sub(checksBegin), "wall", now.Sub(begin))
	return stage, errors.Join(err, checksErr)
}

func (r *WindowReconcile) readWaiting(ctx context.Context, repo windowRepo, round *windowRound, turn windowTurn, checkMode bool, cost *windowPassCost) error {
	end := turn.waitingEnd()
	stops := func(what string, err error) bool {
		if err == nil {
			return false
		}
		if _, limited := githubapp.AsRateLimit(err); limited || ctx.Err() != nil {
			return true
		}
		r.logger.Warn("dispatch: merge window: a read before the part failed; what it asked for stays owed", "repo", repo.full, "read", what, "error", err)
		return false
	}
	var approvals []int
	if err := r.pool.QueryRow(ctx, `select array(`+windowApprovalsDue+`)`, repo.full, mergewindow.UnreadReviews).Scan(&approvals); err != nil {
		return err
	}
	asks, err := r.approvalCheckAsks(ctx, repo.full)
	if err != nil {
		return err
	}
	for numbers := range slices.Chunk(asks.with(approvals), windowPullsPerQuery) {
		if !r.clock.Now().Before(end) {
			break
		}
		var later []PullRequestHead
		if _, errs := r.readApprovals(ctx, repo, asks.of(numbers), numbers, &later, cost); stops("approvals", errors.Join(errs...)) {
			return errors.Join(errs...)
		}
	}
	owed, unseen, err := r.roundRepairsDue(ctx, repo, checkMode)
	if err != nil {
		return err
	}
	round.owed = owed
	if r.repairsFailed == nil {
		r.repairsFailed = map[string]bool{}
	}
	waiting, perQuery, failed := slices.Concat(owed[:min(len(owed), windowRoundRepairs)], unseen), r.repairsPerQuery(repo.full), false
	for len(waiting) != 0 && r.clock.Now().Before(end) {
		numbers := waiting[:min(perQuery, len(waiting))]
		repairs, err := r.loadWindowRepairs(ctx, repo.full, numbers)
		if err != nil {
			return err
		}
		repairs.read = round.read
		readErr := r.readDirectWithRepairs(ctx, repo, numbers, perQuery, nil, cost, repairs)
		if err := r.endListedRepairs(ctx, repo.full, repairs, checkMode); err != nil {
			return errors.Join(readErr, err)
		}
		if stops("repairs", readErr) {
			return readErr
		}
		failed = failed || readErr != nil && !slices.ContainsFunc(numbers, func(n int) bool { return round.read[n] })
		r.repairsFailed[repo.full] = failed
		if failed && len(numbers) > windowPullsPerQuery {
			perQuery = windowPullsPerQuery
			continue
		}
		waiting = waiting[len(numbers):]
	}
	return nil
}

func (r *WindowReconcile) roundRepairsDue(ctx context.Context, repo windowRepo, checkMode bool) (owed, unseen []int, err error) {
	statement, args := r.windowRepairCandidates(repo, checkMode, false)
	statement += fmt.Sprintf(`
		select number, stored from (
			select number, stored, row_number() over (partition by stored order by rank, owed_at nulls last, number) as place
			from (select number, bool_or(stored) as stored, min(rank) as rank, min(owed_at) as owed_at from due group by number) numbers
		) placed where place <= case when stored then $%d::integer else $%d::integer end
		order by stored desc, place`, len(args)+1, len(args)+2)
	rows, err := r.pool.Query(ctx, statement, append(args, windowRoundRepairs+1, windowRepairReads)...)
	if err != nil {
		return nil, nil, err
	}
	var number int
	var stored bool
	_, err = pgx.ForEachRow(rows, []any{&number, &stored}, func() error {
		if stored {
			owed = append(owed, number)
		} else {
			unseen = append(unseen, number)
		}
		return nil
	})
	return owed, unseen, err
}

func (r *WindowReconcile) readPart(ctx context.Context, repo windowRepo, round *windowRound, list *windowOpenList, turn windowTurn, checkMode bool, repairs *windowRepairBatch, cost *windowPassCost) (string, error) {
	end := r.clock.Now().Add(r.list.time / time.Duration(len(r.repos)))
	if turn.end.Before(end) {
		end = turn.end
	}
	if cost.heads != nil {
		cost.heads.left += windowFirstRoundHeads - windowFirstRoundWaitingHeads
		cost.heads.part, cost.heads.ends = true, true
	}
	var pages int
	var points int64
	list.cursor, list.high, repairs.read = round.cursor, round.after, round.read
	list.full = func(page windowOpenPage) bool {
		pages, points = pages+1, points+page.points
		return pages >= r.list.pages || points+page.points > r.list.points || !r.clock.Now().Before(end)
	}
	stage, listed, err := r.readListed(ctx, repo, list, round.after, checkMode, repairs, cost)
	var refused *windowRefusal
	if errors.As(err, &refused) && refused.kind == "INVALID_CURSOR_ARGUMENTS" {
		return stage, errors.Join(err, r.dropListPlace(ctx, repo.full, round.pass))
	}
	if !listed {
		return stage, err
	}
	if round.last = list.ended; !round.last && list.cursor != round.cursor {
		round.cursor, round.after = list.cursor, list.high
		if placeErr := r.storeListPlace(ctx, repo.full, round); placeErr != nil {
			return "place in the list", errors.Join(err, placeErr)
		}
	}
	return stage, err
}

func (r *WindowReconcile) readApprovedChecks(ctx context.Context, repo windowRepo, turn windowTurn, cost *windowPassCost) (int, error) {
	if ctx.Err() != nil {
		return 0, nil
	}
	rows, err := r.pool.Query(ctx, `
		select h.number, h.head_sha from pull_request_heads h
		join pull_request_window_facts f on f.repo = $1 and f.number = h.number and f.head_sha = h.head_sha
		where lower(h.repo) = lower($1) and h.state = 'open' and `+windowApprovedHead+`
		order by h.number <= $2, h.number`, repo.full, r.checksAfter[repo.full])
	if err != nil {
		return 0, err
	}
	heads, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (PullRequestHead, error) {
		var head PullRequestHead
		err := row.Scan(&head.Number, &head.HeadSHA)
		return head, err
	})
	if err != nil {
		return 0, err
	}
	if r.checksAfter == nil {
		r.checksAfter = map[string]int{}
	}
	end := turn.end.Add(windowViewsOver)
	read := 0
	var errs []error
	for _, head := range heads {
		if ctx.Err() != nil || !r.clock.Now().Before(end) {
			break
		}
		if !cost.checked[PullRequestKey{Repo: repo.full, Number: head.Number}] {
			if err := r.readChecks(ctx, repo, head.Number, head.HeadSHA, cost); err != nil {
				errs = append(errs, fmt.Errorf("#%d: %w", head.Number, err))
			}
			read++
		}
		r.checksAfter[repo.full] = head.Number
	}
	return read, errors.Join(errs...)
}

const windowApprovedHead = `(exists (select from pull_request_reviews r where r.repo = f.repo and r.number = f.number and r.state = 'APPROVED')
			or f.approval_check_run_id is not null and f.approval_check_head = h.head_sha)`
