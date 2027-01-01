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
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/buildversion"
	"github.com/sjawhar/envoy/internal/dispatch/deliveryrank"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	PassInterval          = 5 * time.Minute
	PostsPerMinute        = 60
	PostsPerHour          = 480
	CapWaitPostsPerMinute = PostsPerMinute / 2
	CapWaitPostsPerHour   = PostsPerHour / 2
	postSendBy            = time.Minute
	githubWorks           = 10 * time.Second
	createLands           = githubWorks + GitHubClockSkew
	createHeld            = postSendBy + createLands
	questionsPerRequest   = 64
	requestsAtOnce        = 4
	askTimeout            = 5 * time.Minute
	informTimeout         = 30 * time.Second
	verdictRowLife        = 7 * 24 * time.Hour
	verdictRules          = 25
)

// GitHubClockSkew is the allowance when comparing local and GitHub timestamps.
const GitHubClockSkew = 5 * time.Second

// CheckCreateSettledAfter is the interval before a complete check-run listing can settle a lost create.
const CheckCreateSettledAfter = 2 * time.Minute

const _ = uint64(CheckCreateSettledAfter - postSendBy - githubWorks - GitHubClockSkew)

var connectionBuild = sync.OnceValue(buildversion.ConnectionBuild)

var errPassDeadline = errors.New("merge window: the pass's deadline")

type Evaluator struct {
	Pool           *store.Pool
	Load           func(ctx context.Context, repo string, now time.Time) (Snapshot, error)
	GitHub         *githubapp.Client
	Worker         *conflicts.Client
	ContentsTokens githubapp.RepositoryTokenSource
	ReadOnly       bool
	Repos          []string
	ClaimRepos     []string
	QueueCaps      QueueCaps
	Log            *slog.Logger
	Clock          clock.Clock
	Build          string
	OnEvaluation   func(ctx context.Context, repo string, s Snapshot, e Evaluation)
	WantsJudgement func(repo string) bool
	OnPass         func(ctx context.Context, repo string)
	Bot            BotView
	CIGate         []string
	Labels         LabelWrites
	LabelBudget    time.Duration
	FactWait       time.Duration
	Events         *events.Broker
	// Rules reads the rules GitHub applies to each repository's default branch at each decision
	// (ReadBranchRules). Where it is nil, the window judges under the rules that Load gives.
	Rules               BranchRulesReader
	leaseMu             sync.Mutex
	RunningHolderLimits RunningHolderLimits

	mu               sync.Mutex
	fetchTokens      map[string]repositoryToken
	checkTokens      map[string]repositoryToken
	permissionLogged map[string]bool
	work             map[string]*workerMemo
	asks             map[string]*askState
	informs          map[string]*informState
	mintFailures     map[string]mintFailure
	rulesFailures    map[string]mintFailure
	botInputs        map[string]string
	botJudgements    map[string]int64
	noLabelWriter    sync.Once
	lendingTold      map[string]bool
	ownEvents        *events.Broker
}

// needsInputJudgement reports whether the pass over input must judge it again for the merge bot of
// repo: where the bot holds no judgment of input from this evaluator, or where the judgment recorded
// for repo (recorded, merge_window_decision_inputs) is not the one this evaluator gave its bot. A
// bot starts a staging only under the recorded judgment (mergebotstore's start), so after another
// replica judged the same input and left, this replica's bot holds a judgment no start accepts
// until this replica judges again.
func (e *Evaluator) needsInputJudgement(repo, input string, recorded int64) bool {
	if e.OnEvaluation == nil || e.WantsJudgement == nil || !e.WantsJudgement(repo) {
		return false
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.botInputs[repo] != input || e.botJudgements[repo] != recorded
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
	duty.RunWoken(ctx, duty.WokenLoop{Logger: e.Log, Wake: wake, MinGap: 2 * time.Second, Clock: e.Clock,
		Pass: func(ctx context.Context) time.Time {
			return e.PassUnder(ctx, leases, duty.Jittered(2*time.Second))
		}})
}

// PassUnder runs one pass under the window's lease, which it takes on a connection of leases, and
// answers when the next is due: retry from now where another process holds the lease.
func (e *Evaluator) PassUnder(ctx context.Context, leases duty.Leases, retry time.Duration) time.Time {
	next := e.clock().Now().Add(retry)
	gate := &duty.HeldLease{Leases: leases}
	e.WindowPass(ctx, gate, func(ctx context.Context) { next = e.pass(ctx, gate.Conn) })
	return next
}

func (e *Evaluator) WindowPass(ctx context.Context, leases duty.Leases, pass func(context.Context)) bool {
	if !e.leaseMu.TryLock() {
		return false
	}
	defer e.leaseMu.Unlock()
	return duty.ExclusiveFencedOn(ctx, e.clock(), e.log(), leases, "merge-window", time.Time{}, 0, pass)
}

func (e *Evaluator) LeasedPass(ctx context.Context, leases duty.Leases, pass func(context.Context) error) (bool, error) {
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	if !e.leaseMu.TryLock() {
		return false, nil
	}
	defer e.leaseMu.Unlock()
	var err error
	ran := duty.ExclusiveFencedOn(ctx, e.clock(), e.log(), leases, "merge-window", time.Time{}, 0, func(ctx context.Context) {
		err = pass(ctx)
	})
	if err == nil && ctx.Err() != nil {
		err = ctx.Err()
	}
	return ran, err
}

func (e *Evaluator) pass(ctx context.Context, lease *pgxpool.Conn) time.Time {
	ctx = githubrate.WithCaller(ctx, GitHubCaller)
	next := e.clock().Now().Add(PassInterval)
	if _, err := lease.Exec(ctx, `select merge_window_journal_claimed_dispatch_changes($1::text[])`, e.ClaimRepos); err != nil {
		e.log().Error("dispatch: merge window: journal Dispatch's recorded changes", "error", err)
	}
	labels := e.newLabelBudget()
	if !e.ReadOnly {
		e.removeOwnLabels(ctx, lease, &labels)
	}
	reads := publicationReadBudget{remaining: publicationReadsPerPass}
	members := make([]*member, 0, len(e.Repos))
	for k, repo := range e.Repos {
		m := &member{repo: repo, order: k, log: e.log().With("repository", repo)}
		m.ctx = m.cost.requests.Observe(ctx, repo)
		if e.OnPass != nil {
			e.OnPass(m.ctx, repo)
		}
		m.owner, m.name, _ = strings.Cut(repo, "/")
		m.token = e.cachedRepoToken(repo, &e.checkTokens)
		e.classify(lease, m)
		if m.fill {
			if err := e.fillDecided(m.ctx, lease, repo, m.undecided, e.clock().Now()); err != nil {
				m.log.Error("dispatch: merge window: fill the decision journal from the recorded decisions", "error", err)
			}
		}
		members = append(members, m)
	}
	if e.ReadOnly {
		for _, m := range members {
			next = sooner(next, m.wake)
			if m.class == classDue {
				_, due := e.judge(lease, m, nil, nil)
				next = sooner(next, due)
			}
		}
		return next
	}
	groups := e.installations(lease, members)
	for _, m := range members {
		next = sooner(next, m.wake)
	}
	var publications []*publication
	for _, group := range groups {
		var planned []*publication
		for _, m := range group.members {
			p, due := e.judge(lease, m, &reads, &labels)
			if p == nil {
				next = sooner(next, due)
				continue
			}
			planned = append(planned, p)
		}
		e.publish(planned)
		publications = append(publications, planned...)
	}
	for _, m := range members {
		if !m.labelsSet && (m.class == classCurrent || m.class == classHeld) {
			e.setRecordedLabels(m.ctx, lease, m, &labels)
		}
	}
	e.patch(publications)
	var refreshes sync.WaitGroup
	for _, p := range publications {
		if p.refresh != nil && !p.stopped {
			refreshes.Go(func() { p.factWake = sooner(p.factWake, p.refresh()) })
		}
	}
	refreshes.Wait()
	for _, p := range publications {
		next = sooner(next, e.end(p))
	}
	return next
}

func sooner(a, b time.Time) time.Time {
	if a.IsZero() || (!b.IsZero() && b.Before(a)) {
		return b
	}
	return a
}

type passCost struct {
	heads, questions, answered, failed      int
	baseQuestions, baseAnswered, baseFailed int
	informing, informed                     int
	refreshing, refreshed                   int
	created, patched, deferred, refused     int

	kept, withheld, waiting int

	askBy       time.Time
	informBy    time.Time
	refreshBy   time.Time
	againstHeld int
	admissions  []string

	requests githubapp.RequestCounter
}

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

func (e *Evaluator) snapshot(ctx context.Context, repo string, now time.Time) (Snapshot, error) {
	s, err := e.Load(ctx, repo, now)
	if err != nil {
		return Snapshot{}, err
	}
	s = e.QueueCaps.Apply(e.ReadBranchRules(ctx, repo, s))
	s = e.RunningHolderLimits.Apply(s, now)
	if e.Bot != nil {
		facts, err := e.Bot.Facts(ctx, s)
		if err != nil {
			e.log().Error("dispatch: merge window: read the merge bot's facts", "repository", repo, "error", err)
			facts = &BotFacts{Unread: "the merge bot's groups, exclusions and issue results of " + repo}
		}
		s.Bot = facts
	}
	return s, nil
}

type classification int

const (
	classUnread classification = iota
	classCurrent
	classHeld
	classDue
)

type member struct {
	repo, owner, name string
	order             int
	token             string
	mintErr           error
	log               *slog.Logger
	ctx               context.Context
	cost              passCost
	unread            string

	class            classification
	now              time.Time
	snapshot         Snapshot
	state            passState
	fingerprint      string
	wake             time.Time
	mintGiveWaySince time.Time
	undecided        []int64
	fill             bool
	judgement        int64
	labelsSet        bool
	unreadStacks     map[int]time.Time
	runningStacks    map[int]time.Time
	loadedBase       string
}

func (m *member) logPass() {
	cost := &m.cost
	m.log.Info("dispatch: merge window pass", "heads", cost.heads, "questions", cost.questions, "answered", cost.answered,
		"unanswered", cost.failed, "base_questions", cost.baseQuestions, "base_answered", cost.baseAnswered,
		"base_unanswered", cost.baseFailed, "information_questions", cost.informing, "information_answered", cost.informed,
		"information_refreshing", cost.refreshing, "information_refreshed", cost.refreshed,
		"created", cost.created, "patched", cost.patched, "deferred", cost.deferred,
		"refused", cost.refused, "queue_stays_kept", cost.kept,
		"queue_stays_withheld", cost.withheld, "waiting_for_facts", cost.waiting, "queue_entries", len(m.snapshot.Queue), "queue_cap", m.snapshot.QueueCap,
		"queue_entries_against_held", cost.againstHeld, "admissions", cost.admissions,
		"github_unread", m.unread, "requests", cost.requests.Counts(), "judgement", m.judgement, "ask_by", cost.askBy.UTC().Format(time.RFC3339Nano),
		"information_by", cost.informBy.UTC().Format(time.RFC3339Nano), "information_refresh_by", cost.refreshBy.UTC().Format(time.RFC3339Nano))
}

func (m *member) logIfCalled() {
	if len(m.cost.requests.Counts()) > 0 {
		m.logPass()
	}
}

type installationGroup struct {
	installation string
	members      []*member
}

type mintFailure struct {
	err   error
	until time.Time
	tries int
}

func (e *Evaluator) boundMintFailure(repo string, err error, now time.Time, tries int) time.Time {
	wait := passRetryAfter(tries)
	if limited, ok := githubapp.AsRateLimit(err); ok {
		wait = limited.Wait
	}
	until := now.Add(wait)
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.mintFailures == nil {
		e.mintFailures = map[string]mintFailure{}
	}
	e.mintFailures[repo] = mintFailure{err: err, until: until, tries: tries + 1}
	return until
}

func (e *Evaluator) installations(lease *pgxpool.Conn, members []*member) []installationGroup {
	var groups []installationGroup
	index := map[string]int{}
	for _, m := range members {
		if m.class != classDue {
			continue
		}
		m.token = e.cachedRepoToken(m.repo, &e.checkTokens)
		m.markGiveWayMint(m.state)
		e.mu.Lock()
		failed := e.mintFailures[m.repo]
		e.mu.Unlock()
		switch now := e.clock().Now(); {
		case !strings.Contains(m.repo, "/"):
			m.mintErr = errors.New("the repository is not owner/name")
		case m.token != "":
		case now.Before(failed.until) && m.mintGiveWaySince.IsZero():
			m.mintErr, m.state.mintRetryAt = failed.err, failed.until
		case now.Before(m.state.mintRetryAt) && m.mintGiveWaySince.IsZero():
			m.class, m.wake = classHeld, sooner(m.wake, m.state.mintRetryAt)
			continue
		default:
			e.mintCheckToken(lease, m, failed.tries)
		}
		if m.token != "" {
			e.mu.Lock()
			delete(e.permissionLogged, m.repo)
			e.mu.Unlock()
		}
		if m.token == "" {
			groups = append(groups, installationGroup{members: []*member{m}})
			continue
		}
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

func (e *Evaluator) mintCheckToken(lease *pgxpool.Conn, m *member, tries int) {
	if m.mintErr = e.beginGiveWayMint(lease, m); m.mintErr != nil {
		return
	}
	m.mintGiveWaySince = time.Time{}
	m.token, m.mintErr = e.repoToken(m.ctx, m.owner, m.name, m.repo, &e.checkTokens, e.GitHub.RepositoryChecksToken)
	if m.mintErr != nil {
		until := e.boundMintFailure(m.repo, m.mintErr, e.clock().Now(), tries)
		m.state.mintRetryAt, m.wake = until, sooner(m.wake, until)
		e.recordMintRetry(lease, m, &until)
		return
	}
	if !m.state.mintRetryAt.IsZero() {
		e.recordMintRetry(lease, m, nil)
		m.state.mintRetryAt = time.Time{}
	}
	e.mu.Lock()
	delete(e.mintFailures, m.repo)
	e.mu.Unlock()
}

type publication struct {
	factWake      time.Time
	resultsUnread bool
	refresh       func() time.Time
	*member
	journal          publicationJournal
	appID            int64
	updated          int
	superseded       int
	err              error
	lease            *pgxpool.Conn
	heads            []string
	creates, patches []change
	left             int
	stopped, all     bool
	unanswered       bool
	capped           bool
	due              time.Time
	lending          []deliveryrank.StackLending
	groupPositions   map[string]int
}

func (p *publication) stop(due time.Time) {
	p.stopped, p.all, p.due = true, false, due
}

func (e *Evaluator) classify(lease *pgxpool.Conn, m *member) {
	ctx, log := m.ctx, m.log
	m.class, m.now = classUnread, e.clock().Now()
	undecided, err := e.undecided(ctx, lease, m.repo)
	if err != nil {
		log.Error("dispatch: merge window: read the decision journal's undecided rows", "error", err)
	}
	m.undecided = undecided
	if m.loadedBase, err = repositoryBase(ctx, lease, m.repo); err != nil {
		log.Error("dispatch: merge window: read the head of the default branch", "error", err)
		return
	}
	s, err := e.snapshot(ctx, m.repo, m.now)
	if err != nil {
		log.Error("dispatch: merge window: read the window", "error", err)
		return
	}
	if s.readAt != nil {
		m.wake = giveWayAt(s, time.Time{})
	}
	for _, entry := range s.Queue {
		if entry.AgainstHeld {
			m.cost.againstHeld++
		}
	}
	m.unread = s.Unread
	heads := slices.Clone(s.MergeGroups)
	for _, p := range s.PullRequests {
		heads = append(heads, p.Head)
	}
	state, err := e.readPass(ctx, lease, m.repo, heads, m.now)
	if err != nil {
		log.Error("dispatch: merge window: read the completed input", "error", err)
		m.wake = sooner(m.wake, m.now.Add(time.Minute))
		return
	}
	if err := e.keepNotReadSince(ctx, lease, m.repo, s.Unread == notReadYet, &state, m.now); err != nil {
		log.Error("dispatch: merge window: keep when the passes began to find the repository not read", "error", err)
		m.wake = sooner(m.wake, m.now.Add(time.Minute))
		return
	}
	s = GiveWayUnreadSince(s, state.notReadSince, m.now)
	m.unread, m.wake = s.Unread, sooner(giveWayAt(s, state.notReadSince), s.rulesRetryAt)
	stored, err := storedUnreadStacks(ctx, lease, m.repo)
	if err != nil {
		log.Error("dispatch: merge window: read the times stacks have been unread from", "error", err)
		m.wake = sooner(m.wake, m.now.Add(time.Minute))
		return
	}
	prior := stored.continuing(state)
	m.unreadStacks = unreadStacksSince(s, prior, m.now)
	m.runningStacks = runningStacks(m.unreadStacks, prior)
	var stacksEnd time.Time
	s, stacksEnd = endUnreadStacks(s, m.unreadStacks, m.now, GitHubReadBound)
	if s.Unread == "" && !s.GiveWay {
		m.wake = sooner(m.wake, stacksEnd)
	}
	if s.Published, err = e.published(ctx, lease, m.repo, s); err != nil {
		log.Error("dispatch: merge window: read the runs published at heads whose queue move waits", "error", err)
		m.wake = sooner(m.wake, m.now.Add(time.Minute))
		return
	}
	build := e.Build
	if build == "" {
		build = connectionBuild()
	}
	m.snapshot, m.fingerprint = s, fingerprintOf(build, s)
	m.markGiveWayMint(state)
	recordedInput := state.pending
	if recordedInput == "" {
		recordedInput = state.completed
	}
	mintHeld := !e.ReadOnly && m.token == "" && m.now.Before(state.mintRetryAt) && m.mintGiveWaySince.IsZero()
	switch {
	case !mintHeld && recordedInput != "" && m.fingerprint == recordedInput && e.needsInputJudgement(m.repo, recordedInput, state.judgement):
		m.class = classDue
	case m.fingerprint != "" && state.completed == m.fingerprint && !state.observe:
		if !state.retryAt.IsZero() && !m.now.Before(state.retryAt) {
			m.class = classDue
		} else {
			m.class, m.wake = classCurrent, sooner(m.wake, state.retryAt)
		}
	case state.pending == m.fingerprint && m.now.Before(state.retryAt):
		m.class, m.wake = classHeld, sooner(m.wake, state.retryAt)
	default:
		m.class = classDue
	}
	if state.pending != m.fingerprint && state.completed != m.fingerprint {
		state.failures = 0
	}
	if len(m.undecided) > 0 && state.decided != m.fingerprint && m.class == classCurrent {
		m.class = classDue
	}
	if mintHeld && m.class == classDue {
		m.class, m.wake = classHeld, sooner(m.wake, state.mintRetryAt)
	}
	// A pass that waits for the next try of a failed rules read has read no rules of its own: another
	// replica may have read them since and decided under them. It decides nothing until its own read
	// is due (ReadBranchRules).
	if s.rulesWaiting && m.class == classDue {
		m.class, m.wake = classHeld, sooner(m.wake, s.rulesRetryAt)
	}
	m.fill = len(m.undecided) > 0 && state.decided == m.fingerprint && m.class != classDue
	m.state = state
}

func (m *member) markGiveWayMint(state passState) {
	if !m.snapshot.GiveWay || m.token != "" {
		return
	}
	since := state.notReadSince.Truncate(time.Microsecond)
	if m.snapshot.readAt != nil {
		since = m.snapshot.readAt.Truncate(time.Microsecond)
	}
	if !since.Equal(state.mintGiveWaySince) {
		m.mintGiveWaySince = since
	}
}

func (e *Evaluator) judge(lease *pgxpool.Conn, m *member, reads *publicationReadBudget, labels *labelBudget) (*publication, time.Time) {
	ctx, log, now, s := m.ctx, m.log, m.now, m.snapshot
	since := m.unreadStacks
	if m.mintErr != nil {
		since = m.runningStacks
	}
	var stacks any
	if len(since) > 0 {
		stacks = unreadStacks{Input: m.fingerprint, Since: since}
	}
	if _, err := lease.Exec(ctx, `insert into merge_window_passes (repo, pending, watched_at, unread_stacks) values ($1,$2,$3,$4)
		on conflict (repo) do update set completed = '', pending = excluded.pending, retry_at = null, unread_stacks = excluded.unread_stacks,
		failures = case when excluded.pending in (merge_window_passes.pending, merge_window_passes.completed) then merge_window_passes.failures else 0 end`, m.repo, m.fingerprint, now, stacks); err != nil {
		log.Error("dispatch: merge window: invalidate the completed input", "error", err)
		m.logIfCalled()
		return nil, now.Add(time.Minute)
	}
	settle := func(due time.Time) time.Time {
		m.logPass()
		return e.finishPass(lease, m.repo, m.fingerprint, false, due, m.state.failures, false, nil)
	}
	if m.mintErr != nil {
		e.logMintFailure(log, m.repo, m.mintErr)
		return nil, settle(m.state.mintRetryAt)
	}
	started := e.clock().Now()
	askBy := started.Add(askTimeout)
	workerCtx, cancel := e.clock().WithDeadlineCause(ctx, askBy, errPassDeadline)
	defer cancel()
	fetch := ""
	if e.Worker != nil && len(s.PullRequests) > 0 && s.BaseSHA != "" {
		token := e.GitHub.RepositoryContentsToken
		if e.ReadOnly {
			token = e.readOnlyContentsToken
		}
		var err error
		fetch, err = e.repoToken(workerCtx, m.owner, m.name, m.repo, &e.fetchTokens, token)
		if err != nil {
			log.Warn("dispatch: merge window: mint the worker's contents-read token", "error", err)
		}
	}
	// The questions of the base come first, since the peer questions are of the pull requests the
	// base's answers leave ready, and they may take half the worker's time at most: the peer questions
	// keep the rest, and an unanswered question of the base is asked again at the next pass.
	baseBy := started.Add(askTimeout / 2)
	baseCtx, baseCancel := e.clock().WithDeadlineCause(workerCtx, baseBy, errPassDeadline)
	s, baseAnswers, baseAsked := e.askBase(baseCtx, m.repo, fetch, baseBy, newWindow(s), &m.cost)
	baseCancel()
	m.snapshot = s
	w := newWindow(s)
	resultsUnread := false
	if takes := e.botTakes(workerCtx, s, w); takes != nil {
		for _, take := range takes {
			resultsUnread = resultsUnread || take.ResultsUnread
		}
		bot := *s.Bot
		bot.Takes = takes
		s.Bot = &bot
		w = newWindow(s)
	}
	answers, asked := e.ask(workerCtx, m.repo, fetch, askBy, w, &m.cost)
	var informWake time.Time
	if !e.ReadOnly {
		w.informed, informWake = e.inform(workerCtx, m.repo, fetch, askBy, w, &m.cost, false)
	}
	cancel()
	maps.Copy(answers, baseAnswers)
	asked = asked && baseAsked
	evaluation := w.evaluate(answers)
	decisionAt := e.clock().Now()
	peerWake, peerErr := boundPeerReads(ctx, lease, s, evaluation, decisionAt)
	if peerErr != nil {
		log.Error("dispatch: merge window: read peer read deadlines", "error", peerErr)
	}
	if e.OnEvaluation != nil && e.WantsJudgement != nil && e.WantsJudgement(m.repo) {
		evaluation.InputFingerprint = m.fingerprint
		if err := lease.QueryRow(ctx, `select nextval('merge_window_judgements'), clock_timestamp()`).Scan(&evaluation.Judgement, &evaluation.PassAt); err != nil {
			evaluation.Judgement, evaluation.PassAt = 0, time.Time{}
			log.Warn("dispatch: merge window: bot judgement unavailable; window publication continues", "error", err)
		}
		m.judgement = evaluation.Judgement
	}
	decisions := decisionsOf(s, evaluation)
	decisionErr := e.decide(ctx, lease, m.repo, m.loadedBase, m.fingerprint, decisions, m.undecided, decisionAt, evaluation.Judgement)
	if errors.Is(decisionErr, errBaseMoved) {
		// Dispatch's git worker answered for the main the pass loaded, and main moved before the
		// pass recorded what it judged: the pass records, hands the bot and publishes nothing, and
		// the next pass judges the new main at once.
		log.Info("dispatch: merge window: the default branch moved during the pass; judging again", "base", s.BaseSHA)
		return nil, settle(e.clock().Now())
	}
	if decisionErr != nil {
		log.Error("dispatch: merge window: record the pass's decisions", "error", decisionErr)
		if !peerWake.IsZero() {
			peerWake, peerErr = time.Time{}, decisionErr
			for i := range evaluation.Heads {
				for j := range evaluation.Heads[i].PullRequests {
					evaluation.Heads[i].PullRequests[j].PeerReadUntil = time.Time{}
				}
			}
		}
	}
	// A read of the rules that failed is tried again at its stored time (rulesRetryAt), which the
	// pass stores as its retry, so another replica or a restart tries it then too.
	peerWake = sooner(peerWake, s.rulesRetryAt)
	if e.ReadOnly {
		m.cost.heads, m.cost.admissions = len(evaluation.Heads), admissionLog(evaluation.Admissions)
		m.logPass()
		done := asked && peerErr == nil && decisionErr == nil
		return nil, e.finishPass(lease, m.repo, m.fingerprint, done, peerWake, m.state.failures, resultsUnread, w.stackLending())
	}
	factWake := sooner(sooner(peerWake, informWake), e.waitForFacts(ctx, lease, m, s, evaluation, decisionAt))
	e.setLabels(ctx, lease, m.repo, s, decisions, labels)
	m.labelsSet = true
	if e.OnEvaluation != nil {
		e.OnEvaluation(ctx, m.repo, s, evaluation)
		if evaluation.Judgement > 0 && !evaluation.PassAt.IsZero() {
			e.mu.Lock()
			if e.botInputs == nil {
				e.botInputs, e.botJudgements = map[string]string{}, map[string]int64{}
			}
			e.botInputs[m.repo], e.botJudgements[m.repo] = m.fingerprint, evaluation.Judgement
			e.mu.Unlock()
		}
	}
	verdicts := evaluation.Heads
	m.cost.heads, m.cost.admissions = len(verdicts), admissionLog(evaluation.Admissions)
	p := &publication{member: m, lease: lease, all: asked && peerErr == nil && (s.Bot == nil || s.Bot.Unread == ""), unanswered: !asked, lending: w.stackLending(), journal: windowJournal, factWake: factWake, resultsUnread: resultsUnread}
	p.refresh = func() time.Time {
		_, wake := e.inform(m.ctx, m.repo, fetch, e.clock().Now().Add(informTimeout), w, &m.cost, true)
		return wake
	}
	if !e.plan(p, verdicts, queueStays(s), reads) {
		return nil, settle(time.Time{})
	}
	return p, time.Time{}
}

func (e *Evaluator) readOnlyContentsToken(ctx context.Context, owner, repo string) (string, time.Time, error) {
	if e.ContentsTokens == nil {
		return "", time.Time{}, errors.New("the broker Contents token source is not configured")
	}
	token, installation, expires, err := e.ContentsTokens(ctx, owner, repo)
	if err != nil {
		return "", time.Time{}, err
	}
	if token == "" || installation <= 0 || !expires.After(e.clock().Now()) {
		return "", time.Time{}, errors.New("the broker Contents token source returned no live installation token")
	}
	return token, expires, nil
}

func (e *Evaluator) end(p *publication) time.Time {
	if !p.stopped {
		if _, err := p.lease.Exec(p.ctx, `delete from merge_window_verdicts where repo = $1 and not (head_sha = any($2::text[])) and posted_at < $3`,
			p.repo, p.heads, p.now.Add(-verdictRowLife)); err != nil {
			p.log.Error("dispatch: merge window: prune the posted verdicts", "error", err)
		}
		if _, err := p.lease.Exec(p.ctx, `delete from merge_window_post_attempts a where a.repo=$1 and a.unresolved
			and not (a.head_sha=any($2::text[])) and a.attempted_at<$3
			and not exists (select 1 from merge_window_verdicts v where v.repo=a.repo and v.head_sha=a.head_sha)`,
			p.repo, p.heads, p.now.Add(-verdictRowLife)); err != nil {
			p.log.Error("dispatch: merge window: prune closed-head publication intents", "error", err)
		}
	}
	p.logPass()
	due, wake, retry := p.due, p.factWake, e.clock().Now().Add(passRetryAfter(p.state.failures))
	if p.resultsUnread {
		wake = sooner(wake, retry)
	}
	if p.all {
		due = wake
	} else if !wake.IsZero() {
		if due.IsZero() {
			due = retry
		}
		due = sooner(due, wake)
	}
	if p.unanswered {
		due = sooner(due, retry)
	}
	return e.finishPass(p.lease, p.repo, p.fingerprint, p.all, due, p.state.failures, p.resultsUnread, p.lending)
}

func (e *Evaluator) logMintFailure(log *slog.Logger, repo string, err error) {
	if errors.Is(err, githubapp.ErrNoChecksWrite) {
		e.noChecksWrite(log, repo)
		return
	}
	log.Error("dispatch: merge window: mint the repository's check token", "error", err)
}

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

func fingerprintOf(build string, s Snapshot) string {
	s.readAt = nil
	s.GitHubReadinessCompleteAt = nil
	if s.QueueCap == 0 {
		s.Queue, s.QueueUnread = nil, ""
	} else {
		queue := make([]QueueEntry, len(s.Queue))
		for k, entry := range s.Queue {
			queue[k] = QueueEntry{Number: entry.Number}
		}
		s.Queue = queue
	}
	s.PullRequests = slices.Clone(s.PullRequests)
	for k := range s.PullRequests {
		s.PullRequests[k].Rank.Priority = nil
		s.PullRequests[k].Labels = nil
		if observation := s.PullRequests[k].GitHubReadiness; observation != nil {
			observed := observation.inputEvidence()
			s.PullRequests[k].GitHubReadiness = &observed
		}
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

func BaseHeads(s Snapshot) map[string]string {
	return indexedBaseHeads(s.PullRequests, layersByHeadRef(s.PullRequests), s.DefaultBranch, s.BaseSHA)
}

func indexedBaseHeads(prs []PullRequest, layers map[string]int, defaultBranch, base string) map[string]string {
	heads := make(map[string]string, len(layers)+1)
	for ref, i := range layers {
		heads[ref] = prs[i].Head
	}
	if defaultBranch != "" {
		heads[defaultBranch] = base
	}
	return heads
}

func (e *Evaluator) ask(ctx context.Context, repo, token string, by time.Time, w *window, cost *passCost) (Answers, bool) {
	answers := Answers{}
	s := w.s
	if s.Unread != "" {
		return answers, true
	}
	groups := w.subjectSets()
	if len(groups) == 0 {
		return answers, true
	}
	memo := e.memo(repo, s.BaseSHA)
	total := 0
	counted := map[conflicts.Question]bool{}
	for _, g := range groups {
		for _, q := range g.questions {
			if !counted[q] {
				counted[q] = true
				total++
			}
			key := ConflictKey{Base: s.BaseSHA, Below: q.Below, Head: q.Head, Protected: q.Protected}
			if a, ok := memo.answers[key]; ok {
				answers[key] = a
			}
		}
	}
	needed := e.askSequence(repo, groups, func(q conflicts.Question) bool {
		_, ok := memo.answers[ConflictKey{Base: s.BaseSHA, Below: q.Below, Head: q.Head, Protected: q.Protected}]
		return ok
	})
	cost.questions = len(needed)
	cost.askBy = by
	var mu sync.Mutex
	var wg sync.WaitGroup
	slots := make(chan struct{}, requestsAtOnce)
	var sent []conflicts.Question
	passDeadline := func() bool { return errors.Is(context.Cause(ctx), errPassDeadline) }
	sendStop, requestCut := false, false
	for batch := range slices.Chunk(needed, questionsPerRequest) {
		if e.Worker == nil || token == "" {
			break
		}
		if ctx.Err() != nil {
			sendStop = passDeadline()
			break
		}
		select {
		case slots <- struct{}{}:
		case <-ctx.Done():
		}
		if ctx.Err() != nil {
			sendStop = passDeadline()
			break
		}
		if !e.clock().Now().Before(by.Add(-conflicts.DeadlineMargin)) {
			sendStop = true
			break
		}
		sent = append(sent, batch...)
		wg.Go(func() {
			defer func() { <-slots }()
			got, err := e.conflictAnswers(ctx, repo, token, s.BaseSHA, batch, by)
			cut := errors.Is(err, context.DeadlineExceeded) && passDeadline()
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				requestCut = requestCut || cut
				e.log().Warn("dispatch: merge window: ask the conflict worker", "repository", repo, "questions", len(batch), "error", err)
				return
			}
			for _, a := range got {
				answers[ConflictKey{Base: s.BaseSHA, Below: a.Question.Below, Head: a.Question.Head, Protected: a.Question.Protected}] = a
			}
		})
	}
	wg.Wait()
	memo.answers = Answers{}
	cost.failed = total
	for key, a := range answers {
		if answered(a) || staleStack(a) {
			memo.answers[key] = a
			cost.answered++
			cost.failed--
		}
	}
	e.served(repo, s.BaseSHA, groups, answers, sent, sendStop || requestCut)
	return answers, cost.failed == 0
}

// conflictAnswers asks the conflict worker batch at base, by deadline, and answers each answer
// that answers a question of batch, in its place, by the method this window reads; it logs the
// answers of another method, which it leaves out.
func (e *Evaluator) conflictAnswers(ctx context.Context, repo, token, base string, batch []conflicts.Question, deadline time.Time) ([]conflicts.Answer, error) {
	response, err := e.Worker.Conflicts(ctx, conflicts.Request{Repo: repo, FetchToken: token, Base: base, Questions: batch, Deadline: deadline})
	if err != nil {
		return nil, err
	}
	var answers []conflicts.Answer
	method, other := 0, 0
	for k, a := range response.Answers {
		if k >= len(batch) || a.Question != batch[k] {
			continue
		}
		if a.Method != conflicts.MethodVersion {
			method, other = a.Method, other+1
			continue
		}
		answers = append(answers, a)
	}
	if other > 0 {
		e.log().Warn("dispatch: merge window: the conflict worker answered by another method", "repository", repo,
			"answers", other, "worker_method", method, "method", conflicts.MethodVersion)
	}
	return answers, nil
}

type askState struct {
	pass       int
	lastServed map[int]int
	offset     map[int]int
	budget     int
	paced      bool
	head       int
	planned    map[int][]conflicts.Question
	turns      map[int]bool
}

func (e *Evaluator) askStateOf(repo string) *askState {
	if e.asks == nil {
		e.asks = map[string]*askState{}
	}
	st := e.asks[repo]
	if st == nil {
		st = &askState{lastServed: map[int]int{}, offset: map[int]int{}}
		e.asks[repo] = st
	}
	return st
}

func (e *Evaluator) askSequence(repo string, sets []subjectQuestions, known func(conflicts.Question) bool) []conflicts.Question {
	e.mu.Lock()
	defer e.mu.Unlock()
	st := e.askStateOf(repo)
	st.head, st.planned, st.turns = 0, map[int][]conflicts.Question{}, map[int]bool{}
	budget := questionsPerRequest
	if st.paced {
		budget = st.budget
	}
	left := budget
	var questions []conflicts.Question
	planned := map[conflicts.Question]bool{}
	add := func(number int, qs []conflicts.Question) {
		for _, q := range qs {
			if !planned[q] {
				planned[q] = true
				questions = append(questions, q)
				st.planned[number] = append(st.planned[number], q)
			}
		}
	}
	fresh := func(g subjectQuestions) []conflicts.Question {
		start := st.offset[g.number] % len(g.questions)
		var out []conflicts.Question
		for _, part := range [2][]conflicts.Question{g.questions[start:], g.questions[:start]} {
			for _, q := range part {
				if !planned[q] && !known(q) {
					out = append(out, q)
				}
			}
		}
		return out
	}
	var waited, rest []subjectQuestions
	for _, g := range sets {
		if !g.first || len(g.questions) > budget {
			rest = append(rest, g)
			continue
		}
		switch qs := fresh(g); {
		case len(qs) == 0:
		case len(qs) <= left:
			add(g.number, qs)
			st.turns[g.number] = true
			left -= len(qs)
		default:
			waited = append(waited, g)
		}
	}
	slices.SortStableFunc(rest, func(a, b subjectQuestions) int {
		return cmp.Compare(st.lastServed[a.number], st.lastServed[b.number])
	})
	room := left
	for _, g := range rest {
		qs := fresh(g)
		if len(qs) == 0 {
			continue
		}
		if st.head == 0 {
			st.head = g.number
		}
		switch {
		case len(qs) <= left:
			add(g.number, qs)
			st.turns[g.number] = true
			left -= len(qs)
		case len(qs) > room && room > 0 && g.number == st.head:
			add(g.number, qs)
			st.turns[g.number] = true
			left = 0
		default:
			waited = append(waited, g)
		}
	}
	for _, g := range waited {
		add(g.number, fresh(g))
	}
	return questions
}

func (e *Evaluator) served(repo, base string, sets []subjectQuestions, answers Answers, sent []conflicts.Question, deadline bool) {
	answeredAt := func(q conflicts.Question) bool {
		a, ok := answers[ConflictKey{Base: base, Below: q.Below, Head: q.Head, Protected: q.Protected}]
		return ok && !(a.Verdict == conflicts.VerdictError && strings.HasPrefix(a.Error, conflicts.LateAnswerPrefix))
	}
	wasSent := make(map[conflicts.Question]bool, len(sent))
	got := 0
	for _, q := range sent {
		wasSent[q] = true
		if a, ok := answers[ConflictKey{Base: base, Below: q.Below, Head: q.Head, Protected: q.Protected}]; ok && answered(a) {
			got++
		}
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	st := e.askStateOf(repo)
	st.pass++
	for _, g := range sets {
		brought := st.planned[g.number]
		sentOf := 0
		lastSent := conflicts.Question{}
		for _, q := range brought {
			if wasSent[q] {
				sentOf, lastSent = sentOf+1, q
			}
		}
		var turn bool
		switch {
		case !st.turns[g.number]:
			turn = !slices.ContainsFunc(g.questions, func(q conflicts.Question) bool { return !answeredAt(q) })
		case g.number == st.head:
			turn = sentOf > 0
		default:
			turn = sentOf == len(brought)
		}
		if turn {
			st.lastServed[g.number] = st.pass
		}
		if sentOf > 0 {
			st.offset[g.number] = (slices.Index(g.questions, lastSent) + 1) % len(g.questions)
		}
	}
	cut := deadline || slices.ContainsFunc(sent, func(q conflicts.Question) bool {
		a, ok := answers[ConflictKey{Base: base, Below: q.Below, Head: q.Head, Protected: q.Protected}]
		return ok && a.Verdict == conflicts.VerdictError && strings.HasPrefix(a.Error, conflicts.LateAnswerPrefix)
	})
	if cut {
		st.budget, st.paced = max(got, 1), true
	}
}
func (e *Evaluator) published(ctx context.Context, lease *pgxpool.Conn, repo string, s Snapshot) ([]string, error) {
	if s.QueueCap == 0 {
		return nil, nil
	}
	var heads []string
	for _, p := range s.PullRequests {
		if QueuePlaceUnread(p) {
			heads = append(heads, p.Head)
		}
	}
	if len(heads) == 0 {
		return nil, nil
	}
	// An older publisher could change a success to an unread title in an output patch.
	// Wait for journal recovery before using a success whose patch went unanswered.
	rows, err := lease.Query(ctx, `
		select v.head_sha from merge_window_verdicts v
		where v.repo = $1 and v.head_sha = any($2::text[]) and v.confirmed and v.conclusion = 'success'
			and not starts_with(v.title, $3)
			and not exists (
				select 1 from merge_window_post_attempts a
				where a.repo = v.repo and a.head_sha = v.head_sha and a.unresolved)
		order by v.head_sha`, repo, heads, legacyGiveWayPrefix)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

type verdictRow struct {
	id                         int64
	conclusion, title, summary string
	confirmed                  bool
	revision, appID            int64
	postedAt                   time.Time
}

const legacyGiveWayPrefix = "Could not judge, holds nothing: "

func (r verdictRow) legacyGiveWay() bool {
	return r.conclusion == "success" && strings.HasPrefix(r.title, legacyGiveWayPrefix)
}

type change struct {
	verdict  HeadVerdict
	summary  string
	create   bool
	reason   string
	capWait  bool
	row      verdictRow
	update   bool
	group    bool
	stay     bool
	revision int64
	current  func(context.Context, store.Queryer) (bool, error)

	revokes bool

	queuePosition int
}

func (c change) unreadRelabel() bool {
	return c.create && !c.revokes && c.row.confirmed && c.row.conclusion == "failure" &&
		c.verdict.Conclusion == unreadConclusion &&
		!strings.HasPrefix(c.row.title, queueCapPrefix) && !strings.HasPrefix(c.row.title, layerWaitPrefix)
}

func (c change) halfBound(named bool) bool {
	if c.group || c.verdict.mergeGroup() {
		return false
	}
	return c.unreadRelabel() || (!c.create && !c.update && !c.stay) || (named && c.create)
}

func writeOrder(a, b change, named bool) int {
	aHalf, bHalf := a.halfBound(named), b.halfBound(named)
	if order := falseFirst(aHalf, bHalf); order != 0 || !aHalf {
		return order
	}
	return a.row.postedAt.Compare(b.row.postedAt)
}

func (v HeadVerdict) mergeGroup() bool {
	return len(v.PullRequests) == 1 && v.PullRequests[0].Kind == MergeGroup
}

func (p *publication) groupPosition(head string) int {
	if p.groupPositions == nil {
		p.groupPositions = make(map[string]int, len(p.snapshot.Queue))
		for _, entry := range p.snapshot.Queue {
			if entry.Group == "" || entry.Position <= 0 {
				continue
			}
			if position := p.groupPositions[entry.Group]; position == 0 || entry.Position < position {
				p.groupPositions[entry.Group] = entry.Position
			}
		}
	}
	return p.groupPositions[head]
}

func createReason(row verdictRow, posted bool, conclusion string) string {
	switch {
	case !posted:
		return "no posted run"
	case row.conclusion != conclusion:
		return "conclusion changed"
	case !row.confirmed:
		return "posted run not confirmed"
	}
	return ""
}

func failureFirst(a, b change) int {
	return falseFirst(!a.holds(), !b.holds())
}

func (c change) holds() bool {
	return c.verdict.Conclusion != "success"
}

func (c change) clears() bool {
	return c.verdict.Conclusion == "success" && (c.row.conclusion == "failure" || c.row.conclusion == unreadConclusion)
}

func (v HeadVerdict) givesWay() bool {
	return len(v.PullRequests) > 0 && !slices.ContainsFunc(v.PullRequests, func(r PullRequestVerdict) bool { return r.Kind != GivesWay })
}

func summaryChanged(row verdictRow, summary, sum string) bool {
	if row.summary == sum {
		return false
	}
	previousFormat, hasNotice := strings.CutPrefix(summary, settlementNotice)
	return !hasNotice || row.summary != summarySHA(previousFormat)
}

func patchDue(row verdictRow, v HeadVerdict, sum string) bool {
	switch {
	case row.title != v.Title:
		return true
	case !summaryChanged(row, v.Summary, sum):
		return false
	}
	return row.summary == "" || !v.givesWay()
}

func falseFirst(a, b bool) int {
	switch {
	case a == b:
		return 0
	case a:
		return 1
	}
	return -1
}

func planPosts(verdicts []HeadVerdict, posted map[string]verdictRow, unread map[string]bool, stays map[string][]int) (creates, patches []change, kept, withheld, waiting int) {
	for _, v := range verdicts {
		row, ok := posted[v.Head]
		numbers := stays[v.Head]
		retain := v.Kept || len(numbers) > 0
		legacy := row.legacyGiveWay()
		if retain && !legacy {
			if !ok {
				withheld++
				continue
			}
			kept++
			if v.Kept {
				continue
			}
			stay := HeadVerdict{Head: v.Head, Conclusion: row.conclusion, Title: row.title, Summary: queueStaySummary(v, numbers)}
			if sum := summarySHA(stay.Summary); summaryChanged(row, stay.Summary, sum) {
				patches = append(patches, change{verdict: stay, summary: sum, row: row, stay: true})
			}
			continue
		}
		if retain && legacy && v.Conclusion == "success" && !slices.ContainsFunc(v.PullRequests, func(r PullRequestVerdict) bool {
			return r.Kind == Queued || r.Kind == MergeGroup
		}) {
			v.Conclusion = unreadConclusion
			n := 0
			if len(numbers) > 0 {
				n = numbers[0]
			} else if len(v.PullRequests) > 0 {
				n = v.PullRequests[0].Number
			}
			v.Title = fmt.Sprintf("%s#%d waits for its place in the merge queue", notJudgedPrefix, n)
			v.Summary = settlementNotice + "The previous check passed while the window could not judge this commit. The current queue place has not been confirmed."
		}
		if len(v.waitsFor) > 0 && !legacy {
			waiting++
			continue
		}
		if unread[v.Head] && v.Conclusion == "success" {
			continue
		}
		sum := summarySHA(v.Summary)
		switch reason := createReason(row, ok, v.Conclusion); {
		case reason != "":
			c := change{verdict: v, summary: sum, create: true, reason: reason, row: row}
			c.revokes = (row.conclusion == "success" || ok && !row.confirmed || unread[v.Head]) && c.holds()
			creates = append(creates, c)
		case patchDue(row, v, sum):
			capWait := slices.ContainsFunc(v.PullRequests, func(r PullRequestVerdict) bool { return r.Kind == WaitsForCap })
			patches = append(patches, change{verdict: v, summary: sum, capWait: capWait, row: row})
		}
	}
	return creates, patches, kept, withheld, waiting
}

func (p *publication) logPlan(verdicts []HeadVerdict, rows map[string]verdictRow) {
	if !p.log.Enabled(p.ctx, slog.LevelInfo) {
		return
	}
	creates, patches := p.creates, p.patches
	for _, v := range verdicts {
		row, recorded := rows[v.Head]
		plan := "defer"
		var planned HeadVerdict
		if recorded {
			plan = "keep"
		}
		switch {
		case len(creates) > 0 && creates[0].verdict.Head == v.Head:
			plan, planned, creates = "planned_create", creates[0].verdict, creates[1:]
		case len(patches) > 0 && patches[0].verdict.Head == v.Head:
			plan, planned, patches = "planned_patch", patches[0].verdict, patches[1:]
		}
		group := v.mergeGroup()
		log := p.log
		if group {
			log = log.With("queue_position", p.groupPosition(v.Head))
		}
		log.Info("dispatch: merge window: computed the check-run plan", "head", v.Head,
			"conclusion", v.Conclusion, "title", v.Title, "group", group, "plan", plan, "kept", v.Kept, "waits_for", v.waitsFor,
			"planned_conclusion", planned.Conclusion, "planned_title", planned.Title,
			"posted_verdicts_read", rows != nil, "recorded_check_run_id", row.id,
			"recorded_conclusion", row.conclusion, "recorded_title", row.title, "recorded_confirmed", row.confirmed)
	}
}

func (e *Evaluator) plan(p *publication, verdicts []HeadVerdict, stays map[string][]int, reads *publicationReadBudget) bool {
	rows, err := p.journal.readVerdicts(p.ctx, p.lease, p.repo, 0, nil)
	if err != nil {
		p.log.Error("dispatch: merge window: read the posted verdicts", "error", err)
		p.logPlan(verdicts, nil)
		return false
	}
	p.heads = make([]string, len(verdicts))
	for k, v := range verdicts {
		p.heads[k] = v.Head
	}
	held := func() string {
		if e.renew(p); p.stopped {
			return ""
		}
		return p.token
	}
	unread, observed := p.journal.observePublications(e, p.ctx, p.lease, p.repo, p.owner, p.name, held, p.heads, rows, p.now, reads)
	p.all = p.all && observed
	p.creates, p.patches, p.cost.kept, p.cost.withheld, p.cost.waiting = planPosts(verdicts, rows, unread, stays)
	p.left = len(p.creates) + len(p.patches)
	p.logPlan(verdicts, rows)
	return true
}

func comparePosts(a, b change) int {
	aGroup, bGroup := a.verdict.mergeGroup(), b.verdict.mergeGroup()
	if order := falseFirst(!aGroup, !bGroup); order != 0 {
		return order
	}
	if aGroup && bGroup {
		return cmp.Or(falseFirst(a.queuePosition == 0, b.queuePosition == 0), cmp.Compare(a.queuePosition, b.queuePosition))
	}
	return cmp.Or(falseFirst(!a.clears(), !b.clears()), postOrder(a.verdict.Rank, b.verdict.Rank))
}

type publicationPost struct {
	publication *publication
	create      change
}

func installationOrder(pubs []*publication) []publicationPost {
	var frees, holds []publicationPost
	for _, p := range pubs {
		for _, c := range p.creates {
			if c.unreadRelabel() {
				continue
			}
			if c.verdict.mergeGroup() {
				c.queuePosition = p.groupPosition(c.verdict.Head)
			}
			if c.holds() {
				holds = append(holds, publicationPost{publication: p, create: c})
			} else {
				frees = append(frees, publicationPost{publication: p, create: c})
			}
		}
	}
	byOrder := func(a, b publicationPost) int {
		return cmp.Or(comparePosts(a.create, b.create), strings.Compare(a.publication.repo, b.publication.repo),
			strings.Compare(a.create.verdict.Head, b.create.verdict.Head))
	}
	slices.SortFunc(frees, byOrder)
	slices.SortFunc(holds, byOrder)
	order := make([]publicationPost, 0, len(frees)+len(holds))
	freeing := make(map[*publication]bool, len(pubs))
	for _, f := range frees {
		if !freeing[f.publication] {
			freeing[f.publication] = true
			for _, h := range holds {
				if h.publication == f.publication && h.create.revokes {
					order = append(order, h)
				}
			}
		}
		order = append(order, f)
	}
	for _, h := range holds {
		if !h.create.revokes || !freeing[h.publication] {
			order = append(order, h)
		}
	}
	return order
}

func (e *Evaluator) publish(pubs []*publication) {
	for _, x := range installationOrder(pubs) {
		p := x.publication
		if e.renew(p); p.stopped {
			continue
		}
		e.post(p, x.create)
		if !p.capped {
			continue
		}
		for _, other := range pubs {
			if !other.stopped && other.left > 0 {
				other.cost.deferred += other.left
				other.stop(p.due)
			}
		}
	}
}

func (e *Evaluator) patch(publications []*publication) {
	type pending struct {
		p *publication
		c change
	}
	var all []pending
	for _, p := range publications {
		for _, c := range p.creates {
			if c.unreadRelabel() {
				all = append(all, pending{p, c})
			}
		}
		for _, c := range p.patches {
			all = append(all, pending{p, c})
		}
	}
	slices.SortStableFunc(all, func(a, b pending) int {
		if order := writeOrder(a.c, b.c, a.p.journal.named()); order != 0 {
			return order
		}
		if a.c.capWait != b.c.capWait {
			return falseFirst(a.c.capWait, b.c.capWait)
		}
		return cmp.Or(failureFirst(a.c, b.c), cmp.Compare(a.p.order, b.p.order), strings.Compare(a.c.verdict.Head, b.c.verdict.Head))
	})
	for _, x := range all {
		if e.renew(x.p); !x.p.stopped {
			e.post(x.p, x.c)
		}
	}
}

func (e *Evaluator) renew(p *publication) {
	if p.stopped {
		return
	}
	// The verdicts are of the main the pass loaded (member.loadedBase): where a push of the default
	// branch moved it since, the publication stops, and the next pass judges the new main.
	switch base, err := repositoryBase(p.ctx, p.lease, p.repo); {
	case err != nil:
		p.log.Error("dispatch: merge window: read the head of the default branch before a check write", "error", err)
		p.stop(time.Time{})
		return
	case base != p.loadedBase:
		p.log.Info("dispatch: merge window: the default branch moved before the pass published; judging again", "base", base)
		p.stop(e.clock().Now())
		return
	}
	if token := e.cachedRepoToken(p.repo, &e.checkTokens); token != "" {
		p.token = token
		return
	}
	e.mu.Lock()
	failed := e.mintFailures[p.repo]
	e.mu.Unlock()
	switch now := e.clock().Now(); {
	case now.Before(p.state.mintRetryAt):
	case now.Before(failed.until):
		p.state.mintRetryAt = failed.until
	default:
		if e.mintCheckToken(p.lease, p.member, failed.tries); p.mintErr == nil {
			return
		}
		e.logMintFailure(p.log, p.repo, p.mintErr)
	}
	p.stop(p.state.mintRetryAt)
}

func (e *Evaluator) post(p *publication, c change) {
	ctx, lease, log, repo := p.ctx, p.lease, p.log, p.repo
	j := p.journal
	group := c.group || c.verdict.mergeGroup()
	log = log.With("head", c.verdict.Head, "create", c.create, "conclusion", c.verdict.Conclusion,
		"title", c.verdict.Title, "group", group)
	if group && !j.named() {
		log = log.With("queue_position", p.groupPosition(c.verdict.Head))
	}
	perMinute, perHour := PostsPerMinute, PostsPerHour
	if c.halfBound(j.named()) {
		perMinute, perHour = CapWaitPostsPerMinute, CapWaitPostsPerHour
	}
	clk := e.clock()
	reservedAt := clk.Now()
	reservation, due, spent, err := j.reserveCheckWrite(ctx, e.Pool, e.GitHub.TokenScope(p.token), &reservedAt, perMinute, perHour)
	if err != nil {
		log.Error(j.logPrefix+" reserve a check-write attempt", "error", err)
		p.stop(time.Time{})
		return
	}
	if reservation == 0 {
		log.Info(j.logPrefix+" check-write budget refused", "retry_at", due,
			"minute_attempts", spent.minute, "hour_attempts", spent.hour)
		p.cost.deferred += p.left
		p.capped = true
		p.stop(due)
		return
	}
	p.left--
	holdsHead := j.named() || (c.create && c.verdict.Conclusion == "success")
	var hold time.Time
	if holdsHead {
		hold = reservedAt.Add(createHeld)
	}
	invalidate := c.update || (c.create && !j.named())
	if err := j.beginPublication(ctx, lease, reservation, repo, c.verdict.Head, c.create, invalidate, hold); err != nil {
		_, _ = j.exec(ctx, e.Pool, `delete from merge_window_post_attempts where id=$1/*check*/`, reservation)
		log.Error(j.logPrefix+" journal the check-write intent", "error", err)
		p.stop(time.Time{})
		return
	}
	if j.named() && c.verdict.Conclusion == "success" {
		current, err := c.current(ctx, lease)
		if err != nil || !current {
			restoreErr := j.cancelUnsent(lease, reservation, invalidate, c.row.confirmed)
			if err != nil || restoreErr != nil {
				p.err = errors.Join(err, restoreErr)
				p.stop(time.Time{})
			} else {
				p.superseded++
			}
			return
		}
	}
	send, cancel := clk.WithDeadline(ctx, reservedAt.Add(postSendBy))
	id := c.row.id
	if c.create {
		id, err = e.GitHub.CreateCheckRun(send, p.token, p.owner, p.name, githubapp.CheckRunPost{
			Name: j.checkName, HeadSHA: c.verdict.Head, Conclusion: c.verdict.Conclusion,
			Title: c.verdict.Title, Summary: c.verdict.Summary, ExternalID: createExternalID(c.verdict.Head, reservation),
		})
	} else if c.update {
		err = e.GitHub.CompleteCheckRun(send, p.token, p.owner, p.name, id, c.verdict.Conclusion, c.verdict.Title, c.verdict.Summary)
	} else {
		err = e.GitHub.UpdateCheckRunOutput(send, p.token, p.owner, p.name, id, c.verdict.Title, c.verdict.Summary)
	}
	cancel()
	at := clk.Now()
	limited, isLimited := githubapp.AsRateLimit(err)
	if isLimited && limited.Held {
		if _, releaseErr := j.exec(ctx, e.Pool, `delete from merge_window_post_attempts where id = $1/*check*/`, reservation); releaseErr != nil {
			log.Error(j.logPrefix+" release an unsent attempt", "error", releaseErr)
		}
	}
	var status *githubapp.StatusError
	hasStatus := !isLimited && errors.As(err, &status)
	refused := isLimited || (hasStatus && status.Status < 500 && status.Status != http.StatusRequestTimeout)
	if err != nil && refused {
		if restoreErr := j.refusePublication(ctx, lease, reservation, repo, c.verdict.Head, invalidate, c.row.confirmed); restoreErr != nil {
			log.Error(j.logPrefix+" record a refused check write", "error", restoreErr)
		}
	} else if err != nil && holdsHead {
		if _, holdErr := j.exec(ctx, lease, `update merge_window_post_attempts set success_held_until=$2, observe_after=$2
			where id=$1 and unresolved and received_run_id=0/*check*/`, reservation, at.Add(createLands)); holdErr != nil {
			log.Error(j.logPrefix+" hold the head of a lost create", "error", holdErr)
		}
	}
	if err != nil {
		p.cost.refused++
		p.all = false
		log.Error(j.logPrefix+" post the check run", "error", err)
		switch {
		case isLimited:
			p.stop(at.Add(limited.Wait))
		case hasStatus && status.Status == 401:
			e.mu.Lock()
			if e.checkTokens[repo].value == p.token {
				delete(e.checkTokens, repo)
			}
			e.mu.Unlock()
			p.stop(time.Time{})
		case hasStatus && !c.create && status.Status == 403 && strings.HasPrefix(status.Message(), "Invalid app_id"):
			run, readErr := e.GitHub.CheckRun(ctx, p.token, p.owner, p.name, id)
			var appID int64
			var appErr error
			if readErr == nil {
				appID, _, appErr = e.GitHub.AppIdentity(ctx)
			}
			if readErr == nil && appErr == nil && appID > 0 && run.AppID > 0 && run.AppID != appID {
				tag, deleteErr := j.exec(ctx, lease, `delete from merge_window_verdicts where repo = $1 and head_sha = $2 and check_run_id = $3/*check*/`, repo, c.verdict.Head, id)
				if deleteErr != nil {
					log.Error(j.logPrefix+" forget a run owned by another App", "check_run", id, "run_app_id", run.AppID, "app_id", appID, "error", deleteErr)
				} else if tag.RowsAffected() > 0 {
					log.Info(j.logPrefix+" forget a run owned by another App", "check_run", id, "run_app_id", run.AppID, "app_id", appID)
				}
			} else {
				log.Info(j.logPrefix+" retain a refused run", "check_run", id, "run_app_id", run.AppID, "app_id", appID, "error", errors.Join(readErr, appErr))
			}
		case hasStatus && !c.create && (status.Status == 404 || status.Status == 410):
			if _, err := j.exec(ctx, lease, `delete from merge_window_verdicts where repo = $1 and head_sha = $2/*check*/`, repo, c.verdict.Head); err != nil {
				log.Error(j.logPrefix+" forget a run GitHub refused to patch", "error", err)
			}
		}
		return
	}
	if c.create {
		log.Info(j.logPrefix+" create a check run", "reason", c.reason, "check_run", id)
	}
	row := verdictRow{id: id, conclusion: c.verdict.Conclusion, title: c.verdict.Title, summary: c.summary,
		postedAt: at, confirmed: c.create || c.update || c.row.confirmed, revision: c.revision, appID: p.appID}
	if err := j.confirmPublication(ctx, lease, reservation, repo, c.verdict.Head, row); err != nil {
		j.publicationReceipt(e, reservation, id)
		p.all = false
		log.Error(j.logPrefix+" record the posted check run", "error", err)
		return
	}
	log.Info(j.logPrefix+" posted the check run", "check_run_id", id)
	if c.create {
		p.cost.created++
	} else if c.update {
		p.updated++
	} else {
		p.cost.patched++
	}
}

func summarySHA(summary string) string {
	sum := sha256.Sum256([]byte(summary))
	return hex.EncodeToString(sum[:])
}

func (j publicationJournal) readVerdicts(ctx context.Context, lease *pgxpool.Conn, repo string, appID int64, heads []string) (map[string]verdictRow, error) {
	if j.named() {
		return j.readNamedVerdicts(ctx, lease, repo, appID, heads)
	}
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
