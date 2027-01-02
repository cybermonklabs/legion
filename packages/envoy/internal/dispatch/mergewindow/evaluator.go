package mergewindow

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"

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
	createLands           = GitHubWorks + GitHubClockSkew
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

// GitHubWorks is the time GitHub may take to apply a write after it is sent.
const GitHubWorks = 10 * time.Second

// CheckCreateSettledAfter is the interval before a complete check-run listing can settle a lost create.
const CheckCreateSettledAfter = 2 * time.Minute

const _ = uint64(CheckCreateSettledAfter - postSendBy - GitHubWorks - GitHubClockSkew)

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
	namedApp         int64
	noLabelWriter    sync.Once
	lendingTold      map[string]bool
	ownEvents        *events.Broker
}

//carry:part pass_members.go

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
	heads, questions, answered, failed  int
	informing, informed                 int
	refreshing, refreshed               int
	created, patched, deferred, refused int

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

//carry:part pass_members.go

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

//carry:part pass_members.go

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
	decisionErr := e.decide(ctx, lease, m.repo, m.fingerprint, decisions, m.undecided, decisionAt, evaluation.Judgement)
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
	p := &publication{member: m, lease: lease, appID: e.GitHub.AppID(), all: asked && peerErr == nil && (s.Bot == nil || s.Bot.Unread == ""), unanswered: !asked, lending: w.stackLending(), journal: windowJournal, factWake: factWake, resultsUnread: resultsUnread}
	p.refresh = func() time.Time {
		_, wake := e.inform(m.ctx, m.repo, fetch, e.clock().Now().Add(informTimeout), w, &m.cost, true)
		return wake
	}
	if !e.plan(p, verdicts, queueStays(s), reads) {
		return nil, settle(time.Time{})
	}
	if p.appID == 0 && p.left > 0 {
		var err error
		if p.appID, err = e.readAppID(m.ctx, reads); err != nil {
			log.Error("dispatch: merge window: read the App's id", "error", err)
		}
	}
	return p, time.Time{}
}

func (e *Evaluator) readAppID(ctx context.Context, reads *publicationReadBudget) (int64, error) {
	if reads.appID == 0 {
		e.mu.Lock()
		reads.appID = e.namedApp
		e.mu.Unlock()
	}
	if reads.appID != 0 {
		return reads.appID, nil
	}
	if err := reads.take(); err != nil {
		return 0, err
	}
	id, _, err := e.GitHub.AppIdentity(ctx)
	if err != nil {
		return 0, err
	}
	reads.appID = id
	e.mu.Lock()
	e.namedApp = id
	e.mu.Unlock()
	return id, nil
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
		if _, err := p.lease.Exec(p.ctx, `delete from check_run_verdicts where repo = $1 and check_name = $4 and not (head_sha = any($2::text[])) and posted_at < $3`,
			p.repo, p.heads, p.now.Add(-verdictRowLife), p.journal.checkName); err != nil {
			p.log.Error("dispatch: merge window: prune the posted verdicts", "error", err)
		}
		if _, err := p.lease.Exec(p.ctx, `delete from check_run_post_attempts a where a.repo=$1 and a.check_name=$4 and a.unresolved
			and not (a.head_sha=any($2::text[])) and a.attempted_at<$3
			and not exists (select 1 from check_run_verdicts v where v.repo=a.repo and v.head_sha=a.head_sha and v.check_name=a.check_name)`,
			p.repo, p.heads, p.now.Add(-verdictRowLife), p.journal.checkName); err != nil {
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

//carry:part pass_members.go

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

//carry:part conflict_answers.go

//carry:part post_plan.go

//carry:part post_verdicts.go

//carry:part post_plan.go
