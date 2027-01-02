package store_test

import (
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/dispatchwire/events"
	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type eventRepoInventoryRule struct {
	kind           string
	sample         any
	explicitFields []string
	repoHandling   string
}

var repoCommitPRWords = map[string]bool{
	"repo": true, "repos": true, "repository": true, "repositories": true,
	"commit": true, "commits": true, "sha": true, "head": true,
	"pull": true, "pulls": true, "pr": true, "prs": true,
}

func jsonFieldNamesOfType(t reflect.Type, seen map[reflect.Type]bool) []string {
	for t.Kind() == reflect.Pointer || t.Kind() == reflect.Slice || t.Kind() == reflect.Array || t.Kind() == reflect.Map {
		t = t.Elem()
	}
	if t.Kind() != reflect.Struct || seen[t] {
		return nil
	}
	seen[t] = true
	var names []string
	for index := range t.NumField() {
		field := t.Field(index)
		if !field.IsExported() {
			continue
		}
		tag := field.Tag.Get("json")
		if tag == "-" {
			continue
		}
		name, _, _ := strings.Cut(tag, ",")
		if field.Anonymous && name == "" {
			names = append(names, jsonFieldNamesOfType(field.Type, seen)...)
			continue
		}
		if name == "" {
			name = field.Name
		}
		names = append(names, name)
		names = append(names, jsonFieldNamesOfType(field.Type, seen)...)
	}
	return names
}

func repoCommitPRFields(rule eventRepoInventoryRule) []string {
	var fields []string
	if rule.sample != nil {
		fields = append(fields, jsonFieldNamesOfType(reflect.TypeOf(rule.sample), map[reflect.Type]bool{})...)
	}
	fields = append(fields, rule.explicitFields...)
	var hits []string
	for _, field := range fields {
		for _, part := range strings.Split(strings.ToLower(field), "_") {
			if repoCommitPRWords[part] {
				hits = append(hits, field)
				break
			}
		}
	}
	slices.Sort(hits)
	return slices.Compact(hits)
}

var dispatchEventInventory = []eventRepoInventoryRule{
	{kind: "access_group.changed", sample: model.AccessGroupEventPayload{}},
	{kind: "architecture.sync_failed", explicitFields: []string{"repo", "branch", "error"}, repoHandling: "owned by its project (project_key); records a failed sync of that project's configured architecture source"},
	{kind: "architecture.synced", explicitFields: []string{"repo", "branch", "commit", "components"}, repoHandling: "owned by its project (project_key); records a sync of that project's configured architecture source"},
	{kind: "artifact.approved", sample: model.ArtifactReviewEventPayload{}},
	{kind: "artifact.changes_requested", sample: model.ArtifactReviewEventPayload{}},
	{kind: "artifact.created", sample: model.Artifact{}},
	{kind: "artifact.human_edited", sample: model.ArtifactHumanEditedEventPayload{}},
	{kind: "artifact.placed", sample: model.ArtifactPlacedEventPayload{}},
	{kind: "artifact.removed", sample: model.Artifact{}},
	{kind: "artifact.renamed", sample: model.Artifact{}},
	{kind: "artifact.restored", sample: model.Artifact{}},
	{kind: "artifact.version", sample: model.Version{}},
	{kind: "ask.anchor_refreshed", sample: model.AskEventPayload{}},
	{kind: "ask.answered", sample: model.AskAnsweredEventPayload{}},
	{kind: "ask.asked_of", sample: model.AskEventPayload{}},
	{kind: "ask.edited", sample: model.AskEditEventPayload{}},
	{kind: "ask.follower_added", sample: model.AskFollowerEventPayload{}},
	{kind: "ask.follower_removed", sample: model.AskFollowerEventPayload{}},
	{kind: "ask.handed_back", sample: model.AskEventPayload{}},
	{kind: "ask.opened", sample: model.AskEventPayload{}},
	{kind: "ask.resolved", sample: model.AskEventPayload{}},
	{kind: "ask.rewrite_failed", sample: model.AskRewriteEventPayload{}},
	{kind: "ask.rewriting", sample: model.AskRewriteEventPayload{}},
	{kind: "block.invalid", sample: model.BlockInvalidEventPayload{}},
	{kind: "block.repaired", sample: model.BlockRepairedEventPayload{}},
	{kind: "check.state_changed", sample: model.CheckStateChangedEventPayload{}, repoHandling: "owned by its issue (issue_key); the repository branch blanks hidden pull request numbers in pull_requests"},
	{kind: "check_in.changed", sample: model.CheckInChangedPayload{}},
	{kind: "check_in.reminded", sample: model.CheckInRemindedPayload{}},
	{kind: "child.added", explicitFields: []string{"child_key"}},
	{kind: "child.removed", explicitFields: []string{"child_key"}},
	{kind: "child.status", explicitFields: []string{"child_key", "from", "to"}},
	{kind: "comment.accepted", sample: model.CommentAcceptedEventPayload{}},
	{kind: "comment.anchor_refreshed", sample: model.CommentEventPayload{}},
	{kind: "comment.answered", sample: model.CommentEventPayload{}},
	{kind: "comment.created", sample: model.CommentEventPayload{}},
	{kind: "comment.deleted", sample: model.CommentEventPayload{}},
	{kind: "comment.delivery", sample: model.CommentDeliveryEventPayload{}},
	{kind: "comment.edited", sample: model.CommentEventPayload{}},
	{kind: "comment.reopened", sample: model.CommentEventPayload{}},
	{kind: "comment.resolved", sample: model.CommentEventPayload{}},
	{kind: "comment.withdrawn", sample: model.CommentWithdrawnEventPayload{}},
	{kind: "comment.written", sample: model.CommentWrittenEventPayload{}},
	{kind: "controller.feed", sample: model.ControllerFeedEventPayload{}},
	{kind: "decision.kept", explicitFields: []string{"artifact_id", "block_id", "text_sha256", "changed_version", "kept_by", "kept_at"}},
	{kind: "deploy.recorded", sample: model.DeployRecordedEventPayload{}, repoHandling: "repository row-security branch owns this event until merged: follows its issue and the deploys row"},
	{kind: model.DeployWrittenEventType, sample: model.Deploy{}, repoHandling: "repository row-security branch owns this event until merged: follows the deploys row"},
	{kind: "document.retired", sample: model.DocumentRetiredEventPayload{}},
	{kind: "folder.created", sample: model.FolderCreatedEventPayload{}},
	{kind: "folder.moved", sample: model.FolderMovedEventPayload{}},
	{kind: "folder.removed", sample: model.FolderRemovedEventPayload{}},
	{kind: "folder.renamed", sample: model.FolderRenamedEventPayload{}},
	{kind: "github_repository.invalidated", sample: events.GitHubRepositoryInvalidatedEventPayload{}, repoHandling: "does not follow a repository row; holds only GitHub numeric repository_ids and every_repository flag and copies no row"},
	{kind: "handoff.recorded", sample: model.HandoffRecordedEventPayload{}},
	{kind: "issue.claimed", sample: model.IssueClaimEventPayload{}, repoHandling: "owned by its issue (issue_key); repo and resolved_repo are the issue's own configured repository name strings, not copied repository rows"},
	{kind: "issue.closed", sample: model.IssueEventPayload{}, repoHandling: "owned by its issue (issue_key); repo and resolved_repo are the issue's own configured repository name strings, not copied repository rows"},
	{kind: "issue.created", sample: model.IssueEventPayload{}, repoHandling: "owned by its issue (issue_key); repo and resolved_repo are the issue's own configured repository name strings, not copied repository rows"},
	{kind: "issue.deployed", sample: model.IssueDeployedEventPayload{}, repoHandling: "repository row-security branch owns this event until merged: follows its issue and the pull request"},
	{kind: "issue.eligibility_changed", sample: model.IssueEligibilityChangedEventPayload{}},
	{kind: "issue.pull_request_attribution_changed", sample: model.IssuePullRequestAttributionEventPayload{}, repoHandling: "repository row-security branch owns this event until merged: follows its issue and the pull request"},
	{kind: "issue.pull_request_closed", sample: model.IssuePullRequestClosedEventPayload{}, repoHandling: "repository row-security branch owns this event until merged: follows its issue and the pull request"},
	{kind: "issue.released", sample: model.IssueClaimEventPayload{}, repoHandling: "owned by its issue (issue_key); repo and resolved_repo are the issue's own configured repository name strings, not copied repository rows"},
	{kind: "issue.role_failed", sample: model.IssueRoleFailedEventPayload{}},
	{kind: "issue.role_holders_changed", explicitFields: []string{"key", "holders", "previous_holders"}},
	{kind: contracts.DispatchIssueStopped, explicitFields: []string{contracts.DispatchStopByField, contracts.DispatchStopBySeqField, contracts.DispatchStopCauseField}},
	{kind: "issue.updated", sample: model.IssueEventPayload{}, repoHandling: "owned by its issue (issue_key); repo and resolved_repo are the issue's own configured repository name strings, not copied repository rows"},
	{kind: "merge_bot.group_recorded", explicitFields: []string{"repo", "group", "judgement", "pass_at", "mode", "members", "waits"}, repoHandling: "repository row-security branch owns this event until merged: follows the merge_bot_groups row and its pull requests"},
	{kind: "merge_window.stack_lending_changed", explicitFields: []string{"repo", "pass", "pass_at", "lending"}, repoHandling: "repository row-security branch owns this event until merged: follows its repository and the named pull requests in lending"},
	{kind: "message.accepted", sample: model.MessageAcceptedEventPayload{}},
	{kind: "message.answered", sample: model.MessageEventPayload{}},
	{kind: "message.created", sample: model.MessageEventPayload{}},
	{kind: "message.deleted", sample: model.MessageEventPayload{}},
	{kind: "message.delivery", sample: model.MessageDeliveryEventPayload{}},
	{kind: "message.edited", sample: model.MessageEventPayload{}},
	{kind: "message.withdrawn", sample: model.MessageWithdrawnEventPayload{}},
	{kind: model.MilestoneRecordedEventType, sample: model.MilestoneRecordedEventPayload{}},
	{kind: "node.changed", sample: model.NodeChangedEventPayload{}},
	{kind: "plan.recorded", sample: model.PlanRecordedEventPayload{}, repoHandling: "owned by its issue (issue_key); a task's repository and pull_request are those of the issue's own work, and event_visibility.go leaves out each need, child and input of a hidden issue"},
	{kind: "priority.updated", sample: model.PriorityEventPayload{}},
	{kind: "project.access_changed", sample: model.ProjectAccessEventPayload{}},
	{kind: "project.controller_changed", explicitFields: []string{"previous_session", "session", "written_at"}},
	{kind: "project.created", sample: model.ProjectCreatedPayload{}, repoHandling: "owned by its project (project_key); default_repo is the project's own setting string, not a copied repository row"},
	{kind: "project.updated", sample: model.Project{}, repoHandling: "owned by its project (project_key); default_repo is the project's own setting string, not a copied repository row"},
	{kind: "pull_request.finalized", sample: model.PullRequestFinalizedEventPayload{}, repoHandling: "owned by its issue (issue_key); records the end of the pull request that carries that issue's work"},
	{kind: "references.published", sample: model.ReferencesPublishedEventPayload{}},
	{kind: "result.recorded", sample: model.CheckResultEventPayload{}, repoHandling: "owned by the check's issue (issue_key); commit_sha is the attested commit hash on the check result, not a copied repository row"},
	{kind: "result.retracted", sample: model.CheckResultRetractedEventPayload{}, repoHandling: "owned by the check's issue (issue_key); commit_sha is the retracted check result's commit hash, not a copied repository row"},
	{kind: "result.superseded", explicitFields: []string{"result_id", "supersedes", "check_block_id", "commit_sha"}, repoHandling: "follows its issue and both results via RowSecurityClasses[events]; commit_sha is the later result's commit hash, not a copied repository row"},
	{kind: "role.undelivered", sample: model.RoleUndeliveredEventPayload{}},
	{kind: "settings.architecture_source.updated", sample: model.ArchitectureSource{}, explicitFields: []string{"source", "deleted"}, repoHandling: "owned by its project (project_key); records that project's own architecture source configuration"},
	{kind: "settings.project_default_assignee.updated", explicitFields: []string{"project", "assignee", "thread_logins"}},
	{kind: "settings.repo_project.updated", explicitFields: []string{"mapping", "repo", "project", "default", "renamed_to", "deleted"}, repoHandling: "owned by its project (project_key); records that project's own repository mapping configuration"},
	{kind: "settings.spec_source.updated", explicitFields: []string{"source", "repo", "branch", "enabled", "deleted"}, repoHandling: "owned by its project (project_key); records that project's own spec source configuration"},
	{kind: "step.recorded", sample: model.StepRecordedEventPayload{}, repoHandling: "follows its issue via RowSecurityClasses[events] parent; event_visibility.go blanks unreadable pull_request to null via one delivery_pull_requests query per page while keeping repo and commit SHAs"},
	{kind: "subscription.remove_requested", explicitFields: []string{"session_id", "subject"}},
	{kind: "subscription.removed", explicitFields: []string{"session_id", "subject"}},
	{kind: "suggestion.accepted", sample: model.CommentEventPayload{}},
	{kind: "suggestion.rejected", sample: model.CommentEventPayload{}},
	{kind: "thread.follower_added", sample: model.ThreadFollowerEventPayload{}},
	{kind: "thread.follower_removed", sample: model.ThreadFollowerEventPayload{}},
	{kind: "user_agent_state.updated", sample: model.UserAgentStateEventPayload{}},
	{kind: "user_state.updated", explicitFields: []string{"login", "state", "changed"}},
	{kind: "user_thread_state.updated", sample: model.UserThreadStateEventPayload{}},
	{kind: "workflow.report.accepted", sample: report.Wake{}},
	{kind: report.TaskChangedEvent, sample: report.TaskChanged{}},
	{kind: report.TaskGitHubReadinessChangedEvent, sample: report.TaskGitHubReadinessWake{}, repoHandling: "owned by its issue (issue_key); names the pull request that the issue's own task watches"},
	{kind: "workflow.wait.acknowledged", explicitFields: []string{"wait_id", "disposition", "answer_event_id", "deadline_event_id"}},
	{kind: "workflow.wait.declared", explicitFields: []string{"wait_id", "ask_id", "ask_revision", "deadline"}},
}

func validateEventRepoInventory(eventTypes []string, entries []eventRepoInventoryRule) []string {
	var problems []string
	inventory := make(map[string]eventRepoInventoryRule, len(entries))
	for _, entry := range entries {
		if _, dup := inventory[entry.kind]; dup {
			problems = append(problems, "duplicate dispatchEventInventory entry for "+entry.kind)
			continue
		}
		inventory[entry.kind] = entry
	}
	for _, kind := range eventTypes {
		rule, ok := inventory[kind]
		if !ok {
			problems = append(problems, "event type "+kind+" in contracts.DispatchEventTypes is missing from dispatchEventInventory")
			continue
		}
		hits := repoCommitPRFields(rule)
		if len(hits) > 0 && strings.TrimSpace(rule.repoHandling) == "" {
			problems = append(problems, fmt.Sprintf("event type %s carries repository/commit/PR fields %v without stating how it follows them", kind, hits))
		}
		if len(hits) == 0 && strings.TrimSpace(rule.repoHandling) != "" {
			problems = append(problems, fmt.Sprintf("event type %s states repoHandling despite carrying no repository/commit/PR fields", kind))
		}
	}
	for kind := range inventory {
		if !slices.Contains(eventTypes, kind) {
			problems = append(problems, "dispatchEventInventory lists unknown event type "+kind)
		}
	}
	slices.Sort(problems)
	return problems
}

func TestEveryRepositoryCommitOrPullRequestEventDeclaresHowItFollowsItsRow(t *testing.T) {
	t.Parallel()
	if problems := validateEventRepoInventory(contracts.DispatchEventTypes, dispatchEventInventory); len(problems) != 0 {
		t.Fatalf("event repository/commit/PR inventory violations:\n%s", strings.Join(problems, "\n"))
	}

	withNewType := append(slices.Clone(contracts.DispatchEventTypes), "repository.undeclared")
	if problems := validateEventRepoInventory(withNewType, dispatchEventInventory); len(problems) == 0 {
		t.Fatal("control failed: undeclared event type was accepted")
	}

	type syntheticRepoPayload struct {
		Repo        string `json:"repo"`
		PullRequest int    `json:"pull_request"`
	}
	badInventory := slices.Clone(dispatchEventInventory)
	for index, entry := range badInventory {
		if entry.kind == "priority.updated" {
			badInventory[index] = eventRepoInventoryRule{kind: "priority.updated", sample: syntheticRepoPayload{}}
		}
	}
	if problems := validateEventRepoInventory(contracts.DispatchEventTypes, badInventory); len(problems) == 0 {
		t.Fatal("control failed: payload carrying repo and pull_request without repoHandling was accepted")
	}
}
