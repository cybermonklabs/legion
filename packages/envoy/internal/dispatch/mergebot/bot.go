package mergebot

import (
	"context"
	"log/slog"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
)

// GitHubReads is the bot's read-only GitHub surface. Print mode uses only this surface, so it
// cannot enqueue or remove a pull request, push a staging ref or post a check run through it.
// mergebotgithub reads it through the App.
type GitHubReads interface {
	// PullRequest is pull request number of repo as GitHub holds it now.
	PullRequest(ctx context.Context, repo string, number int) (PullRequestState, error)
	// MergeGroupRuns is every attempt of the required ci.yaml workflow's
	// merge_group runs at sha, in a caller-owned slice; none where GitHub made none.
	MergeGroupRuns(ctx context.Context, repo, sha string) ([]GroupRun, error)
	// RemovalEvent reads the whole bounded removal timeline and answers only a
	// unique event whose beforeCommit is groupSHA. Missing/ambiguous evidence
	// answers false; an incomplete read returns an error.
	RemovalEvent(ctx context.Context, repo string, number int, groupSHA string) (RemovalEvent, bool, error)
	// FailedTargets is what run's jobs say of its failure (RunFailures).
	FailedTargets(ctx context.Context, repo string, run GroupRun) (RunFailures, error)
	// Changes is the change of pull request number of repo at head, FindCause's MemberChange. A
	// pull request whose head is no longer head answers Truncated, since its files now are not
	// the change GitHub's merge group held.
	Changes(ctx context.Context, repo string, number int, head string) (MemberChange, error)
}

// PullRequestState is a pull request as GitHub holds it now: its head and base branch, whether it
// merged and when (MergedAt, zero where it did not), and the commit its merge made on the base
// branch (MergeCommit, empty where it did not merge).
type PullRequestState struct {
	Head        string
	Base        string
	BaseSHA     string
	Merged      bool
	Closed      bool
	MergedAt    time.Time
	MergeCommit string
}

// RemovalEvent is GitHub's authoritative queue-removal reason and time. Its
// clock is shared with Actions completion times, not database queue snapshots.
type RemovalEvent struct {
	Reason string
	At     time.Time
}

// FailedJob keeps a job's evidence and classification together. A nil TargetsFile
// is unexplained work; SetupOnly identifies a known setup step with no artifact.
type FailedJob struct {
	CheckRunID  int64
	Name        string
	TargetsFile []byte
	SetupOnly   bool
}

// RunFailures retains one entry per failed job, including unexplained work.
// Cancelled forbids landing when a sibling was cancelled (see FailedTargetsStep).
type RunFailures struct {
	Jobs      []FailedJob
	Cancelled bool
}

// GroupRun is one workflow run of a merge group's commit: its id, its attempt, whether it
// completed, its conclusion (GitHub's, empty before it completes) and when it completed.
type GroupRun struct {
	ID          int64
	Attempt     int
	Completed   bool
	Conclusion  string
	CompletedAt time.Time
}

// BotStore is the records the bot reads and writes: Store's, and the queue reads after a moment,
// which the bot walks on from the read it walked last.
type BotStore interface {
	Store
	// QueueReadsAfter answers repo's queue reads that began after after, oldest first, at most
	// limit of them.
	QueueReadsAfter(ctx context.Context, repo string, after time.Time, limit int) ([]QueueRead, error)
	// LatestJudgement is the repository's accepted evaluation marker, including
	// evaluations whose group did not change.
	LatestJudgement(ctx context.Context, repo string) (int64, error)
	// ClaimOutcomeStep uses the database clock to allow at most one claim per
	// interval across pods. It holds no connection while the outcome step runs.
	ClaimOutcomeStep(ctx context.Context, repo string, interval time.Duration) (bool, error)
}

// The bot's bounds.
const (
	// ActiveFor is how long after its last lease-held window pass a process's bot
	// keeps rechecking results and ended heads. OnPass refreshes it even when the
	// window has no new judgement.
	ActiveFor = time.Hour
	// The print-only day is compared the next day and OutcomeReach is 24 hours,
	// so minutes of latency change no outcome. Eight reads per seven-minute
	// claim permit about 70 reads/hour/repository: above the measured six runs
	// per hour at about five reads per failed run (N=4), far below 15,000/hour.
	// Each read gets 45 seconds; even eight timeouts use six minutes, leaving
	// margin before another claim. This rate claim is not a correctness lease.
	OutcomeInterval     = 7 * time.Minute
	OutcomeReadTimeout  = 45 * time.Second
	OutcomeReadsPerStep = 8
	// PendingLimit bounds the judgements retained while records fail. A pass
	// drops the oldest queued judgement beyond it, with one aggregate log.
	PendingLimit = 64
)

// GitHubCaller attributes both outcome reads and issue-result reads to the bot.
const GitHubCaller = "merge_bot"

// Bot is the merge bot. Each pass of the merge window that judges a repository hands it the
// snapshot it judged and the evaluation it gave (OnEvaluation, the window's
// mergewindow.Evaluator.OnEvaluation), which it only keeps; its own loop (Run, Step) then records
// the group that evaluation builds, where it differs from the last one recorded, and the outcome
// of each pull-request head that left the merge queue. A repository whose mode is ModeOff gets
// nothing kept and nothing recorded.
//
// Results reads the issue's acceptance:owner steps and before_merge checks for pull request
// number at head in repo (api.GateReader.ResultsAt). base is the judged head of that pull
// request's own base branch, from mergewindow.BaseHeads; acceptance at an earlier head needs a
// clean-base-merge-only proof. checks is that pull request's checks in the snapshot the bot judges
// (SnapshotChecksOf), which the read answers each check CI proves from. A failed read is not
// ready. Now is the bot's time, time.Now when nil.
type Bot struct {
	Modes         Modes
	GroupSizes    GroupSizes
	Stacks        Stacks
	Store         BotStore
	GitHub        GitHubReads
	Stagings      StagingStore
	StagingGitHub StagingReads
	Results       func(ctx context.Context, issueKey, head, repo, base string, number int, checks SnapshotChecks) (IssueResults, error)
	Log           *slog.Logger
	Now           func() time.Time
	Builder       StagingBuilder
	Tokens        StagingTokens
	Teller        Teller
	Flaky         FlakyRecord
	Writes        LandWrites
	// WindowLease runs a landing step under the merge window's lease, so no window pass and no
	// other process's step writes the repository's merges at the same time.
	WindowLease func(context.Context, func(context.Context) error) (bool, error)
	// TimeoutClock controls only GitHub read deadlines, not logical ages or
	// polling. Nil uses the real clock and OutcomeReadTimeout.
	TimeoutClock clock.Timeouts
	// Intervals are the bot's pauses; zero ones take the deployment's (intervals.go).
	Intervals Intervals

	stagingLogs stagingLogState

	once sync.Once
	wake chan struct{}
	mu   sync.Mutex
	// pending keeps every judged evaluation in order until its group record succeeds.
	pending        map[string][]evaluated
	passes         map[string]time.Time
	confirmed      map[string]readinessConfirmation
	dropped        map[string]int
	nextEvaluation uint64

	// The rest is the step's (Step), which runs one at a time.
	step     sync.Mutex
	lastSeen map[string]time.Time
	latest   map[string]evaluated
	outcomes map[string]*outcomeState
	// resultsReads counts this step's issue-results reads, by repository, which the step logs
	// when it ends; it is nil between steps.
	resultsReads stepResultsReads
	// swept holds each repository whose start sweep this process finished (sweepAtStart).
	swept map[string]bool
	// sweep holds, for each repository, what this process learned of the merge-bot check of the
	// bot's App at each head its sweeps reached (sweepHeads), so a sweep that one step's lease
	// cannot finish goes on at the next.
	sweep map[string]map[string]headSweep
}

// StagingBuilder builds a staging chain and pushes or deletes its refs through the worker.
type StagingBuilder interface {
	Stage(ctx context.Context, req conflicts.StageRequest) (conflicts.StageAnswer, error)
	DeleteStagingRefs(ctx context.Context, req conflicts.DeleteRefsRequest) error
}

// StagingTokens hands the bot the access each of its git writes reaches GitHub with: a staging
// push, a ref delete, and the forward-merge fetch. workflows asks for the access that may also
// write .github/workflows/, which GitHub requires of a push that creates or updates a ref whose
// commits change a workflow file.
type StagingTokens interface {
	StagingAccess(ctx context.Context, repo string, workflows bool) (StagingAccess, error)
}

// StagingAccess is the token one git write carries and the proxy it goes through, nil for none.
type StagingAccess struct {
	Token string
	Proxy *conflicts.Proxy
}

// Teller tells the issue why a member left a staging, once per staging and head.
type Teller interface {
	Tell(ctx context.Context, left StagingLeft) (told bool, err error)
}

// FailureContext is the staging's first red run, stored once and kept across retries.
// StartedAt is GitHub's start of that attempt, or its created_at when no start is given.
// merge_bot_stagings.first_failure stores it under these exact keys; a renamed field must keep them.
type FailureContext struct {
	Run       int64     `json:"Run"`
	Attempt   int       `json:"Attempt"`
	StartedAt time.Time `json:"StartedAt"`
}

// FlakyRecord reads confirmations of flaky targets at complete input keys.
type FlakyRecord interface {
	// Confirmed admits an exact target/key only when its record's confirmation is no later than
	// failedAt and its excluded runs do not contain failureRun. These identify the original
	// failed attempt and stay unchanged across staging retries. Missing, unreadable, incomplete
	// or unsupported records answer false and an error.
	Confirmed(ctx context.Context, repo, target, key string, failureRun int64, failedAt time.Time) (bool, error)
}

// evaluated is one evaluation the window handed the bot, at the moment it handed it.
type evaluated struct {
	at         time.Time
	sequence   uint64
	snapshot   mergewindow.Snapshot
	evaluation mergewindow.Evaluation
}

type readinessConfirmation struct {
	input   string
	started time.Time
}

func (b *Bot) init() {
	b.once.Do(func() {
		b.wake = make(chan struct{}, 1)
		b.pending = map[string][]evaluated{}
		b.passes = map[string]time.Time{}
		b.confirmed = map[string]readinessConfirmation{}
		b.lastSeen, b.latest, b.outcomes = map[string]time.Time{}, map[string]evaluated{}, map[string]*outcomeState{}
	})
}

func (b *Bot) now() time.Time {
	if b.Now == nil {
		return time.Now().UTC()
	}
	return b.Now().UTC()
}

func (b *Bot) log() *slog.Logger {
	if b.Log == nil {
		return slog.Default()
	}
	return b.Log
}

// WantsJudgement requests optional window metadata for every enabled bot repository.
func (b *Bot) WantsJudgement(repo string) bool {
	return b.Modes.Of(repo) != ModeOff
}

// OnEvaluation keeps the evaluation e of repo's snapshot s, which a pass of the window judged, for
// the bot's next step, and wakes its loop. It reads nothing and waits for nothing, so no pass of
// the window waits on the bot, whatever its reads of GitHub or its records wait on: it runs inside
// the window's lease, before the pass posts. A repository in ModeOff is left out here.
func (b *Bot) OnEvaluation(_ context.Context, repo string, s mergewindow.Snapshot, e mergewindow.Evaluation) {
	if b.Modes.Of(repo) == ModeOff {
		return
	}
	b.init()
	at := b.now()
	b.mu.Lock()
	queue := b.pending[repo]
	if len(queue) >= PendingLimit {
		count := len(queue) - PendingLimit + 1
		clear(queue[:count])
		queue = queue[count:]
		if b.dropped == nil {
			b.dropped = map[string]int{}
		}
		b.dropped[repo] += count
	}
	b.nextEvaluation++
	b.pending[repo] = append(queue, evaluated{at: at, sequence: b.nextEvaluation, snapshot: s, evaluation: e})
	b.mu.Unlock()
	select {
	case b.wake <- struct{}{}:
	default:
	}
}

// OnPass keeps the latest lease-held pass time without replacing a judged
// evaluation. It does no I/O and never waits for the step's GitHub reads.
func (b *Bot) OnPass(_ context.Context, repo string) {
	if b.Modes.Of(repo) == ModeOff {
		return
	}
	b.init()
	at := b.now()
	b.mu.Lock()
	b.passes[repo] = at
	b.mu.Unlock()
}

// OnReadinessConfirmed records the coverage of an unchanged evaluation without
// refreshing an evaluation made from different inputs. It performs no I/O.
func (b *Bot) OnReadinessConfirmed(repo, input string, started time.Time) {
	if b.Modes.Of(repo) == ModeOff || input == "" || started.IsZero() {
		return
	}
	b.init()
	b.mu.Lock()
	prev := b.confirmed[repo]
	if prev.started.After(started) || prev.started.Equal(started) && prev.input == input {
		b.mu.Unlock()
		return
	}
	b.confirmed[repo] = readinessConfirmation{input: input, started: started}
	b.mu.Unlock()
	select {
	case b.wake <- struct{}{}:
	default:
	}
}

func (b *Bot) readinessCurrent(repo string, seen *evaluated) bool {
	return b.readinessRemaining(repo, seen) >= 0
}

func (b *Bot) readinessRemaining(repo string, seen *evaluated) time.Duration {
	if seen.snapshot.Unread != "" {
		return -1
	}
	var started time.Time
	if at := seen.snapshot.GitHubReadinessCompleteAt; at != nil {
		started = *at
	}
	if seen.evaluation.InputFingerprint != "" {
		b.mu.Lock()
		confirmed := b.confirmed[repo]
		b.mu.Unlock()
		if confirmed.input == seen.evaluation.InputFingerprint && confirmed.started.After(started) {
			started = confirmed.started
		}
	}
	if started.IsZero() {
		return -1
	}
	return mergewindow.GitHubReadBound - b.now().Sub(started)
}

// Run runs a step at each wake OnEvaluation sends and at each Intervals.Step, until ctx ends.
func (b *Bot) Run(ctx context.Context) {
	b.init()
	tick := time.NewTicker(b.intervals().Step)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-b.wake:
		case <-tick.C:
		}
		b.Step(ctx)
	}
}

// Step records pending judged passes in order, retaining a pass on any failed record.
// It also rechecks the latest evaluation's issue results while this process is active,
// because a retracted result need not trigger a new window judgement.
// Stage and land also advance staging work; only land advances tested-tree checks.
func (b *Bot) Step(ctx context.Context) {
	b.init()
	b.step.Lock()
	defer b.step.Unlock()
	b.resultsReads = stepResultsReads{}
	defer func() {
		b.resultsReads.log(b.log())
		b.resultsReads = nil
	}()
	b.mu.Lock()
	repos := slices.Sorted(maps.Keys(b.pending))
	passes := b.passes
	b.passes = map[string]time.Time{}
	dropped := b.dropped
	b.dropped = nil
	b.mu.Unlock()
	now := b.now()
	for _, repo := range slices.Sorted(maps.Keys(dropped)) {
		b.log().Warn("dispatch: merge bot: oldest queued judgements dropped while records lagged",
			"repo", repo, "dropped", dropped[repo])
	}
	for repo, at := range passes {
		b.lastSeen[repo] = at
	}
	processed, blocked := map[string]bool{}, map[string]bool{}
	for _, repo := range repos {
		for {
			b.mu.Lock()
			queue := b.pending[repo]
			if len(queue) == 0 {
				delete(b.pending, repo)
				b.mu.Unlock()
				break
			}
			seen := queue[0]
			b.mu.Unlock()
			if seen.at.After(b.lastSeen[repo]) {
				b.lastSeen[repo] = seen.at
			}
			if !b.recordGroup(ctx, repo, seen) {
				blocked[repo] = true
				break
			}
			b.latest[repo], processed[repo] = seen, true
			b.mu.Lock()
			queue = b.pending[repo]
			if len(queue) != 0 && queue[0].sequence == seen.sequence {
				queue[0] = evaluated{}
				b.pending[repo] = queue[1:]
			}
			b.mu.Unlock()
		}
	}
	for _, repo := range slices.Sorted(maps.Keys(b.lastSeen)) {
		mode := b.Modes.Of(repo)
		if mode == ModeOff || now.Sub(b.lastSeen[repo]) > ActiveFor {
			continue
		}
		if !processed[repo] && !blocked[repo] {
			if seen, held := b.latest[repo]; held {
				b.recordGroup(ctx, repo, seen)
			}
		}
		claimed, err := b.Store.ClaimOutcomeStep(ctx, repo, OutcomeInterval)
		if err != nil {
			b.log().Warn("dispatch: merge bot: claim the outcome step", "repo", repo, "error", err)
			continue
		}
		if claimed {
			b.recordOutcomes(ctx, repo, now)
		}
		// A stage, drain or land bot built without its staging store stays dormant, as stageStep
		// does, rather than calling a method of a nil interface.
		if (mode == ModeStage || finishesLanding(mode)) && b.Stagings != nil {
			claimed, err := b.Stagings.ClaimStagingStep(ctx, repo, b.intervals().Staging)
			if err != nil {
				b.log().Warn("dispatch: merge bot: claim the staging step", "repo", repo, "error", err)
			} else if claimed {
				b.stageStep(ctx, repo)
			}
		}
	}
}

// recordGroup skips an obsolete evaluation before reading its issue results.
// RecordGroup repeats that check under its marker lock and owns deduplication,
// so a newer unchanged evaluation still advances the accepted judgement.
func (b *Bot) recordGroup(ctx context.Context, repo string, seen evaluated) bool {
	// Drain begins nothing, so it records no group for a later staging to start from. An
	// allocation failure supersedes this process's previous snapshot but contributes no record of
	// its own. Keeping it as latest prevents an old local judgement from being reused on the next
	// recheck.
	if b.Modes.Of(repo) == ModeDrain || seen.evaluation.Judgement <= 0 || seen.evaluation.PassAt.IsZero() ||
		!b.readinessCurrent(repo, &seen) {
		return true
	}
	log := b.log().With("repo", repo)
	latest, err := b.Store.LatestJudgement(ctx, repo)
	if err != nil {
		log.Error("dispatch: merge bot: read the latest judgement", "error", err)
		return false
	}
	if latest > seen.evaluation.Judgement {
		return true
	}
	id, err := uuid.NewV7()
	if err != nil {
		log.Error("dispatch: merge bot: make a group id", "error", err)
		return false
	}
	var excluded map[int][]string
	mode := b.Modes.Of(repo)
	if (mode == ModeStage || mode == ModeLand) && b.Stagings != nil {
		candidates := make([]Member, len(seen.snapshot.PullRequests))
		for i, pr := range seen.snapshot.PullRequests {
			candidates[i] = Member{Number: pr.Number, Head: pr.Head}
		}
		excluded, err = b.Stagings.ExcludedHeads(ctx, repo, candidates)
		if err != nil {
			log.Error("dispatch: merge bot: read excluded heads", "error", err)
			return false
		}
	}
	orders, orderResults, err := b.readPersonOrders(ctx, repo, seen)
	if err != nil {
		log.Error("dispatch: merge bot: read person orders", "error", err)
		return false
	}
	group := Build(Input{Repo: repo, ID: id, Now: seen.evaluation.PassAt, Mode: mode, Snapshot: seen.snapshot,
		Evaluation: seen.evaluation, Results: b.issueResults(ctx, log, repo, seen, orders), Size: b.GroupSizes[repo], Excluded: excluded, PersonOrders: orders,
		StacksProven: b.Stacks[repo]})
	outcome := func(number int) (bool, string, bool) {
		if slices.ContainsFunc(group.Members, func(m Member) bool { return m.Number == number && m.OrderLink != "" }) {
			return true, "", true
		}
		if i := slices.IndexFunc(group.LeftOut, func(l LeftOut) bool { return l.Number == number }); i >= 0 {
			return false, "left out of the group: " + string(group.LeftOut[i].Reason), true
		}
		return false, "", false
	}
	if !b.readinessCurrent(repo, &seen) {
		return true
	}
	inserted, err := b.Store.RecordGroup(ctx, group)
	if err != nil {
		log.Error("dispatch: merge bot: record the group", "group", group.ID, "error", err)
		return false
	}
	if !inserted {
		return true
	}
	// The journal says an order was followed only once the group that follows it is recorded: a
	// failed or rejected group write journals nothing. A journal write that fails after the group is
	// recorded leaves the order unjournalled, never journalled as followed by a group that is not.
	if err := b.journalPersonOrders(ctx, repo, orderResults, orders, outcome); err != nil {
		log.Error("dispatch: merge bot: journal person orders", "error", err)
		return false
	}
	members := make([]int, len(group.Members))
	for k, m := range group.Members {
		members[k] = m.Number
	}
	log.Info("dispatch: merge bot: recorded the group it would build", "group", group.ID, "mode", group.Mode, "base", group.BaseSHA,
		"members", members, "size", group.Size, "left_out", len(group.LeftOut), "waits", group.Waits)
	return true
}

// issueResults is the issue results Build needs of seen's admission list: those of each pull
// request that every other fact of Ready admits, since Ready asks the results last and no other
// pull request's are read. In stage and land mode, while the ruleset does not require Legion
// verification, they hold the issue's design gate, so a held head stays out of the group rather
// than ending each staging it enters not_ready (readIssue).
// One whose read fails is left out of the map, which Build reads as results not read, and logged.
func (b *Bot) issueResults(ctx context.Context, log *slog.Logger, repo string, seen evaluated, orders map[int]PersonOrderPlacement) map[int]IssueResults {
	prs := make(map[int]mergewindow.PullRequest, len(seen.snapshot.PullRequests))
	for _, p := range seen.snapshot.PullRequests {
		prs[p.Number] = p
	}
	results := map[int]IssueResults{}
	bases := mergewindow.BaseHeads(seen.snapshot)
	for _, admission := range heldAdmissions(seen.evaluation, orders) {
		pr, held := prs[admission.Number]
		if order, ok := orders[admission.Number]; ok && liftsHold(seen.evaluation, admission, order) {
			admission.Kind = mergewindow.Free
		}
		if !held || !Ready(pr, admission, IssueResults{Read: true}, seen.snapshot.DefaultBranch, bases[pr.BaseRef]).Ready {
			continue
		}
		read, err := b.readIssue(ctx, repo, pr, pr.Head, bases[pr.BaseRef])
		// readIssue reads nothing for a pull request with no issue, a design gate that is not open
		// or a bot with no results reader, so the step counts none of those answers.
		if pr.Rank.HasIssue && !read.DesignGateNotOpen && b.Results != nil {
			b.resultsReads.add(repo, pr.Rank.IssueKey, read, err)
		}
		if err != nil {
			log.Warn("dispatch: merge bot: read the issue's results at the head", "number", pr.Number, "issue", pr.Rank.IssueKey, "head", pr.Head, "error", err)
			continue
		}
		results[pr.Number] = read
	}
	return results
}

// SameGroup compares group contents, not their record ids, judgement ids or
// decision times. A rank does not matter beside the member's resulting place.
func SameGroup(a, b Group) bool {
	return a.Mode == b.Mode && a.BaseSHA == b.BaseSHA && a.Size == b.Size && a.Waits == b.Waits &&
		slices.EqualFunc(a.Members, b.Members, func(x, y Member) bool {
			return x.Number == y.Number && x.Head == y.Head && x.Lower == y.Lower && x.OrderLink == y.OrderLink && slices.Equal(x.OrderHolders, y.OrderHolders)
		}) &&
		slices.EqualFunc(a.LeftOut, b.LeftOut, func(x, y LeftOut) bool {
			return x.Number == y.Number && x.Reason == y.Reason && x.Check == y.Check && x.Behind == y.Behind && x.Fact == y.Fact
		})
}

// headKey is one pull request at one head.
type headKey struct {
	number int
	head   string
}
