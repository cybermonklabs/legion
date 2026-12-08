package mergebot

import (
	"context"
	"log/slog"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

// GitHubReads is every read of GitHub the bot makes, and all it holds of GitHub: no method of it
// writes, so the path that records, ModePrint's, cannot enter a pull request in the merge queue,
// remove one or post a check run (check c-no-early-writes). mergebotgithub reads it through the
// App.
type GitHubReads interface {
	// PullRequest is pull request number of repo as GitHub holds it now.
	PullRequest(ctx context.Context, repo string, number int) (PullRequestState, error)
	// MergeGroupRuns is every workflow run GitHub made for the merge group of repo whose head
	// commit is sha, none where it made none.
	MergeGroupRuns(ctx context.Context, repo, sha string) ([]GroupRun, error)
	// FailedTargets is what run's jobs say of its failure (RunFailures).
	FailedTargets(ctx context.Context, repo string, run GroupRun) (RunFailures, error)
	// Changes is the change of pull request number of repo at head, FindCause's MemberChange. A
	// pull request whose head is no longer head answers Truncated, since its files now are not
	// the change GitHub's merge group held.
	Changes(ctx context.Context, repo string, number int, head string) (MemberChange, error)
}

// PullRequestState is a pull request as GitHub holds it now: its head, and whether it merged and
// when (MergedAt, zero where it did not).
type PullRequestState struct {
	Head     string
	Merged   bool
	MergedAt time.Time
}

// RunFailures is what a failed run's jobs say of its failure: Files, the failed-target file of
// each failed job of the run, a nil entry for one its file does not explain (FindCause's
// artifacts), and Cancelled, whether a job of the run was cancelled while another failed, which
// forbids the group to land (Cause.Cancelled; the rule is beside FailedTargetsStep).
type RunFailures struct {
	Files     [][]byte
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
}

// The bot's bounds.
const (
	// ResultsFresh is how long the bot keeps an issue's results at a head it read (Bot.Results)
	// before it reads them again: each pass that judges asks them of every pull request that every
	// other fact admits, and the read of a check CI proves reads GitHub, so a pass every few
	// seconds would read them as often. A pass recorded within it may miss a result recorded
	// since, which delays that pull request's entry into the recorded group by this long at most.
	ResultsFresh = time.Minute
	// ActiveFor is how long after its last evaluation of a repository a process's bot keeps
	// deciding its ended heads on its own tick: the evaluations come only to the process that
	// holds the window's lease, so one that has had none this long has handed the lease on.
	ActiveFor = time.Hour
	// StepInterval is the bot's tick: a step between evaluations decides the ended heads whose
	// merge-group runs had not completed at the last step.
	StepInterval = time.Minute
)

// Bot is the merge bot. Each pass of the merge window that judges a repository hands it the
// snapshot it judged and the evaluation it gave (OnEvaluation, the window's
// mergewindow.Evaluator.OnEvaluation), which it only keeps; its own loop (Run, Step) then records
// the group that evaluation builds, where it differs from the last one recorded, and the outcome
// of each pull-request head that left the merge queue. A repository whose mode is ModeOff gets
// nothing kept and nothing recorded.
//
// Results answers an issue's acceptance and before_merge results at a head: in Dispatch, the
// gate's own answer, api.GateResultsAt, which the results route's read makes too. Now is the bot's
// time, time.Now when nil.
type Bot struct {
	Modes   Modes
	Store   BotStore
	GitHub  GitHubReads
	Results func(ctx context.Context, issueKey, head string) (IssueResults, error)
	Log     *slog.Logger
	Now     func() time.Time

	once sync.Once
	wake chan struct{}
	mu   sync.Mutex
	// pending is each repository's newest evaluation no step has taken, and replaced how many
	// evaluations of it a newer one replaced before a step took them.
	pending  map[string]evaluated
	replaced map[string]int

	// The rest is the step's (Step), which runs one at a time.
	step     sync.Mutex
	lastSeen map[string]time.Time
	results  map[resultsKey]resultsRead
	outcomes map[string]*outcomeState
}

// evaluated is one evaluation the window handed the bot, at the moment it handed it.
type evaluated struct {
	at         time.Time
	snapshot   mergewindow.Snapshot
	evaluation mergewindow.Evaluation
}

// resultsKey is an issue's results at one head, and resultsRead the answer the bot read for them
// and when.
type resultsKey struct{ issue, head string }
type resultsRead struct {
	at      time.Time
	results IssueResults
}

func (b *Bot) init() {
	b.once.Do(func() {
		b.wake = make(chan struct{}, 1)
		b.pending, b.replaced = map[string]evaluated{}, map[string]int{}
		b.lastSeen, b.results, b.outcomes = map[string]time.Time{}, map[resultsKey]resultsRead{}, map[string]*outcomeState{}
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

// OnEvaluation keeps the evaluation e of repo's snapshot s, which a pass of the window judged, for
// the bot's next step, and wakes its loop. It reads nothing and waits for nothing, so no pass of
// the window waits on the bot, whatever its reads of GitHub or its records wait on: it runs inside
// the window's lease, before the pass posts. A repository in ModeOff is left out here. A newer
// evaluation of a repository replaces one no step has taken yet, which the step logs.
func (b *Bot) OnEvaluation(_ context.Context, repo string, s mergewindow.Snapshot, e mergewindow.Evaluation) {
	if b.Modes.Of(repo) == ModeOff {
		return
	}
	b.init()
	at := b.now()
	b.mu.Lock()
	if _, waiting := b.pending[repo]; waiting {
		b.replaced[repo]++
	}
	b.pending[repo] = evaluated{at: at, snapshot: s, evaluation: e}
	b.mu.Unlock()
	select {
	case b.wake <- struct{}{}:
	default:
	}
}

// Run runs a step at each wake OnEvaluation sends and at each StepInterval, until ctx ends.
func (b *Bot) Run(ctx context.Context) {
	b.init()
	tick := time.NewTicker(StepInterval)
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

// Step takes the evaluations kept since the last step and, for each repository in name order,
// records the group its newest one builds where it differs from the last group recorded
// (recordGroup); then, for each repository this process's bot evaluated within ActiveFor, it
// records the outcome of each head that left the merge queue since (recordOutcomes). A failed read
// or write is logged, and the next step tries again.
func (b *Bot) Step(ctx context.Context) {
	b.init()
	b.step.Lock()
	defer b.step.Unlock()
	b.mu.Lock()
	taken, replaced := b.pending, b.replaced
	b.pending, b.replaced = map[string]evaluated{}, map[string]int{}
	b.mu.Unlock()
	now := b.now()
	for key, read := range b.results {
		if now.Sub(read.at) >= ResultsFresh {
			delete(b.results, key)
		}
	}
	for _, repo := range slices.Sorted(maps.Keys(taken)) {
		if n := replaced[repo]; n > 0 {
			b.log().Info("dispatch: merge bot: newer evaluations replaced older ones before a step took them, and those build no group", "repo", repo, "replaced", n)
		}
		b.recordGroup(ctx, repo, taken[repo])
		b.lastSeen[repo] = taken[repo].at
	}
	for _, repo := range slices.Sorted(maps.Keys(b.lastSeen)) {
		if now.Sub(b.lastSeen[repo]) > ActiveFor {
			continue
		}
		b.recordOutcomes(ctx, repo, now)
	}
}

// recordGroup records the group seen, one evaluation of repo, builds (Build), with the results of
// each issue it needs and the outcomes the group size is read from, where it differs from the last
// group recorded of repo (sameGroup): a pass that changed nothing the group is made of records
// none.
func (b *Bot) recordGroup(ctx context.Context, repo string, seen evaluated) {
	log := b.log().With("repo", repo)
	outcomes, err := b.Store.LastOutcomes(ctx, repo, RateSample)
	if err != nil {
		log.Error("dispatch: merge bot: read the last outcomes", "error", err)
		return
	}
	id, err := uuid.NewV7()
	if err != nil {
		log.Error("dispatch: merge bot: make a group id", "error", err)
		return
	}
	group := Build(Input{Repo: repo, ID: id, Now: seen.at, Mode: b.Modes.Of(repo), Snapshot: seen.snapshot,
		Evaluation: seen.evaluation, Results: b.issueResults(ctx, log, seen), Outcomes: outcomes})
	last, held, err := b.Store.LastGroup(ctx, repo)
	if err != nil {
		log.Error("dispatch: merge bot: read the last group", "error", err)
		return
	}
	if held && sameGroup(last, group) {
		return
	}
	if _, err := b.Store.RecordGroup(ctx, group); err != nil {
		log.Error("dispatch: merge bot: record the group", "group", group.ID, "error", err)
		return
	}
	members := make([]int, len(group.Members))
	for k, m := range group.Members {
		members[k] = m.Number
	}
	log.Info("dispatch: merge bot: recorded the group it would build", "group", group.ID, "mode", group.Mode, "base", group.BaseSHA,
		"members", members, "size", group.Size, "failure_rate", group.FailureRate, "sample", group.Sample, "left_out", len(group.LeftOut))
}

// issueResults is the issue results Build needs of seen's admission list: those of each pull
// request that every other fact of Ready admits, since Ready asks the results last and no other
// pull request's are read. A pull request with no Dispatch issue has nothing to fail. One whose
// read fails is left out of the map, which Build reads as results not read, and logged.
func (b *Bot) issueResults(ctx context.Context, log *slog.Logger, seen evaluated) map[int]IssueResults {
	prs := make(map[int]mergewindow.PullRequest, len(seen.snapshot.PullRequests))
	for _, p := range seen.snapshot.PullRequests {
		prs[p.Number] = p
	}
	results := map[int]IssueResults{}
	for _, admission := range seen.evaluation.Admissions {
		pr, held := prs[admission.Number]
		if !held || !Ready(pr, admission, IssueResults{Read: true}, seen.snapshot.RequiredChecks).Ready {
			continue
		}
		if !pr.Rank.HasIssue {
			results[pr.Number] = IssueResults{Read: true}
			continue
		}
		key := resultsKey{issue: pr.Rank.IssueKey, head: pr.Head}
		if read, fresh := b.results[key]; fresh {
			results[pr.Number] = read.results
			continue
		}
		read, err := b.Results(ctx, key.issue, key.head)
		if err != nil {
			log.Warn("dispatch: merge bot: read the issue's results at the head", "number", pr.Number, "issue", key.issue, "head", key.head, "error", err)
			continue
		}
		b.results[key] = resultsRead{at: b.now(), results: read}
		results[pr.Number] = read
	}
	return results
}

// sameGroup is whether a and b are one group: one mode, one base, one size, the same members at the
// same heads in the same order, and the same pull requests left out in the same order for the same
// reasons. Their ids, pass times and the failure rate and sample a size was read from are not what
// a group is, nor is a rank a pull request is read at beside its place.
func sameGroup(a, b Group) bool {
	return a.Mode == b.Mode && a.BaseSHA == b.BaseSHA && a.Size == b.Size &&
		slices.EqualFunc(a.Members, b.Members, func(x, y Member) bool { return x.Number == y.Number && x.Head == y.Head }) &&
		slices.EqualFunc(a.LeftOut, b.LeftOut, func(x, y LeftOut) bool {
			return x.Number == y.Number && x.Reason == y.Reason && x.Check == y.Check && x.Behind == y.Behind && x.Fact == y.Fact
		})
}

// headKey is one pull request at one head.
type headKey struct {
	number int
	head   string
}
