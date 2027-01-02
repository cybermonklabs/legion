package verification

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/checknames"
	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// OwedChannel wakes the writer when an input transaction commits verification marks.
const OwedChannel = "dispatch_verification_owed"

const (
	writerLease   = "verification-writer"
	marksPerRound = 200
	writerRetry   = 5 * time.Second
	longestWait   = 5 * time.Minute
)

var errHeadRecoveryPending = errors.New("verification head recovery is pending")

// Publisher posts one repository's runs of Dispatch verification. (*mergewindow.CheckPublisher)
// implements it; it names only the method the writer calls.
type Publisher interface {
	Publish(ctx context.Context, lease *pgxpool.Conn, repo string, posts []mergewindow.HeadPost) (mergewindow.PublishOutcome, error)
}

// Writer decides owed pull request heads, stores changed decisions, and posts one finished
// Dispatch verification check run per head through its Publisher.
// When HeadRecoverySince is set to the database time at boot, the writer plans heads only for
// repositories whose verification head census completed since then.
type Writer struct {
	AppID     int64
	Reader    Reader
	Publisher Publisher
	Repos     RepoEntries
	Log       *slog.Logger
	Clock     clock.Clock
	Origin    string

	HeadRecoverySince time.Time

	caughtUp        bool
	retryReceiptsAt time.Time
}

func (w *Writer) log() *slog.Logger {
	if w.Log == nil {
		return slog.Default()
	}
	return w.Log
}

func (w *Writer) now() time.Time {
	if w.Clock == nil {
		return time.Now()
	}
	return w.Clock.Now()
}

func (w *Writer) repos() []string {
	repos := make([]string, 0, len(w.Repos))
	for _, entry := range w.Repos {
		repos = append(repos, strings.ToLower(entry.Repo))
	}
	return repos
}

func (w *Writer) scopeRepos() []string {
	repos := w.repos()
	slices.Sort(repos)
	return slices.Compact(repos)
}

const openIssueHeads = `
	select lower(h.repo) as repo, h.number, h.head_sha, verification_pr_issue(h.repo, h.number) as issue,
		pull_request_head_in_repo(h.repo, h.number) as in_repo
	from pull_request_heads h
	where h.state = 'open' and lower(h.repo) = any($1::text[])`

func oweIssues(issueQuery string) string {
	return `
		insert into verification_owed as o (issue_key)
		select owed.issue from (` + issueQuery + `) owed
		where owed.issue is not null
		order by owed.issue collate "C"
		on conflict (issue_key) do update set gen = o.gen + 1, due_at = now(), failures = 0,
			xact_id = excluded.xact_id`
}

const scopedIssues = `select distinct issue from (` + openIssueHeads + `) heads`

const undecidedIssues = `
	with pulls as (
		select h.*, bool_or(in_repo) over (partition by repo, head_sha) as has_in_repo
		from (` + openIssueHeads + `) h),
	deciding as (
		select h.repo, h.head_sha, h.issue, d.revision
		from pulls h
		left join lateral (
			select d.revision, d.head_sha, d.issue_key from verification_decisions d
			where lower(d.repo) = h.repo and d.number = h.number
			order by d.revision desc limit 1
		) d on (d.head_sha, d.issue_key) = (h.head_sha, h.issue)
		where h.in_repo or not h.has_in_repo),
	head_revisions as (
		select repo, head_sha, coalesce(max(revision), 0) as revision,
			bool_or(issue is not null and revision is null) as missing
		from deciding
		group by repo, head_sha)
	select distinct d.issue
	from deciding d join head_revisions h using (repo, head_sha)
	where h.missing or not exists (
		select 1 from check_run_verdicts v
		where v.repo = h.repo and v.head_sha = h.head_sha and v.check_name = $3
			and v.confirmed and v.app_id = $2 and v.decision_revision = h.revision
			and not exists (
				select 1 from check_run_post_attempts a
				where a.repo = v.repo and a.head_sha = v.head_sha and a.check_name = v.check_name and a.unresolved))`

func (w *Writer) catchUp(ctx context.Context, lease *pgxpool.Conn) error {
	if len(w.Repos) == 0 {
		w.caughtUp = false
		return nil
	}
	repos := w.scopeRepos()
	var same bool
	if err := lease.QueryRow(ctx, `select exists (
		select 1 from verification_writer_scope where app_id = $1 and repos = $2::text[] and origin = $3)`,
		w.AppID, repos, w.Origin).Scan(&same); err != nil {
		return fmt.Errorf("read the scope: %w", err)
	}
	if same && w.caughtUp {
		return nil
	}
	err := pgx.BeginFunc(ctx, lease, func(tx pgx.Tx) error {
		var changed bool
		if err := tx.QueryRow(ctx, `
			with recorded as (
				insert into verification_writer_scope as s (app_id, repos, origin) values ($1, $2::text[], $3)
				on conflict (id) do update set app_id = excluded.app_id, repos = excluded.repos,
					origin = excluded.origin, prepared_at = now()
				where (s.app_id, s.repos, s.origin) is distinct from (excluded.app_id, excluded.repos, excluded.origin)
				returning 1)
			select exists (select 1 from recorded)`, w.AppID, repos, w.Origin).Scan(&changed); err != nil {
			return fmt.Errorf("record the scope: %w", err)
		}
		if changed {
			if _, err := tx.Exec(ctx, oweIssues(scopedIssues), repos); err != nil {
				return fmt.Errorf("mark every open pull request of the scope owed: %w", err)
			}
		} else if _, err := tx.Exec(ctx, oweIssues(undecidedIssues), repos, w.AppID, checknames.DispatchVerificationCheck); err != nil {
			return fmt.Errorf("mark the undecided heads owed: %w", err)
		}
		if _, err := tx.Exec(ctx, `
			insert into verification_owed_heads as o (repo, head_sha)
			select v.repo, v.head_sha from check_run_verdicts v
			where v.repo = any($1::text[]) and v.check_name = $2 and v.conclusion = 'success'
				and exists (
					select from pull_request_heads h
					where lower(h.repo) = v.repo and h.head_sha = v.head_sha and h.state = 'open'
						and ($3::boolean or verification_pr_issue(h.repo, h.number) is null))
			order by v.repo collate "C", v.head_sha collate "C"
			on conflict (repo, head_sha) do update set gen = o.gen + 1, due_at = now(), failures = 0`,
			repos, checknames.DispatchVerificationCheck, changed); err != nil {
			return fmt.Errorf("mark open heads with a stored success owed: %w", err)
		}
		return nil
	})
	if err != nil {
		return err
	}
	w.caughtUp = true
	return nil
}

// Run decides the owed marks under the lease verification-writer: a pass at start, on each wake
// and when the earliest kept mark falls due. A pass first catches up (catchUp), then reads up to
// 200 due marks a round, and runs rounds until none is left due.
func (w *Writer) Run(ctx context.Context, leases duty.Leases, wake <-chan struct{}) {
	held := &duty.HeldLease{Leases: leases}
	loop := duty.WokenLoop{Lease: writerLease, Leases: held, Logger: w.log(), Wake: wake, Retry: writerRetry,
		Pass: func(ctx context.Context) time.Time { return w.pass(ctx, held.Conn) }}
	if w.Clock != nil {
		loop.Clock = w.Clock
	}
	duty.RunWoken(ctx, loop)
}

func (w *Writer) pass(ctx context.Context, lease *pgxpool.Conn) time.Time {
	if err := w.catchUp(ctx, lease); err != nil {
		if ctx.Err() == nil {
			w.log().Error("dispatch: verification writer catch-up failed", "retry_in", writerRetry, "error", err)
		}
		return w.now().Add(writerRetry)
	}
	for {
		more, err := w.round(ctx, lease)
		if err == errHeadRecoveryPending {
			return w.now().Add(writerRetry)
		}
		if err != nil {
			if ctx.Err() == nil {
				w.log().Warn("dispatch: verification: a round failed", "error", err)
			}
			return w.now().Add(writerRetry)
		}
		if !more {
			break
		}
	}
	next, err := w.nextDue(ctx, lease)
	if err != nil {
		w.log().Warn("dispatch: verification: read the next due mark", "error", err)
		return w.now().Add(writerRetry)
	}
	return next
}

func (w *Writer) nextDue(ctx context.Context, q store.Queryer) (time.Time, error) {
	var next *time.Time
	if err := q.QueryRow(ctx, `
		select least(
			(select min(due_at) from verification_owed),
			(select min(due_at) from verification_owed_heads where repo = any($1::text[])))`, w.repos()).Scan(&next); err != nil {
		return time.Time{}, err
	}
	if next == nil || (!w.retryReceiptsAt.IsZero() && w.retryReceiptsAt.Before(*next)) {
		return w.retryReceiptsAt, nil
	}
	return *next, nil
}

type owedWork struct {
	issue              string
	head               openHead
	id, gen            int64
	failures           int
	failed             bool
	retryAt            time.Time
	again              bool
	waitingForRecovery bool
}

func (w *Writer) round(ctx context.Context, lease *pgxpool.Conn) (more bool, err error) {
	repos := w.scopeRepos()
	ready := repos
	if !w.HeadRecoverySince.IsZero() {
		if err := lease.QueryRow(ctx, `
			select array(select repo from merge_window_repositories
				where repo = any($1::text[]) and verification_heads_recovered_at >= $2
				order by repo)`,
			repos, w.HeadRecoverySince).Scan(&ready); err != nil {
			return false, fmt.Errorf("read completed verification head recoveries: %w", err)
		}
		if len(ready) == 0 {
			return false, errHeadRecoveryPending
		}
	}
	blocked, err := w.recoverPosts(ctx, lease, ready)
	if err != nil {
		return false, err
	}
	if len(ready) < len(repos) {
		w.retryReceiptAt(time.Time{})
	}
	if len(w.Repos) == 0 {
		return false, nil
	}
	rows, err := lease.Query(ctx, `
		with due as (
			select id, gen, issue_key, '' as repo, '' as head_sha, failures, due_at
			from verification_owed where due_at <= $1
			union all
			select id, gen, '', repo, head_sha, failures, due_at
			from verification_owed_heads where due_at <= $1 and repo = any($3::text[]))
		select id, gen, issue_key, repo, head_sha, failures from due
		order by due_at, id, repo limit $2`, w.now(), marksPerRound, repos)
	if err != nil {
		return false, fmt.Errorf("read the owed marks: %w", err)
	}
	works, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (*owedWork, error) {
		work := &owedWork{}
		return work, row.Scan(&work.id, &work.gen, &work.issue, &work.head.repo, &work.head.head, &work.failures)
	})
	if err != nil {
		return false, fmt.Errorf("read the owed marks: %w", err)
	}
	if len(works) == 0 {
		return false, nil
	}
	plans, err := w.planHeads(ctx, lease, works, ready)
	if err != nil {
		return false, err
	}
	for _, repo := range ready {
		if err := w.publishRepo(ctx, lease, repo, plans, blocked); err != nil {
			return false, err
		}
	}
	if err := w.settleMarks(ctx, lease, works, false); err != nil {
		return false, err
	}
	if err := w.settleMarks(ctx, lease, works, true); err != nil {
		return false, err
	}
	return len(works) == marksPerRound, nil
}

type headPlan struct {
	repo, head string
	prs        []DecidedPR
	pulls      []openPull
	works      []*owedWork
	stable     bool
	superseded bool
}

type openHead struct {
	repo, head string
}

func (w *Writer) planHeads(ctx context.Context, q store.Queryer, works []*owedWork, ready []string) (map[openHead]*headPlan, error) {
	issues := make([]string, 0, len(works))
	for _, work := range works {
		if work.issue != "" {
			issues = append(issues, work.issue)
		}
	}
	heads, err := w.issueHeads(ctx, q, issues)
	if err != nil {
		return nil, err
	}
	plans := map[openHead]*headPlan{}
	failed := map[openHead]bool{}
	for _, work := range works {
		keys := heads[work.issue]
		if work.head.repo != "" {
			keys = []openHead{work.head}
		}
		for _, key := range keys {
			if !slices.Contains(ready, key.repo) {
				work.waitingForRecovery = true
				continue
			}
			if failed[key] {
				work.failed = true
				continue
			}
			if plan := plans[key]; plan != nil {
				plan.works = append(plan.works, work)
				continue
			}
			plan, err := w.planHead(ctx, q, key)
			if err != nil {
				w.log().Warn("dispatch: verification: decide a head", "repo", key.repo, "head", key.head, "issue", work.issue, "error", err)
				work.failed = true
				failed[key] = true
				continue
			}
			plan.works = []*owedWork{work}
			plans[key] = plan
		}
	}
	return plans, nil
}

func (w *Writer) issueHeads(ctx context.Context, q store.Queryer, issues []string) (map[string][]openHead, error) {
	rows, err := q.Query(ctx, `
		select distinct owners.issue, h.repo, h.head_sha
		from (`+openIssueHeads+`) h
		left join lateral (
			select d.issue_key from verification_decisions d
			where lower(d.repo) = h.repo and d.number = h.number
			order by d.revision desc limit 1
		) newest on true
		cross join lateral (values (h.issue), (newest.issue_key)) owners(issue)
		where owners.issue = any($2::text[])
		order by 1, 2, 3`, w.repos(), issues)
	if err != nil {
		return nil, fmt.Errorf("read the open heads of owed issues: %w", err)
	}
	heads := make(map[string][]openHead, len(issues))
	var issue string
	var h openHead
	if _, err := pgx.ForEachRow(rows, []any{&issue, &h.repo, &h.head}, func() error {
		heads[issue] = append(heads[issue], h)
		return nil
	}); err != nil {
		return nil, fmt.Errorf("read the open heads of owed issues: %w", err)
	}
	return heads, nil
}

type openPull struct {
	number   int
	headRef  string
	inRepo   bool
	issue    string
	private  bool
	mark     markVersion
	revision int64
}

func openPullsAt(ctx context.Context, q store.Queryer, repo, head string) ([]openPull, error) {
	rows, err := q.Query(ctx, `
		select h.number, h.head_ref, pull_request_head_in_repo(h.repo, h.number),
			coalesce(owner.issue, ''), coalesce(p.visibility = 'private', false),
			o.id is not null, coalesce(o.id, 0), coalesce(o.gen, 0),
			coalesce((select max(d.revision) from verification_decisions d
				where lower(d.repo) = lower(h.repo) and d.number = h.number and d.head_sha = h.head_sha
					and d.issue_key = owner.issue), 0)
		from pull_request_heads h
		cross join lateral (select verification_pr_issue(h.repo, h.number) as issue) owner
		left join issues i on i.key = owner.issue
		left join projects p on p.key = i.project_key
		left join verification_owed o on o.issue_key = owner.issue
		where lower(h.repo) = lower($1) and h.head_sha = $2 and h.state = 'open'
		order by h.number`, repo, head)
	if err != nil {
		return nil, fmt.Errorf("read the open pull requests at %s: %w", head, err)
	}
	pulls, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (openPull, error) {
		var p openPull
		err := row.Scan(&p.number, &p.headRef, &p.inRepo, &p.issue, &p.private,
			&p.mark.present, &p.mark.id, &p.mark.gen, &p.revision)
		return p, err
	})
	if err != nil {
		return nil, fmt.Errorf("read the open pull requests at %s: %w", head, err)
	}
	return pulls, nil
}

func (w *Writer) planHead(ctx context.Context, q store.Queryer, key openHead) (*headPlan, error) {
	pulls, err := openPullsAt(ctx, q, key.repo, key.head)
	if err != nil {
		return nil, err
	}
	deciding := decidingPulls(pulls)
	plan := &headPlan{repo: key.repo, head: key.head, pulls: deciding, stable: true}
	for _, pull := range deciding {
		decided := DecidedPR{Repo: key.repo, Number: pull.number, Issue: pull.issue, Private: pull.private}
		if decided.Issue != "" {
			if decided.Decision, err = Decide(ctx, w.Reader, decided.Issue, key.pr(pull)); err != nil {
				return nil, fmt.Errorf("decide %s#%d for %s: %w", key.repo, pull.number, decided.Issue, err)
			}
		}
		plan.prs = append(plan.prs, decided)
	}
	for i, pull := range deciding {
		decided := plan.prs[i]
		if decided.Issue == "" {
			continue
		}
		again, err := Decide(ctx, w.Reader, decided.Issue, key.pr(pull))
		if err != nil {
			return nil, fmt.Errorf("decide %s#%d for %s again: %w", key.repo, pull.number, decided.Issue, err)
		}
		if !sameDecision(decided.Decision, again) {
			plan.stable = false
		}
	}
	return plan, nil
}

func (h openHead) pr(pull openPull) PR {
	return PR{Repo: h.repo, Number: pull.number, Head: h.head, HeadRef: pull.headRef}
}

func decidingPulls(pulls []openPull) []openPull {
	var own []openPull
	for _, pull := range pulls {
		if pull.inRepo {
			own = append(own, pull)
		}
	}
	if len(own) > 0 {
		return own
	}
	return pulls
}

type markVersion struct {
	id, gen int64
	present bool
}

func sameDecision(a, b Decision) bool {
	left, errA := json.Marshal(a)
	right, errB := json.Marshal(b)
	return errA == nil && errB == nil && bytes.Equal(left, right)
}

func (w *Writer) storeDecision(ctx context.Context, q store.Queryer, head string, decided DecidedPR) (int64, bool, error) {
	counted, err := json.Marshal(decided.Decision.Counted)
	if err != nil {
		return 0, false, err
	}
	missing, err := json.Marshal(decided.Decision.Missing)
	if err != nil {
		return 0, false, err
	}
	var revision int64
	var stored bool
	err = q.QueryRow(ctx, `
		with newest as (
			select revision, head_sha, issue_key, pass, legion_pr, counted, missing from verification_decisions
			where lower(repo) = lower($1) and number = $2
			order by revision desc limit 1),
		added as (
			insert into verification_decisions (repo, number, head_sha, issue_key, pass, legion_pr, counted, missing)
			select $1, $2, $3, $4, $5, $6, $7::jsonb, $8::jsonb
			where not exists (
				select 1 from newest where head_sha = $3 and issue_key = $4
					and pass = $5 and legion_pr = $6 and counted = $7::jsonb and missing = $8::jsonb)
			returning revision)
		select coalesce((select revision from added), (select revision from newest)), exists (select 1 from added)`,
		decided.Repo, decided.Number, head, decided.Issue, decided.Decision.Pass, decided.Decision.LegionPR, counted, missing).
		Scan(&revision, &stored)
	if err != nil {
		return 0, false, fmt.Errorf("store the decision of %s#%d at %s for %s: %w", decided.Repo, decided.Number, head, decided.Issue, err)
	}
	return revision, stored, nil
}

func current(repo, head string, prs []DecidedPR, planned []openPull) func(context.Context, store.Queryer) (bool, error) {
	return func(ctx context.Context, q store.Queryer) (bool, error) {
		pulls, err := openPullsAt(ctx, q, repo, head)
		if err != nil {
			return false, err
		}
		deciding := decidingPulls(pulls)
		if !sameDeciders(deciding, planned) {
			return false, nil
		}
		for i, decided := range prs {
			if deciding[i].revision != decided.Revision {
				return false, nil
			}
		}
		return true, nil
	}
}

func sameDeciders(a, b []openPull) bool {
	return slices.EqualFunc(a, b, func(left, right openPull) bool {
		left.revision, right.revision = 0, 0
		return left == right
	})
}

func (w *Writer) publishRepo(ctx context.Context, lease *pgxpool.Conn, repo string, plans map[openHead]*headPlan, blocked map[openHead]bool) error {
	keys := sortedHeads(plans, repo)
	heads := make([]string, len(keys))
	for i, key := range keys {
		heads[i] = key.head
	}
	published, err := readPublishedRuns(ctx, lease, repo, heads)
	if err != nil {
		return err
	}
	var posts []headPost
	var handed []string
	for _, key := range keys {
		plan := plans[key]
		if blocked[key] {
			for _, work := range plan.works {
				work.failed = true
				if work.retryAt.Before(w.retryReceiptsAt) {
					work.retryAt = w.retryReceiptsAt
				}
			}
			continue
		}
		if len(plan.pulls) == 0 {
			continue
		}
		if !plan.stable {
			for _, work := range plan.works {
				work.failed = true
			}
			w.log().Info("dispatch: verification: the evidence changed between two reads; the head waits for a stable read",
				"repository", repo, "head", plan.head)
			continue
		}
		var revision int64
		for i := range plan.prs {
			decided := &plan.prs[i]
			if decided.Issue == "" {
				continue
			}
			rev, stored, err := w.storeDecision(ctx, lease, plan.head, *decided)
			if err != nil {
				return err
			}
			decided.Revision = rev
			revision = max(revision, rev)
			if stored {
				w.log().Info("dispatch: verification: decided", "repo", repo, "number", decided.Number, "head", plan.head,
					"issue", decided.Issue, "revision", rev, "pass", decided.Decision.Pass, "missing", len(decided.Decision.Missing))
			}
		}
		run := published[plan.head]
		if revision == 0 && run.id == 0 {
			var previous bool
			if err := lease.QueryRow(ctx, `
				select exists (select from check_run_verdicts where repo = $1 and head_sha = $2 and check_name = $3)`,
				repo, plan.head, checknames.DispatchVerificationCheck).Scan(&previous); err != nil {
				return fmt.Errorf("read the earlier publication at %s: %w", plan.head, err)
			}
			if !previous {
				continue
			}
		}
		pulls, err := openPullsAt(ctx, lease, repo, plan.head)
		if err != nil {
			return err
		}
		deciding := decidingPulls(pulls)
		if !sameDeciders(deciding, plan.pulls) {
			for _, work := range plan.works {
				work.failed = true
			}
			continue
		}
		for i, pull := range deciding {
			plan.prs[i].Private = pull.private
		}
		conclusion, title, summary := CheckRunText(w.Origin, plan.prs)
		check := current(repo, plan.head, plan.prs, plan.pulls)
		post := mergewindow.HeadPost{Head: plan.head, Conclusion: conclusion, Title: title, Summary: summary, Revision: revision,
			Current: func(ctx context.Context, q store.Queryer) (bool, error) {
				ok, err := check(ctx, q)
				plan.superseded = !ok && err == nil
				return ok, err
			}}
		if err := w.logPosted(ctx, lease, repo, plan.head, run); err != nil {
			w.log().Warn("dispatch: verification: record the earlier run", "repository", repo, "head", plan.head, "error", err)
			for _, work := range plan.works {
				work.failed = true
			}
			continue
		}
		if !run.carries(w.AppID, post) {
			posts = append(posts, headPost{HeadPost: post, PRs: pullRevisions(plan.prs)})
			handed = append(handed, plan.head)
		}
	}
	if len(posts) == 0 {
		return nil
	}
	out, publishErr := w.publish(ctx, lease, repo, posts)
	if publishErr != nil {
		w.log().Warn("dispatch: verification: publish", "repository", repo, "error", publishErr)
	}
	var confirmed map[string]loggedRun
	err = w.logReadFault()
	if err == nil {
		confirmed, err = readPublishedRuns(ctx, lease, repo, handed)
	}
	if err != nil {
		w.log().Warn("dispatch: verification: read the posted runs", "repository", repo, "error", err)
	}
	for _, post := range posts {
		plan := plans[openHead{repo: repo, head: post.Head}]
		run := confirmed[post.Head]
		logErr := w.logPosted(ctx, lease, repo, post.Head, run)
		if logErr != nil {
			w.log().Warn("dispatch: verification: record the posted run", "repository", repo, "head", post.Head, "error", logErr)
		}
		for _, work := range plan.works {
			if plan.superseded && out.Superseded > 0 {
				work.again = true
				continue
			}
			if !run.carries(w.AppID, post.HeadPost) || logErr != nil {
				work.failed = true
				if out.RetryAt.After(work.retryAt) {
					work.retryAt = out.RetryAt
				}
			}
		}
	}
	return nil
}

func sortedHeads(plans map[openHead]*headPlan, repo string) []openHead {
	var keys []openHead
	for key := range plans {
		if key.repo == repo {
			keys = append(keys, key)
		}
	}
	slices.SortFunc(keys, func(a, b openHead) int { return strings.Compare(a.head, b.head) })
	return keys
}

func pullRevisions(prs []DecidedPR) []pullRevision {
	out := make([]pullRevision, 0, len(prs))
	for _, pr := range prs {
		out = append(out, pullRevision{Number: pr.Number, Revision: pr.Revision})
	}
	return out
}

func (w *Writer) settleMarks(ctx context.Context, q *pgxpool.Conn, works []*owedWork, heads bool) error {
	table, order := "verification_owed", `o.issue_key collate "C"`
	if heads {
		table, order = "verification_owed_heads", `o.repo collate "C", o.head_sha collate "C"`
	}
	now := w.now()
	var doneIDs, doneGens, waitIDs, waitGens, againIDs, againGens []int64
	var waitDue []time.Time
	var failuresToAdd []int32
	for _, work := range works {
		if (work.head.repo != "") != heads {
			continue
		}
		switch {
		case work.failed:
			due := now.Add(backoff(work.failures))
			if work.retryAt.After(due) {
				due = work.retryAt
			}
			waitIDs, waitGens, waitDue = append(waitIDs, work.id), append(waitGens, work.gen), append(waitDue, due)
			failuresToAdd = append(failuresToAdd, 1)
		case work.again:
			againIDs, againGens = append(againIDs, work.id), append(againGens, work.gen)
		case work.waitingForRecovery:
			waitIDs, waitGens, waitDue = append(waitIDs, work.id), append(waitGens, work.gen), append(waitDue, now.Add(writerRetry))
			failuresToAdd = append(failuresToAdd, 0)
		default:
			doneIDs, doneGens = append(doneIDs, work.id), append(doneGens, work.gen)
		}
	}
	if len(againIDs) > 0 {
		if _, err := q.Exec(ctx, `
			with locked as (
				select o.id, o.gen from `+table+` o
				join unnest($1::bigint[], $2::bigint[]) v (id, gen) using (id, gen)
				order by `+order+` for update of o)
			update `+table+` o set failures = 0
			from locked l where (o.id, o.gen) = (l.id, l.gen)`, againIDs, againGens); err != nil {
			return fmt.Errorf("keep the superseded marks due: %w", err)
		}
	}
	if len(waitIDs) > 0 {
		if _, err := q.Exec(ctx, `
			with locked as (
				select o.id, o.gen, v.due, v.failures from `+table+` o
				join unnest($1::bigint[], $2::bigint[], $3::timestamptz[], $4::integer[]) v (id, gen, due, failures) using (id, gen)
				order by `+order+` for update of o)
			update `+table+` o set due_at = l.due, failures = o.failures + l.failures
			from locked l where (o.id, o.gen) = (l.id, l.gen)`, waitIDs, waitGens, waitDue, failuresToAdd); err != nil {
			return fmt.Errorf("keep marks due for retry: %w", err)
		}
	}
	if len(doneIDs) > 0 {
		if _, err := q.Exec(ctx, `
			with locked as (
				select o.id, o.gen from `+table+` o
				join unnest($1::bigint[], $2::bigint[]) v (id, gen) using (id, gen)
				order by `+order+` for update of o)
			delete from `+table+` o
			using locked l where (o.id, o.gen) = (l.id, l.gen)`, doneIDs, doneGens); err != nil {
			return fmt.Errorf("delete the served marks: %w", err)
		}
	}
	return nil
}

func backoff(failures int) time.Duration {
	if failures >= 9 {
		return longestWait
	}
	return min(time.Duration(1<<failures)*time.Second, longestWait)
}
