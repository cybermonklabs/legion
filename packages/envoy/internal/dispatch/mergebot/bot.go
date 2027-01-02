package mergebot

import (
	"context"
	"log/slog"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// GitHubReads is the bot's read-only GitHub surface. Print mode uses only this surface, so it
// cannot enqueue or remove a pull request, push a staging ref or post a check run through it.
// mergebotgithub reads it through the App.
type GitHubReads interface {
	PullRequest(ctx context.Context, repo string, number int) (PullRequestState, error)
	MergeGroupRuns(ctx context.Context, repo, sha string) ([]GroupRun, error)
	RemovalEvent(ctx context.Context, repo string, number int, groupSHA string) (RemovalEvent, bool, error)
	FailedTargets(ctx context.Context, repo string, run GroupRun) (RunFailures, error)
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

type FailedJob struct {
	CheckRunID int64
	Name       string
	Evidence   FailedTargetEvidence
	SetupOnly  bool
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
	HeadSHA     string
	BaseSHA     string
	Completed   bool
	Conclusion  string
	CompletedAt time.Time
}

// BotStore is the records the bot reads and writes: Store's, and the queue reads after a moment,
// which the bot walks on from the read it walked last.
type BotStore interface {
	Store
	QueueReadsAfter(ctx context.Context, repo string, after time.Time, limit int) ([]QueueRead, error)
	LatestJudgement(ctx context.Context, repo string) (int64, error)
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
// clean-base-merge-only proof. A failed read is not ready. OwnCI reads the fact on the pull
// request's own ci beside those results (OwnCIReader, R16); where it is nil, the bot reads no such
// fact. The step that records a pass's evaluation gives, once, the fact the window's WouldTake read
// from GitHub in that pass for the same pull request, head and base branch, in place of a second
// read of GitHub in the same pass; it reads GitHub for each other fact, and no fact is given to a
// later pass. Now is the bot's time, time.Now when nil.
type Bot struct {
	Modes         Modes
	GroupSizes    GroupSizes
	Stacks        Stacks
	Store         BotStore
	GitHub        GitHubReads
	Stagings      StagingStore
	StagingGitHub StagingReads
	Results       func(ctx context.Context, issueKey, head, repo, base string, number int) (IssueResults, error)
	OwnCI         OwnCIReader
	GroupTargets  func(context.Context, Staging, int) (GroupTargetEvidence, error)
	Log           *slog.Logger
	Now           func() time.Time
	Builder       StagingBuilder
	Tokens        StagingTokens
	Teller        Teller
	Writes        LandWrites
	WindowLease   func(context.Context, func(context.Context) error) (bool, error)
	TimeoutClock  clock.Timeouts
	Intervals     Intervals
	// BuildTester tests the stagings that the build-service tester started. NewStagingTester names
	// the tester of each new staging: TesterBuild from the cutover, else the GitHub tester.
	BuildTester      *BuildTester
	NewStagingTester string
	// Rules reads the rules GitHub applies to a repository's default branch now. The bot reads them
	// before it starts a staging, and again at each guard of a landing (before each post and each
	// merge), and acts only where they are the rules the window judged under (Version). After a read
	// fails, the bot asks again only at the retry time it stored (readRules). Where Rules is nil the
	// rules are never current, so the bot starts and lands nothing.
	Rules mergewindow.BranchRulesReader

	rulesNoticed     map[string]string
	rulesFailures    map[string]rulesFailure
	staleBaseNoticed map[string]string

	stagingLogs     stagingLogState
	buildPassFailed sync.Map

	once           sync.Once
	wake           chan struct{}
	mu             sync.Mutex
	pending        map[string][]evaluated
	passes         map[string]time.Time
	dropped        map[string]int
	nextEvaluation uint64
	passOwnCI      map[string]map[passOwnCIKey]OwnCI

	step     sync.Mutex
	lastSeen map[string]time.Time
	latest   map[string]evaluated
	outcomes map[string]*outcomeState
	swept    map[string]bool
	sweep    map[string]map[string]headSweep

	ownMergesMu sync.Mutex
	ownMerges   map[string]ownMerge
}

// StagingBuilder builds a staging chain and pushes or deletes its refs through the worker. A
// request that pushes nothing merges a staged member's head on its base alone, where the bot checks
// a conflict result of GitHub's that would make the member leave.
type StagingBuilder interface {
	Stage(ctx context.Context, req conflicts.StageRequest) (conflicts.StageAnswer, error)
	DeleteStagingRefs(ctx context.Context, req conflicts.DeleteRefsRequest) error
}

// StagingTokens hands the bot the access each of its git writes and reads reaches GitHub with: a
// staging push, a ref delete, the forward-merge fetch, and the bot's own merge of a staged member's
// head on its base, which pushes nothing. workflows asks for the access that may also write
// .github/workflows/, which GitHub requires of a push that creates or updates a ref whose commits
// change a workflow file.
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

type evaluated struct {
	at         time.Time
	sequence   uint64
	refresh    bool
	snapshot   mergewindow.Snapshot
	evaluation mergewindow.Evaluation
	ownCI      map[passOwnCIKey]OwnCI
}

func (seen *evaluated) readinessCurrent() bool {
	return seen.snapshot.Unread == "" && seen.snapshot.GitHubReadinessCompleteAt != nil
}

func (b *Bot) init() {
	b.once.Do(func() {
		b.wake = make(chan struct{}, 1)
		b.pending = map[string][]evaluated{}
		b.passes = map[string]time.Time{}
		b.passOwnCI = map[string]map[passOwnCIKey]OwnCI{}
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
// the window's lease, before the pass posts. It takes with e the facts on the pull requests' own
// ci that WouldTake read from GitHub since Facts began this pass, and the step that first records e
// gives them in place of a second read. A repository in ModeOff is left out here.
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
	ownCI := b.passOwnCI[repo]
	delete(b.passOwnCI, repo)
	b.pending[repo] = append(queue, evaluated{at: at, sequence: b.nextEvaluation, snapshot: s, evaluation: e, ownCI: ownCI})
	b.mu.Unlock()
	b.Wake()
}

// Wake makes the bot's loop run a step, as a new evaluation does. The build tester's watch calls
// it on a change of one of the bot's Jobs or pods.
func (b *Bot) Wake() {
	b.init()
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
// It rechecks the latest evaluation's issue results after a lease-held window
// pass, which can see a retracted result without issuing a new judgement.
// It also retries a group whose recorded decision contains unread results, and builds the group
// again when a wait of one of its pull requests begins or ends (groupWaitsChanged).
// Stage and land also advance staging work; only land advances tested-tree checks.
func (b *Bot) Step(ctx context.Context) {
	b.init()
	ctx = store.WithBackgroundPass(ctx)
	b.step.Lock()
	defer b.step.Unlock()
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
		if seen, held := b.latest[repo]; held {
			seen.refresh = true
			b.latest[repo] = seen
		}
	}
	attempted := map[string]bool{}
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
			queue[0].ownCI = nil
			b.mu.Unlock()
			if seen.at.After(b.lastSeen[repo]) {
				b.lastSeen[repo] = seen.at
			}
			attempted[repo] = true
			retry, err := b.recordGroup(ctx, repo, seen, groupWaits{})
			if err != nil {
				break
			}
			seen.refresh, seen.ownCI = retry, nil
			b.latest[repo] = seen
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
		if seen, held := b.latest[repo]; held && !attempted[repo] {
			var known groupWaits
			rebuild := seen.refresh
			if !rebuild {
				known, rebuild = b.groupWaitsChanged(ctx, repo, seen.snapshot)
			}
			if rebuild {
				if retry, err := b.recordGroup(ctx, repo, seen, known); err == nil {
					seen.refresh = retry
					b.latest[repo] = seen
				}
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
		if (mode == ModeStage || finishesLanding(mode)) && b.Stagings != nil {
			claimed, err := b.claimStagingStep(ctx, repo)
			if err != nil {
				b.log().Warn("dispatch: merge bot: claim the staging step", "repo", repo, "error", err)
			} else if claimed {
				b.stageStep(ctx, repo)
			}
		}
	}
}

func (b *Bot) claimStagingStep(ctx context.Context, repo string) (bool, error) {
	intervals := b.intervals()
	interval := intervals.Staging
	if failed, _ := b.buildPassFailed.Load(repo); failed == true {
		interval += 2 * intervals.Step
	}
	return b.Stagings.ClaimStagingStep(ctx, repo, interval)
}

func (b *Bot) recordGroup(ctx context.Context, repo string, seen evaluated, known groupWaits) (unreadResults bool, err error) {
	if b.Modes.Of(repo) == ModeDrain || seen.evaluation.Judgement <= 0 || seen.evaluation.PassAt.IsZero() ||
		!seen.readinessCurrent() {
		return false, nil
	}
	log := b.log().With("repo", repo)
	latest, err := b.Store.LatestJudgement(ctx, repo)
	if err != nil {
		log.Error("dispatch: merge bot: read the latest judgement", "error", err)
		return false, err
	}
	if latest > seen.evaluation.Judgement {
		return false, nil
	}
	id, err := uuid.NewV7()
	if err != nil {
		log.Error("dispatch: merge bot: make a group id", "error", err)
		return false, err
	}
	var excluded map[int][]string
	var coolingDown map[int]bool
	var evidenceFor []int
	mode := b.Modes.Of(repo)
	if (mode == ModeStage || mode == ModeLand) && b.Stagings != nil {
		var landed map[int][]string
		if landed, err = b.Stagings.LandedHeads(ctx, repo, stagingCandidates(seen.snapshot)); err != nil {
			log.Error("dispatch: merge bot: read the heads it landed", "error", err)
			return false, err
		}
		seen = withoutLanded(seen, landed)
		candidates := stagingCandidates(seen.snapshot)
		excluded, err = b.Stagings.ExcludedHeads(ctx, repo, candidates)
		if err != nil {
			log.Error("dispatch: merge bot: read excluded heads", "error", err)
			return false, err
		}
		coolingDown = map[int]bool{}
		var unread []Member
		for _, c := range candidates {
			if head, read := known.heads[c.Number]; windowLeavesOut(seen.snapshot, c) || read && head == c.Head && known.waits[c.Number].Active {
				coolingDown[c.Number] = true
			} else if !read || head != c.Head {
				unread = append(unread, c)
			}
		}
		if len(unread) > 0 {
			var waits map[int]StagingCooldown
			if waits, err = b.Stagings.StagingMemberCooldowns(ctx, repo, unread); err != nil {
				log.Error("dispatch: merge bot: read the retry deadlines", "error", err)
				return false, err
			}
			for _, c := range unread {
				if waits[c.Number].Active {
					coolingDown[c.Number] = true
				}
			}
		}
		evidenceFor, err = b.Stagings.StagingEvidenceNumbers(ctx, repo)
		if err != nil {
			log.Error("dispatch: merge bot: read the in-flight and pending staging members", "error", err)
			return false, err
		}
	}
	results, reused := b.issueResults(ctx, log, repo, seen)
	group := Build(Input{Repo: repo, ID: id, Now: seen.evaluation.PassAt, Mode: mode, Snapshot: seen.snapshot,
		Evaluation: seen.evaluation, Results: results, Size: b.GroupSizes[repo], Excluded: excluded,
		CoolingDown: coolingDown, StacksProven: b.Stacks[repo], EvidenceFor: evidenceFor})
	group.OwnCIReused = reusedInRows(group, reused)
	inserted, err := b.Store.RecordGroup(ctx, group)
	if err != nil {
		log.Error("dispatch: merge bot: record the group", "group", group.ID, "error", err)
		return false, err
	}
	unreadResults = slices.ContainsFunc(group.LeftOut, func(left LeftOut) bool {
		return left.Fact == LeftOutFactIssueResults || left.Fact == LeftOutFactOwnCI
	})
	if !inserted {
		return unreadResults, nil
	}
	members := make([]int, len(group.Members))
	for k, m := range group.Members {
		members[k] = m.Number
	}
	log.Info("dispatch: merge bot: recorded the group it would build", "group", group.ID, "mode", group.Mode, "base", group.BaseSHA,
		"members", members, "size", group.Size, "left_out", len(group.LeftOut), "waits", group.Waits)
	return unreadResults, nil
}

// windowLeavesOut is whether the window judged s with m's head left out of what the bot takes. Such
// a head held no other there, so a group of that judgment may hold what conflicts with it, and the
// head waits for a judgment made after its deadline.
func windowLeavesOut(s mergewindow.Snapshot, m Member) bool {
	return s.Bot != nil && slices.Contains(s.Bot.Excluded, mergewindow.HeadRef{Number: m.Number, Head: m.Head})
}

func stagingCandidates(s mergewindow.Snapshot) []Member {
	candidates := make([]Member, len(s.PullRequests))
	for i, pr := range s.PullRequests {
		candidates[i] = Member{Number: pr.Number, Head: pr.Head}
	}
	return candidates
}

func withoutLanded(seen evaluated, landed map[int][]string) evaluated {
	if len(landed) == 0 {
		return seen
	}
	seen.snapshot.PullRequests = slices.DeleteFunc(slices.Clone(seen.snapshot.PullRequests), func(pr mergewindow.PullRequest) bool {
		return slices.Contains(landed[pr.Number], pr.Head)
	})
	seen.evaluation.Admissions = slices.DeleteFunc(slices.Clone(seen.evaluation.Admissions), func(a mergewindow.Admission) bool {
		return len(landed[a.Number]) > 0
	})
	return seen
}

func (b *Bot) noticeStaleBase(repo, base, main string) {
	if b.staleBaseNoticed[repo] == base {
		return
	}
	if b.staleBaseNoticed == nil {
		b.staleBaseNoticed = map[string]string{}
	}
	b.staleBaseNoticed[repo] = base
	b.log().Info("dispatch: merge bot waits for the window to read main: main moved from the base of the group",
		"repo", repo, "base", base, "main", main)
}

type groupWaits struct {
	heads map[int]string
	waits map[int]StagingCooldown
}

func (b *Bot) groupWaitsChanged(ctx context.Context, repo string, judged mergewindow.Snapshot) (groupWaits, bool) {
	if mode := b.Modes.Of(repo); mode != ModeStage && mode != ModeLand || b.Stagings == nil {
		return groupWaits{}, false
	}
	group, found, err := b.Store.LastGroup(ctx, repo)
	if err != nil {
		b.log().Warn("dispatch: merge bot: read the last group for its waits", "repo", repo, "error", err)
	}
	if err != nil || !found {
		return groupWaits{}, false
	}
	members := slices.Clone(group.Members)
	waited := map[int]bool{}
	for _, l := range group.LeftOut {
		if l.Reason == LeftOutCoolingDown || l.Reason == LeftOutBeyondSize {
			members = append(members, Member{Number: l.Number, Head: l.Head})
			waited[l.Number] = l.Reason == LeftOutCoolingDown
		}
	}
	if len(members) == 0 {
		return groupWaits{}, false
	}
	cooldowns, err := b.Stagings.StagingMemberCooldowns(ctx, repo, members)
	if err != nil {
		b.log().Warn("dispatch: merge bot: read the retry deadlines of the group", "repo", repo, "error", err)
		return groupWaits{}, false
	}
	known := groupWaits{heads: make(map[int]string, len(members)), waits: cooldowns}
	for _, m := range members {
		known.heads[m.Number] = m.Head
	}
	return known, slices.ContainsFunc(members, func(m Member) bool {
		return (cooldowns[m.Number].Active || windowLeavesOut(judged, m)) != waited[m.Number]
	})
}

func (b *Bot) issueResults(ctx context.Context, log *slog.Logger, repo string, seen evaluated) (map[int]IssueResults, map[int]ReusedOwnCI) {
	prs := make(map[int]mergewindow.PullRequest, len(seen.snapshot.PullRequests))
	for _, p := range seen.snapshot.PullRequests {
		prs[p.Number] = p
	}
	results := map[int]IssueResults{}
	reused := map[int]ReusedOwnCI{}
	bases := mergewindow.BaseHeads(seen.snapshot)
	for _, admission := range seen.evaluation.Admissions {
		pr, held := prs[admission.Number]
		if !held || !readyBeforeIssue(pr, &admission, seen.snapshot.DefaultBranch, bases[pr.BaseRef], seen.snapshot.Producer.DispatchApp).Ready {
			continue
		}
		passFact := seen.passOwnCI(pr)
		read, err := b.readIssue(ctx, repo, seen.snapshot.EventCIEvidence, pr, pr.Head, bases[pr.BaseRef], passFact)
		if err != nil {
			log.Warn("dispatch: merge bot: read the issue's results at the head", "number", pr.Number, "issue", pr.Rank.IssueKey, "head", pr.Head, "error", err)
			continue
		}
		results[pr.Number] = read
		if passFact != nil && read.CI != nil {
			reused[pr.Number] = ReusedOwnCI{Number: pr.Number, Head: pr.Head, Base: pr.BaseRef, State: passFact.State, Judgement: seen.evaluation.Judgement}
		}
	}
	return results, reused
}

func reusedInRows(g Group, reused map[int]ReusedOwnCI) []ReusedOwnCI {
	var rows []ReusedOwnCI
	take := func(number int, head string) {
		if fact, found := reused[number]; found && fact.Head == head {
			rows = append(rows, fact)
		}
	}
	for _, m := range g.Members {
		take(m.Number, m.Head)
	}
	for _, l := range g.LeftOut {
		take(l.Number, l.Head)
	}
	return rows
}

// SameGroup compares group contents, not their record ids, judgement ids or
// decision times. Only the claim fields of the rank affect departure routing. A left-out row's
// head and the window's verdicts (Verdicts) are the group's evidence, so a change of either is a
// new group. What a verdict names, and whether a left-out row's names are known, do not matter beside
// their texts, and a group that an older build recorded holds neither.
func SameGroup(a, b Group) bool {
	return a.Mode == b.Mode && a.BaseSHA == b.BaseSHA && a.Size == b.Size && a.Waits == b.Waits &&
		slices.EqualFunc(a.Members, b.Members, func(x, y Member) bool {
			return x.Number == y.Number && x.Head == y.Head && x.Lower == y.Lower && sameClaim(x.Rank, y.Rank)
		}) &&
		slices.EqualFunc(a.LeftOut, b.LeftOut, func(x, y LeftOut) bool {
			return x.Number == y.Number && x.Head == y.Head && x.Reason == y.Reason && x.Check == y.Check && x.Behind == y.Behind &&
				x.Fact == y.Fact && x.OwnReadiness == y.OwnReadiness && sameClaim(x.Rank, y.Rank)
		}) &&
		slices.EqualFunc(a.Verdicts, b.Verdicts, func(x, y WindowVerdict) bool {
			return x.Number == y.Number && x.Head == y.Head && x.Line == y.Line && x.Fact == y.Fact && x.Trunk == y.Trunk && x.DefaultBranch == y.DefaultBranch
		})
}

func sameClaim(a, b mergewindow.DeliveryRank) bool {
	return a.Known == b.Known && a.HasIssue == b.HasIssue && a.IssueKey == b.IssueKey
}

type headKey struct {
	number int
	head   string
}
