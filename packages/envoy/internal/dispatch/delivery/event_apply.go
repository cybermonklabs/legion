package delivery

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
)

type eventApply struct {
	pullRequestWriter
	pushes PushImports
	// handOff is the context a push's source hand-off starts its own deadline from: the intake's
	// hold, without the message's deadline. A nil one starts it from the apply's own context, as the
	// reconcile's replay does.
	handOff context.Context
}

func (in *Intake) eventApply() eventApply {
	return eventApply{pullRequestWriter: in.pullRequestWriter(), pushes: in.pushes}
}

type settingsUse int

const (
	settingsUnused settingsUse = iota
	settingsForTimeline
	settingsRequired
)

type keptKind struct {
	part     eventPart
	apply    func(a eventApply, ctx context.Context, settings *DeliverySettings, payload map[string]string) (wrote bool, failures []error)
	settings settingsUse
}

var keptKinds = map[string]keptKind{
	"pr":       {partPullRequest, eventApply.pullRequest, settingsForTimeline},
	"push":     {partPush, eventApply.push, settingsUnused},
	"checks":   {partChecks, eventApply.settlement, settingsUnused},
	"workflow": {partDeployRun, eventApply.workflowRun, settingsRequired},
}

func kindsThatUse(uses ...settingsUse) (kinds []string) {
	for kind, work := range keptKinds {
		if slices.Contains(uses, work.settings) {
			kinds = append(kinds, kind)
		}
	}
	return kinds
}

func isMerge(payload map[string]string) bool {
	return payload["action"] == "closed" && payload["merged"] == "true"
}

func (a eventApply) pullRequest(ctx context.Context, settings *DeliverySettings, payload map[string]string) (wrote bool, failures []error) {
	repo := payload["repo"]
	number, err := strconv.Atoi(payload["number"])
	if err != nil {
		return false, []error{fmt.Errorf("%w: the number of a pull request of %s: %w", errMalformedPayload, repo, err)}
	}
	if payload["action"] == "edited" && payload["merged"] == "true" {
		if err := ForgetAttributionInputs(ctx, a.pool, repo, number); err != nil {
			return false, []error{err}
		}
	}
	messages, err := a.recordPullRequestHead(ctx, payload, number)
	if err != nil {
		failures = append(failures, err)
	}
	if payload["action"] != "closed" || fencedOut(ctx) {
		return false, failures
	}
	if settings != nil && isMerge(payload) {
		wrote, err = a.attributor.storeMergedDelivery(ctx, a.clock, a.pool, a.github, *settings, payload, number, messages)
		if err != nil {
			failures = append(failures, deployRepositoryError(err, repo, *settings))
		}
	}
	if !fencedOut(ctx) {
		if err := a.keepMergedHeadCI(ctx, repo, number, payload["head_sha"], mergedHeadSourceMerge); err != nil {
			failures = append(failures, err)
		}
	}
	return wrote, failures
}

// push applies a push of a branch in two fenced transactions. The first is the lost-close check
// (LeaveClosedHeadsUnread), which claims its own effect (effectPushLostClose), so a repeat of the
// push writes it once. The second hands the push to the architecture importer (PushImports) in the
// transaction that claims the hand-off (effectPushHandOff), and starts the import only once that
// transaction commits, so a push whose hand-off committed starts no import and makes no GitHub
// request when it comes back or the reconcile replays it. The hand-off runs whether or not the
// lost-close write failed, under its own deadline (pushSourceTimeout) from handOff, so a lost-close
// write that used up the message's deadline does not stop it. Each write that failed is one of the
// push's failures, which settle hands back or keeps (fateOf); a repeat retries only the write whose
// claim did not commit. A push with no delivery ID claims neither effect.
//
// A process that stops after the commit and before the import runs, and an import that fails,
// leave the sources marked: the importer's five-minute pass reads a source whose mark no import
// covered. An import that records a refusal of a source's notes clears the mark, as one that
// succeeds does, so the pass leaves that source until its next push or a person's sync, a limit.
func (a eventApply) push(ctx context.Context, _ *DeliverySettings, payload map[string]string) (wrote bool, failures []error) {
	branch, isBranch := strings.CutPrefix(payload["ref"], "refs/heads/")
	if !isBranch {
		return false, nil
	}
	repo, after, subject := payload["repo"], payload["after"], payload["head_subject"]
	if commitid.Zero(after) || pushMergedNumber(subject) != 0 {
		left, err := a.recordPushLostClose(ctx, repo, branch, after, subject)
		switch {
		case errors.Is(err, duty.ErrFenced):
			return false, []error{fmt.Errorf("%w: %w", errPushNotHandedOver, err)}
		case err != nil:
			failures = append(failures, err)
		case left > 0:
			a.log.Info("dispatch delivery: a push left open pull request heads unread: their close or merge may not have reached Dispatch",
				"repo", repo, "branch", branch, "heads", left)
		}
	}
	if err := a.handPushOff(ctx, repo, branch); err != nil {
		failures = append(failures, fmt.Errorf("hand the push of %s of %s to the architecture importer: %w", branch, repo, err))
	}
	return false, failures
}

func (a eventApply) recordPushLostClose(ctx context.Context, repo, branch, after, subject string) (int64, error) {
	tx, err := beginWindowWrite(ctx, a.pool)
	if err != nil {
		return 0, err
	}
	defer rollbackOnItsOwnContext(ctx, tx)
	if claimed, err := claimEffect(ctx, tx, effectPushLostClose); err != nil || !claimed {
		return 0, err
	}
	left, err := a.attributor.LeaveClosedHeadsUnread(ctx, tx, repo, branch, after, subject)
	if err != nil {
		return 0, err
	}
	return left, tx.Commit(ctx)
}

func (a eventApply) handPushOff(ctx context.Context, repo, branch string) error {
	source := ctx
	if a.handOff != nil {
		source = a.handOff
	}
	ctx, cancel := context.WithTimeout(source, pushSourceTimeout)
	defer cancel()
	tx, err := beginWindowWrite(ctx, a.pool)
	if err != nil {
		return fmt.Errorf("%w: begin its transaction: %w", errPushNotHandedOver, err)
	}
	defer rollbackOnItsOwnContext(ctx, tx)
	if claimed, err := claimEffect(ctx, tx, effectPushHandOff); err != nil {
		return fmt.Errorf("%w: claim its delivery: %w", errPushNotHandedOver, err)
	} else if !claimed {
		a.log.Info("dispatch delivery: a push's delivery was applied before",
			"delivery_guid", deliveryIDOf(ctx), "repo", repo, "branch", branch)
		return nil
	}
	var start func()
	if a.pushes != nil {
		if start, err = a.pushes.Pushed(ctx, tx, repo, branch); err != nil {
			return fmt.Errorf("%w: %w", errPushNotHandedOver, err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("%w: commit its hand-off: %w", errPushNotHandedOver, err)
	}
	if start != nil {
		start()
	}
	return nil
}

var settledPullRequestOwed = recordedPullRequestOwed("true")

func (a eventApply) settlement(ctx context.Context, _ *DeliverySettings, payload map[string]string) (wrote bool, failures []error) {
	repo := payload["repo"]
	number, err := strconv.Atoi(payload["number"])
	if err != nil {
		return false, []error{fmt.Errorf("%w: the number of a settled pull request of %s: %w", errMalformedPayload, repo, err)}
	}
	if _, err := a.pool.Exec(ctx, settledPullRequestOwed, repo, number); err != nil {
		failures = append(failures, fmt.Errorf("mark the check states of the issues that hold %s#%d as owed: %w", repo, number, err))
	}
	marked := time.Now()
	if err := a.keepMergedHeadCI(ctx, repo, number, payload["sha"], mergedHeadSourceSettlement); err != nil {
		failures = append(failures, err)
	}
	if len(failures) == 0 {
		projectionCommitted(ctx, projectionCheckStatesOwed, marked)
	}
	return false, failures
}

func (a eventApply) workflowRun(ctx context.Context, settings *DeliverySettings, payload map[string]string) (wrote bool, failures []error) {
	if settings == nil || !strings.EqualFold(payload["repo"], settings.DeployRepo) {
		return false, nil
	}
	var err error
	switch path := payload["path"]; {
	case workflowPathIs(path, settings.DeployWorkflowPath):
		wrote, err = storeWorkflowDelivery(ctx, a.clock, a.pool, a.github, *settings, DeliveryRunKindDeploy, payload)
	case workflowPathIs(path, settings.PRChecksWorkflowPath):
		_, err = storeWorkflowDelivery(ctx, a.clock, a.pool, a.github, *settings, DeliveryRunKindPRChecks, payload)
	}
	if err != nil {
		failures = append(failures, deployRepositoryError(err, settings.DeployRepo, *settings))
	}
	return wrote, failures
}
