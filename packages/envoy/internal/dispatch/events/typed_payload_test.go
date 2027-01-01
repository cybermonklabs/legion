package events

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

func TestAppendRefusesMapForDeclaredPayload(t *testing.T) {
	t.Parallel()
	broker := NewBroker()
	for _, kind := range []string{
		"access_group.changed", "architecture.sync_failed", "architecture.synced", "ask.anchor_refreshed", "ask.answered",
		"ask.asked_of", "ask.edited", "ask.follower_added", "ask.follower_removed", "ask.handed_back", "ask.opened",
		"ask.resolved", "ask.rewrite_failed", "ask.rewriting", "deploy.recorded", "deploy.written",
		"github_repository.invalidated", "merge_bot.group_recorded", "merge_window.stack_lending_changed",
		"priority.updated", "project.access_changed", "project.controller_changed", "project.created", "project.updated",
		"settings.architecture_source.updated", "settings.project_default_assignee.updated",
		"settings.repo_project.updated", "settings.spec_source.updated", "subscription.remove_requested",
		"subscription.removed", "user_agent_state.updated", "user_state.updated", "user_thread_state.updated",
	} {
		var batch store.WriteBatch
		err := broker.QueueAppendWithLogins(&batch, model.Event{IssueKey: new("TEST-1"), Type: kind, Payload: map[string]any{"repo": "acme/widgets"}}, nil, func(model.Event) {})
		if err == nil {
			t.Errorf("append accepted a map for the declared payload of %s", kind)
		}
	}
}
