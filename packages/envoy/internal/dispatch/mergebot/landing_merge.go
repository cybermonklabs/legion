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
		return false, "", windowFactsUnread()
	}
	prs := make(map[int]mergewindow.PullRequest, len(seen.snapshot.PullRequests))
	for _, pr := range seen.snapshot.PullRequests {
		prs[pr.Number] = pr
	}
	top := unit[len(unit)-1]
	stack := len(unit) > 1 || prs[top.Number].Stack != nil
	if stack && !l.b.Stacks[l.s.Repo] {
		return false, "", l.leaveNotReady(ctx, unit[0], prs[unit[0].Number].Head, fmt.Sprintf("%s: the stack route of %s is not proven", LeftOutStackNotProven, l.s.Repo), []int{})
	}
	for i, m := range unit {
		base := seen.snapshot.DefaultBranch
		if i > 0 {
			base = prs[unit[i-1].Number].HeadRef
		}
		pull := pulls[i]
		if pull.Closed || pull.Merged || pull.Head != m.Head || (pull.Base != "" && pull.Base != base) {
			return false, "", l.leaveNotReady(ctx, m, pull.Head, "member head, state or base changed", []int{})
		}
		if i > 0 && (pull.BaseSHA == "" || pull.BaseSHA != unit[i-1].Head) {
			return false, "", gitHubWait(m, factLayerBase, fmt.Sprintf("GitHub does not show the tested head of #%d as the base of #%d", unit[i-1].Number, m.Number), nil)
		}
	}
	l.clock.answers = l.clock.answers.given(factLayerBase, unit)
	if mainAt != seen.snapshot.BaseSHA {
		head, err := l.reads.BranchHead(ctx, l.s.Repo, seen.snapshot.DefaultBranch)
		if err != nil {
			return false, "", err
		}
		if head != seen.snapshot.BaseSHA {
			return false, "", baseNotJudged(head)
		}
	}
	bases := mergewindow.BaseHeads(seen.snapshot)
	targets := make([]memberGroupTargets, 0, len(rest))
	var guard func(context.Context) error
	var unready Member
	var unreadyNamed []int
	var readinessErr error
	var waits error
	if absent := slices.IndexFunc(rest, func(m Member) bool { return prs[m.Number].Number == 0 }); absent >= 0 {
		unready, unreadyNamed = rest[absent], []int{}
		readinessErr = unreadyf("member #%d is not among the open pull requests of the merge window's last read", unready.Number)
	} else {
		var guardErr error
		if guard, guardErr = l.captureLandingGuard(ctx, &seen, rest, prs); guardErr != nil {
			if _, waits := errors.AsType[*landWait](guardErr); !waits {
				return false, "", guardErr
			}
		}
		for _, m := range rest {
			pr := prs[m.Number]
			checks, named, err := l.b.landingMemberReady(ctx, l.s, seen, m, pr, bases[pr.BaseRef])
			if wait, ok := errors.AsType[*landWait](err); ok {
				l.clock.answers = l.clock.answers.keep(func(f gitHubFact, n int) bool {
					return n != m.Number || f == wait.fact || f.code() != ""
				})
				l.noteMemberWait(m.Number, l.b.now(), true)
				if waits == nil {
					waits = err
				}
				continue
			}
			if err != nil {
				unready, unreadyNamed, readinessErr = m, named, err
				break
			}
			if l.clock.memberWaits[m.Number].readiness {
				delete(l.clock.memberWaits, m.Number)
			}
			l.clock.answers = l.clock.answers.forget(m.Number)
			targets = append(targets, memberGroupTargets{member: m, checks: checks})
		}
		if guardErr != nil {
			return false, "", guardErr
		}
	}
	head, err := l.verifyLandingBase(ctx, seen, rest)
	if err != nil {
		return false, "", err
	}
	mainAt = head
	if readinessErr != nil {
		fact, cause := unreadyFact(unready, readinessErr)
		if cause != nil {
			return false, "", cause
		}
		return false, "", l.leaveNotReady(ctx, unready, prs[unready.Number].Head, fact, unreadyNamed)
	}
	if waits != nil {
		return false, "", waits
	}
	if err := l.awaitMergeCall(ctx, unit); err != nil {
		return false, "", err
	}
	if l.s.Tester == TesterBuild {
		ok, err := l.bindGroupTargets(ctx, targets, first)
		if err != nil || !ok {
			return false, "", err
		}
	}
	if err := l.mergesInGit(ctx, seen, unit, mainAt, workflows); err != nil {
		return false, "", err
	}
	if !leaseLeft(ctx, landUnitBudget) {
		return false, "", &landWait{reason: "each pass of the merge window leaves the merge bot too little time for a merge"}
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
		done, err := l.b.postPlannedFailure(ctx, l.store, l.reads, l.writes, l.s.Repo, *a, sentEarlier)
		if err != nil {
			return false, "", err
		}
		if !done {
			return false, "", settlement{}.wait()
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
		if wait, ok := errors.AsType[*landWait](err); ok {
			return false, "", l.revokeAfter(ctx, id, "readiness changed before the merge", wait)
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
		return false, "", l.revokeAfter(ctx, id, "readiness changed before the merge", err)
	}
	l.clock.paused = nil
	if stack {
		return l.mergeStack(ctx, send, unit, id, mainAt, workflows)
	}
	message := landMessage(l.s, urgentRelease(prs[top.Number]), top)
	if landRun(l.s) == "" {
		l.b.log().Info("dispatch: merge bot: a squash merge is sent with no Train-Run or Train-Member trailer, since the staging's last push has no run",
			"repo", l.s.Repo, "staging", l.s.ID, "number", top.Number, "head", top.Head)
	}
	if err := l.store.SetDirectMergePending(ctx, id); err != nil {
		return false, "", l.revokeAfter(ctx, id, "the merge bot stopped before sending the direct squash", err)
	}
	commit, err := l.writes.SquashMerge(send, l.s.Repo, top.Number, top.Head, message, workflows)
	if err != nil {
		return false, "", l.mergeFailed(ctx, unit, id, err)
	}
	if err := l.store.RecordDirectMerge(ctx, id, commit); err != nil {
		return false, "", err
	}
	squash, reason, err := squashOn(ctx, l.reads, l.s.Repo, "", top.Number, commit)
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
	if parent := squash.Parents[0]; parent != mainAt {
		l.b.log().Info("dispatch: merge bot: main moved under a squash; the merge at the tested head counts",
			"repo", l.s.Repo, "staging", l.s.ID, "number", top.Number, "commit", commit, "parent", parent, "main", mainAt)
	}
	if err := l.store.ConfirmMerge(ctx, id, layers, false); err != nil {
		return false, "", err
	}
	return true, commit, nil
}

func (l *landing) verifyLandingBase(ctx context.Context, seen evaluated, members []Member) (string, error) {
	head, err := l.reads.BranchHead(ctx, l.s.Repo, seen.snapshot.DefaultBranch)
	if err != nil {
		return "", err
	}
	if head != seen.snapshot.BaseSHA {
		return "", baseNotJudged(head)
	}
	if err := l.windowJudgedCurrent(ctx, seen, members); err != nil {
		return "", err
	}
	return head, nil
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

func (l *landing) mergeStack(ctx, send context.Context, unit []Member, id int64, mainAt string, workflows bool) (bool, string, error) {
	top := unit[len(unit)-1]
	message := landMessage(l.s, false, unit...)
	if err := l.store.MarkStackCall(ctx, id, true); err != nil {
		return false, "", l.revokeAfter(ctx, id, "the merge bot could not journal its stack merge before the call", err)
	}
	request, err := l.writes.MergeStack(send, l.s.Repo, top.Number, top.Head, message, workflows)
	if err == nil {
		err = l.store.RecordStackMerge(ctx, id, request)
	} else {
		var refusal *MergeRefusal
		var notSent *MergeNotSent
		if errors.As(err, &refusal) || errors.As(err, &notSent) || errors.Is(err, ErrMergeAuthorization) {
			return false, "", l.mergeFailed(ctx, unit, id, err)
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
	switch {
	case err != nil:
		return false, "", err
	case found.waiting:
		return false, "", found.wait()
	}
	if err := l.leaveRefused(ctx, slices.DeleteFunc(found.refused, func(a MergeAction) bool { return a.ID != id })); err != nil {
		return false, "", err
	}
	return false, "", &landWait{reason: stackMergeRuns(top.Number), atGitHub: true}
}

func (l *landing) leaveRefused(ctx context.Context, refused []MergeAction) error {
	if len(refused) == 0 {
		return nil
	}
	if _, err := l.landingMembers(ctx); err != nil {
		return err
	}
	left := false
	for _, a := range refused {
		i := refusedLayer(a.Layers)
		if a.Staging != l.s.ID || i < 0 {
			continue
		}
		m, ok := memberNumber(l.s.Members, a.Layers[i].Number)
		if !ok || m.Head != a.Layers[i].Head || l.left(m) {
			continue
		}
		if err := l.leave(ctx, m, m.Head, LeftRefused, a.Refused, nil); err != nil {
			return err
		}
		left = true
	}
	if !left {
		return nil
	}
	return errMembersLeft
}

func refusedLayer(layers []MergeLayer) int {
	merged := func(layer MergeLayer) bool { return layer.ObservedMerged || layer.Commit != "" }
	if !slices.ContainsFunc(layers, merged) {
		return len(layers) - 1
	}
	return slices.IndexFunc(layers, func(layer MergeLayer) bool { return !merged(layer) })
}

// ErrMergeAuthorization means GitHub refused access to the merge API.
var ErrMergeAuthorization = errors.New("GitHub denied access to the merge API")

func (l *landing) mergeFailed(ctx context.Context, unit []Member, id int64, err error) error {
	ctx, cancel := unitContext(ctx)
	defer cancel()
	top := unit[len(unit)-1]
	var refusal *MergeRefusal
	var notSent *MergeNotSent
	switch {
	case errors.As(err, &refusal):
		if err := l.store.RefuseMerge(ctx, id, RefusedByGitHub, refusal.Reason); err != nil {
			return err
		}
	case errors.As(err, &notSent), errors.Is(err, ErrMergeAuthorization):
		reason := "the merge call did not reach GitHub"
		var pause *landWait
		if notSent != nil {
			pause = mergeCallNotSent(top, notSent)
		} else {
			reason = ErrMergeAuthorization.Error()
			pause = memberWait(top, reason, err)
			pause.stays = true
		}
		if err := l.store.MarkStackCall(ctx, id, false); err != nil {
			return err
		}
		if err := l.revokeAfter(ctx, id, reason, nil); err != nil {
			return err
		}
		l.clock.pausedAt, l.clock.paused = l.b.now(), pause
		return pause
	default:
		return l.mergeUnanswered(ctx, unit, id, err)
	}
	if err := l.revokeAfter(ctx, id, "GitHub refused the merge: "+refusal.Reason, nil); err != nil {
		return err
	}
	merges, err := l.store.Merges(ctx, l.s.Repo, l.s.ID)
	if err != nil {
		return err
	}
	refusals, last := refusalsOf(merges, unit)
	l.b.log().Warn("dispatch: merge bot: GitHub refused a merge call", "repo", l.s.Repo, "staging", l.s.ID, "number", top.Number, "refusals", refusals, "reason", last.refusal())
	return mergeRefused(top, last)
}

func (l *landing) mergeUnanswered(ctx context.Context, unit []Member, id int64, cause error) error {
	top := unit[len(unit)-1]
	if err := l.revokeAfter(ctx, id, "the merge's outcome is unknown, and it did not merge", nil); err != nil {
		return errors.Join(mergeNotAnswered(top, 1, cause), err)
	}
	merges, err := l.store.Merges(ctx, l.s.Repo, l.s.ID)
	if err != nil {
		return errors.Join(mergeNotAnswered(top, 1, cause), err)
	}
	calls, _ := unansweredCalls(merges, unit)
	return mergeNotAnswered(top, calls, cause)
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
		if _, err := l.b.postPlannedFailure(ctx, l.store, l.reads, l.writes, l.s.Repo, a, sentByThisPass); err != nil {
			return errors.Join(cause, err)
		}
		return cause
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
