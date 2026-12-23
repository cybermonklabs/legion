package mergebot

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/checknames"
	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

// landSurfaces is the landing's records, reads and writes, or an error where the bot was built
// without one of them.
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

// landing is one step of the landing of s, a passed staging in flight, under the window lease.
type landing struct {
	b      *Bot
	store  LandStore
	reads  LandReads
	writes LandWrites
	s      Staging
	// merged holds each stack merge request this step read merged: the merge of its unit is the
	// bot's own call's, not one it found done.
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

// step lands the staging's units on the default branch one at a time, in the staging's order and
// a stack's layers bottom first, with no merge queue. Before each unit it reads main where the
// unit before left it (the staging's base for the first): GitHub takes a merge-bot success posted
// before main moved (merge-queue-spike, arm d), so the bot posts merge-bot success on the unit's
// heads only after that read, right before it merges them, pinned to their tested heads. A plain
// pull request merges through the merge API, squashed; a GitHub stack through one asynchronous
// merge of its top layer, squashed, which lands one commit per layer in stack order
// (merge-queue-spike, arm f1b). After the last merge, main's tree must be the tested tree. Any
// stop leaves merge-bot failure on each head it posted success on and did not merge. Nothing merges
// before this start's sweep (sweepUnmergedChecks) is done.
//
// Print and off leave the landing as it is; stage ends it and posts no check. Drain merges nothing
// more: it waits for a stack merge GitHub is running, and ends the landing.
func (l *landing) step(ctx context.Context) error {
	mode := l.b.Modes.Of(l.s.Repo)
	if mode == ModeStage {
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
	mainAt := l.s.BaseSHA
	for i, unit := range StagingUnits(l.s.Members) {
		done, commit, err := l.landed(ctx, merges, unit, mainAt)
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
		rest := l.s.Members[slices.IndexFunc(l.s.Members, func(m Member) bool { return m.Number == unit[0].Number }):]
		landedNow, commit, err := l.mergeUnit(ctx, seen, unit, rest, mainAt, i == 0)
		if err != nil || !landedNow {
			return err
		}
		mainAt = commit
	}
	return l.finish(ctx, mainAt, seen.snapshot.DefaultBranch)
}

const drainReason = "drain: the merge bot merges nothing new"

type unitState int

const (
	unitOpen unitState = iota
	unitLanded
	unitStopped
	unitPartial
)

// landed is whether unit already merged, as the bot's own merge: each layer merged at its tested
// head, in stack order, each squash commit on the one before it and the first on mergeParent: the
// commit the bot read before its post (MergeAction.Main), or mainAt where no row journals the unit.
// It answers the top layer's commit, from which the landing goes on: the next read of main must be
// that commit (mergeUnit, finish). A merge whose answer the bot lost is such a merge, and so is one
// GitHub's auto-merge made on the bot's post. The journal confirms the unit's row, on that same
// first parent, with each layer's commit. If only the lowest layers merged that way (unitPartial),
// they keep their successes and landed returns the last of their commits. The caller stops the
// group, and the layers above go back for another test. A merge outside the landing ends the
// group (unitStopped).
func (l *landing) landed(ctx context.Context, merges []MergeAction, unit []Member, mainAt string) (unitState, string, error) {
	if i := slices.IndexFunc(merges, func(a MergeAction) bool { return a.of(unit) && !a.ConfirmedAt.IsZero() }); i >= 0 {
		return unitLanded, merges[i].top().Commit, nil
	}
	pulls, layers := make([]PullRequestState, len(unit)), make([]MergeLayer, len(unit))
	merged := 0
	for i, m := range unit {
		pull, err := l.reads.PullRequest(ctx, l.s.Repo, m.Number)
		if err != nil {
			return unitOpen, "", err
		}
		pulls[i] = pull
		layers[i] = MergeLayer{Number: m.Number, Head: m.Head, Commit: pull.MergeCommit, LandedAt: pull.MergedAt}
		if pull.Merged {
			merged++
		}
	}
	if merged == 0 {
		return unitOpen, "", nil
	}
	parent := mergeParent(merges, unit, mainAt)
	run, commits, reason, err := l.ownMerge(ctx, unit, pulls, layers, parent)
	if err != nil {
		return unitOpen, "", err
	}
	if reason != "" {
		for i, m := range unit {
			if pulls[i].Merged {
				return unitStopped, "", l.failFor(ctx, m, reason)
			}
		}
	}
	if run < len(unit) {
		return unitPartial, layers[run-1].Commit, nil
	}
	id, found, err := l.journalled(ctx, merges, unit, parent)
	if err != nil {
		return unitOpen, "", err
	}
	if err := l.store.ConfirmMerge(ctx, id, layers, found); err != nil {
		return unitOpen, "", err
	}
	l.b.noteMissingTrailers(l.s, layers, commits)
	return unitLanded, layers[len(layers)-1].Commit, nil
}

// noteMissingTrailers logs, at Info, each layer of a unit of staging s the bot counted as its own
// whose squash commit's message does not end with that layer's own trailer pair (landMessage): a
// pull request GitHub's auto-merge merged on the bot's post, before the bot's call sent its
// message; a stack's layer, since merge-async sends none; or any squash sent with no message. A
// merge whose answer the bot lost went out with its message and logs nothing. commits are the
// layers' squash commits as the bot read them (readChain), one for each layer. The landing (landed)
// calls it as it confirms a unit, and the settling of a journal through noteSettledTrailers.
func (b *Bot) noteMissingTrailers(s Staging, layers []MergeLayer, commits []Commit) {
	for i, layer := range layers {
		want := landMessage(s, Member{Number: layer.Number, Head: layer.Head})
		if want != "" && strings.HasSuffix(strings.TrimRight(commits[i].Message, "\n"), "\n"+want) {
			continue
		}
		b.log().Info("dispatch: merge bot: a pull request landed with no Train-Run or Train-Member trailer",
			"repo", s.Repo, "staging", s.ID, "number", layer.Number, "head", layer.Head, "commit", layer.Commit, "run", lastRun(s))
	}
}

// noteSettledTrailers is noteMissingTrailers for the unit of journal row a, which the settling of a
// journal (settleMerges) has just confirmed: found done, or a stack merge GitHub answered merged. It
// reads a's staging for the run the layers' trailers should name, after the confirmation, so no
// read holds a confirmation back. Where the read fails (Warn, with its error) or the store no
// longer holds the staging (Info), the run is unknown: the bot says so once for the row, naming its
// layers, and judges no layer's trailers.
func (b *Bot) noteSettledTrailers(ctx context.Context, repo string, a MergeAction, layers []MergeLayer, commits []Commit) {
	s, found, err := b.Stagings.Staging(ctx, repo, a.Staging)
	if err != nil || !found {
		numbers := make([]int, len(layers))
		for i, layer := range layers {
			numbers[i] = layer.Number
		}
		const unknown = "dispatch: merge bot: a settled merge is confirmed with its trailers unjudged, since its staging's run is unknown"
		if err != nil {
			b.log().Warn(unknown, "repo", repo, "staging", a.Staging, "layers", numbers, "error", err)
		} else {
			b.log().Info(unknown, "repo", repo, "staging", a.Staging, "layers", numbers)
		}
		return
	}
	s.Repo, s.ID = repo, a.Staging
	b.noteMissingTrailers(s, layers, commits)
}

// ownMerge counts the contiguous lower layers that merged at their tested heads, each as one
// squash commit on the previous commit, starting on parent (mergeParent), and answers those squash
// commits as it read them. A nonempty reason identifies a merge outside the landing: one at another
// head, above an unmerged layer, or on another parent.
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

// mergeParent is the commit the bot's merge of unit stands on: main as the bot read it before its
// post (MergeAction.Main), from the unit's latest journal row, or mainAt where none journals it.
// Before the group's first merge the bot may have read a commit other than the staging's base, one
// that holds the same tree (sameTree).
func mergeParent(merges []MergeAction, unit []Member, mainAt string) string {
	for i := len(merges) - 1; i >= 0; i-- {
		if a := merges[i]; a.of(unit) && a.Main != "" {
			return a.Main
		}
	}
	return mainAt
}

// readChain reads the squash commits of layers, bottom first, and answers them where each is one
// commit on the one before it, the first on parent, as the bot's merge of a unit makes them, else
// why one is not.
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

// squashOn reads commit, the squash commit of pull request number, and answers it with why it is
// not one commit on parent, as the bot's merge makes it, or "" where it is.
func squashOn(ctx context.Context, reads LandReads, repo, parent string, number int, commit string) (Commit, string, error) {
	read, err := reads.Commit(ctx, repo, commit)
	if err != nil {
		return Commit{}, "", err
	}
	if len(read.Parents) != 1 || read.Parents[0] != parent {
		return read, fmt.Sprintf("#%d's merge %s is not one commit on %s", number, commit, parent), nil
	}
	return read, "", nil
}

// journalled returns the unit's open row, including a refused row whose failure has not posted.
// If none is open it writes one on parent, the commit its merge stands on (mergeParent).
// Only a stack merge request the bot read as merged in this step counts as its own answer;
// otherwise the bot found the merge done.
func (l *landing) journalled(ctx context.Context, merges []MergeAction, unit []Member, parent string) (int64, bool, error) {
	if i := slices.IndexFunc(merges, func(a MergeAction) bool { return a.of(unit) && !a.settled() }); i >= 0 {
		a := merges[i]
		return a.ID, a.Request == "" || !l.merged[a.Request], nil
	}
	id, err := l.store.IntendMerge(ctx, l.s.Repo, l.s.ID, unit, parent)
	return id, true, err
}

// mergeUnit merges unit, none of whose pull requests merged, on main at mainAt. rest is every
// member not merged yet, unit first: each must still be ready, so no merge lands a part of the
// tested group whose rest cannot follow. Main must be mainAt, the commit the landing's last merge
// made; before the group's first merge (first), main may instead be any commit that holds the tree
// the staging was built on. The unit's journal row is written before any post, and records the
// success once it went out on every head. It answers whether the unit landed in this step, and
// main's commit after it. A stack merge GitHub has not run yet lands at a later step. With less
// than landUnitBudget of the window lease left it starts no unit, and a unit it starts runs on its
// own context (unitContext), with its merge's credential minted before its journal row and its
// posts (PrepareMerge).
func (l *landing) mergeUnit(ctx context.Context, seen evaluated, unit, rest []Member, mainAt string, first bool) (bool, string, error) {
	// The change lists are read first, so the reads of main and of the members below are the last
	// reads before the post and the merge. A unit whose change list cannot be read writes nothing
	// and waits for a later step: no merge takes a profile its read did not decide.
	workflows, err := l.b.membersChangeWorkflows(ctx, l.s.Repo, unit)
	if err != nil {
		return false, "", err
	}
	prs := make(map[int]mergewindow.PullRequest, len(seen.snapshot.PullRequests))
	for _, pr := range seen.snapshot.PullRequests {
		prs[pr.Number] = pr
	}
	top := unit[len(unit)-1]
	stack := len(unit) > 1 || prs[top.Number].Stack != nil
	// A staging another mode started, or a group built before the setting changed, can hold a stack
	// whose route this repository has not proven.
	if stack && !l.b.Stacks[l.s.Repo] {
		return false, "", l.failFor(ctx, unit[0], fmt.Sprintf("%s: the stack route of %s is not proven", LeftOutStackNotProven, l.s.Repo))
	}
	for i, m := range unit {
		base := seen.snapshot.DefaultBranch
		if i > 0 {
			base = prs[unit[i-1].Number].HeadRef
		}
		pull, err := l.reads.PullRequest(ctx, l.s.Repo, m.Number)
		if err != nil {
			return false, "", err
		}
		if pull.Closed || pull.Merged || pull.Head != m.Head || (pull.Base != "" && pull.Base != base) {
			return false, "", l.failFor(ctx, m, "member head, state or base changed")
		}
	}
	// Facts can change while GitHub merges the unit before.
	input, err := l.b.Stagings.StagingWindowInput(ctx, l.s.Repo)
	if err != nil || input != seen.evaluation.InputFingerprint {
		return false, "", err
	}
	for _, m := range rest {
		if err := l.b.landingMemberReady(ctx, l.s, seen, m); err != nil {
			return false, "", l.failFor(ctx, m, err.Error())
		}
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
	if !leaseLeft(ctx, landUnitBudget) {
		return false, "", nil
	}
	ctx, cancel := unitContext(ctx)
	defer cancel()
	if ctx, err = l.writes.PrepareMerge(ctx, l.s.Repo, workflows); err != nil {
		return false, "", err
	}
	id, err := l.store.IntendMerge(ctx, l.s.Repo, l.s.ID, unit, mainAt)
	if err != nil {
		return false, "", err
	}
	for _, m := range unit {
		// A sweep's later read of this head must not take it as clear on what it read before.
		delete(l.b.sweep[l.s.Repo], m.Head)
		if _, err := l.writes.PostCheck(githubrate.WithCaller(ctx, GitHubCaller), l.s.Repo, mergeBotPost(id, m.Head, true, "")); err != nil {
			return false, "", l.revokeAfter(ctx, id, "a merge-bot post failed before the merge", err)
		}
	}
	if err := l.store.PostedSuccess(ctx, id); err != nil {
		return false, "", l.revokeAfter(ctx, id, "the merge bot stopped before the merge", err)
	}
	if stack {
		return l.mergeStack(ctx, unit, id, mainAt, workflows)
	}
	message := landMessage(l.s, top)
	if message == "" {
		l.b.log().Info("dispatch: merge bot: a squash merge is sent with no Train-Run or Train-Member trailer, since the staging's last push has no run",
			"repo", l.s.Repo, "staging", l.s.ID, "number", top.Number, "head", top.Head)
	}
	commit, err := l.writes.SquashMerge(githubrate.WithCaller(ctx, GitHubCaller), l.s.Repo, top.Number, top.Head, message, workflows)
	if err != nil {
		return l.mergeFailed(ctx, unit, id, mainAt, err)
	}
	// GitHub squashes onto main as it stands at the call, so a push after the bot's read puts the
	// bot's merge on a tree no staging tested. An unread parent leaves the row unconfirmed, for the
	// next step to judge (landed). The commit of the bot's direct squash merge call is committed
	// when the pull request merges (GitHub dates it at most a second before merged_at).
	squash, reason, err := squashOn(ctx, l.reads, l.s.Repo, mainAt, top.Number, commit)
	if err != nil {
		return false, "", err
	}
	if err := l.store.ConfirmMerge(ctx, id, []MergeLayer{{Number: top.Number, Head: top.Head, Commit: commit, LandedAt: squash.CommittedAt}}, false); err != nil {
		return false, "", err
	}
	if reason != "" {
		return false, "", l.fail(ctx, fmt.Sprintf("main moved under the merge of #%d: %s", top.Number, reason))
	}
	return true, commit, nil
}

// landMessage is the message of the squash commit that lands member m of s, below the title the
// repository's squash setting writes: `Train-Run: <run>`, the run of ci.yaml that tested the
// staging on its last push, whose result the staging ended on (lastRun), then `Train-Member:
// #<number> <head>`, the member at the head that run tested, with no newline after. That is the
// pair main-bypass-check.sh's part 14 reads and the trailers() helper of its test writes; part 14
// takes a squash that carries exactly one Train-Run trailer and one Train-Member trailer, so it
// names one run. With no run found for the last push it is empty, and the repository's setting
// writes the message; the bot logs that (mergeUnit). Under legion#12457, main-bypass-check.sh
// proves a bot landing from these trailers and the bot's single-parent staging chain, whose
// subjects name each staged head (mergewindow/conflicts' stage), against GitHub's merge record and
// the run; a bot landing with no trailers gets main CI, and the release check matches its tree
// exactly.
func landMessage(s Staging, m Member) string {
	run := lastRun(s)
	if run == 0 {
		return ""
	}
	return fmt.Sprintf("Train-Run: %d\nTrain-Member: #%d %s", run, m.Number, m.Head)
}

// lastRun is the run of s's last push, whose result the staging ended on, zero where there is no
// push or its run was not found.
func lastRun(s Staging) int64 {
	if len(s.Pushes) == 0 {
		return 0
	}
	return s.Pushes[len(s.Pushes)-1].Run
}

// sameTree is whether main at head may stand for the staging's base, mainAt, before the group's
// first merge: head holds the same tree. A later merge needs main at mainAt itself.
func (l *landing) sameTree(ctx context.Context, head, mainAt string, first bool) (bool, error) {
	if !first {
		return false, nil
	}
	now, err := l.reads.Commit(ctx, l.s.Repo, head)
	if err != nil {
		return false, err
	}
	base, err := l.reads.Commit(ctx, l.s.Repo, mainAt)
	if err != nil {
		return false, err
	}
	return now.Tree == base.Tree, nil
}

// mergeStack asks GitHub to merge the stack whose layers unit holds, journalled as row id, and
// reads the request once. The next step settles it (settle) and confirms the unit (landed).
// workflows chooses the merge's profile (membersChangeWorkflows). If there is no recorded
// request, continue only from a whole unit found done on the commit chain in its journal.
// Otherwise stop the group and clear successes on heads that did not merge.
//
// The layers land with no Train-Run or Train-Member trailer (landMessage): merge-async takes one
// commit_message for the whole request (GitHub's merge API reference, gh-stack
// docs/src/content/docs/reference/merge-api.md), while the layers land as one squash commit each,
// so one message cannot name each layer's member. For an operator, the bot logs at Info, before
// the call and whatever GitHub answers, that the layers are sent with no trailer, naming them and
// the run; each layer is logged as it is confirmed (noteMissingTrailers). Under legion#12457, a
// layer with no trailers gets main CI.
func (l *landing) mergeStack(ctx context.Context, unit []Member, id int64, mainAt string, workflows bool) (bool, string, error) {
	top := unit[len(unit)-1]
	layers := make([]int, len(unit))
	for i, m := range unit {
		layers[i] = m.Number
	}
	l.b.log().Info("dispatch: merge bot: a stack's layers are sent to merge-async with no Train-Run or Train-Member trailer, since merge-async takes one commit message for every layer",
		"repo", l.s.Repo, "staging", l.s.ID, "layers", layers, "run", lastRun(l.s))
	request, err := l.writes.MergeStack(githubrate.WithCaller(ctx, GitHubCaller), l.s.Repo, top.Number, top.Head, workflows)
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
		// The request or journal write may have timed out. Judging the unit and clearing
		// the checks need a fresh deadline.
		ctx, cancel := unitContext(ctx)
		defer cancel()
		if merges, readErr := l.store.Merges(ctx, l.s.Repo, l.s.ID); readErr == nil {
			state, commit, landErr := l.landed(ctx, merges, unit, mainAt)
			switch {
			case landErr == nil && state == unitLanded:
				return true, commit, nil
			case landErr == nil && state == unitStopped:
				return false, "", nil
			}
		}
		return false, "", l.fail(ctx, fmt.Sprintf("the stack merge of #%d has no recorded request: %v", top.Number, err))
	}
	found, err := l.settle(ctx)
	if err != nil || found.failed == "" {
		return false, "", err
	}
	return false, "", l.fail(ctx, found.failed)
}

// mergeFailed handles a merge of unit, journalled as row id, that GitHub refused, that never
// reached GitHub (a stack's call, MergeNotSent), or whose outcome is unknown. GitHub refuses the
// bot's merge of a pull request it merged already, as auto-merge does the moment merge-bot passes
// on the head: where the unit merged as the bot would have (landed), the merge is the bot's own.
// Where only a run of a stack's layers from the lowest merged so (unitPartial), those layers are
// the bot's and keep their successes, and the failed call stands for the layers above them (spec
// "A merge found done"). Otherwise, and for those layers above, merge-bot goes back to failure on
// each head that did not merge, and a refused call or one never sent ends the landing. A merge of
// unknown outcome that GitHub applied is the bot's own at the next step (landed).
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
	switch state, commit, landErr := l.landed(ctx, merges, unit, mainAt); {
	case landErr != nil:
		return false, "", landErr
	case state == unitLanded:
		return true, commit, nil
	case state == unitStopped:
		return false, "", nil
	}
	top := unit[len(unit)-1].Number
	if notSent != nil {
		// The check's failure is public on the pull request, and the call's error can name the
		// airlock proxy's or the broker's address, so the post says only what happened; the landing's
		// failure and the log keep the error.
		if revokeErr := l.revokeAfter(ctx, id, "the stack merge call did not reach GitHub", nil); revokeErr != nil {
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

// revokeAfter sets merge-bot back to failure on each head of journal row id whose pull request did
// not merge at it, saying reason, after cause stopped its merge, and answers cause, or the first
// error of the reset. A head whose pull request merged at it keeps its success: a merge whose
// answer was lost is the landing's to judge. It runs on its own context (unitContext): the cause
// may be the end of ctx.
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
	layers, unmerged, err := layerMerges(ctx, l.reads, l.s.Repo, merges[i])
	if err != nil {
		return errors.Join(cause, err)
	}
	if len(unmerged) > 0 {
		if err := failUnmerged(ctx, l.store, l.writes, l.s.Repo, merges[i], layers, unmerged, reason); err != nil {
			return errors.Join(cause, err)
		}
	}
	return cause
}

// landUnitBudget is what one unit's journal row, success posts, merge call and any reset may
// take. The window lease ends the step's context a minute after the step starts, wherever the step
// stands, so mergeUnit starts no unit with less of the lease left, and runs each unit it starts on
// a context of its own (unitContext): no end of the lease leaves a success the bot posted standing
// on a head it did not merge. The lease itself is held until the step returns.
const landUnitBudget = 30 * time.Second

// unitContext is ctx's values without its end, bounded by landUnitBudget.
func unitContext(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), landUnitBudget)
}

// settlement is what settling a journal found: whether a stack merge GitHub runs is still
// unanswered, GitHub's message for one that failed, and each request GitHub answered merged.
type settlement struct {
	waiting bool
	failed  string
	merged  map[string]bool
}

// settle settles the staging's journal rows that are not settled: it reads each stack merge request
// GitHub has not answered yet, refuses each row of a request that failed, and sets merge-bot back
// to failure on every head whose success no running merge holds, unless its pull request merged at
// that head (landed judges that merge). Such a success outlived a step that stopped between its
// post and its merge.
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

// settleMerges is settle over merges, rows of repo's journal. A head whose pull request merged at
// it keeps its success, as GitHub's auto-merge or another token may merge it once merge-bot passes.
// Where judge is false, no landing will judge a unit every layer of which merged: its row is
// confirmed with the merges' commits where they chain from the commit the bot read before its post
// (MergeAction.Main), as the bot's merge lands a unit, and otherwise records the merge as none of
// the bot's, refused and with its failure posted, and so never confirmed.
func (b *Bot) settleMerges(ctx context.Context, store LandStore, reads LandReads, writes LandWrites, repo string, merges []MergeAction, judge bool) (settlement, error) {
	found := settlement{merged: map[string]bool{}}
	requests := map[string]StackMerge{}
	for _, a := range merges {
		if a.settled() {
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
		layers, unmerged, err := layerMerges(ctx, reads, repo, a)
		if err != nil {
			return settlement{}, err
		}
		if len(unmerged) == 0 {
			if judge {
				continue
			}
			commits, reason, err := readChain(ctx, reads, repo, a.Main, layers)
			if err != nil {
				return settlement{}, err
			}
			if reason == "" {
				if err := store.ConfirmMerge(ctx, a.ID, layers, !found.merged[a.Request]); err != nil {
					return settlement{}, err
				}
				b.noteSettledTrailers(ctx, repo, a, layers, commits)
				continue
			}
			if err := store.RefuseMerge(ctx, a.ID, RefusedMergedOutside, "merged outside the landing: "+reason); err != nil {
				return settlement{}, err
			}
			if err := store.PostedFailure(ctx, a.ID, layers); err != nil {
				return settlement{}, err
			}
			continue
		}
		reason := "the merge bot stopped before the merge"
		if failed != "" {
			if err := store.RefuseMerge(ctx, a.ID, RefusedStackMergeFailed, failed); err != nil {
				return settlement{}, err
			}
			found.failed, reason = failed, failed
		}
		if err := failUnmerged(ctx, store, writes, repo, a, layers, unmerged, reason); err != nil {
			return settlement{}, err
		}
	}
	return found, nil
}

// layerMerges reads the pull request of each layer of journal row a: layers holds each layer
// with its squash commit and when it merged (GitHub's merged_at) where it merged at its tested
// head, and neither where it did not, and unmerged each layer that did not.
func layerMerges(ctx context.Context, reads LandReads, repo string, a MergeAction) ([]MergeLayer, []MergeLayer, error) {
	layers := make([]MergeLayer, len(a.Layers))
	var unmerged []MergeLayer
	for i, layer := range a.Layers {
		pull, err := reads.PullRequest(ctx, repo, layer.Number)
		if err != nil {
			return nil, nil, err
		}
		layers[i] = MergeLayer{Number: layer.Number, Head: layer.Head}
		if pull.Merged && pull.Head == layer.Head {
			layers[i].Commit, layers[i].LandedAt = pull.MergeCommit, pull.MergedAt
			continue
		}
		unmerged = append(unmerged, layer)
	}
	return layers, unmerged, nil
}

// failUnmerged posts merge-bot failure on each head of unmerged, the layers of journal row a that
// did not merge, and then records the failure posted, with layers, each layer with its squash
// commit and when it merged, neither where it did not. Any holder of a write token of the bot's
// App could merge a head that keeps a success the bot did not merge.
func failUnmerged(ctx context.Context, store LandStore, writes LandWrites, repo string, a MergeAction, layers, unmerged []MergeLayer, reason string) error {
	for _, layer := range unmerged {
		if _, err := writes.PostCheck(githubrate.WithCaller(ctx, GitHubCaller), repo, mergeBotPost(a.ID, layer.Head, false, reason)); err != nil {
			return err
		}
	}
	return store.PostedFailure(ctx, a.ID, layers)
}

// mergeBotPost is the merge-bot check run the landing posts on head for journal row id: success
// right before its merge, failure, saying reason, where it did not merge.
func mergeBotPost(id int64, head string, success bool, reason string) githubapp.CheckRunPost {
	externalID := "merge-bot-merge-" + strconv.FormatInt(id, 10)
	if !success {
		return notMergedPost(head, externalID, reason)
	}
	title := "tested in its group; the merge bot merges it now"
	return githubapp.CheckRunPost{Name: checknames.MergeBotCheck, HeadSHA: head, ExternalID: externalID, Conclusion: "success", Title: title, Summary: title}
}

// notMergedPost is merge-bot failure on head, which says why its pull request did not merge and
// what it waits for.
func notMergedPost(head, externalID, reason string) githubapp.CheckRunPost {
	title := "not merged: " + strings.TrimSuffix(reason, ".")
	return githubapp.CheckRunPost{Name: checknames.MergeBotCheck, HeadSHA: head, ExternalID: externalID, Conclusion: "failure", Title: title,
		Summary: title + ". The pull request waits to be tested again in a later group; the merge bot posts merge-bot success on its head only right before it merges it."}
}

// finish ends a landing whose every unit merged. Main must stand at mainAt, the commit of the
// group's last merge, whether the bot made it or found it made; its tree must be the tree the
// staging tested (merge-queue-spike, arm c); and the staging lands.
func (l *landing) finish(ctx context.Context, mainAt, branch string) error {
	head, err := l.reads.BranchHead(ctx, l.s.Repo, branch)
	if err != nil {
		return err
	}
	if head != mainAt {
		return l.fail(ctx, fmt.Sprintf("main moved past the group's last merge: it is at %s, not %s", head, mainAt))
	}
	commit, err := l.reads.Commit(ctx, l.s.Repo, head)
	if err != nil {
		return err
	}
	if commit.Tree != l.s.Tree {
		reason := fmt.Sprintf("main's tree after the last merge is %s, not the tested tree %s", commit.Tree, l.s.Tree)
		l.b.log().Error("dispatch: merge bot: main holds a tree no staging tested", "repo", l.s.Repo, "staging", l.s.ID, "commit", head, "reason", reason)
		return l.fail(ctx, reason)
	}
	_, err = l.store.FinishLanding(ctx, l.s.Repo, l.s.ID)
	return err
}

// end ends a landing that merges nothing more, after its journal settled: as landed where every
// member merged, else discarded with reason.
func (l *landing) end(ctx context.Context, reason string) error {
	if finished, err := l.store.FinishLanding(ctx, l.s.Repo, l.s.ID); err != nil || finished {
		return err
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

func (l *landing) failFor(ctx context.Context, member Member, reason string) error {
	_, run := stagingPushPosition(l.s.Pushes)
	left := stagingLeft(l.s, member, LeftNotReady, run, reason)
	if left.IssueKey == "" {
		left.IssueKey = l.b.issueKeyOf(l.s.Repo, member.Number)
	}
	if err := l.store.RecordLandingDeparture(ctx, left); err != nil {
		return err
	}
	return l.fail(ctx, reason)
}

// issueKeyOf is the issue the latest window read names for pull request number of repo, or none.
func (b *Bot) issueKeyOf(repo string, number int) string {
	seen, found := b.latest[repo]
	if !found {
		return ""
	}
	if i := slices.IndexFunc(seen.snapshot.PullRequests, func(p mergewindow.PullRequest) bool { return p.Number == number }); i >= 0 {
		return seen.snapshot.PullRequests[i].Rank.IssueKey
	}
	return ""
}

// rollback ends a failed landing once no stack merge of it runs: merge-bot goes back to failure
// on every head it posted success on that did not merge, and the staging is discarded.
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
	_, err = l.store.DiscardStaging(ctx, l.s.Repo, l.s.ID, reason)
	return err
}

// stop ends a landing in stage mode, where the bot posts no check of any conclusion: the staging
// is discarded, and the journal's successes wait for the next sweep in land or drain mode.
func (l *landing) stop(ctx context.Context, reason string) error {
	if err := l.store.FailLanding(ctx, l.s.Repo, l.s.ID, reason); err != nil {
		return err
	}
	_, err := l.store.DiscardStaging(ctx, l.s.Repo, l.s.ID, reason)
	return err
}

// sweepUnmergedChecks keeps merge-bot success off every head of repo that the bot did not merge
// (spec "No success stands"). Each staging step, in land or drain mode, under the window lease, it
// settles the journal rows of every staging but the one in flight, whose landing settles its own
// (settle): a landing that ended, or a process that stopped between a post and its merge, left them
// behind, and settling them posts failure on each of their heads that did not merge. Once per start
// of the process, before the bot's first merge of repo and after every stack merge of the journal
// resolved, it reads the merge-bot check of the bot's App at the current head of each open pull
// request, and posts failure on each success there that did not merge (sweepAtStart); until that
// sweep has reached every such head, the landing merges nothing (landing.step). In drain mode it
// then drains (drain).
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
			landing := slices.DeleteFunc(merges, func(a MergeAction) bool { return !own(a) })
			if done, err := b.sweepAtStart(ctx, reads, writes, repo, landing); err != nil || !done {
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

// sweepAtStart is the sweep once per start of the process, before the bot's first merge of repo:
// it waits while a stack merge of landing, the unsettled rows of the landing in flight, reads
// pending, then lists every open pull request with the merge-bot check at its current head, a page
// of them a query, takes the check of each but landing's own (sweepHeads), and records the start's
// sweep done once it has read each of them or posted failure there. A list it cannot read
// whole merges nothing. The journal's other rows with a success and no merge and no later failure
// were settled before it (sweepUnmergedChecks); a row that records the failure posted holds no
// success the bot posted later, since each later success has its own row.
func (b *Bot) sweepAtStart(ctx context.Context, reads LandReads, writes LandWrites, repo string, landing []MergeAction) (bool, error) {
	requests := map[string]bool{}
	var own []MergeLayer
	for _, a := range landing {
		own = append(own, a.Layers...)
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
	heads := slices.DeleteFunc(open, func(h HeadCheck) bool {
		return slices.ContainsFunc(own, func(l MergeLayer) bool { return l.Number == h.Number && l.Head == h.Head })
	})
	if done, err := b.sweepHeads(ctx, reads, writes, repo, heads, headFailed); err != nil || !done {
		return false, err
	}
	if b.swept == nil {
		b.swept = map[string]bool{}
	}
	b.swept[repo] = true
	return true, nil
}

// drain clears every success of the bot's that stands on a head that did not merge, and writes the
// journal's drained row, which the cutover's rollback waits for, only once a read of each head the
// journal names with no confirmed merge since its latest drained row (JournalHeads) shows none
// standing: after every stack merge resolved and every row settled. A head it posts failure on is
// read again at a later step. A journal whose latest row is drained needs nothing: the bot posted
// no success since.
func (b *Bot) drain(ctx context.Context, store LandStore, reads LandReads, writes LandWrites, repo string) error {
	if drained, err := store.Drained(ctx, repo); err != nil || drained {
		return err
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
	if done, err := b.sweepHeads(ctx, reads, writes, repo, heads, headClear); err != nil || !done {
		return err
	}
	return store.JournalDrained(ctx, repo)
}

// headSweep is what this process last learned of the merge-bot check of the bot's App at a head a
// sweep reached: a read found no success standing there whose pull request did not merge at it
// (headClear), or the sweep posted failure there (headFailed).
type headSweep int

const (
	headClear headSweep = iota + 1
	headFailed
)

// sweepReserve is the part of the window lease, which ends the pass's context a minute after it
// starts, that a sweep leaves unspent: a step with less left reads nothing more, and the next step
// goes on where it stopped.
const sweepReserve = 10 * time.Second

// leaseLeft is whether ctx, a pass under the window lease, has at least d left.
func leaseLeft(ctx context.Context, d time.Duration) bool {
	if ctx.Err() != nil {
		return false
	}
	deadline, ok := ctx.Deadline()
	return !ok || time.Until(deadline) >= d
}

// sweepHeads takes the merge-bot check of the bot's App at each of heads whose state this
// process's progress (Bot.sweep) does not hold as headClear or want, and posts failure on each
// success there whose pull request did not merge at that head. A head's check is the conclusion
// heads carries where it is Read, as the start sweep's list of open pull requests reads it a page
// at a time; any other head is read alone (MergeBotCheck). It keeps what it learns, so a step that
// stops, at a check run it cannot read or with less than sweepReserve of its lease left, loses none
// of it, and the next step reads only the heads left; a head that moved is a new head. done is
// whether every head of heads holds headClear or want: the start sweep takes a head it posted
// failure on (headFailed), and drain only a head a read shows clear. A check run it cannot read is
// no fact.
func (b *Bot) sweepHeads(ctx context.Context, reads LandReads, writes LandWrites, repo string, heads []HeadCheck, want headSweep) (bool, error) {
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
	for i, h := range left {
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
		post := notMergedPost(h.Head, "merge-bot-sweep-"+strconv.Itoa(h.Number), "no merge of the merge bot holds this success")
		if _, err := writes.PostCheck(githubrate.WithCaller(ctx, GitHubCaller), repo, post); err != nil {
			return false, err
		}
		progress[h.Head] = headFailed
	}
	return !slices.ContainsFunc(heads, func(h HeadCheck) bool { return progress[h.Head] != headClear && progress[h.Head] != want }), nil
}
