package mergebot

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"time"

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
	// now is the database's time at the step, against which a wait for a check is measured.
	now time.Time
}

func (b *Bot) landStaging(ctx context.Context, s Staging, now time.Time) (bool, error) {
	store, reads, writes, err := b.landSurfaces()
	if err != nil {
		return false, err
	}
	_, err = b.WindowLease(ctx, func(ctx context.Context) error {
		current, _, found, err := b.Stagings.InFlightStaging(ctx, s.Repo)
		if err != nil || !found || current.ID != s.ID {
			return err
		}
		return (&landing{b: b, store: store, reads: reads, writes: writes, s: current, now: now}).step(ctx)
	})
	return false, err
}

func (l *landing) step(ctx context.Context) error {
	mode := l.b.Modes.Of(l.s.Repo)
	if mode == ModeStage {
		if l.s.Tester == TesterBuild && l.s.StartedMode == ModeLand && l.s.EndedMode == ModeLand {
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
	if found.failed != "" {
		return l.fail(ctx, found.failed)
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
	merges, err := l.store.Merges(ctx, l.s.Repo, l.s.ID)
	if err != nil {
		return err
	}
	members, err := l.landingMembers(ctx)
	if err != nil {
		return err
	}
	if len(members) == 0 {
		return l.fail(ctx, "every member left the landing alone")
	}
	mainAt := l.s.BaseSHA
	proved := false
	units := StagingUnits(members)
	for i := 0; i < len(units); i++ {
		unit := units[i]
		var workflows bool
		var profileErr error
		if _, confirmed := confirmedIn(merges, unit); !confirmed && mode != ModeDrain {
			workflows, profileErr = l.b.membersChangeWorkflows(ctx, l.s.Repo, unit)
		}
		now := l.b.now()
		done, commit, pulls, err := l.landed(ctx, merges, unit, mainAt)
		if err != nil || done == unitStopped {
			return err
		}
		if done == unitLanded {
			mainAt = commit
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
		if id, until, waits := directCallMayStillLand(merges, unit, now); waits {
			l.b.log().InfoContext(ctx, "dispatch: merge bot: waiting until a merge call with no answer can no longer land",
				"repo", l.s.Repo, "staging", l.s.ID, "merge", id, "until", until)
			return nil
		}
		rest := members[slices.IndexFunc(members, func(m Member) bool { return m.Number == unit[0].Number }):]
		landedNow, commit, err := l.mergeUnit(ctx, seen, unit, pulls, workflows, rest, mainAt, i == 0)
		if errors.Is(err, errMembersLeft) {
			// The proof before the first merge recorded the departure of members whose issue
			// checks the run did not prove: the landing starts again with the others.
			stayed := len(members)
			if members, err = l.landingMembers(ctx); err != nil {
				return err
			}
			if len(members) >= stayed {
				// The store holds another departure of such a member, one that ends the landing
				// (failFor), so the landing fails as that departure meant.
				return l.fail(ctx, "members left the landing, but the store holds a departure that ends it")
			}
			units, i, mainAt = StagingUnits(members), -1, l.s.BaseSHA
			continue
		}
		if err != nil || !landedNow {
			return err
		}
		mainAt = commit
	}
	return l.finish(ctx, mainAt, seen.snapshot.DefaultBranch, len(members) < len(l.s.Members))
}

// landingMembers is the staging's members less each one that left its landing alone at the head
// that the staging holds (proveGroupTargets): the others merge from the same staging commit, and
// no group tests again (spec d-main-moves).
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

//carry:part landing_found.go

//carry:part landing_merge.go

//carry:part landing_found.go

//carry:part landing_merge.go

func (l *landing) sameTree(ctx context.Context, head, mainAt string, first bool) (bool, error) {
	if !first {
		return false, nil
	}
	return commitsShareTree(ctx, l.reads, l.s.Repo, head, mainAt)
}

//carry:part landing_merge.go

//carry:part landing_settle.go

// finish ends the landing after its last merge, at mainAt on branch. Main then holds the tested
// tree. Where members left the landing alone (departed), main may hold another tree, which no group
// tested: the full run on main tests it (spec d-main-moves).
func (l *landing) finish(ctx context.Context, mainAt, branch string, departed bool) error {
	head, err := l.reads.BranchHead(ctx, l.s.Repo, branch)
	if err != nil {
		return err
	}
	if head != mainAt {
		return l.fail(ctx, fmt.Sprintf("main moved past the group's last merge: it is at %s, not %s", head, mainAt))
	}
	commit, err := l.reads.Commit(ctx, l.s.Repo, mainAt)
	if err != nil {
		return err
	}
	if len(commit.Parents) != 1 || commit.Parents[0] == "" {
		return l.fail(ctx, fmt.Sprintf("the final merged commit %s is not a squash", mainAt))
	}
	switch {
	case commit.Tree == l.s.Tree:
	case departed:
		l.b.log().Info("dispatch: merge bot: main holds a tree other than the tested tree; members left the landing alone",
			"repo", l.s.Repo, "staging", l.s.ID, "commit", mainAt, "tree", commit.Tree, "tested_tree", l.s.Tree)
	default:
		reason := fmt.Sprintf("the merged commit's tree is %s, not the tested tree %s", commit.Tree, l.s.Tree)
		l.b.log().Error("dispatch: merge bot: the merged commit holds an untested tree", "repo", l.s.Repo, "staging", l.s.ID, "commit", mainAt, "reason", reason)
		return l.fail(ctx, reason)
	}
	finished, err := l.store.FinishLanding(ctx, l.s.Repo, l.s.ID)
	if err == nil && !finished && l.s.Tester == TesterBuild {
		return l.fail(ctx, fmt.Sprintf("the staging of %s could not be closed after its confirmed merge", mainAt))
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

// failFor fails the landing because member was not ready at head. Its not-ready departure and the
// landing's failure are one write: after a stop between two writes, the next pass would find the
// departure and fail the landing, also where the member is ready again.
func (l *landing) failFor(ctx context.Context, member Member, head, reason string, cause error, named []int) error {
	_, run := stagingPushPosition(l.s.Pushes)
	left := stagingLeft(l.s, member, LeftNotReady, run, reason, named)
	left.IssueKey = l.b.evaluatedDepartureIssue(l.s.Repo, member, head)
	return l.failFrom(ctx, reason, cause, left)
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
	// A member that left the landing alone got no success, and its departure comment tells why.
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

//carry:part landing_found.go

func (l *landing) stop(ctx context.Context, reason string) error {
	if err := l.store.FailLanding(ctx, l.s.Repo, l.s.ID, reason); err != nil {
		return err
	}
	_, err := l.store.DiscardStaging(ctx, l.s.Repo, l.s.ID, reason)
	return err
}

//carry:part landing_sweep.go

func leaseLeft(ctx context.Context, d time.Duration) bool {
	if ctx.Err() != nil {
		return false
	}
	deadline, ok := ctx.Deadline()
	return !ok || time.Until(deadline) >= d
}

//carry:part landing_sweep.go
