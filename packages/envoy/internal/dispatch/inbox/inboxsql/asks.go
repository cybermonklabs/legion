package inboxsql

import (
	"fmt"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const AskRowColumns = docs.AskColumns + `, ba.id::text, ba.slug, ba.is_primary,
	aa.project_key, aa.slug, aa.name, aa.is_primary,
	pa.project_key, pa.slug, pa.name, pa.is_primary`

var AskRowFrom = `from asks a
	left join artifacts ba on ba.id = a.block_artifact_id
	left join artifacts aa on aa.id = ` + store.CastableUUID(`a.anchor->>'artifact_id'`) + `
	left join artifacts pa on pa.id = (a.approval->>'artifact_id')::uuid`

const NewestReply = `select c.id, c.author, c.created_at, c.turn from comments c
			where c.ask_id = a.id
			order by c.created_at desc, c.id desc
			limit 1`

const LastReplyJoin = `
		left join lateral (` + NewestReply + `) lr on true`

const ApprovalMoved = `(a.kind = 'approval'
		and case when a.approval ? 'documents'
			then jsonb_path_exists(a.approval, '$.documents[*] ? (@.requested_version < @.version)')
			else jsonb_path_exists(a.approval, '$ ? (@.requested_version < @.version)') end)`

const WaitingOnExpression = `case
	when ` + ApprovalMoved + `
	then 'agent'
	when a.kind = 'approval' and lr.id = a.handed_back_reply_id
	then 'human'
	else coalesce(lr.turn, 'human')
end`

const AskedOfPersonExpression = `coalesce(a.asked_of, i.assignee, p.default_assignee)`

const OwnerProjectJoin = `
	left join projects p on p.key = coalesce(i.project_key, ar.project_key)`

var AskOwnerProject = ownerProjectKey()

func ownerProjectKey() string {
	const joined = "left join projects p on p.key = "
	projectKey, found := strings.CutPrefix(strings.TrimSpace(OwnerProjectJoin), joined)
	if !found {
		panic(fmt.Sprintf("inboxsql: OwnerProjectJoin %q no longer starts %q", OwnerProjectJoin, joined))
	}
	return projectKey
}

var askOwnerProjectByLookup = replacedOnce(AskOwnerProject, "ar.project_key",
	"(select ar.project_key from artifacts ar where ar.id = a.artifact_id)")

const AskedOfPersonJoins = `
	left join issues i on i.key = a.issue_key
	left join artifacts ar on ar.id = a.artifact_id` + OwnerProjectJoin

var AskedOfPersonLookup = askedOfPersonLookup()

func askedOfPersonLookup() string {
	return replacedOnce(AskedOfPersonExpression, "p.default_assignee",
		"(select p.default_assignee from projects p where p.key = "+askOwnerProjectByLookup+")")
}

func replacedOnce(text, old, replacement string) string {
	if count := strings.Count(text, old); count != 1 {
		panic(fmt.Sprintf("inboxsql: %q holds %q %d times, want once", text, old, count))
	}
	return strings.Replace(text, old, replacement, 1)
}

const AskItemRefExpression = `case
	when i.key is not null then '/issues/' || i.key || '/asks/' || a.id::text
	else '/projects/' || ar.project_key || '/documents/' || ar.slug || '?ask=' || a.id::text
end`

var AskReadColumns = AskRowColumns + `, lr.author, lr.created_at, ` + WaitingOnExpression +
	` as waiting_on, ` + AskedOfPersonExpression + ` as waiting_on_person, ` + asks.NodeAnswerColumn("a") + ` as node_answer`

func AskOpenOf(ask string) string {
	return AskRowOpenOf(ask) + ` and ` + asks.NodeStateOf(ask) + ` = '` + asks.StateOpen + `'`
}

func AskRowOpenOf(ask string) string {
	return ask + `.state = '` + asks.StateOpen + `'`
}

var AskReadFrom = AskRowFrom + AskedOfPersonJoins + LastReplyJoin

const InboxIssueOpen = `(i.key is null or i.closed_at is null)`

var InboxOpenAsk = AskOpenOf("a") + `
		  and ` + InboxIssueOpen

func InboxListedAsks(project, viewer string) string {
	return InboxOpenAsk + `
		  and (` + project + ` = '' or ` + AskOwnerProject + ` = ` + project + `)
		  and ` + InboxAskVisible(viewer)
}

func InboxAskVisible(viewer string) string {
	return access.ConversationFilePostClause(AskOwnerProject, "ar.session_id", viewer)
}

func InboxAskVisibleByLookup(viewer string) string {
	return access.ConversationFilePostClause(askOwnerProjectByLookup,
		"(select ar.session_id from artifacts ar where ar.id = a.artifact_id)", viewer,
	)
}

func ThreadVisible(project, viewer string) string {
	return access.ProjectClause(project, viewer)
}

func AskThreadTypeOf(alias string) string {
	return `case when ` + alias + `.block_id is not null and ` + alias + `.block_artifact_id is not null then 'decision'
		when ` + alias + `.kind = 'approval' then 'approval' else 'question' end`
}
