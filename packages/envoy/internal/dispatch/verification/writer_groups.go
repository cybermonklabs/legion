package verification

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const groupsPerRound = 50

type groupMark struct {
	repo, head string
	mark       int64
	failures   int
}

type groupWork struct {
	groupMark
	changed    bool
	superseded bool
	failed     bool
	again      bool
	retryAt    time.Time
}

const readGroupSQL = `
	with live as (
		select exists (
			select 1 from merge_window_merge_groups g
			where g.repo = $1 and g.head_sha = $2 and g.destroyed_at is null) as live),
	members as (
		select b.number, b.member_head, b.position, coalesce(h.head_sha, '') as current_head
		from verification_group_members b
		left join pull_request_heads h on lower(h.repo) = lower(b.repo) and h.number = b.number
		where b.repo = $1 and b.head_sha = $2),
	pulls as (
		select m.number as member, p.number, p.issue, p.in_repo, bool_or(p.in_repo) over (partition by m.number) as has_in_repo
		from members m
		cross join lateral (
			select o.number, verification_pr_issue(o.repo, o.number) as issue, pull_request_head_in_repo(o.repo, o.number) as in_repo
			from pull_request_heads o
			where lower(o.repo) = lower($1) and o.head_sha = m.member_head and o.state = 'open') p),
	deciding as (
		select p.member, p.number, p.issue,
			coalesce((select pr.visibility = 'private' from issues i join projects pr on pr.key = i.project_key
				where i.key = p.issue), false) as private,
			exists (select 1 from verification_owed o
				where o.issue_key = p.issue and (o.app_id is null or o.app_id = $3)) as owed
		from pulls p
		where p.in_repo or not p.has_in_repo)
	select live.live, m.number, m.member_head, m.position, m.current_head,
		d.number, d.issue, d.private, d.owed, v.revision, v.pass, v.missing
	from live
	left join members m on true
	left join deciding d on d.member = m.number
	left join lateral (
		select v.revision, v.pass, v.missing from verification_decisions v
		where lower(v.repo) = lower($1) and v.number = d.number and v.head_sha = m.member_head and v.issue_key = d.issue
		order by v.revision desc limit 1) v on true
	order by m.position, m.number, d.number`

func readGroup(ctx context.Context, q store.Queryer, appID int64, repo, head string) (GroupDecision, error) {
	rows, err := q.Query(ctx, readGroupSQL, repo, head, appID)
	if err != nil {
		return GroupDecision{}, fmt.Errorf("read the merge group %s: %w", head, err)
	}
	in := GroupInput{Repo: repo, Head: head}
	var (
		live                bool
		number, position    *int
		memberHead, current *string
		decider             *int
		issue               *string
		private, owed       *bool
		revision            *int64
		pass                *bool
		missing             []byte
	)
	scan := []any{&live, &number, &memberHead, &position, &current, &decider, &issue, &private, &owed, &revision, &pass, &missing}
	if _, err := pgx.ForEachRow(rows, scan, func() error {
		in.Live = live
		if number == nil {
			return nil
		}
		if n := len(in.Members); n == 0 || in.Members[n-1].Number != *number {
			in.Members = append(in.Members, GroupMember{Number: *number, Head: *memberHead, Position: *position, Current: *current})
		}
		if decider == nil {
			return nil
		}
		d := MemberDecision{Number: *decider, Private: private != nil && *private, Owed: owed != nil && *owed}
		if issue != nil {
			d.Issue = *issue
		}
		if revision != nil {
			d.Revision, d.Pass = *revision, *pass
			if len(missing) > 0 {
				if err := json.Unmarshal(missing, &d.Missing); err != nil {
					return fmt.Errorf("read the missing items of decision %d: %w", *revision, err)
				}
			}
		}
		m := &in.Members[len(in.Members)-1]
		m.Decisions = append(m.Decisions, d)
		return nil
	}); err != nil {
		return GroupDecision{}, fmt.Errorf("read the merge group %s: %w", head, err)
	}
	in.Bound = len(in.Members) > 0
	return DecideGroup(in), nil
}

func storeGroupDecision(ctx context.Context, q store.Queryer, repo, head string, decided GroupDecision) (int64, error) {
	members, err := json.Marshal(decided.Members)
	if err != nil {
		return 0, err
	}
	missing, err := json.Marshal(decided.Missing)
	if err != nil {
		return 0, err
	}
	var revision int64
	err = q.QueryRow(ctx, `
		with newest as (
			select revision, pass, members, missing from verification_group_decisions
			where repo = $1 and head_sha = $2
			order by revision desc limit 1),
		added as (
			insert into verification_group_decisions (repo, head_sha, pass, members, missing)
			select $1, $2, $3, $4::jsonb, $5::jsonb
			where not exists (select 1 from newest where pass = $3 and members = $4::jsonb and missing = $5::jsonb)
			returning revision)
		select coalesce((select revision from added), (select revision from newest))`,
		repo, head, decided.Pass, members, missing).Scan(&revision)
	if err != nil {
		return 0, fmt.Errorf("store the decision of the merge group %s: %w", head, err)
	}
	return revision, nil
}

func groupCurrent(appID int64, repo, head string, revision int64, pass bool) func(context.Context, store.Queryer) (bool, error) {
	return func(ctx context.Context, q store.Queryer) (bool, error) {
		var newest int64
		var members []byte
		if err := q.QueryRow(ctx, `
			select revision, members from verification_group_decisions where repo = $1 and head_sha = $2
			order by revision desc limit 1`, repo, head).Scan(&newest, &members); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return false, nil
			}
			return false, err
		}
		if newest != revision {
			return false, nil
		}
		again, err := readGroup(ctx, q, appID, repo, head)
		if err != nil {
			return false, err
		}
		if again.Outcome != GroupDecided || again.Pass != pass {
			return false, nil
		}
		now, err := json.Marshal(again.Members)
		if err != nil {
			return false, err
		}
		var stored, read any
		if json.Unmarshal(members, &stored) != nil || json.Unmarshal(now, &read) != nil {
			return false, nil
		}
		return jsonEqual(stored, read), nil
	}
}

func jsonEqual(a, b any) bool {
	left, errA := json.Marshal(a)
	right, errB := json.Marshal(b)
	return errA == nil && errB == nil && string(left) == string(right)
}

func (w *Writer) drainGroups(ctx context.Context, lease *pgxpool.Conn) (bool, error) {
	if len(w.Repos) == 0 {
		return false, nil
	}
	rows, err := lease.Query(ctx, `
		select repo, head_sha, max(mark), min(failures) from verification_owed_groups
		where lower(repo) = any($1::text[])
		group by repo, head_sha
		having min(due_at) <= $2
		order by min(due_at), max(mark) limit $3`, w.repos(), w.now(), groupsPerRound)
	if err != nil {
		return false, fmt.Errorf("read the owed merge groups: %w", err)
	}
	marks, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (groupMark, error) {
		var m groupMark
		return m, row.Scan(&m.repo, &m.head, &m.mark, &m.failures)
	})
	if err != nil {
		return false, fmt.Errorf("read the owed merge groups: %w", err)
	}
	binds, err := readGroupBinds(ctx, lease)
	if err != nil {
		return false, err
	}
	if len(marks) == 0 && len(binds) == 0 {
		return false, nil
	}
	bound := map[string]bool{}
	var repos []string
	for _, b := range binds {
		if !bound[b.repo] {
			bound[b.repo] = true
			repos = append(repos, b.repo)
		}
	}
	for _, m := range marks {
		if !bound[m.repo] {
			bound[m.repo] = true
			repos = append(repos, m.repo)
		}
	}
	for _, repo := range repos {
		if _, err := lease.Exec(ctx, `select verification_bind_stored_groups($1)`, repo); err != nil {
			return false, fmt.Errorf("bind the merge groups of %s from the stored queue read: %w", repo, err)
		}
	}
	if err := endGroupBinds(ctx, lease, binds); err != nil {
		return false, err
	}
	if len(marks) == 0 {
		return true, nil
	}
	newest, err := newestGroupMarks(ctx, lease, marks)
	if err != nil {
		return false, err
	}
	var order []string
	planned := map[string][]headPost{}
	works := map[string][]*groupWork{}
	var ended []groupMark
	for _, m := range marks {
		decided, err := readGroup(ctx, lease, w.AppID, m.repo, m.head)
		if err != nil {
			return false, err
		}
		if decided.Outcome == GroupEnded || len(decided.Members) > 0 {
			m.mark = max(m.mark, newest[[2]string{m.repo, m.head}])
		}
		switch decided.Outcome {
		case GroupEnded:
			ended = append(ended, m)
			continue
		case GroupOwed:
			w.log().Info("dispatch: verification: the merge group waits", "repository", m.repo, "head", m.head, "reason", decided.Waiting)
			ended = append(ended, m)
			continue
		}
		revision, err := storeGroupDecision(ctx, lease, m.repo, m.head, decided)
		if err != nil {
			return false, err
		}
		work := &groupWork{groupMark: m}
		check := groupCurrent(w.AppID, m.repo, m.head, revision, decided.Pass)
		post := mergewindow.HeadPost{Head: m.head, Conclusion: decided.Conclusion(), Title: decided.Title(), Summary: decided.Summary(),
			Revision: revision, Current: func(ctx context.Context, q store.Queryer) (bool, error) {
				ok, err := check(ctx, q)
				work.superseded = !ok && err == nil
				return ok, err
			}}
		unchanged, err := w.posted(ctx, lease, m.repo, post)
		if err != nil {
			return false, err
		}
		work.changed = !unchanged
		if _, seen := works[m.repo]; !seen {
			order = append(order, m.repo)
		}
		planned[m.repo] = append(planned[m.repo], headPost{HeadPost: post})
		works[m.repo] = append(works[m.repo], work)
	}
	var again []*groupWork
	for _, repo := range order {
		var posts []headPost
		for i, work := range works[repo] {
			if work.changed {
				posts = append(posts, planned[repo][i])
			}
		}
		out, err := w.publish(ctx, lease, repo, posts)
		if err != nil {
			w.log().Warn("dispatch: verification: publish the merge groups", "repository", repo, "error", err)
		}
		failed := err != nil || !out.Complete || !out.RetryAt.IsZero()
		for _, work := range works[repo] {
			switch {
			case !work.changed:
			case work.superseded && out.Superseded > 0:
				work.again = true
			case failed:
				work.failed, work.retryAt = true, out.RetryAt
			}
		}
		unlogged := w.logPosted(ctx, lease, repo, planned[repo])
		for _, work := range works[repo] {
			if slices.Contains(unlogged, work.head) {
				work.failed = true
			}
			switch {
			case work.again:
				again = append(again, work)
				ended = append(ended, work.groupMark)
			case !work.failed:
				ended = append(ended, work.groupMark)
			}
		}
	}
	if err := w.settleGroups(ctx, lease, ended, works, again); err != nil {
		return false, err
	}
	return len(marks) == groupsPerRound, nil
}

func newestGroupMarks(ctx context.Context, q store.Queryer, marks []groupMark) (map[[2]string]int64, error) {
	repos, heads := make([]string, len(marks)), make([]string, len(marks))
	for i, m := range marks {
		repos[i], heads[i] = m.repo, m.head
	}
	rows, err := q.Query(ctx, `
		select o.repo, o.head_sha, max(o.mark) from verification_owed_groups o
		join unnest($1::text[], $2::text[]) as s(repo, head_sha) on o.repo = s.repo and o.head_sha = s.head_sha
		group by o.repo, o.head_sha`, repos, heads)
	if err != nil {
		return nil, fmt.Errorf("read the newest merge group marks: %w", err)
	}
	newest := map[[2]string]int64{}
	var repo, head string
	var mark int64
	if _, err := pgx.ForEachRow(rows, []any{&repo, &head, &mark}, func() error {
		newest[[2]string{repo, head}] = mark
		return nil
	}); err != nil {
		return nil, fmt.Errorf("read the newest merge group marks: %w", err)
	}
	return newest, nil
}

func readGroupBinds(ctx context.Context, q store.Queryer) ([]groupMark, error) {
	rows, err := q.Query(ctx, `select repo, max(mark) from verification_owed_group_binds group by repo order by repo`)
	if err != nil {
		return nil, fmt.Errorf("read the owed merge group bindings: %w", err)
	}
	binds, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (groupMark, error) {
		var b groupMark
		return b, row.Scan(&b.repo, &b.mark)
	})
	if err != nil {
		return nil, fmt.Errorf("read the owed merge group bindings: %w", err)
	}
	return binds, nil
}

func endGroupBinds(ctx context.Context, q store.Queryer, binds []groupMark) error {
	if len(binds) == 0 {
		return nil
	}
	repos, upTo := make([]string, len(binds)), make([]int64, len(binds))
	for i, b := range binds {
		repos[i], upTo[i] = b.repo, b.mark
	}
	if _, err := q.Exec(ctx, `
		delete from verification_owed_group_binds o
		using unnest($1::text[], $2::bigint[]) as s(repo, mark)
		where o.repo = s.repo and o.mark <= s.mark`, repos, upTo); err != nil {
		return fmt.Errorf("end the served merge group bindings: %w", err)
	}
	return nil
}

func (w *Writer) settleGroups(ctx context.Context, q *pgxpool.Conn, ended []groupMark, works map[string][]*groupWork, again []*groupWork) error {
	if len(ended) > 0 {
		repos, heads, upTo := make([]string, len(ended)), make([]string, len(ended)), make([]int64, len(ended))
		for i, m := range ended {
			repos[i], heads[i], upTo[i] = m.repo, m.head, m.mark
		}
		if _, err := q.Exec(ctx, `
			delete from verification_owed_groups o
			using unnest($1::text[], $2::text[], $3::bigint[]) as s(repo, head_sha, mark)
			where o.repo = s.repo and o.head_sha = s.head_sha and o.mark <= s.mark`, repos, heads, upTo); err != nil {
			return fmt.Errorf("end the served merge group marks: %w", err)
		}
	}
	now := w.now()
	for _, repoWorks := range works {
		for _, work := range repoWorks {
			if !work.failed {
				continue
			}
			due := now.Add(backoff(work.failures))
			if work.retryAt.After(due) {
				due = work.retryAt
			}
			if _, err := q.Exec(ctx, `delete from verification_owed_groups where repo = $1 and head_sha = $2 and mark < $3`,
				work.repo, work.head, work.mark); err != nil {
				return fmt.Errorf("keep the mark of the merge group %s: %w", work.head, err)
			}
			if _, err := q.Exec(ctx, `update verification_owed_groups set due_at = $2, failures = $3 where mark = $1`,
				work.mark, due, work.failures+1); err != nil {
				return fmt.Errorf("keep the mark of the merge group %s: %w", work.head, err)
			}
		}
	}
	for _, work := range again {
		if _, err := q.Exec(ctx, `select verification_owe_group($1, array[$2::text])`, work.repo, work.head); err != nil {
			return fmt.Errorf("mark the merge group %s again: %w", work.head, err)
		}
	}
	return nil
}

func (w *Writer) catchUpGroups(ctx context.Context, tx pgx.Tx) error {
	if _, err := tx.Exec(ctx, `
		select verification_owe_group(g.repo, null)
		from (select distinct repo from merge_window_merge_groups
			where destroyed_at is null and lower(repo) = any($1::text[]) order by repo) g`, w.repos()); err != nil {
		return fmt.Errorf("mark the live merge groups: %w", err)
	}
	return nil
}

func (w *Writer) oweMemberGroups(ctx context.Context, lease *pgxpool.Conn, works []*issueWork) error {
	issues := make([]string, 0, len(works))
	for _, work := range works {
		issues = append(issues, work.issue)
	}
	if len(issues) == 0 || len(w.Repos) == 0 {
		return nil
	}
	if _, err := lease.Exec(ctx, `
		select verification_owe_group(held.repo, array_agg(held.head_sha order by held.head_sha))
		from (
			select distinct b.repo, b.head_sha from verification_group_members b
			join merge_window_merge_groups g on g.repo = b.repo and g.head_sha = b.head_sha and g.destroyed_at is null
			where lower(b.repo) = any($2::text[]) and (
				verification_pr_issue(b.repo, b.number) = any($1::text[])
				or exists (
					select 1 from pull_request_heads h
					where lower(h.repo) = lower(b.repo) and h.head_sha = b.member_head and h.state = 'open'
					  and verification_pr_issue(h.repo, h.number) = any($1::text[]))
				or exists (
					select 1 from verification_group_decisions d
					where d.repo = b.repo and d.head_sha = b.head_sha
					  and d.revision = (select max(n.revision) from verification_group_decisions n where n.repo = b.repo and n.head_sha = b.head_sha)
					  and exists (select 1 from unnest($1::text[]) issue
						where d.members @> jsonb_build_array(jsonb_build_object('decisions', jsonb_build_array(jsonb_build_object('issue', issue)))))))
		) held
		group by held.repo
		order by held.repo`, issues, w.repos()); err != nil {
		return fmt.Errorf("mark the merge groups of the decided issues: %w", err)
	}
	return nil
}

func liveGroupCommits(ctx context.Context, q store.Queryer, repo string, heads []string) (map[string]bool, error) {
	if len(heads) == 0 {
		return nil, nil
	}
	rows, err := q.Query(ctx, `
		select head_sha from merge_window_merge_groups
		where lower(repo) = lower($1) and destroyed_at is null and head_sha = any($2::text[])`, repo, heads)
	if err != nil {
		return nil, fmt.Errorf("read the live merge group commits of %s: %w", repo, err)
	}
	commits := map[string]bool{}
	var head string
	if _, err := pgx.ForEachRow(rows, []any{&head}, func() error {
		commits[head] = true
		return nil
	}); err != nil {
		return nil, fmt.Errorf("read the live merge group commits of %s: %w", repo, err)
	}
	return commits, nil
}

func outsideLiveGroup(repo, head string, check func(context.Context, store.Queryer) (bool, error)) func(context.Context, store.Queryer) (bool, error) {
	return func(ctx context.Context, q store.Queryer) (bool, error) {
		var live bool
		if err := q.QueryRow(ctx, `
			select exists (
				select 1 from merge_window_merge_groups
				where lower(repo) = lower($1) and head_sha = $2 and destroyed_at is null)`, repo, head).Scan(&live); err != nil {
			return false, fmt.Errorf("read the live merge group at %s: %w", head, err)
		}
		if live {
			return false, nil
		}
		return check(ctx, q)
	}
}
