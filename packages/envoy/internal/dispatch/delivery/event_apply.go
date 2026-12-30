package delivery

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"
)

// eventApply does what a GitHub event asks of the database outside the merge window. Its methods
// return every failure and log none, since settle decides what becomes of the event.
type eventApply struct {
	pullRequestWriter
	pushes PushImports
}

func (in *Intake) eventApply() eventApply {
	return eventApply{pullRequestWriter: in.pullRequestWriter(), pushes: in.pushes}
}

// settingsUse says what the work of a kind needs of the delivery settings. A pass of the reconcile
// replays each kind by it.
type settingsUse int

const (
	// settingsUnused: replayed before the pass reads the settings.
	settingsUnused settingsUse = iota
	// settingsForTimeline: replayed without the settings, and then again with them for the timeline's
	// rows, where they are stored.
	settingsForTimeline
	// settingsRequired: replayed only with the settings.
	settingsRequired
)

type keptKind struct {
	part     eventPart
	apply    func(a eventApply, ctx context.Context, settings *DeliverySettings, payload map[string]string) (wrote bool, failures []error)
	settings settingsUse
}

// keptKinds holds each kind of event whose work delivery_owed_envelopes can keep. The intake applies
// these kinds from this table, and the reconcile replays them from it.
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

func (a eventApply) pullRequest(ctx context.Context, settings *DeliverySettings, payload map[string]string) (wrote bool, failures []error) {
	repo := payload["repo"]
	number, err := strconv.Atoi(payload["number"])
	if err != nil {
		return false, []error{fmt.Errorf("%w: the number of a pull request of %s: %w", errMalformedPayload, repo, err)}
	}
	if payload["action"] == "edited" && payload["merged"] == "true" {
		if err := ForgetAttributionInputs(ctx, a.pool, repo, number); err != nil {
			return false, []error{markHeadNotStored(err)}
		}
	}
	messages, err := a.recordPullRequestHead(ctx, payload, number)
	if err != nil {
		failures = append(failures, err)
	}
	if payload["action"] != "closed" || fencedOut(ctx) {
		return false, failures
	}
	if settings != nil && payload["merged"] == "true" {
		wrote, err = a.attributor.storeMergedDelivery(ctx, a.clock, a.pool, a.github, *settings, payload, number, messages)
		if err != nil {
			failures = append(failures, deployRepositoryError(err, repo, *settings))
		}
	}
	// An earlier read can have stored the merged head that this event could not store.
	if !fencedOut(ctx) {
		if err := a.keepMergedHeadCI(ctx, repo, number, payload["head_sha"], mergedHeadSourceMerge); err != nil {
			failures = append(failures, err)
		}
	}
	return wrote, failures
}

func (a eventApply) push(ctx context.Context, _ *DeliverySettings, payload map[string]string) (wrote bool, failures []error) {
	branch, isBranch := strings.CutPrefix(payload["ref"], "refs/heads/")
	if !isBranch {
		return false, nil
	}
	repo := payload["repo"]
	left, err := a.attributor.LeaveClosedHeadsUnread(ctx, a.pool, repo, branch, payload["after"], payload["head_subject"])
	switch {
	case err != nil:
		failures = append(failures, err)
	case left > 0:
		a.log.Info("dispatch delivery: a push left open pull request heads unread: their close or merge may not have reached Dispatch",
			"repo", repo, "branch", branch, "heads", left)
	}
	if a.pushes != nil {
		if err := a.pushes.Pushed(ctx, repo, branch); err != nil {
			failures = append(failures, fmt.Errorf("hand the push of %s of %s to the architecture importer: %w", branch, repo, err))
		}
	}
	return false, failures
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
