package store

import (
	"fmt"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/contracts/keyshape"
)

type from = []RowSecurityParent

func rowOf(table, on string) RowSecurityParent { return RowSecurityParent{Table: table, On: on} }

func uuidNamed(column, text string) string {
	return "p." + column + "::text = " + text + " and p." + column + " = " + uuidOf(text)
}

func uuidOf(text string) string {
	return "(case when (" + text + ") ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (" + text + ")::uuid end)"
}

func numberNamed(column, text string) string {
	return "p." + column + "::text = " + text + " and p." + column + " = (case when (" + text + ") ~ '^-?[0-9]{1,18}$' then (" + text + ")::bigint end)"
}

func lateRowOf(table, on string) RowSecurityParent {
	return RowSecurityParent{Table: table, On: on, Late: true}
}

func requiredRowOf(table, on, required string) RowSecurityParent {
	return RowSecurityParent{Table: table, On: on, Required: required}
}

func lateOf(edge RowSecurityParent) RowSecurityParent {
	edge.Late = true
	return edge
}

func issueOf(column string) RowSecurityParent {
	return requiredRowOf("issues", "p.key = t."+column, "t."+column+" is not null")
}

func documentOf(column string) RowSecurityParent {
	return requiredRowOf("artifacts", "p.id = t."+column, "t."+column+" is not null")
}

func projectDocumentOf(column string) RowSecurityParent {
	return rowOf("artifacts", "p.id = t."+column+" and p.session_id is null and p.project_key is not null")
}

func postDocumentOf(column string) RowSecurityParent {
	return rowOf("artifacts", "p.id = t."+column)
}

func projectAskOf(column string) RowSecurityParent {
	return rowOf("asks", "p.id = t."+column+" and (p.issue_key is not null or p.project_key is not null or exists (select from public.artifacts place where place.id = p.artifact_id and place.owner is null))")
}

func askOf(column string) RowSecurityParent {
	return requiredRowOf("asks", "p.id = t."+column, "t."+column+" is not null")
}

const undeliveredNotice = `t.author ->> 'kind' = 'system' and t.author ->> 'id' = 'dispatch-outbox'`

const askedForRewrite = `t.author ->> 'kind' = 'system' and t.author ->> 'id' = 'dispatch-reviewer'`

var rewrittenAsk = requiredRowOf("asks", askedForRewrite+" and p.id = "+RewrittenAskSQL("t.body"), askedForRewrite)

// RewrittenAskSQL is the id of the ask that body names, where body is Dispatch's question to an ask's author about writing it again.
func RewrittenAskSQL(body string) string {
	return "substring(" + body + " from '([0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}) again, so that')::uuid"
}

func commentOf(column string) RowSecurityParent {
	return requiredRowOf("comments", "p.id = t."+column, "t."+column+" is not null")
}

func messageOf(column string) RowSecurityParent {
	return requiredRowOf("messages", "p.id = t."+column, "t."+column+" is not null")
}

func sessionOf(column string) RowSecurityParent { return rowOf("agent_sessions", "p.id = t."+column) }

var repositoryOf = rowOf("repo_projects", "p.repo = lower(t.repo)")

func pullRequestOf(number string) RowSecurityParent {
	return secondProjectOf(rowOf("pull_request_heads", "p.number = t."+number+" and lower(p.repo) = lower(t.repo)"))
}

var headPullRequestsOf = secondProjectOf(rowOf("pull_request_heads", `lower(p.repo) = lower(t.repo) and (p.head_sha = t.head_sha
	or p.number = any(array(select former.number from public.pull_request_former_heads former where lower(former.repo) = lower(t.repo) and former.head_sha = t.head_sha)))`))

var treeCheckMembersOf = secondProjectOf(rowOf("pull_request_heads", `lower(p.repo) = lower(t.repo) and p.number = any(array(select
	case when (member ->> 'number') ~ '^[0-9]{1,18}$' then (member ->> 'number')::bigint end
	from jsonb_array_elements(case when jsonb_typeof(t.members) = 'array' then t.members else '[]'::jsonb end) member))`))

func secondProjectOf(parent RowSecurityParent) RowSecurityParent {
	parent.Second = true
	return parent
}

func copiedRowOf(parent RowSecurityParent) RowSecurityParent {
	parent.Copy = true
	return parent
}

func copiedRowsOf(parents from) from {
	copied := make(from, len(parents))
	for index, parent := range parents {
		copied[index] = copiedRowOf(parent)
	}
	return copied
}

func secondProjectsOf(parents from) from {
	second := make(from, len(parents))
	for index, parent := range parents {
		second[index] = secondProjectOf(parent)
	}
	return second
}

var postOf = from{
	requiredRowOf("comments", "t.post_kind = 'comment' and p.id = t.post_id", "t.post_kind = 'comment'"),
	requiredRowOf("messages", "t.post_kind in ('message', 'broadcast') and p.id = t.post_id", "t.post_kind in ('message', 'broadcast')"),
}

var wordQuestionSources = from{
	rowOf("definitions", `t.source = 'define' and 'define:' || p.id::text = t.text_key and p.id = `+uuidOf("substr(t.text_key, 8)")),
	rowOf("events", `t.source = 'event' and p.id = t.event_id`),
	rowOf("projects", `p.key = t.project`),
}

var windowItems = []struct {
	kind, table    string
	ofPost, isLate bool
}{
	{kind: "document_block", table: "artifacts"},
	{kind: "comment_block", table: "comments", ofPost: true},
	{kind: "message_block", table: "messages", ofPost: true},
	{kind: "ask_part", table: "asks", ofPost: true, isLate: true},
}

func windowItemID(owner string, ofPost bool) string {
	if ofPost {
		return "split_part(" + owner + ", '/', 2)"
	}
	return owner
}

func windowOwnerOf(column string) from {
	owners := from{rowOf("issues", "t.kind = 'issue' and p.key = t."+column)}
	for _, item := range windowItems {
		id := windowItemID(fmt.Sprintf("split_part(t.%s, '#', 1)", column), item.ofPost)
		owners = append(owners, RowSecurityParent{Table: item.table, On: fmt.Sprintf("t.kind = '%s' and p.id::text = %s", item.kind, id), Late: item.isLate})
	}
	return owners
}

type lateItems struct {
	tables []string
	blocks bool
	nodes  string
}

func itemRowsOf(kind, id string, late lateItems) from {
	edge := func(table, on string, isLate bool) RowSecurityParent {
		return RowSecurityParent{Table: table, On: on, Late: isLate && slices.Contains(late.tables, table)}
	}
	item := func(table, on string) RowSecurityParent { return edge(table, on, true) }
	holder := func(table, on string) RowSecurityParent { return edge(table, on, late.blocks) }
	block := fmt.Sprintf("t.%s in ('block', 'comment_block', 'ask_block', 'message_block')", kind)
	postOfBlock := func(post string) string {
		return fmt.Sprintf("%s and t.%s like '%s/%%' and p.id::text = split_part(split_part(t.%[2]s, '#', 1), '/', 2)", block, id, post)
	}
	return from{
		item("issues", fmt.Sprintf("t.%s = 'issue' and p.key = t.%s", kind, id)),
		item("artifacts", fmt.Sprintf("t.%s in ('artifact', 'document') and (p.ref_key = t.%[2]s or p.id::text = t.%[2]s)", kind, id)),
		holder("artifacts", fmt.Sprintf("%s and p.ref_key = split_part(t.%s, '#', 1)", block, id)),
		item("comments", fmt.Sprintf("t.%s = 'comment' and p.id::text = t.%s", kind, id)),
		holder("comments", postOfBlock("comment")),
		item("asks", fmt.Sprintf("t.%s = 'ask' and p.id::text = t.%s", kind, id)),
		holder("asks", postOfBlock("ask")),
		item("messages", fmt.Sprintf("t.%s = 'message' and p.id::text = t.%s", kind, id)),
		holder("messages", postOfBlock("message")),
		item("check_results", fmt.Sprintf("t.%s = 'result' and p.id::text = t.%s", kind, id)),
		item("components", fmt.Sprintf("t.%s = 'component' and p.project_key || '/' || p.id = t.%s", kind, id)),
		item("handoffs", fmt.Sprintf("t.%s = 'handoff' and ", kind)+uuidNamed("id", "t."+id)),
		item("projects", fmt.Sprintf("t.%s = 'project' and p.key = t.%s", kind, id)),
		item("agent_sessions", fmt.Sprintf("t.%s = 'session' and p.id = t.%s", kind, id)),
	}
}

func itemNamed(kind, id string) from { return itemNamedAfter(kind, id, lateItems{}) }

func itemLinked(kind, id string) from {
	return withSecondProjects(itemNamedAfter(kind, id, lateItems{tables: []string{"issues", "artifacts", "components"}, blocks: true, nodes: "p.kind = 'lens_kind'"}))
}

func withSecondProjects(edges from) from { return slices.Concat(edges, secondProjectsOf(edges)) }

func itemNamedAfter(kind, id string, late lateItems) from {
	node := rowOf("graph_nodes", fmt.Sprintf("p.kind = case t.%[1]s when 'lens_block' then 'block' else t.%[1]s end and p.id = t.%[2]s", kind, id))
	node.Late, node.LateWhen = late.nodes != "", late.nodes
	return append(itemRowsOf(kind, id, late), node)
}

var roleProjects, namedRoleProjects = func() (from, RowSecurityParent) {
	var own from
	keys := RoleProjectKeysSQL("t.id")
	for _, key := range keys {
		own = append(own, lateRowOf("projects", "t.kind = 'role' and p.key = "+key))
	}
	return own, lateRowOf("projects", "t.kind = 'role' and p.key in ("+strings.Join(keys[:], ", ")+")")
}()

var nodeItemOf = slices.Concat(itemRowsOf("kind", "id", lateItems{tables: []string{"issues", "artifacts", "comments", "asks", "messages"}}),
	from{lateRowOf("projects", "p.key = t.project_key")}, roleProjects,
	from{rowOf("projects", "t.kind = 'artifact' and p.key = substring(t.id from '^("+keyshape.ProjectKeyShape+")(?:-[0-9]+)?/')")},
)
