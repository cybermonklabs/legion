package refs

import (
	"strconv"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// CommentScopes answers id, replies_to_block, body_scope, block_scope and reader_bound for each
// distinct listed comment in one statement pass. first starts the seven arrays from
// CommentScopeArgs; param binds ScopeReaderArg. Listed rows are reused, missing ancestors are read
// by key, and each selected document is resolved once. Precedence, inaccessible-intermediary
// refusal and null results match ScopeColumn. reader_bound is true where the answer consulted an
// author reservation or a conversation-owned operand, so another reader with the same project
// sight may be answered otherwise.
func CommentScopes(first int, param string) string {
	placeholder := func(offset int) string { return `$` + strconv.Itoa(first+offset) }
	listed := `select listed_row.id, listed_row.issue_key, listed_row.artifact_id,
			             jsonb_build_object('artifact_id', listed_row.anchor_artifact_id) as anchor,
			             listed_row.ask_id, listed_row.reply_to, listed_row.replies_to_block
			      from unnest(` + placeholder(0) + `::uuid[], ` + placeholder(1) + `::text[], ` + placeholder(2) + `::uuid[], ` +
		placeholder(3) + `::text[], ` + placeholder(4) + `::uuid[], ` + placeholder(5) + `::uuid[], ` + placeholder(6) + `::text[])
			           as listed_row (id, issue_key, artifact_id, anchor_artifact_id, ask_id, reply_to, replies_to_block)`
	return commentScopes(listed, placeholder(4)+`::uuid[]`, param, true)
}

// CommentScopesForRows answers id, replies_to_block, body_scope and block_scope over distinct
// comments already held by a statement. rows selects the comment columns that CommentScopes
// takes; askIDs is an array of their ask IDs; param binds ScopeReaderArg or ScopeReaderSQL.
func CommentScopesForRows(rows, askIDs, param string) string {
	return commentScopes(rows, askIDs, param, false)
}

func commentScopes(rows, askIDs, param string, bound bool) string {
	reader, scope := scopeReaderSQL(param)
	scope.reserved = `(select held from scope_reserved)`
	direct := commentOwnScopeOf(`null::uuid`)
	blocked := `(case when ` + direct + ` is null and listed_ask.id is not null and not listed_ask.hidden
		then ` + askBlocks(`listed_ask.readable`, `listed_ask.issue_key`, `c.issue_key`, `listed_ask.only_spec`) + ` else false end)`
	commentReadable := scope.visible("comment", `c.id::text`) + ` and ` + scope.itemReadable("c")
	quotedKind, quotedID := replyBlockHolder(`c.replies_to_block`)
	quotedScope := sourceByKind(`l.quoted_kind`, `l.quoted_id`, ``, func(kind string) string {
		if kind == "comment" {
			return `quoted.doc::text`
		}
		return scope.source(kind)
	})
	dependency := scopeDependency{scope: scope}
	askDependent, commentDependent, documentDependent, specDependent := `false`, `false`, `false`, `false`
	fetchedDependent := `false`
	boundColumns, boundCTEs, boundJoins := ``, ``, ``
	if bound {
		askDependent = dependency.item("k", "ask") + ` or coalesce(` + dependency.documentOf(askScope) + `, false)`
		commentDependent = dependency.item("c", "comment") + ` or coalesce(` + direct + ` is null and listed_ask.dependent, false)
			or ` + dependency.droppedReply(`listed_step.reply_to`)
		fetchedDependent = dependency.item("c", "comment") + ` or (` + direct + ` is null and k.id is not null and (` + askDependent + `))
			or ` + dependency.droppedReply(`scope_step.reply_to`)
		documentDependent, specDependent = dependency.document("document"), dependency.document("spec")
		quotedBound := sourceByKind(`l.quoted_kind`, `l.quoted_id`, ``, func(kind string) string {
			switch kind {
			case "comment":
				return `coalesce(quoted_bound.bound, quoted_node.dependent)`
			case "ask":
				return `(select ` + dependency.item("k", "ask") + ` or coalesce(` + dependency.documentOf(askScope) + `, false)
					from asks k ` + askScopeJoin + ` where k.id = scope_source.id)`
			case "message":
				return `(select ` + dependency.reserved("message", `m.id::text`) + ` or coalesce(` + dependency.documentOf(`s.id`) + `, false)
					from messages m ` + messageScopeJoin + ` where m.id = scope_source.id)`
			}
			return `false`
		})
		boundCTEs = `,
		bounds (id, bound) as (
			select s.id, s.dependent
			from scoped s
			where s.own_doc is not null or s.reply_to is null or s.blocked or not s.visible
			   or not exists (select 1 from scoped parent where parent.id = s.reply_to)
			union all
			select s.id, s.dependent or b.bound
			from bounds b
			join scoped s on s.reply_to = b.id
			where s.own_doc is null and not s.blocked and s.visible
		)`
		boundColumns = `, coalesce(coalesce(body_bound.bound, body_node.dependent), false) or coalesce(` + quotedBound + `, false) as reader_bound`
		boundJoins = `
		left join scoped body_node on body_node.id = l.id
		left join bounds body_bound on body_bound.id = l.id
		left join scoped quoted_node on l.quoted_kind = 'comment' and quoted_node.id = l.quoted_id
		left join bounds quoted_bound on l.quoted_kind = 'comment' and quoted_bound.id = l.quoted_id`
	}
	return `(with recursive
		` + reader + `,
		scope_reserved (held) as (select ` + anyScopeNodeReserved() + `),
		listed_asks as materialized (
			select k.id, k.issue_key, ` + askScope + ` as doc,
			       ` + scope.visible("ask", `k.id::text`) + ` and ` + scope.itemReadable("k") + ` as readable, ` + scope.askHidden() + ` as hidden,
			       ` + askSelectsOnlyItsSpec("k", "ks") + ` as only_spec,
			       ` + askDependent + ` as dependent
			from asks k ` + askScopeJoin + `
			where k.id = any(` + askIDs + `)
		),
		listed as materialized (
			select c.id, c.issue_key, listed_step.reply_to, c.replies_to_block,
			       case when listed_ask.hidden and not ` + scope.visible("ask", `listed_ask.id::text`) + ` then null::uuid else ` + commentOwnScopeOf(`case when listed_ask.hidden then null::uuid else listed_ask.doc end`) + ` end as own_doc,
			       ` + quotedKind + ` as quoted_kind, ` + quotedID + ` as quoted_id,
			       ` + blocked + ` as blocked, ` + commentReadable + ` as readable, ` + commentDependent + ` as dependent
			from (` + rows + `) c
			left join listed_asks listed_ask on listed_ask.id = c.ask_id
			cross join lateral (select case when ` + scope.replyHidden() + ` then null::uuid else c.reply_to end as reply_to offset 0) listed_step
		),
		fetched (id, issue_key, reply_to, own_doc, blocked, readable, dependent, path) as (
			select c.id, c.issue_key, scope_step.reply_to, scope_step.own_doc, ` + scope.commentBlocked() + `,
			       ` + commentReadable + `, ` + fetchedDependent + `, array[c.id]
			from comments c ` + scope.commentStepJoins() + `
			where c.id = any(array(
				select wanted.id
				from (select l.reply_to as id from listed l where l.own_doc is null and not l.blocked and l.readable
				      union
				      select l.quoted_id from listed l where l.quoted_kind = 'comment') wanted
				where not exists (select 1 from listed l where l.id = wanted.id)))
			union all
			select c.id, c.issue_key, scope_step.reply_to, scope_step.own_doc, ` + scope.commentBlocked() + `,
			       ` + commentReadable + `, ` + fetchedDependent + `, f.path || c.id
			from fetched f
			join comments c on c.id = f.reply_to ` + scope.commentStepJoins() + `
			where f.own_doc is null and not f.blocked and f.readable
			  and not (f.reply_to = any(f.path))
			  and not exists (select 1 from listed l where l.id = f.reply_to)
		),
		nodes as materialized (
			select id, issue_key, reply_to, own_doc, blocked, readable, dependent from listed
			union
			select id, issue_key, reply_to, own_doc, blocked, readable, dependent from fetched
		),
		documents as materialized (
			select document.id, ` + scope.documentAvailable("document") + ` as visible, ` + documentDependent + ` as dependent
			from artifacts document
			where document.id = any(array(select distinct own_doc from nodes where own_doc is not null))
		),
		specs as materialized (
			select issue.issue_key, spec.id, ` + scope.documentAvailable("spec") + ` as visible, ` + specDependent + ` as dependent
			from (select distinct issue_key from nodes where own_doc is null and reply_to is null and not blocked and readable) issue
			` + issueSpecJoin("join", "spec", "issue") + `
		),
		scoped as materialized (
			select n.id, n.reply_to, n.own_doc, n.blocked, n.readable as visible,
			       document.visible as own_visible, spec.id as spec_doc, spec.visible as spec_visible,
			       n.dependent or coalesce(document.dependent, false) or coalesce(spec.dependent, false) as dependent
			from nodes n
			left join documents document on document.id = n.own_doc
			left join specs spec on n.own_doc is null and n.reply_to is null and spec.issue_key = n.issue_key
		),
		resolved (id, doc) as (
			select s.id, case
			               when s.own_doc is not null then case when s.own_visible then s.own_doc end
			               when s.reply_to is null and s.spec_visible then s.spec_doc
			             end
			from scoped s
			where s.visible and not s.blocked and (s.own_doc is not null or s.reply_to is null)
			union all
			select s.id, r.doc
			from resolved r
			join scoped s on s.reply_to = r.id
			where r.doc is not null and s.own_doc is null and s.visible and not s.blocked
		)` + boundCTEs + `
		select l.id, l.replies_to_block, body.doc::text as body_scope, ` + quotedScope + ` as block_scope` + boundColumns + `
		from listed l
		left join resolved body on body.id = l.id
		left join resolved quoted on l.quoted_kind = 'comment' and quoted.id = l.quoted_id` + boundJoins + `)`
}

type scopeDependency struct {
	scope loaderScopeAccess
}

func (d scopeDependency) reserved(kind, address string) string {
	return `(case when (select held from scope_reserved) then ` + reservedNode(kind, address) + ` else false end)`
}

func (d scopeDependency) party(test string) string {
	return `(case when ` + d.scope.every + ` then false else ` + test + ` end)`
}

func (d scopeDependency) item(alias, kind string) string {
	return `(` + d.reserved(kind, alias+`.id::text`) + ` or ` + d.party(`coalesce(
		(select scope_issue.project_key from issues scope_issue where scope_issue.key = `+alias+`.issue_key),
		(select scope_owner.project_key from artifacts scope_owner where scope_owner.id = `+alias+`.artifact_id)) is null`) + `)`
}

func (d scopeDependency) document(alias string) string {
	return `(` + d.reserved("artifact", alias+`.ref_key`) + ` or ` + d.party(alias+`.project_key is null`) + `)`
}

func (d scopeDependency) documentOf(id string) string {
	return `(select ` + d.document("scope_document") + ` from artifacts scope_document where scope_document.id = ` + id + `)`
}

func (d scopeDependency) droppedReply(reply string) string {
	return `(case when c.reply_to is not null and ` + reply + ` is null then coalesce((select ` + d.item("scope_reply", "comment") + `
		or coalesce(` + d.documentOf(replySelection(`scope_reply.id`)) + `, false)
		from comments scope_reply where scope_reply.id = c.reply_to), false) else false end)`
}

// CommentScopeArgs are the arrays CommentScopes binds from its first placeholder, one element for
// each of comments in each, in this order: the id, issue_key, artifact_id, the artifact_id its
// anchor names (anchor->>'artifact_id', as model.DecodeAnchor reads it: empty, which names no
// document, where the stored value is no JSON string), ask_id, reply_to and replies_to_block of
// the row each comment was read from, nil for a column the row holds null. Each comment is listed
// once, at its first place in comments: a read that holds one comment twice, as two Inbox threads
// may, reads its scopes once.
func CommentScopeArgs(comments []model.Comment) []any {
	ids := make([]string, 0, len(comments))
	issueKeys := make([]*string, 0, len(comments))
	artifactIDs := make([]*string, 0, len(comments))
	anchors := make([]*string, 0, len(comments))
	askIDs := make([]*string, 0, len(comments))
	replyTos := make([]*string, 0, len(comments))
	blocks := make([]*string, 0, len(comments))
	listed := make(map[string]bool, len(comments))
	for index := range comments {
		comment := &comments[index]
		if listed[comment.ID] {
			continue
		}
		listed[comment.ID] = true
		var anchor *string
		if comment.Anchor != nil {
			anchor = &comment.Anchor.ArtifactID
		}
		ids = append(ids, comment.ID)
		issueKeys, artifactIDs, anchors = append(issueKeys, comment.IssueKey), append(artifactIDs, comment.ArtifactID), append(anchors, anchor)
		askIDs, replyTos, blocks = append(askIDs, comment.AskID), append(replyTos, comment.ReplyTo), append(blocks, comment.RepliesToBlock)
	}
	return []any{ids, issueKeys, artifactIDs, anchors, askIDs, replyTos, blocks}
}
