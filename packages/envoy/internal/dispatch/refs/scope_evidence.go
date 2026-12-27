package refs

import "github.com/sjawhar/envoy/internal/dispatch/store"

func commentEvidenceWalk(start string) string {
	own := commentOwnScopeOf(`case when k.block_artifact_id is null and ` + store.CastableUUID(`k.anchor->>'artifact_id'`) + ` is not null
		and ` + reservedNode("ask", `k.id::text`) + ` then null::uuid else ` + askScope + ` end`)
	joins := commentOwnScopeJoin + ` ` + commentSpecJoin + `
		left join artifacts own on own.id = ` + own
	return commentScopeWalkUsing(start, nil, joins, own, `c.reply_to`, `cs.id`, "", "")
}

func commentAskReserved(id string) string {
	return `coalesce((select ` + reservedNode("ask", `c.ask_id::text`) + ` from comments c
		where c.id = ` + id + ` and ` + commentOwnScopeOf(`null::uuid`) + ` is null), false)`
}

func sourceEvidence(kind string) string {
	switch kind {
	case "artifact":
		return `row('artifact'::text, scope_source.id)::text`
	case "ask":
		return `row('ask'::text, scope_source.id, (select row(k.id, ` + askScope + `, s.id, s.ref_key, ` +
			visibilityEvidence("ask", `k.id::text`) + `, ` + visibilityEvidence("artifact", `s.ref_key`) + `)::text
			` + askScopeFrom(`scope_source.id`, nil) + `))::text`
	case "comment":
		return `row('comment'::text, scope_source.id, (with recursive ` + commentEvidenceWalk(`scope_source.id`) + `
			select array_agg(row(w.id, w.own_doc, w.reply_to, ` + visibilityEvidence("comment", `w.id::text`) + `,
			       (select row(k.id, ` + askScope + `, ` + visibilityEvidence("ask", `k.id::text`) + `,
			          (select row(scope_ask.id, scope_ask.ref_key, ` + visibilityEvidence("artifact", `scope_ask.ref_key`) + `)::text
			           from artifacts scope_ask where scope_ask.id = ` + askScope + `))::text
			        from comments c ` + commentOwnScopeJoin + ` where c.id = w.id and ` + commentOwnScopeOf(`null::uuid`) + ` is null),
			       (select row(scope_own.id, scope_own.ref_key, ` + visibilityEvidence("artifact", `scope_own.ref_key`) + `)::text
			        from artifacts scope_own where scope_own.id = w.own_doc),
			       case when w.own_doc is null and w.reply_to is null then
			         (select row(scope_spec.id, scope_spec.ref_key, ` + visibilityEvidence("artifact", `scope_spec.ref_key`) + `)::text
			          from artifacts scope_spec where scope_spec.id = w.spec_doc)
			       end)::text order by w.depth)::text
			from walk w))::text`
	case "message":
		return `row('message'::text, scope_source.id, (select row(m.id, s.id, s.ref_key, ` +
			visibilityEvidence("message", `m.id::text`) + `, ` + visibilityEvidence("artifact", `s.ref_key`) + `)::text
			` + messageScopeFrom(`scope_source.id`, nil) + `))::text`
	}
	return `null::text`
}

// ScopeEvidence is an SQL expression of type text whose value moves whenever anything ScopeOf
// reads to answer any reader, for the reference source of kind kind whose id is the SQL expression
// id, moves: the rows its scope is read from and, for each comment, ask, message and document
// among them, the store's evidence of who may see it, whether or not any reader's answer names it
// today. A comment's evidence holds the ask it answers, with that ask's visibility and selected
// document; where that ask is reserved for its author, holds no block and is anchored to a
// document, it also holds the comment's own issue's spec and the chain past the ask, which a reader
// the ask is reserved from resolves from. It is null for a kind ScopeOf answers no document for,
// and a text for every source of a kind it does, a source no row holds among them. It names no
// reader: a key built from it carries the reader beside it (VisibilityArg), since what the source
// resolves against depends on who reads it (ScopeOf).
//
// id is the SQL expression of the source's id, of type uuid, as ScopeColumn takes it: a column of
// the row the read already selects (`c.id`), whatever alias that row has, since the expression
// reads id once, under a name of its own (scope_source), and names no alias of the read's.
//
// The evidence of a node's visibility is durable: it carries the newest seq of the node's
// `visibility` tuple (visibilityEvidence), so a node reserved for its author and then given back
// to its project moves the evidence twice and never back, and a key a read computed before the
// first move is no key of an answer read after it. The rows the evidence reads - a comment's
// reply and anchor, an ask's block, a document's address and which document is an issue's spec -
// are read as they stand: a write of one of them appends the event a key reads beside this.
//
// It is evaluated for each row of the read, with no statement of its own, and reads the store
// through its keys alone: each node one probe of graph_nodes' primary key and one of
// graph_tuples_values.
func ScopeEvidence(kind, id string) string {
	return `(select ` + sourceEvidence(kind) + ` from (select ` + id + ` as id) scope_source)`
}

// ScopeEvidenceByKind is ScopeEvidence for a read whose rows are sources of more than one kind:
// kind is the SQL expression of the source's kind, of type text, a column of the row as id is, and
// the value is what ScopeEvidence answers for the kind that row holds, null for a kind that is
// none of scopedKinds. Only the arm of the row's own kind is evaluated for it (sourceByKind).
func ScopeEvidenceByKind(kind, id string) string {
	return sourceByKind(kind, id, ``, sourceEvidence)
}

func sourceReaderBound(kind string) string {
	switch kind {
	case "ask":
		return `coalesce((select ` + reservedNode("ask", `k.id::text`) + ` or ` + reservedNode("artifact", `s.ref_key`) + `
			` + askScopeFrom(`scope_source.id`, nil) + `), false)`
	case "comment":
		return `coalesce((with recursive ` + commentEvidenceWalk(`scope_source.id`) + `
			select bool_or(` + reservedNode("comment", `w.id::text`) + ` or ` + commentAskReserved(`w.id`) + `
			       or coalesce((select ` + reservedNode("artifact", `scope_own.ref_key`) + `
			                    from artifacts scope_own where scope_own.id = w.own_doc), false)
			       or (w.own_doc is null and w.reply_to is null and coalesce((select ` + reservedNode("artifact", `scope_spec.ref_key`) + `
			                    from artifacts scope_spec where scope_spec.id = w.spec_doc), false)))
			from walk w), false)`
	case "message":
		return `coalesce((select ` + reservedNode("message", `m.id::text`) + ` or ` + reservedNode("artifact", `s.ref_key`) + `
			` + messageScopeFrom(`scope_source.id`, nil) + `), false)`
	}
	return `false`
}

// CommentScopesReaderBound is an SQL expression of type boolean: whether the documents of the
// comment whose id is the SQL expression id - its body's (ScopeColumn) and that of the block it
// quotes, whose node the SQL expression quotes holds (ReplyBlockScopeColumn) - can answer one
// reader otherwise than another (sourceReaderBound). It walks nothing where the store holds no node
// of those kinds that is not project (anyScopeNodeReserved), which the statement that carries it
// reads once.
func CommentScopesReaderBound(id, quotes string) string {
	kind, item := replyBlockHolder(quotes)
	return `(case when ` + anyScopeNodeReserved() + ` then (select ` + sourceReaderBound("comment") + ` from (select ` + id +
		` as id) scope_source) or coalesce(` + sourceByKind(kind, item, ``, sourceReaderBound) + `, false) else false end)`
}
