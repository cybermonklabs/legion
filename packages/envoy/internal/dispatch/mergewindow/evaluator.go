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
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/buildversion"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/redact"
)

const (
	// PassInterval is the longest the evaluator goes without a pass: the 15-minute rule
	// (GitHubReadBound) turns a repository unread with no event to wake it.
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
	// verdictRules names the rules a pass judges and posts by: Evaluate, Ready and its approval
	// source by repository (review or check mode), CompareRank, BuildSnapshot, the queue cap and
	// the check run's copy. Raise it on any change to them. A stamped build is a new identity at
	// each release on its own (Evaluator.Build); an unstamped one, a test's or a build from a
	// changed checkout, has only this and conflicts.MethodVersion to tell it apart.
	verdictRules = 6
)

// connectionBuild is this binary's build, read once: the commit the image build stamps.
var connectionBuild = sync.OnceValue(buildversion.ConnectionBuild)

// Evaluator is the merge window's evaluator: each pass loads each repository's snapshot (Load,
// delivery.Attributor.LoadWindowSnapshot in the server), asks the conflict worker the questions the
// verdicts need, and posts the merge-window check run to each head whose verdict changed.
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
	// ApprovalCheck is the deployment's approval check, set on each snapshot Load answers before it
	// is judged (Snapshot.ApprovalCheck), beside its cap: the setting's value, so a change of it
	// judges every head again (fingerprintOf). Name "" puts every repository in review mode.
	ApprovalCheck ApprovalCheck
	Log           *slog.Logger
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
	// olderWorkerLogged is whether this pass logged a conflict worker of an older release (carry):
	// pass forgets it at its start, so the warning is written once a pass.
	olderWorkerLogged bool
	work              map[string]*workerMemo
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

// pass judges each repository and posts its new runs as soon as it is judged (publish), then posts
// every repository's patches (patch), so every create of every repository posts before any patch,
// then ends each repository's pass (end).
func (e *Evaluator) pass(ctx context.Context, lease *pgxpool.Conn) time.Time {
	now := e.clock().Now()
	next := now.Add(PassInterval)
	earliest := func(due time.Time) {
		if !due.IsZero() && due.Before(next) {
			next = due
		}
	}
	reads := publicationReadBudget{remaining: publicationReadsPerPass}
	e.mu.Lock()
	e.olderWorkerLogged = false
	e.mu.Unlock()
	var publications []*publication
	for k, repo := range e.Repos {
		p, due := e.repository(ctx, lease, repo, k, e.clock().Now(), &reads)
		if p != nil {
			publications = append(publications, p)
		}
		earliest(due)
	}
	e.patch(publications)
	for _, p := range publications {
		earliest(e.end(p))
	}
	return next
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
// QueueCaps gives the repository and the deployment's ApprovalCheck, the one place each setting's
// value reaches a pass.
func (e *Evaluator) snapshot(ctx context.Context, repo string, now time.Time) (Snapshot, error) {
	s, err := e.Load(ctx, repo, now)
	if err != nil {
		return Snapshot{}, err
	}
	s.ApprovalCheck = e.ApprovalCheck
	return e.QueueCaps.Apply(s), nil
}

// repository judges one repository at now and posts its new runs (publish). It answers the
// repository's publication, whose patches and end come after every repository's creates, or, where
// the pass ended before its posts, nil and when the next pass is due (the zero time for none).
func (e *Evaluator) repository(ctx context.Context, lease *pgxpool.Conn, repo string, order int, now time.Time, reads *publicationReadBudget) (p *publication, due time.Time) {
	log := e.log().With("repository", repo)
	s, err := e.snapshot(ctx, repo, now)
	if err != nil {
		log.Error("dispatch: merge window: read the window", "error", err)
		return nil, time.Time{}
	}
	if s.Published, err = e.published(ctx, lease, repo, s); err != nil {
		log.Error("dispatch: merge window: read the runs published at heads whose queue move waits", "error", err)
		return nil, now.Add(time.Minute)
	}
	build := e.Build
	if build == "" {
		build = connectionBuild()
	}
	fingerprint := fingerprintOf(build, s)
	heads := slices.Clone(s.MergeGroups)
	for _, pr := range s.PullRequests {
		heads = append(heads, pr.Head)
	}
	state, err := e.readPass(ctx, lease, repo, heads, now)
	if err != nil {
		log.Error("dispatch: merge window: read the completed input", "error", err)
		return nil, now.Add(time.Minute)
	}
	if fingerprint != "" && state.completed == fingerprint && !state.observe {
		return nil, time.Time{}
	}
	if state.pending == fingerprint && now.Before(state.retryAt) {
		return nil, state.retryAt
	}
	// Committed before the first possible write to GitHub, not after it. A failed pass
	// can never leave the old completed input authorizing a later skip.
	if _, err := lease.Exec(ctx, `insert into merge_window_passes (repo, pending) values ($1,$2)
		on conflict (repo) do update set completed = '', pending = excluded.pending, retry_at = null,
		failures = case when merge_window_passes.pending = excluded.pending then merge_window_passes.failures else 0 end`, repo, fingerprint); err != nil {
		log.Error("dispatch: merge window: invalidate the completed input", "error", err)
		return nil, now.Add(time.Minute)
	}
	if state.pending != fingerprint {
		state.failures = 0
	}
	owner, name, ok := strings.Cut(repo, "/")
	if !ok {
		log.Error("dispatch: merge window: the repository is not owner/name")
		return nil, e.finishPass(lease, repo, fingerprint, false, time.Time{}, state.failures)
	}
	// Before the pass's first request. Every GitHub call of the repository runs on this context
	// or one derived from it: the two token mints, the conflict-merge account reads, the check-run
	// writes, and, through the read context of observePublications, the App identity read and the
	// check-run reads.
	var cost passCost
	ctx = cost.requests.Observe(ctx, repo)
	for _, entry := range s.Queue {
		if entry.AgainstHeld {
			cost.againstHeld++
		}
	}
	// end records the pass (finishPass) and writes its log line. It runs on every return from
	// here on that answers no publication, so a pass whose check-token mint fails still logs the
	// requests the mint made, its other counts zero; a publication runs it at its own end.
	end := func(complete bool, due time.Time) time.Time {
		log.Info("dispatch: merge window pass", "heads", cost.heads, "questions", cost.questions, "answered", cost.answered,
			"unanswered", cost.failed, "carries", cost.carries, "carries_unanswered", cost.carryFailed, "created", cost.created,
			"patched", cost.patched, "deferred", cost.deferred, "refused", cost.refused, "queue_stays_kept", cost.kept,
			"queue_stays_withheld", cost.withheld, "queue_entries", len(s.Queue), "queue_cap", s.QueueCap,
			"queue_entries_against_held", cost.againstHeld, "admissions", cost.admissions,
			"github_unread", s.Unread, "requests", cost.requests.Counts())
		return e.finishPass(lease, repo, fingerprint, complete, due, state.failures)
	}
	defer func() {
		if p == nil {
			due = end(false, due)
		}
	}()
	token, err := e.repoToken(ctx, owner, name, repo, &e.checkTokens, e.GitHub.RepositoryChecksToken)
	if err != nil {
		if errors.Is(err, githubapp.ErrNoChecksWrite) {
			e.noChecksWrite(log, repo)
			return nil, now.Add(time.Minute)
		}
		log.Error("dispatch: merge window: mint the repository's check token", "error", err)
		return nil, time.Time{}
	}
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
	carried := e.carry(workerCtx, repo, fetch, &s, &cost)
	w := newWindow(s)
	answers, asked := e.ask(workerCtx, repo, fetch, w, &cost)
	cancel()
	evaluation := w.evaluate(answers)
	verdicts := evaluation.Heads
	cost.heads, cost.admissions = len(verdicts), admissionLog(evaluation.Admissions)
	published := &publication{ctx: ctx, lease: lease, log: log, repo: repo, owner: owner, name: name, token: token, order: order,
		now: now, cost: &cost, all: carried && asked, finish: end}
	if !e.publish(published, verdicts, queueStays(s), reads) {
		return nil, time.Time{}
	}
	return published, time.Time{}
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

// needsCarry excludes a known refusal, a read queue place and a repository in check mode
// (checkMode, with required and approval, its snapshot's): none needs approval proof, so the
// worker is asked for none.
func needsCarry(p PullRequest, required []string, approval ApprovalCheck) bool {
	return !checkMode(required, approval) && !queuedAndRead(p) && !p.Draft && !p.Conflicting && len(p.Approvals) > 0
}

// approvalPairs reads the head's conflict merges, the first approved boundary, and each
// approval's suffix to Head, base being the head of p's own base branch (baseHeads). Complete
// ranges prove which merges a historical reviewer saw; the suffix's cleanliness separately
// decides whether a standing approval can carry.
func approvalPairs(p PullRequest, base string) []conflicts.ForwardMergePair {
	if p.ApprovalReads == nil || p.FirstApproved == "" {
		return nil
	}
	var pairs []conflicts.ForwardMergePair
	add := func(from string) {
		pair := conflicts.ForwardMergePair{From: from, To: p.Head}
		if from != p.Head && !slices.Contains(pairs, pair) {
			pairs = append(pairs, pair)
		}
	}
	if p.FirstApproved != p.Head {
		pairs = append(pairs, conflicts.ForwardMergePair{From: base, To: p.Head})
		add(p.FirstApproved)
		for _, a := range p.ApprovalReads {
			add(a.Commit)
		}
	}
	for _, a := range p.Approvals {
		add(a.Commit)
	}
	return pairs
}

// baseHeads is, by name, each base branch whose head s knows: the default branch's, s.BaseSHA,
// and the head branch of each open, in-repository pull request of s, its head, but a branch that
// two pull requests name, as newWindow pairs the layers of a stack (byHeadRef). An approval
// carries across merges of its pull request's own base branch, so a stacked layer's merges of the
// layer below it are read against that layer's head, not the default branch's.
func baseHeads(s Snapshot) map[string]string {
	heads := make(map[string]string, len(s.PullRequests)+1)
	ambiguous := map[string]bool{}
	for _, p := range s.PullRequests {
		if p.HeadRef == "" {
			continue
		}
		if _, seen := heads[p.HeadRef]; seen {
			ambiguous[p.HeadRef] = true
		}
		heads[p.HeadRef] = p.Head
	}
	for ref := range ambiguous {
		delete(heads, ref)
	}
	if s.DefaultBranch != "" {
		heads[s.DefaultBranch] = s.BaseSHA
	}
	return heads
}

// carry obtains immutable Git proofs from the worker memo, but reads current account links for
// every new input. It clones the loader's approval slices before applying derived Proof fields.
// It asks each pull request's pairs at the head of its own base branch (baseHeads), one request
// for each base, and asks nothing for a pull request whose base head s does not know
// (proveBaseUnknown). An older worker that omits conflict merges supplies no proof. With no base
// the worker is asked nothing and the pass is complete, as before the first repository read.
func (e *Evaluator) carry(ctx context.Context, repo, token string, s *Snapshot, cost *passCost) bool {
	s.PullRequests = slices.Clone(s.PullRequests)
	heads := baseHeads(*s)
	bases := make([]string, len(s.PullRequests))
	unknown := make([]bool, len(s.PullRequests))
	var keys []carryKey
	for i := range s.PullRequests {
		p := &s.PullRequests[i]
		if !needsCarry(*p, s.RequiredChecks, s.ApprovalCheck) {
			continue
		}
		p.Approvals = slices.Clone(p.Approvals)
		base, known := heads[p.BaseRef]
		bases[i], unknown[i] = base, !known && s.BaseSHA != ""
		if !known {
			continue
		}
		for _, pair := range approvalPairs(*p, base) {
			if key := (carryKey{Base: base, Pair: pair}); !slices.Contains(keys, key) {
				keys = append(keys, key)
			}
		}
	}
	memo := e.memo(repo, s.BaseSHA)
	// carried holds each answer by the base it was asked at, then by its pair.
	carried := map[string]map[conflicts.ForwardMergePair]conflicts.ForwardMergeAnswer{}
	answered := 0
	keep := func(base string, a conflicts.ForwardMergeAnswer) {
		if carried[base] == nil {
			carried[base] = map[conflicts.ForwardMergePair]conflicts.ForwardMergeAnswer{}
		}
		carried[base][a.Pair] = a
		answered++
	}
	pending := map[string][]conflicts.ForwardMergePair{}
	var asked []string
	for _, key := range keys {
		if value, ok := memo.carries[key]; ok {
			keep(key.Base, value)
			continue
		}
		if _, ok := pending[key.Base]; !ok {
			asked = append(asked, key.Base)
		}
		pending[key.Base] = append(pending[key.Base], key.Pair)
	}
	cost.carries = len(keys) - answered
	if e.Worker != nil && token != "" && s.BaseSHA != "" {
		for _, base := range asked {
			pairs := pending[base]
			response, err := e.Worker.ForwardMerges(ctx, conflicts.ForwardMergeRequest{Repo: repo, FetchToken: token, Base: base, Pairs: pairs})
			if err != nil {
				e.log().Warn("dispatch: merge window: ask the conflict worker about forward merges", "repository", repo, "base", base, "error", err)
			}
			for k, a := range response.Answers {
				if k >= len(pairs) || a.Pair != pairs[k] || a.Error != "" {
					continue
				}
				if a.ConflictMerges == nil {
					e.mu.Lock()
					logged := e.olderWorkerLogged
					e.olderWorkerLogged = true
					e.mu.Unlock()
					if !logged {
						e.log().Warn("dispatch: merge window: an older conflict worker omits approval proof; approval carry is unread",
							"repository", repo, "worker", redact.URL(e.Worker.URL()))
					}
					continue
				}
				keep(base, a)
			}
		}
	}
	// An answer never changes at the base it was asked at, so a pull request that asked nothing
	// this pass, a draft say, or one whose history is unread for now, keeps its answers for as
	// long as its head is a head of the snapshot, and so is the lower layer's head they were asked
	// at, where that is their base.
	open := make(map[string]bool, len(s.PullRequests))
	for _, p := range s.PullRequests {
		open[p.Head] = true
	}
	maps.DeleteFunc(memo.carries, func(key carryKey, _ conflicts.ForwardMergeAnswer) bool {
		return !open[key.Pair.To] || key.Base != s.BaseSHA && !open[key.Base]
	})
	for base, answers := range carried {
		for pair, a := range answers {
			memo.carries[carryKey{Base: base, Pair: pair}] = a
		}
	}
	mergesByPull := make([][]string, len(s.PullRequests))
	exactByPull := make([]bool, len(s.PullRequests))
	var commits []string
	for i, p := range s.PullRequests {
		if !needsCarry(p, s.RequiredChecks, s.ApprovalCheck) || unknown[i] {
			continue
		}
		mergesByPull[i], exactByPull[i] = approvalMerges(p, bases[i], carried[bases[i]])
		for _, sha := range mergesByPull[i] {
			if !slices.Contains(commits, sha) {
				commits = append(commits, sha)
			}
		}
	}
	accounts, complete := e.conflictMergeAccounts(ctx, repo, token, commits)
	cost.carryFailed = len(keys) - answered
	for i := range s.PullRequests {
		p := &s.PullRequests[i]
		switch {
		case !needsCarry(*p, s.RequiredChecks, s.ApprovalCheck):
		case unknown[i]:
			proveBaseUnknown(p)
		default:
			proveApprovals(p, mergesByPull[i], exactByPull[i], carried[bases[i]], accounts)
		}
	}
	return complete && (cost.carryFailed == 0 || s.BaseSHA == "")
}

// approvalMerges requires independent reads only after the historical first-approved boundary.
// base is the head of p's own base branch, and answers are the answers asked at it.
// An unread boundary leaves the full head range as a safe superset: clearing it proves
// readiness, but a refusal of a possibly pre-boundary merge proves no settled refusal.
func approvalMerges(p PullRequest, base string, answers map[conflicts.ForwardMergePair]conflicts.ForwardMergeAnswer) ([]string, bool) {
	if p.ApprovalReads == nil || p.FirstApproved == "" {
		return nil, false
	}
	if p.FirstApproved == p.Head {
		return nil, true
	}
	full, ok := answers[conflicts.ForwardMergePair{From: base, To: p.Head}]
	if !ok {
		return nil, false
	}
	boundary, ok := answers[conflicts.ForwardMergePair{From: p.FirstApproved, To: p.Head}]
	if !ok {
		return full.ConflictMerges, false
	}
	return boundary.ConflictMerges, true
}

// proveApprovals keeps readiness eligibility separate from independent resolution reads.
// A stale historical approval can read any merge its commit contains, even when that reviewer
// made another merge. No ordering or whole-approval-validity gate can discard that read.
func proveApprovals(p *PullRequest, merges []string, exact bool, answers map[conflicts.ForwardMergePair]conflicts.ForwardMergeAnswer, accounts map[string]conflictMerge) {
	unread := carryUnread(p.Number)
	coverage := unread
	if exact || merges != nil {
		coverage = approvalCoverage(*p, merges, answers, accounts)
		if !exact && !coverage.Ready {
			coverage = unread
		}
	}
	for i, a := range p.Approvals {
		proof := coverage
		if a.Commit != p.Head {
			suffix, ok := answers[conflicts.ForwardMergePair{From: a.Commit, To: p.Head}]
			switch {
			case !ok:
				if proof.Reason == "" {
					proof = unread
				}
			case !suffix.ForwardMergeOnly:
				// The approval does not carry: it is not ready, and keeps any refusal coverage
				// found, so the verdict names the merge that refusal names.
				proof = Readiness{Reason: proof.Reason}
			}
		}
		p.Approvals[i].Proof = proof
	}
}

// proveBaseUnknown proves p's approvals where the snapshot knows no head of p's base branch
// (baseHeads), so no range to Head can be read at its base. An approval that needs one, at an
// earlier commit or past a first approval at an earlier commit, is not ready, and its reason
// names the branch. That holds until p is retargeted or one open pull request heads the branch,
// so it is a refusal and no unread fact, which would let p hold lower pull requests. An approval
// at Head where the first approval is at Head too has no merge to read and stands; with p's
// review history unread it is unread, as at any base.
func proveBaseUnknown(p *PullRequest) {
	branch := "its base branch"
	if p.BaseRef != "" {
		branch = "base branch " + p.BaseRef
	}
	refused := Readiness{Reason: "the head of " + branch + " is not known"}
	coverage := refused
	switch {
	case p.ApprovalReads == nil || p.FirstApproved == "":
		coverage = carryUnread(p.Number)
	case p.FirstApproved == p.Head:
		coverage = Readiness{Ready: true}
	}
	for i, a := range p.Approvals {
		proof := coverage
		if a.Commit != p.Head {
			proof = refused
		}
		p.Approvals[i].Proof = proof
	}
}

// carryUnread is the readiness of an approval of pull request number whose carry was not read.
func carryUnread(number int) Readiness {
	return Readiness{Unread: fmt.Sprintf("the approval carry of #%d", number)}
}

// approvalCoverage requires one independent, linked reviewer of each required merge. An unread
// candidate matters only when it could supply a missing read; a known maker never supplies one.
func approvalCoverage(p PullRequest, merges []string, answers map[conflicts.ForwardMergePair]conflicts.ForwardMergeAnswer, accounts map[string]conflictMerge) Readiness {
	unread := false
	for _, sha := range merges {
		merge, ok := accounts[sha]
		if !ok {
			unread = true
			continue
		}
		var reason string
		read, missing := false, false
		for _, a := range p.ApprovalReads {
			if refused := approvalRefusal(merge, a); refused != "" {
				if reason == "" {
					reason = refused
				}
				continue
			}
			if a.Commit == p.Head || a.Commit == sha {
				read = true
				break
			}
			suffix, ok := answers[conflicts.ForwardMergePair{From: a.Commit, To: p.Head}]
			if !ok {
				missing = true
				continue
			}
			if !slices.Contains(suffix.ConflictMerges, sha) {
				read = true
				break
			}
		}
		if read {
			continue
		}
		if missing {
			unread = true
			continue
		}
		if reason == "" {
			reason = fmt.Sprintf("merge %s resolved a conflict and has no independent approval", sha[:min(7, len(sha))])
		}
		return Readiness{Reason: reason}
	}
	if unread {
		return carryUnread(p.Number)
	}
	return Readiness{Ready: true}
}

// conflictMergeAccounts reads current links at most 50 commits per query. Git objects are
// immutable, but GitHub's account associations are not. Unchanged completed inputs are skipped
// before this function runs; a refused query waits for the pass's retry backoff.
func (e *Evaluator) conflictMergeAccounts(ctx context.Context, repo, token string, commits []string) (map[string]conflictMerge, bool) {
	accounts := make(map[string]conflictMerge, len(commits))
	if len(commits) > 0 && token == "" {
		return accounts, false
	}
	owner, name, _ := strings.Cut(repo, "/")
	for batch := range slices.Chunk(commits, 50) {
		var declarations, objects strings.Builder
		variables := map[string]any{"owner": owner, "name": name}
		for i, sha := range batch {
			fmt.Fprintf(&declarations, ",$oid%d:GitObjectID!", i)
			fmt.Fprintf(&objects, "c%d:object(oid:$oid%d){... on Commit{author{user{login}} committer{user{login}}}}", i, i)
			variables[fmt.Sprintf("oid%d", i)] = sha
		}
		query := "query($owner:String!,$name:String!" + declarations.String() + "){repository(owner:$owner,name:$name){" + objects.String() + "}}"
		body, status, header, err := e.GitHub.GraphQL(ctx, token, query, variables)
		type actor struct {
			User *struct{ Login string }
		}
		var response struct {
			Data struct {
				Repository map[string]*struct{ Author, Committer *actor }
			}
			Errors []json.RawMessage
		}
		if err == nil {
			err = githubapp.CheckResponse(status, header, body)
		}
		if err == nil {
			err = json.Unmarshal(body, &response)
		}
		if err == nil && (len(response.Errors) > 0 || response.Data.Repository == nil) {
			err = errors.New("GitHub did not answer the commit accounts query")
		}
		if err != nil {
			e.log().Warn("dispatch: merge window: read conflict-merge accounts", "repository", repo, "error", err)
			continue
		}
		for i, sha := range batch {
			commit := response.Data.Repository[fmt.Sprintf("c%d", i)]
			if commit == nil {
				e.log().Warn("dispatch: merge window: GitHub omitted conflict-merge accounts", "repository", repo, "merge", sha)
				continue
			}
			merge := conflictMerge{Commit: sha}
			if commit.Author != nil && commit.Author.User != nil {
				merge.Author = commit.Author.User.Login
			}
			if commit.Committer != nil && commit.Committer.User != nil {
				merge.Committer = commit.Committer.User.Login
			}
			accounts[sha] = merge
		}
	}
	return accounts, len(accounts) == len(commits)
}

// ask asks the worker every question the verdicts of s need, 64 to a request and four requests
// at once, within askTimeout, and answers the answers it got and whether it got every one. A
// repository whose GitHub facts are unread asks nothing: every verdict that needs an answer is
// Not judged whatever it is. An answer of another method than conflicts.MethodVersion, a worker
// of another release's, is no answer: it is neither used nor kept, and the pass is not complete.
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

// publication is one repository's pass from its posts to its end: the request-counting context
// and the lease its posts run on, its token, its place in Repos (order), the patches it keeps for
// after every repository's creates, how many of its posts were not yet tried (left), whether its
// posting ended early (stopped, with due), whether every observation and post so far held (all),
// and finish, which records the pass and writes its log line.
type publication struct {
	ctx                      context.Context
	lease                    *pgxpool.Conn
	log                      *slog.Logger
	repo, owner, name, token string
	order                    int
	now                      time.Time
	cost                     *passCost
	heads                    []string
	patches                  []change
	left                     int
	stopped, all             bool
	due                      time.Time
	finish                   func(complete bool, due time.Time) time.Time
}

// stop ends p's posting, its pass due again at due (the zero time for the pass backoff).
func (p *publication) stop(due time.Time) {
	p.stopped, p.all, p.due = true, false, due
}

// change is one post at a head: a new run (create) or a patch of the published run's summary, with
// the new summary's hash and the head's published row. capWait is whether it patches the numbers
// of a wait for the queue cap, which keeps its title as the queue moves (headTitle): a patch of a
// verdict whose pull requests wait for the cap (WaitsForCap). A create, a queue stay's patch,
// whatever the title of the run it keeps, and a patch of a wait for a layer below it, which has no
// such numbers, are not.
type change struct {
	verdict HeadVerdict
	summary string
	create  bool
	capWait bool
	row     verdictRow
}

// failureFirst orders a failure before a success: a failure holds a merge, so a hold is posted
// before a pass.
func failureFirst(a, b change) int {
	return falseFirst(a.verdict.Conclusion != "failure", b.verdict.Conclusion != "failure")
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

// publish reads repository p's posted verdicts and observes its publications, creates a check run
// for each head whose conclusion or title differs from its posted verdict, failures first, and
// keeps the patch of each head whose summary alone differs for after every repository's creates
// (patch). It answers false where it could not read the posted verdicts. A replacement is
// unconfirmed durably before HTTP, without losing the old run's identity; only a successful
// response and journal commit confirm its replacement.
//
// A head with a queue stay (stays) gets no new run of either conclusion: GitHub may still hold the
// pull request in its queue, which its check admitted, and its queue place is unread, so no new
// success can be made of it either. The run published there keeps its conclusion and title, and
// only its summary is patched to say why; a head with no run published keeps none. A patch GitHub
// answers 404 or 410 for forgets the run as any patch does, so the head then has none, and a stay
// makes no new one in its place. A head the window keeps (HeadVerdict.Kept) gets nothing posted,
// not even its summary, until the queue read answers the move that keeps it.
func (e *Evaluator) publish(p *publication, verdicts []HeadVerdict, stays map[string][]int, reads *publicationReadBudget) bool {
	rows, err := e.readVerdicts(p.ctx, p.lease, p.repo)
	if err != nil {
		p.log.Error("dispatch: merge window: read the posted verdicts", "error", err)
		return false
	}
	p.heads = make([]string, len(verdicts))
	for k, v := range verdicts {
		p.heads[k] = v.Head
	}
	unread, observed := e.observePublications(p.ctx, p.lease, p.repo, p.owner, p.name, p.token, p.heads, rows, p.now, reads)
	p.all = p.all && observed
	var creates []change
	for _, v := range verdicts {
		row, ok := rows[v.Head]
		numbers := stays[v.Head]
		if v.Kept || len(numbers) > 0 {
			if !ok {
				p.cost.withheld++
				continue
			}
			p.cost.kept++
			if v.Kept {
				continue
			}
			kept := HeadVerdict{Head: v.Head, Conclusion: row.conclusion, Title: row.title, Summary: queueStaySummary(v, numbers)}
			if sum := summarySHA(kept.Summary); sum != row.summary {
				p.patches = append(p.patches, change{verdict: kept, summary: sum, row: row})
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
		switch {
		case !ok || !row.confirmed || row.conclusion != v.Conclusion || row.title != v.Title:
			creates = append(creates, change{verdict: v, summary: sum, create: true, row: row})
		case row.summary != sum:
			capWait := slices.ContainsFunc(v.PullRequests, func(r PullRequestVerdict) bool { return r.Kind == WaitsForCap })
			p.patches = append(p.patches, change{verdict: v, summary: sum, capWait: capWait, row: row})
		}
	}
	slices.SortStableFunc(creates, func(a, b change) int {
		return cmp.Or(failureFirst(a, b), strings.Compare(a.verdict.Head, b.verdict.Head))
	})
	p.left = len(creates) + len(p.patches)
	for _, c := range creates {
		if p.stopped {
			break
		}
		e.post(p, c)
	}
	return true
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

// renew reads repository p's check token again: one with a minute or less of its life left is
// minted anew (repoToken), as at the start of the repository's pass. A mint that fails ends p's
// posting; an App without Checks write is tried again in a minute, as at the start.
func (e *Evaluator) renew(p *publication) {
	if p.stopped {
		return
	}
	token, err := e.repoToken(p.ctx, p.owner, p.name, p.repo, &e.checkTokens, e.GitHub.RepositoryChecksToken)
	switch {
	case errors.Is(err, githubapp.ErrNoChecksWrite):
		e.noChecksWrite(p.log, p.repo)
		p.stop(e.clock().Now().Add(time.Minute))
	case err != nil:
		p.log.Error("dispatch: merge window: mint the repository's check token", "error", err)
		p.stop(time.Time{})
	default:
		p.token = token
	}
}

// post makes one post of repository p within PostsPerMinute and PostsPerHour, or for the numbers
// of a wait for the queue cap within CapWaitPostsPerMinute and CapWaitPostsPerHour. A refused
// reservation, a lost journal, GitHub's rate limit and a token GitHub no longer takes end p's
// posting (stop); any other failure leaves p incomplete and goes on.
func (e *Evaluator) post(p *publication, c change) {
	ctx, lease, log, repo := p.ctx, p.lease, p.log, p.repo
	perMinute, perHour := PostsPerMinute, PostsPerHour
	if c.capWait {
		perMinute, perHour = CapWaitPostsPerMinute, CapWaitPostsPerHour
	}
	reservation, due, err := e.reservePost(ctx, e.GitHub.TokenScope(p.token), e.clock().Now(), perMinute, perHour)
	if err != nil {
		log.Error("dispatch: merge window: reserve a check-write attempt", "error", err)
		p.stop(time.Time{})
		return
	}
	if reservation == 0 {
		p.cost.deferred = p.left
		p.stop(due)
		return
	}
	p.left--
	if err := beginPublication(ctx, lease, reservation, repo, c.verdict.Head, c.create); err != nil {
		// No HTTP call was made. The dead lease cannot write the journal, but this
		// exact unsent reservation may still be returned through the shared pool.
		_, _ = e.Pool.Exec(ctx, `delete from merge_window_post_attempts where id=$1`, reservation)
		log.Error("dispatch: merge window: journal the check-write intent", "error", err)
		p.stop(time.Time{})
		return
	}
	id := c.row.id
	if c.create {
		id, err = e.GitHub.CreateCheckRun(ctx, p.token, p.owner, p.name, githubapp.CheckRunPost{
			Name: CheckRunName, HeadSHA: c.verdict.Head, Conclusion: c.verdict.Conclusion,
			Title: c.verdict.Title, Summary: c.verdict.Summary, ExternalID: c.verdict.Head,
		})
	} else {
		err = e.GitHub.UpdateCheckRunOutput(ctx, p.token, p.owner, p.name, id, c.verdict.Title, c.verdict.Summary)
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
		if restoreErr := refusePublication(ctx, lease, reservation, repo, c.verdict.Head, c.create, c.row.confirmed); restoreErr != nil {
			log.Error("dispatch: merge window: record a refused check write", "error", restoreErr)
		}
	}
	if err != nil {
		p.cost.refused++
		p.all = false
		log.Error("dispatch: merge window: post the check run", "head", c.verdict.Head, "create", c.create, "error", err)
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
		case hasStatus && !c.create && (status.Status == 404 || status.Status == 410):
			// Only an answer establishing that the target is gone permits a new run.
			if _, err := lease.Exec(ctx, `delete from merge_window_verdicts where repo = $1 and head_sha = $2`, repo, c.verdict.Head); err != nil {
				log.Error("dispatch: merge window: forget a run GitHub refused to patch", "head", c.verdict.Head, "error", err)
			}
		}
		return
	}
	if err := confirmPublication(ctx, lease, reservation, repo, c.verdict, id, c.summary, at, c.create || c.row.confirmed); err != nil {
		// This may be a response from a session whose gate a successor now owns.
		// Record only this attempt's receipt, never its old verdict or completion.
		e.publicationReceipt(reservation, id)
		p.all = false
		log.Error("dispatch: merge window: record the posted check run", "head", c.verdict.Head, "error", err)
		return
	}
	if c.create {
		p.cost.created++
	} else {
		p.cost.patched++
	}
}

// end ends repository p's pass: where its posting ran to the end, it prunes the posted verdicts and
// the publication intents of heads gone past verdictRowLife; then it records the pass and writes
// its log line (p.finish), and answers when the repository's next pass is due.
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
	return p.finish(p.all, p.due)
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
