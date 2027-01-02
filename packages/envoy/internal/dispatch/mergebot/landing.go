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

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/checknames"
	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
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
}

func (b *Bot) landStaging(ctx context.Context, s Staging) (bool, error) {
	store, reads, writes, err := b.landSurfaces()
	if err != nil {
		return false, err
	}
	_, err = b.WindowLease(ctx, func(ctx context.Context) error {
		current, _, found, err := b.Stagings.InFlightStaging(ctx, s.Repo)
		if err != nil || !found || current.ID != s.ID {
			return err
		}
		return (&landing{b: b, store: store, reads: reads, writes: writes, s: current}).step(ctx)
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
		if err := l.operatorStop(ctx); err != nil {
			if errors.Is(err, errOperatorStop) {
				err = nil
			}
			return err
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

type unitState int

const (
	unitOpen unitState = iota
	unitLanded
	unitStopped
	unitPartial
)

func (l *landing) landed(ctx context.Context, merges []MergeAction, unit []Member, mainAt string) (unitState, string, []PullRequestState, error) {
	if a, confirmed := confirmedIn(merges, unit); confirmed {
		if parent := a.Layers[0].Parent; parent != "" && parent != a.Main {
			return unitStopped, "", nil, l.fail(ctx, fmt.Sprintf("main moved under the merge of #%d: squash parent is %s, not %s",
				a.top().Number, parent, a.Main))
		}
		return unitLanded, a.top().Commit, nil, nil
	}
	var journal MergeAction
	if i := slices.IndexFunc(merges, func(a MergeAction) bool { return a.of(unit) && !a.settled() }); i >= 0 {
		journal = merges[i]
		journal.Layers = slices.Clone(journal.Layers)
	}
	pulls, layers := make([]PullRequestState, len(unit)), make([]MergeLayer, len(unit))
	merged := 0
	for i, m := range unit {
		pull, err := l.reads.PullRequest(ctx, l.s.Repo, m.Number)
		if err != nil {
			return unitOpen, "", nil, err
		}
		if journal.ID != 0 {
			if err := recordLayerMerge(ctx, l.store, journal.ID, journal.Layers, &journal.Layers[i], pull); err != nil {
				return unitOpen, "", nil, err
			}
		}
		pulls[i] = pull
		layers[i] = MergeLayer{Number: m.Number, Head: m.Head, Commit: pull.MergeCommit, LandedAt: pull.MergedAt}
		if pull.Merged {
			merged++
		}
	}
	if merged == 0 {
		return unitOpen, "", pulls, nil
	}
	parent, action := mergeParent(merges, unit, mainAt)
	if action.RefusedKind == RefusedMergedOutside {
		return unitStopped, "", nil, l.fail(ctx, action.Refused)
	}
	run, commits, reason, err := l.ownMerge(ctx, unit, pulls, layers, parent)
	if err != nil {
		return unitOpen, "", nil, err
	}
	if reason != "" {
		named := make([]int, len(unit))
		for i, m := range unit {
			named[i] = m.Number
		}
		for i, m := range unit {
			if pulls[i].Merged {
				return unitStopped, "", nil, l.failFor(ctx, m, pulls[i].Head, reason, slices.DeleteFunc(named, func(number int) bool { return number == m.Number }))
			}
		}
	}
	directTrailers := action.requiresDirectTrailers(merges)
	reason, err = recoveredLandTrailers(ctx, l.s, action, layers, commits, directTrailers)
	if err != nil {
		return unitOpen, "", nil, err
	}
	if reason != "" {
		switch {
		case l.s.Verdict == StagingLands && action.ID == 0:
			if err := l.store.IntendRefusedMerge(ctx, l.s.Repo, l.s.ID, unit, parent, "unconfirmed merge: "+reason); err != nil {
				return unitOpen, "", nil, err
			}
		case directTrailers && !action.settled() && action.Refused == "":
			if err := l.store.RefuseMerge(ctx, action.ID, RefusedMergedOutside, "unconfirmed merge: "+reason); err != nil {
				return unitOpen, "", nil, err
			}
		}
		return unitStopped, "", nil, l.fail(ctx, reason)
	}
	if run < len(unit) {
		return unitPartial, layers[run-1].Commit, nil, nil
	}
	id, found, err := l.journalled(ctx, merges, unit, parent)
	if err != nil {
		return unitOpen, "", nil, err
	}
	bindLayerCommits(layers, commits)
	if err := l.store.ConfirmMerge(ctx, id, layers, found); err != nil {
		return unitOpen, "", nil, err
	}
	return unitLanded, layers[len(layers)-1].Commit, nil, nil
}

func (a MergeAction) directReply() string {
	if len(a.Layers) == 1 {
		return a.Layers[0].DirectReply
	}
	return ""
}

func (a MergeAction) directPending() bool {
	return len(a.Layers) == 1 && a.Layers[0].DirectPending
}

func (a MergeAction) requiresDirectTrailers(history []MergeAction) bool {
	if a.directReply() != "" || a.directPending() {
		return true
	}
	if len(a.Layers) != 1 {
		return false
	}
	layer := a.Layers[0]
	return slices.ContainsFunc(history, func(other MergeAction) bool {
		return other.Staging == a.Staging && other.ConfirmedAt.IsZero() && len(other.Layers) == 1 &&
			other.Layers[0].Number == layer.Number && other.Layers[0].Head == layer.Head &&
			(other.directReply() != "" || other.directPending())
	})
}

func recoveredLandTrailers(ctx context.Context, s Staging, action MergeAction, layers []MergeLayer, commits []Commit, directTrailers bool) (string, error) {
	reply := action.directReply()
	if reply != "" && layers[0].Commit != reply {
		return fmt.Sprintf("#%d's observed squash %s does not match the direct merge reply %s", layers[0].Number, layers[0].Commit, reply), nil
	}
	return invalidLandTrailers(ctx, s, layers, commits, action.ID != 0 && !directTrailers)
}

func confirmedIn(merges []MergeAction, unit []Member) (MergeAction, bool) {
	i := slices.IndexFunc(merges, func(a MergeAction) bool { return a.of(unit) && !a.ConfirmedAt.IsZero() })
	if i < 0 {
		return MergeAction{}, false
	}
	return merges[i], true
}

func invalidLandTrailers(ctx context.Context, s Staging, layers []MergeLayer, commits []Commit, allowMissing bool) (string, error) {
	run := landRun(s)
	members := make([]Member, len(layers))
	for i, layer := range layers {
		members[i] = Member{Number: layer.Number, Head: layer.Head}
	}
	for i, commit := range commits {
		layer := layers[i]
		ok, err := hasLandTrailers(ctx, commit.Message, run, allowMissing, members...)
		if err != nil {
			return "", fmt.Errorf("read Train trailers from #%d's squash %s: %w", layer.Number, layer.Commit, err)
		}
		if !ok {
			return fmt.Sprintf("#%d's squash %s has invalid Train-Run or Train-Member trailers for run %s", layer.Number, layer.Commit, run), nil
		}
	}
	return "", nil
}

func (l *landing) ownMerge(ctx context.Context, unit []Member, pulls []PullRequestState, layers []MergeLayer, parent string) (int, []Commit, string, error) {
	run := 0
	for run < len(unit) && pulls[run].Merged {
		run++
	}
	for i, m := range unit {
		if pulls[i].Merged && (i >= run || pulls[i].Head != m.Head || pulls[i].MergeCommit == "") {
			return 0, nil, fmt.Sprintf("#%d merged outside the landing, or at another head than %s", m.Number, m.Head), nil
		}
	}
	commits, reason, err := readChain(ctx, l.reads, l.s.Repo, parent, layers[:run])
	if err != nil || reason != "" {
		return 0, nil, reason, err
	}
	return run, commits, "", nil
}

func bindLayerCommits(layers []MergeLayer, commits []Commit) {
	for i, commit := range commits {
		bindLayerCommit(&layers[i], commit)
	}
}

func bindLayerCommit(layer *MergeLayer, commit Commit) {
	layer.Tree = commit.Tree
	if len(commit.Parents) == 1 {
		layer.Parent = commit.Parents[0]
	}
}

func mergeParent(merges []MergeAction, unit []Member, mainAt string) (string, MergeAction) {
	for i := len(merges) - 1; i >= 0; i-- {
		if a := merges[i]; a.of(unit) && a.Main != "" {
			return a.Main, a
		}
	}
	return mainAt, MergeAction{}
}

func readChain(ctx context.Context, reads LandReads, repo, parent string, layers []MergeLayer) ([]Commit, string, error) {
	commits := make([]Commit, 0, len(layers))
	for _, layer := range layers {
		read, reason, err := squashOn(ctx, reads, repo, parent, layer.Number, layer.Commit)
		if err != nil || reason != "" {
			return nil, reason, err
		}
		commits = append(commits, read)
		parent = layer.Commit
	}
	return commits, "", nil
}

func squashOn(ctx context.Context, reads LandReads, repo, parent string, number int, commit string) (Commit, string, error) {
	read, err := reads.Commit(ctx, repo, commit)
	if err != nil {
		return Commit{}, "", err
	}
	if len(read.Parents) != 1 || read.Parents[0] != parent {
		return read, fmt.Sprintf("#%d's merge %s is not one commit on %s", number, commit, parent), nil
	}
	if read.Tree == "" {
		return read, fmt.Sprintf("#%d's merge %s has no readable tree", number, commit), nil
	}
	return read, "", nil
}

func (l *landing) journalled(ctx context.Context, merges []MergeAction, unit []Member, parent string) (int64, bool, error) {
	if i := slices.IndexFunc(merges, func(a MergeAction) bool { return a.of(unit) && !a.settled() }); i >= 0 {
		a := merges[i]
		return a.ID, a.directReply() == "" && (a.Request == "" || !l.merged[a.Request]), nil
	}
	id, err := l.store.IntendMerge(ctx, l.s.Repo, l.s.ID, unit, parent)
	return id, true, err
}

func (l *landing) mergeUnit(ctx context.Context, seen evaluated, unit []Member, pulls []PullRequestState, workflows bool, rest []Member, mainAt string, first bool) (bool, string, error) {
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
		return false, "", l.failFor(ctx, unit[0], prs[unit[0].Number].Head, fmt.Sprintf("%s: the stack route of %s is not proven", LeftOutStackNotProven, l.s.Repo), []int{})
	}
	for i, m := range unit {
		base := seen.snapshot.DefaultBranch
		if i > 0 {
			base = prs[unit[i-1].Number].HeadRef
		}
		pull := pulls[i]
		if pull.Closed || pull.Merged || pull.Head != m.Head || (pull.Base != "" && pull.Base != base) {
			return false, "", l.failFor(ctx, m, pull.Head, "member head, state or base changed", []int{})
		}
		if i > 0 && (pull.BaseSHA == "" || pull.BaseSHA != unit[i-1].Head) {
			return false, "", nil
		}
	}
	if !first && mainAt != seen.snapshot.BaseSHA {
		head, err := l.reads.BranchHead(ctx, l.s.Repo, seen.snapshot.DefaultBranch)
		if err != nil {
			return false, "", err
		}
		if head != mainAt {
			return false, "", l.fail(ctx, fmt.Sprintf("main moved: it is at %s, not %s where the landing left it", head, mainAt))
		}
		return false, "", nil
	}
	bases := mergewindow.BaseHeads(seen.snapshot)
	guard, err := l.captureLandingGuard(ctx, &seen, rest, prs)
	if errors.Is(err, errLandingWaits) {
		return false, "", nil
	}
	if err != nil {
		return false, "", err
	}
	targets := make([]memberGroupTargets, 0, len(rest))
	var unready Member
	var unreadyNamed []int
	var readinessErr error
	for _, m := range rest {
		pr := prs[m.Number]
		checks, named, err := l.b.landingMemberReady(ctx, l.s, seen, m, pr, bases[pr.BaseRef])
		if errors.Is(err, errPeerReadPending) {
			readinessErr = errPeerReadPending
			continue
		}
		if errors.Is(err, errLandingWaits) {
			if readinessErr == nil {
				readinessErr = errLandingWaits
			}
			continue
		}
		if err != nil {
			unready, unreadyNamed, readinessErr = m, named, err
			break
		}
		targets = append(targets, memberGroupTargets{member: m, checks: checks})
	}
	if errors.Is(readinessErr, errPeerReadPending) {
		return false, "", nil
	}
	head, err := l.reads.BranchHead(ctx, l.s.Repo, seen.snapshot.DefaultBranch)
	if err != nil {
		return false, "", err
	}
	if head != mainAt {
		same, err := l.sameTree(ctx, head, mainAt, first)
		if err != nil {
			return false, "", err
		}
		if !same {
			return false, "", l.fail(ctx, fmt.Sprintf("main moved: it is at %s, not %s where the landing left it", head, mainAt))
		}
		mainAt = head
	}
	if head != seen.snapshot.BaseSHA {
		return false, "", nil
	}
	input, err := l.b.Stagings.StagingWindowInput(ctx, l.s.Repo)
	if err != nil || input != seen.evaluation.InputFingerprint {
		return false, "", err
	}
	if errors.Is(readinessErr, errLandingWaits) {
		return false, "", nil
	}
	if readinessErr != nil {
		return false, "", l.failFor(ctx, unready, prs[unready.Number].Head, readinessErr.Error(), unreadyNamed)
	}
	if l.s.Tester == TesterBuild {
		ok, err := l.bindGroupTargets(ctx, targets, first)
		if err != nil || !ok {
			return false, "", err
		}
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
		err := l.unlessStopped(ctx, func(ctx context.Context) error {
			_, err := l.writes.PostCheck(githubrate.WithCaller(ctx, GitHubCaller), l.s.Repo, mergeBotPost(id, m.Head, true, ""), guard)
			return err
		})
		if err != nil {
			reason, err := unsentReason(err, "a merge-bot post failed before the merge")
			return false, "", l.revokeAfter(ctx, id, reason, err)
		}
	}
	if err := l.store.PostedSuccess(ctx, id); err != nil {
		return false, "", l.revokeAfter(ctx, id, "the merge bot stopped before the merge", err)
	}
	send := githubrate.WithCaller(ctx, GitHubCaller)
	if stack {
		return l.mergeStack(ctx, send, unit, id, mainAt, workflows, guard)
	}
	message := landMessage(l.s, urgentRelease(prs[top.Number]), top)
	if landRun(l.s) == "" {
		l.b.log().Info("dispatch: merge bot: a squash merge is sent with no Train-Run or Train-Member trailer, since the staging's last push has no run",
			"repo", l.s.Repo, "staging", l.s.ID, "number", top.Number, "head", top.Head)
	}
	var pending, refused bool
	var clearErr error
	var commit string
	err = l.unlessStopped(send, func(send context.Context) error {
		if err := guard(send); err != nil {
			return err
		}
		if err := l.store.SetDirectMergePending(send, id, true); err != nil {
			return err
		}
		pending = true
		var err error
		commit, err = l.writes.SquashMerge(send, l.s.Repo, top.Number, top.Head, message, workflows)
		if refused = refusedBeforeSend(err); refused {
			clearErr = l.clearRefusedMark(send, id, "direct merge", l.store.SetDirectMergePending)
		}
		return err
	})
	if !pending || refused {
		reason, err := unsentReason(err, "the merge bot stopped before sending the direct squash")
		return false, "", l.revokeAfter(ctx, id, reason, errors.Join(err, clearErr))
	}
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
	trailerReason, err := invalidLandTrailers(ctx, l.s, layers, []Commit{squash}, false)
	if err != nil {
		return false, "", err
	}
	if trailerReason != "" {
		if err := l.store.RefuseMerge(ctx, id, RefusedMergedOutside, "unconfirmed merge: "+trailerReason); err != nil {
			return false, "", err
		}
		return false, "", l.fail(ctx, trailerReason)
	}
	bindLayerCommits(layers, []Commit{squash})
	if reason != "" {
		reason = fmt.Sprintf("main moved under the merge of #%d: %s", top.Number, reason)
		if err := l.store.ConfirmMergeAndStop(ctx, l.s.Repo, l.s.ID, id, layers, reason); err != nil {
			return false, "", err
		}
		return false, "", l.fail(ctx, reason)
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

func hasLandTrailers(ctx context.Context, message, run string, allowMissing bool, members ...Member) (bool, error) {
	out, err := conflicts.GitCommand{
		Env:    []string{"GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null", "LC_ALL=C"},
		Config: []string{"--git-dir=/dev/null"},
		Stdin:  []byte(message),
	}.Run(ctx, "interpret-trailers", "--parse", "--no-divider")
	if err != nil {
		return false, err
	}
	var train []string
	for line := range strings.SplitSeq(string(out), "\n") {
		key, value, _ := strings.Cut(line, ":")
		switch key := strings.ToLower(key); key {
		case "train-run":
			train = append(train, "Train-Run:"+value)
		case "train-member":
			train = append(train, "Train-Member:"+value)
		default:
			if strings.HasPrefix(key, "train-") {
				return false, nil
			}
		}
	}
	if len(train) == 0 {
		return allowMissing, nil
	}
	return strings.Join(train, "\n") == landTrailers(run, members), nil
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

func (l *landing) sameTree(ctx context.Context, head, mainAt string, first bool) (bool, error) {
	if !first {
		return false, nil
	}
	return commitsShareTree(ctx, l.reads, l.s.Repo, head, mainAt)
}

func commitsShareTree(ctx context.Context, reads LandReads, repo, a, b string) (bool, error) {
	x, err := reads.Commit(ctx, repo, a)
	if err != nil {
		return false, err
	}
	y, err := reads.Commit(ctx, repo, b)
	if err != nil {
		return false, err
	}
	return x.Tree == y.Tree, nil
}

func (l *landing) mergeStack(ctx, send context.Context, unit []Member, id int64, mainAt string, workflows bool, guard func(context.Context) error) (bool, string, error) {
	top := unit[len(unit)-1]
	message := landMessage(l.s, false, unit...)
	var marked, refused bool
	var clearErr error
	var request string
	err := l.unlessStopped(send, func(send context.Context) error {
		if err := guard(send); err != nil {
			return err
		}
		if err := l.store.MarkStackCall(send, id, true); err != nil {
			return err
		}
		marked = true
		var err error
		request, err = l.writes.MergeStack(send, l.s.Repo, top.Number, top.Head, message, workflows)
		if refused = refusedBeforeSend(err); refused {
			clearErr = l.clearRefusedMark(send, id, "stack merge", l.store.MarkStackCall)
		}
		return err
	})
	if !marked || refused {
		reason, err := unsentReason(err, "the merge bot could not journal its stack merge before the call")
		if refused && clearErr != nil {
			l.b.noteRefusedCall(id, reason)
		}
		return false, "", l.revokeAfter(ctx, id, reason, errors.Join(err, clearErr))
	}
	if err == nil {
		err = l.store.RecordStackMerge(ctx, id, request)
	} else {
		var refusal *MergeRefusal
		var notSent *MergeNotSent
		if errors.As(err, &refusal) || errors.As(err, &notSent) {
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
		}
		return false, "", l.fail(ctx, fmt.Sprintf("the stack merge of #%d has no recorded request: %v", top.Number, err))
	}
	found, err := l.settle(ctx)
	if err != nil || found.failed == "" {
		return false, "", err
	}
	return false, "", l.fail(ctx, found.failed)
}

func (l *landing) clearRefusedMark(send context.Context, id int64, kind string, mark func(context.Context, int64, bool) error) error {
	clearing, cancel := unitContext(send)
	defer cancel()
	err := mark(clearing, id, false)
	if err != nil {
		l.b.log().Warn("dispatch: merge bot: clear the mark of a "+kind+" that was refused before it was sent; the landing still takes back its successes",
			"repo", l.s.Repo, "staging", l.s.ID, "merge", id, "error", err)
	}
	return err
}

func (l *landing) mergeFailed(ctx context.Context, unit []Member, id int64, mainAt string, err error) (bool, string, error) {
	ctx, cancel := unitContext(ctx)
	defer cancel()
	var refusal *MergeRefusal
	var notSent *MergeNotSent
	if !errors.As(err, &refusal) && !errors.As(err, &notSent) {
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
	switch state, commit, _, landErr := l.landed(ctx, merges, unit, mainAt); {
	case landErr != nil:
		return false, "", landErr
	case state == unitLanded:
		return true, commit, nil
	case state == unitStopped:
		return false, "", nil
	}
	top := unit[len(unit)-1].Number
	if notSent != nil {
		if markErr := l.store.MarkStackCall(ctx, id, false); markErr != nil {
			return false, "", markErr
		}
		if revokeErr := l.revokeAfter(ctx, id, "the merge call did not reach GitHub", nil); revokeErr != nil {
			return false, "", revokeErr
		}
		return false, "", l.fail(ctx, fmt.Sprintf("the merge call of #%d did not reach GitHub: %s", top, notSent.Reason))
	}
	if recordErr := l.store.RefuseMerge(ctx, id, RefusedByGitHub, refusal.Reason); recordErr != nil {
		return false, "", recordErr
	}
	if revokeErr := l.revokeAfter(ctx, id, "GitHub refused the merge: "+refusal.Reason, nil); revokeErr != nil {
		return false, "", revokeErr
	}
	return false, "", l.fail(ctx, fmt.Sprintf("GitHub refused the merge of #%d: %s", top, refusal.Reason))
}

func (l *landing) revokeAfter(ctx context.Context, id int64, reason string, cause error) error {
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
		if _, err := l.b.failUnmerged(ctx, l.store, l.reads, l.writes, l.s.Repo, a.ID, layers, reason, sentByThisPass); err != nil {
			return errors.Join(cause, err)
		}
	}
	return cause
}

const landUnitBudget = 30 * time.Second

func unitContext(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), landUnitBudget)
}

type settlement struct {
	waiting bool
	doubt   bool
	failed  string
	merged  map[string]bool
}

func (l *landing) settle(ctx context.Context) (settlement, error) {
	merges, err := l.store.Merges(ctx, l.s.Repo, l.s.ID)
	if err != nil {
		return settlement{}, err
	}
	found, err := l.b.settleMerges(ctx, l.store, l.reads, l.writes, l.s.Repo, merges, true)
	if l.merged == nil {
		l.merged = map[string]bool{}
	}
	for request := range found.merged {
		l.merged[request] = true
	}
	return found, err
}

func (b *Bot) settleMerges(ctx context.Context, store LandStore, reads LandReads, writes LandWrites, repo string, merges []MergeAction, judge bool) (settlement, error) {
	found := settlement{merged: map[string]bool{}}
	requests := map[string]StackMerge{}
	var trailerErr error
	for _, a := range merges {
		if a.settled() {
			delete(b.refusedCalls, a.ID)
			if a.Action == MergeFailurePosted {
				found.failed = cmp.Or(found.failed, a.landingStop())
			}
			continue
		}
		if a.FailurePlan.Reason != "" {
			done, err := b.postPlannedFailure(ctx, store, reads, writes, repo, a, sentEarlier)
			if err != nil {
				return settlement{}, err
			}
			if !done {
				found.waiting = true
				continue
			}
			found.failed = cmp.Or(found.failed, a.landingStop())
			continue
		}
		failed := ""
		if a.Request != "" && a.Refused == "" {
			state, read := requests[a.Request]
			if !read {
				var err error
				if state, err = writes.StackMerge(githubrate.WithCaller(ctx, GitHubCaller), repo, a.top().Number, a.Request); err != nil {
					return settlement{}, err
				}
				requests[a.Request] = state
			}
			switch state.Status {
			case StackMergePending:
				found.waiting = true
				continue
			case StackMergeFailed:
				failed = fmt.Sprintf("GitHub failed the stack merge of #%d: %s", a.top().Number, state.Message)
			case StackMergeMerged:
				found.merged[a.Request] = true
			}
		}
		layers, unmerged, err := layerMerges(ctx, store, reads, repo, a)
		if err != nil {
			return settlement{}, err
		}
		unsent, refused := b.refusedCalls[a.ID]
		if refused && inDoubt(a) {
			if err := store.MarkStackCall(ctx, a.ID, false); err != nil {
				return settlement{}, err
			}
			a.StackCall = false
		}
		if inDoubt(a) && len(unmerged) > 0 {
			moved, err := topMoved(ctx, store, reads, repo, a)
			if err != nil {
				return settlement{}, err
			}
			if !moved {
				b.log().Info("dispatch: merge bot: GitHub may still run a stack merge whose request the merge bot did not record; the bot waits for the tested merges or evidence of a push after the merge attempt",
					"repo", repo, "merge", a.ID, "top", a.top().Number)
				found.doubt = true
				continue
			}
			if unmerged, err = refreshUnmergedLayers(ctx, store, reads, repo, a.ID, layers, unmerged); err != nil {
				return settlement{}, err
			}
			b.log().Info("dispatch: merge bot: a recorded push moved the top layer after the merge attempt; the bot reads the unresolved layers again before it clears a success",
				"repo", repo, "merge", a.ID, "top", a.top().Number, "unmerged", len(unmerged))
		}
		if len(unmerged) == 0 {
			if judge {
				continue
			}
			if a.RefusedKind == RefusedMergedOutside {
				for i := range layers {
					commit, err := reads.Commit(ctx, repo, layers[i].Commit)
					if err != nil {
						return settlement{}, err
					}
					bindLayerCommit(&layers[i], commit)
				}
				if err := store.PostedFailure(ctx, a.ID, layers); err != nil {
					return settlement{}, err
				}
				continue
			}
			commits, reason, err := readChain(ctx, reads, repo, a.Main, layers)
			if err != nil {
				return settlement{}, err
			}
			if reason == "" {
				staging, ok, err := b.Stagings.Staging(ctx, repo, a.Staging)
				if err != nil {
					return settlement{}, err
				}
				if !ok {
					reason = fmt.Sprintf("the staging %s for the merge's trailers is missing", a.Staging)
				} else {
					bindLayerCommits(layers, commits)
					directTrailers := a.requiresDirectTrailers(merges)
					if !directTrailers && len(layers) == 1 {
						history, err := store.Merges(ctx, repo, a.Staging)
						if err != nil {
							return settlement{}, err
						}
						directTrailers = a.requiresDirectTrailers(history)
					}
					reason, err = recoveredLandTrailers(ctx, staging, a, layers, commits, directTrailers)
					if err != nil {
						trailerErr = errors.Join(trailerErr, err)
						continue
					}
				}
			}
			if reason == "" {
				if err := store.ConfirmMerge(ctx, a.ID, layers, a.directReply() == "" && !found.merged[a.Request]); err != nil {
					return settlement{}, err
				}
				continue
			}
			if a.Refused == "" {
				if err := store.RefuseMerge(ctx, a.ID, RefusedMergedOutside, "unconfirmed merge: "+reason); err != nil {
					return settlement{}, err
				}
			}
			if err := store.PostedFailure(ctx, a.ID, layers); err != nil {
				return settlement{}, err
			}
			continue
		}
		reason := "the merge bot stopped before the merge"
		if refused {
			reason = unsent
		}
		if failed == "" {
			failed = a.landingStop()
		} else if err := store.RefuseMerge(ctx, a.ID, RefusedStackMergeFailed, failed); err != nil {
			return settlement{}, err
		}
		if failed != "" {
			found.failed, reason = failed, failed
		}
		done, err := b.failUnmerged(ctx, store, reads, writes, repo, a.ID, layers, reason, sentEarlier)
		if err != nil {
			return settlement{}, err
		}
		found.waiting = found.waiting || !done
	}
	return found, trailerErr
}

func heldInDoubt(merges []MergeAction, except uuid.UUID) map[int]int64 {
	held := map[int]int64{}
	for _, a := range merges {
		if a.Staging == except || !inDoubt(a) {
			continue
		}
		for _, layer := range a.Layers {
			held[layer.Number] = a.ID
		}
	}
	return held
}

func directCallMayStillLand(merges []MergeAction, unit []Member, now time.Time) (int64, time.Time, bool) {
	for _, a := range merges {
		if !a.directPending() || !a.ConfirmedAt.IsZero() || a.PostedAt.IsZero() {
			continue
		}
		layer := a.Layers[0]
		if !slices.ContainsFunc(unit, func(m Member) bool { return m.Number == layer.Number && m.Head == layer.Head }) {
			continue
		}
		if until := a.PostedAt.Add(landUnitBudget + mergewindow.GitHubWorks + mergewindow.GitHubClockSkew); now.Before(until) {
			return a.ID, until, true
		}
	}
	return 0, time.Time{}, false
}

func topMoved(ctx context.Context, store LandStore, reads LandReads, repo string, a MergeAction) (bool, error) {
	top := a.top()
	pull, err := reads.PullRequest(ctx, repo, top.Number)
	if err != nil {
		return false, err
	}
	if pull.Head == "" || pull.Head == top.Head || a.PostedAt.IsZero() {
		return false, nil
	}
	cutoff := a.PostedAt.Add(landUnitBudget + mergewindow.GitHubClockSkew)
	return store.TopHeadMovedAfter(ctx, repo, top.Number, pull.Head, cutoff)
}

func layerMerges(ctx context.Context, store LandStore, reads LandReads, repo string, a MergeAction) ([]MergeLayer, []*MergeLayer, error) {
	layers := slices.Clone(a.Layers)
	unmerged := make([]*MergeLayer, 0, len(layers))
	for i := range layers {
		if layers[i].Commit == "" {
			unmerged = append(unmerged, &layers[i])
		}
	}
	unmerged, err := refreshUnmergedLayers(ctx, store, reads, repo, a.ID, layers, unmerged)
	return layers, unmerged, err
}

func refreshUnmergedLayers(ctx context.Context, store LandStore, reads LandReads, repo string, id int64, layers []MergeLayer, pending []*MergeLayer) ([]*MergeLayer, error) {
	unmerged := pending[:0]
	for _, layer := range pending {
		pull, err := reads.PullRequest(ctx, repo, layer.Number)
		if err != nil {
			return nil, err
		}
		if err := recordLayerMerge(ctx, store, id, layers, layer, pull); err != nil {
			return nil, err
		}
		if !layer.ObservedMerged {
			unmerged = append(unmerged, layer)
		}
	}
	return unmerged, nil
}

func recordLayerMerge(ctx context.Context, store LandStore, id int64, layers []MergeLayer, layer *MergeLayer, pull PullRequestState) error {
	if !pull.Merged || pull.Head != layer.Head {
		return nil
	}
	before := *layer
	layer.ObservedMerged = true
	if layer.Commit == "" {
		layer.Commit = pull.MergeCommit
	}
	if layer.LandedAt.IsZero() && !pull.MergedAt.IsZero() {
		layer.LandedAt = pull.MergedAt.UTC()
	}
	if *layer == before {
		return nil
	}
	return store.RecordLayerMerges(ctx, id, layers)
}

type successSent int

const (
	sentByThisPass successSent = iota + 1
	sentEarlier
)

func (b *Bot) failUnmerged(ctx context.Context, store LandStore, reads LandReads, writes LandWrites, repo string, id int64, layers []MergeLayer, reason string, success successSent) (bool, error) {
	saved, err := store.PlanFailure(ctx, id, layers, reason)
	if err != nil {
		return false, err
	}
	return b.postPlannedFailure(ctx, store, reads, writes, repo, saved, success)
}

func (b *Bot) successMayArrive(ctx context.Context, reads LandReads, repo string, a MergeAction, head string) (bool, error) {
	settledAt := a.IntendedAt.Add(mergewindow.CheckCreateSettledAfter)
	if a.Action != MergeIntended || !b.now().Before(settledAt) {
		return false, nil
	}
	runID, err := reads.CheckRunForPost(ctx, repo, mergeBotPost(a.ID, head, true, ""))
	if err != nil || runID != 0 {
		return false, err
	}
	b.log().InfoContext(ctx, "dispatch: merge bot: waiting for a success that an earlier pass may have sent",
		"repo", repo, "merge", a.ID, "head", head, "retry_at", settledAt)
	return true, nil
}

func (b *Bot) postPlannedFailure(ctx context.Context, store LandStore, reads LandReads, writes LandWrites, repo string, a MergeAction, success successSent) (bool, error) {
	ctx = githubrate.WithCaller(ctx, GitHubCaller)
	for i := a.FailurePlan.Posted; i < len(a.FailurePlan.Heads); i++ {
		post := mergeBotPost(a.ID, a.FailurePlan.Heads[i], false, a.FailurePlan.Reason)
		var runID int64
		var err error
		if at := a.FailurePlan.AttemptedAt; i == a.FailurePlan.Posted && at != nil {
			runID, err = reads.CheckRunForPost(ctx, repo, post)
			if err != nil {
				return false, err
			}
			retryAt := at.Add(mergewindow.CheckCreateSettledAfter)
			if runID == 0 && b.now().Before(retryAt) {
				b.log().InfoContext(ctx, "dispatch: merge bot: waiting for the failure check to appear on GitHub",
					"repo", repo, "merge", a.ID, "head", post.HeadSHA, "retry_at", retryAt)
				return false, nil
			}
		} else if success == sentEarlier {
			if wait, err := b.successMayArrive(ctx, reads, repo, a, post.HeadSHA); err != nil || wait {
				return false, err
			}
		}
		if runID == 0 {
			merged, err := refreshPlannedHead(ctx, store, reads, repo, a, post.HeadSHA)
			if err != nil {
				return false, err
			}
			if merged {
				if err := store.SkipMergedFailurePost(ctx, a.ID, i); err != nil {
					return false, err
				}
				continue
			}
			at := b.now()
			if err := store.SetFailurePostAttempt(ctx, a.ID, i, &at); err != nil {
				return false, err
			}
			runID, err = writes.PostCheck(ctx, repo, post, nil)
			if err != nil {
				var unsent *CheckPostNotSent
				if errors.As(err, &unsent) {
					err = errors.Join(err, store.SetFailurePostAttempt(ctx, a.ID, i, nil))
				}
				return false, err
			}
		}
		if err := store.AcknowledgeFailurePost(ctx, a.ID, i, runID); err != nil {
			return false, err
		}
	}
	return true, store.PostedFailure(ctx, a.ID, a.Layers)
}

func refreshPlannedHead(ctx context.Context, store LandStore, reads LandReads, repo string, a MergeAction, head string) (bool, error) {
	for i := range a.Layers {
		layer := &a.Layers[i]
		if layer.Head != head {
			continue
		}
		if layer.ObservedMerged || layer.Commit != "" {
			return true, nil
		}
		pull, err := reads.PullRequest(ctx, repo, layer.Number)
		if err != nil {
			return false, err
		}
		if err := recordLayerMerge(ctx, store, a.ID, a.Layers, layer, pull); err != nil {
			return false, err
		}
		if layer.ObservedMerged {
			return true, nil
		}
	}
	return false, nil
}

func mergeBotPost(id int64, head string, success bool, reason string) githubapp.CheckRunPost {
	externalID := "merge-bot-merge-" + strconv.FormatInt(id, 10)
	if !success {
		return notMergedPost(head, externalID, reason)
	}
	title := "tested in its group; the merge bot merges it now"
	return githubapp.CheckRunPost{Name: checknames.MergeBotCheck, HeadSHA: head, ExternalID: externalID, Conclusion: "success", Title: title, Summary: title}
}

func notMergedPost(head, externalID, reason string) githubapp.CheckRunPost {
	title := "not merged: " + strings.TrimSuffix(reason, ".")
	return githubapp.CheckRunPost{Name: checknames.MergeBotCheck, HeadSHA: head, ExternalID: externalID, Conclusion: "failure", Title: title,
		Summary: title + ". The pull request waits to be tested again in a later group; the merge bot posts merge-bot success on its head only right before it merges it."}
}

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
	if err := l.store.FailLanding(ctx, l.s.Repo, l.s.ID, reason, lefts...); err != nil {
		return err
	}
	l.b.log().Warn("dispatch: merge bot: landing failed; it merges nothing more", "repo", l.s.Repo, "staging", l.s.ID, "reason", reason)
	found, err := l.settle(ctx)
	if err != nil {
		return err
	}
	return l.rollback(ctx, found.waiting, reason)
}

// failFor fails the landing because member was not ready at head. Its not-ready departure and the
// landing's failure are one write: after a stop between two writes, the next pass would find the
// departure and fail the landing, also where the member is ready again.
func (l *landing) failFor(ctx context.Context, member Member, head, reason string, named []int) error {
	_, run := stagingPushPosition(l.s.Pushes)
	left := stagingLeft(l.s, member, LeftNotReady, run, reason, named)
	left.IssueKey = l.b.evaluatedDepartureIssue(l.s.Repo, member, head)
	return l.fail(ctx, reason, left)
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

// recoverFinishedLanding finishes, in stage mode, a land-mode landing whose last merge already
// landed. Where members left the landing alone, main may hold another tree than the tested tree:
// the finish logs it, as the land-mode finish does.
func (l *landing) recoverFinishedLanding(ctx context.Context) (bool, error) {
	merges, err := l.store.Merges(ctx, l.s.Repo, l.s.ID)
	if err != nil {
		return false, err
	}
	members, err := l.landingMembers(ctx)
	if err != nil || len(members) == 0 {
		return false, err
	}
	departed := len(members) < len(l.s.Members)
	units := StagingUnits(members)
	mainAt, landed := l.s.BaseSHA, ""
	for i, unit := range units {
		if action, confirmed := confirmedIn(merges, unit); confirmed {
			mainAt, landed = action.top().Commit, action.top().Tree
			continue
		}
		if i != len(units)-1 {
			return false, nil
		}
		at := slices.IndexFunc(merges, func(a MergeAction) bool {
			return a.of(unit) && a.Action == MergeSuccessPosted && a.Refused == "" && a.Main == mainAt
		})
		if at < 0 {
			return false, nil
		}
		action := merges[at]
		layers, unmerged, err := layerMerges(ctx, l.store, l.reads, l.s.Repo, action)
		if err != nil || len(unmerged) != 0 {
			return false, err
		}
		commits, reason, err := readChain(ctx, l.reads, l.s.Repo, mainAt, layers)
		if err != nil || reason != "" || !departed && commits[len(commits)-1].Tree != l.s.Tree {
			return false, err
		}
		reason, err = recoveredLandTrailers(ctx, l.s, action, layers, commits, action.requiresDirectTrailers(merges))
		if err != nil {
			return false, err
		}
		if reason != "" {
			return true, l.fail(ctx, reason)
		}
		bindLayerCommits(layers, commits)
		if err := l.store.ConfirmMerge(ctx, action.ID, layers, action.directReply() == ""); err != nil {
			return false, err
		}
		mainAt, landed = layers[len(layers)-1].Commit, layers[len(layers)-1].Tree
	}
	finished, err := l.store.FinishLanding(ctx, l.s.Repo, l.s.ID)
	if err == nil && finished && departed && landed != l.s.Tree {
		l.b.log().Info("dispatch: merge bot: main holds a tree other than the tested tree; members left the landing alone",
			"repo", l.s.Repo, "staging", l.s.ID, "commit", mainAt, "tree", landed, "tested_tree", l.s.Tree)
	}
	return finished, err
}

func (l *landing) stop(ctx context.Context, reason string) error {
	if err := l.store.FailLanding(ctx, l.s.Repo, l.s.ID, reason); err != nil {
		return err
	}
	_, err := l.store.DiscardStaging(ctx, l.s.Repo, l.s.ID, reason)
	return err
}

func (b *Bot) sweepUnmergedChecks(ctx context.Context, repo string) {
	store, reads, writes, err := b.landSurfaces()
	if err != nil {
		return
	}
	if _, err := b.WindowLease(ctx, func(ctx context.Context) error {
		merges, err := store.UnsettledMerges(ctx, repo)
		if err != nil {
			return err
		}
		current, _, inFlight, err := b.Stagings.InFlightStaging(ctx, repo)
		if err != nil {
			return err
		}
		own := func(a MergeAction) bool { return inFlight && a.Staging == current.ID }
		found, err := b.settleMerges(ctx, store, reads, writes, repo, slices.DeleteFunc(slices.Clone(merges), own), false)
		if err != nil || found.waiting {
			return err
		}
		if !b.swept[repo] {
			landing := slices.DeleteFunc(merges, func(a MergeAction) bool { return !own(a) && !inDoubt(a) })
			if done, err := b.sweepAtStart(ctx, store, reads, writes, repo, landing); err != nil || !done {
				return err
			}
		}
		if b.Modes.Of(repo) == ModeDrain {
			return b.drain(ctx, store, reads, writes, repo)
		}
		return nil
	}); err != nil {
		b.log().Warn("dispatch: merge bot: reset merge-bot on unmerged heads", "repo", repo, "error", err)
	}
}

func (b *Bot) sweepAtStart(ctx context.Context, store LandStore, reads LandReads, writes LandWrites, repo string, landing []MergeAction) (bool, error) {
	requests := map[string]bool{}
	protectedHeads := map[string]bool{}
	for _, a := range landing {
		for _, layer := range a.Layers {
			protectedHeads[layer.Head] = true
		}
		if a.Request == "" || a.Refused != "" || requests[a.Request] {
			continue
		}
		requests[a.Request] = true
		state, err := writes.StackMerge(githubrate.WithCaller(ctx, GitHubCaller), repo, a.top().Number, a.Request)
		if err != nil || state.Status == StackMergePending {
			return false, err
		}
	}
	open, err := reads.OpenPullRequests(githubrate.WithCaller(ctx, GitHubCaller), repo)
	if err != nil {
		return false, err
	}
	heads := slices.DeleteFunc(open, func(h HeadCheck) bool { return protectedHeads[h.Head] })
	if done, err := b.sweepHeads(ctx, store, reads, writes, repo, heads, headFailed); err != nil || !done {
		return false, err
	}
	if b.swept == nil {
		b.swept = map[string]bool{}
	}
	b.swept[repo] = true
	return true, nil
}

func (b *Bot) drain(ctx context.Context, store LandStore, reads LandReads, writes LandWrites, repo string) error {
	id := b.Modes.DrainID(repo)
	if id != "" {
		if drained, err := store.Drained(ctx, repo, id); err != nil || drained {
			return err
		}
	}
	unsettled, err := store.UnsettledMerges(ctx, repo)
	if err != nil || len(unsettled) > 0 {
		return err
	}
	named, err := store.JournalHeads(ctx, repo)
	if err != nil {
		return err
	}
	var heads []HeadCheck
	for _, l := range named {
		if l.Commit == "" {
			heads = append(heads, HeadCheck{Number: l.Number, Head: l.Head})
		}
	}
	if done, err := b.sweepHeads(ctx, store, reads, writes, repo, heads, headClear); err != nil || !done {
		return err
	}
	if id == "" {
		return errors.New("the drain names no drain id, so it writes no drained row")
	}
	return store.JournalDrained(ctx, repo, id)
}

type headSweep int

const (
	headClear headSweep = iota + 1
	headFailed
)

const sweepReserve = 10 * time.Second

func leaseLeft(ctx context.Context, d time.Duration) bool {
	if ctx.Err() != nil {
		return false
	}
	deadline, ok := ctx.Deadline()
	return !ok || time.Until(deadline) >= d
}

func (b *Bot) sweepHeads(ctx context.Context, store LandStore, reads LandReads, writes LandWrites, repo string, heads []HeadCheck, want headSweep) (bool, error) {
	if b.sweep == nil {
		b.sweep = map[string]map[string]headSweep{}
	}
	progress := b.sweep[repo]
	if progress == nil {
		progress = map[string]headSweep{}
		b.sweep[repo] = progress
	}
	passed := func(conclusion string) bool { return cievidence.Conclusion(conclusion).Class() == cievidence.ClassPass }
	left := slices.DeleteFunc(slices.Clone(heads), func(h HeadCheck) bool { return progress[h.Head] == headClear || progress[h.Head] == want })
	if len(left) == 0 {
		return true, nil
	}
	candidates := make([]string, len(left))
	for i, h := range left {
		candidates[i] = h.Head
	}
	merged, err := store.MergedHeads(ctx, repo, candidates)
	if err != nil {
		return false, err
	}
	for _, head := range merged {
		progress[head] = headClear
	}
	for i, h := range left {
		if progress[h.Head] == headClear {
			continue
		}
		if h.Read && !passed(h.Check) {
			progress[h.Head] = headClear
			continue
		}
		if !leaseLeft(ctx, sweepReserve) {
			b.log().Info("dispatch: merge bot: the sweep goes on at the next step", "repo", repo, "heads", len(heads), "left", len(left)-i)
			return false, nil
		}
		if !h.Read {
			conclusion, err := reads.MergeBotCheck(githubrate.WithCaller(ctx, GitHubCaller), repo, h.Head)
			if err != nil {
				b.log().Warn("dispatch: merge bot: sweep cannot read merge-bot; it merges nothing until it can", "repo", repo, "pull_request", h.Number, "head", h.Head, "error", err)
				return false, nil
			}
			if !passed(conclusion) {
				progress[h.Head] = headClear
				continue
			}
		}
		pull, err := reads.PullRequest(ctx, repo, h.Number)
		if err != nil {
			return false, err
		}
		if pull.Merged && pull.Head == h.Head {
			progress[h.Head] = headClear
			continue
		}
		if err := store.LeaseStands(ctx); err != nil {
			return false, err
		}
		post := notMergedPost(h.Head, "merge-bot-sweep-"+strconv.Itoa(h.Number), "no merge of the merge bot holds this success")
		if _, err := writes.PostCheck(githubrate.WithCaller(ctx, GitHubCaller), repo, post, nil); err != nil {
			return false, err
		}
		progress[h.Head] = headFailed
	}
	return !slices.ContainsFunc(heads, func(h HeadCheck) bool { return progress[h.Head] != headClear && progress[h.Head] != want }), nil
}
