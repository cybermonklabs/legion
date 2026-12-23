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
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/buildversion"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/dispatch/deliveryrank"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	// PassInterval is the longest the evaluator goes without a pass.
	PassInterval = 5 * time.Minute
	// The merge window's check-write attempts share these rolling installation bounds, below
	// GitHub's secondary limits on content-generating requests, "no more than 80 ... per minute and
	// no more than 500 ... per hour"
	// (https://docs.github.com/en/rest/using-the-rest-api/rate-limits-for-the-rest-api#about-secondary-rate-limits).
	// Measured on 2026-12-19 and 2026-12-20 (INFRA-7964): the window's check runs were the only
	// content-generating requests Dispatch made on the installations of cybermonklabs/legion and
	// theorem-labs/agent-infra in 25 hours, and those installations posted 395 to 400 in 13 and 18
	// of those hours, against the earlier bound of 400, with posts still refused. 480 leaves 20 an
	// hour below GitHub's limit for writes no count saw. The bounds also hold the merge bot's check
	// posts (ReserveCheckWrite), which reserve under broker:GITHUB_DISPATCH_CHECKS on App 5341240's
	// installation and so move from 400 to 480 an hour too: the bot posts one check for each head of
	// a unit it lands, a failure for each layer it does not merge and one for each head it sweeps,
	// a count bounded by the groups it lands and far below either bound, so the raise adds nothing
	// to that installation's writes, whose force-cancels (11 in the same 25 hours) and merges
	// reserve nothing.
	PostsPerMinute = 60
	PostsPerHour   = 480
	// A patch of the numbers of a wait for the queue cap reserves an attempt only while the
	// installation's attempts of the last minute and of the last hour are fewer than these, half of
	// each bound: such patches never spend the other half, which creates and every other patch keep
	// whatever the backlog of waits.
	CapWaitPostsPerMinute = PostsPerMinute / 2
	CapWaitPostsPerHour   = PostsPerHour / 2
	// postSendBy bounds each post's request from its reservation (merge_window_post_attempts'
	// attempted_at): post sends the request under a context that ends then, so the client sends
	// nothing of an attempt's write later. It is well past githubapp.RequestTimeout, the client's own
	// bound on a request, so it ends only a request sent long after its reservation.
	postSendBy = time.Minute
	// postSettled is how long after its reservation a complete read of the head settles an attempt
	// (observePublications): postSendBy, then the ten seconds GitHub documents it works on a request
	// at most (githubWorks), and room for two replicas' clocks. The read is taken as GitHub's last
	// word on the write; a request a network held past that is not seen. It is less than
	// PassInterval, so the read that follows one too early to settle an attempt settles it.
	postSettled = 2 * time.Minute
	// githubWorks is the longest GitHub works on a request: it ends one it has spent ten seconds on
	// (https://docs.github.com/en/rest/using-the-rest-api/troubleshooting-the-rest-api).
	githubWorks = 10 * time.Second
	// clockSkew is room for the clocks of two replicas.
	clockSkew = 5 * time.Second
	// createLands is how long after its answer was lost a create of a success may still become a
	// run at GitHub, where the answer came back before GitHub's work ended, as a hop's 5xx or 408
	// or a reset connection can. Until then post holds the head (success_held_until), which holds
	// back only a new success there (planPosts), so a second success does not race GitHub's work
	// on the first.
	createLands = githubWorks + clockSkew
	// createHeld is the longest after its reservation that a create can still become a run at
	// GitHub: its send ends postSendBy after the reservation, and GitHub's work createLands after
	// that. post holds the head of a create of a success until then from before it sends it.
	createHeld = postSendBy + createLands
	// questionsPerRequest is the most questions one request to the worker carries, its own bound.
	questionsPerRequest = 64
	// requestsAtOnce is the most requests to the worker one repository's pass has open at once.
	requestsAtOnce = 4
	// askTimeout bounds the worker's work of one repository's pass, every question, the worker's
	// cold start included, from the moment judge makes the worker's context.
	askTimeout = 5 * time.Minute
	// verdictRowLife is how long a posted verdict of a head the window no longer judges is kept.
	verdictRowLife = 7 * 24 * time.Hour
	// verdictRules names the rules a pass judges and posts by: Evaluate and its holds by effective
	// rank alone, Ready and its approval source by repository (review or check mode),
	// CompareRank and the delivery rank BuildSnapshot gives each pull request, the queue cap and
	// the check run's copy, and what a pass stores beside its posts, the stack lending
	// (window.stackLending). Raise it on any change to them: a completed input of other rules is
	// judged again once, so each repository stores what this build computes. A stamped build is a
	// new identity at each release on its own (Evaluator.Build); an unstamped one, a test's or a
	// build from a changed checkout, has only this and conflicts.MethodVersion to tell it apart.
	verdictRules = 21
)

// A settling read must start after the last moment a write is sent and GitHub's work on it ends,
// with room for clocks: a postSettled shorter than that does not compile.
const _ = uint64(postSettled - postSendBy - githubWorks - clockSkew)

// connectionBuild is this binary's build, read once: the commit the image build stamps.
var connectionBuild = sync.OnceValue(buildversion.ConnectionBuild)

// errPassDeadline is the cause a pass's worker context carries when its own deadline, askTimeout
// after judge makes it, ends it (judge). Only a context whose cause it is was ended by the pass's
// deadline: a parent's cancellation or a parent's deadline ends it with the parent's cause, and a
// request's own transport timeout does not end it at all (ask).
var errPassDeadline = errors.New("merge window: the pass's deadline")

// Evaluator is the merge window's evaluator: each pass loads each repository's snapshot (Load,
// delivery.Attributor.LoadWindowSnapshot in the server), asks the conflict worker the questions the
// verdicts need, and posts the merge-window check run to each head whose verdict changed.
type Evaluator struct {
	Pool   *store.Pool
	Load   func(ctx context.Context, repo string, now time.Time) (Snapshot, error)
	GitHub *githubapp.Client
	Worker *conflicts.Client
	Repos  []string
	// ClaimRepos uses explicit issue claims for decision journal rows in these repositories.
	ClaimRepos []string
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
	// OnEvaluation, when set, is called once for each repository whose snapshot a pass evaluates
	// (judge), inside the lease merge-window, right after the evaluation and before the pass plans
	// or posts any check run of the repository: with the pass's context for the repository, the
	// repository, the snapshot as the pass judged it and that snapshot's evaluation. A pass that
	// evaluates no repository calls it for none. The pass waits for it, so a call that waits on
	// GitHub delays every post of the pass. It is the merge bot's seam (package mergebot, which
	// imports this one); this package imports nothing of the bot.
	OnEvaluation func(ctx context.Context, repo string, s Snapshot, e Evaluation)
	// WantsJudgement requests bot metadata for enabled bot repositories.
	// Nil requests none. Allocation failure still delivers the evaluation with
	// zero metadata and never suppresses the window's own publication.
	WantsJudgement func(repo string) bool
	// OnPass records lease activity for each repository, even when its input is
	// unchanged and no judgement is needed. Like OnEvaluation, it must not do I/O.
	OnPass func(ctx context.Context, repo string)
	// Bot is the merge bot's view (BotView), read for a repository whose bot mode is not off: its
	// facts with each snapshot, and whether it would take each pull request that could hold others
	// by rank. Nil reads no bot, as for a repository whose bot is off.
	Bot BotView
	// Events appends and publishes the merge_window.stack_lending_changed of each completed pass
	// that changes a repository's stack lending (storeStackLending). Nil appends through a broker
	// of the evaluator's own, which no reader in the process subscribes to: the outbox still
	// publishes each event it appends, from the log.
	Events  *events.Broker
	leaseMu sync.Mutex

	mu               sync.Mutex
	fetchTokens      map[string]repositoryToken
	checkTokens      map[string]repositoryToken
	permissionLogged map[string]bool
	work             map[string]*workerMemo
	// asks is, by repository, what its passes keep to order the next one's questions (askState); a
	// base move keeps it, since it says which subjects the passes served, not what they answered.
	asks map[string]*askState
	// mintFailures bounds failed check-token mints, their installation lookup included, within
	// this replica.
	mintFailures map[string]mintFailure
	// botInputs is the last usable input this process delivered to each bot.
	// Another replica completing an input does not refresh this process's bot.
	botInputs map[string]string
	// lendingTold is each repository whose stack lending this process has appended an event of
	// since it started, so its first completed pass appends the lending whether or not it changed.
	lendingTold map[string]bool
	// ownEvents is the broker of Events' nil.
	ownEvents *events.Broker
}

func (e *Evaluator) needsInputJudgement(repo, input string) bool {
	if e.OnEvaluation == nil || e.WantsJudgement == nil || !e.WantsJudgement(repo) {
		return false
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.botInputs[repo] != input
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
	duty.RunWoken(ctx, duty.WokenLoop{Logger: e.Log, Wake: wake, MinGap: 2 * time.Second, Clock: e.Clock,
		Pass: func(ctx context.Context) time.Time {
			next := e.clock().Now().Add(duty.Jittered(2 * time.Second))
			e.WindowPass(ctx, gate, func(ctx context.Context) { next = e.pass(ctx, gate.conn) })
			return next
		}})
}

// Pass judges and posts every repository once, and answers when the next pass is due: PassInterval
// from now, or sooner, at the moment a repository gives way, at a repository's retry time, or when
// the bound of PostsPerMinute left a verdict to post.
func (e *Evaluator) Pass(ctx context.Context) time.Time {
	next := e.clock().Now().Add(2 * time.Second)
	// The journal uses the exact session holding this gate. Losing the advisory-lock
	// session cannot turn a later pooled connection into authority to finish this pass.
	gate := &publicationLease{Leases: e.Pool}
	e.WindowPass(ctx, gate, func(ctx context.Context) { next = e.pass(ctx, gate.conn) })
	return next
}

// WindowPass takes the process guard before acquiring the shared merge-window lease.
func (e *Evaluator) WindowPass(ctx context.Context, leases duty.Leases, pass func(context.Context)) bool {
	if !e.leaseMu.TryLock() {
		return false
	}
	defer e.leaseMu.Unlock()
	return duty.Exclusive(ctx, e.log(), leases, "merge-window", time.Time{}, 0, pass)
}

// LeasedPass runs one step of the merge bot's landing under the same reservation, so no window
// pass judges the repository while the bot merges, and bounds the bot's occupancy.
func (e *Evaluator) LeasedPass(ctx context.Context, leases duty.Leases, pass func(context.Context) error) (bool, error) {
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	if !e.leaseMu.TryLock() {
		return false, nil
	}
	defer e.leaseMu.Unlock()
	var err error
	ran := duty.Exclusive(ctx, e.log(), leases, "merge-window", time.Time{}, 0, func(ctx context.Context) {
		err = pass(ctx)
	})
	if err == nil && ctx.Err() != nil {
		err = ctx.Err()
	}
	return ran, err
}

// pass judges every repository that is due once, posts the new runs of each installation as its
// repositories are judged (publish), then posts every repository's patches (patch), so every
// create of every repository posts before any patch, and then ends each repository's pass (end).
// An installation's creates wait for its own repositories and for the installations judged before
// it in the pass. A repository that is current, held or unread is not judged, and holds back no
// post of another: the window judges each repository from its own snapshot alone, so a hold of
// one repository never stands for a pull request of another, and its posts go in the order of
// installationOrder when it is planned.
func (e *Evaluator) pass(ctx context.Context, lease *pgxpool.Conn) time.Time {
	ctx = githubrate.WithCaller(ctx, GitHubCaller)
	next := e.clock().Now().Add(PassInterval)
	// The changes Dispatch recorded since the last pass become journal rows before any repository
	// reads its undecided rows, so this pass decides them.
	if _, err := lease.Exec(ctx, `select merge_window_journal_claimed_dispatch_changes($1::text[])`, e.ClaimRepos); err != nil {
		e.log().Error("dispatch: merge window: journal Dispatch's recorded changes", "error", err)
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
	groups := e.installations(lease, members)
	for _, m := range members {
		next = sooner(next, m.wake)
	}
	var publications []*publication
	for _, group := range groups {
		var planned []*publication
		for _, m := range group.members {
			p, due := e.judge(lease, m, &reads)
			if p == nil {
				next = sooner(next, due)
				continue
			}
			planned = append(planned, p)
		}
		e.publish(planned)
		publications = append(publications, planned...)
	}
	e.patch(publications)
	for _, p := range publications {
		next = sooner(next, e.end(p))
	}
	return next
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
	heads, questions, answered, failed  int
	created, patched, deferred, refused int

	// kept counts the heads that kept their published run, for a queue stay or for the cap's keep
	// (HeadVerdict.Kept), withheld those either left with no run because none was published there.
	kept, withheld int

	// askBy is the deadline each of the pass's conflict requests carries (judge's askBy), zero
	// where the pass asked nothing: the worker logs it beside each request it answers, so a request
	// is read against its own pass.
	askBy time.Time

	// againstHeld counts the queue's entries clients put in against a held verdict
	// (QueueEntry.AgainstHeld), and admissions is the admission list the pass judged
	// (admissionLog).
	againstHeld int
	admissions  []string

	requests githubapp.RequestCounter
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
// QueueCaps gives the repository, the one place the setting's value reaches a pass, and the merge
// bot's facts of it (BotView.Facts). Facts it could not read make the bot's facts unread as a
// whole, which no fact of the snapshot's can stand in for.
func (e *Evaluator) snapshot(ctx context.Context, repo string, now time.Time) (Snapshot, error) {
	s, err := e.Load(ctx, repo, now)
	if err != nil {
		return Snapshot{}, err
	}
	s = e.QueueCaps.Apply(s)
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

// classification is what classify found of a repository before the pass judges it.
type classification int

const (
	// classUnread: its snapshot or its pass state could not be read, so the pass cannot tell
	// whether a retry backoff holds it.
	classUnread classification = iota
	// classCurrent: its completed input stands, so the pass has nothing to judge.
	classCurrent
	// classHeld: a same-input publication retry or a check-token mint backoff holds it.
	classHeld
	// classDue: the pass must judge it.
	classDue
)

// member is what the pass knows of one repository before judging it, and what its pass line reports.
type member struct {
	repo, owner, name string
	// order is the repository's place in Repos.
	order int
	// token is a cached or newly minted check token; mintErr is a due repository's mint failure,
	// or the refusal of its renewal before its patches (renew).
	token   string
	mintErr error
	log     *slog.Logger
	// ctx is the pass's context with cost's request observer, which every GitHub call of the
	// repository runs on: installation lookups, token mints, check-run writes, and, through
	// observePublications' read context, the App identity read and the check-run reads.
	ctx  context.Context
	cost passCost
	// unread is the snapshot's Unread once the pass loaded it, for the pass line.
	unread string

	// class is what classify found, from the snapshot it read at now, the repository's pass state
	// (its failures zero where its pending input is another) and the snapshot's fingerprint. wake
	// is the earliest moment the repository needs a pass short of what its judgement answers: the
	// moment it gives way (giveWayAt), or sooner, its retry time.
	class       classification
	now         time.Time
	snapshot    Snapshot
	state       passState
	fingerprint string
	wake        time.Time
	// mintGiveWaySince is the start of the unread gap whose one give-way mint this pass may still
	// make, and the zero time where that mint is spent or not wanted.
	mintGiveWaySince time.Time
	// undecided is the decision journal's rows of the repository no pass had decided when
	// classify began, before it read the snapshot (Evaluator.undecided); fill is whether this pass
	// fills them from the decisions recorded of the input it read, which did not change
	// (fillDecided), rather than judging.
	undecided []int64
	fill      bool
}

// logPass writes m's pass line: what the pass did of the repository, and every GitHub request it
// made for it.
func (m *member) logPass() {
	cost := &m.cost
	m.log.Info("dispatch: merge window pass", "heads", cost.heads, "questions", cost.questions, "answered", cost.answered,
		"unanswered", cost.failed, "created", cost.created, "patched", cost.patched, "deferred", cost.deferred,
		"refused", cost.refused, "queue_stays_kept", cost.kept,
		"queue_stays_withheld", cost.withheld, "queue_entries", len(m.snapshot.Queue), "queue_cap", m.snapshot.QueueCap,
		"queue_entries_against_held", cost.againstHeld, "admissions", cost.admissions,
		"github_unread", m.unread, "requests", cost.requests.Counts(), "ask_by", cost.askBy.UTC().Format(time.RFC3339Nano))
}

// logIfCalled writes the pass line of a repository whose pass ends before it is planned only where
// the pass called GitHub for it, so every request is in a line and a repository skipped whole
// writes none.
func (m *member) logIfCalled() {
	if len(m.cost.requests.Counts()) > 0 {
		m.logPass()
	}
}

// installationGroup is the due repositories of one App installation in a pass, in Repos order,
// which share its post bounds; or one due repository with no check token.
type installationGroup struct {
	installation string
	members      []*member
}

// mintFailure bounds a failed check-token mint until its retry time. tries counts consecutive
// failures.
type mintFailure struct {
	err   error
	until time.Time
	tries int
}

// boundMintFailure records one deadline after the refusal returns: GitHub's named wait, or the
// pass backoff when it names none. Changing input never extends a remembered deadline.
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

// installations groups the due repositories in Repos order by the App installation of their check
// token, minting each one's token first where none is cached. A due repository left with no token,
// whose mint failed or waits out its backoff, is a group of its own: its judgement settles it, and
// it posts nothing. A current, held or unread repository is in no group: it is not judged, and
// its installation is not read.
func (e *Evaluator) installations(lease *pgxpool.Conn, members []*member) []installationGroup {
	var groups []installationGroup
	index := map[string]int{}
	for _, m := range members {
		if m.class != classDue {
			continue
		}
		e.mu.Lock()
		failed := e.mintFailures[m.repo]
		e.mu.Unlock()
		switch {
		case !strings.Contains(m.repo, "/"):
			m.mintErr = errors.New("the repository is not owner/name")
		case m.token != "":
		case e.clock().Now().Before(failed.until) && m.mintGiveWaySince.IsZero():
			m.mintErr, m.state.mintRetryAt = failed.err, failed.until
		default:
			e.mintCheckToken(lease, m, failed.tries)
		}
		if m.mintErr == nil {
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

// mintCheckToken mints repository m's check token and settles what the attempt learned: a refusal
// stores its deadline here and, through recordMintRetry, for every replica; a success ends that
// stored cooldown. At the give-way bound beginGiveWayMint first stamps the unread gap's one
// attempt, so the mint is made even inside the cooldown; that mint is then spent, so the renewal
// before the repository's patches (renew) gets none.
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
	// Only a fresh mint's success ends another replica's cooldown.
	if !m.state.mintRetryAt.IsZero() {
		e.recordMintRetry(lease, m, nil)
		m.state.mintRetryAt = time.Time{}
	}
	e.mu.Lock()
	delete(e.mintFailures, m.repo)
	e.mu.Unlock()
}

// publication is one repository's pass from its plan to its end: the creates and patches judge
// planned for it, the lease its posts run on, how many of its posts were not yet tried (left),
// whether its posting ended early (stopped, with due), and whether every question, observation
// and post so far held (all). Its member holds the request-counting context, its
// token, its log and its place in Repos.
type publication struct {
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
	due              time.Time
	lending          []deliveryrank.StackLending
	// groupPositions is each group's smallest positive position in the snapshot's queue, read
	// once by the first groupPosition: the snapshot is fixed for the publication.
	groupPositions map[string]int
}

// stop ends p's posting, its pass due again at due (the zero time for the pass backoff).
func (p *publication) stop(due time.Time) {
	p.stopped, p.all, p.due = true, false, due
}

// classify reads what the pass needs of m's repository before it judges it, and calls GitHub for
// nothing: the decision journal's rows no pass has decided (undecided), read first so that the
// snapshot holds the facts of each of their events, its snapshot (snapshot), its pass state
// (readPass) and then the runs published at the heads whose queue move waits (published), from
// which it sets m's class, the snapshot as the pass judges it (GiveWayUnreadSince), its
// fingerprint and its wake. The pass state comes first because its watched_at gives a repository
// never read whole its give-way moment (giveWayAt): where a read after the snapshot fails, m's
// wake is the give-way moment known by then, or a minute from now if that is sooner. A repository
// with undecided rows that it would not judge has them filled from the decisions recorded of the
// same input (fill), or is judged where those decisions are of another.
func (e *Evaluator) classify(lease *pgxpool.Conn, m *member) {
	ctx, log := m.ctx, m.log
	m.class, m.now = classUnread, e.clock().Now()
	undecided, err := e.undecided(ctx, lease, m.repo)
	if err != nil {
		log.Error("dispatch: merge window: read the decision journal's undecided rows", "error", err)
	}
	m.undecided = undecided
	s, err := e.snapshot(ctx, m.repo, m.now)
	if err != nil {
		log.Error("dispatch: merge window: read the window", "error", err)
		return
	}
	// Before readPass supplies watched_at, only a complete read's deadline is known.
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
	s = GiveWayUnreadSince(s, state.watched, m.now)
	m.unread, m.wake = s.Unread, giveWayAt(s, state.watched)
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
	if s.GiveWay && m.token == "" {
		// PostgreSQL keeps microseconds, so the marker compares equal on every replica.
		since := state.watched.Truncate(time.Microsecond)
		if s.readAt != nil {
			since = s.readAt.Truncate(time.Microsecond)
		}
		if !since.Equal(state.mintGiveWaySince) {
			m.mintGiveWaySince = since
		}
	}
	recordedInput := state.pending
	if recordedInput == "" {
		recordedInput = state.completed
	}
	mintHeld := m.token == "" && m.now.Before(state.mintRetryAt) && m.mintGiveWaySince.IsZero()
	switch {
	case !mintHeld && recordedInput != "" && m.fingerprint == recordedInput && e.needsInputJudgement(m.repo, recordedInput):
		m.class = classDue
	case m.fingerprint != "" && state.completed == m.fingerprint && !state.observe:
		m.class = classCurrent
	case state.pending == m.fingerprint && m.now.Before(state.retryAt):
		m.class, m.wake = classHeld, sooner(m.wake, state.retryAt)
	case mintHeld:
		m.class, m.wake = classHeld, sooner(m.wake, state.mintRetryAt)
	default:
		m.class = classDue
	}
	if state.pending != m.fingerprint {
		state.failures = 0
	}
	if len(m.undecided) > 0 && (m.class == classCurrent || m.class == classHeld) {
		switch {
		case state.decided == m.fingerprint:
			m.fill = true
		case m.class == classCurrent:
			m.class = classDue
		}
	}
	m.state = state
}

// judge judges m's repository, which classify found due or held, a held one as if its retry time
// had come, and plans its posts (plan), which publish makes with the plans of the other
// repositories of its installation. The pending input is committed before the repository's first
// check-run write. It answers the repository's publication where it planned it. Where it could
// not, it settles the repository itself, with its pass line and its pending input left incomplete
// (finishPass), and answers nil and the moment the repository is due again.
//
// askTimeout bounds the worker's work, token minting included, from the moment judge makes the
// worker's context.
func (e *Evaluator) judge(lease *pgxpool.Conn, m *member, reads *publicationReadBudget) (*publication, time.Time) {
	ctx, log, now, s := m.ctx, m.log, m.now, m.snapshot
	// Committed before the repository's first check-run write, not after it. A failed pass
	// can never leave the old completed input authorizing a later skip. Whichever pass write
	// first inserts the row stores watched_at; no later write moves it.
	if _, err := lease.Exec(ctx, `insert into merge_window_passes (repo, pending, watched_at) values ($1,$2,$3)
		on conflict (repo) do update set completed = '', pending = excluded.pending, retry_at = null,
		failures = case when merge_window_passes.pending = excluded.pending then merge_window_passes.failures else 0 end`, m.repo, m.fingerprint, now); err != nil {
		log.Error("dispatch: merge window: invalidate the completed input", "error", err)
		m.logIfCalled()
		return nil, now.Add(time.Minute)
	}
	// settle ends a pass of the repository that plans nothing: its pass line, with every count it
	// reached and the requests it made, and its pending input left incomplete, due again at due or
	// after the pass backoff.
	settle := func(due time.Time) time.Time {
		m.logPass()
		return e.finishPass(lease, m.repo, m.fingerprint, false, due, m.state.failures, nil)
	}
	if m.mintErr != nil {
		e.logMintFailure(log, m.repo, m.mintErr)
		return nil, settle(m.state.mintRetryAt)
	}
	started := e.clock().Now()
	askBy := started.Add(askTimeout)
	workerCtx, cancel := e.clock().WithDeadlineCause(ctx, askBy, errPassDeadline)
	defer cancel()
	// With no base read (s.BaseSHA, before the reconcile's first complete read) the worker, which
	// refuses a request with no base, is asked nothing, so no token is minted for it.
	fetch := ""
	if e.Worker != nil && len(s.PullRequests) > 0 && s.BaseSHA != "" {
		var err error
		fetch, err = e.repoToken(workerCtx, m.owner, m.name, m.repo, &e.fetchTokens, e.GitHub.RepositoryContentsToken)
		if err != nil {
			log.Warn("dispatch: merge window: mint the worker's contents-read token", "error", err)
		}
	}
	w := newWindow(s)
	carry, carryRead := e.readApprovalCarry(workerCtx, m.repo, fetch, w)
	if len(carry) != 0 {
		s.approvalCarry = carry
		w = newWindow(s)
	}
	if takes := e.botTakes(workerCtx, s, w); takes != nil {
		bot := *s.Bot
		bot.Takes = takes
		s.Bot = &bot
		w = newWindow(s)
	}
	answers, asked := e.ask(workerCtx, m.repo, fetch, askBy, w, &m.cost)
	cancel()
	evaluation := w.evaluate(answers)
	if err := e.decide(ctx, lease, m.repo, m.fingerprint, decisionsOf(s, evaluation), m.undecided, e.clock().Now()); err != nil {
		log.Error("dispatch: merge window: record the pass's decisions", "error", err)
	}
	if e.OnEvaluation != nil && e.WantsJudgement != nil && e.WantsJudgement(m.repo) {
		evaluation.InputFingerprint = m.fingerprint
		// Bot metadata is optional to the window. The single statement uses the already-held
		// lease connection; its implicit transaction leaves no aborted block on failure.
		if err := lease.QueryRow(ctx, `select nextval('merge_window_judgements'), clock_timestamp()`).Scan(&evaluation.Judgement, &evaluation.PassAt); err != nil {
			evaluation.Judgement, evaluation.PassAt = 0, time.Time{}
			log.Warn("dispatch: merge window: bot judgement unavailable; window publication continues", "error", err)
		}
	}
	if e.OnEvaluation != nil {
		e.OnEvaluation(ctx, m.repo, s, evaluation)
		if evaluation.Judgement > 0 && !evaluation.PassAt.IsZero() {
			e.mu.Lock()
			if e.botInputs == nil {
				e.botInputs = map[string]string{}
			}
			e.botInputs[m.repo] = m.fingerprint
			e.mu.Unlock()
		}
	}
	verdicts := evaluation.Heads
	m.cost.heads, m.cost.admissions = len(verdicts), admissionLog(evaluation.Admissions)
	p := &publication{member: m, lease: lease, all: asked && carryRead, lending: w.stackLending(), journal: windowJournal}
	if !e.plan(p, verdicts, queueStays(s), reads) {
		return nil, settle(time.Time{})
	}
	return p, time.Time{}
}

// end ends repository p's pass: where its posting ran to the end, it prunes the posted verdicts and
// the publication intents of heads gone past verdictRowLife; then it writes its pass line and
// records the pass (finishPass): complete when every question was answered, every
// publication observed and every post of its plan made. It answers when p is due again, or the
// zero time.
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
	return e.finishPass(p.lease, p.repo, p.fingerprint, p.all, p.due, p.state.failures, p.lending)
}

// logMintFailure logs on log why repo's check token could not be minted: a missing Checks write
// once (noChecksWrite), anything else as an error.
func (e *Evaluator) logMintFailure(log *slog.Logger, repo string, err error) {
	if errors.Is(err, githubapp.ErrNoChecksWrite) {
		e.noChecksWrite(log, repo)
		return
	}
	log.Error("dispatch: merge window: mint the repository's check token", "error", err)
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
// group and held mark move no verdict, so a change of them alone runs no pass. Of each pull
// request's rank it hashes no Priority, which no rule reads (DeliveryRank), so a change of an
// issue's priority alone runs no pass either.
func fingerprintOf(build string, s Snapshot) string {
	// read_at moves at every complete read, and hashing it would judge every repository again at
	// each.
	s.readAt = nil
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

// BaseHeads is, by name, each base branch whose head s knows: the default branch's, s.BaseSHA,
// and the head branch of each layer a chain of s steps onto, its head, which layersByHeadRef pairs
// as newWindow does. The merge bot reads an owner's acceptance against the head of its pull
// request's own base branch, since the acceptance carries across merges of that branch alone, so
// a stacked layer's merges of the layer below it are read against that layer's head, not the
// default branch's.
func BaseHeads(s Snapshot) map[string]string {
	layers := layersByHeadRef(s.PullRequests)
	heads := make(map[string]string, len(layers)+1)
	for ref, i := range layers {
		heads[ref] = s.PullRequests[i].Head
	}
	if s.DefaultBranch != "" {
		heads[s.DefaultBranch] = s.BaseSHA
	}
	return heads
}

// ask asks the worker every question the verdicts of s need, in the order askSequence gives them,
// 64 to a request and four requests at once, within askTimeout, and answers the answers it got and
// whether it got every one. Each request carries by, the moment its pass stops waiting (judge's
// askBy, on the evaluator's clock), as its deadline, by which the worker answers every question it
// has answered and an error for each other one: a request the worker cannot finish in time keeps
// its finished answers. Which questions are answered by then is the worker's; the order only makes
// the questions sent first the likeliest. A repository whose GitHub facts
// are unread asks nothing: every subject that is not queued is Not judged, or gives way past
// GitHubReadBound, whatever an answer says. An answer of another method than
// conflicts.MethodVersion, a worker of another release's, is no answer: it is neither used nor
// kept, and the pass is not complete. An error answer, the deadline's among them, is neither used
// nor kept but a stack that is not up to date (staleStack), so the next pass asks again.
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
	// sent is the questions of the requests the pass sent, in the order it sent them (served).
	var sent []conflicts.Question
	// passDeadline is whether ctx has ended by the pass's own deadline at this moment: its cause is
	// errPassDeadline (judge). A parent's cancellation or a parent's deadline ends ctx with the
	// parent's cause, so neither reads as the pass's, whenever the pass looks.
	passDeadline := func() bool { return errors.Is(context.Cause(ctx), errPassDeadline) }
	// sendStop is whether the pass's own deadline stopped it sending, as the send loop saw it when
	// it stopped: ctx ended by the pass's deadline, or the send margin kept a request back. The
	// send loop alone writes it. requestCut, under mu, is whether a request ended with its
	// context's error (the conflicts client gives it as context.DeadlineExceeded) because the
	// pass's deadline had ended ctx, as the request saw it when its call returned. Any other
	// failure, a worker's 503 among them, is no cut, however late the pass sees it.
	// Only these change the budget (served); no worker, no token, a parent's cancellation, a
	// parent's deadline and a request's own transport timeout do not.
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
		// The worker answers a request that reaches it less than DeadlineMargin before its
		// deadline at once, working on none of it, so the pass sends no such request: its
		// questions stay unsent.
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
			response, err := e.Worker.Conflicts(ctx, conflicts.Request{Repo: repo, FetchToken: token, Base: s.BaseSHA, Questions: batch, Deadline: by})
			cut := errors.Is(err, context.DeadlineExceeded) && passDeadline()
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				requestCut = requestCut || cut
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

// askState is what a repository's passes keep to order the questions of the next one (askSequence):
// the number of passes that recorded it (pass); for each subject, the pass that last served it
// (lastServed) and the place in its set where its next turn starts (offset); the worker's measured
// pace, the next pass's budget (budget, read only where paced); and, for the pass in progress, the
// subject at the head of its order (head), the questions each subject brought to it (planned), and
// the subjects it gave a turn within its budget (turns).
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

// askState is repo's state, made on first use. Its caller holds e.mu.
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

// askSequence is the questions of sets, a pass's subjects each with every question its verdict
// reads (window.subjectSets), but those known already answered at the pass's base, in the order the
// pass sends them, each once. Each subject's questions start at the place in its set where its last
// turn stopped sending (served), so its unanswered questions go first. The pass's budget is the
// worker's measured pace: the number of answers it gave the last pass the deadline stopped (served).
// Before any pace is known, the budget is one request's worth (questionsPerRequest).
//
// It serves two tiers. First, the members of a group in flight and the ready pull requests (first),
// in sets' order, the order the window may admit them (askOrder): each goes whole where its questions
// not yet in the order fit what is left of the budget, so a partial pass fully answers the top
// subjects, and one that does not fit waits. Then the budget left goes to the other subjects, least
// recently served first (an unserved one before any served one), in sets' order among equals: each
// goes whole where it fits what is left, and one that does not waits behind those that fit, so a
// subject that fits is never split. A subject of either tier with more such questions than the
// budget left for the second tier is the only one split: where it heads the second tier, it takes
// that whole budget on its turn. The subjects that waited follow, whole and in the same order, for a
// pass the worker answers faster than the budget.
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
		for _, q := range append(slices.Clone(g.questions[start:]), g.questions[:start]...) {
			if !planned[q] && !known(q) {
				out = append(out, q)
			}
		}
		return out
	}
	var waited, rest []subjectQuestions
	for _, g := range sets {
		// A subject whose set is larger than the budget can never go whole: the second tier
		// splits it.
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
	place := make(map[int]int, len(sets))
	for k, g := range sets {
		place[g.number] = k
	}
	slices.SortStableFunc(rest, func(a, b subjectQuestions) int {
		return cmp.Or(cmp.Compare(st.lastServed[a.number], st.lastServed[b.number]), cmp.Compare(place[a.number], place[b.number]))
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

// served records repo's pass at base for its next one (askSequence). A subject's turn ends with its
// attempt, whatever the answers. A subject the pass gave a turn within its budget (turns) is served
// where the pass sent every question it brought, and the subject at the head of the order where the
// pass sent any. Any other subject, one that waited beyond the budget or brought nothing, is served
// only where every question of its set is answered at base, and else keeps its place. Answers keep
// at base (Evaluator.memo), an error never, so a served subject's next turn sends its unanswered
// questions only, at one base, from the place after the last question of its own the pass sent.
// It keeps three things apart. An attempt, any answer but the deadline's, ends a turn (above). A
// usable verdict, an answer that is no error, counts toward the pace. And evidence that the pass's
// deadline cut it is what changes the budget: deadline, the pass's own record, made as each event
// happened, that its deadline (errPassDeadline) or its send margin stopped it sending, or that a
// request's call returned an error after its deadline had ended its context (ask), or an answer
// that is the worker's deadline reply. On such a pass, and only on one, the next budget is the
// number of usable verdicts the pass received, in any place among those sent, at least one. The
// worker answers a pass's requests at once, four of them and sub-batches within each, so which
// questions it reached says nothing of the pace; only how many. Every other failure keeps the
// budget: a git error, an HTTP 503, a transport error, or a token that could not be minted, which
// sends nothing. Whether a subject fits is judged against the pace, so a subject larger than it is
// split in the second tier, and the next one that fits goes whole.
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

// published is, of the heads of s's pull requests whose queue move waits for a read, those at
// which repo has a merge-window run published (merge_window_verdicts), in order: a keep of a run
// needs one there (keptAsRecorded). With no cap nothing is kept, and nothing is read.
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
	rows, err := lease.Query(ctx, `select head_sha from merge_window_verdicts where repo = $1 and head_sha = any($2::text[]) order by head_sha`, repo, heads)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// verdictRow is a head's row of merge_window_verdicts, postedAt when its run was last created or
// patched.
type verdictRow struct {
	id                         int64
	conclusion, title, summary string
	confirmed                  bool
	revision, appID            int64
	postedAt                   time.Time
}

// change is one post at a head: a new run (create), made for reason (createReason), or a patch of
// the published run's output, its title and summary, with the new summary's hash and the head's
// published row. capWait is whether it patches a wait for the queue cap, whose numbers move as the
// queue does while its title stays (headTitle): a patch of a verdict whose pull requests wait for
// the cap (WaitsForCap). A create, a queue stay's patch, whatever the title of the run it keeps,
// and a patch of a wait for a layer below it, which has no such numbers, are not.
type change struct {
	verdict  HeadVerdict
	summary  string
	create   bool
	reason   string
	capWait  bool
	row      verdictRow
	update   bool
	group    bool
	revision int64
	current  func(context.Context, store.Queryer) (bool, error)

	// revokes is whether a create of a failure is at a head GitHub may show passing until the
	// create lands: one with a posted run (createReason), which passes or is not confirmed, or one
	// with a write not yet settled (unread), such as a success create whose answer was lost.
	revokes bool

	// queuePosition is a group create's sort key, its groupPosition, set by installationOrder.
	queuePosition int
}

// mergeGroup is whether v is a merge group's commit rather than pull requests' head.
func (v HeadVerdict) mergeGroup() bool {
	return len(v.PullRequests) == 1 && v.PullRequests[0].Kind == MergeGroup
}

// groupPosition is the smallest positive position recorded for head in p's snapshot queue, or
// zero. Its first call reads the queue once for every group (groupPositions).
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

// createReason is why a head whose verdict concludes conclusion gets a new run rather than a patch
// of the run posted there (row, where posted says the head has one), or "" where a patch serves:
// the head has no posted run, the posted run's conclusion differs, or the posted run is not
// confirmed, so GitHub may hold a newer run than the row names. A changed conclusion is named
// before an unconfirmed run, since it alone makes a new run whatever GitHub holds.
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

// failureFirst orders a failure before a success, as patch orders its patches of a hold or of a
// pass: a patch keeps its run's conclusion, so the order changes no merge GitHub allows.
func failureFirst(a, b change) int {
	return falseFirst(!a.holds(), !b.holds())
}

// holds is whether c posts a failure, which holds its head's pull requests from a merge.
func (c change) holds() bool {
	return c.verdict.Conclusion == "failure"
}

// givesWay is whether every pull request at v's head gives way (GivesWay): the repository's
// GitHub facts are unread past GitHubReadBound, and v holds nothing.
func (v HeadVerdict) givesWay() bool {
	return len(v.PullRequests) > 0 && !slices.ContainsFunc(v.PullRequests, func(r PullRequestVerdict) bool { return r.Kind != GivesWay })
}

// patchDue is whether the run posted at v's head (row), whose conclusion v keeps, needs a patch
// to v's title and summary (sum, the summary's hash): its title differs, or its summary does. A
// summary alone makes none where v gives way (givesWay) and the row knows the summary GitHub
// holds. Such a summary names every conflict question the window could not ask and the latest
// answer of each unread fact, so while GitHub is unread each pull request that comes, goes or
// changes rewrites it at every head that gives way, and the run's conclusion and title, which are
// what a merge reads, stay; those patches once spent most of an installation's hourly bound
// (INFRA-7964). A row whose summary is unknown (an ambiguous patch, observePublications) is
// patched, since GitHub may hold another title than the row's.
func patchDue(row verdictRow, v HeadVerdict, sum string) bool {
	switch {
	case row.title != v.Title:
		return true
	case row.summary == sum:
		return false
	}
	return row.summary == "" || !v.givesWay()
}

// falseFirst orders false before true.
func falseFirst(a, b bool) int {
	switch {
	case a == b:
		return 0
	case a:
		return 1
	}
	return -1
}

// planPosts is one repository's plan for publish and patch, which reads nothing and writes nothing:
// it compares each head's verdict with the verdict posted there (posted), and answers the creates
// and the patches that bring GitHub's run up to it, each in the order of verdicts, and how many
// heads a queue stay or the cap's keep kept their published run at and withheld one from. The
// order the creates are posted in is installationOrder's alone, and the patches' is patch's.
//
// A head whose conclusion differs from its posted verdict, whose posted run is not confirmed, or
// that has no posted run gets a new run (createReason); a new failure at a head with a posted run
// or a write not yet settled revokes the pass GitHub may show there (change.revokes). One whose
// title or summary alone differs has its run's title and summary patched (patchDue): a new run
// moves the head's CI record in the listener, which then settles the head again, and a hold's
// title names every holder, so a holder joining or leaving a hold that stays would otherwise make
// a new run each time. A head where every pull request gives way gets no patch of its summary
// alone.
// A head whose publication could not be observed (unread) gets no new success: a new create
// intent already made its posted run unconfirmed durably, and a failed observation permits its
// first conservative correction, a failure, but is no new evidence requiring the same confirmed
// failure again. A head with a queue stay (stays) gets no new run of either conclusion: GitHub may
// still hold the pull request in its queue, which its check admitted, and its queue place is
// unread, so no new success can be made of it either. The run published there keeps its
// conclusion and title, and only its summary is patched to say why; a head with no run published
// keeps none. A patch GitHub answers 404 or 410 for, or an invalid-App refusal followed by a read
// proving another App owns the run, forgets it, so the head then has none, and a stay makes no new
// one in its place. A head the window keeps (HeadVerdict.Kept) gets nothing posted, not even its
// summary, until the queue read answers the move that keeps it.
func planPosts(verdicts []HeadVerdict, posted map[string]verdictRow, unread map[string]bool, stays map[string][]int) (creates, patches []change, kept, withheld int) {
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
			stay := HeadVerdict{Head: v.Head, Conclusion: row.conclusion, Title: row.title, Summary: queueStaySummary(v, numbers)}
			if sum := summarySHA(stay.Summary); sum != row.summary {
				patches = append(patches, change{verdict: stay, summary: sum, row: row})
			}
			continue
		}
		// A new CREATE intent already invalidated confirmation durably. A failed
		// observation permits its first conservative correction, but is not itself
		// new evidence requiring the same confirmed failure again.
		if unread[v.Head] && v.Conclusion != "failure" {
			continue
		}
		sum := summarySHA(v.Summary)
		switch reason := createReason(row, ok, v.Conclusion); {
		case reason != "":
			c := change{verdict: v, summary: sum, create: true, reason: reason, row: row}
			c.revokes = (ok || unread[v.Head]) && c.holds()
			creates = append(creates, c)
		case patchDue(row, v, sum):
			capWait := slices.ContainsFunc(v.PullRequests, func(r PullRequestVerdict) bool { return r.Kind == WaitsForCap })
			patches = append(patches, change{verdict: v, summary: sum, capWait: capWait, row: row})
		}
	}
	return creates, patches, kept, withheld
}

// logPlan records every computed verdict before publication can stop, using planPosts' ordered
// outputs rather than deciding again. With no planned write, keep preserves a recorded run and
// defer leaves a head with no recorded run available to the plan; neither confirms a publication.
func (p *publication) logPlan(verdicts []HeadVerdict, rows map[string]verdictRow) {
	if !p.log.Enabled(p.ctx, slog.LevelInfo) {
		return
	}
	creates, patches := p.creates, p.patches
	for _, v := range verdicts {
		row, recorded := rows[v.Head]
		plan := "defer"
		if recorded {
			plan = "keep"
		}
		switch {
		case len(creates) > 0 && creates[0].verdict.Head == v.Head:
			plan, creates = "planned_create", creates[1:]
		case len(patches) > 0 && patches[0].verdict.Head == v.Head:
			plan, patches = "planned_patch", patches[1:]
		}
		group := v.mergeGroup()
		log := p.log
		if group {
			log = log.With("queue_position", p.groupPosition(v.Head))
		}
		log.Info("dispatch: merge window: computed the check-run plan", "head", v.Head,
			"conclusion", v.Conclusion, "title", v.Title, "group", group, "plan", plan, "kept", v.Kept,
			"posted_verdicts_read", rows != nil, "recorded_check_run_id", row.id,
			"recorded_conclusion", row.conclusion, "recorded_title", row.title, "recorded_confirmed", row.confirmed)
	}
}

// plan reads repository p's posted verdicts and observes its publications, then plans its posts
// (planPosts): the creates for publish, and the patches it keeps for after every repository's
// creates (patch). It answers false where it could not read the posted verdicts.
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
	unread, observed := p.journal.observePublications(e, p.ctx, p.lease, p.repo, p.owner, p.name, p.token, p.heads, rows, p.now, reads)
	p.all = p.all && observed
	p.creates, p.patches, p.cost.kept, p.cost.withheld = planPosts(verdicts, rows, unread, stays)
	p.left = len(p.creates) + len(p.patches)
	p.logPlan(verdicts, rows)
	return true
}

// comparePosts is installationOrder's order of two creates of one kind, both freeing or both
// holding, short of its tie-breaks: a merge group's commit before every pull request's head, since
// its entries are already in the queue, its verdict holds the queue, and its check has no delivery
// rank of its own. Groups with a recorded queue position go first, the smallest positive position
// first; ordinary heads keep the higher delivery rank first (HeadVerdict.Rank, postOrder).
func comparePosts(a, b change) int {
	aGroup, bGroup := a.verdict.mergeGroup(), b.verdict.mergeGroup()
	if order := falseFirst(!aGroup, !bGroup); order != 0 {
		return order
	}
	if aGroup && bGroup {
		return cmp.Or(falseFirst(a.queuePosition == 0, b.queuePosition == 0), cmp.Compare(a.queuePosition, b.queuePosition))
	}
	return postOrder(a.verdict.Rank, b.verdict.Rank)
}

// publicationPost is one create of installationOrder: the create and the publication whose plan
// holds it.
type publicationPost struct {
	publication *publication
	create      change
}

// installationOrder is the one order of the creates of pubs, the publications of one installation,
// a single repository's included. The repositories share the installation's bounds
// (PostsPerMinute, PostsPerHour), so when more verdicts change than those bounds let out, the order
// decides which wait. The creates that free a pull request (a success) go first, each kind in
// comparePosts' order, then the repository's name, then the head, so every pass orders alike: queue
// position selects the first eligible group, then delivery rank selects ordinary work. The holds (a
// failure) go after them, but for the holds that revoke a pass (change.revokes): those of a
// repository go just before its first freeing create, so GitHub never shows passing both a pull
// request freed and one it now holds, by a conflict, the queue cap's place, or a question it leaves
// unanswered. The window judges each repository from its own snapshot, so no hold of one
// repository stands for another's pull request, and another repository's freeing creates go
// before them. It reads each publication's repository name, creates and group positions
// (groupPosition), and writes nothing beyond that cache.
func installationOrder(pubs []*publication) []publicationPost {
	var frees, holds []publicationPost
	for _, p := range pubs {
		for _, c := range p.creates {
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
	// freeing is each publication with a freeing create, whose revoking holds go before it.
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

// publish posts the creates of pubs, the publications of one installation, in one order across
// them (installationOrder), within PostsPerMinute and PostsPerHour, which they share. A
// publication whose posting ended (stopped) posts no more: the first create the bounds refuse
// stops its repository's posting, so none of its freeing creates posts while one of its revoking
// holds waits.
func (e *Evaluator) publish(pubs []*publication) {
	for _, x := range installationOrder(pubs) {
		if !x.publication.stopped {
			e.post(x.publication, x.create)
		}
	}
}

// patch posts every publication's patches, after every repository's creates: a patch of a hold or
// of a pass first, failures first, then the patches of a wait's numbers, the head whose run was
// posted longest ago first across the repositories, so no repository's backlog keeps another's
// numbers from refreshing. Each reserves an attempt only within half of each bound
// (CapWaitPostsPerMinute, CapWaitPostsPerHour), so they never take the other half, which creates
// in every window repository keep; a patch the share refuses waits, as any refused post does, for
// the time the share frees an attempt. A repository's posting ends at its first refusal; the
// others go on, since another installation's bounds may still have room. Before a repository's
// first patch its check token is read again (renew), since every later repository was judged since.
func (e *Evaluator) patch(publications []*publication) {
	type pending struct {
		p *publication
		c change
	}
	var all []pending
	for _, p := range publications {
		for _, c := range p.patches {
			all = append(all, pending{p, c})
		}
	}
	slices.SortStableFunc(all, func(a, b pending) int {
		if a.c.capWait != b.c.capWait {
			return falseFirst(a.c.capWait, b.c.capWait)
		}
		stalest := 0
		if a.c.capWait {
			stalest = a.c.row.postedAt.Compare(b.c.row.postedAt)
		}
		return cmp.Or(failureFirst(a.c, b.c), stalest, cmp.Compare(a.p.order, b.p.order), strings.Compare(a.c.verdict.Head, b.c.verdict.Head))
	})
	renewed := map[*publication]bool{}
	for _, x := range all {
		if !renewed[x.p] {
			renewed[x.p] = true
			e.renew(x.p)
		}
		if !x.p.stopped {
			e.post(x.p, x.c)
		}
	}
}

// renew reads repository p's check token again before its patches, which post after every later
// repository is judged. A live cached token (cachedRepoToken) serves; one with a minute or less of
// its life left is minted anew by the rule of a mint at the start of the repository's pass, but
// with no give-way mint: nothing is minted while the stored mint retry time or this replica's
// remembered failure (mintFailures) is ahead, and otherwise mintCheckToken mints, so a refusal
// stores its retry time for every replica and a success clears it. A held mint ends p's posting
// until that retry time with no line of its own, as a held repository's pass at the start does; a
// refused one is logged as at the start (logMintFailure) and ends it until its new retry time.
func (e *Evaluator) renew(p *publication) {
	if p.stopped {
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

// post makes at most one write of c for repository p: a create, a conclusion update or an output
// patch. It reserves within PostsPerMinute and PostsPerHour, or within CapWaitPostsPerMinute and
// CapWaitPostsPerHour for a patch of a verdict that waits for the queue cap (change.capWait) and
// for each new run of a named check outside a live merge group. A refused or failed reservation, a
// failed journal of the intent, GitHub's rate limit, a token GitHub no longer takes, and, before a
// named success is sent, a failed check of its decision or a failed restore of its journal end p's
// posting (stop); a named success that is no longer current is skipped (superseded); any other
// failure leaves p incomplete and goes on. An acknowledged GitHub create is logged with the run's
// id and, for the window, why the head got a new run (change.reason), so a churn of runs at a head
// shows in the log even if recording the verdict fails. The request is sent only until postSendBy
// after the reservation, so a read postSettled after it can settle the attempt.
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
	if c.capWait || (j.named() && c.create && !group) {
		perMinute, perHour = CapWaitPostsPerMinute, CapWaitPostsPerHour
	}
	reservedAt := e.clock().Now()
	reservation, due, err := j.reserveCheckWrite(ctx, e.Pool, e.GitHub.TokenScope(p.token), &reservedAt, perMinute, perHour)
	if err != nil {
		log.Error(j.logPrefix+" reserve a check-write attempt", "error", err)
		p.stop(time.Time{})
		return
	}
	if reservation == 0 {
		log.Info(j.logPrefix+" check-write budget refused", "retry_at", due)
		p.cost.deferred += p.left
		p.stop(due)
		return
	}
	p.left--
	// Hold from before the send in case the pass ends before it receives an answer. A lost
	// answer moves the hold to createLands after the answer. Window failures need no hold:
	// the window writes a new run even if the previous one can still land. A named check
	// keeps one run at a head, so an earlier write holds back another create or a success.
	// A failure update still goes at once, but the hold keeps observation owed.
	holdsHead := j.named() || (c.create && c.verdict.Conclusion == "success")
	var hold time.Time
	if holdsHead {
		hold = reservedAt.Add(createHeld)
	}
	invalidate := c.update || (c.create && !j.named())
	if err := j.beginPublication(ctx, lease, reservation, repo, c.verdict.Head, c.create, invalidate, hold); err != nil {
		// No HTTP call was made. The dead lease cannot write the journal, but this
		// exact unsent reservation may still be returned through the shared pool.
		_, _ = j.exec(ctx, e.Pool, `delete from merge_window_post_attempts where id=$1/*check*/`, reservation)
		log.Error(j.logPrefix+" journal the check-write intent", "error", err)
		p.stop(time.Time{})
		return
	}
	if j.named() && c.verdict.Conclusion == "success" {
		current, err := c.current(ctx, lease)
		if err != nil || !current {
			restoreErr := j.refusePublication(ctx, lease, reservation, repo, c.verdict.Head, invalidate, c.row.confirmed)
			if restoreErr == nil {
				_, restoreErr = j.exec(ctx, e.Pool, `delete from merge_window_post_attempts where id=$1/*check*/`, reservation)
			}
			if err != nil || restoreErr != nil {
				p.err = errors.Join(err, restoreErr)
				p.stop(time.Time{})
			} else {
				p.superseded++
			}
			return
		}
	}
	send, cancel := e.clock().WithDeadline(ctx, reservedAt.Add(postSendBy))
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
	at := e.clock().Now()
	limited, isLimited := githubapp.AsRateLimit(err)
	if isLimited && limited.Held {
		if _, releaseErr := j.exec(ctx, e.Pool, `delete from merge_window_post_attempts where id = $1/*check*/`, reservation); releaseErr != nil {
			log.Error(j.logPrefix+" release an unsent attempt", "error", releaseErr)
		}
	}
	var status *githubapp.StatusError
	hasStatus := !isLimited && errors.As(err, &status)
	// A 5xx, or a 408 that says GitHub could not answer in time, leaves it unknown whether the write
	// reached GitHub, as no answer does, so its attempt stays unresolved for the next read of the
	// head (observePublications); any other status is GitHub's refusal.
	refused := isLimited || (hasStatus && status.Status < 500 && status.Status != http.StatusRequestTimeout)
	if err != nil && refused {
		if restoreErr := j.refusePublication(ctx, lease, reservation, repo, c.verdict.Head, invalidate, c.row.confirmed); restoreErr != nil {
			log.Error(j.logPrefix+" record a refused check write", "error", restoreErr)
		}
	} else if err != nil && holdsHead {
		// A read before the hold ends cannot rule out a late create or update.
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
			// This attempt reached GitHub and stays charged. Leave the
			// rest of the batch for a new token after the pass backoff.
			e.mu.Lock()
			if e.checkTokens[repo].value == p.token {
				delete(e.checkTokens, repo)
			}
			e.mu.Unlock()
			p.stop(time.Time{})
		case hasStatus && !c.create && status.Status == 403 && strings.HasPrefix(status.Message(), "Invalid app_id"):
			// A refused patch alone does not prove who owns the run.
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
			// GitHub's answer establishes that the target is gone.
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
		// This may be a response from a session whose gate a successor now owns.
		// Record only this attempt's receipt, never its old verdict or completion.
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

// summarySHA is the hex SHA-256 of a summary, as merge_window_verdicts keeps it.
func summarySHA(summary string) string {
	sum := sha256.Sum256([]byte(summary))
	return hex.EncodeToString(sum[:])
}

// readVerdicts is every posted verdict of repo, by head.
// A known later CREATE receipt exposes new uncertainty without letting its stale writer
// mutate this row. IDs only flag that uncertainty; they do not choose the hosted gate's run.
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
