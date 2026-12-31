package cievents

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const comparedFor = 24 * time.Hour

const unprovedOpenHeads = `select r.repo, h.head_sha,
		max(e.gap_asked_at) filter (where e.gap_asked_at > lane.gap_to) as asked_at,
		max(e.gap_ended_at) filter (where e.gap_ended_at > lane.gap_to) as ended_at
	from (select ci_lane_gap_to() as gap_to offset 0) lane
	cross join lateral (
		select lower(p.repo) as repo, array_agg(distinct p.head_sha) as heads from pull_request_heads p
		where p.state = 'open' and lane.gap_to is not null group by lower(p.repo)) r
	cross join lateral (select ci_evidence_repository_id(r.repo) as id offset 0) i
	cross join lateral ci_heads_unproved(r.repo, r.heads) h
	left join ci_head_evidence e on e.repo = any(array[r.repo, 'id:' || i.id]) and e.head_sha = h.head_sha
	group by r.repo, h.head_sha`

const comparisonsOwed = `(select count(*) from (` + unprovedOpenHeads + `) u where u.ended_at is null)`

// LaneState is what an operator has to know before serve. ComparisonsOwed counts the open heads that wait for
// their comparison with GitHub after a gap of the lane.
type LaneState struct {
	Serving         bool
	BackfillEnded   *time.Time
	ComparisonsOwed int64
}

func ReadLaneState(ctx context.Context, q store.Queryer) (state LaneState, err error) {
	err = q.QueryRow(ctx, `select coalesce(c.serving, false), c.backfill_completed_at, `+comparisonsOwed+`
		from (select) one left join (select * from ci_lane_controls order by generation desc limit 1) c on true`).
		Scan(&state.Serving, &state.BackfillEnded, &state.ComparisonsOwed)
	return state, err
}

type questionClass int

const (
	approvedHead questionClass = iota
	silentCommit
	openHead
	otherCommit
)

type comparedCommit struct {
	class questionClass
	event time.Time
	asked *time.Time
}

func (c comparedCommit) over(now time.Time) bool {
	return c.asked != nil && !c.asked.Add(comparedFor).After(now)
}

func (s *RepairStep) listCompared(ctx context.Context, w *silentWork) error {
	var to, started *time.Time
	var waits bool
	if err := s.Pool.QueryRow(ctx, `select ci_lane_gap_to(), (select max(g.reads_started_at) from ci_event_gaps g where g.gap_to = ci_lane_gap_to()),
		`+gapCanGrow+` or `+receiptsUnmatched).Scan(&to, &started, &waits); err != nil {
		return err
	}
	if to != nil && (waits || started == nil || w.moment.now.Before(to.Add(s.Waits.G))) {
		return nil
	}
	if to != nil {
		w.gapTo, w.gapStarted = *to, *started
		type row struct {
			ref            HeadRef
			asked          *time.Time
			open, approved bool
			event          time.Time
		}
		rows, err := collect(ctx, s.Pool, `with open as materialized (`+unprovedOpenHeads+`), heads as materialized (
				select lower(p.repo) as repo, p.head_sha, coalesce(max(p.event_at), 'epoch') as event_at, bool_or(f.number is not null) as approved
				from pull_request_heads p left join pull_request_window_facts f on lower(f.repo) = lower(p.repo) and f.number = p.number
					and f.review_decision = 'APPROVED' and f.review_decision_head = p.head_sha
				where p.state = 'open' group by lower(p.repo), p.head_sha
			)
			select o.repo, o.head_sha, o.asked_at, true, h.approved, h.event_at
			from open o join heads h on h.repo = o.repo and h.head_sha = o.head_sha where o.ended_at is null
			union all
			select r.repo, r.head_sha, max(e.gap_asked_at) filter (where e.gap_asked_at > $1), false, false, 'epoch'
			from ci_silent_commits r cross join lateral (select ci_evidence_repository_id(r.repo) as id offset 0) i
			left join ci_head_evidence e on e.repo = any(array[r.repo, 'id:' || i.id]) and e.head_sha = r.head_sha
			where r.compares_from is not null and not exists (select 1 from heads h where h.repo = r.repo and h.head_sha = r.head_sha)
				and `+fmt.Sprintf(silentScope, "r")+` and ci_head_unproved(r.repo, r.head_sha)
			group by r.repo, r.head_sha
			having max(e.gap_ended_at) filter (where e.gap_ended_at > $1) is null`, func(r *row) []any {
			return []any{&r.ref.Repo, &r.ref.SHA, &r.asked, &r.open, &r.approved, &r.event}
		}, w.gapTo)
		if err != nil {
			return err
		}
		for _, r := range rows {
			c := comparedCommit{class: otherCommit, event: r.event, asked: r.asked}
			if r.open {
				c.class = openHead
			}
			if r.approved {
				c.class = approvedHead
			}
			w.compared[r.ref] = c
		}
	}
	asked := askHeads(slices.Collect(maps.Keys(w.compared)))
	_, err := duty.ExecFenced(ctx, s.Pool, `update ci_silent_commits r set compares_from = null, ask_next = false
		where r.compares_from is not null
			and not exists (select 1 from unnest($1::text[], $2::text[]) q(repo, head_sha) where q.repo = r.repo and q.head_sha = r.head_sha)`,
		asked.repos, asked.shas)
	return err
}

func (s *RepairStep) compareOthers(ctx context.Context, w *silentWork, taken func(account string) int) error {
	const most = QuestionsPerPass * commitsPerQuestion
	if w.gapStarted.IsZero() || !w.moment.now.Before(w.gapStarted.Add(comparedFor)) {
		return nil
	}
	full := []string{}
	for account := range w.questions {
		if taken(account) >= most {
			full = append(full, account)
		}
	}
	var refs []HeadRef
	err := s.underNeedsLimit(ctx, readOfOthers, "begin read only", func(ctx context.Context, tx pgx.Tx) (err error) {
		refs, err = collect(ctx, tx, `select e.repo, e.head_sha from ci_head_evidence e
			where e.moved_at >= $1::timestamptz - interval '24 hours' and e.repo not like 'id:%' and split_part(e.repo, '/', 1) <> all($2::text[])
				and coalesce(e.proved_at, '-infinity') <= $1 and coalesce(e.gap_asked_at, '-infinity') <= $1 and coalesce(e.gap_ended_at, '-infinity') <= $1
				and not exists (select 1 from pull_request_heads h where lower(h.repo) = e.repo and h.head_sha = e.head_sha and h.state = 'open')
				and not exists (select 1 from ci_silent_commits r where r.repo = e.repo and r.head_sha = e.head_sha and r.compares_from is not null)
				and `+fmt.Sprintf(silentScope, "e")+` and (`+messageBeforeGap+`) and ci_head_unproved(e.repo, e.head_sha)
			limit $3`, func(ref *HeadRef) []any { return []any{&ref.Repo, &ref.SHA} }, w.gapTo, full, most)
		return err
	})
	if err != nil {
		return err
	}
	places := map[string]int{}
	refs = slices.DeleteFunc(refs, func(ref HeadRef) bool {
		account := accountOf(ref)
		if places[account]++; taken(account)+places[account] > most {
			return true
		}
		w.compared[ref] = comparedCommit{class: otherCommit}
		w.starts[ref] = true
		delete(w.judged, ref)
		return false
	})
	if len(refs) == 0 {
		return nil
	}
	if err := s.judge(ctx, w, refs); err != nil {
		return fmt.Errorf("judge %d commits to compare after a gap: %w", len(refs), err)
	}
	for _, ref := range refs {
		j := w.judged[ref]
		w.questions[accountOf(ref)] = append(w.questions[accountOf(ref)], &askedCommit{silentRow: j.silentRow, suites: j.suites, class: otherCommit})
	}
	return nil
}

var messageBeforeGap = func() string {
	var parts []string
	for _, table := range []string{"ci_check_runs", "ci_check_suites", "ci_workflow_runs", "ci_workflow_jobs", "ci_commit_statuses"} {
		parts = append(parts, `exists (select 1 from `+table+` x where lower(x.repo) = e.repo and x.head_sha = e.head_sha
			and x.last_delivery_at between $1::timestamptz - interval '24 hours' and $1)`)
	}
	return strings.Join(parts, " or ")
}()

type recordedSuite struct {
	id         int64
	open       bool
	end        *time.Time
	conclusion string
}

type appIn struct {
	repo string
	app  int64
}

func (h recordedSuite) knows(suite githubapp.SuiteState, read bool) bool {
	order := utc(h.end).Compare(suite.UpdatedAt)
	if suite.Status == suiteCompleted {
		return (read || !h.open) && (order > 0 || order == 0 && strings.EqualFold(h.conclusion, suite.Conclusion))
	}
	return order > 0 || read && h.open
}

func (s *RepairStep) compare(ctx context.Context, w *silentWork, commits []*askedCommit) error {
	commits = slices.DeleteFunc(slices.Clone(commits), func(c *askedCommit) bool { return !c.comparable() })
	if len(commits) == 0 {
		return nil
	}
	var ids []int64
	var refs []HeadRef
	var queued []appIn
	own := func(suite githubapp.SuiteState) bool {
		return suite.AppID == s.Publisher.GitHub.AppID() || fmt.Sprint(suite.AppID) == s.VerdictAppID
	}
	for _, c := range commits {
		refs = append(refs, c.ref)
		for _, suite := range c.found {
			ids = append(ids, suite.ID)
			if suite.Status == suiteQueued && !isActions(suite) && !own(suite) {
				queued = append(queued, appIn{c.ref.Repo, suite.AppID})
			}
		}
	}
	if err := s.askReported(ctx, w, queued); err != nil {
		return err
	}
	reads, err := s.readsAfterGap(ctx, w.gapTo, refs)
	if err != nil {
		return err
	}
	rows, err := collect(ctx, s.Pool, `select q.id, coalesce(c.status not in ('completed', ''), false)
				or exists (select 1 from ci_workflow_runs w where w.check_suite_id = q.id and not w.stub and not w.gone and w.status <> 'completed'
					and w.run_attempt = ci_suite_newest_attempt(q.id))
				or exists (select 1 from ci_check_runs x left join ci_workflow_jobs j on j.job_id = x.check_run_id
					where x.check_suite_id = q.id and not x.stub and not x.gone and x.status not in ('completed', '')
						and not coalesce(coalesce(j.run_attempt, x.listed_attempt) < ci_suite_newest_attempt(q.id), false)),
			case when c.status = 'completed' then c.updated_at end, coalesce(c.conclusion, '')
		from unnest($1::bigint[]) q(id) left join ci_check_suites c on c.check_suite_id = q.id and not c.stub`,
		func(h *recordedSuite) []any { return []any{&h.id, &h.open, &h.end, &h.conclusion} }, ids)
	if err != nil {
		return err
	}
	held := map[int64]recordedSuite{}
	for _, h := range rows {
		held[h.id] = h
	}
	for _, c := range commits {
		through, read := reads[c.ref]
		if read && through.After(w.moment.answersThrough) {
			c.readPending, read = true, false
		}
		c.proved = !slices.ContainsFunc(c.found, func(suite githubapp.SuiteState) bool {
			if own(suite) {
				return false
			}
			if suite.Status == suiteQueued && !isActions(suite) {
				if reported, _ := w.reported.Load(appIn{c.ref.Repo, suite.AppID}); reported == false {
					return false
				}
			}
			return !held[suite.ID].knows(suite, read)
		})
	}
	return nil
}

// askReported asks once a pass whether an App has reported a run in a repository. GitHub makes a queued suite for
// each App at every push, and it calls a suite queued while some of its runs have ended. A run that only the repair
// read has no repository id, and the runs of a renamed repository keep its old name.
func (s *RepairStep) askReported(ctx context.Context, w *silentWork, pairs []appIn) error {
	var repos []string
	var apps []int64
	for _, p := range pairs {
		if _, known := w.reported.LoadOrStore(p, true); !known {
			repos, apps = append(repos, p.repo), append(apps, p.app)
		}
	}
	if len(repos) == 0 {
		return nil
	}
	never, err := collect(ctx, s.Pool, `select q.repo, q.app_id from unnest($1::text[], $2::bigint[]) q(repo, app_id)
		cross join lateral (select ci_evidence_repository_id(q.repo) as id offset 0) i
		where not exists (select 1 from ci_check_runs x where x.app_id <> `+contracts.GithubActionsAppID+` and x.app_id = q.app_id and x.repository_id = i.id)
			and not exists (select 1 from ci_check_runs x where x.app_id <> `+contracts.GithubActionsAppID+` and x.app_id = q.app_id and x.repository_id = 0
				and lower(x.repo) = q.repo)`, func(p *appIn) []any { return []any{&p.repo, &p.app} }, repos, apps)
	for _, p := range never {
		w.reported.Store(p, false)
	}
	return err
}

func (s *RepairStep) readsAfterGap(ctx context.Context, gapTo time.Time, refs []HeadRef) (map[HeadRef]time.Time, error) {
	type row struct {
		ref     HeadRef
		through time.Time
	}
	asked := askHeads(refs)
	rows, err := collect(ctx, s.Pool, `select q.repo, q.head_sha, max(e.gap_read_through)
		from unnest($1::text[], $2::text[]) q(repo, head_sha)
		cross join lateral (select ci_evidence_repository_id(q.repo) as id offset 0) i
		join ci_head_evidence e on e.repo = any(array[q.repo, 'id:' || i.id]) and e.head_sha = q.head_sha
		where e.gap_read_from >= $3
		group by q.repo, q.head_sha`, func(r *row) []any { return []any{&r.ref.Repo, &r.ref.SHA, &r.through} }, asked.repos, asked.shas, gapTo.Add(s.Waits.G))
	reads := make(map[HeadRef]time.Time, len(rows))
	for _, r := range rows {
		reads[r.ref] = r.through
	}
	return reads, err
}

// storeGapRead keeps both ends of a whole read: a gap that is recorded later asks when it began, and its answers
// count once the intake has applied the last of them. The row of a silent commit forgets both at a further message.
func storeGapRead(ctx context.Context, tx pgx.Tx, ref HeadRef, from, through time.Time) error {
	_, err := tx.Exec(ctx, `insert into ci_head_evidence (repo, head_sha, generation, gap_read_from, gap_read_through)
		select k.repo, $2, 0, $3, $4 from (select $1::text as repo) q cross join lateral `+namesOfRepository+` k(repo)
		where k.repo is not null order by k.repo
		on conflict (repo, head_sha) do update set gap_read_from = excluded.gap_read_from, gap_read_through = excluded.gap_read_through`,
		ref.Repo, ref.SHA, from, through)
	return err
}

type comparison struct {
	ref    HeadRef
	asked  time.Time
	proved bool
}

func storeComparisons(ctx context.Context, tx pgx.Tx, gapTo time.Time, all []comparison) error {
	if len(all) == 0 {
		return nil
	}
	repos, shas, asked, proved := make([]string, len(all)), make([]string, len(all)), make([]time.Time, len(all)), make([]bool, len(all))
	for i, c := range all {
		repos[i], shas[i], asked[i], proved[i] = c.ref.Repo, c.ref.SHA, c.asked, c.proved
	}
	_, err := tx.Exec(ctx, `insert into ci_head_evidence (repo, head_sha, generation, gap_asked_at, proved_at)
		select distinct on (k.repo, q.head_sha) k.repo, q.head_sha, 0, q.asked, case when q.proved then q.asked end
		from unnest($1::text[], $2::text[], $3::timestamptz[], $4::boolean[]) q(repo, head_sha, asked, proved)
		cross join lateral `+namesOfRepository+` k(repo)
		where k.repo is not null order by k.repo, q.head_sha
		on conflict (repo, head_sha) do update set proved_at = greatest(ci_head_evidence.proved_at, excluded.proved_at),
			gap_asked_at = case when ci_head_evidence.gap_asked_at > $5 then ci_head_evidence.gap_asked_at else excluded.gap_asked_at end`,
		repos, shas, asked, proved, gapTo)
	return err
}

const namesOfRepository = `(select q.repo union select 'id:' || ci_evidence_repository_id(q.repo))`

func (s *RepairStep) endComparisons(ctx context.Context, refs []HeadRef) error {
	if len(refs) == 0 {
		return nil
	}
	asked := askHeads(refs)
	_, err := duty.ExecFenced(ctx, s.Pool, `insert into ci_head_evidence (repo, head_sha, generation, gap_ended_at)
		select distinct on (k.repo, q.head_sha) k.repo, q.head_sha, 0, $3::timestamptz from unnest($1::text[], $2::text[]) q(repo, head_sha)
		cross join lateral `+namesOfRepository+` k(repo)
		where k.repo is not null order by k.repo, q.head_sha
		on conflict (repo, head_sha) do update set gap_ended_at = excluded.gap_ended_at`, asked.repos, asked.shas, s.now())
	if err != nil {
		return fmt.Errorf("end the comparison of %d commits: %w", len(refs), err)
	}
	return nil
}

func Unproved(ctx context.Context, q store.Queryer, repo, sha string) (unproved bool, err error) {
	err = q.QueryRow(ctx, `select ci_head_unproved($1, $2)`, repo, sha).Scan(&unproved)
	return unproved, err
}

// UnprovedAfterReads says whether the repair stopped asking about a commit that a gap left unproved. Only a full
// backfill can prove such a commit.
func UnprovedAfterReads(ctx context.Context, q store.Queryer, repo, sha string) (unproved bool, err error) {
	err = q.QueryRow(ctx, `select ci_head_unproved($1, $2)
		and exists (select 1 from ci_event_gaps g where g.gap_to = ci_lane_gap_to() and g.reads_ended_at is not null)`, repo, sha).Scan(&unproved)
	return unproved, err
}
