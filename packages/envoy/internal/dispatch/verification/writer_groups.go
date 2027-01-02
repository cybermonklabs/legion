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

	"github.com/sjawhar/envoy/checknames"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// groupsPerRound is the most owed merge groups one round reads.
const groupsPerRound = 50

// groupMark is one row of verification_owed_groups: a merge group commit whose Dispatch
// verification the writer owes. mark is the number the row had when the round read it, so the
// round ends or keeps only that mark: a trigger that marks the group again meanwhile gives it a new
// number, and the group stays owed.
type groupMark struct {
	repo, head string
	mark       int64
	failures   int
}

// groupWork is one owed group a round decided. post says that its run changed, so the round handed
// the publisher its post.
type groupWork struct {
	groupMark
	post    bool
	failed  bool
	retryAt time.Time
}

// readGroupSQL reads one merge group in one statement, so in one snapshot: whether the window
// records it live, and each member it is bound to with the head Dispatch stores for the pull request
// now, the issue that owns it now, whether that issue's project is private, and that issue's newest
// stored decision at the member's queued head. A decision at any other commit, the group commit or a later head of the member among them,
// is not read.
const readGroupSQL = `
	with live as (
		select exists (
			select 1 from merge_window_merge_groups g
			where g.repo = $1 and g.head_sha = $2 and g.destroyed_at is null) as live)
	select live.live, m.number, m.member_head, m.position, m.current_head, m.issue, m.private, m.revision, m.pass, m.missing
	from live left join (
		select b.number, b.member_head, b.position, coalesce(h.head_sha, '') as current_head,
			owner.issue, coalesce((select p.visibility = 'private' from issues i join projects p on p.key = i.project_key
				where i.key = owner.issue), false) as private,
			d.revision, d.pass, d.missing
		from verification_group_members b
		left join pull_request_heads h on lower(h.repo) = lower(b.repo) and h.number = b.number
		cross join lateral (select verification_pr_issue(b.repo, b.number) as issue) owner
		left join lateral (
			select v.revision, v.pass, v.missing from verification_decisions v
			where lower(v.repo) = lower(b.repo) and v.number = b.number and v.head_sha = b.member_head
			  and v.issue_key = owner.issue
			order by v.revision desc limit 1) d on true
		where b.repo = $1 and b.head_sha = $2) m on true
	order by m.position, m.number`

// readGroup reads and decides the merge group commit head of repo.
func readGroup(ctx context.Context, q store.Queryer, repo, head string) (GroupDecision, error) {
	rows, err := q.Query(ctx, readGroupSQL, repo, head)
	if err != nil {
		return GroupDecision{}, fmt.Errorf("read the merge group %s: %w", head, err)
	}
	in := GroupInput{Repo: repo, Head: head}
	var (
		live                bool
		number, position    *int
		memberHead, current *string
		issue               *string
		private             *bool
		revision            *int64
		pass                *bool
		missing             []byte
	)
	if _, err := pgx.ForEachRow(rows, []any{&live, &number, &memberHead, &position, &current, &issue, &private, &revision, &pass, &missing}, func() error {
		in.Live = live
		if number == nil {
			return nil
		}
		m := GroupMember{Number: *number, Head: *memberHead, Position: *position, Current: *current}
		switch {
		case issue == nil:
			m.NoIssue = true
		case revision != nil:
			d := MemberDecision{Issue: *issue, Private: private != nil && *private, Revision: *revision, Pass: *pass}
			if len(missing) > 0 {
				if err := json.Unmarshal(missing, &d.Missing); err != nil {
					return fmt.Errorf("read the missing items of decision %d: %w", *revision, err)
				}
			}
			m.Decisions = []MemberDecision{d}
		}
		in.Members = append(in.Members, m)
		return nil
	}); err != nil {
		return GroupDecision{}, fmt.Errorf("read the merge group %s: %w", head, err)
	}
	in.Bound = len(in.Members) > 0
	return DecideGroup(in), nil
}

// storeGroupDecision stores decided where it differs from the group's newest stored decision, and
// answers the revision that names it.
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

// groupCurrent answers whether a group's decision of revision still stands just before the
// publisher posts its success: the window records the group live, revision is the group's newest
// stored decision, and a new read decides the same pass with the same members, heads and decisions.
// A member that moved, a newer decision of a member, or a destroyed group each withhold the
// success.
func groupCurrent(repo, head string, revision int64) func(context.Context, store.Queryer) (bool, error) {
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
		again, err := readGroup(ctx, q, repo, head)
		if err != nil {
			return false, err
		}
		if again.Outcome != GroupDecided || !again.Pass {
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

// drainGroups decides one round of owed merge group commits of the writer's repositories (spec
// R28 (4)). A group that is no longer live ends its mark. A group owed a record, a member's
// decision at its queued head or a queue read that binds it, writes nothing and ends its mark: the
// trigger on that record marks it again when it comes. A decided group stores its decision where it
// changed and goes to the publisher at its commit with no pull request, once per repository, where
// its run changed. After each repository's publish step, logPosted logs each decided group's posted
// run that it has not logged. A post that GitHub took and whose run logPosted read ends the mark; a
// failed post, or a run logPosted could not read or record, keeps it with a back-off.
func (w *Writer) drainGroups(ctx context.Context, lease *pgxpool.Conn) (bool, error) {
	if len(w.Repos) == 0 {
		return false, nil
	}
	rows, err := lease.Query(ctx, `
		select repo, head_sha, mark, failures from verification_owed_groups
		where lower(repo) = any($1::text[]) and due_at <= $2
		order by due_at, mark limit $3`, w.repos(), w.now(), groupsPerRound)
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
	if len(marks) == 0 {
		return false, nil
	}
	var order []string
	planned := map[string][]headPost{}
	works := map[string][]*groupWork{}
	var ended []int64
	for _, m := range marks {
		decided, err := readGroup(ctx, lease, m.repo, m.head)
		if err != nil {
			return false, err
		}
		switch decided.Outcome {
		case GroupEnded:
			ended = append(ended, m.mark)
			continue
		case GroupOwed:
			w.log().Info("dispatch: verification: the merge group waits", "repository", m.repo, "head", m.head, "reason", decided.Waiting)
			ended = append(ended, m.mark)
			continue
		}
		revision, err := storeGroupDecision(ctx, lease, m.repo, m.head, decided)
		if err != nil {
			return false, err
		}
		post := mergewindow.HeadPost{Head: m.head, Conclusion: decided.Conclusion(), Title: decided.Title(), Summary: decided.Summary(),
			Revision: revision, Current: groupCurrent(m.repo, m.head, revision)}
		unchanged, err := w.posted(ctx, lease, m.repo, post)
		if err != nil {
			return false, err
		}
		if _, seen := works[m.repo]; !seen {
			order = append(order, m.repo)
		}
		planned[m.repo] = append(planned[m.repo], headPost{HeadPost: post})
		works[m.repo] = append(works[m.repo], &groupWork{groupMark: m, post: !unchanged})
	}
	var again []*groupWork
	for _, repo := range order {
		var posts []headPost
		for i, work := range works[repo] {
			if work.post {
				posts = append(posts, planned[repo][i])
			}
		}
		out, err := w.publish(ctx, lease, repo, posts)
		if err != nil {
			w.log().Warn("dispatch: verification: publish the merge groups", "repository", repo, "error", err)
		}
		failed := err != nil || !out.Complete || !out.RetryAt.IsZero()
		for _, work := range works[repo] {
			if !work.post {
				continue
			}
			if failed {
				work.failed, work.retryAt = true, out.RetryAt
			} else if out.Superseded > 0 {
				again = append(again, work)
			}
		}
		unlogged := w.logPosted(ctx, lease, repo, planned[repo])
		for _, work := range works[repo] {
			if slices.Contains(unlogged, work.head) {
				work.failed = true
			}
			if !work.failed {
				ended = append(ended, work.mark)
			}
		}
	}
	if err := w.settleGroups(ctx, lease, ended, works, again); err != nil {
		return false, err
	}
	return len(marks) == groupsPerRound, nil
}

// settleGroups ends the marks a round served, keeps each failed one until the later of the
// publisher's retry time and its back-off with one failure more, and marks again each group whose
// success the publisher found superseded.
func (w *Writer) settleGroups(ctx context.Context, q *pgxpool.Conn, ended []int64, works map[string][]*groupWork, again []*groupWork) error {
	if len(ended) > 0 {
		if _, err := q.Exec(ctx, `delete from verification_owed_groups where mark = any($1::bigint[])`, ended); err != nil {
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
			if _, err := q.Exec(ctx, `update verification_owed_groups set due_at = $2, failures = failures + 1 where mark = $1`,
				work.mark, due); err != nil {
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

// catchUpGroups binds, at boot, each live merge group of the writer's repositories that its
// repository's stored queue read lists and no read bound, such as a group recorded before this
// release. It then marks owed each live group that no stored decision of its own confirmed run
// covers, so a group recorded while no writer ran, or whose write a restart cut off, is decided
// (spec R28 (5)). A group whose newest decision this App's confirmed run already carries gets no
// mark.
func (w *Writer) catchUpGroups(ctx context.Context, tx pgx.Tx) error {
	if _, err := tx.Exec(ctx, `
		select verification_bind_groups(q.repo, q.entries) from merge_window_queues q where lower(q.repo) = any($1::text[])`,
		w.repos()); err != nil {
		return fmt.Errorf("bind the live merge groups from the stored queue reads: %w", err)
	}
	rows, err := tx.Query(ctx, `
		select g.repo, array_agg(g.head_sha order by g.head_sha) from merge_window_merge_groups g
		where g.destroyed_at is null and lower(g.repo) = any($1::text[])
		  and not exists (
			select 1 from check_run_verdicts v
			where v.repo = g.repo and v.head_sha = g.head_sha and v.check_name = $2 and v.app_id = $3 and v.confirmed
			  and v.decision_revision = (
				select max(d.revision) from verification_group_decisions d where d.repo = g.repo and d.head_sha = g.head_sha))
		group by g.repo`, w.repos(), checknames.DispatchVerificationCheck, w.AppID)
	if err != nil {
		return fmt.Errorf("read the live merge groups: %w", err)
	}
	type owed struct {
		repo  string
		heads []string
	}
	groups, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (owed, error) {
		var o owed
		return o, row.Scan(&o.repo, &o.heads)
	})
	if err != nil {
		return fmt.Errorf("read the live merge groups: %w", err)
	}
	for _, o := range groups {
		if _, err := tx.Exec(ctx, `select verification_owe_group($1, $2::text[])`, o.repo, o.heads); err != nil {
			return fmt.Errorf("mark the live merge groups of %s: %w", o.repo, err)
		}
	}
	return nil
}

// oweMemberGroups marks owed each live merge group of the writer's repositories that holds a pull
// request an issue of works owns now, or whose newest stored decision counted a decision of such an
// issue. A round calls it for the issues it decided: a pull request can lose its issue, or change
// it, with no new decision at the head its group merges, and the group's answer changes all the
// same.
func (w *Writer) oweMemberGroups(ctx context.Context, lease *pgxpool.Conn, works []*issueWork) error {
	issues := make([]string, 0, len(works))
	for _, work := range works {
		issues = append(issues, work.issue)
	}
	if len(issues) == 0 || len(w.Repos) == 0 {
		return nil
	}
	if _, err := lease.Exec(ctx, `
		select verification_owe_group(held.repo, array_agg(held.head_sha))
		from (
			select distinct b.repo, b.head_sha from verification_group_members b
			join merge_window_merge_groups g on g.repo = b.repo and g.head_sha = b.head_sha and g.destroyed_at is null
			where lower(b.repo) = any($2::text[]) and (
				verification_pr_issue(b.repo, b.number) = any($1::text[])
				or exists (
					select 1 from verification_group_decisions d
					where d.repo = b.repo and d.head_sha = b.head_sha
					  and d.revision = (select max(n.revision) from verification_group_decisions n where n.repo = b.repo and n.head_sha = b.head_sha)
					  and exists (select 1 from unnest($1::text[]) issue
						where d.members @> jsonb_build_array(jsonb_build_object('decisions', jsonb_build_array(jsonb_build_object('issue', issue)))))))
		) held
		group by held.repo`, issues, w.repos()); err != nil {
		return fmt.Errorf("mark the merge groups of the decided issues: %w", err)
	}
	return nil
}
