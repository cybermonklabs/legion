package mergebot

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"time"

	"github.com/sjawhar/envoy/checknames"
	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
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
	now    time.Time
	branch string
}

func (b *Bot) landStaging(ctx context.Context, s Staging) (bool, error) {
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
		if !errors.Is(err, errMembersLeft) {
			return err
		}
	}
	return nil
}

func memberLeft(err error) error {
	if err != nil {
		return err
	}
	return errMembersLeft
}

func (l *landing) mergeUnits(ctx context.Context, mode string, seen evaluated) error {
	merges, err := l.store.Merges(ctx, l.s.Repo, l.s.ID)
	if err != nil {
		return err
	}
	members, err := l.landingMembers(ctx)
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
		now := l.b.now()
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
		// A pull request whose direct merge GitHub refused, and that did not merge since, leaves
		// after the second refusal, also where the process stopped before it recorded that
		// departure. After the first it waits before the second call. Both come before the
		// rules and the proof that a new call needs.
		if refusals, last := directRefusals(merges, unit); len(unit) == 1 && refusals >= directRefusalLimit {
			return memberLeft(l.leaveNotReady(ctx, unit[0], unit[0].Head, refusedTwice(last), nil))
		} else if len(unit) == 1 && refusals > 0 && l.now.Before(refusalEnded(last).Add(landRetryWait)) {
			return nil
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
			reason, err := l.proveTested(ctx, seen.snapshot)
			if err != nil {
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
		if id, until, waits := directCallMayStillLand(merges, unit, now); waits {
			l.b.log().InfoContext(ctx, "dispatch: merge bot: waiting until a merge call with no answer can no longer land",
				"repo", l.s.Repo, "staging", l.s.ID, "merge", id, "until", until)
			return nil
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

// landingMembers is the staging's members less each one that left its landing alone at the head
// that the staging holds: the others merge from the same staging commit, and no group tests
// again (spec d-main-moves).
func (l *landing) landingMembers(ctx context.Context) ([]Member, error) {
	left, err := l.store.LandingDepartures(ctx, l.s.Repo, l.s.ID)
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(slices.Clone(l.s.Members), func(m Member) bool {
		head, gone := left[m.Number]
		return gone && head == m.Head
	}), nil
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

func (l *landing) proveTested(ctx context.Context, snapshot mergewindow.Snapshot) (string, error) {
	if l.s.Tester != TesterBuild {
		list := stagingCheckList(snapshot)
		runs, statuses, err := l.reads.ChecksAt(ctx, l.s.Repo, l.s.SHA, list)
		if err != nil {
			return "", err
		}
		lands := l.s.Verdict == StagingLands
		var attemptOne []RunJob
		if lands {
			_, run := stagingPushPosition(l.s.Pushes)
			if attemptOne, err = l.b.StagingGitHub.RunJobs(ctx, l.s.Repo, run); err != nil {
				return "", err
			}
		}
		failed, succeeded := passedAtStaging(snapshot, list, runs, statuses, lands, attemptOne)
		switch {
		case failed != "":
			return fmt.Sprintf("the required check %s did not pass at the staging commit %s", failed, l.s.SHA), nil
		case !succeeded && !lands:
			return fmt.Sprintf("no required check ended with success at the staging commit %s", l.s.SHA), nil
		}
		return "", nil
	}
	tester := l.b.BuildTester
	if tester == nil || tester.Journal == nil {
		return "", errBuildTesterMissing
	}
	push, _ := stagingPushPosition(l.s.Pushes)
	events, err := tester.Journal.BuildEvents(ctx, l.s.Repo, l.s.ID, push)
	if err != nil {
		return "", err
	}
	read, ok := replayResult(events)
	if !ok || !read.reportsRecorded || read.MissingTestOutput != "" ||
		l.s.Verdict == StagingPassed && read.State != BuildPassed ||
		l.s.Verdict == StagingLands && read.State != BuildFailed {
		return "the staging has no accepted build result with complete report evidence", nil
	}
	return "", nil
}

// stagingApps is the Apps that the rules take the check name from at a staging commit, none for any
// App, and whether the commit owes that check at all (spec R21): Dispatch posts its own checks on
// pull request heads alone, so none of them is asked for there.
func stagingApps(s mergewindow.Snapshot, name string) ([]int64, bool) {
	pins := s.Rules.CheckApps[name]
	var own int64
	switch {
	case name == checknames.DispatchVerificationCheck:
		return nil, false
	case name == checknames.MergeBotCheck:
		own = mergewindow.MergeBotApp
	default:
		return pins, true
	}
	pins = slices.DeleteFunc(slices.Clone(pins), func(app int64) bool { return app == own })
	return pins, len(pins) > 0
}

// stagingCheckList is the list of checks that must pass at a staging commit (spec R21): the checks
// that the rules require, the whole-CI gate first, less the window's checks and those Dispatch
// posts itself.
func stagingCheckList(s mergewindow.Snapshot) []string {
	list := make([]string, 0, len(s.RequiredChecks))
	for _, gate := range []string{CIOKCheck, CICheck} {
		if slices.Contains(s.RequiredChecks, gate) {
			list = append(list, gate)
		}
	}
	for _, name := range s.RequiredChecks {
		if name != checknames.MergeWindowCheck && name != checknames.MergeOrderCheck && !slices.Contains(list, name) {
			list = append(list, name)
		}
	}
	return slices.DeleteFunc(list, func(name string) bool {
		_, owed := stagingApps(s, name)
		return !owed
	})
}

func passedAtStaging(s mergewindow.Snapshot, list []string, runs []mergewindow.CheckRun, statuses []mergewindow.CommitStatus, gateFailed bool, attemptOne []RunJob) (string, bool) {
	succeeded := false
	for _, name := range list {
		gate := gateFailed && (name == CIOKCheck || name == CICheck)
		var ended []cievidence.Conclusion
		switch pins, _ := stagingApps(s, name); {
		case gate:
			for _, job := range attemptOne {
				if job.Name == name {
					if job.Status != "completed" {
						return name, succeeded
					}
					ended = append(ended, cievidence.Conclusion(job.Conclusion))
				}
			}
		case len(pins) > 0:
			for _, app := range pins {
				at := slices.IndexFunc(runs, func(run mergewindow.CheckRun) bool { return run.Name == name && run.App == app })
				if at < 0 || runs[at].Running || runs[at].Failed {
					return name, succeeded
				}
				ended = append(ended, cievidence.Conclusion(runs[at].Conclusion))
			}
		default:
			for _, run := range runs {
				if run.Name == name {
					if run.Running || run.Failed {
						return name, succeeded
					}
					ended = append(ended, cievidence.Conclusion(run.Conclusion))
				}
			}
			for _, status := range statuses {
				if status.Context == name {
					ended = append(ended, cievidence.Conclusion(status.State))
				}
			}
		}
		if len(ended) == 0 {
			return name, succeeded
		}
		for _, conclusion := range ended {
			switch class := conclusion.Class(); {
			case class == cievidence.ClassPass:
				succeeded = true
			case class == cievidence.ClassNoResult, gate && conclusion.IsExactFailure():
			default:
				return name, succeeded
			}
		}
	}
	return "", succeeded
}

const drainReason = "drain: the merge bot merges nothing new"

//carry:part landing_merge.go

func (l *landing) finish(ctx context.Context, lastMerge string) error {
	commit, err := l.reads.Commit(ctx, l.s.Repo, lastMerge)
	if err != nil {
		return err
	}
	if len(commit.Parents) != 1 || commit.Parents[0] == "" {
		return l.fail(ctx, fmt.Sprintf("the final merged commit %s is not a squash", lastMerge))
	}
	if commit.Tree != l.s.Tree {
		untested, err := l.untestedTree(ctx)
		if err != nil {
			return err
		}
		l.logTreeDifference(untested, "commit", lastMerge, "tree", commit.Tree)
	}
	finished, err := l.store.FinishLanding(ctx, l.s.Repo, l.s.ID)
	if err == nil && !finished && l.s.Tester == TesterBuild {
		return l.fail(ctx, fmt.Sprintf("the staging of %s could not be closed after its confirmed merge", lastMerge))
	}
	return err
}

func (l *landing) untestedTree(ctx context.Context) (bool, error) {
	left, err := l.store.LandingDepartures(ctx, l.s.Repo, l.s.ID)
	if err != nil || len(left) > 0 {
		return false, err
	}
	merges, err := l.store.Merges(ctx, l.s.Repo, l.s.ID)
	if err != nil {
		return false, err
	}
	at := l.s.BaseSHA
	for _, unit := range StagingUnits(l.s.Members) {
		action, confirmed := confirmedIn(merges, unit)
		if !confirmed {
			return false, nil
		}
		for _, layer := range action.Layers {
			if layer.Parent != at {
				return false, nil
			}
			at = layer.Commit
		}
	}
	return true, nil
}

func (l *landing) logTreeDifference(untested bool, attrs ...any) {
	attrs = append(append([]any{"repo", l.s.Repo, "staging", l.s.ID}, attrs...), "tested_tree", l.s.Tree)
	if untested {
		l.b.log().Error("dispatch: merge bot: main holds a tree that no group tested: main did not move under the group's merges and no member left", attrs...)
		return
	}
	l.b.log().Info("dispatch: merge bot: main's tree after the group's last merge is not the tested tree", attrs...)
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

// fail stops the landing for reason and records lefts, the departures that end it, in one durable
// write (LandStore.FailLanding), then settles what the landing posted.
func (l *landing) fail(ctx context.Context, reason string, lefts ...StagingLeft) error {
	return l.failFrom(ctx, reason, nil, lefts...)
}

func (l *landing) failFrom(ctx context.Context, reason string, cause error, lefts ...StagingLeft) error {
	if err := l.store.FailLanding(ctx, l.s.Repo, l.s.ID, reason, lefts...); err != nil {
		return err
	}
	attrs := []any{"repo", l.s.Repo, "staging", l.s.ID, "reason", reason}
	if cause != nil {
		attrs = append(attrs, "error", cause)
	}
	l.b.log().Warn("dispatch: merge bot: landing failed; it merges nothing more", attrs...)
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
	return l.store.RecordLandingDeparture(ctx, l.withLayersAbove([]StagingLeft{left}, run)...)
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
	// A member that left the landing got no success, and its departure comment tells why.
	members, err := l.landingMembers(ctx)
	if err != nil {
		return err
	}
	for _, m := range members {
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
