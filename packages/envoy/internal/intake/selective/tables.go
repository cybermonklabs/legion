package selective

import "strings"

// The read sets below follow contracts/normalize.go: githubRepo, githubTopic,
// githubSummary, githubPayload, githubActionsJob, githubDefaultBranchWorkflowCopy,
// GithubCIObservations and its PR attribution helpers; and reads.Pulls.DeliveredPayload.
// A trailing * keeps the complete value: nestedNumberString uses fmt's %v even
// for a wrong-type object/array. A trailing ? preserves only non-null presence.
// + joins every workflow PR number; ! keeps a CI routing representative while
// the processor visits every original number through its borrowed raw array.
func table(paths ...string) *node {
	root := &node{fields: map[string]member{}}
	for _, path := range paths {
		leaf := scalarNode
		switch path[len(path)-1] {
		case '*':
			leaf = completeNode
			path = strings.TrimSuffix(path, "*")
		case '?':
			leaf = presentNode
			path = strings.TrimSuffix(path, "?")
		case '#':
			leaf = lengthNode
			path = strings.TrimSuffix(path, "#")
		case '+':
			leaf = workflowNumbersNode
			path = strings.TrimSuffix(path, "+")
		case '!':
			leaf = ciNumbersNode
			path = strings.TrimSuffix(path, "!")
		}
		current := root
		parts := strings.Split(path, ".")
		for i, part := range parts {
			if i == len(parts)-1 {
				current.fields[part] = member{part, leaf}
				break
			}
			isArray := strings.HasSuffix(part, "[]")
			part = strings.TrimSuffix(part, "[]")
			next := current.fields[part].node
			if next == nil {
				next = &node{fields: map[string]member{}}
				if isArray {
					next = &node{mode: array, element: next}
				}
				current.fields[part] = member{part, next}
			}
			if isArray {
				next = next.element
			}
			current = next
		}
	}
	return root
}

var basePaths = []string{"action", "repository.owner.login", "repository.name", "repository.full_name"}
var githubBase = table(basePaths...)

func githubTable(paths ...string) *node {
	return table(append(append([]string{}, basePaths...), paths...)...)
}

var githubTables = map[string]*node{
	"issue_comment": githubTable(
		"issue.number", "issue.title", "issue.pull_request?",
		"comment.body", "comment.user.login", "comment.html_url"),
	"pull_request_review_comment": githubTable(
		"pull_request.number", "pull_request.title", "pull_request.head.sha",
		"comment.body", "comment.user.login", "comment.html_url", "comment.path", "comment.line*", "comment.original_line*"),
	"pull_request_review": githubTable(
		"pull_request.number", "pull_request.title", "pull_request.head.sha",
		"review.body", "review.user.login", "review.html_url", "review.state", "review.id", "review.submitted_at", "review.commit_id"),
	"pull_request": githubTable(
		"before", "sender.login", "pull_request.number", "pull_request.title", "pull_request.user.login", "pull_request.html_url",
		"pull_request.head.sha", "pull_request.head.ref", "pull_request.head.repo.full_name", "pull_request.base.ref",
		"pull_request.state", "pull_request.draft", "pull_request.merged", "pull_request.merge_commit_sha", "pull_request.merged_at",
		"pull_request.merged_by.login", "pull_request.updated_at", "pull_request.body",
		"pull_request.stack.number*", "pull_request.stack.base.ref", "pull_request.stack.position*", "pull_request.stack.size*"),
	"issues": githubTable("issue.number", "issue.title", "issue.user.login", "issue.html_url", "issue.body"),
	"sub_issues": githubTable(
		"parent_issue.number", "parent_issue.title", "parent_issue.html_url", "sub_issue.number", "sub_issue.title", "sub_issue.html_url",
		"parent_issue_repo.full_name", "sub_issue_repo.full_name", "sender.login"),
	// githubPayload's push case reads ONLY len(commits), never any commit member.
	"push": githubTable("ref", "after", "before", "pusher.name", "sender.login", "head_commit.message", "compare", "commits#"),
	"workflow_run": githubTable(
		"repository.default_branch", "workflow_run.name", "workflow_run.path", "workflow_run.head_branch", "workflow_run.status",
		"workflow_run.conclusion", "workflow_run.event", "workflow_run.id*", "workflow_run.run_attempt*", "workflow_run.head_sha",
		"workflow_run.run_started_at", "workflow_run.updated_at", "workflow_run.html_url", "workflow_run.head_repository.full_name",
		"workflow_run.pull_requests+"),
	"check_run": githubTable(
		"repository.default_branch", "check_run.pull_requests!", "check_run.app.id*", "check_run.app.slug",
		"check_run.check_suite.head_branch", "check_run.details_url", "check_run.head_sha", "check_run.status", "check_run.conclusion",
		"check_run.id*", "check_run.name", "check_run.html_url", "check_run.completed_at", "check_run.started_at"),
	"check_suite": githubTable(
		"check_suite.pull_requests!", "check_suite.head_branch", "check_suite.head_sha", "check_suite.app.id*",
		"check_suite.status", "check_suite.conclusion", "check_suite.id*", "check_suite.updated_at"),
	"merge_group": githubTable("merge_group.head_sha", "merge_group.head_ref", "merge_group.base_sha", "merge_group.base_ref", "reason"),
}

// These are the exact scalar reads of SlackEnvelope(s), slackMessage,
// slackSummary, slackPayload, slackBotName and slackEventString. Containers in
// blocks/attachments are recursive under arbitrary names: slackWalkKeys ranks
// display fields, then walks all remaining non-string values alphabetically.
// The decoder preserves those containers and drops only non-display strings
// and non-container scalars, which slackWalkPieces cannot yield or descend.
var slackTable = makeSlackTable()

func makeSlackTable() *node {
	root := table("type", "event_id", "team_id",
		"event.type", "event.subtype", "event.event_ts", "event.username", "event.bot_profile.name", "event.deleted_ts", "event.root.ts")
	event := root.fields["event"].node
	message := table("channel", "channel_type", "user", "bot_id", "ts", "thread_ts", "text", "edited.user")
	for k, v := range message.fields {
		event.fields[k] = v
	}
	message.fields["files"] = member{"files", filesNode}
	message.fields["blocks"] = member{"blocks", &node{mode: array, element: treeNode}}
	message.fields["attachments"] = member{"attachments", &node{mode: array, element: treeNode}}
	event.fields["message"] = member{"message", message}
	for _, k := range []string{"files", "blocks", "attachments"} {
		event.fields[k] = message.fields[k]
	}
	return root
}
