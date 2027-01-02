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
		fact, cause := unreadyFact(u.member, u.err)
		if cause != nil {
			l.b.log().Warn("dispatch: merge bot: a member leaves the landing not ready", "repo", l.s.Repo, "staging", l.s.ID, "number", u.member.Number, "reason", fact, "error", cause)
		}
		if err := l.leaveNotReady(ctx, u.member, prs[u.member.Number].Head, fact, u.named); err != nil {
			return false, "", err
		}
	}
	if len(notReady) > 0 {
		return false, "", errMembersLeft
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
		return l.mergeFailed(ctx, unit, id, mainAt, err, false)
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
			return l.mergeFailed(ctx, unit, id, mainAt, err, true)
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
			return l.mergeFailed(ctx, unit, id, mainAt, err, true)
		}
		return false, "", l.failFrom(ctx, fmt.Sprintf("the stack merge of #%d has no recorded request", top.Number), err)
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
	if !slices.ContainsFunc(layers, layerMerged) {
		return len(layers) - 1
	}
	return slices.IndexFunc(layers, func(layer MergeLayer) bool { return !layerMerged(layer) })
}

func (l *landing) mergeFailed(ctx context.Context, unit []Member, id int64, mainAt string, err error, stack bool) (bool, string, error) {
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
		if err := l.revoke(ctx, id, reason, call, nil); err != nil {
			return false, "", err
		}
		_, since, sinceCommit, sinceErr := l.landedSince(ctx, unit, id, mainAt)
		if sinceErr != nil || since != unitLanded {
			return false, "", sinceErr
		}
		return true, sinceCommit, nil
	}
	if recordErr := l.store.RefuseMerge(ctx, id, RefusedByGitHub, refusal.Reason); recordErr != nil {
		return false, "", recordErr
	}
	if stack {
		if markErr := l.store.MarkStackCall(ctx, id); markErr != nil {
			return false, "", markErr
		}
	}
	if revokeErr := l.revokeAfter(ctx, id, "GitHub refused the merge: "+refusal.Reason, nil); revokeErr != nil {
		return false, "", revokeErr
	}
	merges, since, sinceCommit, sinceErr := l.landedSince(ctx, unit, id, mainAt)
	switch {
	case sinceErr != nil:
		return false, "", sinceErr
	case since == unitLanded:
		return true, sinceCommit, nil
	case since == unitStopped:
		return false, "", nil
	}
	if !stack {
		if refusals, last := directRefusals(merges, unit); refusals >= directRefusalLimit {
			return false, "", memberLeft(l.leaveNotReady(ctx, unit[0], unit[0].Head, refusedTwice(last), nil))
		}
		l.b.log().Warn("dispatch: merge bot: GitHub refused a direct merge; the bot calls it once more after its wait",
			"repo", l.s.Repo, "staging", l.s.ID, "number", unit[0].Number, "reason", refusal.Reason)
		return false, "", nil
	}
	if err := l.leaveRefused(ctx, slices.DeleteFunc(merges, func(a MergeAction) bool { return a.ID != id })); err != nil {
		return false, "", err
	}
	if state == unitPartial {
		return false, "", l.fail(ctx, fmt.Sprintf("the stack of #%d merged only in part, up to %s; its other layers go back for another test", unit[len(unit)-1].Number, commit))
	}
	return false, "", errMembersLeft
}

func (l *landing) landedSince(ctx context.Context, unit []Member, id int64, mainAt string) ([]MergeAction, unitState, string, error) {
	merges, err := l.store.Merges(ctx, l.s.Repo, l.s.ID)
	if err != nil || !slices.ContainsFunc(merges, func(a MergeAction) bool { return a.ID == id && a.everyLayerMerged() }) {
		return merges, unitOpen, "", err
	}
	state, commit, _, err := l.landed(ctx, merges, unit, mainAt)
	return merges, state, commit, err
}

const directRefusalLimit = 2

func directRefusals(merges []MergeAction, unit []Member) (int, MergeAction) {
	var last MergeAction
	refusals := 0
	for _, a := range merges {
		if a.of(unit) && a.directRefusal() {
			last = a
			refusals++
		}
	}
	return refusals, last
}

func refusalEnded(a MergeAction) time.Time {
	switch {
	case a.FailurePlan.CallEndedAt != nil:
		return *a.FailurePlan.CallEndedAt
	case !a.RefusedAt.IsZero():
		return a.RefusedAt
	case !a.FailurePostedAt.IsZero():
		return a.FailurePostedAt
	}
	return a.IntendedAt
}

func refusedTwice(last MergeAction) string {
	return fmt.Sprintf("GitHub refused the merge of #%d twice: %s", last.top().Number, last.Refused)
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
		if _, _, err := l.b.failUnmerged(ctx, l.store, l.reads, l.writes, l.s.Repo, a.ID, layers, reason, call, sentByThisPass); err != nil {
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
