package mergebot

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/brokertokens"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
)

const workflowDir = ".github/workflows/"

func (b *Bot) membersChangeWorkflows(ctx context.Context, repo string, members []Member) (bool, error) {
	if b.StagingGitHub == nil {
		return false, errors.New("the bot reads no member's changed files")
	}
	inWorkflowDir := func(path string) bool { return strings.HasPrefix(path, workflowDir) }
	for _, m := range members {
		change, err := b.StagingGitHub.Changes(ctx, repo, m.Number, m.Head)
		if err != nil {
			return false, fmt.Errorf("read #%d's changed files: %w", m.Number, err)
		}
		if change.Truncated || slices.ContainsFunc(change.Files, inWorkflowDir) ||
			slices.ContainsFunc(change.Added, inWorkflowDir) || slices.ContainsFunc(change.Removed, inWorkflowDir) {
			return true, nil
		}
	}
	return false, nil
}

func (b *Bot) baseLagsWorkflows(ctx context.Context, repo, base string) bool {
	branch := b.latest[repo].snapshot.DefaultBranch
	if branch == "" {
		return true
	}
	lags, err := b.workflowsDiffer(ctx, repo, base, branch)
	if err != nil {
		b.log().WarnContext(ctx, "dispatch: merge bot: could not compare the staging base's workflows with the default branch's; the staging write takes the workflows profile",
			"repo", repo, "base", base, "branch", branch, "error", err)
		return true
	}
	return lags
}

func (b *Bot) workflowsDiffer(ctx context.Context, repo, base, branch string) (bool, error) {
	head, err := b.StagingGitHub.BranchHead(ctx, repo, branch)
	if err != nil || head == base {
		return false, err
	}
	baseTree, err := b.StagingGitHub.WorkflowsTree(ctx, repo, base)
	if err != nil {
		return false, err
	}
	headTree, err := b.StagingGitHub.WorkflowsTree(ctx, repo, head)
	if err != nil {
		return false, err
	}
	return baseTree != headTree, nil
}

func (b *Bot) stagingWorkflows(ctx context.Context, repo, base string, members []Member) (bool, error) {
	workflows, err := b.membersChangeWorkflows(ctx, repo, members)
	if err != nil || workflows {
		return workflows, err
	}
	return b.baseLagsWorkflows(ctx, repo, base), nil
}

type stagingAccessOutcome int

const (
	accessLater stagingAccessOutcome = iota
	accessDenied
	accessGiven
)

func (b *Bot) membersAccess(ctx context.Context, repo, base string, members []Member) (access StagingAccess, workflows bool, outcome stagingAccessOutcome) {
	workflows, err := b.stagingWorkflows(ctx, repo, base, members)
	if err != nil {
		b.logTokenRefusal(repo, "its members' changed files", err)
		return StagingAccess{}, false, accessLater
	}
	access, outcome = b.stagingAccess(ctx, repo, workflows)
	return access, workflows, outcome
}

func (b *Bot) stagingAccess(ctx context.Context, repo string, workflows bool) (StagingAccess, stagingAccessOutcome) {
	access, err := b.Tokens.StagingAccess(ctx, repo, workflows)
	if err != nil {
		permission := "Contents: write"
		if workflows {
			permission += " and Workflows: write"
		}
		b.logTokenRefusal(repo, permission, err)
		if brokertokens.Denied(err) {
			return StagingAccess{}, accessDenied
		}
		return StagingAccess{}, accessLater
	}
	return access, accessGiven
}

func (b *Bot) stagingRequest(ctx context.Context, s Staging) (req conflicts.StageRequest, workflows bool, outcome stagingAccessOutcome) {
	members := make([]conflicts.StageMember, 0, len(s.Members))
	for _, m := range s.Members {
		below := ""
		if m.Lower != 0 {
			lower, found := memberNumber(s.Members, m.Lower)
			if !found || lower.Head == "" {
				b.log().WarnContext(ctx, "dispatch: merge bot: staging request has no lower-layer head",
					"repo", s.Repo, "staging", s.ID, "number", m.Number, "lower", m.Lower)
				return conflicts.StageRequest{}, false, accessLater
			}
			below = lower.Head
		}
		members = append(members, conflicts.StageMember{Number: m.Number, Head: m.Head, Below: below})
	}
	access, workflows, outcome := b.membersAccess(ctx, s.Repo, s.BaseSHA, s.Members)
	if outcome != accessGiven {
		return conflicts.StageRequest{}, workflows, outcome
	}
	return conflicts.StageRequest{Repo: s.Repo, Token: access.Token, Proxy: access.Proxy, Base: s.BaseSHA, Members: members}, workflows, accessGiven
}

func (b *Bot) buildStaging(ctx context.Context, s Staging) (bool, error) {
	req, workflows, outcome := b.stagingRequest(ctx, s)
	switch {
	case outcome == accessDenied && workflows:
		return b.endWorkflowsRefused(ctx, s, "the broker denied the _WORKFLOWS grant the staging build needs")
	case outcome != accessGiven:
		return false, nil
	}
	answer, err := b.Builder.Stage(ctx, req)
	if err != nil {
		return b.stagingWorkerError(ctx, s, err)
	}
	if answer.Conflict != nil {
		return b.endStaging(ctx, s, 0, 0, StagingConflict, stagingLefts(s, []int{answer.Conflict.Number}, LeftConflict, 0, strings.Join(answer.Conflict.Files, ", "), nil), nil)
	}
	return stagingCAS(b.Stagings.RecordStagingBuild(ctx, s.Repo, s.ID, answer.SHA, answer.Tree, answer.Commits))
}

func (b *Bot) sendStagingPush(ctx context.Context, s Staging, push StagingPush, dbNow time.Time) (bool, error) {
	req, workflows, outcome := b.stagingRequest(ctx, s)
	switch {
	case outcome == accessDenied && workflows:
		return b.endWorkflowsRefused(ctx, s, "the broker denied the _WORKFLOWS grant the staging push needs")
	case outcome != accessGiven:
		return false, nil
	}
	req.Push = true
	req.Ref = push.Ref
	req.ExpectSHA = s.SHA
	answer, err := b.Builder.Stage(ctx, req)
	if refused, ok := errors.AsType[*conflicts.WorkflowsRefusedError](err); ok && !workflows {
		return b.sendWithWorkflows(ctx, s, push, dbNow, req, refused.Detail)
	}
	return b.settleStagingPush(ctx, s, push, answer, err)
}

func (b *Bot) sendWithWorkflows(ctx context.Context, s Staging, push StagingPush, dbNow time.Time, req conflicts.StageRequest, refusal string) (bool, error) {
	access, grant := b.stagingAccess(ctx, s.Repo, true)
	switch grant {
	case accessDenied:
		b.log().WarnContext(ctx, "dispatch: merge bot: GitHub refused the staging push without the workflows permission, and the broker denied the _WORKFLOWS grant",
			"repo", s.Repo, "staging", s.ID, "ref", push.Ref, "refusal", refusal)
		return b.endWorkflowsRefused(ctx, s, "GitHub refused the staging push without the workflows permission ("+refusal+"), and the broker denied the _WORKFLOWS grant")
	case accessLater:
		b.log().WarnContext(ctx, "dispatch: merge bot: GitHub refused the staging push without the workflows permission, and the broker did not decide on the _WORKFLOWS grant",
			"repo", s.Repo, "staging", s.ID, "ref", push.Ref, "refusal", refusal)
		return b.workflowsRetryLater(ctx, s, push, dbNow, nil, "the broker did not decide on the _WORKFLOWS grant", refusal)
	}
	b.log().WarnContext(ctx, "dispatch: merge bot: GitHub refused the staging push without the workflows permission; sending it again with the workflows profile",
		"repo", s.Repo, "staging", s.ID, "ref", push.Ref, "refusal", refusal)
	req.Token, req.Proxy = access.Token, access.Proxy
	answer, err := b.Builder.Stage(ctx, req)
	if err == nil && unconfirmedPush(s, answer) {
		err = errUnconfirmedStagingPush
	}
	if _, again := errors.AsType[*conflicts.WorkflowsRefusedError](err); err != nil && !again && !errors.As(err, new(*conflicts.StaleStackError)) {
		return b.workflowsRetryLater(ctx, s, push, dbNow, err, "the send with the workflows profile failed: "+err.Error(), refusal)
	}
	return b.settleStagingPush(ctx, s, push, answer, err)
}

func (b *Bot) settleStagingPush(ctx context.Context, s Staging, push StagingPush, answer conflicts.StageAnswer, err error) (bool, error) {
	if refused, ok := errors.AsType[*conflicts.WorkflowsRefusedError](err); ok {
		b.log().WarnContext(ctx, "dispatch: merge bot: GitHub refused the staging push with the workflows profile",
			"repo", s.Repo, "staging", s.ID, "ref", push.Ref, "refusal", refused.Detail)
		return b.endWorkflowsRefused(ctx, s, "GitHub refused the staging push with the workflows profile: "+refused.Detail)
	}
	if err != nil {
		return b.stagingWorkerError(ctx, s, err)
	}
	if answer.Changed {
		return b.endStaging(ctx, s, push.N, push.Run, StagingBuildChanged, nil, nil)
	}
	if unconfirmedPush(s, answer) {
		return false, errUnconfirmedStagingPush
	}
	return stagingCAS(b.recordPushSent(ctx, s, push))
}

var errUnconfirmedStagingPush = errors.New("staging worker did not confirm the intended SHA push")

var errUnrecordedStagingSend = errors.New("the staging push reached its ref, but the bot could not record it as sent")

func (b *Bot) recordPushSent(ctx context.Context, s Staging, push StagingPush) (bool, error) {
	recorded, err := b.Stagings.MarkPushSent(ctx, s.Repo, s.ID, push.N)
	if err != nil {
		return false, fmt.Errorf("%w: %w", errUnrecordedStagingSend, err)
	}
	return recorded, nil
}

func unconfirmedPush(s Staging, answer conflicts.StageAnswer) bool {
	return !answer.Changed && (!answer.Pushed || answer.SHA != s.SHA)
}

func (b *Bot) workflowsRetryLater(ctx context.Context, s Staging, push StagingPush, dbNow time.Time, err error, last, refusal string) (bool, error) {
	if stagingStallReason(s, dbNow) == "" {
		return false, err
	}
	if sent, moved, sentErr := b.sentPastBudget(ctx, s, push, last, "refusal", refusal); sent {
		return moved, sentErr
	}
	return b.endWorkflowsRefused(ctx, s, "workflows push not sent within its 30-minute send budget: "+last+"; GitHub had refused the plain push: "+refusal)
}

func (b *Bot) sentPastBudget(ctx context.Context, s Staging, push StagingPush, last string, attrs ...any) (sent, moved bool, err error) {
	head, readErr := b.StagingGitHub.BranchHead(ctx, s.Repo, push.Ref)
	if readErr != nil || head != s.SHA {
		b.log().WarnContext(ctx, "dispatch: merge bot: the staging push was not sent within its 30-minute send budget",
			append([]any{"repo", s.Repo, "staging", s.ID, "ref", push.Ref, "last_error", last, "ref_head", head, "ref_read_error", readErr}, attrs...)...)
		return false, false, nil
	}
	recorded, err := b.recordPushSent(ctx, s, push)
	if recorded {
		b.log().WarnContext(ctx, "dispatch: merge bot: the staging push's ref holds the staged commit though no send was confirmed; the push is recorded as sent",
			"repo", s.Repo, "staging", s.ID, "ref", push.Ref, "last_error", last)
	}
	moved, err = stagingCAS(recorded, err)
	return true, moved, err
}

func (b *Bot) endWorkflowsRefused(ctx context.Context, s Staging, reason string) (bool, error) {
	ended, err := b.Stagings.EndWorkflowsRefusedStaging(ctx, s.Repo, s.ID, s.Progress(), strings.ToValidUTF8(strings.ReplaceAll(reason, "\x00", ""), "\uFFFD"), b.endMode(s))
	b.retireBuild(s, ended, err)
	return true, err
}
