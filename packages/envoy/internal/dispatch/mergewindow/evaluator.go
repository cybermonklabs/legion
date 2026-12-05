package mergewindow

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/buildversion"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	// PassInterval is the longest the evaluator goes without a pass: the 15-minute rule
	// (GitHubReadBound) turns a repository unread with no event to wake it.
	PassInterval = 5 * time.Minute
	// The merge window's check-write attempts share these rolling installation bounds.
	PostsPerMinute = 60
	PostsPerHour   = 400
	// questionsPerRequest is the most questions one request to the worker carries, its own bound.
	questionsPerRequest = 64
	// requestsAtOnce is the most requests to the worker one repository's pass has open at once.
	requestsAtOnce = 4
	// askTimeout bounds every question of one repository's pass, the worker's cold start included.
	askTimeout = 5 * time.Minute
	// verdictRowLife is how long a posted verdict of a head the window no longer judges is kept.
	verdictRowLife = 7 * 24 * time.Hour
	// verdictRules names the rules a pass judges and posts by: Evaluate, Ready, CompareRank,
	// BuildSnapshot and the check run's copy. Raise it on any change to them. A stamped build is a
	// new identity at each release on its own (Evaluator.Build); an unstamped one, a test's or a
	// build from a changed checkout, has only this and conflicts.MethodVersion to tell it apart.
	verdictRules = 2
)

// connectionBuild is this binary's build, read once: the commit the image build stamps.
var connectionBuild = sync.OnceValue(buildversion.ConnectionBuild)

// Evaluator is the merge window's evaluator: each pass loads each repository's snapshot (Load,
// delivery.LoadWindowSnapshot in the server), asks the conflict worker the questions the
// verdicts need, and posts the merge-window check run to each head whose verdict changed.
type Evaluator struct {
	Pool   *store.Pool
	Load   func(ctx context.Context, repo string, now time.Time) (Snapshot, error)
	GitHub *githubapp.Client
	Worker *conflicts.Client
	Repos  []string
	Log    *slog.Logger
	// Clock is the evaluator's time: clock.Real when nil. A test sets a clocktest.Fake.
	Clock clock.Clock
	// Build names the build whose rules judge, which each pass's completed input is of
	// (fingerprintOf): buildversion.ConnectionBuild, the stamped commit, when empty, so a release
	// judges every repository again once. A test sets it to stand for another release.
	Build string

	mu               sync.Mutex
	fetchTokens      map[string]repositoryToken
	checkTokens      map[string]repositoryToken
	permissionLogged map[string]bool
	work             map[string]*workerMemo
}

func (e *Evaluator) clock() clock.Clock {
	if e.Clock == nil {
		return clock.Real()
	}
	return e.Clock
}

func (e *Evaluator) log() *slog.Logger {
	if e.Log == nil {
		return slog.Default()
	}
	return e.Log
}

// Run runs e under the lease merge-window: at start, on each wake, and PassInterval after a pass
// at most, with two seconds at least between passes, however many wakes come.
func Run(ctx context.Context, e *Evaluator, leases duty.Leases, wakes ...<-chan struct{}) {
	wake := make(chan struct{}, 1)
	for _, w := range wakes {
		go func() {
			for {
				select {
				case <-ctx.Done():
					return
				case _, ok := <-w:
					if !ok {
						return
					}
					select {
					case wake <- struct{}{}:
					default:
					}
				}
			}
		}()
	}
	gate := &publicationLease{Leases: leases}
	duty.RunWoken(ctx, duty.WokenLoop{Lease: "merge-window", Leases: gate, Logger: e.Log, Wake: wake, MinGap: 2 * time.Second, Retry: 2 * time.Second, Clock: e.Clock,
		Pass: func(ctx context.Context) time.Time { return e.pass(ctx, gate.conn) }})
}

// Pass judges and posts every repository once, and answers when the next pass is due: PassInterval
// from now, or sooner, when the bound of PostsPerMinute left a verdict to post.
func (e *Evaluator) Pass(ctx context.Context) time.Time {
	next := e.clock().Now().Add(2 * time.Second)
	// The journal uses the exact session holding this gate. Losing the advisory-lock
	// session cannot turn a later pooled connection into authority to finish this pass.
	gate := &publicationLease{Leases: e.Pool}
	duty.Exclusive(ctx, e.log(), gate, "merge-window", time.Time{}, 0, func(ctx context.Context) { next = e.pass(ctx, gate.conn) })
	return next
}

// pass judges every repository once and then posts its verdicts, with every call to GitHub counted
// under the window's caller (GitHubCaller). The repositories of one installation share its post
// bounds (reservePost), so each installation's posts wait until every repository is judged and go
// in one order (post), and a bound, limit or error of one installation never stops another's
// posts. Installations post in the order of their first repository in Repos.
func (e *Evaluator) pass(ctx context.Context, lease *pgxpool.Conn) time.Time {
	ctx = githubrate.WithCaller(ctx, GitHubCaller)
	now := e.clock().Now()
	next := now.Add(PassInterval)
	reads := publicationReadBudget{remaining: publicationReadsPerPass}
	repos := make([]*repositoryPass, len(e.Repos))
	var installations []string
	byInstallation := map[string][]*repositoryPass{}
	for k, repo := range e.Repos {
		r := e.repository(ctx, lease, repo, e.clock().Now(), &reads)
		repos[k] = r
		if !r.planned {
			continue
		}
		installation := e.GitHub.TokenScope(r.token)
		if _, seen := byInstallation[installation]; !seen {
			installations = append(installations, installation)
		}
		byInstallation[installation] = append(byInstallation[installation], r)
	}
	for _, installation := range installations {
		e.post(lease, installation, byInstallation[installation])
	}
	for _, r := range repos {
		if due := e.finish(lease, r); !due.IsZero() && due.Before(next) {
			next = due
		}
	}
	return next
}

// watched is when the window began reading repo, as every evaluator replica reads it: its
// merge_window_passes row's watched_at, which the first pass of any replica creates with that
// pass's now and no later write moves (migration 20261205120502). A repository never read whole
// gives way GitHubReadBound after it (GiveWayUnreadSince), and its title names this stored time,
// never a replica's own clock, so every replica posts the same verdict.
func (e *Evaluator) watched(ctx context.Context, lease *pgxpool.Conn, repo string, now time.Time) (time.Time, error) {
	// Two statements, not one: a replica whose insert waited on another's sees that row only in a
	// statement that starts after it committed.
	if _, err := lease.Exec(ctx, `insert into merge_window_passes (repo, watched_at) values ($1, $2) on conflict (repo) do nothing`, repo, now); err != nil {
		return time.Time{}, err
	}
	var at time.Time
	err := lease.QueryRow(ctx, `select watched_at from merge_window_passes where repo = $1`, repo).Scan(&at)
	return at, err
}

// passCost is what one repository's pass did, for its log line.
type passCost struct {
	heads, questions, answered, failed, carries, carryFailed int
	created, patched, deferred, refused                      int

	// kept counts the heads a queue stay kept their published run at, withheld those it left
	// with no run because none was published there.
	kept, withheld int

	requests githubapp.RequestCounter
}

// repositoryPass is one repository's part of a pass: what repository judged and planned, what post
// made of the plan, and what finish settles.
type repositoryPass struct {
	repo, owner, name, token string
	log                      *slog.Logger
	now                      time.Time
	// ctx is the pass's context with cost's request observer, which every GitHub call of the
	// repository runs on, its posts included.
	ctx  context.Context
	cost passCost
	// unread is the snapshot's Unread, for the pass line.
	unread string
	// journaled is whether the pass wrote the pending input (fingerprint, failures) that finish
	// settles, and logged whether finish writes the pass line.
	journaled, logged bool
	fingerprint       string
	failures          int
	// judged is whether every carry and question was answered, and planned whether plan holds
	// the posts that bring heads, the judged heads, to their verdicts.
	judged, planned bool
	heads           []string
	plan            []plannedPost
	// left is how many posts of plan were not attempted, stopped whether the posting ended before
	// the repository pruned, and all whether GitHub took every post made, each was recorded, and
	// every publication was observed. due is when the repository is due again, or the zero time.
	left    int
	stopped bool
	all     bool
	due     time.Time
}

// repository judges repo at now and plans its posts, which post makes once every repository of the
// pass is judged. The pending input is written before the first call to GitHub.
func (e *Evaluator) repository(ctx context.Context, lease *pgxpool.Conn, repo string, now time.Time, reads *publicationReadBudget) *repositoryPass {
	r := &repositoryPass{repo: repo, now: now, log: e.log().With("repository", repo)}
	log := r.log
	s, err := e.Load(ctx, repo, now)
	if err != nil {
		log.Error("dispatch: merge window: read the window", "error", err)
		return r
	}
	watched, err := e.watched(ctx, lease, repo, now)
	if err != nil {
		log.Error("dispatch: merge window: read when the window began reading the repository", "error", err)
		r.due = now.Add(time.Minute)
		return r
	}
	s = GiveWayUnreadSince(s, watched, now)
	build := e.Build
	if build == "" {
		build = connectionBuild()
	}
	fingerprint := fingerprintOf(build, s)
	heads := slices.Clone(s.MergeGroups)
	for _, p := range s.PullRequests {
		heads = append(heads, p.Head)
	}
	state, err := e.readPass(ctx, lease, repo, heads, now)
	if err != nil {
		log.Error("dispatch: merge window: read the completed input", "error", err)
		r.due = now.Add(time.Minute)
		return r
	}
	if fingerprint != "" && state.completed == fingerprint && !state.observe {
		return r
	}
	if state.pending == fingerprint && now.Before(state.retryAt) {
		r.due = state.retryAt
		return r
	}
	// Committed before the first possible write to GitHub, not after it. A failed pass
	// can never leave the old completed input authorizing a later skip.
	if _, err := lease.Exec(ctx, `insert into merge_window_passes (repo, pending) values ($1,$2)
		on conflict (repo) do update set completed = '', pending = excluded.pending, retry_at = null,
		failures = case when merge_window_passes.pending = excluded.pending then merge_window_passes.failures else 0 end`, repo, fingerprint); err != nil {
		log.Error("dispatch: merge window: invalidate the completed input", "error", err)
		r.due = now.Add(time.Minute)
		return r
	}
	if state.pending != fingerprint {
		state.failures = 0
	}
	r.journaled, r.fingerprint, r.failures = true, fingerprint, state.failures
	owner, name, ok := strings.Cut(repo, "/")
	if !ok {
		log.Error("dispatch: merge window: the repository is not owner/name")
		return r
	}
	r.owner, r.name = owner, name
	// Before the pass's first request. Every GitHub call of the repository runs on this context
	// or one derived from it: the two token mints, the check-run writes, and, through
	// observePublications' own read context, the App identity read and the check-run reads.
	ctx = r.cost.requests.Observe(ctx, repo)
	r.ctx = ctx
	// The pass line is written from here on, so a pass whose check-token mint fails still logs
	// the requests the mint made. Its other counts are zero.
	r.logged, r.unread = true, s.Unread
	token, err := e.repoToken(ctx, owner, name, repo, &e.checkTokens, e.GitHub.RepositoryChecksToken)
	if err != nil {
		if errors.Is(err, githubapp.ErrNoChecksWrite) {
			e.mu.Lock()
			if e.permissionLogged == nil {
				e.permissionLogged = map[string]bool{}
			}
			seen := e.permissionLogged[repo]
			e.permissionLogged[repo] = true
			e.mu.Unlock()
			if !seen {
				log.Error("dispatch: merge window: the App cannot write check runs; Checks write is required", "permission", "checks")
			}
			r.due = now.Add(time.Minute)
			return r
		}
		log.Error("dispatch: merge window: mint the repository's check token", "error", err)
		return r
	}
	r.token = token
	e.mu.Lock()
	delete(e.permissionLogged, repo)
	e.mu.Unlock()
	workerCtx, cancel := e.clock().WithTimeout(ctx, askTimeout)
	defer cancel()
	// With no base read (s.BaseSHA, before the reconcile's first complete read) the worker, which
	// refuses a request with no base, is asked nothing, so no token is minted for it.
	fetch := ""
	if e.Worker != nil && len(s.PullRequests) > 0 && s.BaseSHA != "" {
		fetch, err = e.repoToken(workerCtx, owner, name, repo, &e.fetchTokens, e.GitHub.RepositoryContentsToken)
		if err != nil {
			log.Warn("dispatch: merge window: mint the worker's contents-read token", "error", err)
		}
	}
	carried := e.carry(workerCtx, repo, fetch, &s, &r.cost)
	w := newWindow(s)
	answers, asked := e.ask(workerCtx, repo, fetch, w, &r.cost)
	cancel()
	verdicts := w.evaluate(answers)
	r.cost.heads = len(verdicts)
	r.judged = carried && asked
	rows, err := e.readVerdicts(ctx, lease, repo)
	if err != nil {
		log.Error("dispatch: merge window: read the posted verdicts", "error", err)
		return r
	}
	r.heads = make([]string, len(verdicts))
	for k, v := range verdicts {
		r.heads[k] = v.Head
	}
	unread, observed := e.observePublications(ctx, lease, repo, owner, name, token, r.heads, rows, now, reads)
	r.plan, r.cost.kept, r.cost.withheld = planPosts(verdicts, rows, unread, queueStays(s))
	r.planned, r.left, r.all = true, len(r.plan), observed
	return r
}

// finish writes r's pass line and settles its pending input (finishPass): complete when every
// carry and question was answered, and every post was made and every publication observed. It
// answers when r is due again, or the zero time.
func (e *Evaluator) finish(lease *pgxpool.Conn, r *repositoryPass) time.Time {
	if r.logged {
		cost := &r.cost
		r.log.Info("dispatch: merge window pass", "heads", cost.heads, "questions", cost.questions, "answered", cost.answered,
			"unanswered", cost.failed, "carries", cost.carries, "carries_unanswered", cost.carryFailed, "created", cost.created,
			"patched", cost.patched, "deferred", cost.deferred, "refused", cost.refused, "queue_stays_kept", cost.kept,
			"queue_stays_withheld", cost.withheld, "github_unread", r.unread, "requests", cost.requests.Counts())
	}
	if !r.journaled {
		return r.due
	}
	return e.finishPass(lease, r.repo, r.fingerprint, r.judged && r.planned && !r.stopped && r.all, r.due, r.failures)
}

// fingerprintOf is the hex SHA-256 of s and of what judges it: build, the rules it judges by
// (verdictRules) and the conflict method it asks for (conflicts.MethodVersion). Two passes of one
// snapshot judge alike only at one build, so another release judges a completed input again.
func fingerprintOf(build string, s Snapshot) string {
	encoded, err := json.Marshal(struct {
		Build         string
		Rules, Method int
		Snapshot      Snapshot
	}{build, verdictRules, conflicts.MethodVersion, s})
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(encoded)
	return hex.EncodeToString(sum[:])
}

// queueStays is, by head, the numbers of the pull requests at it whose queue place is a stay that
// was not read again (PullRequest.QueueStay), in number order.
func queueStays(s Snapshot) map[string][]int {
	stays := map[string][]int{}
	for _, p := range s.PullRequests {
		if p.QueueStay {
			stays[p.Head] = append(stays[p.Head], p.Number)
		}
	}
	for _, numbers := range stays {
		slices.Sort(numbers)
	}
	return stays
}

func needsCarry(p PullRequest) bool {
	return !queuedAndRead(p) && !slices.ContainsFunc(p.Approvals, func(a Approval) bool { return a.Commit == p.Head })
}

// carry fills CarriedFrom with the worker's answers about forward merges of the base alone.
// A refused query is an unread approval carry, not unread reviews. With no base read the worker
// is asked nothing, since it refuses a request with no base: every carry is unread, as a refused
// one is, and the carry is complete, since no retry can answer it before the base is read and the
// pass's input changes.
func (e *Evaluator) carry(ctx context.Context, repo, token string, s *Snapshot, cost *passCost) bool {
	var pairs []conflicts.ForwardMergePair
	for _, p := range s.PullRequests {
		if !needsCarry(p) {
			continue
		}
		for _, a := range p.Approvals {
			pair := conflicts.ForwardMergePair{From: a.Commit, To: p.Head}
			if !slices.Contains(pairs, pair) {
				pairs = append(pairs, pair)
			}
		}
	}
	memo := e.memo(repo, s.BaseSHA)
	carried := make(map[conflicts.ForwardMergePair]bool, len(pairs))
	var pending []conflicts.ForwardMergePair
	for _, pair := range pairs {
		if value, ok := memo.carries[pair]; ok {
			carried[pair] = value
		} else {
			pending = append(pending, pair)
		}
	}
	cost.carries = len(pending)
	if e.Worker != nil && token != "" && s.BaseSHA != "" && len(pending) > 0 {
		response, err := e.Worker.ForwardMerges(ctx, conflicts.ForwardMergeRequest{Repo: repo, FetchToken: token, Base: s.BaseSHA, Pairs: pending})
		if err != nil {
			e.log().Warn("dispatch: merge window: ask the conflict worker about forward merges", "repository", repo, "error", err)
		}
		for k, a := range response.Answers {
			if k < len(pending) && a.Pair == pending[k] && a.Error == "" {
				carried[a.Pair] = a.ForwardMergeOnly
			}
		}
	}
	memo.carries = carried
	for i := range s.PullRequests {
		p := &s.PullRequests[i]
		if !needsCarry(*p) {
			continue
		}
		standing, unanswered := false, false
		for _, a := range p.Approvals {
			pair := conflicts.ForwardMergePair{From: a.Commit, To: p.Head}
			value, answered := carried[pair]
			if answered {
				if p.CarriedFrom == nil {
					p.CarriedFrom = map[string]bool{}
				}
				p.CarriedFrom[a.Commit] = value
				standing = standing || value
			} else {
				cost.carryFailed++
				unanswered = true
			}
		}
		// An approval that carries to the head decides readiness whatever the unanswered
		// carries would have said.
		if unanswered && !standing && !slices.Contains(p.Unread, UnreadCarry) {
			p.Unread = append(slices.Clone(p.Unread), UnreadCarry)
		}
	}
	return cost.carryFailed == 0 || s.BaseSHA == ""
}

// ask asks the worker every question the verdicts of s need, 64 to a request and four requests
// at once, within askTimeout, and answers the answers it got and whether it got every one. A
// repository whose GitHub facts are unread asks nothing: every subject is Not judged, or gives
// way (GivesWay) past GitHubReadBound, whatever an answer says. An answer of another method than
// conflicts.MethodVersion, a worker of another release's, is no answer: it is neither used nor
// kept, and the pass is not complete.
func (e *Evaluator) ask(ctx context.Context, repo, token string, w *window, cost *passCost) (Answers, bool) {
	answers := Answers{}
	s := w.s
	if s.Unread != "" {
		return answers, true
	}
	all := w.needed()
	if len(all) == 0 {
		return answers, true
	}
	memo := e.memo(repo, s.BaseSHA)
	var needed []conflicts.Question
	for _, q := range all {
		key := ConflictKey{Base: s.BaseSHA, Below: q.Below, Head: q.Head, Protected: q.Protected}
		if a, ok := memo.answers[key]; ok {
			answers[key] = a
		} else {
			needed = append(needed, q)
		}
	}
	cost.questions = len(needed)
	var mu sync.Mutex
	var wg sync.WaitGroup
	slots := make(chan struct{}, requestsAtOnce)
	for batch := range slices.Chunk(needed, questionsPerRequest) {
		if e.Worker == nil || token == "" || ctx.Err() != nil {
			break
		}
		select {
		case slots <- struct{}{}:
		case <-ctx.Done():
		}
		if ctx.Err() != nil {
			break
		}
		wg.Go(func() {
			defer func() { <-slots }()
			response, err := e.Worker.Conflicts(ctx, conflicts.Request{Repo: repo, FetchToken: token, Base: s.BaseSHA, Questions: batch})
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				e.log().Warn("dispatch: merge window: ask the conflict worker", "repository", repo, "questions", len(batch), "error", err)
				return
			}
			method, other := 0, 0
			for k, a := range response.Answers {
				if k >= len(batch) || a.Question != batch[k] {
					continue
				}
				if a.Method != conflicts.MethodVersion {
					method, other = a.Method, other+1
					continue
				}
				answers[ConflictKey{Base: s.BaseSHA, Below: a.Question.Below, Head: a.Question.Head, Protected: a.Question.Protected}] = a
			}
			if other > 0 {
				e.log().Warn("dispatch: merge window: the conflict worker answered by another method", "repository", repo,
					"answers", other, "worker_method", method, "method", conflicts.MethodVersion)
			}
		})
	}
	wg.Wait()
	memo.answers = Answers{}
	cost.failed = len(all)
	for key, a := range answers {
		if answered(a) || staleStack(a) {
			memo.answers[key] = a
			cost.answered++
			cost.failed--
		}
	}
	return answers, cost.failed == 0
}

// verdictRow is a head's row of merge_window_verdicts.
type verdictRow struct {
	id                         int64
	conclusion, title, summary string
	confirmed                  bool
}

// plannedPost is one post of planPosts' plan: the verdict to post at its head, its summary's
// SHA-256, whether it creates a run or patches the summary of the posted run, and the head's
// posted row.
type plannedPost struct {
	verdict HeadVerdict
	summary string
	create  bool
	row     verdictRow
}

// planPosts is one repository's plan for post, which reads nothing and writes nothing: it compares
// each head's verdict with the verdict posted there (posted), and answers the posts that bring
// GitHub's run up to it, in the order post makes them, and how many heads a queue stay kept their
// published run at and withheld one from.
//
// A head whose conclusion or title differs from its posted verdict, or whose posted run is not
// confirmed, gets a new run, and one whose summary alone differs has its run's summary patched.
// A head whose publication could not be observed (unread) gets no new success: a new create
// intent already made its posted run unconfirmed durably, and a failed observation permits its
// first conservative correction, a failure, but is no new evidence requiring the same confirmed
// failure again. A head with a queue stay (stays) gets no new run of either conclusion: GitHub may
// still hold the pull request in its queue, which its check admitted, and its queue place is
// unread, so no new success can be made of it either. The run published there keeps its
// conclusion and title, and only its summary is patched to say why; a head with no run published
// keeps none.
//
// The order is a failure before a success, since a failure holds a merge, and a new run before a
// patch, which changes only words; then a merge group's commit before every pull request's head,
// since its entries are already in the queue, its verdict holds the queue, and its check has no
// delivery rank of its own; then the higher delivery rank first (HeadVerdict.Rank, postOrder);
// then the head, so every pass orders alike. The order holds across the repositories of one
// installation, which share its bounds (PostsPerMinute, PostsPerHour), with the repository before
// the head (installationOrder), so when more verdicts change than those bounds let out, a burst
// delays lower-ranked work only, whichever repository it is of.
func planPosts(verdicts []HeadVerdict, posted map[string]verdictRow, unread map[string]bool, stays map[string][]int) (plan []plannedPost, kept, withheld int) {
	for _, v := range verdicts {
		row, ok := posted[v.Head]
		if numbers := stays[v.Head]; len(numbers) > 0 {
			if !ok {
				withheld++
				continue
			}
			kept++
			stay := HeadVerdict{Head: v.Head, Conclusion: row.conclusion, Title: row.title, Summary: queueStaySummary(v, numbers), Rank: v.Rank}
			if sum := summarySHA(stay.Summary); sum != row.summary {
				plan = append(plan, plannedPost{verdict: stay, summary: sum, row: row})
			}
			continue
		}
		if unread[v.Head] && v.Conclusion != "failure" {
			continue
		}
		sum := summarySHA(v.Summary)
		switch {
		case !ok || !row.confirmed || row.conclusion != v.Conclusion || row.title != v.Title:
			plan = append(plan, plannedPost{verdict: v, summary: sum, create: true, row: row})
		case row.summary != sum:
			plan = append(plan, plannedPost{verdict: v, summary: sum, row: row})
		}
	}
	slices.SortFunc(plan, func(a, b plannedPost) int {
		return cmp.Or(comparePosts(a, b), strings.Compare(a.verdict.Head, b.verdict.Head))
	})
	return plan, kept, withheld
}

// comparePosts is planPosts' order of two posts short of its tie-breaks: a failure before a
// success and a new run before a patch, then a merge group's commit first, then the higher
// delivery rank (postOrder).
func comparePosts(a, b plannedPost) int {
	urgency := func(p plannedPost) int {
		weight := 0
		if p.verdict.Conclusion != "failure" {
			weight += 2
		}
		if !p.create {
			weight++
		}
		return weight
	}
	mergeGroup := func(p plannedPost) bool {
		return len(p.verdict.PullRequests) == 1 && p.verdict.PullRequests[0].Kind == MergeGroup
	}
	if order := cmp.Compare(urgency(a), urgency(b)); order != 0 {
		return order
	}
	if groupA, groupB := mergeGroup(a), mergeGroup(b); groupA != groupB {
		if groupA {
			return -1
		}
		return 1
	}
	return postOrder(a.verdict.Rank, b.verdict.Rank)
}

// repositoryPost is one post of installationOrder: the post and the repository whose plan holds it.
type repositoryPost struct {
	repository *repositoryPass
	post       plannedPost
}

// installationOrder is the order post makes the plans of repos in, the repositories of one
// installation, which share its bounds: planPosts' order across every post of them, with the
// repository's name before the head, so every pass orders alike. It reads each repository's name
// and plan, nothing else, and writes nothing.
func installationOrder(repos []*repositoryPass) []repositoryPost {
	total := 0
	for _, r := range repos {
		total += len(r.plan)
	}
	order := make([]repositoryPost, 0, total)
	for _, r := range repos {
		for _, p := range r.plan {
			order = append(order, repositoryPost{repository: r, post: p})
		}
	}
	slices.SortFunc(order, func(a, b repositoryPost) int {
		return cmp.Or(comparePosts(a.post, b.post), strings.Compare(a.repository.repo, b.repository.repo),
			strings.Compare(a.post.verdict.Head, b.post.verdict.Head))
	})
	return order
}

// post makes the plans of repos, the repositories of the pass on installation, within
// PostsPerMinute and PostsPerHour, which they share (reservePost): it creates a check run or
// patches its summary for each post, in one order across them (installationOrder), with the
// post's own repository's token, and journals each. A replacement is unconfirmed durably before
// HTTP, without losing the old run's identity; only a successful response and journal commit
// confirm its replacement. A patch GitHub answers 404 or 410 for forgets the run, so the head
// then has none, and a queue stay makes no new one in its place.
//
// A bound with no room, a failed reservation or intent journal, or a GitHub rate limit ends the
// installation's posting: each repository with a post left waits for room in the bound, for the
// limit's wait, or after a failure for the pass backoff (finishPass). A token GitHub refuses (401)
// ends its own repository's posting alone. Every repository whose posting did not end early then
// prunes what its closed heads left.
func (e *Evaluator) post(lease *pgxpool.Conn, installation string, repos []*repositoryPass) {
	// end stops the posting of every repository with a post left, which is due again at due; the
	// posts a bound with no room left count as deferred.
	end := func(due time.Time, deferred bool) {
		for _, r := range repos {
			if r.left > 0 && !r.stopped {
				r.stopped, r.due = true, due
				if deferred {
					r.cost.deferred = r.left
				}
			}
		}
	}
	for _, p := range installationOrder(repos) {
		r, c := p.repository, p.post
		if r.stopped {
			continue
		}
		ctx, log := r.ctx, r.log
		reservation, due, err := e.reservePost(ctx, installation, e.clock().Now())
		if err != nil {
			log.Error("dispatch: merge window: reserve a check-write attempt", "error", err)
			end(time.Time{}, false)
			break
		}
		if reservation == 0 {
			end(due, true)
			break
		}
		if err := beginPublication(ctx, lease, reservation, r.repo, c.verdict.Head, c.create); err != nil {
			// No HTTP call was made. The dead lease cannot write the journal, but this
			// exact unsent reservation may still be returned through the shared pool.
			_, _ = e.Pool.Exec(ctx, `delete from merge_window_post_attempts where id=$1`, reservation)
			log.Error("dispatch: merge window: journal the check-write intent", "error", err)
			end(time.Time{}, false)
			break
		}
		r.left--
		id := c.row.id
		if c.create {
			id, err = e.GitHub.CreateCheckRun(ctx, r.token, r.owner, r.name, githubapp.CheckRunPost{
				Name: CheckRunName, HeadSHA: c.verdict.Head, Conclusion: c.verdict.Conclusion,
				Title: c.verdict.Title, Summary: c.verdict.Summary, ExternalID: c.verdict.Head,
			})
		} else {
			err = e.GitHub.UpdateCheckRunOutput(ctx, r.token, r.owner, r.name, id, c.verdict.Title, c.verdict.Summary)
		}
		at := e.clock().Now()
		limited, isLimited := githubapp.AsRateLimit(err)
		if isLimited && limited.Held {
			if _, releaseErr := e.Pool.Exec(ctx, `delete from merge_window_post_attempts where id = $1`, reservation); releaseErr != nil {
				log.Error("dispatch: merge window: release an unsent attempt", "error", releaseErr)
			}
		}
		var status *githubapp.StatusError
		hasStatus := !isLimited && errors.As(err, &status)
		refused := isLimited || (hasStatus && status.Status < 500)
		if err != nil && refused {
			if restoreErr := refusePublication(ctx, lease, reservation, r.repo, c.verdict.Head, c.create, c.row.confirmed); restoreErr != nil {
				log.Error("dispatch: merge window: record a refused check write", "error", restoreErr)
			}
		}
		if err != nil {
			r.cost.refused++
			r.all = false
			log.Error("dispatch: merge window: post the check run", "head", c.verdict.Head, "create", c.create, "error", err)
			if isLimited {
				r.stopped, r.due = true, at.Add(limited.Wait)
				end(at.Add(limited.Wait), false)
				break
			}
			if hasStatus {
				if status.Status == 401 {
					// This attempt reached GitHub and stays charged. Leave the rest of the
					// repository's batch for a new token after the pass backoff.
					e.mu.Lock()
					if e.checkTokens[r.repo].value == r.token {
						delete(e.checkTokens, r.repo)
					}
					e.mu.Unlock()
					r.stopped = true
					continue
				}
				if !c.create && (status.Status == 404 || status.Status == 410) {
					// Only an answer establishing that the target is gone permits a new run.
					if _, err := lease.Exec(ctx, `delete from merge_window_verdicts where repo = $1 and head_sha = $2`, r.repo, c.verdict.Head); err != nil {
						log.Error("dispatch: merge window: forget a run GitHub refused to patch", "head", c.verdict.Head, "error", err)
					}
				}
			}
			continue
		}
		if err := confirmPublication(ctx, lease, reservation, r.repo, c.verdict, id, c.summary, at, c.create || c.row.confirmed); err != nil {
			// This may be a response from a session whose gate a successor now owns.
			// Record only this attempt's receipt, never its old verdict or completion.
			e.publicationReceipt(reservation, id)
			r.all = false
			log.Error("dispatch: merge window: record the posted check run", "head", c.verdict.Head, "error", err)
			continue
		}
		if c.create {
			r.cost.created++
		} else {
			r.cost.patched++
		}
	}
	for _, r := range repos {
		if r.stopped {
			continue
		}
		if _, err := lease.Exec(r.ctx, `delete from merge_window_verdicts where repo = $1 and not (head_sha = any($2::text[])) and posted_at < $3`,
			r.repo, r.heads, r.now.Add(-verdictRowLife)); err != nil {
			r.log.Error("dispatch: merge window: prune the posted verdicts", "error", err)
		}
		if _, err := lease.Exec(r.ctx, `delete from merge_window_post_attempts a where a.repo=$1 and a.unresolved
			and not (a.head_sha=any($2::text[])) and a.attempted_at<$3
			and not exists (select 1 from merge_window_verdicts v where v.repo=a.repo and v.head_sha=a.head_sha)`,
			r.repo, r.heads, r.now.Add(-verdictRowLife)); err != nil {
			r.log.Error("dispatch: merge window: prune closed-head publication intents", "error", err)
		}
	}
}

// summarySHA is the hex SHA-256 of a summary, as merge_window_verdicts keeps it.
func summarySHA(summary string) string {
	sum := sha256.Sum256([]byte(summary))
	return hex.EncodeToString(sum[:])
}

// readVerdicts is every posted verdict of repo, by head.
// A known later CREATE receipt exposes new uncertainty without letting its stale writer
// mutate this row. IDs only flag that uncertainty; they do not choose the hosted gate's run.
func (e *Evaluator) readVerdicts(ctx context.Context, lease *pgxpool.Conn, repo string) (map[string]verdictRow, error) {
	rows, err := lease.Query(ctx, `select v.head_sha, v.check_run_id, v.conclusion, v.title, v.summary_sha256,
		v.confirmed and not exists (select 1 from merge_window_post_attempts a
			where a.repo=v.repo and a.head_sha=v.head_sha and a.unresolved and a.creates_run
				and a.received_run_id>v.check_run_id)
		from merge_window_verdicts v where v.repo=$1`, repo)
	if err != nil {
		return nil, err
	}
	byHead := map[string]verdictRow{}
	var head string
	var row verdictRow
	_, err = pgx.ForEachRow(rows, []any{&head, &row.id, &row.conclusion, &row.title, &row.summary, &row.confirmed}, func() error {
		byHead[head] = row
		return nil
	})
	return byHead, err
}
