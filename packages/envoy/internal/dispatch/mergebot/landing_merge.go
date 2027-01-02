package mergebot

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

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
		return false, "", l.failFor(ctx, unit[0], prs[unit[0].Number].Head, fmt.Sprintf("%s: the stack route of %s is not proven", LeftOutStackNotProven, l.s.Repo), nil, []int{})
	}
	for i, m := range unit {
		base := seen.snapshot.DefaultBranch
		if i > 0 {
			base = prs[unit[i-1].Number].HeadRef
		}
		pull := pulls[i]
		if pull.Closed || pull.Merged || pull.Head != m.Head || (pull.Base != "" && pull.Base != base) {
			return false, "", l.failFor(ctx, m, pull.Head, "member head, state or base changed", nil, []int{})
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
		fact, cause := unreadyFact(unready, readinessErr)
		return false, "", l.failFor(ctx, unready, prs[unready.Number].Head, fact, cause, unreadyNamed)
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
			success := successOutcome(err)
			reason, err := unsentReason(err, "a merge-bot post failed before the merge")
			return false, "", l.revokeAfterPost(ctx, id, reason, err, success)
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
		if refused && clearErr != nil {
			l.b.noteRefusedCall(id, reason)
		}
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
		return false, "", l.failFrom(ctx, fmt.Sprintf("the stack merge of #%d has no recorded request", top.Number), err)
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
		return false, "", l.failFrom(ctx, fmt.Sprintf("the merge call of #%d did not reach GitHub", top), notSent)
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
	return l.revokeAfterPost(ctx, id, reason, cause, sentByThisPass)
}

func successOutcome(err error) successSent {
	var notSent *CheckPostNotSent
	if errors.Is(err, errLandingWaits) || errors.Is(err, errOperatorStopUnread) || errors.Is(err, ErrCheckWriteBudget) || errors.As(err, &notSent) {
		return sentByThisPass
	}
	return sentEarlier
}

func (l *landing) revokeAfterPost(ctx context.Context, id int64, reason string, cause error, success successSent) error {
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
		_, err := l.b.postPlannedFailure(ctx, l.store, l.reads, l.writes, l.s.Repo, a, success)
		return errors.Join(cause, err)
	}
	layers, unmerged, err := layerMerges(ctx, l.store, l.reads, l.s.Repo, a)
	if err != nil {
		return errors.Join(cause, err)
	}
	if len(unmerged) > 0 {
		if _, err := l.b.failUnmerged(ctx, l.store, l.reads, l.writes, l.s.Repo, a.ID, layers, reason, success); err != nil {
			return errors.Join(cause, err)
		}
	}
	return cause
}

const landUnitBudget = 30 * time.Second

const _ = uint64(mergewindow.CheckCreateSettledAfter - landUnitBudget - mergewindow.GitHubWorks - mergewindow.GitHubClockSkew)

func unitContext(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), landUnitBudget)
}
