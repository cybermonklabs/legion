package cievents

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/duty"
)

type intakeMoment struct {
	now, cutoff, answersThrough time.Time
	known                       bool
}

const (
	lookGroup      = 500
	newGroupsFirst = 2
	looksLast      = 15 * time.Second
	lookKept       = 30 * 24 * time.Hour
)

const needsReadWhole = `(10, 12)`

func isReadWhole(need int) bool { return need == 10 || need == 12 }

// needScope lists each head that the looks cover: the current and recent heads of pull requests and the former
// heads of open ones, each under its row's repository and under its head repository
// (pull_request_head_repository, as the view ci_repair_needs keys a fork's head), the merge-group and
// default-branch heads of 3 days, and the heads whose look owes a read. One scan of pull_request_heads, and one of
// pull_request_former_heads, gives both keys of a head through unnest, as the view does, and the group merges the
// two rows where the keys are the same. Each unnest is in a subquery of its own: a set-returning function in one arm
// of a union keeps a filter on that column out of every arm, and endLooks filters the scope on repo and head_sha.
// Thus both filters go into each arm. In a subquery, only head_sha goes on into the scan (pull_request_heads_commit,
// pull_request_former_heads_head), and the repo filter stays above the unnest.
const needScope = `select repo, head_sha, bool_or(open) as open, bool_or(quiet) and not bool_or(former) as quiet, bool_or(askable) as askable from (
		select k.repo, k.head_sha, k.open, true as quiet, false as former, true as askable from (
			select unnest(array[lower(h.repo), lower(pull_request_head_repository(h.repo, h.head_repo, h.read_via))]) as repo, h.head_sha, h.state = 'open' as open
			from pull_request_heads h
			where h.state = 'open' or (h.state = 'merged' and coalesce(h.merged_at, h.event_at) > now() - interval '30 days')
		) k
		union all
		select k.repo, k.head_sha, false, false, true, true from (
			select unnest(array[lower(f.repo), lower(pull_request_head_repository(h.repo, h.head_repo, h.read_via))]) as repo, f.head_sha
			from pull_request_former_heads f
			join pull_request_heads h on h.repo = f.repo and h.number = f.number and h.state = 'open'
		) k
		union all
		select lower(w.repo), w.head_sha, false, true, false, false from ci_workflow_runs w
		where (w.event = 'merge_group' or w.on_default_branch) and (w.event = 'merge_group' or w.event = 'push')
			and w.first_stored_at > now() - interval '3 days' and not w.stub
		union all
		select l.repo, l.head_sha, false, false, false, false from ci_repair_looks l where l.owes) heads
	group by repo, head_sha`

type needRow struct {
	owed
	headLast, gaveUp, lastRead *time.Time
	headOpen, heldBack         bool
}

func (n *needRow) columns() []any {
	return []any{&n.object.Kind, &n.object.ID, &n.object.Name, &n.object.Repo, &n.object.HeadSHA, &n.suiteID, &n.object.Attempt, &n.need, &n.origin,
		&n.due, &n.neverRead, &n.requests, &n.headLast, &n.gaveUp, &n.lastRead, &n.canHold, &n.headOpen, &n.heldBack}
}

// needRows reads source's needs in the columns of needRow. Its last column (heldBack) holds a need 12 back while the
// lane's gap can still grow or a loss recovery waits, and any other need while a receipt debt at its head owes a read
// (receiptDebtOwes).
func needRows(source string) string {
	return needRowsHeldBy(source, `case when n.need = 12 then `+gapCanGrow+` or `+receiptsUnmatched+`
			else `+receiptDebtOwes+` end`)
}

// receiptDebtOwes: an uncovered receipt at the need's head and object owes its read to a recovery.
var receiptDebtOwes = `exists (select 1 from ci_receipt_debts u
				where u.repo = lower(n.repo) and u.head_sha = n.head_sha
					and (u.kind <> 'status' or n.kind = 'status' and u.context = n.object_name)
					and u.raw_stream = $5
					and u.stream_epoch = (select stream_epoch from ci_event_positions where durable = $6 and worker = 0)
					and ` + uncoveredReceipt + ` and ` + recoveryOwes("$1", "$7") + `)`

// needRowsHeldBy is needRows with heldBack given.
func needRowsHeldBy(source, heldBack string) string {
	return `select n.kind, n.object_id, n.object_name, n.repo, n.head_sha, n.suite_id, n.attempt, n.need, n.origin,
			case when n.read_at is null or n.read_at < n.origin then
				n.origin + case n.need
					when 4 then interval '0' when 5 then interval '0' when 12 then interval '0'
					when 6 then $3::bigint * interval '1 microsecond'
					when 9 then ($2::bigint + $1::bigint) * interval '1 microsecond'
					else $2::bigint * interval '1 microsecond' end
			else n.read_at + least(greatest($1::bigint * interval '1 microsecond', n.read_at - n.origin),
				$4::bigint * interval '1 microsecond') end,
			n.read_at is null or n.read_at < n.origin, n.requests, n.head_last_delivery_at, n.gave_up_at, coalesce(n.read_at, n.gave_up_at), n.can_hold,
			exists (select 1 from pull_request_heads h where lower(h.repo) = lower(n.repo) and h.head_sha = n.head_sha and h.state = 'open'),
			` + heldBack + `
		from ` + source
}

func (s *RepairStep) needWaits(answersThrough time.Time) []any {
	return []any{s.Waits.W.Microseconds(), s.Waits.G.Microseconds(), s.Waits.GJob.Microseconds(), longestWait.Microseconds(),
		s.Publisher.CopyStream(), copyPositionKey(s.Publisher.CopyStream()), answersThrough}
}

const lookRules = `with recursive own as materialized (
		select relnamespace as schema from pg_class where oid = 'public.ci_repair_needs'::regclass
	), parts as materialized (
		select p.proname::text as name, pg_get_functiondef(p.oid) as body from pg_proc p join own on own.schema = p.pronamespace where p.prokind = 'f'
		union all
		select c.relname::text, pg_get_viewdef(c.oid) from pg_class c join own on own.schema = c.relnamespace where c.relkind in ('v', 'm')
	), reached(name, body) as (
		select name, body from parts where name = 'ci_repair_needs'
		union
		select p.name, p.body from reached r join parts p on case when strpos(r.body, p.name) > 0 then r.body ~ ('\m' || p.name || '\M') else false end
	)
	select hashtextextended(string_agg(name || ' ' || body, ' ' order by name, body), 0) from reached`

func readLookRules(ctx context.Context, tx pgx.Tx) (rules int64, err error) {
	if _, err := tx.Exec(ctx, `set local search_path = pg_catalog`); err != nil {
		return 0, err
	}
	err = tx.QueryRow(ctx, lookRules).Scan(&rules)
	return rules, err
}

type commitToLook struct {
	ref                       HeadRef
	new, open, quiet, askable bool
	looked                    *time.Time
}

type needSearch struct {
	rows                []needRow
	compared, wholeRead bool
	left                map[HeadRef]bool
}

func (s *RepairStep) searchNeeds(ctx context.Context, m intakeMoment) *needSearch {
	search := &needSearch{left: map[HeadRef]bool{}}
	err := s.underNeedsLimit(ctx, readOfAllCommits, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) (err error) {
		search.rows, err = collect(ctx, tx, needRows(`ci_repair_needs n where n.need in `+needsReadWhole), (*needRow).columns, s.needWaits(m.answersThrough)...)
		return err
	})
	if search.wholeRead = err == nil; err != nil && !errors.Is(err, errNeedsReadLimit) {
		s.log().Error("dispatch ci repair: read the needs that no commit's change shows", "error", err)
	}
	began := time.Now()
	rules, commits, err := s.commitsToLook(ctx)
	compared := time.Since(began)
	if err != nil {
		if !errors.Is(err, errNeedsReadLimit) {
			s.log().Error("dispatch ci repair: compare the commits with the looks at them; the pass reads no need of a commit", "error", err)
		}
		return search
	}
	search.compared = true
	for _, c := range commits {
		search.left[c.ref] = true
	}
	began = time.Now()
	size, owing := cmp.Or(s.commitsPerLook, lookGroup), map[HeadRef]bool{}
	for at := 0; at < len(commits) && ctx.Err() == nil && (at == 0 || time.Since(began) < cmp.Or(s.looksLast, looksLast)); at += size {
		group := commits[at:min(at+size, len(commits))]
		found, err := s.look(ctx, m, rules, group)
		if errors.Is(err, errNeedsReadLimit) {
			continue
		}
		if err != nil {
			s.log().Error("dispatch ci repair: read the needs of a group of commits", "commits", len(group), "first", group[0].ref.Repo+" "+group[0].ref.SHA, "error", err)
			continue
		}
		search.rows = append(search.rows, found...)
		for _, n := range found {
			owing[HeadRef{Repo: strings.ToLower(n.object.Repo), SHA: n.object.HeadSHA}] = true
		}
		for _, c := range group {
			delete(search.left, c.ref)
		}
	}
	if len(commits) != 0 {
		s.log().Info("dispatch ci repair: searched the needs", "commits", len(commits), "left", len(search.left), "owing", len(owing),
			"comparison_ms", compared.Milliseconds(), "looks_ms", time.Since(began).Milliseconds())
	}
	if err := s.endLooks(ctx); err != nil {
		s.log().Error("dispatch ci repair: end the looks at commits outside the scope", "error", err)
	}
	return search
}

func (s *RepairStep) commitsToLook(ctx context.Context) (rules int64, commits []commitToLook, err error) {
	if err := s.underNeedsLimit(ctx, readOfComparison, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) (err error) {
		rules, err = readLookRules(ctx, tx)
		return err
	}); err != nil {
		return 0, nil, fmt.Errorf("read the rules of the needs: %w", err)
	}
	err = s.underNeedsLimit(ctx, readOfComparison, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) (err error) {
		commits, err = collect(ctx, tx, `with scope as materialized (`+needScope+`), ids as materialized (
			select repo, ci_evidence_repository_id(repo) as id from (select distinct repo from scope) r
		)
		select s.repo, s.head_sha, l.repo is null or not since.changed, s.open, s.quiet, s.askable, l.looked_at
		from scope s join ids i on i.repo = s.repo
		left join ci_head_evidence named on named.repo = s.repo and named.head_sha = s.head_sha
		left join ci_head_evidence aliased on aliased.repo = 'id:' || i.id and aliased.head_sha = s.head_sha
		left join ci_repair_looks l on l.repo = s.repo and l.head_sha = s.head_sha
		cross join lateral (select l.owes or l.quiet <> s.quiet or l.askable <> s.askable or l.repository_id <> coalesce(i.id, 0)
			or l.generation <> coalesce(named.generation, 0) + coalesce(aliased.generation, 0) as changed) since
		where l.repo is null or l.rules <> $1 or since.changed`, func(c *commitToLook) []any {
			return []any{&c.ref.Repo, &c.ref.SHA, &c.new, &c.open, &c.quiet, &c.askable, &c.looked}
		}, rules)
		return err
	})
	if err != nil {
		return 0, nil, err
	}
	slices.SortFunc(commits, func(a, b commitToLook) int {
		return cmp.Or(compareBool(b.new, a.new), compareBool(b.open && b.new, a.open && a.new), utc(a.looked).Compare(utc(b.looked)),
			strings.Compare(a.ref.Repo, b.ref.Repo), strings.Compare(a.ref.SHA, b.ref.SHA))
	})
	news := slices.IndexFunc(commits, func(c commitToLook) bool { return !c.new })
	if first := newGroupsFirst * cmp.Or(s.commitsPerLook, lookGroup); news > first {
		commits = slices.Concat(commits[:first], commits[news:], commits[first:news])
	}
	return rules, commits, nil
}

func (s *RepairStep) look(ctx context.Context, m intakeMoment, rules int64, commits []commitToLook) ([]needRow, error) {
	type lookRow struct {
		place                    int
		stamp                    bool
		generation, repositoryID int64
		needRow
	}
	refs, quiet, askable := make([]HeadRef, len(commits)), make([]bool, len(commits)), make([]bool, len(commits))
	for i, c := range commits {
		refs[i], quiet[i], askable[i] = c.ref, c.quiet, c.askable
	}
	asked := askHeads(refs)
	generations, ids, owes := slices.Repeat([]int64{-1}, len(refs)), make([]int64, len(refs)), slices.Repeat([]bool{true}, len(refs))
	var rows []lookRow
	// The look reads ci_repair_head_needs, the needs 1 to 9 of ci_repair_needs: no need of needsReadWhole. A read of
	// ci_repair_needs would plan the arms of the needs 10 and 12 before it found them empty. So its heldBack is
	// receiptDebtOwes alone: needRows' branch for need 12 would never run, and its two subqueries would still be planned.
	err := s.underNeedsLimit(ctx, readOfGroup, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) (err error) {
		rows, err = collect(ctx, tx, `select a.place, true, stamp.generation, stamp.repository_id, '', 0::bigint, '', '', '', 0::bigint, 0, 0, 'epoch'::timestamptz,
				'epoch'::timestamptz, false, 0, null::timestamptz, null::timestamptz, null::timestamptz, false, false, false
			from unnest($8::text[], $9::text[]) with ordinality a(repo, head_sha, place)
			cross join lateral ci_window_evidence_stamp(a.repo, a.head_sha) stamp
		union all
		select a.place, false, 0, 0, needs.*
			from unnest($8::text[], $9::text[]) with ordinality a(repo, head_sha, place)
			cross join lateral (`+needRowsHeldBy(`ci_repair_head_needs n where lower(n.repo) = a.repo and n.head_sha = a.head_sha offset 0`, receiptDebtOwes)+`) needs`,
			func(r *lookRow) []any {
				return append([]any{&r.place, &r.stamp, &r.generation, &r.repositoryID}, r.needRow.columns()...)
			}, append(s.needWaits(m.answersThrough), asked.repos, asked.shas)...)
		return err
	})
	var found []needRow
	if err != nil {
		rows = nil
	} else {
		clear(owes)
	}
	for _, r := range rows {
		if r.stamp {
			generations[r.place-1], ids[r.place-1] = r.generation, r.repositoryID
			continue
		}
		owes[r.place-1], found = true, append(found, r.needRow)
	}
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if _, writeErr := duty.ExecFenced(ctx, s.Pool, `insert into ci_repair_looks (repo, head_sha, generation, repository_id, owes, quiet, askable, rules, looked_at)
			select q.repo, q.head_sha, q.generation, q.repository_id, q.owes, q.quiet, q.askable, $8, $9
			from unnest($1::text[], $2::text[], $3::bigint[], $4::bigint[], $5::boolean[], $6::boolean[], $7::boolean[])
				q(repo, head_sha, generation, repository_id, owes, quiet, askable)
			on conflict (repo, head_sha) do update set generation = excluded.generation, repository_id = excluded.repository_id, owes = excluded.owes,
				quiet = excluded.quiet, askable = excluded.askable, rules = excluded.rules, looked_at = excluded.looked_at`,
		asked.repos, asked.shas, generations, ids, owes, quiet, askable, rules, s.now()); writeErr != nil {
		if errors.Is(err, errNeedsReadLimit) {
			err = nil
		}
		err = errors.Join(err, fmt.Errorf("store the looks: %w", writeErr))
	}
	return found, err
}

func (s *RepairStep) endLooks(ctx context.Context) error {
	_, err := duty.ExecFenced(ctx, s.Pool, `delete from ci_repair_looks l where l.looked_at < $1
		and not exists (select 1 from (`+needScope+`) scope where scope.repo = l.repo and scope.head_sha = l.head_sha)`, s.now().Add(-lookKept))
	return err
}

func (search *needSearch) due(m intakeMoment, wait time.Duration) []owed {
	var due []owed
	for _, n := range search.rows {
		if n.heldBack || n.owed.due.After(m.cutoff) || n.gaveUp != nil && !n.gaveUp.After(m.now) {
			continue
		}
		if n.need == silentRun && n.headLast != nil && n.headLast.Add(wait).After(m.cutoff) {
			continue
		}
		n.requests = min(max(n.requests, 1), suiteRunsMaxPages)
		due = append(due, n.owed)
	}
	slices.SortStableFunc(due, func(a, b owed) int {
		return cmp.Or(compareBool(b.neverRead, a.neverRead), a.due.Compare(b.due), cmp.Compare(a.need, b.need))
	})
	return due
}

func compareBool(a, b bool) int {
	switch {
	case a == b:
		return 0
	case b:
		return -1
	}
	return 1
}
