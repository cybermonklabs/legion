package mergewindow

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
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
	// PassInterval is the longest the evaluator goes without a pass. A repository turns unread at
	// GitHubReadBound with no event to wake the evaluator, so a pass is also due at the moment it
	// gives way (giveWayAt): the window gives way at the bound, not up to PassInterval after it.
	PassInterval = 5 * time.Minute
	// The merge window's check-write attempts share these rolling installation bounds.
	PostsPerMinute = 60
	PostsPerHour   = 400
	// A patch of the numbers of a wait for the queue cap reserves an attempt only while the
	// installation's attempts of the last minute and of the last hour are fewer than these, half of
	// each bound: such patches never spend the other half, which creates and every other patch keep
	// whatever the backlog of waits.
	CapWaitPostsPerMinute = PostsPerMinute / 2
	CapWaitPostsPerHour   = PostsPerHour / 2
	// questionsPerRequest is the most questions one request to the worker carries, its own bound.
	questionsPerRequest = 64
	// requestsAtOnce is the most requests to the worker one repository's pass has open at once.
	requestsAtOnce = 4
	// askTimeout bounds every question of one repository's pass, the worker's cold start included.
	askTimeout = 5 * time.Minute
	// verdictRowLife is how long a posted verdict of a head the window no longer judges is kept.
	verdictRowLife = 7 * 24 * time.Hour
	// verdictRules names the rules a pass judges and posts by: Evaluate, Ready, CompareRank,
	// BuildSnapshot, the queue cap, the merge order's inputs of a snapshot (MergeOrders,
	// MergeCompletions, OrderUnread, Coverage, Peers) and the check run's copy. Raise it on any
	// change to them. A stamped build is a new identity at each release on its own
	// (Evaluator.Build); an unstamped one, a test's or a build from a changed checkout, has only
	// this and conflicts.MethodVersion to tell it apart.
	verdictRules = 4
)

// connectionBuild is this binary's build, read once: the commit the image build stamps.
var connectionBuild = sync.OnceValue(buildversion.ConnectionBuild)

// Evaluator is the merge window's evaluator: each pass loads each repository's snapshot
// (Load, delivery.LoadWindowSnapshot in the server), which that repository's judgement reads, and
// so does the judgement of each repository it lends rank to along a merge order (Snapshot.Peers);
// asks the conflict worker the questions the verdicts need; and posts the merge-window check run to
// each head whose verdict changed. Replanning a repository in its retry backoff reads it again.
type Evaluator struct {
	Pool   *store.Pool
	Load   func(ctx context.Context, repo string, now time.Time) (Snapshot, error)
	GitHub *githubapp.Client
	Worker *conflicts.Client
	Repos  []string
	// QueueCaps is each repository's queue cap, applied to each snapshot Load answers before it is
	// judged (QueueCaps.Apply): the setting's value, so a change of it changes the next pass's
	// verdicts.
	QueueCaps QueueCaps
	Log       *slog.Logger
	// Clock is the evaluator's time: clock.Real when nil. A test sets a clocktest.Fake.
	Clock clock.Clock
	// Build names the build whose rules judge, which each pass's completed input is of
	// (fingerprintOf): buildversion.ConnectionBuild, the stamped commit, when empty, so a release
	// judges every repository again once. A test sets it to stand for another release.
	Build string
	// Receipts, where set, records what a post says of the merge order (OrderPost) in tx, the
	// transaction that records the posted verdict in merge_window_verdicts, so nothing is recorded
	// of a verdict GitHub did not take, and answers what to call once tx commits, nil for nothing.
	// cmd/dispatch sets it to call delivery.RecordMergeOrderPost, whose package imports this one.
	// Its error fails that transaction, as any failure to record the post does. It is not called
	// for the summary patch of a queue stay (planPosts), whose run keeps the verdict it was posted
	// with.
	Receipts func(ctx context.Context, tx pgx.Tx, post OrderPost) (committed func(), err error)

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
// from now, or sooner, at the moment a repository gives way, at a repository's retry time, or when
// the bound of PostsPerMinute left a verdict to post.
func (e *Evaluator) Pass(ctx context.Context) time.Time {
	next := e.clock().Now().Add(2 * time.Second)
	// The journal uses the exact session holding this gate. Losing the advisory-lock
	// session cannot turn a later pooled connection into authority to finish this pass.
	gate := &publicationLease{Leases: e.Pool}
	duty.Exclusive(ctx, e.log(), gate, "merge-window", time.Time{}, 0, func(ctx context.Context) { next = e.pass(ctx, gate.conn) })
	return next
}

// The pass first loads each repository's snapshot once (load) for its own judgement and the
// judgements it lends rank to along the merge order. Replanning a held repository reads it again.
//
// pass judges every repository once and posts its verdicts, with every call to GitHub counted
// under the window's caller (GitHubCaller). The repositories of one installation share its post
// bounds (reservePost), so the pass first mints each repository's check token, whose installation
// groups it (installations), and then takes the installations one at a time, in the order of their
// first repository in Repos: it judges that installation's repositories, posts their verdicts in
// one order across them (post, installationOrder) and settles them (finish). An installation's
// posts wait only for its own repositories, and a bound, limit or error of one installation never
// stops another's posts. A repository whose check token cannot be minted is judged and settled on
// its own, and posts nothing.
//
// While a retry backoff holds back a repository of an installation, whatever its cause, no success
// of another repository of that installation is posted until the held one is planned again: a pass
// that plans any repository of the installation also judges each one it skipped only because it
// waits out its retry time, and plans them together, so the held repository's failures go first. A
// held repository the pass cannot plan so keeps every success of the installation for a later pass
// (post). With no other repository of the installation to plan, a held one waits for its retry
// time.
//
// The next pass is due PassInterval from now, or sooner: at the moment a repository gives way
// (giveWayAt), whether the pass judged it or skipped it, and when a repository is due again.
func (e *Evaluator) pass(ctx context.Context, lease *pgxpool.Conn) time.Time {
	ctx = githubrate.WithCaller(ctx, GitHubCaller)
	now := e.clock().Now()
	next := now.Add(PassInterval)
	build := e.Build
	if build == "" {
		build = connectionBuild()
	}
	loads := e.load(ctx, lease, build, now)
	reads := publicationReadBudget{remaining: publicationReadsPerPass}
	for _, group := range e.installations(ctx) {
		var planned []*repositoryPass
		var held []*member
		var heldWake time.Time
		for _, m := range group.members {
			r, isHeld, wake := e.repository(lease, m, build, loads, &reads, false)
			if isHeld {
				held, heldWake = append(held, m), sooner(heldWake, wake)
				continue
			}
			if r != nil {
				planned = append(planned, r)
			}
			next = sooner(next, wake)
		}
		if len(planned) == 0 {
			for _, m := range held {
				m.logIfCalled()
			}
			next = sooner(next, heldWake)
			continue
		}
		failuresOnly := false
		for _, m := range held {
			r, _, wake := e.repository(lease, m, build, loads, &reads, true)
			next = sooner(next, wake)
			if r == nil {
				failuresOnly = true
				continue
			}
			planned = append(planned, r)
		}
		e.post(lease, group.installation, planned, failuresOnly)
		for _, r := range planned {
			next = sooner(next, e.finish(lease, r))
		}
	}
	return next
}

// loaded is one repository's snapshot as its pass's load read it (Evaluator.load), or the error
// that load answered.
type loaded struct {
	s   Snapshot
	err error
}

// load reads the snapshot of each repository of e.Repos once, at now, each after its keepWriter,
// since Load judges the window's coverage by the writer half keepWriter keeps fresh. The
// repository's own pass and the pass of each repository it lends rank to (peers) read that one
// load, so a pass loads each repository once whatever its merge orders reach. No reader writes
// what the map holds: each takes pull requests of its own before carry writes them.
func (e *Evaluator) load(ctx context.Context, lease *pgxpool.Conn, build string, now time.Time) map[string]loaded {
	loads := make(map[string]loaded, len(e.Repos))
	for _, repo := range e.Repos {
		e.keepWriter(ctx, lease, repo, build, now)
		s, err := e.snapshot(ctx, repo, now)
		loads[repo] = loaded{s, err}
	}
	return loads
}

// sooner is the earlier of a and b, where the zero time is no moment at all.
func sooner(a, b time.Time) time.Time {
	if a.IsZero() || (!b.IsZero() && b.Before(a)) {
		return b
	}
	return a
}

// passCost is what one repository's pass did, for its log line.
type passCost struct {
	heads, questions, answered, failed, carries, carryFailed int
	created, patched, deferred, refused                      int

	// kept counts the heads that kept their published run, for a queue stay or for the cap's keep
	// (HeadVerdict.Kept), withheld those either left with no run because none was published there.
	kept, withheld int

	// againstHeld counts the queue's entries clients put in against a held verdict
	// (QueueEntry.AgainstHeld), and admissions is the admission list the pass judged
	// (admissionLog).
	againstHeld int
	admissions  []string

	requests githubapp.RequestCounter
}

// member is one repository of a pass from its check-token mint on: what the pass knows of it
// before it judges it, and what its pass line reports.
type member struct {
	repo, owner, name string
	// token is the repository's check token, or mintErr why the pass could not mint one.
	token   string
	mintErr error
	log     *slog.Logger
	// ctx is the pass's context with cost's request observer, which every GitHub call of the
	// repository runs on: the two token mints, the check-run writes, and, through
	// observePublications' own read context, the App identity read and the check-run reads.
	ctx  context.Context
	cost passCost
	// unread, queueEntries and queueCap are the loaded snapshot's facts for the pass line.
	unread                 string
	queueEntries, queueCap int
}

// logPass writes m's pass line: what the pass did of the repository, and every GitHub request it
// made for it.
func (m *member) logPass() {
	cost := &m.cost
	m.log.Info("dispatch: merge window pass", "heads", cost.heads, "questions", cost.questions, "answered", cost.answered,
		"unanswered", cost.failed, "carries", cost.carries, "carries_unanswered", cost.carryFailed, "created", cost.created,
		"patched", cost.patched, "deferred", cost.deferred, "refused", cost.refused, "queue_stays_kept", cost.kept,
		"queue_stays_withheld", cost.withheld, "queue_entries", m.queueEntries, "queue_cap", m.queueCap,
		"queue_entries_against_held", cost.againstHeld, "admissions", cost.admissions,
		"github_unread", m.unread, "requests", cost.requests.Counts())
}

// logIfCalled writes the pass line of a repository the pass did not judge only where its
// check-token mint called GitHub, so every request of a pass is in a line and a repository the
// pass skipped whole writes none.
func (m *member) logIfCalled() {
	if len(m.cost.requests.Counts()) > 0 {
		m.logPass()
	}
}

// installationGroup is the repositories of one App installation in a pass, in Repos order, which
// share its post bounds; or one repository whose check token the pass could not mint, with no
// installation.
type installationGroup struct {
	installation string
	members      []*member
}

// installations mints the check token of every repository of Repos and groups the repositories by
// the installation each token names (githubapp.Client.TokenScope), each group in the order of its
// first repository in Repos. A repository whose token the pass could not mint is a group of its
// own.
func (e *Evaluator) installations(ctx context.Context) []installationGroup {
	var groups []installationGroup
	index := map[string]int{}
	for _, repo := range e.Repos {
		m := &member{repo: repo, log: e.log().With("repository", repo)}
		// Before the repository's first request.
		m.ctx = m.cost.requests.Observe(ctx, repo)
		owner, name, ok := strings.Cut(repo, "/")
		if !ok {
			m.mintErr = errors.New("the repository is not owner/name")
			groups = append(groups, installationGroup{members: []*member{m}})
			continue
		}
		m.owner, m.name = owner, name
		m.token, m.mintErr = e.repoToken(m.ctx, owner, name, repo, &e.checkTokens, e.GitHub.RepositoryChecksToken)
		if m.mintErr != nil {
			groups = append(groups, installationGroup{members: []*member{m}})
			continue
		}
		e.mu.Lock()
		delete(e.permissionLogged, repo)
		e.mu.Unlock()
		installation := e.GitHub.TokenScope(m.token)
		k, seen := index[installation]
		if !seen {
			k, index[installation] = len(groups), len(groups)
			groups = append(groups, installationGroup{installation: installation})
		}
		groups[k].members = append(groups[k].members, m)
	}
	return groups
}

// repositoryPass is a repository the pass planned: the plan post makes, what post made of it, and
// what finish settles.
type repositoryPass struct {
	*member
	now time.Time
	// fingerprint is the pending input the pass wrote, and failures its failed passes so far,
	// which finish settles (finishPass).
	fingerprint string
	failures    int
	// heads are the judged heads, which plan brings to their verdicts.
	heads []string
	plan  []plannedPost
	// orders is what the post at each head says of the merge order (window.orderPosts), by head,
	// which post records through Evaluator.Receipts: nil where Receipts is, and none for a head a
	// queue stay keeps, whose patch keeps the verdict its run was posted with.
	orders map[string]OrderPost
	// complete is whether every carry and question was answered and every publication observed,
	// until post finds a post of plan that failed or was not made. due is when the repository is
	// due again, or the zero time.
	complete bool
	due      time.Time
}

// repository judges m's repository and plans its posts, which post makes with the plans of the
// other repositories of its installation. It answers the repository's pass where it planned it,
// and settles every other repository itself: it writes its pass line, and settles the pending input
// it wrote (finishPass). The pending input is committed before the repository's first check-run
// write.
//
// held is whether it skipped the repository only because it waits out its retry time (the same
// pending input, now before retry_at); takeHeld judges such a repository as if that time had come.
// A held repository writes no pass line here, since the caller may yet judge it. wake is the
// earliest moment the repository needs a pass, short of finish's due: the moment it gives way
// (giveWayAt), or sooner, its retry time or the due of the pass it settled.
func (e *Evaluator) repository(lease *pgxpool.Conn, m *member, build string, loads map[string]loaded, reads *publicationReadBudget, takeHeld bool) (r *repositoryPass, held bool, wake time.Time) {
	ctx, log, now := m.ctx, m.log, e.clock().Now()
	load := loads[m.repo]
	// Replanning a held repository keeps the installation's failure-before-success rule: read
	// it again, rather than treating the snapshot that caused the skip as a new plan.
	if takeHeld {
		load.s, load.err = e.snapshot(ctx, m.repo, now)
	}
	if load.err != nil {
		log.Error("dispatch: merge window: read the window", "error", load.err)
		m.logIfCalled()
		return nil, false, time.Time{}
	}
	s := load.s
	s.PullRequests = slices.Clone(s.PullRequests)
	s.Peers = e.peers(log, s, loads)
	var err error
	if s.Published, err = e.published(ctx, lease, m.repo, s); err != nil {
		log.Error("dispatch: merge window: read the runs published at heads whose queue move waits", "error", err)
		m.logIfCalled()
		return nil, false, now.Add(time.Minute)
	}
	heads := slices.Clone(s.MergeGroups)
	for _, pr := range s.PullRequests {
		heads = append(heads, pr.Head)
	}
	state, err := e.readPass(ctx, lease, m.repo, heads, now)
	if err != nil {
		log.Error("dispatch: merge window: read the completed input", "error", err)
		m.logIfCalled()
		return nil, false, now.Add(time.Minute)
	}
	s = GiveWayUnreadSince(s, state.watched, now)
	m.unread, m.queueEntries, m.queueCap = s.Unread, len(s.Queue), s.QueueCap
	m.cost.againstHeld = 0
	for _, entry := range s.Queue {
		if entry.AgainstHeld {
			m.cost.againstHeld++
		}
	}
	wake = giveWayAt(s, state.watched)
	fingerprint := fingerprintOf(build, s)
	if fingerprint != "" && state.completed == fingerprint && !state.observe {
		m.logIfCalled()
		return nil, false, wake
	}
	if !takeHeld && state.pending == fingerprint && now.Before(state.retryAt) {
		return nil, true, sooner(wake, state.retryAt)
	}
	// Committed before the repository's first check-run write, not after it. A failed pass
	// can never leave the old completed input authorizing a later skip. watched_at is set by
	// the insert alone, so the first time stored stays.
	if _, err := lease.Exec(ctx, `insert into merge_window_passes (repo, pending, watched_at) values ($1,$2,$3)
		on conflict (repo) do update set completed = '', pending = excluded.pending, retry_at = null,
		failures = case when merge_window_passes.pending = excluded.pending then merge_window_passes.failures else 0 end`, m.repo, fingerprint, now); err != nil {
		log.Error("dispatch: merge window: invalidate the completed input", "error", err)
		m.logIfCalled()
		return nil, false, sooner(wake, now.Add(time.Minute))
	}
	if state.pending != fingerprint {
		state.failures = 0
	}
	// settle ends a pass of the repository that plans nothing: its pass line, with every count it
	// reached and the requests it made, and its pending input left incomplete, due again at due or
	// after the pass backoff.
	settle := func(due time.Time) (*repositoryPass, bool, time.Time) {
		m.logPass()
		return nil, false, sooner(wake, e.finishPass(lease, m.repo, fingerprint, false, due, state.failures))
	}
	if m.mintErr != nil {
		if errors.Is(m.mintErr, githubapp.ErrNoChecksWrite) {
			e.noChecksWrite(log, m.repo)
			return settle(now.Add(time.Minute))
		}
		log.Error("dispatch: merge window: mint the repository's check token", "error", m.mintErr)
		return settle(time.Time{})
	}
	e.recordWriter(ctx, lease, log, m.repo, build, now, reads)
	workerCtx, cancel := e.clock().WithTimeout(ctx, askTimeout)
	defer cancel()
	// With no base read (s.BaseSHA, before the reconcile's first complete read) the worker, which
	// refuses a request with no base, is asked nothing, so no token is minted for it.
	fetch, err := e.fetchToken(workerCtx, m.repo, &s)
	if err != nil {
		log.Warn("dispatch: merge window: mint the worker's contents-read token", "error", err)
	}
	carried := e.carry(workerCtx, m.repo, fetch, &s, &m.cost)
	for i := range s.Peers {
		carried = e.carryPeer(workerCtx, log, &s.Peers[i], &m.cost) && carried
	}
	w := newWindow(s)
	answers, asked := e.ask(workerCtx, m.repo, fetch, w, &m.cost)
	cancel()
	evaluation := w.evaluate(answers)
	verdicts := evaluation.Heads
	m.cost.heads, m.cost.admissions = len(verdicts), admissionLog(evaluation.Admissions)
	rows, err := e.readVerdicts(ctx, lease, m.repo)
	if err != nil {
		log.Error("dispatch: merge window: read the posted verdicts", "error", err)
		return settle(time.Time{})
	}
	r = &repositoryPass{member: m, now: now, fingerprint: fingerprint, failures: state.failures, heads: make([]string, len(verdicts))}
	for k, v := range verdicts {
		r.heads[k] = v.Head
	}
	unread, observed := e.observePublications(ctx, lease, m.repo, m.owner, m.name, m.token, r.heads, rows, now, reads)
	stays := queueStays(s)
	r.plan, m.cost.kept, m.cost.withheld = planPosts(verdicts, rows, unread, stays)
	if e.Receipts != nil {
		r.orders = w.orderPosts(m.repo, fingerprint, verdicts)
		for head, numbers := range stays {
			if len(numbers) > 0 {
				delete(r.orders, head)
			}
		}
	}
	r.complete = carried && asked && observed
	return r, false, wake
}

// finish writes r's pass line and settles its pending input (finishPass): complete when every
// carry and question was answered, every publication observed and every post of its plan made. It
// answers when r is due again, or the zero time.
func (e *Evaluator) finish(lease *pgxpool.Conn, r *repositoryPass) time.Time {
	r.logPass()
	return e.finishPass(lease, r.repo, r.fingerprint, r.complete, r.due, r.failures)
}

// peerNotRead is the Unread of a peer whose snapshot Load could not read (Evaluator.peers).
const peerNotRead = "Dispatch's facts of the repository not read"

// peers is s's Snapshot.Peers, from the pass's loads: the snapshot of each other repository of
// e.Repos that holds an open pull request of an issue on an order path into s's issues
// (dependents), or of a rank not read, since that pull request may be of one; and, of each
// repository whose load failed, a snapshot of its Repo with Unread peerNotRead, since it may hold
// one. It keeps none where each such issue has an open pull request of s. Each peer it keeps has
// pull requests of its own, since its approval carry (carryPeer) writes them.
func (e *Evaluator) peers(log *slog.Logger, s Snapshot, loads map[string]loaded) []Snapshot {
	lenders := dependents(s)
	own := map[string]bool{}
	for _, p := range s.PullRequests {
		own[p.Rank.IssueKey] = true
	}
	outside := false
	for key := range lenders {
		outside = outside || !own[key]
	}
	if !outside {
		return nil
	}
	var peers []Snapshot
	for _, repo := range e.Repos {
		if strings.EqualFold(repo, s.Repo) {
			continue
		}
		load := loads[repo]
		if load.err != nil {
			log.Warn("dispatch: merge window: read a peer's window", "peer", repo, "error", load.err)
			peers = append(peers, Snapshot{Repo: repo, Unread: peerNotRead})
			continue
		}
		peer := load.s
		if slices.ContainsFunc(peer.PullRequests, func(p PullRequest) bool { return !p.Rank.Known || lenders[p.Rank.IssueKey] }) {
			peer.PullRequests = slices.Clone(peer.PullRequests)
			peers = append(peers, peer)
		}
	}
	return peers
}

// dependents is every issue on an order path into s's issues: each issue from which following
// s.MergeOrders one link or more reaches the issue of a pull request of s.
func dependents(s Snapshot) map[string]bool {
	waiting := map[string][]string{}
	for key, order := range s.MergeOrders {
		for _, predecessor := range order.After {
			waiting[predecessor] = append(waiting[predecessor], key)
		}
	}
	found := map[string]bool{}
	var next []string
	for _, p := range s.PullRequests {
		if p.Rank.IssueKey != "" {
			next = append(next, p.Rank.IssueKey)
		}
	}
	for len(next) > 0 {
		key := next[len(next)-1]
		next = next[:len(next)-1]
		for _, dependent := range waiting[key] {
			if !found[dependent] {
				found[dependent] = true
				next = append(next, dependent)
			}
		}
	}
	return found
}

// carryPeer prepares peer's approval carry as the pass prepares its own (carry), with a fetch
// token scoped to the peer's repository (fetchToken), so the peer's readiness is read as its own
// pass reads it. The worker's questions it asks count in cost. A peer with no pull request, one
// whose load failed among them, asks nothing and leaves the peer's own memo of the worker's
// answers as it is.
func (e *Evaluator) carryPeer(ctx context.Context, log *slog.Logger, peer *Snapshot, cost *passCost) bool {
	if len(peer.PullRequests) == 0 {
		return true
	}
	fetch, err := e.fetchToken(ctx, peer.Repo, peer)
	if err != nil {
		log.Warn("dispatch: merge window: mint a peer's contents-read token", "peer", peer.Repo, "error", err)
	}
	var asked passCost
	carried := e.carry(ctx, peer.Repo, fetch, peer, &asked)
	cost.carries += asked.carries
	cost.carryFailed += asked.carryFailed
	return carried
}

// fetchToken is the contents-read token the conflict worker fetches repo, s's repository, with:
// "" where the worker is asked nothing about s, there being no worker, no pull request of s, or no
// base read (s.BaseSHA), with which the worker refuses a request, and "" with the error where the
// mint fails.
func (e *Evaluator) fetchToken(ctx context.Context, repo string, s *Snapshot) (string, error) {
	owner, name, ok := strings.Cut(repo, "/")
	if !ok || e.Worker == nil || len(s.PullRequests) == 0 || s.BaseSHA == "" {
		return "", nil
	}
	return e.repoToken(ctx, owner, name, repo, &e.fetchTokens, e.GitHub.RepositoryContentsToken)
}

// admissionLog is the admission list as a pass's log line carries it, in its order: each pull
// request's number, whether its head is freed, waits (for the queue cap or for a layer below it in
// its stack, as its reason says), is not judged or is held, its effective rank with its board
// ranks, its readiness, when it became ready, and why, so the log alone shows whether a
// higher-ranked ready pull request waited while another was freed.
func admissionLog(admissions []Admission) []string {
	words := map[VerdictKind]string{Free: "free", WaitsForCap: "waits", WaitsForLayer: "waits", NotJudged: "not judged", Held: "held"}
	logged := make([]string, len(admissions))
	for k, a := range admissions {
		since := "unknown"
		if !a.Since.IsZero() {
			since = a.Since.UTC().Format(time.RFC3339)
		}
		logged[k] = fmt.Sprintf("#%d %s; rank %s; %s; ready since %s; %s", a.Number, words[a.Kind], a.Rank, a.Readiness, since, a.Reason)
	}
	return logged
}

// snapshot is the snapshot one repository's pass judges at now: Load's answer with the cap
// QueueCaps gives the repository, the one place the setting's value reaches a pass.
func (e *Evaluator) snapshot(ctx context.Context, repo string, now time.Time) (Snapshot, error) {
	s, err := e.Load(ctx, repo, now)
	if err != nil {
		return Snapshot{}, err
	}
	return e.QueueCaps.Apply(s), nil
}

// noChecksWrite logs on log that the App cannot write repo's check runs, once until a pass of repo
// next starts with its check token, which forgets the mark (permissionLogged).
func (e *Evaluator) noChecksWrite(log *slog.Logger, repo string) {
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
}

// fingerprintOf is the hex SHA-256 of s and of what judges it: build, the rules it judges by
// (verdictRules) and the conflict method it asks for (conflicts.MethodVersion). Two passes of one
// snapshot judge alike only at one build, so another release judges a completed input again. Of
// the queue it hashes only what a verdict reads: under a cap, the numbers its entries name, so
// their count, and whether it was read; with no cap, nothing. An entry's state, position, merge
// group and held mark move no verdict, so a change of them alone runs no pass.
func fingerprintOf(build string, s Snapshot) string {
	if s.QueueCap == 0 {
		s.Queue, s.QueueUnread = nil, ""
	} else {
		queue := make([]QueueEntry, len(s.Queue))
		for k, entry := range s.Queue {
			queue[k] = QueueEntry{Number: entry.Number}
		}
		s.Queue = queue
	}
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

// published is, of the heads of s's pull requests whose queue move waits for a read, those at
// which repo has a merge-window run published (merge_window_verdicts), in order: a keep of a run
// needs one there (keptAsRecorded). With no cap nothing is kept, and nothing is read.
func (e *Evaluator) published(ctx context.Context, lease *pgxpool.Conn, repo string, s Snapshot) ([]string, error) {
	if s.QueueCap == 0 {
		return nil, nil
	}
	var heads []string
	for _, p := range s.PullRequests {
		if queuePlaceUnread(p) {
			heads = append(heads, p.Head)
		}
	}
	if len(heads) == 0 {
		return nil, nil
	}
	rows, err := lease.Query(ctx, `select head_sha from merge_window_verdicts where repo = $1 and head_sha = any($2::text[]) order by head_sha`, repo, heads)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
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
// repository whose GitHub facts are unread asks nothing: every subject that is not queued is Not
// judged, or gives way past GitHubReadBound, whatever an answer says. An answer of another method
// than conflicts.MethodVersion, a worker of another release's, is no answer: it is neither used
// nor kept, and the pass is not complete.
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

// verdictRow is a head's row of merge_window_verdicts, postedAt when its run was last created or
// patched.
type verdictRow struct {
	id                         int64
	conclusion, title, summary string
	confirmed                  bool
	postedAt                   time.Time
}

// plannedPost is one post of planPosts' plan: the verdict to post at its head, its summary's
// SHA-256, whether it creates a run or patches the summary of the posted run, and the head's
// posted row. capWait marks only a patch of the numbers of a wait for the queue cap, never a
// create, a queue stay's patch or a wait for a layer below it.
type plannedPost struct {
	verdict HeadVerdict
	summary string
	create  bool
	capWait bool
	row     verdictRow
}

// planPosts is one repository's plan for post, which reads nothing and writes nothing: it compares
// each head's verdict with the verdict posted there (posted), and answers the posts that bring
// GitHub's run up to it, in the order of verdicts, and how many heads a queue stay kept their
// published run at and withheld one from. The order post makes them in is installationOrder's
// alone.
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
// keeps none. A head the cap keeps (HeadVerdict.Kept) gets nothing posted, not even its summary,
// until the queue read answers the move that keeps it.
func planPosts(verdicts []HeadVerdict, posted map[string]verdictRow, unread map[string]bool, stays map[string][]int) (plan []plannedPost, kept, withheld int) {
	for _, v := range verdicts {
		row, ok := posted[v.Head]
		numbers := stays[v.Head]
		if v.Kept || len(numbers) > 0 {
			if !ok {
				withheld++
				continue
			}
			kept++
			if v.Kept {
				continue
			}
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
			capWait := slices.ContainsFunc(v.PullRequests, func(r PullRequestVerdict) bool { return r.Kind == WaitsForCap })
			plan = append(plan, plannedPost{verdict: v, summary: sum, capWait: capWait, row: row})
		}
	}
	return plan, kept, withheld
}

// comparePosts is installationOrder's order of two posts short of its tie-breaks. Patches of a
// cap wait's numbers go last, oldest postedAt first, across the installation's repositories.
// Every other failure goes before a success, and a new run before a patch; then a merge group's
// commit before a pull request's head, since its entries are already queued; then the higher
// delivery rank first (HeadVerdict.Rank, postOrder).
func comparePosts(a, b plannedPost) int {
	if a.capWait != b.capWait {
		if a.capWait {
			return 1
		}
		return -1
	}
	if a.capWait {
		return a.row.postedAt.Compare(b.row.postedAt)
	}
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

// installationOrder is the one order of posts: the order post makes the plans of repos in, the
// repositories of one installation, a single repository's included. It is comparePosts' order
// across every post of them, then the repository's name, then the head, so every pass orders
// alike. Apart from patches of a cap wait's numbers, every failure goes before every success.
// The repositories share the installation's bounds (PostsPerMinute, PostsPerHour), so a burst
// delays lower-ranked work only, whichever repository it is of. It reads
// each repository's name and plan, nothing else, and writes nothing.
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
// confirm its replacement, and that commit records what the post says of the merge order (the
// repository's orders, by head; Evaluator.Receipts), but for a queue stay's patch. A patch GitHub
// answers 404 or 410 for forgets the run, so the head then has none, and a queue stay makes no
// new one in its place. failuresOnly makes the failures alone and leaves each success for a
// later pass. Patches of a cap wait's numbers use half of each post bound and go last, stalest first.
//
// A bound with no room, a failed reservation or intent journal, or a GitHub rate limit ends the
// installation's posting: each repository with a post left waits for room in the bound, for the
// limit's wait, or after a failure for the pass backoff (finishPass). A token GitHub refuses (401)
// ends its own repository's posting alone. A post that fails or is not made leaves its repository
// incomplete (repositoryPass.complete). Every repository whose posting did not end early then
// prunes what its closed heads left.
func (e *Evaluator) post(lease *pgxpool.Conn, installation string, repos []*repositoryPass, failuresOnly bool) {
	order := installationOrder(repos)
	if failuresOnly {
		failures := order[:0]
		for _, p := range order {
			if p.post.verdict.Conclusion == "failure" {
				failures = append(failures, p)
			} else {
				p.repository.complete = false
			}
		}
		order = failures
	}
	stopped := map[*repositoryPass]bool{}
	renewed := map[*repositoryPass]bool{}
	// end stops the posting of each repository with a post in rest that is still posting, which
	// is due again at due; the posts a bound with no room left count as deferred.
	end := func(rest []repositoryPost, due time.Time, deferred bool) {
		ending := map[*repositoryPass]bool{}
		for _, p := range rest {
			r := p.repository
			if !stopped[r] {
				stopped[r], ending[r] = true, true
				r.complete, r.due = false, due
			}
			if deferred && ending[r] {
				r.cost.deferred++
			}
		}
	}
	for k, p := range order {
		r, c := p.repository, p.post
		if stopped[r] {
			continue
		}
		if !c.create && !renewed[r] {
			renewed[r] = true
			if !e.renew(r) {
				stopped[r] = true
				continue
			}
		}
		ctx, log := r.ctx, r.log
		perMinute, perHour := PostsPerMinute, PostsPerHour
		if c.capWait {
			perMinute, perHour = CapWaitPostsPerMinute, CapWaitPostsPerHour
		}
		reservation, due, err := e.reservePost(ctx, installation, e.clock().Now(), perMinute, perHour)
		if err != nil {
			log.Error("dispatch: merge window: reserve a check-write attempt", "error", err)
			end(order[k:], time.Time{}, false)
			break
		}
		if reservation == 0 {
			end(order[k:], due, true)
			break
		}
		if err := beginPublication(ctx, lease, reservation, r.repo, c.verdict.Head, c.create); err != nil {
			// No HTTP call was made. The dead lease cannot write the journal, but this
			// exact unsent reservation may still be returned through the shared pool.
			_, _ = e.Pool.Exec(ctx, `delete from merge_window_post_attempts where id=$1`, reservation)
			log.Error("dispatch: merge window: journal the check-write intent", "error", err)
			end(order[k:], time.Time{}, false)
			break
		}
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
			r.complete = false
			log.Error("dispatch: merge window: post the check run", "head", c.verdict.Head, "create", c.create, "error", err)
			if isLimited {
				stopped[r], r.due = true, at.Add(limited.Wait)
				end(order[k+1:], at.Add(limited.Wait), false)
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
					stopped[r] = true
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
		var record func(pgx.Tx) (func(), error)
		if order, ok := r.orders[c.verdict.Head]; ok {
			order.CheckRunID = id
			record = func(tx pgx.Tx) (func(), error) { return e.Receipts(ctx, tx, order) }
		}
		if err := confirmPublication(ctx, lease, reservation, r.repo, c.verdict, id, c.summary, at, c.create || c.row.confirmed, record); err != nil {
			// This may be a response from a session whose gate a successor now owns.
			// Record only this attempt's receipt, never its old verdict or completion.
			e.publicationReceipt(reservation, id)
			r.complete = false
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
		if stopped[r] {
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

// renew reads r's check token again before its patches, after its installation's repositories
// have been judged. repoToken mints one anew with a minute or less of its life left. A failed mint
// ends only this repository's posts and leaves its pass incomplete.
func (e *Evaluator) renew(r *repositoryPass) bool {
	token, err := e.repoToken(r.ctx, r.owner, r.name, r.repo, &e.checkTokens, e.GitHub.RepositoryChecksToken)
	switch {
	case errors.Is(err, githubapp.ErrNoChecksWrite):
		e.noChecksWrite(r.log, r.repo)
		r.complete, r.due = false, e.clock().Now().Add(time.Minute)
	case err != nil:
		r.log.Error("dispatch: merge window: mint the repository's check token", "error", err)
		r.complete = false
	default:
		r.token = token
		return true
	}
	return false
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
				and a.received_run_id>v.check_run_id), v.posted_at
		from merge_window_verdicts v where v.repo=$1`, repo)
	if err != nil {
		return nil, err
	}
	byHead := map[string]verdictRow{}
	var head string
	var row verdictRow
	_, err = pgx.ForEachRow(rows, []any{&head, &row.id, &row.conclusion, &row.title, &row.summary, &row.confirmed, &row.postedAt}, func() error {
		byHead[head] = row
		return nil
	})
	return byHead, err
}

// OrderPost is one post of the evaluator as the merge order's receipts read it
// (Evaluator.Receipts): the repository, the head and the check run posted there, the input
// fingerprint of the pass that judged it, what that pass judged of the merge order of the head's
// unit (orderAt), and each pull request at the head.
type OrderPost struct {
	Repo, Head  string
	CheckRunID  int64
	Fingerprint string
	// Coverage is the repository's coverage the pass judged the head under (Snapshot.Coverage).
	Coverage Coverage
	// Judged is whether the pass judged the merge order of the head's unit: false where the
	// order relation, an issue of the unit or an issue's order was not read (MergeOrderNotRead),
	// or the repository was in a read gap (Snapshot.GiveWay), where no order applies.
	Judged bool
	// Predecessors is each predecessor the merge order of the head's unit puts first, in key
	// order, with its completion as the pass read it.
	Predecessors []OrderPredecessor
	// Subjects is each pull request at the head, in number order.
	Subjects []OrderSubject
}

// OrderPredecessor is one predecessor of a posted head's merge order: its issue, and whether it
// has completed its merge as the pass read it.
type OrderPredecessor struct {
	IssueKey   string
	Completion MergeCompletion
}

// OrderSubject is one pull request at a posted head: its verdict, its issue ("" where it has none
// or its rank was not read), that issue's merge order as the pass read it, and each rank it counts
// at along the merge order (window.sources) that is above its own, with the issue that lends it.
type OrderSubject struct {
	Verdict  PullRequestVerdict
	IssueKey string
	Order    MergeOrder
	Lenders  []OrderLender
}

// OrderLender is one rank a pull request counts at along the merge order above its own: the rank
// as the pull request's line prints it ("P1, ACME-9", rankText) and the issue that lends it.
type OrderLender struct {
	Rank, Issue string
}

// orderPosts is the OrderPost of each head of verdicts that pull requests are at, by head, its
// CheckRunID left to the post that makes it. A merge group's commit, whose verdict names no pull
// request, has none.
func (w *window) orderPosts(repo, fingerprint string, verdicts []HeadVerdict) map[string]OrderPost {
	posts := map[string]OrderPost{}
	for _, v := range verdicts {
		post := OrderPost{Repo: repo, Head: v.Head, Fingerprint: fingerprint, Coverage: w.s.Coverage, Judged: !w.s.GiveWay}
		orders := w.s.MergeOrders
		if o := w.order; o != nil {
			orders = o.orders
			u := o.unitAt[0][v.Head]
			post.Judged = post.Judged && !o.notRead && u != nil && !u.unknown && !u.unread
			if u != nil {
				for _, x := range u.orders {
					post.Predecessors = append(post.Predecessors, OrderPredecessor{IssueKey: x, Completion: o.completions[x]})
				}
			}
		}
		for _, pv := range v.PullRequests {
			i := w.byNumber(pv.Number)
			if i < 0 {
				continue
			}
			p := w.prs[i]
			subject := OrderSubject{Verdict: pv}
			if p.Rank.Known && p.Rank.HasIssue {
				subject.IssueKey, subject.Order = p.Rank.IssueKey, orders[p.Rank.IssueKey]
			}
			for _, m := range w.sources[i] {
				if m.order && m.rank.HasIssue && above(m.rank, p.Rank) {
					subject.Lenders = append(subject.Lenders, OrderLender{Rank: rankText(m.rank), Issue: m.rank.IssueKey})
				}
			}
			post.Subjects = append(post.Subjects, subject)
		}
		if len(post.Subjects) > 0 {
			posts[v.Head] = post
		}
	}
	return posts
}
