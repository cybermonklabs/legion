package store_test

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/prclose"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/testcheckout"
)

type ownerlessEventRule struct {
	payloadType        string
	eventTypes         []string
	placement          string
	conditionSubstring string
	fullMemberReason   string
}

// ownerlessEventInventory accounts for every ownerless payload case accepted by eventOwnerKey and
// agentEventSessionID in internal/dispatch/events/broker.go.
var ownerlessEventInventory = []ownerlessEventRule{
	{
		payloadType:      "model.PriorityEventPayload",
		eventTypes:       []string{"priority.updated"},
		fullMemberReason: "priorities belong to no project and the payload carries only priority id and change verb; every full member may read it",
	},
	{
		payloadType:      "model.AccessGroupEventPayload",
		eventTypes:       []string{"access_group.changed"},
		fullMemberReason: "access groups are deployment-wide names carrying only group name and change verb; every full member may read it",
	},
	{
		payloadType:        "model.ReferencesPublishedEventPayload",
		eventTypes:         []string{"references.published"},
		placement:          "artifact_versions",
		conditionSubstring: "t.type = 'references.published'",
	},
	{
		payloadType:      "model.GitHubRepositoryInvalidatedEventPayload",
		eventTypes:       []string{"github_repository.invalidated"},
		fullMemberReason: "carries only GitHub numeric repository_ids and every_repository flag and copies no row; every full member may read it",
	},
	{
		payloadType:        "model.StepRecordedEventPayload",
		eventTypes:         []string{"step.recorded"},
		placement:          "issues",
		conditionSubstring: "t.type in ('step.recorded', 'plan.recorded') and p.key = t.payload ->> 'issue'",
	},
	{
		payloadType:        "model.PlanRecordedEventPayload",
		eventTypes:         []string{"plan.recorded"},
		placement:          "issues",
		conditionSubstring: "t.type in ('step.recorded', 'plan.recorded') and p.key = t.payload ->> 'issue'",
	},
	{
		payloadType:        "model.Message",
		eventTypes:         []string{"message.created", "message.answered", "message.edited", "message.deleted"},
		placement:          "messages",
		conditionSubstring: "t.type like 'message.%'",
	},
	{
		payloadType:        "model.MessageEventPayload",
		eventTypes:         []string{"message.created", "message.answered", "message.edited", "message.deleted"},
		placement:          "messages",
		conditionSubstring: "t.type like 'message.%'",
	},
	{
		payloadType:        "model.MessageDeliveryEventPayload",
		eventTypes:         []string{"message.delivery"},
		placement:          "messages",
		conditionSubstring: "t.type like 'message.%'",
	},
	{
		payloadType:        "model.MessageAcceptedEventPayload",
		eventTypes:         []string{"message.accepted"},
		placement:          "messages",
		conditionSubstring: "t.type like 'message.%'",
	},
	{
		payloadType:        "model.MessageWithdrawnEventPayload",
		eventTypes:         []string{"message.withdrawn"},
		placement:          "messages",
		conditionSubstring: "t.type like 'message.%'",
	},
	{
		payloadType:        "model.UserAgentStateEventPayload",
		eventTypes:         []string{"user_agent_state.updated"},
		placement:          "agent_sessions",
		conditionSubstring: "t.type = 'user_agent_state.updated' and p.id = (t.payload ->> 'session_id')",
	},
}

func brokerOwnerlessPayloadTypes(t *testing.T, brokerPath string) []string {
	t.Helper()
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, brokerPath, nil, 0)
	if err != nil {
		t.Fatalf("parse %s: %v", brokerPath, err)
	}
	var types []string
	var formatExpr func(ast.Expr) string
	formatExpr = func(expr ast.Expr) string {
		switch node := expr.(type) {
		case *ast.Ident:
			return node.Name
		case *ast.SelectorExpr:
			return formatExpr(node.X) + "." + node.Sel.Name
		case *ast.StarExpr:
			return "*" + formatExpr(node.X)
		default:
			return fmt.Sprintf("%T", expr)
		}
	}
	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || (fn.Name.Name != "eventOwnerKey" && fn.Name.Name != "agentEventSessionID") {
			continue
		}
		ast.Inspect(fn.Body, func(node ast.Node) bool {
			ts, ok := node.(*ast.TypeSwitchStmt)
			if !ok {
				return true
			}
			for _, stmt := range ts.Body.List {
				clause, ok := stmt.(*ast.CaseClause)
				if !ok {
					continue
				}
				for _, expr := range clause.List {
					types = append(types, formatExpr(expr))
				}
			}
			return true
		})
	}
	slices.Sort(types)
	return slices.Compact(types)
}

func validateOwnerlessInventory(brokerTypes []string, rules []ownerlessEventRule, eventsClass store.RowSecurityTable) []string {
	var problems []string
	byPayload := make(map[string]ownerlessEventRule, len(rules))
	for _, rule := range rules {
		if _, dup := byPayload[rule.payloadType]; dup {
			problems = append(problems, "duplicate ownerless rule for "+rule.payloadType)
			continue
		}
		byPayload[rule.payloadType] = rule
		if len(rule.eventTypes) == 0 {
			problems = append(problems, rule.payloadType+" names no event types")
		}
		for _, kind := range rule.eventTypes {
			if !slices.Contains(contracts.DispatchEventTypes, kind) {
				problems = append(problems, rule.payloadType+" names unknown event type "+kind)
			}
		}
		hasPlacement := rule.placement != ""
		hasReason := rule.fullMemberReason != ""
		if hasPlacement == hasReason {
			problems = append(problems, rule.payloadType+" must state either placement or fullMemberReason")
		}
		if hasPlacement {
			edges := slices.Concat(eventsClass.Parents, eventsClass.Targets)
			matched := slices.ContainsFunc(edges, func(edge store.RowSecurityParent) bool {
				return edge.Table == rule.placement && strings.Contains(edge.On, rule.conditionSubstring)
			})
			if !matched {
				problems = append(problems, fmt.Sprintf("%s claims placement via %s (%q) absent from RowSecurityClasses[events]", rule.payloadType, rule.placement, rule.conditionSubstring))
			}
		}
	}
	for _, payloadType := range brokerTypes {
		if _, ok := byPayload[payloadType]; !ok {
			problems = append(problems, "ownerless payload type "+payloadType+" in events/broker.go has no entry in ownerlessEventInventory")
		}
	}
	for payloadType := range byPayload {
		if !slices.Contains(brokerTypes, payloadType) {
			problems = append(problems, "ownerlessEventInventory lists "+payloadType+" which is not in events/broker.go")
		}
	}
	slices.Sort(problems)
	return problems
}

func TestEveryOwnerlessEventTypeDeclaresItsRowSecurityPlacement(t *testing.T) {
	t.Parallel()
	brokerPath := testcheckout.In(t, "../events/broker.go")
	brokerTypes := brokerOwnerlessPayloadTypes(t, brokerPath)
	if len(brokerTypes) == 0 {
		t.Fatalf("found no ownerless payload types in %s", brokerPath)
	}
	eventsClass := store.RowSecurityClasses["events"]
	if problems := validateOwnerlessInventory(brokerTypes, ownerlessEventInventory, eventsClass); len(problems) != 0 {
		t.Fatalf("ownerless event inventory violations:\n%s", strings.Join(problems, "\n"))
	}

	withExtra := append(slices.Clone(brokerTypes), "model.UndeclaredOwnerlessEventPayload")
	if problems := validateOwnerlessInventory(withExtra, ownerlessEventInventory, eventsClass); len(problems) == 0 {
		t.Fatal("control failed: undeclared ownerless broker payload type was accepted")
	}

	withoutRecordParent := eventsClass
	withoutRecordParent.Parents = slices.DeleteFunc(slices.Clone(eventsClass.Parents), func(edge store.RowSecurityParent) bool {
		return strings.Contains(edge.On, "step.recorded")
	})
	if problems := validateOwnerlessInventory(brokerTypes, ownerlessEventInventory, withoutRecordParent); len(problems) == 0 {
		t.Fatal("control failed: removing step.recorded/plan.recorded parent from events was not caught")
	}
}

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
	{kind: "child.added", explicitFields: []string{"child_key"}},
	{kind: "child.removed", explicitFields: []string{"child_key"}},
	{kind: "child.status", explicitFields: []string{"child_key", "from", "to"}},
	{kind: "comment.anchor_refreshed", sample: model.CommentEventPayload{}},
	{kind: "comment.answered", sample: model.CommentEventPayload{}},
	{kind: "comment.created", sample: model.CommentEventPayload{}},
	{kind: "comment.deleted", sample: model.CommentEventPayload{}},
	{kind: "comment.delivery", sample: model.CommentDeliveryEventPayload{}},
	{kind: "comment.edited", sample: model.CommentEventPayload{}},
	{kind: "comment.reopened", sample: model.CommentEventPayload{}},
	{kind: "comment.resolved", sample: model.CommentEventPayload{}},
	{kind: "controller.feed", sample: model.ControllerFeedEventPayload{}},
	{kind: "decision.kept", explicitFields: []string{"artifact_id", "block_id", "text_sha256", "changed_version", "kept_by", "kept_at"}},
	{kind: "deploy.recorded", explicitFields: []string{"repo", "program", "commit", "deployed_at", "source"}, repoHandling: "repository row-security branch owns this event until merged: follows its issue and the deploys row"},
	{kind: "deploy.written", explicitFields: []string{"id", "repo", "program", "commit", "deployed_at", "source", "run_id", "run_attempt", "url", "recorded_at", "recorded_by", "generation"}, repoHandling: "repository row-security branch owns this event until merged: follows the deploys row"},
	{kind: "document.retired", sample: model.DocumentRetiredEventPayload{}},
	{kind: "github_repository.invalidated", sample: model.GitHubRepositoryInvalidatedEventPayload{}, repoHandling: "does not follow a repository row; holds only GitHub numeric repository_ids and every_repository flag and copies no row"},
	{kind: "handoff.recorded", sample: model.HandoffRecordedEventPayload{}},
	{kind: "issue.claimed", sample: model.IssueClaimEventPayload{}, repoHandling: "owned by its issue (issue_key); repo and resolved_repo are the issue's own configured repository name strings, not copied repository rows"},
	{kind: "issue.closed", sample: model.IssueEventPayload{}, repoHandling: "owned by its issue (issue_key); repo and resolved_repo are the issue's own configured repository name strings, not copied repository rows"},
	{kind: "issue.created", sample: model.IssueEventPayload{}, repoHandling: "owned by its issue (issue_key); repo and resolved_repo are the issue's own configured repository name strings, not copied repository rows"},
	{kind: "issue.deployed", sample: delivery.IssueDeployedEventPayload{}, repoHandling: "repository row-security branch owns this event until merged: follows its issue and the pull request"},
	{kind: "issue.pull_request_attribution_changed", sample: delivery.IssuePullRequestAttributionEventPayload{}, repoHandling: "repository row-security branch owns this event until merged: follows its issue and the pull request"},
	{kind: "issue.pull_request_closed", sample: prclose.IssuePullRequestClosedEventPayload{}, repoHandling: "repository row-security branch owns this event until merged: follows its issue and the pull request"},
	{kind: "issue.released", sample: model.IssueClaimEventPayload{}, repoHandling: "owned by its issue (issue_key); repo and resolved_repo are the issue's own configured repository name strings, not copied repository rows"},
	{kind: "issue.role_holders_changed", explicitFields: []string{"key", "holders", "previous_holders"}},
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
	{kind: "plan.recorded", sample: model.PlanRecordedEventPayload{}},
	{kind: "priority.updated", sample: model.PriorityEventPayload{}},
	{kind: "project.access_changed", sample: model.ProjectAccessEventPayload{}},
	{kind: "project.controller_changed", explicitFields: []string{"previous_session", "session", "written_at"}},
	{kind: "project.created", sample: model.ProjectCreatedPayload{}, repoHandling: "owned by its project (project_key); default_repo is the project's own setting string, not a copied repository row"},
	{kind: "project.updated", sample: model.Project{}, repoHandling: "owned by its project (project_key); default_repo is the project's own setting string, not a copied repository row"},
	{kind: "references.published", sample: model.ReferencesPublishedEventPayload{}},
	{kind: "result.recorded", sample: model.CheckResultEventPayload{}, repoHandling: "owned by the check's issue (issue_key); commit_sha is the attested commit hash on the check result, not a copied repository row"},
	{kind: "result.retracted", sample: model.CheckResultRetractedEventPayload{}, repoHandling: "owned by the check's issue (issue_key); commit_sha is the retracted check result's commit hash, not a copied repository row"},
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
