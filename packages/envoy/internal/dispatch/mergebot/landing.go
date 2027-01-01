package mergebot

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
)

func (b *Bot) landSurfaces() (LandStore, LandReads, LandWrites, error) {
	store, ok := b.Stagings.(LandStore)
	if !ok || b.WindowLease == nil {
		return nil, nil, nil, errors.New("merge bot landing store or window lease is unavailable")
	}
	reads, ok := b.StagingGitHub.(LandReads)
	if !ok || b.Writes == nil {
		return nil, nil, nil, errors.New("merge bot landing reads or writes are unavailable")
	}
	return store, reads, b.Writes, nil
}

type landing struct {
	b      *Bot
	store  LandStore
	reads  LandReads
	writes LandWrites
	s      Staging
	merged map[string]bool
	// now is the database's time at the step, against which a wait for a check is measured.
	now    time.Time
	branch string
}

func (b *Bot) landStaging(ctx context.Context, s Staging, now time.Time) (bool, error) {
	store, reads, writes, err := b.landSurfaces()
	if err != nil {
		return false, err
	}
	_, err = b.WindowLease(ctx, func(ctx context.Context) error {
		current, now, found, err := b.Stagings.InFlightStaging(ctx, s.Repo)
		if err != nil || !found || current.ID != s.ID {
			return err
		}
		return (&landing{b: b, store: store, reads: reads, writes: writes, s: current, now: now}).step(ctx)
	})
	return false, err
}

func (l *landing) step(ctx context.Context) error {
	if seen, judged := l.b.latest[l.s.Repo]; judged {
		l.branch = seen.snapshot.DefaultBranch
	}
	mode := l.b.Modes.Of(l.s.Repo)
	if mode == ModeStage {
		if l.s.Tester == TesterBuild && l.s.StartedMode == ModeLand && l.s.EndedMode == ModeLand {
			if l.branch == "" {
				return nil
			}
			recovered, err := l.recoverFinishedLanding(ctx)
			if err != nil || recovered {
				return err
			}
		}
		return l.stop(ctx, "land mode changed to stage")
	}
	if !finishesLanding(mode) {
		return nil
	}
	found, err := l.settle(ctx)
	if err != nil {
		return err
	}
	failure, err := l.store.LandingFailure(ctx, l.s.Repo, l.s.ID)
	if err != nil {
		return err
	}
	if failure != "" {
		return l.rollback(ctx, found.waiting, failure)
	}
	if err := l.leaveRefused(ctx, found.refused); err != nil {
		return err
	}
	if found.doubt {
		return l.fail(ctx, "GitHub may still run a stack merge whose request the merge bot did not record; the landing ends in doubt, and the bot posts nothing on that unit's heads")
	}
	if found.waiting || !l.b.swept[l.s.Repo] {
		return nil
	}
	if len(l.s.Pushes) > 0 && l.s.Pushes[len(l.s.Pushes)-1].isKeyedRetry() {
		return l.end(ctx, "an earlier keyed retry cannot authorize this landing")
	}
	seen, judged := l.b.latest[l.s.Repo]
	if !judged || seen.evaluation.InputFingerprint == "" || seen.snapshot.DefaultBranch == "" {
		return nil
	}
	for range len(l.s.Members) + 1 {
		err := l.mergeUnits(ctx, mode, seen)
		if !errors.Is(err, errMemberLeft) {
			return err
		}
	}
	return nil
}

var errMemberLeft = errors.New("a member left the landing")

func memberLeft(err error) error {
	if err != nil {
		return err
	}
	return errMemberLeft
}

func (l *landing) mergeUnits(ctx context.Context, mode string, seen evaluated) error {
	merges, err := l.store.Merges(ctx, l.s.Repo, l.s.ID)
	if err != nil {
		return err
	}
	members, err := l.remainingMembers(ctx)
	if err != nil {
		return err
	}
	mainAt, lastMerge := l.s.BaseSHA, ""
	proved, readAll := false, true
	for i, unit := range StagingUnits(members) {
		_, confirmed := confirmedIn(merges, unit)
		if !confirmed && mode != ModeDrain && !l.retryDue(merges, unit) {
			return nil
		}
		var workflows bool
		var profileErr error
		if !confirmed && mode != ModeDrain {
			workflows, profileErr = l.b.membersChangeWorkflows(ctx, l.s.Repo, unit)
		}
		done, commit, pulls, err := l.landed(ctx, merges, unit, mainAt)
		if err != nil || done == unitStopped {
			return err
		}
		if done == unitLanded {
			mainAt, lastMerge = commit, commit
			continue
		}
		if done == unitPartial {
			return l.fail(ctx, fmt.Sprintf("the stack of #%d merged only in part, up to %s; its other layers go back for another test", unit[len(unit)-1].Number, commit))
		}
		if mode == ModeDrain {
			return l.end(ctx, drainReason)
		}
		// Settling the landing's recorded merges, its planned failure posts and the units that
		// landed does not wait for the rules: a success the landing posted is taken back also where
		// the bot may no longer land. Only a new post and a new merge wait for a judgment whose rules
		// let the bot land (judgedLandingAllowed); the landing's guard reads the rules again before
		// each of them (landingRulesCurrent).
		if mode == ModeLand && !l.b.judgedLandingAllowed(l.s.Repo) {
			return nil
		}
		if !proved {
			reason, wait, err := l.proveTested(ctx, seen.snapshot)
			if err != nil || wait {
				return err
			}
			if reason != "" {
				if l.s.Tester != TesterBuild {
					if err := l.store.PauseLanding(ctx, l.s.Repo, l.s.ID, reason); err != nil {
						return err
					}
				}
				return l.fail(ctx, reason)
			}
			proved = true
		}
		if profileErr != nil {
			return profileErr
		}
		rest := members[slices.IndexFunc(members, func(m Member) bool { return m.Number == unit[0].Number }):]
		landedNow, commit, err := l.mergeUnit(ctx, seen, unit, pulls, workflows, rest, i == 0, readAll)
		if err != nil || !landedNow {
			return err
		}
		readAll = false
		mainAt, lastMerge = commit, commit
	}
	if lastMerge == "" {
		return l.endWithNoMerge(ctx, merges)
	}
	return l.finish(ctx, lastMerge)
}

func (l *landing) remainingMembers(ctx context.Context) ([]Member, error) {
	departed, err := l.store.LandingDepartures(ctx, l.s.Repo, l.s.ID)
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(slices.Clone(l.s.Members), func(m Member) bool { return departed[m.Number] == m.Head }), nil
}

const (
	landRetryWait       = 15 * time.Second
	landRetryWaitMax    = 16 * time.Minute
	mergeCallNotSent    = "the merge call did not reach GitHub"
	mergeCallNotApplied = "GitHub did not act on the merge call"
	callNotSent         = "not_sent"
	callNotApplied      = "not_applied"
)

func (l *landing) retryDue(merges []MergeAction, unit []Member) bool {
	var last time.Time
	wait := time.Duration(0)
	for _, a := range merges {
		if !a.of(unit) || a.Action != MergeFailurePosted || a.RefusedKind != "" || a.FailurePlan.CallEndedAt == nil &&
			!a.directPending() && !a.StackCall && a.Request == "" && !a.FailurePlan.callNotTaken() {
			continue
		}
		wait = min(max(2*wait, landRetryWait), landRetryWaitMax)
		ended := a.IntendedAt
		switch {
		case a.FailurePlan.CallEndedAt != nil:
			ended = *a.FailurePlan.CallEndedAt
		case !a.FailurePostedAt.IsZero():
			ended = a.FailurePostedAt
		}
		if ended.After(last) {
			last = ended
		}
	}
	return wait == 0 || !l.now.Before(last.Add(wait))
}

// proveTested answers why the staging's test does not let its group merge, or "" when it does, and
// whether the landing waits to know. The build tester's proof is its accepted result with complete
// reports. The GitHub tester's proof is the checks of the staging's list at the staging commit, read
// again, those of the push that passed (readPushChecks), and judged as the staging's verdict judged
// them (judgeStagingChecks, spec R21): a listed check that failed, a list with no success, or one
// that cannot be read or is empty, gives no proof; a listed check missing there or still running
// makes the landing wait until it ends, for both of the deployment's waits from the staging's pass
// (checkWaits), and then gives no proof. Checks that GitHub does not answer make it wait for the
// same time, and then give no proof.
func (l *landing) proveTested(ctx context.Context, snapshot mergewindow.Snapshot) (string, bool, error) {
	if l.s.Tester != TesterBuild {
		list, read := l.b.stagingChecks(l.s.Repo, snapshot)
		if !read || len(list) == 0 {
			return fmt.Sprintf("the list of checks that must pass at the staging commit %s cannot be read or is empty", l.s.SHA), false, nil
		}
		// The read must leave the lease the time to end the landing where it fails after the wait. A
		// step with less of the lease left reads in a later lease while the wait lasts, and after the
		// wait it reads with the time left, so that no short lease defers the proof past the wait.
		waitEnded := l.s.TestedAt.IsZero() || l.now.Sub(l.s.TestedAt) >= l.b.checkWaits()
		if !leaseLeft(ctx, landingEndReserve+checkReadBudget) {
			switch {
			case !waitEnded:
				return "", true, nil
			case !leaseLeft(ctx, landingEndReserve):
				return fmt.Sprintf("the checks at the staging commit %s could not be read within %s of the staging's pass: no lease time was left to read them", l.s.SHA, l.b.checkWaits()), false, nil
			}
		}
		var passed StagingPush
		if n := len(l.s.Pushes); n > 0 {
			passed = l.s.Pushes[n-1]
		}
		readCtx, cancel := checkReadContext(ctx)
		runs, statuses, err := readPushChecks(readCtx, l.reads, l.s, passed, list)
		cancel()
		if err != nil {
			if ctx.Err() == nil && waitEnded {
				return fmt.Sprintf("the checks at the staging commit %s could not be read within %s of the staging's pass: %v", l.s.SHA, l.b.checkWaits(), err), false, nil
			}
			return "", false, err
		}
		judged := judgeStagingChecks(snapshot, list, runs, statuses)
		switch state, wait := judged.State(); {
		case state == RunRed:
			return fmt.Sprintf("the required check %s did not pass at the staging commit %s", judged.FailedNames[0], l.s.SHA), false, nil
		case wait && waitEnded:
			return fmt.Sprintf("the required check %s did not end at the staging commit %s within %s of the staging's pass", judged.Waiting, l.s.SHA, l.b.checkWaits()), false, nil
		case wait:
			return "", true, nil
		case len(judged.NoResult) > 0:
			return fmt.Sprintf("the required check %s has no result at the staging commit %s", judged.NoResult[0], l.s.SHA), false, nil
		case state != RunGreen:
			return fmt.Sprintf("no required check ended with success at the staging commit %s", l.s.SHA), false, nil
		}
		return "", false, nil
	}
	tester := l.b.BuildTester
	if tester == nil || tester.Journal == nil {
		return "", false, errBuildTesterMissing
	}
	push, _ := stagingPushPosition(l.s.Pushes)
	events, err := tester.Journal.BuildEvents(ctx, l.s.Repo, l.s.ID, push)
	if err != nil {
		return "", false, err
	}
	read, ok := replayResult(events)
	if !ok || !read.reportsRecorded || read.MissingTestOutput != "" ||
		l.s.Verdict == StagingPassed && read.State != BuildPassed ||
		l.s.Verdict == StagingLands && read.State != BuildFailed {
		return "the staging has no accepted build result with complete report evidence", false, nil
	}
	return "", false, nil
}

// landingEndReserve is the part of the window's lease that a landing's read of the checks at the
// staging commit leaves for the write that ends the landing when the read fails after the wait
// (proveTested), and checkReadBudget the least time the read starts with while the wait lasts: a
// step with less of the lease left then reads in the next lease.
const (
	landingEndReserve = 10 * time.Second
	checkReadBudget   = 20 * time.Second
)

// checkReadContext is ctx, ended landingEndReserve before the lease would end.
func checkReadContext(ctx context.Context) (context.Context, context.CancelFunc) {
	if deadline, ok := ctx.Deadline(); ok {
		return context.WithDeadline(ctx, deadline.Add(-landingEndReserve))
	}
	return context.WithCancel(ctx)
}

const drainReason = "drain: the merge bot merges nothing new"

func (l *landing) mergeUnit(ctx context.Context, seen evaluated, unit []Member, pulls []PullRequestState, workflows bool, rest []Member, first, readAll bool) (bool, string, error) {
	if !seen.readinessCurrent() {
		return false, "", nil
	}
	prs := make(map[int]mergewindow.PullRequest, len(seen.snapshot.PullRequests))
	for _, pr := range seen.snapshot.PullRequests {
		prs[pr.Number] = pr
	}
	top := unit[len(unit)-1]
	stack := len(unit) > 1 || prs[top.Number].Stack != nil
	if stack && !l.b.Stacks[l.s.Repo] {
		return false, "", memberLeft(l.leaveNotReady(ctx, unit[0], prs[unit[0].Number].Head, fmt.Sprintf("%s: the stack route of %s is not proven", LeftOutStackNotProven, l.s.Repo), []int{}))
	}
	for i, m := range unit {
		base := seen.snapshot.DefaultBranch
		if i > 0 {
			base = prs[unit[i-1].Number].HeadRef
		}
		pull := pulls[i]
		if pull.Closed || pull.Merged || pull.Head != m.Head || (pull.Base != "" && pull.Base != base) {
			return false, "", memberLeft(l.leaveNotReady(ctx, m, pull.Head, "member head, state or base changed", []int{}))
		}
		if i > 0 && pull.BaseSHA != unit[i-1].Head {
			return false, "", memberLeft(l.leaveNotReady(ctx, m, pull.Head, fmt.Sprintf("its base is %s, not the tested head %s of #%d", cmp.Or(pull.BaseSHA, "unread"), unit[i-1].Head, unit[i-1].Number), []int{unit[i-1].Number}))
		}
	}
	bases := mergewindow.BaseHeads(seen.snapshot)
	guard, err := l.captureLandingGuard(ctx, &seen, rest, prs)
	if errors.Is(err, errLandingWaits) {
		return false, "", nil
	}
	if err != nil {
		return false, "", err
	}
	type unready struct {
		member Member
		named  []int
		err    error
	}
	var notReady []unready
	waits := false
	ready := unit
	if readAll {
		ready = rest
	}
	targets := make([]memberGroupTargets, 0, len(ready))
	for _, m := range ready {
		pr := prs[m.Number]
		checks, named, err := l.b.landingMemberReady(ctx, l.s, seen, m, pr, bases[pr.BaseRef])
		switch {
		case errors.Is(err, errPeerReadPending):
			return false, "", nil
		case errors.Is(err, errLandingWaits):
			waits = true
		case err != nil:
			notReady = append(notReady, unready{m, named, err})
		default:
			targets = append(targets, memberGroupTargets{member: m, checks: checks})
		}
	}
	mainAt, err := l.reads.BranchHead(ctx, l.s.Repo, seen.snapshot.DefaultBranch)
	if err != nil {
		return false, "", err
	}
	if first {
		input, err := l.b.Stagings.StagingWindowInput(ctx, l.s.Repo)
		if err != nil || input != seen.evaluation.InputFingerprint {
			return false, "", err
		}
	}
	if waits {
		return false, "", nil
	}
	for _, u := range notReady {
		if err := l.leaveNotReady(ctx, u.member, prs[u.member.Number].Head, u.err.Error(), u.named); err != nil {
			return false, "", err
		}
	}
	if len(notReady) > 0 {
		return false, "", errMemberLeft
	}
	if l.s.Tester == TesterBuild {
		ok, err := l.bindGroupTargets(ctx, targets, first)
		if err != nil || !ok {
			return false, "", err
		}
	}
	conflict, checked, err := l.mergesCleanly(ctx, unit, mainAt)
	if err != nil || !checked {
		return false, "", err
	}
	if conflict != nil {
		at := unit[0]
		if m, ok := memberNumber(unit, conflict.Number); ok {
			at = m
		}
		return false, "", memberLeft(l.leave(ctx, at, at.Head, LeftConflict, strings.Join(conflict.Files, ", "), nil))
	}
	if !leaseLeft(ctx, landUnitBudget) {
		return false, "", nil
	}
	ctx, cancel := unitContext(ctx)
	defer cancel()
	unsettled, err := l.store.UnsettledMerges(ctx, l.s.Repo)
	if err != nil {
		return false, "", err
	}
	for i := range unsettled {
		a := &unsettled[i]
		if a.Staging == l.s.ID || a.FailurePlan.Reason == "" ||
			!slices.ContainsFunc(unit, func(m Member) bool {
				return slices.Index(a.FailurePlan.Heads, m.Head) >= a.FailurePlan.Posted
			}) {
			continue
		}
		if done, err := l.b.postPlannedFailure(ctx, l.store, l.reads, l.writes, l.s.Repo, *a, sentEarlier); err != nil || !done {
			return false, "", err
		}
		a.Action = MergeFailurePosted
	}
	held := heldInDoubt(unsettled, l.s.ID)
	for _, m := range unit {
		if merge, found := held[m.Number]; found {
			return false, "", l.fail(ctx, fmt.Sprintf("#%d is held by merge %d, a stack merge GitHub may still run; the landing posts nothing and merges nothing on its heads", m.Number, merge))
		}
	}
	if ctx, err = l.writes.PrepareMerge(ctx, l.s.Repo, workflows); err != nil {
		return false, "", err
	}
	if err := guard(ctx); err != nil {
		if errors.Is(err, errLandingWaits) {
			err = nil
		}
		return false, "", err
	}
	id, err := l.store.IntendMerge(ctx, l.s.Repo, l.s.ID, unit, mainAt)
	if err != nil {
		return false, "", err
	}
	for _, m := range unit {
		if err := l.store.IntentStands(ctx, id); err != nil {
			return false, "", l.revokeAfter(ctx, id, "the merge bot stopped before the merge", err)
		}
		delete(l.b.sweep[l.s.Repo], m.Head)
		_, err := l.writes.PostCheck(githubrate.WithCaller(ctx, GitHubCaller), l.s.Repo, mergeBotPost(id, m.Head, true, ""), guard)
		if errors.Is(err, errLandingWaits) {
			return false, "", l.revokeAfter(ctx, id, "readiness changed before the merge", nil)
		}
		if err != nil {
			return false, "", l.revokeAfter(ctx, id, "a merge-bot post failed before the merge", err)
		}
	}
	if err := l.store.PostedSuccess(ctx, id); err != nil {
		return false, "", l.revokeAfter(ctx, id, "the merge bot stopped before the merge", err)
	}
	send := githubrate.WithCaller(ctx, GitHubCaller)
	if err := guard(send); err != nil {
		if errors.Is(err, errLandingWaits) {
			err = nil
		}
		return false, "", l.revokeAfter(ctx, id, "readiness changed before the merge", err)
	}
	if stack {
		return l.mergeStack(ctx, send, unit, id, mainAt, workflows)
	}
	message := landMessage(l.s, urgentRelease(prs[top.Number]), top)
	if landRun(l.s) == "" {
		l.b.log().Info("dispatch: merge bot: a squash merge is sent with no Train-Run or Train-Member trailer, since the staging's last push has no run",
			"repo", l.s.Repo, "staging", l.s.ID, "number", top.Number, "head", top.Head)
	}
	if err := l.store.SetDirectMergePending(ctx, id, true); err != nil {
		return false, "", l.revokeAfter(ctx, id, "the merge bot stopped before sending the direct squash", err)
	}
	commit, err := l.writes.SquashMerge(send, l.s.Repo, top.Number, top.Head, message, workflows)
	if err != nil {
		return l.mergeFailed(ctx, unit, id, mainAt, err)
	}
	if err := l.store.RecordDirectMerge(ctx, id, commit); err != nil {
		return false, "", err
	}
	squash, reason, err := squashOn(ctx, l.reads, l.s.Repo, mainAt, top.Number, commit)
	if err != nil {
		return false, "", err
	}
	if squash.Tree == "" {
		return false, "", l.fail(ctx, reason)
	}
	if len(squash.Parents) != 1 || squash.Parents[0] == "" {
		return false, "", l.fail(ctx, fmt.Sprintf("the commit GitHub returned for #%d is not a squash: %s", top.Number, commit))
	}
	layers := []MergeLayer{{Number: top.Number, Head: top.Head, Commit: commit, LandedAt: squash.CommittedAt}}
	kind, refused, err := foreignMerge(ctx, l.s, MergeAction{}, layers, []Commit{squash}, false, l.pullBase(top.Number))
	if err != nil {
		return false, "", err
	}
	if refused != "" {
		if err := l.store.RefuseMerge(ctx, id, kind, "unconfirmed merge: "+refused); err != nil {
			return false, "", err
		}
		return false, "", l.fail(ctx, refused)
	}
	bindLayerCommits(layers, []Commit{squash})
	if reason != "" {
		l.b.log().Info("dispatch: merge bot: main moved under a squash; the merge at the tested head counts",
			"repo", l.s.Repo, "staging", l.s.ID, "number", top.Number, "commit", commit, "reason", reason)
	}
	if err := l.store.ConfirmMerge(ctx, id, layers, false); err != nil {
		return false, "", err
	}
	return true, commit, nil
}

const (
	releaseLaneLabel   = "urgent-release"
	releaseLaneTrailer = "Release-Lane: urgent"
)

func urgentRelease(pr mergewindow.PullRequest) bool {
	return slices.ContainsFunc(pr.Labels, func(label string) bool { return strings.EqualFold(label, releaseLaneLabel) })
}

func landMessage(s Staging, urgent bool, members ...Member) string {
	message := landTrailers(landRun(s), members)
	if !urgent {
		return message
	}
	if message == "" {
		return releaseLaneTrailer
	}
	return message + "\n" + releaseLaneTrailer
}

func landTrailers(run string, members []Member) string {
	if run == "" || len(members) == 0 {
		return ""
	}
	var message strings.Builder
	message.WriteString("Train-Run: ")
	message.WriteString(run)
	for _, m := range members {
		fmt.Fprintf(&message, "\nTrain-Member: #%d %s", m.Number, m.Head)
	}
	return message.String()
}

func landRun(s Staging) string {
	push, run := stagingPushPosition(s.Pushes)
	if s.Tester == TesterBuild {
		ref := BuildRunRef{Staging: s.ID, Push: push}
		if !ref.valid() {
			return ""
		}
		return "build:" + BuildTargetRun(s, push)
	}
	if run <= 0 {
		return ""
	}
	return strconv.FormatInt(run, 10)
}

func (l *landing) mergesCleanly(ctx context.Context, unit []Member, mainAt string) (conflict *conflicts.StageConflict, checked bool, err error) {
	members := slices.Clone(unit)
	if _, below := memberNumber(unit, members[0].Lower); !below {
		members[0].Lower = 0
	}
	req, ok := l.b.stagingRequest(ctx, Staging{Repo: l.s.Repo, ID: l.s.ID, BaseSHA: mainAt, Members: members})
	if !ok {
		return nil, false, nil
	}
	answer, err := l.b.Builder.Stage(ctx, req)
	if err != nil {
		return nil, false, err
	}
	return answer.Conflict, true, nil
}

func (l *landing) mergeStack(ctx, send context.Context, unit []Member, id int64, mainAt string, workflows bool) (bool, string, error) {
	top := unit[len(unit)-1]
	message := landMessage(l.s, false, unit...)
	if err := l.store.MarkStackCall(ctx, id); err != nil {
		return false, "", l.revokeAfter(ctx, id, "the merge bot could not journal its stack merge before the call", err)
	}
	request, err := l.writes.MergeStack(send, l.s.Repo, top.Number, top.Head, message, workflows)
	answered := err == nil
	if answered {
		err = l.store.RecordStackMerge(ctx, id, request)
	} else {
		var refusal *MergeRefusal
		var notSent *MergeNotSent
		var notApplied *MergeNotApplied
		if errors.As(err, &refusal) || errors.As(err, &notSent) || errors.As(err, &notApplied) {
			return l.mergeFailed(ctx, unit, id, mainAt, err)
		}
	}
	if err != nil {
		ctx, cancel := unitContext(ctx)
		defer cancel()
		merges, readErr := l.store.Merges(ctx, l.s.Repo, l.s.ID)
		if readErr != nil {
			return false, "", readErr
		}
		switch state, commit, _, landErr := l.landed(ctx, merges, unit, mainAt); {
		case landErr != nil:
			return false, "", landErr
		case state == unitLanded:
			return true, commit, nil
		case state == unitStopped:
			return false, "", nil
		case state == unitOpen && !answered:
			return l.mergeFailed(ctx, unit, id, mainAt, err)
		}
		return false, "", l.fail(ctx, fmt.Sprintf("the stack merge of #%d has no recorded request: %v", top.Number, err))
	}
	found, err := l.settle(ctx)
	if err != nil || found.waiting {
		return false, "", err
	}
	i := slices.IndexFunc(found.refused, func(a MergeAction) bool { return a.ID == id })
	if i < 0 {
		return false, "", nil
	}
	return false, "", memberLeft(l.leaveRefused(ctx, found.refused[i:i+1]))
}

func (l *landing) leaveRefused(ctx context.Context, refused []MergeAction) error {
	for _, a := range refused {
		i := refusedLayer(a.Layers)
		if a.Staging != l.s.ID || i < 0 {
			continue
		}
		m, ok := memberNumber(l.s.Members, a.Layers[i].Number)
		if !ok || m.Head != a.Layers[i].Head {
			continue
		}
		if err := l.leave(ctx, m, m.Head, LeftRefused, a.Refused, nil); err != nil {
			return err
		}
	}
	return nil
}

func refusedLayer(layers []MergeLayer) int {
	merged := func(layer MergeLayer) bool { return layer.ObservedMerged || layer.Commit != "" }
	if !slices.ContainsFunc(layers, merged) {
		return len(layers) - 1
	}
	return slices.IndexFunc(layers, func(layer MergeLayer) bool { return !merged(layer) })
}

func (l *landing) mergeFailed(ctx context.Context, unit []Member, id int64, mainAt string, err error) (bool, string, error) {
	ctx, cancel := unitContext(ctx)
	defer cancel()
	var refusal *MergeRefusal
	var notSent *MergeNotSent
	var notApplied *MergeNotApplied
	notTaken := errors.As(err, &refusal) || errors.As(err, &notSent) || errors.As(err, &notApplied)
	recordEnd := l.store.RecordMergeCallEnd
	if notTaken {
		recordEnd = l.store.RecordMergeCallNotTaken
	}
	if endErr := recordEnd(ctx, id); endErr != nil {
		l.b.log().Warn("dispatch: merge bot: the end of a failed merge call was not recorded; its wait counts from the failure post",
			"repo", l.s.Repo, "staging", l.s.ID, "merge", id, "error", endErr)
	}
	if !notTaken {
		return false, "", l.revokeAfter(ctx, id, "the merge's outcome is unknown, and it did not merge", err)
	}
	merges, readErr := l.store.Merges(ctx, l.s.Repo, l.s.ID)
	if readErr != nil {
		return false, "", readErr
	}
	if i := slices.IndexFunc(merges, func(a MergeAction) bool { return a.ID == id && a.directPending() }); i >= 0 {
		if err := l.store.SetDirectMergePending(ctx, id, false); err != nil {
			return false, "", err
		}
		merges[i].Layers[0].DirectPending = false
	}
	state, commit, _, landErr := l.landed(ctx, merges, unit, mainAt)
	switch {
	case landErr != nil:
		return false, "", landErr
	case state == unitLanded:
		return true, commit, nil
	case state == unitStopped:
		return false, "", nil
	}
	if refusal == nil {
		log, reason, call, detail := l.b.log().Info, mergeCallNotSent, callNotSent, ""
		if notSent != nil {
			detail = notSent.Reason
		} else {
			log, reason, call, detail = l.b.log().Warn, mergeCallNotApplied, callNotApplied, notApplied.Reason
		}
		log("dispatch: merge bot: "+reason+"; the unit is called again after its wait",
			"repo", l.s.Repo, "staging", l.s.ID, "number", unit[len(unit)-1].Number, "reason", detail)
		return false, "", l.revoke(ctx, id, reason, call, nil)
	}
	if recordErr := l.store.RefuseMerge(ctx, id, RefusedByGitHub, refusal.Reason); recordErr != nil {
		return false, "", recordErr
	}
	if revokeErr := l.revokeAfter(ctx, id, "GitHub refused the merge: "+refusal.Reason, nil); revokeErr != nil {
		return false, "", revokeErr
	}
	if merges, readErr = l.store.Merges(ctx, l.s.Repo, l.s.ID); readErr != nil {
		return false, "", readErr
	}
	if err := l.leaveRefused(ctx, slices.DeleteFunc(merges, func(a MergeAction) bool { return a.ID != id })); err != nil {
		return false, "", err
	}
	if state == unitPartial {
		return false, "", l.fail(ctx, fmt.Sprintf("the stack of #%d merged only in part, up to %s; its other layers go back for another test", unit[len(unit)-1].Number, commit))
	}
	return false, "", errMemberLeft
}

func (l *landing) revokeAfter(ctx context.Context, id int64, reason string, cause error) error {
	return l.revoke(ctx, id, reason, "", cause)
}

func (l *landing) revoke(ctx context.Context, id int64, reason, call string, cause error) error {
	ctx, cancel := unitContext(ctx)
	defer cancel()
	merges, err := l.store.Merges(ctx, l.s.Repo, l.s.ID)
	if err != nil {
		return errors.Join(cause, err)
	}
	i := slices.IndexFunc(merges, func(a MergeAction) bool { return a.ID == id })
	if i < 0 {
		return errors.Join(cause, fmt.Errorf("merge %d is not in the landing's journal", id))
	}
	a := merges[i]
	if a.settled() {
		return cause
	}
	if a.FailurePlan.Reason != "" {
		_, err := l.b.postPlannedFailure(ctx, l.store, l.reads, l.writes, l.s.Repo, a, sentByThisPass)
		return errors.Join(cause, err)
	}
	layers, unmerged, err := layerMerges(ctx, l.store, l.reads, l.s.Repo, a)
	if err != nil {
		return errors.Join(cause, err)
	}
	if len(unmerged) > 0 {
		if _, err := l.b.failUnmerged(ctx, l.store, l.reads, l.writes, l.s.Repo, a.ID, layers, reason, call, sentByThisPass); err != nil {
			return errors.Join(cause, err)
		}
	}
	return cause
}

const landUnitBudget = 30 * time.Second

func unitContext(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), landUnitBudget)
}

func (l *landing) endWithNoMerge(ctx context.Context, merges []MergeAction) error {
	const reason = "every pull request of the group left the landing, and none merged"
	if slices.ContainsFunc(merges, func(a MergeAction) bool { return a.refusedByGitHub() }) {
		if err := l.store.PauseLanding(ctx, l.s.Repo, l.s.ID, reason); err != nil {
			return err
		}
	}
	_, err := l.store.DiscardStaging(ctx, l.s.Repo, l.s.ID, reason)
	return err
}

func (l *landing) finish(ctx context.Context, lastMerge string) error {
	commit, err := l.reads.Commit(ctx, l.s.Repo, lastMerge)
	if err != nil {
		return err
	}
	if len(commit.Parents) != 1 || commit.Parents[0] == "" {
		return l.fail(ctx, fmt.Sprintf("the final merged commit %s is not a squash", lastMerge))
	}
	if commit.Tree != l.s.Tree {
		l.b.log().Info("dispatch: merge bot: main's tree after the group's last merge is not the tested tree",
			"repo", l.s.Repo, "staging", l.s.ID, "commit", lastMerge, "tree", commit.Tree, "tested_tree", l.s.Tree)
	}
	finished, err := l.store.FinishLanding(ctx, l.s.Repo, l.s.ID)
	if err == nil && !finished && l.s.Tester == TesterBuild {
		return l.fail(ctx, fmt.Sprintf("the staging of %s could not be closed after its confirmed merge", lastMerge))
	}
	return err
}

func (l *landing) end(ctx context.Context, reason string) error {
	if l.s.Tester != TesterBuild || l.s.StartedMode != ModeLand || l.s.EndedMode != ModeLand {
		if finished, err := l.store.FinishLanding(ctx, l.s.Repo, l.s.ID); err != nil || finished {
			return err
		}
	}
	_, err := l.store.DiscardStaging(ctx, l.s.Repo, l.s.ID, reason)
	return err
}

func (l *landing) fail(ctx context.Context, reason string) error {
	if err := l.store.FailLanding(ctx, l.s.Repo, l.s.ID, reason); err != nil {
		return err
	}
	l.b.log().Warn("dispatch: merge bot: landing failed; it merges nothing more", "repo", l.s.Repo, "staging", l.s.ID, "reason", reason)
	found, err := l.settle(ctx)
	if err != nil {
		return err
	}
	return l.rollback(ctx, found.waiting, reason)
}

func (l *landing) leave(ctx context.Context, member Member, head, reason, test string, named []int) error {
	_, run := stagingPushPosition(l.s.Pushes)
	left := stagingLeft(l.s, member, reason, run, test, named)
	left.IssueKey = l.b.evaluatedDepartureIssue(l.s.Repo, member, head)
	return l.store.RecordLandingDepartures(ctx, l.withLayersAbove([]StagingLeft{left}, run))
}

func (l *landing) withLayersAbove(left []StagingLeft, run int64) []StagingLeft {
	given := len(left)
	left = withLayersAbove(l.s, left, run)
	for i := given; i < len(left); i++ {
		if m, found := memberNumber(l.s.Members, left[i].Number); found {
			left[i].IssueKey = l.b.evaluatedDepartureIssue(l.s.Repo, m, m.Head)
		}
	}
	return left
}

func (l *landing) leaveNotReady(ctx context.Context, member Member, head, reason string, named []int) error {
	return l.leave(ctx, member, head, LeftNotReady, reason, named)
}

func (l *landing) rollback(ctx context.Context, waiting bool, reason string) error {
	if waiting {
		return nil
	}
	merges, err := l.store.Merges(ctx, l.s.Repo, l.s.ID)
	if err != nil {
		return err
	}
	if _, err := l.b.settleMerges(ctx, l.store, l.reads, l.writes, l.s.Repo, merges, false); err != nil {
		return err
	}
	attempted := make(map[int]bool, len(l.s.Members))
	for _, a := range merges {
		for _, layer := range a.Layers {
			attempted[layer.Number] = true
		}
	}
	for _, m := range l.s.Members {
		if attempted[m.Number] {
			continue
		}
		externalID := "merge-bot-staging-" + l.s.ID.String() + "-" + strconv.Itoa(m.Number)
		if _, err := l.writes.PostCheck(githubrate.WithCaller(ctx, GitHubCaller), l.s.Repo, notMergedPost(m.Head, externalID, reason), nil); err != nil {
			return err
		}
	}
	_, err = l.store.DiscardStaging(ctx, l.s.Repo, l.s.ID, reason)
	return err
}

func (l *landing) stop(ctx context.Context, reason string) error {
	if err := l.store.FailLanding(ctx, l.s.Repo, l.s.ID, reason); err != nil {
		return err
	}
	_, err := l.store.DiscardStaging(ctx, l.s.Repo, l.s.ID, reason)
	return err
}

func leaseLeft(ctx context.Context, d time.Duration) bool {
	if ctx.Err() != nil {
		return false
	}
	deadline, ok := ctx.Deadline()
	return !ok || time.Until(deadline) >= d
}
