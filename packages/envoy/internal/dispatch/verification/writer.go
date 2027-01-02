package verification

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"reflect"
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

// OwedChannel is the channel on which the owed marks of verification_owed, and the publisher's
// receipts of a post, wake the writer.
const OwedChannel = "dispatch_verification_owed"

const (
	writerLease   = "verification-writer"
	marksPerRound = 200
	writerRetry   = 5 * time.Second
	longestWait   = 5 * time.Minute
)

// Publisher posts one repository's runs of Dispatch verification. (*mergewindow.CheckPublisher)
// implements it; it names only the method the writer calls.
type Publisher interface {
	Publish(ctx context.Context, lease *pgxpool.Conn, repo string, posts []mergewindow.HeadPost) (mergewindow.PublishOutcome, error)
}

// Writer decides each owed issue's open pull requests in its repositories again, stores each
// changed decision in verification_decisions with its revision, and posts one finished run of
// Dispatch verification per head through Publisher (spec R23, R27, R29, R31). AppID is the GitHub
// App the publisher posts as (DISPATCH_APP_ID): the catch-up marks a head whose run is another
// App's, and a round reads only marks that are untagged or its own App's.
type Writer struct {
	AppID     int64
	Pool      *store.Pool
	Reader    Reader
	Publisher Publisher
	Repos     RepoEntries
	Log       *slog.Logger
	Clock     clock.Clock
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

// openIssueHeads is each open pull request of the writer's repositories with the issue that owns
// it (verification_pr_issue), one row per pull request.
const openIssueHeads = `
	select lower(h.repo), h.number, h.head_sha, verification_pr_issue(h.repo, h.number)
	from pull_request_heads h
	where h.state = 'open' and lower(h.repo) = any($1::text[])`

// CatchUp runs once at boot, before Run, in one transaction. It deletes each mark of another App
// (no running writer reads it), the marks of issues that own no open pull request of its
// repositories, and every mark of an issue but its newest, which a running round may not have read
// yet. Then it marks owed, tagged with AppID, each issue that owns an open pull request of its
// repositories whose head has no stored decision, or has no confirmed run of Dispatch verification of
// this App that carries the newest stored decision of the open pull requests there: an App switch
// owes each head a run of the new App, and a decision whose post never went out (its mark was of
// the App before) is posted. An issue whose open heads all have a stored decision and a current run
// of this App gets no mark, so a restart holds no merge.
func (w *Writer) CatchUp(ctx context.Context) error {
	if len(w.Repos) == 0 {
		return nil
	}
	return pgx.BeginFunc(ctx, w.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `delete from verification_owed where app_id is not null and app_id <> $1`, w.AppID); err != nil {
			return fmt.Errorf("delete the marks of another App: %w", err)
		}
		if _, err := tx.Exec(ctx, `
			delete from verification_owed o
			where not exists (
				select 1 from pull_request_heads h
				where h.state = 'open' and lower(h.repo) = any($1::text[]) and verification_pr_issue(h.repo, h.number) = o.issue_key)`,
			w.repos()); err != nil {
			return fmt.Errorf("delete the marks of issues with no open pull request: %w", err)
		}
		if _, err := tx.Exec(ctx, `
			delete from verification_owed o
			where exists (select 1 from verification_owed n where n.issue_key = o.issue_key and n.id > o.id)`); err != nil {
			return fmt.Errorf("keep each issue's newest mark: %w", err)
		}
		tag, err := tx.Exec(ctx, `
			insert into verification_owed (issue_key, app_id)
			select distinct heads.issue, $2::bigint
			from (`+openIssueHeads+`) heads (repo, number, head_sha, issue)
			where heads.issue is not null and (
				not exists (
					select 1 from verification_decisions d
					where lower(d.repo) = heads.repo and d.number = heads.number and d.head_sha = heads.head_sha)
				or not exists (
					select 1 from check_run_verdicts v
					where v.repo = heads.repo and v.head_sha = heads.head_sha and v.check_name = $3
					  and v.confirmed and v.app_id = $2
					  and v.decision_revision >= (
						select max(d.revision) from verification_decisions d
						join pull_request_heads o on lower(o.repo) = lower(d.repo) and o.number = d.number
						  and o.head_sha = d.head_sha and o.state = 'open'
						where lower(d.repo) = heads.repo and d.head_sha = heads.head_sha)))`,
			w.repos(), w.AppID, checknames.DispatchVerificationCheck)
		if err != nil {
			return fmt.Errorf("mark the undecided heads owed: %w", err)
		}
		if err := w.catchUpGroups(ctx, tx); err != nil {
			return err
		}
		if tag.RowsAffected() > 0 {
			if _, err := tx.Exec(ctx, `select pg_notify($1, '')`, OwedChannel); err != nil {
				return fmt.Errorf("wake the writer: %w", err)
			}
		}
		return nil
	})
}

// Run decides the owed marks under the lease verification-writer: a pass at start, on each wake
// and when the earliest kept mark falls due. A pass reads up to 200 due marks a round, and runs
// rounds until none is left due.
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
	for {
		more, err := w.round(ctx, lease)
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

// nextDue is the due time of the earliest mark a round of this writer reads, an issue's, a merge
// group's or a repository's binding, or the zero time.
func (w *Writer) nextDue(ctx context.Context, q store.Queryer) (time.Time, error) {
	var next *time.Time
	if err := q.QueryRow(ctx, `select least(
			(select min(due_at) from verification_owed where app_id is null or app_id = $1),
			(select min(due_at) from verification_owed_groups where lower(repo) = any($2::text[])),
			(select min(due_at) from verification_owed_group_binds where cardinality($2::text[]) > 0))`,
		w.AppID, w.repos()).Scan(&next); err != nil {
		return time.Time{}, err
	}
	if next == nil {
		return time.Time{}, nil
	}
	return *next, nil
}

// round decides one round of due marks: the owed issues' heads, then the owed merge group commits.
// more is true where the round read a full round of either, or served a binding, so more may be due.
func (w *Writer) round(ctx context.Context, lease *pgxpool.Conn) (more bool, err error) {
	more, err = w.drainIssues(ctx, lease)
	if err != nil {
		return more, err
	}
	moreGroups, err := w.drainGroups(ctx, lease)
	return more || moreGroups, err
}

type owedMark struct {
	id       int64
	issue    string
	failures int
}

// issueWork is the marks of one issue a round read, and whether every head it serves was
// published in full.
type issueWork struct {
	issue    string
	ids      []int64
	failures int
	failed   bool
	retryAt  time.Time
	again    bool
}

func (w *Writer) drainIssues(ctx context.Context, lease *pgxpool.Conn) (bool, error) {
	if len(w.Repos) == 0 {
		return false, nil
	}
	rows, err := lease.Query(ctx, `
		select id, issue_key, failures from verification_owed
		where due_at <= $1 and (app_id is null or app_id = $2)
		order by due_at, id limit $3`, w.now(), w.AppID, marksPerRound)
	if err != nil {
		return false, fmt.Errorf("read the owed marks: %w", err)
	}
	marks, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (owedMark, error) {
		var m owedMark
		return m, row.Scan(&m.id, &m.issue, &m.failures)
	})
	if err != nil {
		return false, fmt.Errorf("read the owed marks: %w", err)
	}
	if len(marks) == 0 {
		return false, nil
	}
	var works []*issueWork
	byIssue := map[string]*issueWork{}
	for _, m := range marks {
		work := byIssue[m.issue]
		if work == nil {
			work = &issueWork{issue: m.issue}
			byIssue[m.issue] = work
			works = append(works, work)
		}
		work.ids = append(work.ids, m.id)
		work.failures = max(work.failures, m.failures)
	}
	plans, err := w.planHeads(ctx, lease, works)
	if err != nil {
		return false, err
	}
	for _, repo := range w.repos() {
		if err := w.publishRepo(ctx, lease, repo, plans, byIssue); err != nil {
			return false, err
		}
	}
	if err := w.oweMemberGroups(ctx, lease, works); err != nil {
		return false, err
	}
	if err := w.settleMarks(ctx, lease, works); err != nil {
		return false, err
	}
	return len(marks) == marksPerRound, nil
}

// headPlan is one head's run: the deciding pull requests and the issues whose marks it serves.
type headPlan struct {
	repo, head string
	prs        []DecidedPR
	issues     []string
	stable     bool
}

type openHead struct {
	repo, head string
}

// planHeads decides the heads of each issue's open pull requests. A head is planned once per
// round, whichever issue first reaches it: the run at a head is decided by every pull request that
// decides there, whichever issue owns it. A failed read leaves the issue's marks for a later round.
func (w *Writer) planHeads(ctx context.Context, q store.Queryer, works []*issueWork) (map[openHead]*headPlan, error) {
	plans := map[openHead]*headPlan{}
	for _, work := range works {
		heads, err := w.issueHeads(ctx, q, work.issue)
		if err != nil {
			return nil, err
		}
		for _, key := range heads {
			if plan := plans[key]; plan != nil {
				plan.issues = append(plan.issues, work.issue)
				continue
			}
			plan, err := w.planHead(ctx, q, key)
			if err != nil {
				w.log().Warn("dispatch: verification: decide a head", "repo", key.repo, "head", key.head, "issue", work.issue, "error", err)
				work.failed = true
				continue
			}
			plan.issues = []string{work.issue}
			plans[key] = plan
		}
	}
	return plans, nil
}

func (w *Writer) issueHeads(ctx context.Context, q store.Queryer, issue string) ([]openHead, error) {
	rows, err := q.Query(ctx, `
		select distinct heads.repo, heads.head_sha
		from (`+openIssueHeads+`) heads (repo, number, head_sha, issue)
		where heads.issue = $2
		order by 1, 2`, w.repos(), issue)
	if err != nil {
		return nil, fmt.Errorf("read the open heads of %s: %w", issue, err)
	}
	heads, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (openHead, error) {
		var h openHead
		return h, row.Scan(&h.repo, &h.head)
	})
	if err != nil {
		return nil, fmt.Errorf("read the open heads of %s: %w", issue, err)
	}
	return heads, nil
}

type openPull struct {
	number  int
	headRef string
	inRepo  bool
	issue   *string
	private bool
}

// openPullsAt reads every open pull request at one head of repo in number order, with whether its
// head branch is in the repository itself (pull_request_head_in_repo), the issue that owns it
// (verification_pr_issue) and whether that issue's project is private. planHead decides what it
// reads, and current reads it again just before a success is posted.
func openPullsAt(ctx context.Context, q store.Queryer, repo, head string) ([]openPull, error) {
	rows, err := q.Query(ctx, `
		select h.number, h.head_ref, pull_request_head_in_repo(h.repo, h.number), verification_pr_issue(h.repo, h.number),
			coalesce((select p.visibility = 'private' from issues i join projects p on p.key = i.project_key
				where i.key = verification_pr_issue(h.repo, h.number)), false)
		from pull_request_heads h
		where lower(h.repo) = lower($1) and h.head_sha = $2 and h.state = 'open'
		order by h.number`, repo, head)
	if err != nil {
		return nil, fmt.Errorf("read the open pull requests at %s: %w", head, err)
	}
	pulls, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (openPull, error) {
		var p openPull
		return p, row.Scan(&p.number, &p.headRef, &p.inRepo, &p.issue, &p.private)
	})
	if err != nil {
		return nil, fmt.Errorf("read the open pull requests at %s: %w", head, err)
	}
	return pulls, nil
}

// planHead decides every pull request that decides at one head (decidingPulls). The claim and
// window-fact triggers mark a change of which pull requests decide there. Each deciding pull request
// is decided twice, in separate reads, and the head is stable only where both reads agree: Decide's
// reads are separate statements, so one read can join records of two moments.
func (w *Writer) planHead(ctx context.Context, q store.Queryer, key openHead) (*headPlan, error) {
	pulls, err := openPullsAt(ctx, q, key.repo, key.head)
	if err != nil {
		return nil, err
	}
	plan := &headPlan{repo: key.repo, head: key.head, stable: true}
	for _, pull := range decidingPulls(pulls) {
		decided := DecidedPR{Repo: key.repo, Number: pull.number, Private: pull.private}
		if pull.issue != nil {
			decided.Issue = *pull.issue
			pr := PR{Repo: key.repo, Number: pull.number, Head: key.head, HeadRef: pull.headRef}
			if decided.Decision, err = Decide(ctx, w.Reader, decided.Issue, pr); err != nil {
				return nil, fmt.Errorf("decide %s#%d for %s: %w", key.repo, pull.number, decided.Issue, err)
			}
		}
		plan.prs = append(plan.prs, decided)
	}
	for _, decided := range plan.prs {
		if decided.Issue == "" {
			continue
		}
		pr := PR{Repo: key.repo, Number: decided.Number, Head: key.head, HeadRef: headRefOf(pulls, decided.Number)}
		again, err := Decide(ctx, w.Reader, decided.Issue, pr)
		if err != nil {
			return nil, fmt.Errorf("decide %s#%d for %s again: %w", key.repo, decided.Number, decided.Issue, err)
		}
		if !sameDecision(decided.Decision, again) {
			plan.stable = false
		}
	}
	return plan, nil
}

func headRefOf(pulls []openPull, number int) string {
	for _, pull := range pulls {
		if pull.number == number {
			return pull.headRef
		}
	}
	return ""
}

// decidingPulls is the pull requests of pulls, the open ones at one head, that decide there. Where
// any has its head branch in the repository itself (pull_request_head_in_repo, the rule the merge
// gate and the results route read, which takes a head Dispatch holds no fact of as in the
// repository), those decide; where none does, all decide.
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

func sameDecision(a, b Decision) bool {
	left, errA := json.Marshal(a)
	right, errB := json.Marshal(b)
	return errA == nil && errB == nil && reflect.DeepEqual(left, right)
}

// storeDecision stores decided where it differs from the newest stored decision of its repository,
// number, head and issue, and answers the revision that names it.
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
			select revision, pass, legion_pr, counted, missing from verification_decisions
			where lower(repo) = lower($1) and number = $2 and head_sha = $3 and issue_key = $4
			order by revision desc limit 1),
		added as (
			insert into verification_decisions (repo, number, head_sha, issue_key, pass, legion_pr, counted, missing)
			select $1, $2, $3, $4, $5, $6, $7::jsonb, $8::jsonb
			where not exists (
				select 1 from newest where pass = $5 and legion_pr = $6 and counted = $7::jsonb and missing = $8::jsonb)
			returning revision)
		select coalesce((select revision from added), (select revision from newest)), exists (select 1 from added)`,
		decided.Repo, decided.Number, head, decided.Issue, decided.Decision.Pass, decided.Decision.LegionPR, counted, missing).
		Scan(&revision, &stored)
	if err != nil {
		return 0, false, fmt.Errorf("store the decision of %s#%d at %s for %s: %w", decided.Repo, decided.Number, head, decided.Issue, err)
	}
	return revision, stored, nil
}

// current answers whether the round's run at head still stands: the pull requests that decide there
// now (openPullsAt, decidingPulls, the read and the rule planHead decides by) are prs, each owned by
// the issue it was decided for, and each one's decision is still the newest stored one at head. The
// publisher asks it just before it posts a success, so a delayed or repeated input never restores a
// superseded success, and a head where a deciding pull request left, opened, changed issue or
// changed its head repository while the round ran gets none.
func current(repo, head string, prs []DecidedPR) func(context.Context, store.Queryer) (bool, error) {
	return func(ctx context.Context, q store.Queryer) (bool, error) {
		pulls, err := openPullsAt(ctx, q, repo, head)
		if err != nil {
			return false, err
		}
		if !sameDeciders(decidingPulls(pulls), prs) {
			return false, nil
		}
		for _, decided := range prs {
			if decided.Issue == "" {
				return false, nil
			}
			var newest int64
			if err := q.QueryRow(ctx, `
				select coalesce(max(revision), 0) from verification_decisions
				where lower(repo) = lower($1) and number = $2 and head_sha = $3 and issue_key = $4`,
				repo, decided.Number, head, decided.Issue).Scan(&newest); err != nil {
				return false, err
			}
			if newest != decided.Revision {
				return false, nil
			}
		}
		return true, nil
	}
}

// sameDeciders answers whether deciding, the pull requests that decide at a head now, are prs: the
// same numbers in the same order, each owned by the issue it was decided for ("" for none).
func sameDeciders(deciding []openPull, prs []DecidedPR) bool {
	if len(deciding) != len(prs) {
		return false
	}
	for i, pull := range deciding {
		var issue string
		if pull.issue != nil {
			issue = *pull.issue
		}
		if pull.number != prs[i].Number || issue != prs[i].Issue {
			return false
		}
	}
	return true
}

// publishRepo stores the decisions of repo's stable heads, hands the publisher each head whose
// run differs from the one it posted last, and then logs each planned head's run that the journal
// holds as posted and the writer has not logged (logPosted). A head that is a live merge group
// commit keeps its stored decisions, which the groups that merge a pull request there read, and
// gets no run of its own: the group's decision is written there.
func (w *Writer) publishRepo(ctx context.Context, lease *pgxpool.Conn, repo string, plans map[openHead]*headPlan, works map[string]*issueWork) error {
	keys := sortedHeads(plans, repo)
	heads := make([]string, len(keys))
	for i, key := range keys {
		heads[i] = key.head
	}
	groups, err := liveGroupCommits(ctx, lease, repo, heads)
	if err != nil {
		return err
	}
	var planned, posts []headPost
	var served []*headPlan
	for _, key := range keys {
		plan := plans[key]
		if !plan.stable {
			for _, issue := range plan.issues {
				works[issue].failed = true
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
		if groups[plan.head] {
			w.log().Info("dispatch: verification: the head is a live merge group commit; the group's decision is written there",
				"repository", repo, "head", plan.head)
			continue
		}
		conclusion, title, summary := CheckRunText(plan.prs)
		post := mergewindow.HeadPost{Head: plan.head, Conclusion: conclusion, Title: title, Summary: summary, Revision: revision,
			Current: outsideLiveGroup(repo, plan.head, current(repo, plan.head, plan.prs))}
		unchanged, err := w.posted(ctx, lease, repo, post)
		if err != nil {
			return err
		}
		planned = append(planned, headPost{HeadPost: post, PRs: pullRevisions(plan.prs)})
		if unchanged {
			continue
		}
		posts = append(posts, planned[len(planned)-1])
		served = append(served, plan)
	}
	out, err := w.publish(ctx, lease, repo, posts)
	if err != nil || !out.Complete || !out.RetryAt.IsZero() {
		if err != nil {
			w.log().Warn("dispatch: verification: publish", "repository", repo, "error", err)
		}
		for _, plan := range served {
			for _, issue := range plan.issues {
				works[issue].failed = true
				if out.RetryAt.After(works[issue].retryAt) {
					works[issue].retryAt = out.RetryAt
				}
			}
		}
	}
	if out.Superseded > 0 {
		for _, plan := range served {
			for _, issue := range plan.issues {
				works[issue].again = true
			}
		}
	}
	for _, head := range w.logPosted(ctx, lease, repo, planned) {
		for _, issue := range plans[openHead{repo: repo, head: head}].issues {
			works[issue].failed = true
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

// posted answers whether the confirmed run of this App at the head already carries post's
// conclusion, title, summary and revision, so the writer hands the publisher nothing for it: an
// output-only patch goes out only when the decision's text changes.
func (w *Writer) posted(ctx context.Context, q store.Queryer, repo string, post mergewindow.HeadPost) (bool, error) {
	var same bool
	err := q.QueryRow(ctx, `
		select exists (
			select 1 from check_run_verdicts v
			where v.repo = $1 and v.head_sha = $2 and v.check_name = $3 and v.app_id = $4 and v.confirmed
			  and v.conclusion = $5 and v.title = $6 and v.summary_sha256 = $7 and v.decision_revision = $8
			  and not exists (
				select 1 from check_run_post_attempts a
				where a.repo = v.repo and a.head_sha = v.head_sha and a.check_name = v.check_name and a.unresolved))`,
		repo, post.Head, checknames.DispatchVerificationCheck, w.AppID, post.Conclusion, post.Title, summarySHA256(post.Summary), post.Revision).Scan(&same)
	if err != nil {
		return false, fmt.Errorf("read the posted run at %s: %w", post.Head, err)
	}
	return same, nil
}

// settleMarks deletes the marks a round served in full. A mark whose head failed keeps its place
// until the later of the publisher's retry time and 2^failures seconds (at most five minutes), with
// one failure more. An issue whose success the publisher found superseded is marked again, due now.
func (w *Writer) settleMarks(ctx context.Context, q *pgxpool.Conn, works []*issueWork) error {
	now := w.now()
	var done []int64
	for _, work := range works {
		if !work.failed {
			done = append(done, work.ids...)
			continue
		}
		due := now.Add(backoff(work.failures))
		if work.retryAt.After(due) {
			due = work.retryAt
		}
		if _, err := q.Exec(ctx, `update verification_owed set due_at = $2, failures = failures + 1 where id = any($1::bigint[])`,
			work.ids, due); err != nil {
			return fmt.Errorf("keep the marks of %s: %w", work.issue, err)
		}
	}
	if len(done) > 0 {
		if _, err := q.Exec(ctx, `delete from verification_owed where id = any($1::bigint[])`, done); err != nil {
			return fmt.Errorf("delete the served marks: %w", err)
		}
	}
	for _, work := range works {
		if work.again {
			if _, err := q.Exec(ctx, `select verification_owe($1)`, work.issue); err != nil {
				return fmt.Errorf("mark %s again: %w", work.issue, err)
			}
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
