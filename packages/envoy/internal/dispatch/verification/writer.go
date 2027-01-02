package verification

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"maps"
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
// App the publisher posts as (DISPATCH_APP_ID). Each pass first brings the owed marks up to the
// writer's App and repositories (catchUp), then serves the due marks.
type Writer struct {
	AppID     int64
	Pool      *store.Pool
	Reader    Reader
	Publisher Publisher
	Repos     RepoEntries
	Log       *slog.Logger
	Clock     clock.Clock
	// Origin is Dispatch's canonical origin (DISPATCH_SERVER_URL), on which each run's summary links
	// the stored decision of each pull request it names (CheckRunText); "" links none.
	Origin string

	// caughtUp is true once a catch-up of this writer committed: from then on a pass whose scope
	// stands as recorded marks nothing.
	caughtUp bool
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

// scopeRepos is the writer's repositories as verification_writer_scope records them: lower-case,
// sorted, each once.
func (w *Writer) scopeRepos() []string {
	repos := w.repos()
	slices.Sort(repos)
	return slices.Compact(repos)
}

// openIssueHeads is each open pull request of the writer's repositories with the issue that owns
// it (verification_pr_issue), one row per pull request.
const openIssueHeads = `
	select lower(h.repo), h.number, h.head_sha, verification_pr_issue(h.repo, h.number)
	from pull_request_heads h
	where h.state = 'open' and lower(h.repo) = any($1::text[])`

func oweIssues(where string) string {
	if where != "" {
		where = " and (" + where + ")"
	}
	return `
		insert into verification_owed as o (issue_key)
		select owed.issue from (
			select distinct heads.issue
			from (` + openIssueHeads + `) heads (repo, number, head_sha, issue)
			where heads.issue is not null` + where + `
		) owed
		order by owed.issue collate "C"
		on conflict (issue_key) do update set gen = o.gen + 1, due_at = now(), failures = 0,
			xact_id = excluded.xact_id`
}

// undecidedHead holds for a head with no stored decision, or with no confirmed run of Dispatch
// verification ($3) of this App ($2) that carries the newest stored decision of the open pull
// requests there.
const undecidedHead = `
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
			where lower(d.repo) = heads.repo and d.head_sha = heads.head_sha))`

// catchUp brings the owed marks up to this writer's scope, its App and its repositories, before a
// pass serves any mark. It runs on the lease connection, so only the lease holder runs it, in one
// transaction.
//
// Where verification_writer_scope records no scope, or another App or other repositories, it marks
// owed every issue that owns an open pull request of its repositories, and records its own scope.
// While a head was outside the scope no writer decided it, a writer of other repositories may have
// served its issue's mark, and a run of another App is not this writer's. The marks and the scope
// commit together: where a mark fails, no scope is recorded and the next pass marks them all again.
//
// Where the scope stands as recorded, the first catch-up of this writer marks owed only each issue
// that owns an open pull request whose head is undecided (undecidedHead), so a decision whose post
// never went out is posted, and a restart with nothing changed holds no merge. Later passes of the
// writer mark nothing.
func (w *Writer) catchUp(ctx context.Context, lease *pgxpool.Conn) error {
	if len(w.Repos) == 0 {
		return nil
	}
	repos := w.scopeRepos()
	var same bool
	if err := lease.QueryRow(ctx, `select exists (select 1 from verification_writer_scope where app_id = $1 and repos = $2::text[])`,
		w.AppID, repos).Scan(&same); err != nil {
		return fmt.Errorf("read the scope: %w", err)
	}
	if same && w.caughtUp {
		return nil
	}
	err := pgx.BeginFunc(ctx, lease, func(tx pgx.Tx) error {
		var changed bool
		if err := tx.QueryRow(ctx, `
			with recorded as (
				insert into verification_writer_scope as s (app_id, repos) values ($1, $2::text[])
				on conflict (id) do update set app_id = excluded.app_id, repos = excluded.repos, prepared_at = now()
				where (s.app_id, s.repos) is distinct from (excluded.app_id, excluded.repos)
				returning 1)
			select exists (select 1 from recorded)`, w.AppID, repos).Scan(&changed); err != nil {
			return fmt.Errorf("record the scope: %w", err)
		}
		if changed {
			if _, err := tx.Exec(ctx, oweIssues(""), repos); err != nil {
				return fmt.Errorf("mark every open pull request of the scope owed: %w", err)
			}
			return nil
		}
		if _, err := tx.Exec(ctx, oweIssues(undecidedHead), repos, w.AppID, checknames.DispatchVerificationCheck); err != nil {
			return fmt.Errorf("mark the undecided heads owed: %w", err)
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

// pass catches up and serves the due marks. A catch-up that fails serves no mark, and the next
// pass, after writerRetry, catches up again: a mark is never served under a scope it was not
// prepared for.
func (w *Writer) pass(ctx context.Context, lease *pgxpool.Conn) time.Time {
	if err := w.catchUp(ctx, lease); err != nil {
		if ctx.Err() == nil {
			w.log().Error("dispatch: verification writer catch-up failed", "retry_in", writerRetry, "error", err)
		}
		return w.now().Add(writerRetry)
	}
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

// nextDue is the due time of the earliest owed mark, or the zero time.
func (w *Writer) nextDue(ctx context.Context, q store.Queryer) (time.Time, error) {
	var next *time.Time
	if err := q.QueryRow(ctx, `select min(due_at) from verification_owed`).Scan(&next); err != nil {
		return time.Time{}, err
	}
	if next == nil {
		return time.Time{}, nil
	}
	return *next, nil
}

// issueWork is the mark of one issue a round read, as verification_owed held it (its identity and
// generation name the version of the mark the round serves), and how the round served it.
type issueWork struct {
	issue    string
	id, gen  int64
	failures int
	failed   bool
	retryAt  time.Time
	again    bool
}

// round serves one round of due marks. more is true where the round read a full round, so more may
// be due. It holds no lock on a mark while it decides and posts: an input write during the round
// moves the mark's generation, and settleMarks leaves a mark whose generation moved.
func (w *Writer) round(ctx context.Context, lease *pgxpool.Conn) (more bool, err error) {
	if len(w.Repos) == 0 {
		return false, nil
	}
	rows, err := lease.Query(ctx, `
		select id, gen, issue_key, failures from verification_owed
		where due_at <= $1
		order by due_at, id limit $2`, w.now(), marksPerRound)
	if err != nil {
		return false, fmt.Errorf("read the owed marks: %w", err)
	}
	works, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (*issueWork, error) {
		work := &issueWork{}
		return work, row.Scan(&work.id, &work.gen, &work.issue, &work.failures)
	})
	if err != nil {
		return false, fmt.Errorf("read the owed marks: %w", err)
	}
	if len(works) == 0 {
		return false, nil
	}
	byIssue := make(map[string]*issueWork, len(works))
	for _, work := range works {
		byIssue[work.issue] = work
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
	if err := w.settleMarks(ctx, lease, works); err != nil {
		return false, err
	}
	return len(works) == marksPerRound, nil
}

// headPlan is one head's run: the deciding pull requests and the issues whose marks it serves.
type headPlan struct {
	repo, head string
	prs        []DecidedPR
	marks      map[string]markVersion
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
	deciding := decidingPulls(pulls)
	marks, err := decidingMarks(ctx, q, deciding)
	if err != nil {
		return nil, err
	}
	plan := &headPlan{repo: key.repo, head: key.head, marks: marks, stable: true}
	for _, pull := range deciding {
		decided := DecidedPR{Repo: key.repo, Number: pull.number, Private: pull.private}
		if pull.issue != nil {
			decided.Issue = *pull.issue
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

// pr is pull, open at head h, as Decide names it.
func (h openHead) pr(pull openPull) PR {
	return PR{Repo: h.repo, Number: pull.number, Head: h.head, HeadRef: pull.headRef}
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

type markVersion struct {
	id, gen int64
}

func decidingMarks(ctx context.Context, q store.Queryer, deciding []openPull) (map[string]markVersion, error) {
	issues := make([]string, 0, len(deciding))
	for _, pull := range deciding {
		if pull.issue != nil {
			issues = append(issues, *pull.issue)
		}
	}
	rows, err := q.Query(ctx, `select issue_key, id, gen from verification_owed where issue_key = any($1::text[])`, issues)
	if err != nil {
		return nil, fmt.Errorf("read the deciding issues' marks: %w", err)
	}
	marks := make(map[string]markVersion, len(issues))
	var issue string
	var mark markVersion
	if _, err := pgx.ForEachRow(rows, []any{&issue, &mark.id, &mark.gen}, func() error {
		marks[issue] = mark
		return nil
	}); err != nil {
		return nil, fmt.Errorf("read the deciding issues' marks: %w", err)
	}
	return marks, nil
}

func sameDecision(a, b Decision) bool {
	left, errA := json.Marshal(a)
	right, errB := json.Marshal(b)
	return errA == nil && errB == nil && bytes.Equal(left, right)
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

func current(repo, head string, prs []DecidedPR, marks map[string]markVersion) func(context.Context, store.Queryer) (bool, error) {
	return func(ctx context.Context, q store.Queryer) (bool, error) {
		pulls, err := openPullsAt(ctx, q, repo, head)
		if err != nil {
			return false, err
		}
		deciding := decidingPulls(pulls)
		if !sameDeciders(deciding, prs) {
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
		now, err := decidingMarks(ctx, q, deciding)
		return err == nil && maps.Equal(marks, now), err
	}
}

func sameDeciders(deciding []openPull, prs []DecidedPR) bool {
	if len(deciding) != len(prs) {
		return false
	}
	for i, pull := range deciding {
		var issue string
		if pull.issue != nil {
			issue = *pull.issue
		}
		if pull.number != prs[i].Number || issue != prs[i].Issue || pull.private != prs[i].Private {
			return false
		}
	}
	return true
}

// publishRepo stores the decisions of repo's stable heads, hands the publisher each head whose
// run differs from the one it posted last, and then logs each planned head's run that the journal
// holds as posted and the writer has not logged (logPosted).
func (w *Writer) publishRepo(ctx context.Context, lease *pgxpool.Conn, repo string, plans map[openHead]*headPlan, byIssue map[string]*issueWork) error {
	var planned, posts []headPost
	var served []*headPlan
	for _, key := range sortedHeads(plans, repo) {
		plan := plans[key]
		if !plan.stable {
			for _, issue := range plan.issues {
				byIssue[issue].failed = true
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
		pulls, err := openPullsAt(ctx, lease, repo, plan.head)
		if err != nil {
			return err
		}
		deciding := decidingPulls(pulls)
		if !sameDeciders(deciding, plan.prs) {
			for _, issue := range plan.issues {
				byIssue[issue].failed = true
			}
			continue
		}
		for i, pull := range deciding {
			plan.prs[i].Private = pull.private
		}
		conclusion, title, summary := CheckRunText(w.Origin, plan.prs)
		post := mergewindow.HeadPost{Head: plan.head, Conclusion: conclusion, Title: title, Summary: summary, Revision: revision,
			Current: current(repo, plan.head, plan.prs, plan.marks)}
		unchanged, err := w.posted(ctx, lease, repo, post)
		if err != nil {
			return err
		}
		head := headPost{HeadPost: post, PRs: pullRevisions(plan.prs)}
		planned = append(planned, head)
		if !unchanged {
			posts = append(posts, head)
			served = append(served, plan)
		}
	}
	out, err := w.publish(ctx, lease, repo, posts)
	if err != nil || !out.Complete || !out.RetryAt.IsZero() {
		if err != nil {
			w.log().Warn("dispatch: verification: publish", "repository", repo, "error", err)
		}
		for _, plan := range served {
			for _, issue := range plan.issues {
				work := byIssue[issue]
				work.failed = true
				if out.RetryAt.After(work.retryAt) {
					work.retryAt = out.RetryAt
				}
			}
		}
	}
	if out.Superseded > 0 {
		for _, plan := range served {
			for _, issue := range plan.issues {
				byIssue[issue].again = true
			}
		}
	}
	for _, head := range w.logPosted(ctx, lease, repo, planned) {
		for _, issue := range plans[openHead{repo: repo, head: head}].issues {
			byIssue[issue].failed = true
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

// settleMarks settles each mark a round read, where its row still holds the identity and the
// generation the round read: an input write during the round moved the generation, or replaced the
// row, and that mark stays owed as the write left it. One statement settles each outcome, so a pass
// cut short between them leaves the rest owed.
//
// A mark whose success the publisher found superseded stays due, with no failure: its issue is
// decided again. A mark whose head failed waits until the later of the publisher's retry time and
// 2^failures seconds (at most five minutes), with one failure more. A mark served in full is
// deleted.
func (w *Writer) settleMarks(ctx context.Context, q *pgxpool.Conn, works []*issueWork) error {
	now := w.now()
	var doneIDs, doneGens, waitIDs, waitGens, againIDs, againGens []int64
	var waitDue []time.Time
	for _, work := range works {
		switch {
		case work.again:
			againIDs, againGens = append(againIDs, work.id), append(againGens, work.gen)
		case work.failed:
			due := now.Add(backoff(work.failures))
			if work.retryAt.After(due) {
				due = work.retryAt
			}
			waitIDs, waitGens, waitDue = append(waitIDs, work.id), append(waitGens, work.gen), append(waitDue, due)
		default:
			doneIDs, doneGens = append(doneIDs, work.id), append(doneGens, work.gen)
		}
	}
	if len(againIDs) > 0 {
		if _, err := q.Exec(ctx, `
			with locked as (
				select o.id, o.gen from verification_owed o
				join unnest($1::bigint[], $2::bigint[]) v (id, gen) using (id, gen)
				order by o.issue_key collate "C" for update of o)
			update verification_owed o set failures = 0
			from locked l where (o.id, o.gen) = (l.id, l.gen)`, againIDs, againGens); err != nil {
			return fmt.Errorf("keep the superseded marks due: %w", err)
		}
	}
	if len(waitIDs) > 0 {
		if _, err := q.Exec(ctx, `
			with locked as (
				select o.id, o.gen, v.due from verification_owed o
				join unnest($1::bigint[], $2::bigint[], $3::timestamptz[]) v (id, gen, due) using (id, gen)
				order by o.issue_key collate "C" for update of o)
			update verification_owed o set due_at = l.due, failures = o.failures + 1
			from locked l where (o.id, o.gen) = (l.id, l.gen)`, waitIDs, waitGens, waitDue); err != nil {
			return fmt.Errorf("keep the failed marks: %w", err)
		}
	}
	if len(doneIDs) > 0 {
		if _, err := q.Exec(ctx, `
			with locked as (
				select o.id, o.gen from verification_owed o
				join unnest($1::bigint[], $2::bigint[]) v (id, gen) using (id, gen)
				order by o.issue_key collate "C" for update of o)
			delete from verification_owed o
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
