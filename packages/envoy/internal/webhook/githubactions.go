package webhook

import (
	"slices"
)

// eventSource is why an event is among appEvents.
type eventSource string

const (
	// sourceLiveEvents is the events the App subscribes to, read live with
	// `gh api /apps/legion-envoy --jq .events` (testdata/legion-envoy-app-events.json).
	sourceLiveEvents eventSource = "the App's live events"
	// sourceEveryApp is the events GitHub sends every App, whatever it subscribes to.
	sourceEveryApp eventSource = "the events GitHub sends every App"
	// sourceApprovedSpec is an event an approved spec subscribes the App to, named beside its entry.
	sourceApprovedSpec eventSource = "an approved spec that subscribes the App to it"
)

// appEvent is one event of appEvents: its name, why it is among them, and every action
// octokit/webhooks' schema names for it at the pinned commit
// aa80c24a3f55354465b8b1438d33dd5602956d0d (testdata/octokit-webhooks-aa80c24a-actions.json).
// An event's actions are the names of its files
// payload-schemas/api.github.com/<event>/<action>.schema.json, and an event whose directory holds
// only event.schema.json has none.
type appEvent struct {
	name    string
	source  eventSource
	actions []string
}

// appEvents is the action list: the union of the GitHub events the App's webhook delivers and the
// events an approved spec subscribes the App to, each with its source and its actions. The
// `action` label of envoy_webhook_deliveries_total takes its values from it (actionOf), and a
// corpus of webhook deliveries that takes its mix of events and actions from it reads the same
// source as the label. TestTheActionListHoldsEveryActionTheSchemaNamesForEachAppEvent holds it
// to the schema's files and the App's live events.
var appEvents = []appEvent{
	{"check_run", sourceLiveEvents, []string{"completed", "created", "requested_action", "rerequested"}},
	{"check_suite", sourceLiveEvents, []string{"completed", "requested", "rerequested"}},
	{"issues", sourceLiveEvents, []string{"assigned", "closed", "deleted", "demilestoned", "edited", "labeled", "locked", "milestoned",
		"opened", "pinned", "reopened", "transferred", "unassigned", "unlabeled", "unlocked", "unpinned"}},
	{"issue_comment", sourceLiveEvents, []string{"created", "deleted", "edited"}},
	{"merge_group", sourceLiveEvents, []string{"checks_requested", "destroyed"}},
	{"pull_request", sourceLiveEvents, []string{"assigned", "auto_merge_disabled", "auto_merge_enabled", "closed", "converted_to_draft",
		"demilestoned", "dequeued", "edited", "enqueued", "labeled", "locked", "milestoned", "opened", "ready_for_review", "reopened",
		"review_request_removed", "review_requested", "synchronize", "unassigned", "unlabeled", "unlocked"}},
	{"pull_request_review", sourceLiveEvents, []string{"dismissed", "edited", "submitted"}},
	{"pull_request_review_comment", sourceLiveEvents, []string{"created", "deleted", "edited"}},
	{"push", sourceLiveEvents, nil},
	{"repository", sourceLiveEvents, []string{"archived", "created", "deleted", "edited", "privatized", "publicized", "renamed",
		"transferred", "unarchived"}},
	{"status", sourceLiveEvents, nil},
	{"workflow_run", sourceLiveEvents, []string{"completed", "in_progress", "requested"}},
	{"installation", sourceEveryApp, []string{"created", "deleted", "new_permissions_accepted", "suspend", "unsuspend"}},
	{"installation_repositories", sourceEveryApp, []string{"added", "removed"}},
	{"github_app_authorization", sourceEveryApp, []string{"revoked"}},
	{"ping", sourceEveryApp, nil},
	// An approved spec subscribes the App to workflow_job, outside the App's live events.
	{"workflow_job", sourceApprovedSpec, []string{"completed", "in_progress", "queued", "waiting"}},
}

// eventActions is each event of appEvents with its actions.
var eventActions = func() map[string][]string {
	actions := make(map[string][]string, len(appEvents))
	for _, event := range appEvents {
		actions[event.name] = event.actions
	}
	return actions
}()

// listedActions is every action the list holds for any event, each once, in order: the values the
// `action` label declares besides none.
func listedActions() []string {
	var actions []string
	for _, event := range appEvents {
		actions = append(actions, event.actions...)
	}
	slices.Sort(actions)
	return slices.Compact(actions)
}

// ListedActions is listedActions for a reader outside the package: the load harness's series
// comparison (loadtest/envoyload) declares the `action` values of envoy_webhook_deliveries_total
// from it. Each call builds a new slice, so a caller may keep or change it.
func ListedActions() []string {
	return listedActions()
}
