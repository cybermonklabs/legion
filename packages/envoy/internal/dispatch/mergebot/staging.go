package mergebot

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
)

const (
	StagingRefsKeep           = 6 * time.Hour
	CancelLimit               = 3
	StagingTransitionsPerStep = 8
)

// CancelledInFailedTargetsWork is the lost work of a run that runs again because its failed
// targets name a cancelled job, when the jobs read shows no job cancelled: the run is counted
// once all the same, toward the third loss of that work.
const CancelledInFailedTargetsWork = "cancelled job (failed targets)"

// StagingRun is a push run of a staging commit: its branch, and its check suite, which holds the
// check runs of its jobs at each of its attempts (zero where GitHub did not say).
type StagingRun struct {
	GroupRun
	Branch string
	Suite  int64
}

type stagingPushListing struct {
	staging uuid.UUID
	n       int
	runs    []StagingRun
}

type RunJob struct {
	CheckRunID                        int64
	Name, HeadSHA, Status, Conclusion string
	CompletedAt                       time.Time
	Steps, FailedSteps                int
	FailedInGroupsStep                bool
	FailedInSetupStep                 bool
}

type stagingLogState struct {
	mu      sync.Mutex
	refused map[string]time.Time
}

func (b *Bot) logTokenRefusal(repo, permission string, err error) {
	now := time.Now()
	b.stagingLogs.mu.Lock()
	defer b.stagingLogs.mu.Unlock()
	if b.stagingLogs.refused == nil {
		b.stagingLogs.refused = map[string]time.Time{}
	}
	key := repo + "\x00" + permission
	if at, ok := b.stagingLogs.refused[key]; ok && now.Sub(at) < time.Hour {
		return
	}
	b.stagingLogs.refused[key] = now
	b.log().Warn("dispatch: merge bot: staging needs "+permission, "repo", repo, "error", err)
}

const workflowDir = ".github/workflows/"

func (b *Bot) membersChangeWorkflows(ctx context.Context, repo string, members []Member) (bool, error) {
	if b.StagingGitHub == nil {
		return false, errors.New("the bot reads no member's changed files")
	}
	inWorkflowDir := func(path string) bool { return strings.HasPrefix(path, workflowDir) }
	for _, m := range members {
		change, err := b.StagingGitHub.Changes(ctx, repo, m.Number, m.Head)
		if err != nil {
			return false, fmt.Errorf("read #%d's changed files: %w", m.Number, err)
		}
		if change.Truncated || slices.ContainsFunc(change.Files, inWorkflowDir) ||
			slices.ContainsFunc(change.Added, inWorkflowDir) || slices.ContainsFunc(change.Removed, inWorkflowDir) {
			return true, nil
		}
	}
	return false, nil
}

func (b *Bot) stageStep(ctx context.Context, repo string) {
	if mode := b.Modes.Of(repo); mode != ModeStage && !finishesLanding(mode) {
		return
	}
	if b.Store == nil || b.Stagings == nil || b.Builder == nil || b.Tokens == nil || b.StagingGitHub == nil {
		return
	}
	if records, ok := b.Stagings.(LandStore); ok {
		defer func() {
			if err := b.advanceMainBuild(ctx, records, repo); err != nil {
				b.log().Warn("dispatch: merge bot: main build", "repo", repo, "error", err)
			}
		}()
	}
	if err := b.finishStagings(ctx, repo); err != nil {
		b.log().Warn("dispatch: merge bot: finish staging", "repo", repo, "error", err)
	}
	// The sweep settles recorded merges and takes back successes no merge holds, whatever the
	// rules: only new posts and merges wait for a judgment that lets the bot land (landing.step).
	if mode := b.Modes.Of(repo); mode == ModeDrain || mode == ModeLand {
		b.sweepUnmergedChecks(ctx, repo)
	}
	cache := causeCache{}
	budget := outcomeState{budget: outcomeReadBudget{left: OutcomeReadsPerStep}}
	for range StagingTransitionsPerStep {
		s, dbNow, ok, err := b.Stagings.InFlightStaging(ctx, repo)
		if err != nil {
			b.log().Warn("dispatch: merge bot: read staging", "repo", repo, "error", err)
			return
		}
		var moved bool
		if !ok {
			b.buildPassFailed.Delete(repo)
			moved, err = b.startStaging(ctx, repo, &budget)
		} else {
			moved, err = b.advanceStaging(ctx, s, dbNow, &cache)
		}
		if err != nil {
			b.log().Warn("dispatch: merge bot: staging step", "repo", repo, "error", err)
			return
		}
		if !moved {
			return
		}
		if ok {
			if ended, found, err := b.Stagings.Staging(ctx, repo, s.ID); err != nil {
				b.log().Warn("dispatch: merge bot: read ended staging", "repo", repo, "error", err)
				return
			} else if found && !ended.EndedAt.IsZero() {
				if ended.Tester == TesterBuild && b.BuildTester != nil {
					b.BuildTester.retire(ended)
				}
				if err := b.finishStagings(ctx, repo); err != nil {
					b.log().Warn("dispatch: merge bot: finish staging", "repo", repo, "error", err)
				}
				return
			}
		}
	}
}

func (b *Bot) startStaging(ctx context.Context, repo string, budget *outcomeState) (bool, error) {
	mode := b.Modes.Of(repo)
	if mode == ModeDrain {
		return false, nil
	}
	tester, err := b.newStagingTester()
	if err != nil {
		return false, err
	}
	seen, judged := b.latest[repo]
	if !judged || !seen.readinessCurrent() {
		return false, nil
	}
	if tester == TesterGitHub && seen.snapshot.Rules.Read {
		// A GitHub-tested group passes on the checks of its list at the staging commit (spec R21):
		// with an empty list nothing could pass it, so none starts. A list whose rules were not read
		// cannot be read, and the check of the rules below starts no group and says why
		// (currentRules).
		if list, _ := b.stagingChecks(repo, seen.snapshot); len(list) == 0 {
			b.noticeRules(repo, "no staging checks", func(log *slog.Logger) {
				log.Warn("dispatch: merge bot starts no GitHub-tested group: the list of checks that must pass at a staging commit is empty",
					"repo", repo, "required", seen.snapshot.RequiredChecks)
			})
			return false, nil
		}
	}
	if mode == ModeLand {
		if err := b.Stagings.SettleStageEraHalves(ctx, repo); err != nil {
			return false, err
		}
		if b.judgedLandingAllowed(repo) {
			if held, err := b.stackMergeInDoubt(ctx, repo); err != nil || held {
				return false, err
			}
		}
	}
	group, ok, err := b.Store.LastGroup(ctx, repo)
	if err != nil || !ok || group.Mode != mode {
		return false, err
	}
	inspect, fresh := b.stagingHalfPullReaders(repo, budget)
	openDrops := func(drops []StagingDrop) []StagingDrop {
		facts := make([]StagingPullFact, 0, len(drops))
		for _, d := range drops {
			if fact, err := inspect(ctx, d.Member.Number); err == nil {
				facts = append(facts, fact)
			}
		}
		return OpenStagingDrops(drops, facts)
	}
	skipHalf := func(selected StagingSelection, split Staging, half []int, drops []StagingDrop) error {
		if selected.CoolingDown {
			return nil
		}
		_, err := b.Stagings.ConsumeStagingHalf(ctx, repo, split.ID, half, openDrops(drops))
		return err
	}
	for range StagingTransitionsPerStep {
		split, half, hasHalf, err := b.Stagings.NextHalf(ctx, repo, inspect)
		if err != nil {
			return false, err
		}
		candidates := group.Members
		if hasHalf {
			candidates = StagingHalfMembers(split.Members, half)
		}
		selected, err := ReadStagingSelection(ctx, b.Stagings, repo, candidates, group)
		if err != nil {
			return false, err
		}
		if !selected.Matched {
			return false, nil
		}
		drops := selected.Drops
		if hasHalf && len(selected.Members) == 0 {
			if err := skipHalf(selected, split, half, drops); err != nil {
				return false, err
			}
			continue
		}
		if hasHalf && len(selected.ReadHeads) > 0 {
			verified := make([]Member, 0, len(selected.Members))
			readFailed := false
			for _, m := range selected.Members {
				if slices.Contains(selected.ReadHeads, m.Number) {
					current, err := fresh(ctx, m.Number)
					if err != nil || !current.Known || current.State.Closed || current.State.Merged || current.State.Head != m.Head {
						readFailed = true
						if drop, ok := freshHeadDrop(m, current, err); ok {
							drops = append(drops, drop)
						}
						continue
					}
				}
				verified = append(verified, m)
			}
			selected, err = ReadStagingSelection(ctx, b.Stagings, repo, verified, group)
			if err != nil {
				return false, err
			}
			drops = append(drops, selected.Drops...)
			if len(selected.Members) == 0 {
				if !readFailed {
					if err := skipHalf(selected, split, half, drops); err != nil {
						return false, err
					}
					continue
				}
				b.log().Warn("dispatch: merge bot: pending half has no current readable members; staging latest group", "repo", repo, "split", split.ID)
				selected, err = ReadStagingSelection(ctx, b.Stagings, repo, group.Members, group)
				if err != nil {
					return false, err
				}
				hasHalf = false
			}
		}
		members := selected.Members
		if len(members) == 0 {
			return false, nil
		}
		last, found, err := b.Stagings.LastAuthoritativeStaging(ctx, repo)
		if err != nil {
			return false, err
		}
		sameMode := mode != ModeLand || last.StartedMode == ModeLand && last.EndedMode == ModeLand
		if found && sameMode && last.BaseSHA == group.BaseSHA && sameStagingMembers(last.Members, members) && last.Tester == tester {
			if !hasHalf {
				return false, nil
			}
			if err := skipHalf(selected, split, half, drops); err != nil {
				return false, err
			}
			continue
		}
		if _, ok := b.membersAccess(ctx, repo, members); !ok {
			return false, nil
		}
		// The bot compares the live rules with the rules of the judgment it holds, so it starts no
		// group of a later judgment: a group another replica recorded from a later one, which may
		// have read other rules, waits until this replica holds that judgment. A group of an earlier
		// judgment can stand for a later one, since the store records a new group only where the
		// group changed, so the store's start also needs the judgment the bot holds to be the
		// current one (HeldJudgement). The bot reads the rules of the default branch again only here,
		// just before it starts the staging: a step that starts none makes no call.
		if group.Judgement > seen.evaluation.Judgement {
			return false, nil
		}
		if _, current := b.currentRules(ctx, repo, seen); !current {
			return false, nil
		}
		if b.mainMovedFrom(ctx, repo, mode, seen, group.BaseSHA) {
			return false, nil
		}
		id, err := uuid.NewV7()
		if err != nil {
			return false, err
		}
		staging := Staging{Repo: repo, ID: id, Group: group.ID, BaseSHA: group.BaseSHA, Members: members, StartedMode: mode, RequireCurrentGroup: true,
			HeldJudgement: seen.evaluation.Judgement, HeldRulesRef: seen.snapshot.DefaultBranch, HeldRulesVersion: seen.snapshot.Rules.Version, Tester: tester}
		var halfDrops []StagingDrop
		if hasHalf {
			staging.HalfOf = split.ID
			halfDrops = openDrops(drops)
		}
		return b.Stagings.StartStaging(ctx, staging, halfDrops)
	}
	return false, ErrStagingHalfSelectionBudget
}

func memberNumber(members []Member, number int) (Member, bool) {
	for _, m := range members {
		if m.Number == number {
			return m, true
		}
	}
	return Member{}, false
}
func sameStagingMembers(a, b []Member) bool {
	return slices.EqualFunc(a, b, func(a, b Member) bool { return a.Number == b.Number && a.Head == b.Head })
}

func (b *Bot) membersAccess(ctx context.Context, repo string, members []Member) (StagingAccess, bool) {
	workflows, err := b.membersChangeWorkflows(ctx, repo, members)
	if err != nil {
		b.logTokenRefusal(repo, "its members' changed files", err)
		return StagingAccess{}, false
	}
	access, err := b.Tokens.StagingAccess(ctx, repo, workflows)
	if err != nil {
		b.logTokenRefusal(repo, "Contents: write", err)
		return StagingAccess{}, false
	}
	return access, true
}

func (b *Bot) stagingRequest(ctx context.Context, s Staging) (conflicts.StageRequest, bool) {
	access, ok := b.membersAccess(ctx, s.Repo, s.Members)
	if !ok {
		return conflicts.StageRequest{}, false
	}
	req := conflicts.StageRequest{Repo: s.Repo, Token: access.Token, Proxy: access.Proxy, Base: s.BaseSHA, Members: make([]conflicts.StageMember, 0, len(s.Members))}
	for _, m := range s.Members {
		below := ""
		if m.Lower != 0 {
			lower, found := memberNumber(s.Members, m.Lower)
			if !found || lower.Head == "" {
				b.log().WarnContext(ctx, "dispatch: merge bot: staging request has no lower-layer head",
					"repo", s.Repo, "staging", s.ID, "number", m.Number, "lower", m.Lower)
				return conflicts.StageRequest{}, false
			}
			below = lower.Head
		}
		req.Members = append(req.Members, conflicts.StageMember{Number: m.Number, Head: m.Head, Below: below})
	}
	return req, true
}
func (b *Bot) advanceStaging(ctx context.Context, s Staging, dbNow time.Time, cache *causeCache) (bool, error) {
	mode := b.Modes.Of(s.Repo)
	if (finishesLanding(mode) || mode == ModeStage) && (s.Verdict == StagingPassed || s.Verdict == StagingLands) {
		return b.landStaging(ctx, s, dbNow)
	}
	moved, err := b.tryStagingTransition(ctx, s, dbNow, cache)
	if errors.Is(err, errPeerReadPending) {
		return false, nil
	}
	sentBuild := s.Tester == TesterBuild && s.SHA != "" && len(s.Pushes) > 0 && !s.Pushes[len(s.Pushes)-1].SentAt.IsZero()
	b.buildPassFailed.Store(s.Repo, sentBuild && err != nil)
	if moved {
		return moved, err
	}
	if reason := stagingStallReason(s, dbNow); reason != "" {
		if err != nil {
			b.log().Warn("dispatch: merge bot: transition could not move before ending stalled staging", "repo", s.Repo, "error", err)
		}
		ended, endErr := b.Stagings.EndStalledStaging(ctx, s.Repo, s.ID, s.Progress(), reason, b.endMode(s), b.departureIssueChanges(s))
		b.retireBuild(s, ended, endErr)
		return stagingCAS(ended, endErr)
	}
	if err == nil {
		return false, nil
	}
	if reason := buildStallReason(s, dbNow); reason != "" {
		ended, endErr := b.endStalledBuild(ctx, s, reason, err)
		if ended {
			b.buildPassFailed.Delete(s.Repo)
			return true, nil
		}
		if endErr != nil {
			err = endErr
		}
	}
	// A pass that failed on the write of a failure's cause had its verdict: the next pass writes it,
	// and the test limit does not lose the run on that failure.
	if limit, ok := b.testLimit(s); ok && !dbNow.Before(limit) && !causeWrite(err) {
		if lost, lossErr := b.loseUnendedTest(ctx, s, dbNow); lost || lossErr != nil {
			return lost, lossErr
		}
	}
	return false, err
}

func (b *Bot) endStalledBuild(ctx context.Context, s Staging, reason string, passErr error) (bool, error) {
	ended, err := b.Stagings.EndStalledStaging(ctx, s.Repo, s.ID, s.Progress(), reason, b.endMode(s), b.departureIssueChanges(s))
	b.retireBuild(s, ended, err)
	if err != nil {
		return false, errors.Join(passErr, err)
	}
	if ended {
		b.log().Warn("dispatch: merge bot: build staging ended stalled", "repo", s.Repo, "staging", s.ID, "reason", reason, "error", passErr)
	}
	return ended, nil
}

func endsStagingEarly(reason LeftOutReason) bool {
	return reason == LeftOutHeld || reason == LeftOutDraft || reason == LeftOutFromFork
}

func (b *Bot) tryStagingTransition(ctx context.Context, s Staging, dbNow time.Time, cache *causeCache) (bool, error) {
	group, found, err := b.Store.LastGroup(ctx, s.Repo)
	if err != nil {
		return false, err
	}
	if found {
		var held []StagingLeft
		for _, left := range group.LeftOut {
			if !endsStagingEarly(left.Reason) {
				continue
			}
			if m, member := memberNumber(s.Members, left.Number); member {
				departure := stagingLeft(s, m, LeftNotReady, 0, string(left.Reason), []int{})
				departure.IssueKey = departureIssue(m, left.Head, left.Rank)
				held = append(held, departure)
			}
		}
		if len(held) > 0 {
			n, run := stagingPushPosition(s.Pushes)
			for i := range held {
				held[i].Run = run
			}
			return b.endStaging(ctx, s, n, run, StagingNotReady, held, nil)
		}
	}
	if s.SHA == "" {
		req, ok := b.stagingRequest(ctx, s)
		if !ok {
			return false, nil
		}
		answer, err := b.Builder.Stage(ctx, req)
		if err != nil {
			return b.stagingWorkerError(ctx, s, err)
		}
		if answer.Conflict != nil {
			return b.endStaging(ctx, s, 0, 0, StagingConflict, stagingLefts(s, []int{answer.Conflict.Number}, LeftConflict, 0, strings.Join(answer.Conflict.Files, ", "), nil), nil)
		}
		return stagingCAS(b.Stagings.RecordStagingBuild(ctx, s.Repo, s.ID, answer.SHA, answer.Tree, answer.Commits))
	}
	if len(s.Pushes) == 0 {
		return b.intendStagingPush(ctx, s, 0, 0, PushFirst)
	}
	push := s.Pushes[len(s.Pushes)-1]
	if push.isKeyedRetry() {
		return b.endStaging(ctx, s, push.N, push.Run, StagingRetryUnproven, nil, nil)
	}
	if push.SentAt.IsZero() {
		req, ok := b.stagingRequest(ctx, s)
		if !ok {
			return false, nil
		}
		req.Push = true
		req.Ref = push.Ref
		req.ExpectSHA = s.SHA
		answer, err := b.Builder.Stage(ctx, req)
		if err != nil {
			return b.stagingWorkerError(ctx, s, err)
		}
		if answer.Changed {
			return b.endStaging(ctx, s, push.N, push.Run, StagingBuildChanged, nil, nil)
		}
		if !answer.Pushed || answer.SHA != s.SHA {
			return false, errors.New("staging worker did not confirm the intended SHA push")
		}
		return stagingCAS(b.Stagings.MarkPushSent(ctx, s.Repo, s.ID, push.N))
	}
	return b.stepTester(ctx, s, push, dbNow, cache)
}

func (b *Bot) stepTester(ctx context.Context, s Staging, push StagingPush, dbNow time.Time, cache *causeCache) (bool, error) {
	if len(push.Cancelled) > 0 {
		return b.cancelStaging(ctx, s, push, push.Cancelled, push.CancelNamed, push.CancelReason)
	}
	return b.testerOf(s).step(ctx, b, s, push, dbNow, cache)
}

// step moves a GitHub-tested push. The checks of the staging's list at its commit decide first
// (spec R21): where each passed, that is the pass, whatever an Actions run of the push still does
// or how it ended. The bot binds the push's run where GitHub lists it, and the run feeds only
// recovery, a failure's evidence and the clock of the wait for a listed check that is missing or
// still runs: from the run's completion (checkWaits), from the start grace where the bot cannot see
// the push's run, and up to the push's test limit (githubRunLimit) while the run runs. A check that
// has not ended then, or a verdict the bot still cannot read, has no result (spec, what must pass on
// a test branch), and the bot tests the same commit again. A run that the bot bound, and whose reads
// then fail, is a started run whose reads fail: the pass fails, and at the test limit the run is
// lost (loseUnendedTest). A failed listed check fails the group once the run's jobs and end show no
// lost or cancelled work that explains it (spec R3);
// a failed status, a failed check run of another App, or a failed check of another Actions run, is
// no job of the run: no lost or cancelled job of the run explains it, nor the run's own end. A
// later push tests the same commit again, which still holds the earlier push's checks: it judges
// its own alone (pushChecks). Both waits run from the run's completion as GitHub gives it.
func (githubGroupTester) step(ctx context.Context, b *Bot, s Staging, push StagingPush, dbNow time.Time, cache *causeCache) (bool, error) {
	var runs []StagingRun
	var completionErr error
	switch listed := cache.pushRuns; {
	case push.Run == 0:
		runs, completionErr = b.StagingGitHub.EventRuns(ctx, s.Repo, s.SHA, StagingRunEvent, push.Ref)
		if completionErr == nil {
			cache.pushRuns = &stagingPushListing{staging: s.ID, n: push.N, runs: runs}
		}
	case listed != nil && listed.staging == s.ID && listed.n == push.N:
		runs = listed.runs
	default:
		runs, completionErr = b.StagingGitHub.EventRun(ctx, s.Repo, s.SHA, StagingRunEvent, push.Run)
	}
	var pushRun StagingRun
	if completionErr == nil {
		for _, run := range runs {
			if run.Branch == push.Ref && (push.Run == 0 && (pushRun.ID == 0 || run.ID < pushRun.ID) || run.ID == push.Run) {
				pushRun = run
			}
		}
	}
	storedTimeout := len(push.TimedOut) > 0
	noResult := !storedTimeout && completionErr == nil && pushRun.ID != 0 && pushRun.Completed && noResultRun(pushRun.Conclusion)
	// completedAt starts both waits for a listed check (spec, what must pass on a test branch): the
	// run's completion as GitHub gives it, where that is after the send and before the bot saw the
	// run completed, else the bot's sight of it, which the stall bound (StagingStallAfter) keeps.
	completedAt := push.CompletedAt
	if end := pushRun.CompletedAt; !completedAt.IsZero() && completionErr == nil && pushRun.ID != 0 && pushRun.Completed &&
		end.After(push.SentAt) && end.Before(completedAt) {
		completedAt = end
	}
	checks, listed, checksErr := b.readStagingChecks(ctx, b.StagingGitHub, s, push)
	readable := checksErr == nil && listed
	state, wait := RunIncomplete, true
	if readable {
		state, wait = checks.State()
	}
	// lostChecks names what the push lost where its wait for the listed checks ends.
	lostChecks := func() []string {
		switch {
		case !readable:
			return []string{unreadChecksWork}
		case checks.Waiting != "":
			return []string{checks.Waiting}
		case state == RunRed:
			return slices.Clone(checks.FailedNames)
		}
		return checks.LostWork()
	}
	lostWork := func(works ...string) (bool, error) {
		if storedTimeout {
			// A stored timeout is the run's result, and the store takes no lost work for the push:
			// a verdict the bot cannot reach falls to the stall bound (StagingStallAfter).
			return false, fmt.Errorf("the push's run ended at a job's time limit, and its verdict cannot be reached: %s", strings.Join(works, ", "))
		}
		return b.cancelStaging(ctx, s, push, works, []int{}, PushOutsideCancel)
	}
	// ended is whether the push's wait has ended: both waits (checkWaits) after its run's
	// completion (completedAt), or the test limit (githubRunLimit) while the run has not completed.
	ended := func() bool {
		if push.CompletedAt.IsZero() {
			return !dbNow.Before(githubRunLimit(push))
		}
		return dbNow.Sub(completedAt) >= b.checkWaits()
	}
	// readLost is whether a read that still fails where the push's wait ended gives the push no
	// result here: both waits after the run's completion. Before the run's completion, the read
	// fails the pass, and at the test limit the run is lost (loseUnendedTest).
	readLost := func() bool { return !push.CompletedAt.IsZero() && ended() }
	// unseenEnded is where the bot cannot see the push's run after the start grace and both waits
	// for a check (CheckWait) from the send: the run has no result, as a check that never ended. A
	// bound run whose listing fails is not unseen so: its reads fail, and it waits for its test
	// limit.
	unseen := completionErr != nil || pushRun.ID == 0
	unseenEnded := unseen && !(push.Run != 0 && completionErr != nil) && push.CompletedAt.IsZero() &&
		dbNow.Sub(push.SentAt) > b.intervals().StagingRunGrace+b.checkWaits()
	// judge judges the checks with what the bot read of the run, and gives the push no result
	// where its wait ended on a read of the failure's evidence that still fails: both waits after
	// the run's completion, or, where the bot cannot see the push's run, the start grace and both
	// waits (unseenEnded). A failed status, or a failed check run of another App, fails the group
	// there without that evidence, and at the test limit. Any other end with no verdict keeps the
	// push and its run: a judgment of the window that has not come, a peer read that is pending, or
	// a store write that failed waits for the next step, and the stall bounds still apply. A failed
	// write of a failure's cause (causeWriteError) fails the pass, and the test limit does not lose
	// the run on it: the next pass gives the verdict.
	judge := func(jobs []RunJob, failedJobs []FailedJob) (bool, error) {
		moved, err := b.judgeStagingChecksRun(ctx, s, push, checks, jobs, failedJobs, storedTimeout, ended() || unseenEnded, dbNow, cache)
		if moved || !readLost() && !unseenEnded || !unreadEvidence(err) {
			return moved, err
		}
		return lostWork(lostChecks()...)
	}
	// lostStart is where a listing names no run of the push past the start grace while no listed
	// check runs: the run never started. A failed status, or a failed check run of another App, is
	// no start lost: it fails the group without the push's run, once the evidence of the other
	// failed checks is read or the start grace and both waits end.
	lostStart := completionErr == nil && pushRun.ID == 0 && push.CompletedAt.IsZero() && !storedTimeout &&
		dbNow.Sub(push.SentAt) > b.intervals().StagingRunGrace && !(readable && (checks.Running || checks.Foreign))
	var judgeErr error
	if unseen && readable && !wait {
		// The checks decide without the push's run once they all ended, on a later push too: its
		// checks leave out the earlier push's (pushChecks). A verdict whose evidence the bot cannot
		// read yet falls to the deadlines of an unseen run; any other end with no verdict waits, and
		// a listing that failed still fails the pass, so a bound run still meets its test limit.
		moved, err := judge(nil, nil)
		if moved {
			return true, err
		}
		if !unreadEvidence(err) {
			return false, errors.Join(err, completionErr)
		}
		judgeErr = err
	}
	if push.Run == 0 {
		if completionErr != nil {
			if !unseenEnded {
				return false, errors.Join(completionErr, checksErr, judgeErr)
			}
			work := "start"
			if readable && checks.Waiting != "" {
				work = checks.Waiting
			}
			return lostWork(work)
		}
		if pushRun.ID == 0 {
			switch {
			case lostStart:
				return lostWork("start")
			case unseenEnded:
				return lostWork(lostChecks()...)
			}
			return false, judgeErr
		}
		// The bot binds the run before the checks decide, so the verdict and a landing's merge
		// name the run that tested the commit.
		if bound, err := b.Stagings.RecordStagingRun(ctx, s.Repo, s.ID, push.N, pushRun.ID); err != nil || !bound || !pushRun.Completed {
			return stagingCAS(bound, err)
		}
		if !noResult {
			return stagingCAS(b.Stagings.RecordStagingCompletion(ctx, s.Repo, s.ID, push.N, pushRun.ID))
		}
		push.Run = pushRun.ID
	} else if push.CompletedAt.IsZero() && completionErr == nil && pushRun.ID != 0 && pushRun.Completed && !noResult {
		return stagingCAS(b.Stagings.RecordStagingCompletion(ctx, s.Repo, s.ID, push.N, push.Run))
	}
	if state == RunGreen {
		return judge(nil, nil)
	}
	// runLimit is where the push's run still runs at its test limit while the bot reads the run and
	// the checks of the list: a listed check that has not ended then has no result. A failed check is
	// judged with the run's jobs first. A read that fails there fails the pass instead, and the run
	// is lost (loseUnendedTest).
	runLimit := push.CompletedAt.IsZero() && !noResult && !storedTimeout && completionErr == nil && checksErr == nil && ended()
	if runLimit && state != RunRed {
		return lostWork(lostChecks()...)
	}
	if lostStart {
		return lostWork("start")
	}
	if state == RunRed && checks.Foreign {
		// A failed status, or a failed check run of another App, is no job of the push's run: no
		// lost or cancelled job of the run explains it.
		return judge(nil, nil)
	}
	lost := func(jobs []RunJob) (bool, error) {
		works, named := []string{"workflow (" + pushRun.Conclusion + ")"}, []int{}
		for _, job := range jobs {
			if cievidence.Conclusion(job.Conclusion).Class() == cievidence.ClassCancelled {
				works, named = append(works, job.Name), nil
			}
		}
		return b.cancelStaging(ctx, s, push, works, named, PushOutsideCancel)
	}
	// knownOutside is whether a listed check failed in another check suite than the push's run, where
	// GitHub gives both: it is no job of that run whatever the run's jobs say, so the group fails on
	// it (spec R3), read from its own run and attempt, also where the bot cannot read the push run's
	// jobs.
	knownOutside := state == RunRed && pushRun.Suite > 0 && slices.ContainsFunc(checks.Failed, func(check StagingCheck) bool {
		return check.Suite > 0 && check.Suite != pushRun.Suite
	})
	jobs, err := b.StagingGitHub.RunJobs(ctx, s.Repo, push.Run)
	if err != nil {
		if knownOutside {
			return judge(nil, nil)
		}
		switch {
		case noResult:
			return lost(nil)
		case unseenEnded:
			return lostWork(lostChecks()...)
		case readLost():
			return lostWork(unreadJobsWork)
		}
		return false, errors.Join(completionErr, checksErr, judgeErr, err)
	}
	// outside is whether a listed check failed that is no job of the push's run, such as a job of
	// another workflow: no cancelled or lost job of the push's run explains it, and the run's end with
	// no result does not take it (spec R3). The group fails on it.
	outside := state == RunRed && slices.ContainsFunc(checks.Failed, func(check StagingCheck) bool { return !jobOfRun(jobs, pushRun.Suite, check) })
	if noResult && cievidence.Conclusion(pushRun.Conclusion) == cievidence.ConclusionCancelled && slices.ContainsFunc(jobs, func(job RunJob) bool { return cievidence.Conclusion(job.Conclusion).IsExactTimeout() }) {
		if readable && !wait {
			var timedOut []string
			for _, job := range jobs {
				if cievidence.Conclusion(job.Conclusion).IsExactTimeout() {
					timedOut = append(timedOut, job.Name)
				}
			}
			return stagingCAS(b.Stagings.RecordStagingTimeout(ctx, s.Repo, s.ID, push.N, push.Run, timedOut))
		}
		// A listed check still runs, or the bot cannot read the list: a job's timeout decides
		// nothing before the listed checks end. The wait runs from the run's completion, and a
		// check that has not ended then gives the run no result (spec, what must pass on a test
		// branch).
		if push.CompletedAt.IsZero() {
			return stagingCAS(b.Stagings.RecordStagingCompletion(ctx, s.Repo, s.ID, push.N, push.Run))
		}
		if ended() {
			return lostWork(lostChecks()...)
		}
		return false, checksErr
	}
	evidenceRun := GroupRun{ID: push.Run, Attempt: 1, HeadSHA: s.SHA, BaseSHA: s.BaseSHA}
	// endedShort is whether the push's run ended short of success: GitHub lists it completed with
	// another conclusion, or, where GitHub does not list it, each of its jobs completed.
	endedShort := pushRun.Completed && cievidence.Conclusion(pushRun.Conclusion) != cievidence.ConclusionSuccess
	if completionErr != nil || pushRun.ID == 0 {
		endedShort = len(jobs) > 0 && !slices.ContainsFunc(jobs, func(job RunJob) bool { return job.Status != "completed" })
	}
	// recoverable is whether lost or cancelled work of the push's run can explain the push's result:
	// each listed failure is a job of the run, or the run's own end fell short of success while no
	// listed check runs. A listed check that still runs waits for its own end, whatever job no list
	// names was cancelled.
	recoverable := !outside && !storedTimeout && (state == RunRed || endedShort && !(readable && checks.Running))
	var failedJobs []FailedJob
	if recoverable && slices.ContainsFunc(jobs, func(job RunJob) bool {
		return job.FailedInSetupStep
	}) {
		failures, err := readRunFailures(ctx, b.StagingGitHub, s.Repo, evidenceRun, cache)
		if err != nil {
			switch {
			case noResult:
				return lost(jobs)
			case unseenEnded || readLost():
				return lostWork(unreadEvidenceWork)
			}
			return false, err
		}
		failedJobs = failures.Jobs
	}
	if recovery := recoveryOf(jobs, failedJobs); recoverable && recovery.Restart {
		return b.cancelStaging(ctx, s, push, recovery.Works, nil, PushOutsideCancel)
	}
	if noResult && !outside {
		// The run ended with no result (spec R3): a failed check of it is no result either.
		return lost(jobs)
	}
	if state == RunRed {
		// A listed check failed: the verdict, once the run's jobs name no cancellation or lost
		// runner that explains it (recoveryOf), or once a failure is no job of the run (outside).
		return judge(jobs, failedJobs)
	}
	if unseen && push.CompletedAt.IsZero() {
		if unseenEnded {
			return lostWork(lostChecks()...)
		}
		return false, errors.Join(completionErr, checksErr, judgeErr)
	}
	if push.CompletedAt.IsZero() || !readable {
		// The run runs, or the bot cannot read the checks of the list: it waits, for the run up to
		// its test limit, and after the run's completion for both waits. At the test limit, reads
		// that answer ended the run above (runLimit); a read that fails before the run's completion
		// fails the pass, and the test limit loses the run (loseUnendedTest).
		if readLost() {
			return lostWork(lostChecks()...)
		}
		return false, checksErr
	}
	return judge(jobs, failedJobs)
}

// unreadEvidenceError is a read of a failure's evidence that failed in judgeStagingChecksRun: the
// Actions runs behind the failed checks, or their failed-test files or members' changes. It is the
// one judgment error that the end of a push's wait makes lost work.
type unreadEvidenceError struct{ err error }

func (e unreadEvidenceError) Error() string { return e.err.Error() }

func (e unreadEvidenceError) Unwrap() error { return e.err }

// unreadEvidence is whether err is a read of a failure's evidence that failed (unreadEvidenceError).
func unreadEvidence(err error) bool {
	var unread unreadEvidenceError
	return errors.As(err, &unread)
}

// causeWriteError is a write of a failure's cause that the store refused in
// judgeStagingChecksRun, after the listed checks gave their verdict. The next pass writes it
// again, so the test limit does not lose the run on it, as on a read that fails (loseUnendedTest).
type causeWriteError struct{ err error }

func (e causeWriteError) Error() string { return e.err.Error() }

func (e causeWriteError) Unwrap() error { return e.err }

// causeWrite is whether err is a write of a failure's cause that failed (causeWriteError).
func causeWrite(err error) bool {
	var write causeWriteError
	return errors.As(err, &write)
}

// unreadChecksWork, unreadJobsWork and unreadEvidenceWork are the lost work of a push whose listed
// checks, whose run's jobs, or whose run's failure evidence the bot could not read until its wait
// ended.
const (
	unreadChecksWork   = "the listed checks could not be read"
	unreadJobsWork     = "the push run's jobs could not be read"
	unreadEvidenceWork = "the push run's failure evidence could not be read"
)

// jobOfRun is whether check is a job of the push's run, whose jobs at its first attempt are jobs
// and whose check suite is suite: by its check suite where both are known, which holds the run's
// jobs at each attempt, else by the check run a job names, else by the job's name.
func jobOfRun(jobs []RunJob, suite int64, check StagingCheck) bool {
	if suite > 0 && check.Suite > 0 {
		return check.Suite == suite
	}
	return slices.ContainsFunc(jobs, func(job RunJob) bool {
		if job.CheckRunID > 0 {
			return job.CheckRunID == check.ID
		}
		return job.Name == check.Name
	})
}

// judgeStagingChecksRun ends the staging's push on checks, the checks of its list at the staging
// commit (spec R21), with jobs and failedJobs, what the bot read of the push's run, none where it
// cannot see that run. A missing or running listed check waits until waitEnded, both waits from the
// run's completion (checkWaits); a check with no result, or none with success, is no result; a
// failed one, or a run that ended at a job's time limit where no listed check still waits, is red,
// whose cause the bot reads from the Actions run and attempt behind each failed Actions check. A
// failed check of an Actions run that ended cancelled, stale or startup_failure is no result (spec
// R3), unless another listed check failed with a result: a failed status or check run of another
// App, which no evidence clears, fails the group, though the Actions runs cannot be read once the
// wait ended.
func (b *Bot) judgeStagingChecksRun(ctx context.Context, s Staging, push StagingPush, checks checksJudgement, jobs []RunJob, failedJobs []FailedJob, storedTimeout, waitEnded bool, dbNow time.Time, cache *causeCache) (bool, error) {
	evidenceRun := GroupRun{ID: push.Run, Attempt: 1, HeadSHA: s.SHA, BaseSHA: s.BaseSHA}
	var err error
	state, wait := checks.State()
	if storedTimeout && state != RunGreen && !wait {
		// The run ended at a job's time limit: that is the run's failure, not a lost run.
		state = RunRed
	}
	if wait {
		if !waitEnded {
			return false, nil
		}
		// The listed check still runs, or never started, after both of the deployment's waits from
		// the run's completion (CheckWait): the run has no result, and the bot tests the commit again.
		// A stored timeout is a result, which the store keeps: such a push falls to the stall bound.
		if storedTimeout {
			return false, fmt.Errorf("the push's run ended at a job's time limit, and %s has not ended", checks.Waiting)
		}
		return b.cancelStaging(ctx, s, push, []string{checks.Waiting}, nil, PushOutsideCancel)
	}
	if state == RunIncomplete {
		return b.cancelStaging(ctx, s, push, checks.LostWork(), nil, PushOutsideCancel)
	}
	notReady, ready, judged, pending := b.notReadyAtConclusion(ctx, s, push.Run)
	if pending {
		return false, errPeerReadPending
	}
	if !judged {
		return false, nil
	}
	if !ready {
		return b.endStaging(ctx, s, push.N, push.Run, StagingNotReady, notReady, nil)
	}
	causeRun := evidenceRun
	cause := Cause{Complete: true}
	if state == RunRed {
		members := make([]QueueEntry, len(s.Members))
		for i, m := range s.Members {
			members[i] = QueueEntry{Number: m.Number, Head: m.Head}
		}
		// The cause is read from the Actions run and attempt behind each failed Actions check of the
		// list, which the bot keeps; a run that ended at a job's time limit is read from its push run.
		// A failed status, or a failed check run of another App, has no Actions run to look for.
		evidence := []GroupRun{evidenceRun}
		var ids []int64
		var actions []StagingCheck
		if len(checks.FailedNames) > 0 {
			for _, check := range checks.Failed {
				if check.App == githubActionsApp {
					ids, actions = append(ids, check.ID), append(actions, check)
				}
			}
			evidence = nil
			if len(actions) > 0 {
				if evidence, err = b.StagingGitHub.ActionsRunsOfChecks(ctx, s.Repo, s.SHA, actions); err != nil {
					if !checks.Foreign || !waitEnded {
						return false, unreadEvidenceError{err}
					}
					evidence = nil
				}
			}
		}
		// A run that a stored timeout ended is the failure the timeout made, not a run with no result.
		if !storedTimeout {
			ended := slices.DeleteFunc(slices.Clone(evidence), func(run GroupRun) bool { return !noResultRun(run.Conclusion) })
			if len(ended) > 0 && len(ended) == len(evidence) && !checks.Foreign {
				return b.cancelStaging(ctx, s, push, []string{"workflow (" + ended[0].Conclusion + ")"}, []int{}, PushOutsideCancel)
			}
			evidence = slices.DeleteFunc(evidence, func(run GroupRun) bool { return noResultRun(run.Conclusion) })
		}
		for i := range evidence {
			evidence[i].HeadSHA, evidence[i].BaseSHA, evidence[i].Completed = s.SHA, s.BaseSHA, true
		}
		if len(evidence) > 0 {
			causeRun = evidence[0]
		}
		cause, err = stagingCauseOfRuns(ctx, b.StagingGitHub, s.Repo, evidence, ids, members, cache)
		if err != nil {
			if !checks.Foreign || !waitEnded {
				return false, unreadEvidenceError{err}
			}
			// A failed status, or a failed check run of another App, fails the group whatever the
			// Actions runs' failed-test files say: once both waits end, the bot judges it with no
			// file, as where it cannot list those runs.
			causeRun = evidenceRun
			if cause, err = stagingCauseOfRuns(ctx, b.StagingGitHub, s.Repo, nil, ids, members, cache); err != nil {
				return false, unreadEvidenceError{err}
			}
		}
		timedOut := ""
		if storedTimeout {
			timedOut = push.TimedOut[0]
		} else if i := slices.IndexFunc(jobs, func(job RunJob) bool { return cievidence.Conclusion(job.Conclusion).IsExactTimeout() }); i >= 0 {
			timedOut = jobs[i].Name
		}
		if timedOut != "" {
			cause.Unknown, cause.UnknownNamesOnlyMembers = fmt.Sprintf("job %q exceeded its execution time limit", timedOut), false
		}
	}
	if state == RunGreen {
		return b.endStaging(ctx, s, push.N, push.Run, StagingPassed, nil, nil)
	}
	record, verdict := runCauseOf(RunCause{Repo: s.Repo, Run: causeRun.ID, Attempt: max(causeRun.Attempt, 1), GroupSHA: s.SHA, At: dbNow}, cause)
	if checks.Foreign && (verdict == CauseLands || verdict == CauseRunsAgain) {
		// A failed status, or a failed check run of another App, is a failure that no evidence of the
		// Actions runs clears or gives no result: the group neither lands nor runs again on it.
		verdict = CauseSplits
		record.Verdict = string(verdict)
	}
	named := record.Named
	if record.Run != 0 {
		// A cause read with no Actions run behind it, where the bot saw no push run, has no run
		// to be recorded under.
		if _, err := b.Store.RecordRunCause(ctx, record); err != nil {
			return false, causeWriteError{err}
		}
	}
	switch verdict {
	case CauseLands:
		return b.endStaging(ctx, s, push.N, push.Run, StagingLands, nil, nil)
	case CauseRunsAgain:
		works := slices.Clone(cause.NoResult)
		for _, job := range jobs {
			if cievidence.Conclusion(job.Conclusion).Class() == cievidence.ClassCancelled {
				works = append(works, job.Name)
			}
		}
		for _, failure := range failedJobs {
			if failure.SetupOnly {
				works = append(works, failure.Name)
			}
		}
		if len(works) == 0 {
			works = []string{CancelledInFailedTargetsWork}
		}
		return b.cancelStaging(ctx, s, push, works, nil, PushRunsAgain)
	case CauseLeaves:
		var left []StagingLeft
		for _, number := range named {
			if m, ok := memberNumber(s.Members, number); ok {
				target := namingTarget(cause, number)
				l := stagingLeft(s, m, LeftOwnFailure, push.Run, target.Label, nil)
				l.Log = target.Log
				left = append(left, l)
			}
		}
		return b.endStaging(ctx, s, push.N, push.Run, StagingLeaves, left, nil)
	default:
		halves := splitStaging(s.Members)
		if len(halves) < 2 {
			if cause.Unknown == "" && !cause.Complete {
				numbers := make([]int, len(s.Members))
				for i, m := range s.Members {
					numbers[i] = m.Number
				}
				return b.endStaging(ctx, s, push.N, push.Run, StagingLeaves, stagingLefts(s, numbers, LeftFailedAlone, push.Run, strings.Join(record.Tests, ", "), nil), nil)
			}
			reason, namesOnlyMembers := cause.Unknown, cause.UnknownNamesOnlyMembers
			if reason == "" {
				reason, namesOnlyMembers = "the failed targets do not identify a unique responsible member of this unit", true
			}
			return stagingCAS(b.Stagings.EndUnknownStaging(ctx, s.Repo, s.ID, push.N, push.Run, reason, namesOnlyMembers, b.endMode(s), b.departureIssueChanges(s)))
		}
		return b.endStaging(ctx, s, push.N, push.Run, StagingSplits, nil, halves)
	}
}

func stagingLeft(s Staging, m Member, reason string, run int64, test string, named []int) StagingLeft {
	return StagingLeft{Repo: s.Repo, Staging: s.ID, Number: m.Number, Head: m.Head, IssueKey: m.Rank.IssueKey, Reason: reason, Run: run, Test: test, Named: named}
}

func stagingLefts(s Staging, numbers []int, reason string, run int64, test string, named []int) []StagingLeft {
	var left []StagingLeft
	for _, number := range numbers {
		if m, ok := memberNumber(s.Members, number); ok {
			left = append(left, stagingLeft(s, m, reason, run, test, named))
		}
	}
	return left
}

func (b *Bot) endStaging(ctx context.Context, s Staging, n int, run int64, verdict StagingVerdict, left []StagingLeft, halves [][]int) (bool, error) {
	left = withLayersAbove(s, left, run)
	for i := range left {
		if left[i].Reason == LeftNotReady {
			continue
		}
		if m, found := memberNumber(s.Members, left[i].Number); found {
			left[i].IssueKey = b.evaluatedDepartureIssue(s.Repo, m, left[i].Head)
		}
	}
	mode := b.endMode(s)
	ended, err := b.Stagings.EndStaging(ctx, s.Repo, s.ID, n, run, verdict, left, halves, mode)
	b.retireBuild(s, ended, err)
	return stagingCAS(ended, err)
}

func (b *Bot) retireBuild(s Staging, ended bool, err error) {
	if ended && err == nil && s.Tester == TesterBuild && b.BuildTester != nil {
		b.BuildTester.retire(s)
	}
}

func (b *Bot) departureIssueChanges(s Staging) map[int]string {
	var changes map[int]string
	for _, m := range s.Members {
		if issue := b.evaluatedDepartureIssue(s.Repo, m, m.Head); issue != m.Rank.IssueKey {
			if changes == nil {
				changes = make(map[int]string)
			}
			changes[m.Number] = issue
		}
	}
	return changes
}

func withLayersAbove(s Staging, left []StagingLeft, run int64) []StagingLeft {
	departed := make(map[int]bool, len(left))
	for _, l := range left {
		departed[l.Number] = true
	}
	for _, m := range s.Members {
		if m.Lower != 0 && departed[m.Lower] && !departed[m.Number] {
			left = append(left, stagingLeft(s, m, LeftLayerBelow, run, fmt.Sprintf("#%d", m.Lower), []int{m.Lower}))
			departed[m.Number] = true
		}
	}
	return left
}

func (b *Bot) endMode(s Staging) string {
	return b.Modes.Of(s.Repo)
}
func (b *Bot) intendStagingPush(ctx context.Context, s Staging, after int, run int64, reason string) (bool, error) {
	return stagingCAS(b.Stagings.IntendPush(ctx, s.Repo, s.ID, after, run, StagingPush{N: after + 1, Ref: conflicts.StagingRef(StagingRefPrefix(s.Tester), s.ID.String(), after+1), Reason: reason}))
}
func (b *Bot) cancelStaging(ctx context.Context, s Staging, push StagingPush, works []string, named []int, reason string) (bool, error) {
	works = slices.Clone(works)
	slices.Sort(works)
	works = slices.Compact(works)
	_, ok, err := b.Stagings.ObserveCancels(ctx, s.Repo, s.ID, push.N, push.Run, works, named, reason)
	if err != nil {
		return false, err
	}
	if !ok {
		return true, nil
	}
	return b.runAgainAfterLoss(ctx, s, push, works, named, reason)
}

func (b *Bot) runAgainAfterLoss(ctx context.Context, s Staging, push StagingPush, works []string, named []int, reason string) (bool, error) {
	if noResultRuns(s, push.N) >= CancelLimit {
		numbers := make([]int, len(s.Members))
		for i, m := range s.Members {
			numbers[i] = m.Number
		}
		return b.endStaging(ctx, s, push.N, push.Run, StagingCancelledThrice, stagingLefts(s, numbers, LeftCancelledThrice, push.Run, strings.Join(works, ", "), named), nil)
	}
	return b.intendStagingPush(ctx, s, push.N, push.Run, reason)
}

func noResultRuns(s Staging, n int) int {
	runs := 1
	for _, p := range s.Pushes {
		if p.N <= n && (p.Reason == PushOutsideCancel || p.Reason == PushRunsAgain) {
			runs++
		}
	}
	return runs
}
func splitStaging(members []Member) [][]int {
	units := StagingUnits(members)
	if len(units) < 2 {
		return nil
	}
	cut, count, closest := 1, 0, len(members)+1
	for i := range len(units) - 1 {
		count += len(units[i])
		distance := 2*count - len(members)
		if distance < 0 {
			distance = -distance
		}
		if distance < closest {
			cut, closest = i+1, distance
		}
	}
	halves := make([][]int, 2)
	for i, unit := range units {
		half := 0
		if i >= cut {
			half = 1
		}
		for _, member := range unit {
			halves[half] = append(halves[half], member.Number)
		}
	}
	return halves
}

func (b *Bot) stackMergeInDoubt(ctx context.Context, repo string) (bool, error) {
	store, ok := b.Stagings.(LandStore)
	if !ok {
		return false, nil
	}
	merges, err := store.UnsettledMerges(ctx, repo)
	if err != nil {
		return false, err
	}
	held := heldInDoubt(merges, uuid.Nil)
	if len(held) == 0 {
		return false, nil
	}
	b.log().Info("dispatch: merge bot: a stack merge GitHub may still run holds pull requests of this repository; the bot starts no staging until each layer merges at its tested head or the top layer's head moves",
		"repo", repo, "held", slices.Sorted(maps.Keys(held)))
	return true, nil
}

func (b *Bot) mainMovedFrom(ctx context.Context, repo, mode string, seen evaluated, base string) bool {
	reads, ok := b.StagingGitHub.(LandReads)
	if mode != ModeLand || !ok || !b.judgedLandingAllowed(repo) {
		return false
	}
	main, err := reads.BranchHead(ctx, repo, seen.snapshot.DefaultBranch)
	if err == nil && main != base {
		var same bool
		if same, err = commitsShareTree(ctx, reads, repo, main, base); err == nil && !same {
			b.noticeStaleBase(repo, base, main)
			return true
		}
	}
	if err != nil {
		b.log().Warn("dispatch: merge bot: read main before a start; the landing reads it again", "repo", repo, "base", base, "error", err)
	}
	return false
}

func (b *Bot) finishStagings(ctx context.Context, repo string) error {
	var pending error
	if b.Teller != nil {
		left, err := b.Stagings.UntoldLeft(ctx, repo, 100)
		pending = errors.Join(pending, err)
		for _, l := range left {
			if _, err := b.Teller.Tell(ctx, l); err != nil {
				pending = errors.Join(pending, fmt.Errorf("tell #%d in staging %s: %w", l.Number, l.Staging, err))
			}
		}
	}
	ended, err := b.Stagings.StagingRefsToDelete(ctx, repo, StagingRefsKeep)
	pending = errors.Join(pending, err)
	for _, s := range ended {
		refs := make([]string, 0, len(s.Pushes))
		for _, push := range s.Pushes {
			refs = append(refs, push.Ref)
		}
		if len(refs) > 0 {
			access, err := b.Tokens.StagingAccess(ctx, repo, false)
			if err != nil {
				b.logTokenRefusal(repo, "Contents: write", err)
				pending = errors.Join(pending, err)
				continue
			}
			if err := b.Builder.DeleteStagingRefs(ctx, conflicts.DeleteRefsRequest{Repo: repo, Token: access.Token, Proxy: access.Proxy, Refs: refs}); err != nil {
				pending = errors.Join(pending, fmt.Errorf("delete refs of staging %s: %w", s.ID, err))
				continue
			}
		}
		if err := b.Stagings.RecordStagingRefsDeleted(ctx, repo, s.ID); err != nil {
			pending = errors.Join(pending, fmt.Errorf("record deleted refs of staging %s: %w", s.ID, err))
		}
	}
	return pending
}
