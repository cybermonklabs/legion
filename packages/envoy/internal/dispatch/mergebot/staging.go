package mergebot

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/dispatch/brokertokens"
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

type StagingRun struct {
	GroupRun
	Branch string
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

func (b *Bot) baseLagsWorkflows(ctx context.Context, repo, base string) bool {
	branch := b.latest[repo].snapshot.DefaultBranch
	if branch == "" {
		return true
	}
	lags, err := b.workflowsDiffer(ctx, repo, base, branch)
	if err != nil {
		b.log().WarnContext(ctx, "dispatch: merge bot: could not compare the staging base's workflows with the default branch's; the staging write takes the workflows profile",
			"repo", repo, "base", base, "branch", branch, "error", err)
		return true
	}
	return lags
}

func (b *Bot) workflowsDiffer(ctx context.Context, repo, base, branch string) (bool, error) {
	head, err := b.StagingGitHub.BranchHead(ctx, repo, branch)
	if err != nil || head == base {
		return false, err
	}
	baseTree, err := b.StagingGitHub.WorkflowsTree(ctx, repo, base)
	if err != nil {
		return false, err
	}
	headTree, err := b.StagingGitHub.WorkflowsTree(ctx, repo, head)
	if err != nil {
		return false, err
	}
	return baseTree != headTree, nil
}

func (b *Bot) stagingWorkflows(ctx context.Context, repo, base string, members []Member) (bool, error) {
	workflows, err := b.membersChangeWorkflows(ctx, repo, members)
	if err != nil || workflows {
		return workflows, err
	}
	return b.baseLagsWorkflows(ctx, repo, base), nil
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
	if err != nil || !ok || group.Mode != mode || group.OwnCIRefused {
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
		if _, _, access := b.membersAccess(ctx, repo, group.BaseSHA, members); access != accessGiven {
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
		if confirmed, err := b.confirmOwnCIReuse(ctx, group); err != nil || !confirmed {
			return false, err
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

func (b *Bot) confirmOwnCIReuse(ctx context.Context, group Group) (bool, error) {
	if len(group.OwnCIReused) == 0 {
		return true, nil
	}
	if b.OwnCI == nil {
		return false, nil
	}
	refused := slices.ContainsFunc(group.OwnCIReused, func(fact ReusedOwnCI) bool {
		return b.OwnCI(githubrate.WithCaller(ctx, GitHubCaller), group.Repo, fact.Number, fact.Head, fact.Base).State != fact.State
	})
	settled, err := b.Store.SettleOwnCIReuse(ctx, group.Repo, group.ID, group.OwnCIReused, refused)
	if err != nil || !settled {
		return false, err
	}
	if refused {
		b.log().Info("dispatch: merge bot: starts no staging of the group: own ci read again differs from its judged pass",
			"repo", group.Repo, "group", group.ID)
	}
	return !refused, nil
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

type stagingAccessOutcome int

const (
	accessLater stagingAccessOutcome = iota
	accessRefused
	accessGiven
)

func (b *Bot) membersAccess(ctx context.Context, repo, base string, members []Member) (access StagingAccess, workflows bool, outcome stagingAccessOutcome) {
	workflows, err := b.stagingWorkflows(ctx, repo, base, members)
	if err != nil {
		b.logTokenRefusal(repo, "its members' changed files", err)
		return StagingAccess{}, false, accessLater
	}
	access, outcome = b.stagingAccess(ctx, repo, workflows)
	return access, workflows, outcome
}

func (b *Bot) stagingAccess(ctx context.Context, repo string, workflows bool) (StagingAccess, stagingAccessOutcome) {
	access, err := b.Tokens.StagingAccess(ctx, repo, workflows)
	if err != nil {
		permission := "Contents: write"
		if workflows {
			permission += " and Workflows: write"
		}
		b.logTokenRefusal(repo, permission, err)
		if brokertokens.Unanswered(err) {
			return StagingAccess{}, accessLater
		}
		return StagingAccess{}, accessRefused
	}
	return access, accessGiven
}

func (b *Bot) stagingRequest(ctx context.Context, s Staging) (conflicts.StageRequest, bool) {
	req, _, outcome := b.profiledStagingRequest(ctx, s)
	return req, outcome == accessGiven
}

func (b *Bot) profiledStagingRequest(ctx context.Context, s Staging) (req conflicts.StageRequest, workflows bool, outcome stagingAccessOutcome) {
	members := make([]conflicts.StageMember, 0, len(s.Members))
	for _, m := range s.Members {
		below := ""
		if m.Lower != 0 {
			lower, found := memberNumber(s.Members, m.Lower)
			if !found || lower.Head == "" {
				b.log().WarnContext(ctx, "dispatch: merge bot: staging request has no lower-layer head",
					"repo", s.Repo, "staging", s.ID, "number", m.Number, "lower", m.Lower)
				return conflicts.StageRequest{}, false, accessLater
			}
			below = lower.Head
		}
		members = append(members, conflicts.StageMember{Number: m.Number, Head: m.Head, Below: below})
	}
	access, workflows, outcome := b.membersAccess(ctx, s.Repo, s.BaseSHA, s.Members)
	if outcome != accessGiven {
		return conflicts.StageRequest{}, workflows, outcome
	}
	return conflicts.StageRequest{Repo: s.Repo, Token: access.Token, Proxy: access.Proxy, Base: s.BaseSHA, Members: members}, workflows, accessGiven
}
func (b *Bot) advanceStaging(ctx context.Context, s Staging, dbNow time.Time, cache *causeCache) (bool, error) {
	mode := b.Modes.Of(s.Repo)
	if (finishesLanding(mode) || mode == ModeStage) && (s.Verdict == StagingPassed || s.Verdict == StagingLands) {
		return b.landStaging(ctx, s)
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
	if limit, ok := b.testLimit(s); ok && !dbNow.Before(limit) {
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
		return b.sendStagingPush(ctx, s, push, dbNow)
	}
	return b.stepTester(ctx, s, push, dbNow, cache)
}

func (b *Bot) sendStagingPush(ctx context.Context, s Staging, push StagingPush, dbNow time.Time) (bool, error) {
	req, workflows, outcome := b.profiledStagingRequest(ctx, s)
	switch {
	case outcome == accessRefused && workflows:
		return b.endWorkflowsRefused(ctx, s, "the broker refused the _WORKFLOWS grant the staging push needs")
	case outcome != accessGiven:
		return false, nil
	}
	req.Push = true
	req.Ref = push.Ref
	req.ExpectSHA = s.SHA
	answer, err := b.Builder.Stage(ctx, req)
	if refused, ok := errors.AsType[*conflicts.WorkflowsRefusedError](err); ok && !workflows {
		access, grant := b.stagingAccess(ctx, s.Repo, true)
		switch grant {
		case accessRefused:
			b.log().WarnContext(ctx, "dispatch: merge bot: GitHub refused the staging push without the workflows permission, and the broker refused the _WORKFLOWS grant",
				"repo", s.Repo, "staging", s.ID, "ref", push.Ref, "refusal", refused.Detail)
			return b.endWorkflowsRefused(ctx, s, "GitHub refused the staging push without the workflows permission ("+refused.Detail+"), and the broker refused the _WORKFLOWS grant")
		case accessLater:
			b.log().WarnContext(ctx, "dispatch: merge bot: GitHub refused the staging push without the workflows permission, and the broker did not answer for the _WORKFLOWS grant",
				"repo", s.Repo, "staging", s.ID, "ref", push.Ref, "refusal", refused.Detail)
			return b.workflowsRetryLater(ctx, s, push, dbNow, nil, "the broker did not answer for the _WORKFLOWS grant", refused.Detail)
		}
		b.log().WarnContext(ctx, "dispatch: merge bot: GitHub refused the staging push without the workflows permission; sending it again with the workflows profile",
			"repo", s.Repo, "staging", s.ID, "ref", push.Ref, "refusal", refused.Detail)
		req.Token, req.Proxy = access.Token, access.Proxy
		answer, err = b.Builder.Stage(ctx, req)
		if err == nil && unconfirmedPush(s, answer) {
			err = errUnconfirmedStagingPush
		}
		if _, again := errors.AsType[*conflicts.WorkflowsRefusedError](err); err != nil && !again && !errors.As(err, new(*conflicts.StaleStackError)) {
			return b.workflowsRetryLater(ctx, s, push, dbNow, err, "the send with the workflows profile failed: "+err.Error(), refused.Detail)
		}
	}
	if refused, ok := errors.AsType[*conflicts.WorkflowsRefusedError](err); ok {
		b.log().WarnContext(ctx, "dispatch: merge bot: GitHub refused the staging push with the workflows profile",
			"repo", s.Repo, "staging", s.ID, "ref", push.Ref, "refusal", refused.Detail)
		return b.endWorkflowsRefused(ctx, s, "GitHub refused the staging push with the workflows profile: "+refused.Detail)
	}
	if err != nil {
		return b.stagingWorkerError(ctx, s, err)
	}
	if answer.Changed {
		return b.endStaging(ctx, s, push.N, push.Run, StagingBuildChanged, nil, nil)
	}
	if unconfirmedPush(s, answer) {
		return false, errUnconfirmedStagingPush
	}
	return stagingCAS(b.Stagings.MarkPushSent(ctx, s.Repo, s.ID, push.N))
}

var errUnconfirmedStagingPush = errors.New("staging worker did not confirm the intended SHA push")

func unconfirmedPush(s Staging, answer conflicts.StageAnswer) bool {
	return !answer.Changed && (!answer.Pushed || answer.SHA != s.SHA)
}

func (b *Bot) workflowsRetryLater(ctx context.Context, s Staging, push StagingPush, dbNow time.Time, err error, last, refusal string) (bool, error) {
	if stagingStallReason(s, dbNow) == "" {
		return false, err
	}
	b.log().WarnContext(ctx, "dispatch: merge bot: the workflows push was not sent within its 30-minute send budget",
		"repo", s.Repo, "staging", s.ID, "ref", push.Ref, "last_error", last, "refusal", refusal)
	return b.endWorkflowsRefused(ctx, s, "workflows push not sent within its 30-minute send budget: "+last+"; GitHub had refused the plain push: "+refusal)
}

func (b *Bot) endWorkflowsRefused(ctx context.Context, s Staging, reason string) (bool, error) {
	ended, err := b.Stagings.EndWorkflowsRefusedStaging(ctx, s.Repo, s.ID, s.Progress(), strings.ToValidUTF8(strings.ReplaceAll(reason, "\x00", ""), "\uFFFD"), b.endMode(s))
	b.retireBuild(s, ended, err)
	return true, err
}

func (b *Bot) stepTester(ctx context.Context, s Staging, push StagingPush, dbNow time.Time, cache *causeCache) (bool, error) {
	if len(push.Cancelled) > 0 {
		return b.cancelStaging(ctx, s, push, push.Cancelled, push.CancelNamed, push.CancelReason)
	}
	return b.testerOf(s).step(ctx, b, s, push, dbNow, cache)
}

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
	actOnEnd := noResult
	if push.Run == 0 {
		if completionErr != nil {
			return false, completionErr
		}
		if pushRun.ID == 0 {
			if dbNow.Sub(push.SentAt) > b.intervals().StagingRunGrace {
				return b.cancelStaging(ctx, s, push, []string{"start"}, []int{}, PushOutsideCancel)
			}
			return false, nil
		}
		if bound, err := b.Stagings.RecordStagingRun(ctx, s.Repo, s.ID, push.N, pushRun.ID); err != nil || !bound || !pushRun.Completed {
			return stagingCAS(bound, err)
		}
		if !actOnEnd {
			return stagingCAS(b.Stagings.RecordStagingCompletion(ctx, s.Repo, s.ID, push.N, pushRun.ID))
		}
		push.Run = pushRun.ID
	} else if push.CompletedAt.IsZero() && completionErr == nil && pushRun.ID != 0 && pushRun.Completed && !actOnEnd {
		if _, err := b.Stagings.RecordStagingCompletion(ctx, s.Repo, s.ID, push.N, push.Run); err != nil {
			return false, err
		}
		return true, nil
	}
	if completionErr == nil && pushRun.ID == 0 && !storedTimeout && dbNow.Sub(push.SentAt) > b.intervals().StagingRunGrace {
		return b.cancelStaging(ctx, s, push, []string{"start"}, []int{}, PushOutsideCancel)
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
	jobs, err := b.StagingGitHub.RunJobs(ctx, s.Repo, push.Run)
	if err != nil {
		if noResult {
			return lost(nil)
		}
		return false, errors.Join(completionErr, err)
	}
	if noResult && cievidence.Conclusion(pushRun.Conclusion) == cievidence.ConclusionCancelled && slices.ContainsFunc(jobs, func(job RunJob) bool { return cievidence.Conclusion(job.Conclusion).IsExactTimeout() }) {
		var timedOut []string
		for _, job := range jobs {
			if cievidence.Conclusion(job.Conclusion).IsExactTimeout() {
				timedOut = append(timedOut, job.Name)
			}
		}
		return stagingCAS(b.Stagings.RecordStagingTimeout(ctx, s.Repo, s.ID, push.N, push.Run, timedOut))
	}
	evidenceRun := GroupRun{ID: push.Run, Attempt: 1, HeadSHA: s.SHA, BaseSHA: s.BaseSHA}
	var failedJobs []FailedJob
	if slices.ContainsFunc(jobs, func(job RunJob) bool {
		return job.FailedInSetupStep
	}) {
		failures, err := readRunFailures(ctx, b.StagingGitHub, s.Repo, evidenceRun, cache)
		if err != nil {
			if noResult {
				return lost(jobs)
			}
			return false, err
		}
		failedJobs = failures.Jobs
	}
	if recovery := recoveryOf(jobs, failedJobs); recovery.Restart && !storedTimeout {
		return b.cancelStaging(ctx, s, push, recovery.Works, nil, PushOutsideCancel)
	}
	if completionErr != nil || pushRun.ID == 0 {
		return false, completionErr
	}
	if noResult {
		return lost(jobs)
	}
	state := judgeRun(jobs, s.SHA)
	switch cievidence.Conclusion(pushRun.Conclusion).Class() {
	case cievidence.ClassFail:
		if pushRun.Completed {
			state = RunRed
		}
	case cievidence.ClassPass:
	default:
		if state == RunGreen {
			state = RunIncomplete
		}
	}
	if storedTimeout || slices.ContainsFunc(jobs, func(job RunJob) bool {
		conclusion := cievidence.Conclusion(job.Conclusion)
		return conclusion.IsExactTimeout() || conclusion.IsExactFailure() && job.FailedInGroupsStep
	}) {
		state = RunRed
	}
	if !push.CompletedAt.IsZero() && state != RunIncomplete {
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
	}
	if push.CompletedAt.IsZero() || state == RunIncomplete {
		return false, nil
	}
	cause := Cause{Complete: true}
	if state == RunRed {
		members := make([]QueueEntry, len(s.Members))
		for i, m := range s.Members {
			members[i] = QueueEntry{Number: m.Number, Head: m.Head}
		}
		evidenceRun.Completed = true
		cause, err = stagingCauseOf(ctx, b.StagingGitHub, s.Repo, evidenceRun, members, cache)
		if err != nil {
			return false, err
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
	record, verdict := runCauseOf(RunCause{Repo: s.Repo, Run: push.Run, Attempt: 1, GroupSHA: s.SHA, At: dbNow}, cause)
	named := record.Named
	if _, err := b.Store.RecordRunCause(ctx, record); err != nil {
		return false, err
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
