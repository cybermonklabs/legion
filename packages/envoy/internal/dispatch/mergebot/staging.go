package mergebot

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
)

const (
	StagingRefsKeep           = 6 * time.Hour
	CancelLimit               = 3
	StagingTransitionsPerStep = 8
)

type StagingRun struct {
	GroupRun
	Branch string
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
	retry   map[string]uuid.UUID
}

func (b *Bot) logTokenRefusal(repo, permission string, err error) {
	// This clock limits diagnostics only; state, grace and retention use SQL time.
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

// stagingWriteRefused names the write a refused staging grant lacked: Contents write where the
// grant lacks it, else Workflows write.
func stagingWriteRefused(err error) string {
	if errors.Is(err, githubapp.ErrNoContentsWrite) {
		return "Contents: write"
	}
	return "Workflows: write"
}
func (b *Bot) logRetryError(s Staging, err error) {
	b.stagingLogs.mu.Lock()
	defer b.stagingLogs.mu.Unlock()
	if b.stagingLogs.retry == nil {
		b.stagingLogs.retry = map[string]uuid.UUID{}
	}
	if b.stagingLogs.retry[s.Repo] == s.ID {
		return
	}
	b.stagingLogs.retry[s.Repo] = s.ID
	b.log().Warn("dispatch: merge bot: retry record could not authorize a retry", "repo", s.Repo, "staging", s.ID, "error", err)
}

func (b *Bot) stageStep(ctx context.Context, repo string) {
	if mode := b.Modes.Of(repo); mode != ModeStage && !finishesLanding(mode) {
		return
	}
	if b.Store == nil || b.Stagings == nil || b.Builder == nil || b.Tokens == nil || b.StagingGitHub == nil {
		return
	}
	if err := b.finishStagings(ctx, repo); err != nil {
		b.log().Warn("dispatch: merge bot: finish staging", "repo", repo, "error", err)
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
				if err := b.finishStagings(ctx, repo); err != nil {
					b.log().Warn("dispatch: merge bot: finish staging", "repo", repo, "error", err)
				}
				return
			}
		}
	}
}

// startStaging starts a staging of the last group, or none in drain, which begins nothing.
func (b *Bot) startStaging(ctx context.Context, repo string, budget *outcomeState) (bool, error) {
	if b.Modes.Of(repo) == ModeDrain {
		return false, nil
	}
	group, ok, err := b.Store.LastGroup(ctx, repo)
	if err != nil || !ok {
		return false, err
	}
	inspect, fresh := b.stagingHalfPullReaders(repo, budget)
	// skipHalf passes over a cooling half this step and consumes one that can no longer stage.
	skipHalf := func(selected StagingSelection, split Staging, half []int) error {
		if selected.CoolingDown {
			return nil
		}
		_, err := b.Stagings.ConsumeStagingHalf(ctx, repo, split.ID, half)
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
		if hasHalf && len(selected.Members) == 0 {
			if err := skipHalf(selected, split, half); err != nil {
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
						continue
					}
				}
				verified = append(verified, m)
			}
			selected, err = ReadStagingSelection(ctx, b.Stagings, repo, verified, group)
			if err != nil {
				return false, err
			}
			if len(selected.Members) == 0 {
				if !readFailed {
					if err := skipHalf(selected, split, half); err != nil {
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
		if found && last.BaseSHA == group.BaseSHA && sameStagingMembers(last.Members, members) {
			return false, nil
		}
		// The check reads the grant, and mints nothing: Contents write, and Workflows write, since
		// a push whose member's file list cannot show it changes no workflow needs both. Without
		// them such a staging would stall; any failure to read the grant starts no staging either.
		// The push's own run is the staging's CI, so the bot asks for no Actions write.
		if err := b.Tokens.StagingGranted(ctx, repo, "contents", "workflows"); err != nil {
			b.logTokenRefusal(repo, stagingWriteRefused(err), err)
			return false, nil
		}
		id, err := uuid.NewV7()
		if err != nil {
			return false, err
		}
		staging := Staging{Repo: repo, ID: id, Group: group.ID, BaseSHA: group.BaseSHA, Members: members, StartedMode: b.Modes.Of(repo)}
		if hasHalf {
			staging.HalfOf = split.ID
		}
		return b.Stagings.StartStaging(ctx, staging)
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

// workflowsPath is the directory GitHub lets an App push a file into, or change or remove one
// in, only with a token that holds Workflows write.
const workflowsPath = ".github/workflows/"

// stagingRequest is s's build request, or its push request where push, under a fresh
// contents-write token, or not ok after a logged token refusal or an unresolved lower-layer head.
// A push request's token holds Workflows write too where a member may touch a workflow file
// (stagingChangesWorkflows): GitHub refuses the push of such a merge without it.
func (b *Bot) stagingRequest(ctx context.Context, s Staging, push bool, cache *causeCache) (conflicts.StageRequest, bool) {
	mint, permission := b.Tokens.ContentsWriteToken, "Contents: write"
	if push && b.stagingChangesWorkflows(ctx, s, cache) {
		mint, permission = b.Tokens.WorkflowsWriteToken, "Workflows: write"
	}
	token, err := mint(ctx, s.Repo)
	if err != nil {
		b.logTokenRefusal(s.Repo, permission, err)
		return conflicts.StageRequest{}, false
	}
	req := conflicts.StageRequest{Repo: s.Repo, Token: token, Base: s.BaseSHA, Push: push, Members: make([]conflicts.StageMember, 0, len(s.Members))}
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

// stagingChangesWorkflows is whether a member of s may add, change or remove a file under
// workflowsPath (memberChangesWorkflows).
func (b *Bot) stagingChangesWorkflows(ctx context.Context, s Staging, cache *causeCache) bool {
	return slices.ContainsFunc(s.Members, func(m Member) bool { return b.memberChangesWorkflows(ctx, s, m, cache) })
}

// memberChangesWorkflows is whether m, a member of s, may add, change or remove a file under
// workflowsPath, as its pull request's file list says (StagingReads.Changes), read once a step per
// head through cache. A list cut short (MemberChange.Truncated) cannot show that it holds no such
// file, and neither can a list GitHub did not answer, which is logged and read again by the next
// request, so each counts as one: the push or the queue entry goes on with Workflows write rather
// than wait on a read.
func (b *Bot) memberChangesWorkflows(ctx context.Context, s Staging, m Member, cache *causeCache) bool {
	if cache.changes == nil {
		cache.changes = map[headKey]MemberChange{}
	}
	head := headKey{m.Number, m.Head}
	change, held := cache.changes[head]
	if !held {
		var err error
		if change, err = b.StagingGitHub.Changes(ctx, s.Repo, m.Number, m.Head); err != nil {
			b.log().WarnContext(ctx, "dispatch: merge bot: could not read a member's changes; its push or queue entry asks for Workflows write",
				"repo", s.Repo, "staging", s.ID, "number", m.Number, "error", err)
			return true
		}
		cache.changes[head] = change
	}
	isWorkflow := func(path string) bool { return strings.HasPrefix(path, workflowsPath) }
	return change.Truncated || slices.ContainsFunc(change.Files, isWorkflow) || slices.ContainsFunc(change.Removed, isWorkflow)
}
func (b *Bot) advanceStaging(ctx context.Context, s Staging, dbNow time.Time, cache *causeCache) (bool, error) {
	mode := b.Modes.Of(s.Repo)
	if (finishesLanding(mode) || mode == ModeStage) && (s.Verdict == StagingPassed || s.Verdict == StagingLands) {
		return b.landStaging(ctx, s)
	}
	moved, err := b.tryStagingTransition(ctx, s, dbNow, cache)
	if moved {
		return moved, err
	}
	if reason := stagingStallReason(s, dbNow); reason != "" {
		if err != nil {
			b.log().Warn("dispatch: merge bot: transition could not move before ending stalled staging", "repo", s.Repo, "error", err)
		}
		return stagingCAS(b.Stagings.EndStalledStaging(ctx, s.Repo, s.ID, s.Progress(), reason, b.endMode(s)))
	}
	return false, err
}

// A deadline never discards an available build, push, observation or verdict.
func (b *Bot) tryStagingTransition(ctx context.Context, s Staging, dbNow time.Time, cache *causeCache) (bool, error) {
	group, found, err := b.Store.LastGroup(ctx, s.Repo)
	if err != nil {
		return false, err
	}
	if found && slices.ContainsFunc(group.LeftOut, func(left LeftOut) bool {
		return (left.Reason == LeftOutHeld || left.Reason == LeftOutDraft) && slices.ContainsFunc(s.Members, func(m Member) bool { return m.Number == left.Number })
	}) {
		n, run := stagingPushPosition(s.Pushes)
		// No staging-cancel writer exists. Ignore this run's eventual result.
		return b.endStaging(ctx, s, n, run, StagingNotReady, nil, nil)
	}
	if s.SHA == "" {
		req, ok := b.stagingRequest(ctx, s, false, cache)
		if !ok {
			return false, nil
		}
		answer, err := b.Builder.Stage(ctx, req)
		if err != nil {
			return b.stagingWorkerError(ctx, s, err)
		}
		if answer.Conflict != nil {
			return b.endStaging(ctx, s, 0, 0, StagingConflict, stagingLefts(s, []int{answer.Conflict.Number}, LeftConflict, 0, strings.Join(answer.Conflict.Files, ", ")), nil)
		}
		return stagingCAS(b.Stagings.RecordStagingBuild(ctx, s.Repo, s.ID, answer.SHA, answer.Tree, answer.Commits))
	}
	if len(s.Pushes) == 0 {
		return b.intendStagingPush(ctx, s, 0, 0, PushFirst, nil)
	}
	push := s.Pushes[len(s.Pushes)-1]
	if push.SentAt.IsZero() {
		req, ok := b.stagingRequest(ctx, s, true, cache)
		if !ok {
			return false, nil
		}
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
	// The push started the staging's CI: ci.yaml runs on a push of the bot's branches. The run is
	// the lowest push run at the staged commit on the push's own branch.
	runs, completionErr := b.StagingGitHub.EventRuns(ctx, s.Repo, s.SHA, StagingRunEvent)
	var pushRun StagingRun
	if completionErr == nil {
		for _, run := range runs {
			if run.Branch == push.Ref && (push.Run == 0 && (pushRun.ID == 0 || run.ID < pushRun.ID) || run.ID == push.Run) {
				pushRun = run
			}
		}
	}
	if push.Run == 0 {
		if completionErr != nil {
			return false, completionErr
		}
		if pushRun.ID != 0 {
			// The listing that binds the run may already show it ended: keep that observation.
			if bound, err := b.Stagings.RecordStagingRun(ctx, s.Repo, s.ID, push.N, pushRun.ID); err != nil || !bound || !pushRun.Completed {
				return stagingCAS(bound, err)
			}
			return stagingCAS(b.Stagings.RecordStagingCompletion(ctx, s.Repo, s.ID, push.N, pushRun.ID))
		}
		if dbNow.Sub(push.SentAt) > b.intervals().StagingRunGrace {
			return b.cancelStaging(ctx, s, push, []string{"start"}, PushOutsideCancel)
		}
		return false, nil
	}
	// Completion is independent evidence: a jobs-read error must not prevent
	// its database-time deadline from starting.
	if push.CompletedAt.IsZero() && completionErr == nil && pushRun.ID != 0 && pushRun.Completed {
		if _, err := b.Stagings.RecordStagingCompletion(ctx, s.Repo, s.ID, push.N, push.Run); err != nil {
			return false, err
		}
		return true, nil
	}
	if completionErr == nil && pushRun.ID == 0 && dbNow.Sub(push.SentAt) > b.intervals().StagingRunGrace {
		return b.cancelStaging(ctx, s, push, []string{"start"}, PushOutsideCancel)
	}
	jobs, err := b.StagingGitHub.RunJobs(ctx, s.Repo, push.Run)
	if err != nil {
		return false, errors.Join(completionErr, err)
	}
	var failedJobs []FailedJob
	if slices.ContainsFunc(jobs, func(job RunJob) bool {
		return job.FailedInSetupStep
	}) {
		failures, err := readRunFailures(ctx, b.StagingGitHub, s.Repo, GroupRun{ID: push.Run, Attempt: 1}, cache)
		if err != nil {
			return false, err
		}
		failedJobs = failures.Jobs
	}
	// An outside cancel restarts before readiness is judged, so waiting for the window's next
	// judgement cannot hold it past its 15-minute bound; the restarted run's end reads readiness.
	// The jobs alone show it, so an unreadable run listing does not hold it.
	if recovery := recoveryOf(jobs, failedJobs); recovery.Restart {
		if len(push.Retry) > 0 {
			executed, readErr := b.StagingGitHub.ExecutedTargets(ctx, s.Repo, push.Run)
			if readErr != nil {
				b.log().Warn("dispatch: merge bot: read retry execution before recovery", "repo", s.Repo, "staging", s.ID, "run", push.Run, "error", readErr)
			} else {
				push.Retry = retryPasses(push.Retry, push.Run, executed)
			}
		}
		return b.cancelStaging(ctx, s, push, recovery.Works, PushOutsideCancel)
	}
	if completionErr != nil || pushRun.ID == 0 {
		return false, completionErr
	}
	state := judgeRun(jobs, s.SHA)
	switch cievidence.Conclusion(pushRun.Conclusion).Class() {
	case cievidence.ClassFail:
		// A run GitHub ended failed is red, whatever its jobs listing shows: a run that failed
		// before its gates ran has no gate to read.
		if pushRun.Completed {
			state = RunRed
		}
	case cievidence.ClassPass:
	default:
		// Only a run GitHub ended in success lands, as its ci-ok says.
		if state == RunGreen {
			state = RunIncomplete
		}
	}
	// A timed-out job, or a test that failed where the run's groups run, is red even when a
	// cancellation left the gates without a result: neither a restart nor a pass can erase it.
	if slices.ContainsFunc(jobs, func(job RunJob) bool {
		conclusion := cievidence.Conclusion(job.Conclusion)
		return conclusion.IsExactTimeout() || conclusion.IsExactFailure() && job.FailedInGroupsStep
	}) {
		state = RunRed
	}
	if !push.CompletedAt.IsZero() && state != RunIncomplete {
		ready, judged := b.stagingReadyAtConclusion(ctx, s)
		if !judged {
			return false, nil
		}
		if !ready {
			return b.endStaging(ctx, s, push.N, push.Run, StagingNotReady, nil, nil)
		}
	}
	if pushRun.Completed && cievidence.Conclusion(pushRun.Conclusion).Class() == cievidence.ClassCancelled && state != RunRed {
		return b.cancelStaging(ctx, s, push, []string{"workflow"}, PushOutsideCancel)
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
		cause, err = stagingCauseOf(ctx, b.StagingGitHub, s.Repo, GroupRun{ID: push.Run, Attempt: 1, Completed: true}, members, cache)
		if err != nil {
			return false, err
		}
		// Attribution repeats the annotation read. A later refusal must not
		// erase a timeout already observed by this transition's jobs read.
		for _, job := range jobs {
			if cievidence.Conclusion(job.Conclusion).IsExactTimeout() {
				cause.Unknown = fmt.Sprintf("job %q exceeded its execution time limit", job.Name)
				break
			}
		}
		if s.FirstFailure.Run == 0 {
			started, err := b.StagingGitHub.AttemptStarted(ctx, s.Repo, push.Run, 1)
			if err != nil {
				return false, err
			}
			s.FirstFailure, err = b.Stagings.RecordFirstFailure(ctx, s.Repo, s.ID, push.Run, 1, started)
			if err != nil {
				return false, err
			}
		}
	}
	// Recovery changes the ref, not the evidence a previous retry still owes.
	if len(push.Retry) > 0 {
		executed, err := b.StagingGitHub.ExecutedTargets(ctx, s.Repo, push.Run)
		if err != nil {
			return false, err
		}
		push.Retry = retryPasses(push.Retry, push.Run, executed)
		if unprovenRetryCache(s, push, executed) {
			if state == RunRed {
				record, _ := runCauseOf(RunCause{Repo: s.Repo, Run: push.Run, Attempt: 1, GroupSHA: s.SHA, At: dbNow}, cause)
				if _, err := b.Store.RecordRunCause(ctx, record); err != nil {
					return false, err
				}
			}
			return b.endStaging(ctx, s, push.N, push.Run, StagingRetryUnproven, nil, nil)
		}
		var admitted bool
		admitted, cause = admitRetry(s, push, state, cause, executed)
		if admitted {
			return b.endStaging(ctx, s, push.N, push.Run, StagingPassed, nil, nil)
		}
	} else if state == RunGreen {
		return b.endStaging(ctx, s, push.N, push.Run, StagingPassed, nil, nil)
	}
	record, verdict := runCauseOf(RunCause{Repo: s.Repo, Run: push.Run, Attempt: 1, GroupSHA: s.SHA, At: dbNow}, cause)
	named := record.Named
	if _, err := b.Store.RecordRunCause(ctx, record); err != nil {
		return false, err
	}
	pairs, err := retryPairs(ctx, b.Flaky, s.Repo, cause, s.Retried, s.FirstFailure)
	if err != nil {
		b.logRetryError(s, err)
	} else if len(pairs) > 0 {
		return b.intendStagingPush(ctx, s, push.N, push.Run, PushRetry, pairs)
	}
	switch verdict {
	case CauseLands:
		return b.endStaging(ctx, s, push.N, push.Run, StagingLands, nil, nil)
	case CauseRunsAgain:
		var works []string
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
		return b.cancelStaging(ctx, s, push, works, PushRunsAgain)
	case CauseLeaves:
		var left []StagingLeft
		for _, number := range named {
			if m, ok := memberNumber(s.Members, number); ok {
				left = append(left, stagingLeft(s, m, LeftOwnFailure, push.Run, namingTest(cause, number)))
			}
		}
		return b.endStaging(ctx, s, push.N, push.Run, StagingLeaves, left, nil)
	default:
		halves := splitStaging(s.Members)
		if len(halves) < 2 {
			reason := cause.Unknown
			if reason == "" {
				reason = "the failed targets do not identify a unique responsible member of this unit"
			}
			return stagingCAS(b.Stagings.EndUnknownStaging(ctx, s.Repo, s.ID, push.N, push.Run, reason, b.endMode(s)))
		}
		return b.endStaging(ctx, s, push.N, push.Run, StagingSplits, nil, halves)
	}
}

func stagingLeft(s Staging, m Member, reason string, run int64, test string) StagingLeft {
	return StagingLeft{Repo: s.Repo, Staging: s.ID, Number: m.Number, Head: m.Head, IssueKey: m.Rank.IssueKey, Reason: reason, Run: run, Test: test}
}

// stagingLefts is the departure of each of numbers that is a member of s, for one reason and test.
func stagingLefts(s Staging, numbers []int, reason string, run int64, test string) []StagingLeft {
	var left []StagingLeft
	for _, number := range numbers {
		if m, ok := memberNumber(s.Members, number); ok {
			left = append(left, stagingLeft(s, m, reason, run, test))
		}
	}
	return left
}

// endStaging ends s, expected at push n and run, with verdict, its departures and its halves.
func (b *Bot) endStaging(ctx context.Context, s Staging, n int, run int64, verdict StagingVerdict, left []StagingLeft, halves [][]int) (bool, error) {
	return stagingCAS(b.Stagings.EndStaging(ctx, s.Repo, s.ID, n, run, verdict, left, halves, b.endMode(s)))
}

// endMode is the mode s ends in: its repository's mode, except in drain. Drain finishes a staging
// land started under land's rules, so one started under land ends in land, and a passed one stays
// in flight to land and its heads get their checks. Any other staging ends in drain, which lands
// nothing: one started under stage, which stage would not have landed, and one whose start mode
// is unknown, a row from before the mode was recorded, which may have started under stage.
func (b *Bot) endMode(s Staging) string {
	mode := b.Modes.Of(s.Repo)
	if mode == ModeDrain && s.StartedMode == ModeLand {
		return ModeLand
	}
	return mode
}
func (b *Bot) intendStagingPush(ctx context.Context, s Staging, after int, run int64, reason string, pairs []RetryPair) (bool, error) {
	return stagingCAS(b.Stagings.IntendPush(ctx, s.Repo, s.ID, after, run, StagingPush{N: after + 1, Ref: fmt.Sprintf("automation/merge-bot/%s/%d", s.ID, after+1), Reason: reason, Retry: pairs}))
}
func (b *Bot) cancelStaging(ctx context.Context, s Staging, push StagingPush, works []string, reason string) (bool, error) {
	works = slices.Clone(works)
	slices.Sort(works)
	works = slices.Compact(works)
	counts, ok, err := b.Stagings.ObserveCancels(ctx, s.Repo, s.ID, push.N, push.Run, works)
	if err != nil {
		return false, err
	}
	if !ok {
		return true, nil
	}
	for _, count := range counts {
		if count < CancelLimit {
			continue
		}
		numbers := make([]int, len(s.Members))
		for i, m := range s.Members {
			numbers[i] = m.Number
		}
		return b.endStaging(ctx, s, push.N, push.Run, StagingCancelledThrice, stagingLefts(s, numbers, LeftCancelledThrice, push.Run, strings.Join(works, ", ")), nil)
	}
	return b.intendStagingPush(ctx, s, push.N, push.Run, reason, push.Retry)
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
			token, err := b.Tokens.ContentsWriteToken(ctx, repo)
			if err != nil {
				b.logTokenRefusal(repo, "Contents: write", err)
				pending = errors.Join(pending, err)
				continue
			}
			if err := b.Builder.DeleteStagingRefs(ctx, conflicts.DeleteRefsRequest{Repo: repo, Token: token, Refs: refs}); err != nil {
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
