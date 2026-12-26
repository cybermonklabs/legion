package refs

import (
	"strconv"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// CommentScopes is ScopeColumn of kind "comment" and ReplyBlockScopeColumn for every comment a
// read lists, answered in one pass over the list rather than one walk for each comment: a from
// item of the statement that reads the list's side tables, with one row for each distinct comment
// of the list and the columns
//
//   - id, the comment's id (uuid);
//   - replies_to_block, the node of the block it quotes, as comments holds it (text);
//   - body_scope, the document its body resolves against for the reader whose credential param
//     binds, ScopeColumn's value for that comment (text, null for none);
//   - block_scope, the document the block it quotes resolves against for that reader,
//     ReplyBlockScopeColumn's value for that comment (text, null for none).
//
// The listed comments are the rows the read already holds, bound as the seven arrays
// CommentScopeArgs makes, at the placeholders from $first: the columns of comments a comment's
// scope is read from, so no listed comment is read again. Every comment a listed comment's scope
// is read through and the list does not hold - a parent up its chain of replies, the comment
// holding the block it quotes - is read from comments by its key, once.
//
// The value is ScopeOf's for that reader, by the same rules (scopeStep, commentScopeWalk), read
// through the same expressions (commentOwnScope, askScope, issueSpecJoin, replyBlockHolder) and the
// same predicates (VisibleKind), and the two must agree on every shape and for every reader
// (TestScopesOfAgreesWithScopeOf). What differs is the order the walk is read in: from each comment
// that ends a walk down, where commentScopeWalk reads from each comment up.
//
//   - Each comment of the list, and each comment read through one, is a node: what it names
//     itself (commentOwnScope, with each ask its listed comments reply to read once), the comment
//     it replies to, and whether the reader may see it, the document it names and its issue's spec
//     (each spec read once for each issue, each document once).
//   - A node that ends a walk - it names a document, or it replies to no comment - resolves as
//     commentScopeWalk's last row does: to the document it names where the reader may see that
//     document, else to its issue's spec where the reader may see that spec, else to none.
//   - A node that names no document and replies to a comment takes the document its parent
//     resolved to, where the reader may see it and its parent resolved: a walk up from it passes
//     that parent and ends where the parent's walk ends. A loop of replies, a parent no row holds
//     and a parent the reader may not see resolve nothing down, as commentScopeWalk answers none
//     for each of them; each node is reached from its one parent, so nothing is reached twice.
//   - A node the reader may not see resolves to nothing, as commentScopeWalk reads no row of it.
//
// No reader is answered otherwise than another unless the store holds a node of a kind a scope
// reads that is not project (anyScopeNodeReserved), which no writer of these kinds makes
// (nodeKind.authorOnly): the statement reads that once and tests the reader's predicates only where
// it holds, so a list of comments costs no read of graph_nodes for each of them.
//
// A block of an ask, a message or a document version resolves as ReplyBlockScopeColumn reads it,
// one read for each comment that quotes one (sourceByKind); a block of a comment resolves as that
// comment's body does here.
func CommentScopes(first int, param string) string {
	placeholder := func(offset int) string { return `$` + strconv.Itoa(first+offset) }
	listed := `select listed_row.id, listed_row.issue_key, listed_row.artifact_id,
			             jsonb_build_object('artifact_id', listed_row.anchor_artifact_id) as anchor,
			             listed_row.ask_id, listed_row.reply_to, listed_row.replies_to_block
			      from unnest(` + placeholder(0) + `::uuid[], ` + placeholder(1) + `::text[], ` + placeholder(2) + `::uuid[], ` +
		placeholder(3) + `::text[], ` + placeholder(4) + `::uuid[], ` + placeholder(5) + `::uuid[], ` + placeholder(6) + `::text[])
			           as listed_row (id, issue_key, artifact_id, anchor_artifact_id, ask_id, reply_to, replies_to_block)`
	return commentScopes(listed, placeholder(4)+`::uuid[]`, param)
}

// CommentScopesForRows reads the same scopes over distinct comments already held by a statement.
// rows selects the comment columns that CommentScopes takes; askIDs is an array of their ask IDs.
func CommentScopesForRows(rows, askIDs, param string) string {
	return commentScopes(rows, askIDs, param)
}

func scopeReservedCTE() string {
	return `scope_reserved (held) as (select ` + anyScopeNodeReserved() + `)`
}

func reservedOnly(test string) string {
	return `case when (select held from scope_reserved) then ` + test + ` else true end`
}

func commentScopes(rows, askIDs, param string) string {
	visible := scopeVisibleAt(param)
	quotedKind, quotedID := replyBlockHolder(`c.replies_to_block`)
	quotedScope := sourceByKind(`l.quoted_kind`, `l.quoted_id`, ``, func(kind string) string {
		if kind == "comment" {
			return `quoted.doc::text`
		}
		return sourceScope(kind, visible)
	})
	return `(with recursive
		` + scopeReservedCTE() + `,
		listed_asks as materialized (
			select k.id, ` + askScope + ` as doc
			from asks k ` + askScopeJoin + `
			where k.id = any(` + askIDs + `)
		),
		listed as materialized (
			select c.id, c.issue_key, c.reply_to, c.replies_to_block, ` + commentOwnScopeOf(`listed_ask.doc`) + ` as own_doc,
			       ` + quotedKind + ` as quoted_kind, ` + quotedID + ` as quoted_id
			from (` + rows + `) c
			left join listed_asks listed_ask on listed_ask.id = c.ask_id
		),
		fetched (id, issue_key, reply_to, own_doc, path) as (
			select c.id, c.issue_key, c.reply_to, ` + commentOwnScope + `, array[c.id]
			from comments c ` + commentOwnScopeJoin + `
			where c.id = any(array(
				select wanted.id
				from (select l.reply_to as id from listed l where l.own_doc is null
				      union
				      select l.quoted_id from listed l where l.quoted_kind = 'comment') wanted
				where not exists (select 1 from listed l where l.id = wanted.id)))
			union all
			select c.id, c.issue_key, c.reply_to, ` + commentOwnScope + `, f.path || c.id
			from fetched f
			join comments c on c.id = f.reply_to ` + commentOwnScopeJoin + `
			where f.own_doc is null
			  and not (f.reply_to = any(f.path))
			  and not exists (select 1 from listed l where l.id = f.reply_to)
		),
		nodes as materialized (
			select id, issue_key, reply_to, own_doc from listed
			union
			select id, issue_key, reply_to, own_doc from fetched
		),
		documents as materialized (
			select document.id, ` + reservedOnly(visible.of("artifact", `(select own.ref_key from artifacts own where own.id = document.id)`)) + ` as visible
			from (select distinct own_doc as id from nodes where own_doc is not null) document
		),
		specs as materialized (
			select issue.issue_key, spec.id, ` + reservedOnly(visible.of("artifact", `spec.ref_key`)) + ` as visible
			from (select distinct issue_key from nodes where own_doc is null and reply_to is null) issue
			` + issueSpecJoin("join", "spec", "issue") + `
		),
		scoped as materialized (
			select n.id, n.reply_to, n.own_doc, ` + reservedOnly(visible.of("comment", `n.id::text`)) + ` as visible,
			       document.visible as own_visible, spec.id as spec_doc, spec.visible as spec_visible
			from nodes n
			left join documents document on document.id = n.own_doc
			left join specs spec on n.own_doc is null and n.reply_to is null and spec.issue_key = n.issue_key
		),
		resolved (id, doc) as (
			select s.id, case
			               when s.own_doc is not null then case when s.own_visible then s.own_doc end
			               when s.spec_visible then s.spec_doc
			             end
			from scoped s
			where s.visible and (s.own_doc is not null or s.reply_to is null)
			union all
			select s.id, r.doc
			from resolved r
			join scoped s on s.reply_to = r.id
			where r.doc is not null and s.own_doc is null and s.visible
		)
		select l.id, l.replies_to_block, body.doc::text as body_scope, ` + quotedScope + ` as block_scope
		from listed l
		left join resolved body on body.id = l.id
		left join resolved quoted on l.quoted_kind = 'comment' and quoted.id = l.quoted_id)`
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

func keyedCommentFactJoin(alias, id string) string {
	return `join lateral (
		select f.* from comment_scope_facts f where f.comment_id >= ` + id + `
		order by f.comment_id limit 1
	) ` + alias + ` on ` + alias + `.comment_id = ` + id
}

func keyedCommentFactScope(alias, param string) string {
	return `case when ` + alias + `.document_id is not null and not ` + alias + `.blocked and (` + alias + `.author_key is null or ` +
		alias + `.author_key = ` + graphstore.BoundAuthorKeySQL(param) + `) and ` +
		visibleKindAt("artifact", `(select a.ref_key from (
			select a.id, a.ref_key from artifacts a where a.id >= `+alias+`.document_id order by a.id limit 1
		) a where a.id = `+alias+`.document_id)`, param, "page_artifact_visibility") +
		` then ` + alias + `.document_id::text end`
}

// PageCommentScopes reads body scopes; PageReplyBlocks owns the quoted sources' scopes.
func PageCommentScopes(ids, param string) string {
	return `(select l.id, ` + keyedCommentFactScope("body", param) + ` as body_scope, null::text as block_scope
		from unnest(` + ids + `::uuid[]) l(id)
		left ` + keyedCommentFactJoin("body", "l.id") + `)`
}
