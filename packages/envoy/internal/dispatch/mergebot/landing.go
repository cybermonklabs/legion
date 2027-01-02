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
	now    time.Time
	merged map[string]bool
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

// proveTested answers why the staging's test does not let its group merge, or "" when it does.
// The build tester's proof is its accepted result with complete reports. GitHub's verdict reads the
// bot's own run at the staging commit, so the GitHub tester's proof also holds the checks of the
// rules the bot judged with to spec R21 at the staging commit (passedAtStaging).
func (l *landing) proveTested(ctx context.Context, snapshot mergewindow.Snapshot) (string, error) {
	if l.s.Tester != TesterBuild {
		list := stagingCheckList(snapshot)
		runs, statuses, err := l.reads.ChecksAt(ctx, l.s.Repo, l.s.SHA, list)
		if err != nil {
			return "", err
		}
		failed, succeeded := passedAtStaging(snapshot, list, runs, statuses)
		switch {
		case failed != "":
			return fmt.Sprintf("the required check %s did not pass at the staging commit %s", failed, l.s.SHA), nil
		case !succeeded:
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

// passedAtStaging answers the first check of list that did not pass at a staging commit with runs
// and statuses, and whether a check of list ended with success there. A check passed when it ended
// success, neutral or skipped: where the rules take it from Apps (stagingApps), the newest run of
// each of those Apps; else each run and status of its name, of which there is one at least. A run
// still going, a pending status, and a failure or a cancel do not pass.
func passedAtStaging(s mergewindow.Snapshot, list []string, runs []mergewindow.CheckRun, statuses []mergewindow.CommitStatus) (string, bool) {
	succeeded := false
	for _, name := range list {
		var ended []cievidence.Conclusion
		if pins, _ := stagingApps(s, name); len(pins) > 0 {
			for _, app := range pins {
				at := slices.IndexFunc(runs, func(run mergewindow.CheckRun) bool { return run.Name == name && run.App == app })
				if at < 0 || runs[at].Running || runs[at].Failed {
					return name, succeeded
				}
				ended = append(ended, cievidence.Conclusion(runs[at].Conclusion))
			}
		} else {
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
			switch conclusion.Class() {
			case cievidence.ClassPass:
				succeeded = true
			case cievidence.ClassNoResult:
			default:
				return name, succeeded
			}
		}
	}
	return "", succeeded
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
	return l.failFrom(ctx, reason, cause, l.notReadyLeft(member, head, reason, named))
}

func (l *landing) notReadyLeft(member Member, head, reason string, named []int) StagingLeft {
	_, run := stagingPushPosition(l.s.Pushes)
	left := stagingLeft(l.s, member, LeftNotReady, run, reason, named)
	left.IssueKey = l.b.evaluatedDepartureIssue(l.s.Repo, member, head)
	return left
}

type landingRefusal struct {
	member Member
	named  []int
	err    error
}

// failForUnready fails the landing for the first member read not ready, and gives each member read
// not ready a departure of its own, all in the one write of failFor.
func (l *landing) failForUnready(ctx context.Context, prs map[int]mergewindow.PullRequest, unready []landingRefusal) error {
	lefts := make([]StagingLeft, len(unready))
	for i, u := range unready {
		fact, _ := unreadyFact(u.member, u.err)
		lefts[i] = l.notReadyLeft(u.member, prs[u.member.Number].Head, fact, u.named)
	}
	fact, cause := unreadyFact(unready[0].member, unready[0].err)
	return l.failFrom(ctx, fact, cause, lefts...)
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
