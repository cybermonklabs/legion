package mergebot

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

var errLandingWaits = errors.New("the landing waits for the next step")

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
	seen, judged := l.b.latest[l.s.Repo]
	if !judged || seen.evaluation.InputFingerprint == "" || seen.snapshot.DefaultBranch == "" {
		return nil
	}
	merges, err := l.store.Merges(ctx, l.s.Repo, l.s.ID)
	if err != nil {
		return err
	}
	mainAt, first := l.s.BaseSHA, true
	for i, unit := range StagingUnits(l.s.Members) {
		done, commit, err := l.landed(ctx, merges, unit, mainAt, seen.snapshot.DefaultBranch)
		if err != nil || done == unitStopped {
			return err
		}
		if done == unitLanded {
			mainAt, first = commit, false
			continue
		}
		if mode == ModeDrain {
			return l.end(ctx, drainReason)
		}
		rest := l.s.Members[slices.IndexFunc(l.s.Members, func(m Member) bool { return m.Number == unit[0].Number }):]
		landedNow, commit, err := l.mergeUnit(ctx, seen, unit, rest, mainAt, first && i == 0)
		if err != nil || !landedNow {
			return err
		}
		mainAt, first = commit, false
	}
	return l.finish(ctx, mainAt, seen.snapshot.DefaultBranch)
}

const drainReason = "drain: the merge bot merges nothing new"

type unitState int

const (
	unitOpen unitState = iota
	unitLanded
	unitStopped
)

// landed is whether unit already merged, as the bot's own merge: each layer merged at its tested
// head, in stack order, each squash commit on the one before it and the first on the commit the
// bot read before its post (MergeAction.Main), or on mainAt where it posted none. It answers the
// top layer's commit, from which the landing goes on: the next read of main must be that commit
// (mergeUnit, finish). A merge whose answer the bot lost is such a merge, and so is one GitHub's
// auto-merge made on the bot's post. The journal confirms each layer's merge. A unit whose layers
// did not merge that way ends the landing (unitStopped): another merge reached main.
func (l *landing) landed(ctx context.Context, merges []MergeAction, unit []Member, mainAt, branch string) (unitState, string, error) {
	confirmed := 0
	for _, m := range unit {
		if slices.ContainsFunc(merges, func(a MergeAction) bool { return a.Number == m.Number && a.Head == m.Head && !a.ConfirmedAt.IsZero() }) {
			confirmed++
		}
	}
	top := unit[len(unit)-1]
	if confirmed == len(unit) {
		i := slices.IndexFunc(merges, func(a MergeAction) bool {
			return a.Number == top.Number && a.Head == top.Head && !a.ConfirmedAt.IsZero()
		})
		return unitLanded, merges[i].Commit, nil
	}
	pulls := make([]PullRequestState, len(unit))
	merged := 0
	for i, m := range unit {
		pull, err := l.reads.PullRequest(ctx, l.s.Repo, m.Number)
		if err != nil {
			return unitOpen, "", err
		}
		pulls[i] = pull
		if pull.Merged {
			merged++
		}
	}
	if merged == 0 {
		return unitOpen, "", nil
	}
	own, reason, err := l.ownMerge(ctx, merges, unit, pulls, mainAt)
	if err != nil {
		return unitOpen, "", err
	}
	if !own {
		for i, m := range unit {
			if pulls[i].Merged {
				return unitStopped, "", l.failFor(ctx, m, reason)
			}
		}
	}
	for i, m := range unit {
		id, err := l.journalled(ctx, merges, m, mainAt)
		if err != nil {
			return unitOpen, "", err
		}
		if err := l.store.ConfirmMerge(ctx, id, pulls[i].MergeCommit); err != nil {
			return unitOpen, "", err
		}
	}
	return unitLanded, pulls[len(pulls)-1].MergeCommit, nil
}

// ownMerge is whether pulls, unit's pull requests as just read, merged as the bot would have:
// every layer at its tested head, and each squash commit on the one before it, the first on the
// commit the bot read before its post. reason says what is not so.
func (l *landing) ownMerge(ctx context.Context, merges []MergeAction, unit []Member, pulls []PullRequestState, mainAt string) (bool, string, error) {
	for i, m := range unit {
		if !pulls[i].Merged || pulls[i].Head != m.Head || pulls[i].MergeCommit == "" {
			return false, fmt.Sprintf("#%d merged outside the landing, or at another head than %s", m.Number, m.Head), nil
		}
	}
	parent := mainAt
	for i := len(merges) - 1; i >= 0; i-- {
		if a := merges[i]; a.Number == unit[0].Number && a.Head == unit[0].Head && a.Main != "" {
			parent = a.Main
			break
		}
	}
	for i, m := range unit {
		commit, err := l.reads.Commit(ctx, l.s.Repo, pulls[i].MergeCommit)
		if err != nil {
			return false, "", err
		}
		if len(commit.Parents) != 1 || commit.Parents[0] != parent {
			return false, fmt.Sprintf("#%d's merge %s is not one commit on %s", m.Number, pulls[i].MergeCommit, parent), nil
		}
		parent = pulls[i].MergeCommit
	}
	return true, "", nil
}

// journalled is the id of the open journal row of m's merge, journalling one on main at mainAt
// where none is open.
func (l *landing) journalled(ctx context.Context, merges []MergeAction, m Member, mainAt string) (int64, error) {
	if i := slices.IndexFunc(merges, func(a MergeAction) bool {
		return a.Number == m.Number && a.Head == m.Head && a.ConfirmedAt.IsZero() && a.Failure == ""
	}); i >= 0 {
		return merges[i].ID, nil
	}
	return l.store.IntendMerge(ctx, l.s.Repo, l.s.ID, m.Number, m.Head, mainAt)
}

// mergeUnit merges unit, none of whose pull requests merged, on main at mainAt. rest is every
// member not merged yet, unit first: each must still be ready, so no merge lands a part of the
// tested group whose rest cannot follow. Main must be mainAt, the commit the landing's last merge
// made; before the group's first merge (first), main may instead be any commit that holds the tree
// the staging was built on. It answers whether the unit landed in this step, and main's commit
// after it. A stack merge GitHub has not run yet lands at a later step.
func (l *landing) mergeUnit(ctx context.Context, seen evaluated, unit, rest []Member, mainAt string, first bool) (bool, string, error) {
	prs := make(map[int]mergewindow.PullRequest, len(seen.snapshot.PullRequests))
	for _, pr := range seen.snapshot.PullRequests {
		prs[pr.Number] = pr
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
			if errors.Is(err, errLandingWaits) {
				return false, "", nil
			}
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
	ids := make([]int64, len(unit))
	for i, m := range unit {
		if ids[i], err = l.store.IntendMerge(ctx, l.s.Repo, l.s.ID, m.Number, m.Head, mainAt); err != nil {
			return false, "", l.revokeAfter(ctx, ids[:i], err)
		}
		if _, err := l.writes.PostCheck(githubrate.WithCaller(ctx, GitHubCaller), l.s.Repo, mergeBotPost(ids[i], m.Head, true, "")); err != nil {
			return false, "", l.revokeAfter(ctx, ids[:i+1], err)
		}
	}
	top := unit[len(unit)-1]
	branch := seen.snapshot.DefaultBranch
	if len(unit) > 1 || prs[top.Number].Stack != nil {
		return l.mergeStack(ctx, unit, ids, mainAt, branch)
	}
	commit, err := l.writes.SquashMerge(githubrate.WithCaller(ctx, GitHubCaller), l.s.Repo, top.Number, top.Head)
	if err != nil {
		return l.mergeFailed(ctx, unit, ids, mainAt, branch, err)
	}
	if err := l.store.ConfirmMerge(ctx, ids[0], commit); err != nil {
		return false, "", err
	}
	return true, commit, nil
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

// mergeStack asks GitHub to merge the stack whose layers unit holds, journalled as ids, and reads
// the request once. The next step settles it (settle) and confirms the layers (landed).
func (l *landing) mergeStack(ctx context.Context, unit []Member, ids []int64, mainAt, branch string) (bool, string, error) {
	top := unit[len(unit)-1]
	request, err := l.writes.MergeStack(githubrate.WithCaller(ctx, GitHubCaller), l.s.Repo, top.Number, top.Head)
	if err != nil {
		return l.mergeFailed(ctx, unit, ids, mainAt, branch, err)
	}
	for _, id := range ids {
		if err := l.store.RecordStackMerge(ctx, id, top.Number, request); err != nil {
			return false, "", err
		}
	}
	found, err := l.settle(ctx)
	if err != nil || found.failed == "" {
		return false, "", err
	}
	return false, "", l.fail(ctx, found.failed)
}

// mergeFailed handles a merge of unit, journalled as ids, that GitHub refused or whose outcome is
// unknown. GitHub refuses the bot's merge of a pull request it merged already, as auto-merge does
// the moment merge-bot passes on the head: where the unit merged as the bot would have (landed),
// the merge is the bot's own. Otherwise merge-bot goes back to failure on each head, and a refusal
// ends the landing. A merge of unknown outcome that GitHub applied is the bot's own at the next
// step (landed).
func (l *landing) mergeFailed(ctx context.Context, unit []Member, ids []int64, mainAt, branch string, err error) (bool, string, error) {
	var refusal *MergeRefusal
	if !errors.As(err, &refusal) {
		return false, "", l.revokeAfter(ctx, ids, err)
	}
	merges, readErr := l.store.Merges(ctx, l.s.Repo, l.s.ID)
	if readErr != nil {
		return false, "", readErr
	}
	switch state, commit, landErr := l.landed(ctx, merges, unit, mainAt, branch); {
	case landErr != nil:
		return false, "", landErr
	case state == unitLanded:
		return true, commit, nil
	case state == unitStopped:
		return false, "", nil
	}
	for _, id := range ids {
		if recordErr := l.store.RefuseMerge(ctx, id, refusal.Reason); recordErr != nil {
			return false, "", recordErr
		}
	}
	if revokeErr := l.revokeAfter(ctx, ids, nil); revokeErr != nil {
		return false, "", revokeErr
	}
	return false, "", l.fail(ctx, fmt.Sprintf("GitHub refused the merge of #%d: %s", unit[len(unit)-1].Number, refusal.Reason))
}

// revokeAfter sets merge-bot back to failure on the heads of the journal rows ids, after cause
// stopped their merge, and answers cause, or the first error of the reset. A head whose pull
// request merged at it keeps its success: a merge whose answer was lost is the landing's to judge.
func (l *landing) revokeAfter(ctx context.Context, ids []int64, cause error) error {
	merges, err := l.store.Merges(ctx, l.s.Repo, l.s.ID)
	if err != nil {
		return errors.Join(cause, err)
	}
	for _, a := range merges {
		if !slices.Contains(ids, a.ID) {
			continue
		}
		if _, merged, err := mergedAt(ctx, l.reads, l.s.Repo, a); err != nil || merged {
			if err != nil {
				return errors.Join(cause, err)
			}
			continue
		}
		if err := l.b.revoke(ctx, l.store, l.writes, l.s.Repo, a, "the merge did not complete"); err != nil {
			return errors.Join(cause, err)
		}
	}
	return cause
}

// settlement is what settling a journal found: whether a stack merge GitHub runs is still
// unanswered, and GitHub's message for one that failed.
type settlement struct {
	waiting bool
	failed  string
}

// settle settles the staging's journal rows that are neither confirmed nor revoked: it reads each
// stack merge request GitHub has not answered yet, refuses each row of a request that failed, and
// sets merge-bot back to failure on every head whose success no running merge holds, unless its
// pull request merged at that head (landed judges that merge). Such a success outlived a step that
// stopped between its post and its merge.
func (l *landing) settle(ctx context.Context) (settlement, error) {
	merges, err := l.store.Merges(ctx, l.s.Repo, l.s.ID)
	if err != nil {
		return settlement{}, err
	}
	return l.b.settleMerges(ctx, l.store, l.reads, l.writes, l.s.Repo, merges, true)
}

// settleMerges is settle over merges, rows of repo's journal. A head whose pull request merged at
// it keeps its success, as GitHub's auto-merge or another token may merge it once merge-bot passes.
// Where judge is false, no landing will judge that merge, so its row is confirmed with the merge's
// commit.
func (b *Bot) settleMerges(ctx context.Context, store LandStore, reads LandReads, writes LandWrites, repo string, merges []MergeAction, judge bool) (settlement, error) {
	var found settlement
	requests := map[string]StackMerge{}
	for _, a := range merges {
		if a.settled() {
			continue
		}
		failed := ""
		if a.Request != "" && a.Failure == "" {
			state, read := requests[a.Request]
			if !read {
				var err error
				if state, err = writes.StackMerge(githubrate.WithCaller(ctx, GitHubCaller), repo, a.Top, a.Request); err != nil {
					return settlement{}, err
				}
				requests[a.Request] = state
			}
			switch state.Status {
			case StackMergePending:
				found.waiting = true
				continue
			case StackMergeFailed:
				failed = fmt.Sprintf("GitHub failed the stack merge of #%d: %s", a.Top, state.Message)
			}
		}
		pull, merged, err := mergedAt(ctx, reads, repo, a)
		if err != nil {
			return settlement{}, err
		}
		if merged {
			if !judge && pull.MergeCommit != "" {
				if err := store.ConfirmMerge(ctx, a.ID, pull.MergeCommit); err != nil {
					return settlement{}, err
				}
			}
			continue
		}
		if failed != "" {
			if err := store.RefuseMerge(ctx, a.ID, failed); err != nil {
				return settlement{}, err
			}
			found.failed = failed
		}
		if err := b.revoke(ctx, store, writes, repo, a, "the merge did not complete"); err != nil {
			return settlement{}, err
		}
	}
	return found, nil
}

// mergedAt reads journal row a's pull request: merged is whether it merged at the row's head.
func mergedAt(ctx context.Context, reads LandReads, repo string, a MergeAction) (PullRequestState, bool, error) {
	pull, err := reads.PullRequest(ctx, repo, a.Number)
	return pull, err == nil && pull.Merged && pull.Head == a.Head, err
}

// revoke posts merge-bot failure on the head of journal row a and records it. Any holder of a
// write token of the bot's App could merge a head that keeps a success the bot did not merge.
func (b *Bot) revoke(ctx context.Context, store LandStore, writes LandWrites, repo string, a MergeAction, reason string) error {
	if _, err := writes.PostCheck(githubrate.WithCaller(ctx, GitHubCaller), repo, mergeBotPost(a.ID, a.Head, false, reason)); err != nil {
		return err
	}
	return store.RevokeMerge(ctx, a.ID)
}

// mergeBotPost is the merge-bot check run the landing posts on head for journal row id: success
// right before its merge, failure where it did not merge.
func mergeBotPost(id int64, head string, success bool, reason string) githubapp.CheckRunPost {
	post := githubapp.CheckRunPost{Name: mergewindow.BotCheckRunName, HeadSHA: head, ExternalID: "merge-bot-merge-" + strconv.FormatInt(id, 10),
		Conclusion: "success", Title: "tested in its group; the merge bot merges it now"}
	if !success {
		post.Conclusion, post.Title = "failure", "not merged: "+reason
	}
	post.Summary = post.Title
	return post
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
// behind. Once per start of the process, before the bot's first merge of repo, it also posts
// failure on each success of the bot's App at the current head of an open pull request that the
// journal does not hold. That sweep waits while a stack merge of the journal reads pending, and a
// check run it cannot read leaves it undone, so the landing merges nothing (landing.step).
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
		if err != nil || found.waiting || b.swept[repo] {
			return err
		}
		requests := map[string]bool{}
		for _, a := range merges {
			if !own(a) || a.Request == "" || a.Failure != "" || requests[a.Request] {
				continue
			}
			requests[a.Request] = true
			state, err := writes.StackMerge(githubrate.WithCaller(ctx, GitHubCaller), repo, a.Top, a.Request)
			if err != nil || state.Status == StackMergePending {
				return err
			}
		}
		return b.sweepOpenHeads(ctx, store, reads, writes, repo)
	}); err != nil {
		b.log().Warn("dispatch: merge bot: reset merge-bot on unmerged heads", "repo", repo, "error", err)
	}
}

// sweepOpenHeads posts failure on each merge-bot success of the bot's App at the current head of an
// open pull request of the latest window read that the journal does not hold, and records the
// start's sweep done. The journal holds a head while a row of that pull request at that head is not
// revoked. A check run it cannot read is no fact: the sweep stays undone.
func (b *Bot) sweepOpenHeads(ctx context.Context, store LandStore, reads LandReads, writes LandWrites, repo string) error {
	seen, found := b.latest[repo]
	if !found || seen.snapshot.DefaultBranch == "" {
		return nil
	}
	numbers := make([]int, len(seen.snapshot.PullRequests))
	for i, pr := range seen.snapshot.PullRequests {
		numbers[i] = pr.Number
	}
	held, err := store.MergesOf(ctx, repo, numbers)
	if err != nil {
		return err
	}
	for _, pr := range seen.snapshot.PullRequests {
		conclusion, err := reads.MergeBotCheck(githubrate.WithCaller(ctx, GitHubCaller), repo, pr.Head)
		if err != nil {
			b.log().Warn("dispatch: merge bot: start sweep cannot read merge-bot; it merges nothing until it can", "repo", repo, "pull_request", pr.Number, "head", pr.Head, "error", err)
			return nil
		}
		if conclusion != "success" || slices.ContainsFunc(held, func(a MergeAction) bool {
			return a.Number == pr.Number && a.Head == pr.Head && a.RevokedAt.IsZero()
		}) {
			continue
		}
		post := githubapp.CheckRunPost{Name: mergewindow.BotCheckRunName, HeadSHA: pr.Head, ExternalID: "merge-bot-sweep-" + strconv.Itoa(pr.Number),
			Conclusion: "failure", Title: "not merged: no merge of the merge bot holds this success"}
		post.Summary = post.Title
		if _, err := writes.PostCheck(githubrate.WithCaller(ctx, GitHubCaller), repo, post); err != nil {
			return err
		}
	}
	if b.swept == nil {
		b.swept = map[string]bool{}
	}
	b.swept[repo] = true
	return nil
}

func (b *Bot) landingMemberReady(ctx context.Context, s Staging, seen evaluated, member Member) error {
	idx := slices.IndexFunc(seen.snapshot.PullRequests, func(p mergewindow.PullRequest) bool { return p.Number == member.Number })
	if idx < 0 {
		return fmt.Errorf("member #%d is absent from the latest window read", member.Number)
	}
	pr := seen.snapshot.PullRequests[idx]
	if pr.Head != member.Head || pr.ChecksHead != member.Head {
		return fmt.Errorf("member #%d head or checks changed", member.Number)
	}
	admission, found := memberAdmission(seen.evaluation, member.Number, member.Head)
	if !found {
		return fmt.Errorf("member #%d has no current window admission", member.Number)
	}
	// An order lifts only the window's hold, so a member the window does not hold reads none. An
	// unread order is no fact against the member: the landing waits for the next step.
	if admission.Kind == mergewindow.Held {
		var err error
		if admission, err = b.personOrderAdmission(ctx, s.Repo, seen, admission); err != nil {
			return fmt.Errorf("member #%d person order is unreadable: %w: %w", member.Number, errLandingWaits, err)
		}
	}
	if !Ready(pr, admission, IssueResults{Read: true}, seen.snapshot.RequiredChecks, seen.snapshot.DefaultBranch, seen.snapshot.ApprovalCheck).Ready {
		return fmt.Errorf("member #%d is not ready", member.Number)
	}
	results, err := b.readIssue(ctx, s.Repo, pr, member.Head, mergewindow.BaseHeads(seen.snapshot)[pr.BaseRef], seen.snapshot.RequiredChecks)
	if err != nil {
		return fmt.Errorf("member #%d issue facts are unreadable: %w", member.Number, err)
	}
	if r := Ready(pr, admission, results, seen.snapshot.RequiredChecks, seen.snapshot.DefaultBranch, seen.snapshot.ApprovalCheck); !r.Ready {
		return fmt.Errorf("member #%d is not ready: %s", member.Number, r.Reason)
	}
	return nil
}
