package mergebot_test

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotstore"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
)

// fakeReads is mergebot.GitHubReads over a GitHub the test sets: each pull request as GitHub holds
// it, each merge group's runs, each run's failed-target files and each pull request's change at its
// head. It records each read it answers (asked). An unconfigured pull request or change fails the
// test. Unconfigured run and failed-target reads return empty results; removal reads return no
// event. Where hold is set, each read sends what it reads on arrived and waits until hold is
// closed or its context ends.
type fakeReads struct {
	t        *testing.T
	mu       sync.Mutex
	pulls    map[int]mergebot.PullRequestState
	runs     map[string][]mergebot.GroupRun
	files    map[int64][][]byte
	changes  map[int]mergebot.MemberChange
	removals map[string]mergebot.RemovalEvent
	asked    []string
	hold     chan struct{}
	arrived  chan string
}

func newFakeReads(t *testing.T) *fakeReads {
	return &fakeReads{t: t, pulls: map[int]mergebot.PullRequestState{}, runs: map[string][]mergebot.GroupRun{},
		files: map[int64][][]byte{}, changes: map[int]mergebot.MemberChange{}, removals: map[string]mergebot.RemovalEvent{}}
}

// read records what, and waits where the fake holds its reads.
func (f *fakeReads) read(ctx context.Context, what string) error {
	f.mu.Lock()
	f.asked = append(f.asked, what)
	hold, arrived := f.hold, f.arrived
	f.mu.Unlock()
	if hold == nil {
		return nil
	}
	select {
	case arrived <- what:
	default:
	}
	select {
	case <-hold:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// reads is every read the fake answered, in order.
func (f *fakeReads) reads() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.asked)
}

func (f *fakeReads) PullRequest(ctx context.Context, repo string, number int) (mergebot.PullRequestState, error) {
	if err := f.read(ctx, fmt.Sprintf("pull %d", number)); err != nil {
		return mergebot.PullRequestState{}, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	pr, held := f.pulls[number]
	if !held {
		f.t.Errorf("the bot read #%d of %s, which the fake GitHub does not hold", number, repo)
	}
	return pr, nil
}

func (f *fakeReads) MergeGroupRuns(ctx context.Context, _ string, sha string) ([]mergebot.GroupRun, error) {
	if err := f.read(ctx, "runs "+sha); err != nil {
		return nil, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.runs[sha]), nil
}

func (f *fakeReads) RemovalEvent(ctx context.Context, _ string, number int, group string) (mergebot.RemovalEvent, bool, error) {
	if err := f.read(ctx, fmt.Sprintf("removal %d %s", number, group)); err != nil {
		return mergebot.RemovalEvent{}, false, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	event, found := f.removals[fmt.Sprintf("%d/%s", number, group)]
	return event, found, nil
}

func (f *fakeReads) FailedTargets(ctx context.Context, _ string, run mergebot.GroupRun) (mergebot.RunFailures, error) {
	if err := f.read(ctx, fmt.Sprintf("failed targets %d", run.ID)); err != nil {
		return mergebot.RunFailures{}, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	return mergebot.RunFailures{Jobs: failureEntries(f.files[run.ID]...)}, nil
}

func (f *fakeReads) Changes(ctx context.Context, _ string, number int, head string) (mergebot.MemberChange, error) {
	if err := f.read(ctx, fmt.Sprintf("changes %d", number)); err != nil {
		return mergebot.MemberChange{}, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	change, held := f.changes[number]
	if !held || head != botHead(number) {
		f.t.Errorf("the bot read the change of #%d at %s, which the fake GitHub does not hold", number, head)
	}
	return change, nil
}

// clock is a time a test moves, the bot's Now.
type clock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *clock) set(at time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = at
}

// queueRead records one read of repo's merge queue as the window's queue read writes it
// (delivery's recordQueueRead): each group's head commit and its entries, front first.
func queueRead(t *testing.T, pool *store.Pool, repo string, readAt time.Time, groups ...mergebot.QueueGroup) {
	t.Helper()
	var parts []string
	for _, g := range groups {
		var entries []string
		for _, e := range g.Entries {
			entries = append(entries, fmt.Sprintf(`{"number": %d, "head": %q, "position": %d}`, e.Number, e.Head, e.Position))
		}
		sha := ""
		if g.GroupSHA != "" {
			sha = fmt.Sprintf(`"group_sha": %q, `, g.GroupSHA)
		}
		parts = append(parts, fmt.Sprintf(`{%s"entries": [%s]}`, sha, strings.Join(entries, ", ")))
	}
	if _, err := pool.Exec(t.Context(), `insert into merge_bot_queue_reads (repo, read_at, groups) values ($1, $2, $3::jsonb)`,
		repo, readAt, "["+strings.Join(parts, ", ")+"]"); err != nil {
		t.Fatal(err)
	}
}

// group is the merge group at sha holding the pull requests numbers, at their heads, from place
// first on.
func group(sha string, first int, numbers ...int) mergebot.QueueGroup {
	g := mergebot.QueueGroup{GroupSHA: sha}
	for k, n := range numbers {
		g.Entries = append(g.Entries, mergebot.QueueEntry{Number: n, Head: botHead(n), Position: first + k})
	}
	return g
}

// outcomeText is an outcome as one line, its time as its offset from botPassAt.
func outcomeText(o mergebot.Outcome) string {
	return fmt.Sprintf("#%d %s at %s group %s run %d test %q", o.Number, o.Kind, o.At.Sub(botPassAt), o.GroupSHA, o.Run, o.Test)
}

// recordedOutcomes is every outcome of botRepo recorded around botPassAt, one line each, in number
// order.
func recordedOutcomes(t *testing.T, s *mergebotstore.Store) []string {
	t.Helper()
	outcomes, err := s.OutcomesBetween(t.Context(), botRepo, botPassAt.Add(-48*time.Hour), botPassAt.Add(48*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	slices.SortFunc(outcomes, func(a, b mergebot.Outcome) int { return a.Number - b.Number })
	lines := make([]string, len(outcomes))
	for k, o := range outcomes {
		lines[k] = outcomeText(o)
	}
	return lines
}

// evaluate hands the bot an evaluation of botRepo that admits nothing, so its steps read the
// repository's queue.
func evaluate(t *testing.T, pool *store.Pool, bot *mergebot.Bot) {
	deliverEvaluation(t, pool, bot, botRepo, mergewindow.Snapshot{Repo: botRepo, DefaultBranch: botBranch, BaseSHA: botBaseSHA,
		RequiredChecks: botRequired}, mergewindow.Evaluation{PassAt: botPassAt})
}

// deliverEvaluation models a numbered, explicitly timed judgement. The real
// evaluator obtains both fields while it holds the window lease.
func deliverEvaluation(t *testing.T, pool *store.Pool, bot *mergebot.Bot, repo string, snapshot mergewindow.Snapshot, evaluation mergewindow.Evaluation) {
	t.Helper()
	if evaluation.Judgement == 0 {
		evaluation.Judgement = storetest.Judgement(t, pool, evaluation.PassAt)
	}
	bot.OnEvaluation(t.Context(), repo, snapshot, evaluation)
}

// One outcome for each pull-request head when it ends, from the queue reads and the cause of the
// run that removed it. A read of the queue
// holds #1 in merge group g1, #2 and #3 together in g2, #4 in g4, #5 in g5 and #6 in g6; the next
// read holds #6 alone. On GitHub #1 merged; g2's run failed, and its one failed test reads a/a.go,
// which #3's change touches and neither #1's nor #2's does; g4's ending run was
// cancelled, and g5 has no concluded attempt. Record #1 landed, #3 own failure,
// #2 non-own failure, and #4 and #5's proved removals with no bound run.
// Record nothing for still-queued #6. A later conclusion at g5 records its cause
// but cannot reclassify or retime that already observed removal.
func TestMergeBotRecordsOneOutcomeForEachHeadThatEnded(t *testing.T) {
	t.Parallel()
	requireDatabaseInCI(t)
	pool := storetest.Open(t).Pool
	s := mergebotstore.New(pool)
	gh := newFakeReads(t)
	now := &clock{now: botPassAt}
	bot := &mergebot.Bot{Modes: mergebot.Modes{botRepo: mergebot.ModePrint}, GroupSizes: mergebot.GroupSizes{botRepo: 4}, Store: s, GitHub: gh, Now: now.Now,
		Results: func(context.Context, string, string, string, string, int) (mergebot.IssueResults, error) {
			return mergebot.IssueResults{Read: true}, nil
		}}

	queueRead(t, pool, botRepo, botPassAt.Add(-30*time.Minute),
		group("g1", 1, 1), group("g2", 2, 2, 3), group("g4", 4, 4), group("g5", 5, 5), group("g6", 6, 6))
	queueRead(t, pool, botRepo, botPassAt.Add(-20*time.Minute), group("g6-again", 1, 6))
	for _, n := range []int{2, 3, 4, 5} {
		gh.pulls[n] = mergebot.PullRequestState{Head: botHead(n)}
	}
	gh.pulls[1] = mergebot.PullRequestState{Head: botHead(1), Merged: true, MergedAt: botPassAt.Add(-25 * time.Minute)}
	gh.runs["g1"] = []mergebot.GroupRun{{ID: 11, Attempt: 1, Completed: true, Conclusion: "success", CompletedAt: botPassAt.Add(-26 * time.Minute)}}
	gh.runs["g2"] = []mergebot.GroupRun{{ID: 21, Attempt: 1, Completed: true, Conclusion: "failure", CompletedAt: botPassAt.Add(-22 * time.Minute)}}
	for _, number := range []int{2, 3} {
		gh.removals[fmt.Sprintf("%d/g2", number)] = mergebot.RemovalEvent{Reason: "failed_checks", At: botPassAt.Add(-21 * time.Minute)}
	}
	gh.runs["g4"] = []mergebot.GroupRun{{ID: 41, Attempt: 1, Completed: true, Conclusion: "cancelled", CompletedAt: botPassAt.Add(-24 * time.Minute)}}
	gh.runs["g5"] = []mergebot.GroupRun{{ID: 51, Attempt: 1}}
	gh.files[21] = [][]byte{failedTargets(t, true, aTest)}
	gh.changes[1] = change(1, "c.go")
	gh.changes[2] = change(2, "b/b.go")
	gh.changes[3] = change(3, "a/a.go")

	evaluate(t, pool, bot)
	for step := range 4 {
		if step != 0 {
			expireOutcomeClaim(t, pool)
		}
		before := len(gh.reads())
		bot.Step(t.Context())
		if used := len(gh.reads()) - before; used > 8 {
			t.Fatalf("bounded outcome step used %d reads; want at most 8", used)
		}
	}

	want := []string{
		outcomeText(mergebot.Outcome{Number: 1, Kind: mergebot.OutcomeLanded, At: botPassAt.Add(-25 * time.Minute), GroupSHA: "g1"}),
		outcomeText(mergebot.Outcome{Number: 2, Kind: mergebot.OutcomeLeftOther, At: botPassAt.Add(-22 * time.Minute), GroupSHA: "g2", Run: 21}),
		outcomeText(mergebot.Outcome{Number: 3, Kind: mergebot.OutcomeLeftOwnFailure, At: botPassAt.Add(-22 * time.Minute), GroupSHA: "g2", Run: 21, Test: "//a:a_test"}),
		outcomeText(mergebot.Outcome{Number: 4, Kind: mergebot.OutcomeLeftOther, At: botPassAt.Add(-20 * time.Minute), GroupSHA: "g4"}),
		outcomeText(mergebot.Outcome{Number: 5, Kind: mergebot.OutcomeLeftOther, At: botPassAt.Add(-20 * time.Minute), GroupSHA: "g5"}),
	}
	if got := recordedOutcomes(t, s); !slices.Equal(got, want) {
		t.Fatalf("after four bounded steps the bot recorded\n  %s\nwant\n  %s\nGitHub was read: %v", strings.Join(got, "\n  "), strings.Join(want, "\n  "), gh.reads())
	}
	if reads := gh.reads(); !slices.Contains(reads, "failed targets 21") || !slices.Contains(reads, "changes 3") || !slices.Contains(reads, "runs g4") {
		t.Fatalf("the bot read %v of GitHub; want g2's failed targets, #3's change and g4's runs among them", reads)
	}

	asked := len(gh.reads())
	expireOutcomeClaim(t, pool)
	bot.Step(t.Context())
	if got := recordedOutcomes(t, s); !slices.Equal(got, want) {
		t.Fatalf("a second step recorded\n  %s\nwant what the first did\n  %s", strings.Join(got, "\n  "), strings.Join(want, "\n  "))
	}
	if again := gh.reads()[asked:]; len(again) > 8 || slices.Contains(again, "pull 5") || !slices.Contains(again, "runs g5") || !slices.Contains(again, "runs g6-again") {
		t.Fatalf("the steady step read %v; want bounded group work without re-deciding the recorded head", again)
	}

	gh.mu.Lock()
	gh.runs["g5"] = []mergebot.GroupRun{{ID: 51, Attempt: 1, Completed: true, Conclusion: "failure", CompletedAt: botPassAt.Add(-5 * time.Minute)}}
	gh.mu.Unlock()
	expireOutcomeClaim(t, pool)
	bot.Step(t.Context())
	if got := recordedOutcomes(t, s); !slices.Equal(got, want) {
		t.Fatalf("a later g5 conclusion reclassified the observed removal\n  %s\nwant\n  %s", strings.Join(got, "\n  "), strings.Join(want, "\n  "))
	}
}

// A proved exit is recorded even without a concluded run. The accepted first
// outcome remains when the same head later re-enters the queue or CI concludes.
func TestObservedExitRemainsWhenTheSameHeadReturns(t *testing.T) {
	t.Parallel()
	requireDatabaseInCI(t)
	pool := storetest.Open(t).Pool
	s := mergebotstore.New(pool)
	gh := newFakeReads(t)
	now := &clock{now: botPassAt}
	bot := &mergebot.Bot{Modes: mergebot.Modes{botRepo: mergebot.ModePrint}, GroupSizes: mergebot.GroupSizes{botRepo: 4}, Store: s, GitHub: gh, Now: now.Now,
		Results: func(context.Context, string, string, string, string, int) (mergebot.IssueResults, error) {
			return mergebot.IssueResults{Read: true}, nil
		}}
	queueRead(t, pool, botRepo, botPassAt.Add(-3*time.Hour), group("g7", 1, 7), group("g8", 2, 8))
	queueRead(t, pool, botRepo, botPassAt.Add(-170*time.Minute))
	gh.pulls[7] = mergebot.PullRequestState{Head: botHead(7)}
	gh.pulls[8] = mergebot.PullRequestState{Head: botHead(8)}
	gh.runs["g7"] = []mergebot.GroupRun{{ID: 71, Attempt: 1}}
	gh.runs["g8"] = []mergebot.GroupRun{{ID: 81, Attempt: 1}}
	evaluate(t, pool, bot)
	bot.Step(t.Context())
	want := []string{
		outcomeText(mergebot.Outcome{Number: 7, Kind: mergebot.OutcomeLeftOther, At: botPassAt.Add(-170 * time.Minute), GroupSHA: "g7"}),
		outcomeText(mergebot.Outcome{Number: 8, Kind: mergebot.OutcomeLeftOther, At: botPassAt.Add(-170 * time.Minute), GroupSHA: "g8"}),
	}
	if got := recordedOutcomes(t, s); !slices.Equal(got, want) {
		t.Fatalf("the complete empty queue did not record the unbound exits: %v; want %v", got, want)
	}

	queueRead(t, pool, botRepo, botPassAt.Add(-160*time.Minute), group("g7-again", 1, 7))
	gh.mu.Lock()
	gh.runs["g7"] = []mergebot.GroupRun{{ID: 71, Attempt: 1, Completed: true, Conclusion: "failure", CompletedAt: botPassAt.Add(-150 * time.Minute)}}
	gh.mu.Unlock()
	now.set(botPassAt.Add(4 * time.Hour))
	evaluate(t, pool, bot)
	expireOutcomeClaim(t, pool)
	bot.Step(t.Context())
	if got := recordedOutcomes(t, s); !slices.Equal(got, want) {
		t.Fatalf("re-entry or a later CI conclusion replaced an established outcome: %v; want %v", got, want)
	}
}

// storedHead writes pull request number of repo at head in state as GitHub's pull_request
// envelope at at writes it (delivery's recordPullRequestHead): a complete read that names no
// issue, carrying the merge commit and the merge time only where mergedAt is set.
func storedHead(t *testing.T, pool *store.Pool, repo string, number int, head, state string, at time.Time, mergedAt *time.Time) {
	t.Helper()
	row := delivery.PullRequestHead{
		Repo: repo, Number: number, HeadSHA: head, HeadRef: fmt.Sprintf("legion/work-%d", number), BaseRef: botBranch, State: state,
		AttributionSource: "none", AttributionComplete: true, Title: "the work",
		URL: fmt.Sprintf("https://github.com/%s/pull/%d", repo, number), EventAt: &at, CheckedAt: &at, FromEvent: true,
	}
	if mergedAt != nil {
		row.MergeCommitSHA, row.MergedAt = fmt.Sprintf("merge%035d", number), mergedAt
	}
	if err := delivery.UpsertPullRequestHead(t.Context(), pool, nil, row); err != nil {
		t.Fatal(err)
	}
}

// storedLegacySpelling stores pull request number of repo merged at head at mergedAt with plain
// SQL, under that exact spelling of the repository. delivery.UpsertPullRequestHead lands a write on
// the spelling already stored, so only plain SQL keeps a second spelling of one pull request: the
// duplicate StoredMerge answers as ambiguous.
func storedLegacySpelling(t *testing.T, pool *store.Pool, repo string, number int, head string, mergedAt time.Time) {
	t.Helper()
	if _, err := pool.Exec(t.Context(), `
		insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, event_at, checked_at, merge_commit_sha, merged_at)
		values ($1, $2, $3, $4, $5, 'merged', $6, $6, $7, $6)`,
		repo, number, head, fmt.Sprintf("legion/work-%d", number), botBranch, mergedAt, fmt.Sprintf("merge%035d", number)); err != nil {
		t.Fatalf("store %s#%d at %.7s under a second spelling: %v", repo, number, head, err)
	}
}

// storedMergeFailure is the bot's store whose read of a stored merge fails.
type storedMergeFailure struct{ mergebot.BotStore }

func (storedMergeFailure) StoredMerge(context.Context, string, int, string) (time.Time, int, error) {
	return time.Time{}, 0, errors.New("controlled stored merge read failure")
}

// A head that left the merge queue lands without a read of its pull request where Dispatch already
// stores GitHub's terminal merge of that pull request at that head, with its merge time, under any
// spelling of the repository, whether a complete queue read or only an incomplete one ended it.
// Every other store answer leaves the decision to GitHub's answer: no row, an open row the close
// never reached, a merged row with no merge time, a close without a merge, a merge at a later head,
// a merge of the same number in another repository, a merge of another number at the same head,
// two spellings of the repository that both hold the pull request at the head, and a failed store
// read. Each decision logs one line whose evidence tells a store hit, a GitHub read that found a
// merge the store lacked, and any other GitHub read apart.
func TestAStoredMergeAtTheEndedHeadLandsWithoutAPullRequestRead(t *testing.T) {
	t.Parallel()
	requireDatabaseInCI(t)
	const number, spelled = 1, "CybermonkLabs/Legion"
	head, later := botHead(number), botHead(number+100)
	opened, mergedAt, gone, laterMerge := botPassAt.Add(-40*time.Minute), botPassAt.Add(-25*time.Minute), botPassAt.Add(-20*time.Minute), botPassAt.Add(-10*time.Minute)
	otherMerge := botPassAt.Add(-24 * time.Minute)
	landed := mergebot.PullRequestState{Head: head, Merged: true, MergedAt: mergedAt}
	unmerged := mergebot.PullRequestState{Head: head}
	landedInG := mergebot.Outcome{Number: number, Kind: mergebot.OutcomeLanded, At: mergedAt, GroupSHA: "g"}
	leftG := mergebot.Outcome{Number: number, Kind: mergebot.OutcomeLeftOther, At: gone, GroupSHA: "g"}
	type row struct {
		repo        string
		number      int
		head, state string
		at          time.Time
		mergedAt    *time.Time
		legacy      bool
	}
	merged := row{repo: botRepo, number: number, head: head, state: "merged", at: mergedAt, mergedAt: &mergedAt}
	for _, tc := range []struct {
		name       string
		stored     []row
		incomplete bool
		storeFails bool
		github     mergebot.PullRequestState
		read       bool
		evidence   string
		want       mergebot.Outcome
	}{
		{name: "merged at the head", stored: []row{merged}, github: landed, evidence: "stored", want: landedInG},
		{name: "merged at the head after an incomplete queue read", stored: []row{merged}, incomplete: true,
			github: landed, evidence: "stored", want: mergebot.Outcome{Number: number, Kind: mergebot.OutcomeLanded, At: mergedAt}},
		{name: "merged at the head under GitHub's spelling of the repository", stored: []row{{repo: spelled, number: number, head: head, state: "merged", at: mergedAt, mergedAt: &mergedAt}},
			github: landed, evidence: "stored", want: landedInG},
		{name: "no stored row", github: landed, read: true, evidence: "recovered", want: landedInG},
		{name: "open at the head", stored: []row{{repo: botRepo, number: number, head: head, state: "open", at: opened}}, github: landed, read: true, evidence: "recovered", want: landedInG},
		{name: "merged without its merge time", stored: []row{{repo: botRepo, number: number, head: head, state: "merged", at: mergedAt}}, github: landed, read: true,
			evidence: "recovered", want: landedInG},
		{name: "closed without a merge", stored: []row{{repo: botRepo, number: number, head: head, state: "closed", at: gone}}, github: unmerged, read: true,
			evidence: "fallback reason=no_merge_at_head", want: leftG},
		{name: "merged at a later head", stored: []row{{repo: botRepo, number: number, head: later, state: "merged", at: laterMerge, mergedAt: &laterMerge}},
			github: mergebot.PullRequestState{Head: later, Merged: true, MergedAt: laterMerge}, read: true, evidence: "fallback reason=no_merge_at_head", want: leftG},
		{name: "merged in another repository", stored: []row{{repo: "cybermonklabs/other", number: number, head: head, state: "merged", at: mergedAt, mergedAt: &mergedAt}}, github: unmerged, read: true,
			evidence: "fallback reason=no_merge_at_head", want: leftG},
		{name: "another pull request merged at the head", stored: []row{{repo: botRepo, number: number + 1, head: head, state: "merged", at: mergedAt, mergedAt: &mergedAt}}, github: unmerged, read: true,
			evidence: "fallback reason=no_merge_at_head", want: leftG},
		{name: "two spellings of the repository hold the head", stored: []row{merged, {repo: spelled, number: number, head: head, at: otherMerge, legacy: true}},
			github: landed, read: true, evidence: "fallback reason=ambiguous", want: landedInG},
		{name: "the stored merge cannot be read", stored: []row{merged}, storeFails: true, github: landed, read: true,
			evidence: "fallback reason=store_error", want: landedInG},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := storetest.Open(t).Pool
			s := mergebotstore.New(pool)
			gh := newFakeReads(t)
			gh.pulls[number] = tc.github
			for _, r := range tc.stored {
				if r.legacy {
					storedLegacySpelling(t, pool, r.repo, r.number, r.head, r.at)
					continue
				}
				storedHead(t, pool, r.repo, r.number, r.head, r.state, r.at, r.mergedAt)
			}
			queueRead(t, pool, botRepo, botPassAt.Add(-30*time.Minute), group("g", 1, number))
			if tc.incomplete {
				queueRead(t, pool, botRepo, gone, mergebot.QueueGroup{GroupSHA: "unknown", Entries: []mergebot.QueueEntry{{Position: 1}}})
			} else {
				queueRead(t, pool, botRepo, gone)
			}
			var botStore mergebot.BotStore = s
			if tc.storeFails {
				botStore = storedMergeFailure{s}
			}
			var logs logtest.Buffer
			bot := &mergebot.Bot{Modes: mergebot.Modes{botRepo: mergebot.ModePrint}, GroupSizes: mergebot.GroupSizes{botRepo: 4}, Store: botStore, GitHub: gh,
				Now: func() time.Time { return botPassAt }, Log: slog.New(slog.NewTextHandler(&logs, nil))}
			evaluate(t, pool, bot)
			bot.Step(t.Context())

			pulls := 0
			for _, read := range gh.reads() {
				if read == fmt.Sprintf("pull %d", number) {
					pulls++
				}
			}
			if (pulls > 0) != tc.read {
				t.Errorf("the bot read #%d from GitHub %d times; want a read %v. GitHub was read: %v", number, pulls, tc.read, gh.reads())
			}
			if text := logs.String(); strings.Count(text, "merge evidence") != 1 || !strings.Contains(text, " evidence="+tc.evidence) {
				t.Errorf("the bot logged\n%s\nwant one merge evidence line with evidence=%s", text, tc.evidence)
			}
			if got, want := recordedOutcomes(t, s), []string{outcomeText(tc.want)}; !slices.Equal(got, want) {
				t.Fatalf("the bot recorded %v; want %v. GitHub was read: %v", got, want, gh.reads())
			}
		})
	}
}
