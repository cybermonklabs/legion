package refs

// A cached answer that names the document each of its texts resolves against (ScopeColumn) is
// keyed by what that document depends on, so that no cache answers one reader with a document
// read before something it depends on moved, or with another reader's. The evidence below is
// that key's part: for one reference source, every input ScopeOf reads to answer any reader, as
// text, read inside the statement that already computes the key. It names no reader; the key
// carries the reader beside it (VisibilityArg).
//
// It is read through the same expressions and the same walk as ScopeOf and ScopeColumn (askScope,
// askScopeFrom, messageScopeFrom, commentScopeWalk), with no visibility test: a reader's walk of a
// comment's chain stops at the first comment that reader may not see, which is a comment of the
// chain the walk with no test reads, so the walk with no test reads every comment, document and
// spec any reader's walk reads. Each node among them carries the store's evidence of who may see
// it (visibilityEvidence), whether or not any reader's answer names it today, so an answer that
// moves from a document to none, or from none to a document, moves the evidence too.

// sourceEvidence is the evidence of the source of kind kind whose id is scope_source.id, the row
// ScopeEvidence and ScopeEvidenceByKind name their source by: text, the kind and the id with what
// the source's scope is read from, and null for a kind whose sources belong to no document. A
// position the store holds nothing for - a source no row holds, a document no artifact row holds
// - is a null in its place (a record's text spells a null as nothing and an empty text as ""),
// so the evidence of a source that holds nothing differs from that of one that holds something.
//
//   - a document version: its id alone, the whole of what ScopeOf reads of it;
//   - an ask: the ask, the document its scope names (askScope) with that document's address, and
//     the visibility evidence of both, the two nodes ScopeOf tests;
//   - a comment: one entry per comment of its chain, in order, as far as the walk with no test
//     goes: the comment, the document it names itself, the comment it replies to and its
//     visibility evidence; the document it names with that document's address and evidence; and,
//     for a thread's root that names no document, the one comment whose answer its issue's spec
//     decides, that spec with its address and evidence. Everything else a comment's scope is
//     read from - its anchor, the document that owns it, the ask it replies to and that ask's
//     block, anchor, owner and issue spec - reaches its answer only through the document it names
//     itself (commentOwnScope), which is here;
//   - an issue message: the message, its issue's spec with that spec's address, and the visibility
//     evidence of both; none where its issue holds no spec, or where it is on no issue.
func sourceEvidence(kind string) string {
	switch kind {
	case "artifact":
		return `row('artifact'::text, scope_source.id)::text`
	case "ask":
		return `row('ask'::text, scope_source.id, (select row(k.id, ` + askScope + `, s.id, s.ref_key, ` +
			visibilityEvidence("ask", `k.id::text`) + `, ` + visibilityEvidence("artifact", `s.ref_key`) + `)::text
			` + askScopeFrom(`scope_source.id`, nil) + `))::text`
	case "comment":
		return `row('comment'::text, scope_source.id, (with recursive ` + commentScopeWalk(`scope_source.id`, nil) + `
			select array_agg(row(w.id, w.own_doc, w.reply_to, ` + visibilityEvidence("comment", `w.id::text`) + `,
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
// today. It is null for a kind ScopeOf answers no document for, and a text for every source of a
// kind it does, a source no row holds among them. It names no reader: a key built from it carries
// the reader beside it (VisibilityArg), since what the source resolves against depends on who
// reads it (ScopeOf).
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

// A comment list a server keeps between reads (api's commentListCache) holds each row as one
// reader's build wrote it, the documents the row names among it (ScopeColumn). The store's
// triggers mark every comment whose scope reads a row or a visibility a write moved
// (20261221015005_comment_list_scope_marks), so a kept row no mark names holds the documents a
// build would read for its reader; what such a row cannot tell is whether another reader reads
// other documents. sourceReaderBound tells it.

// sourceReaderBound is whether the scope of the source of kind kind whose id is scope_source.id
// can answer one reader otherwise than another: whether a node the walk with no test reads - the
// source, each comment of its chain, and each ask, message and document its scope is read from -
// is reserved for its author (reservedNode). A reader's walk is the walk with no test as far as
// the first node that reader may not see, and a node no author reserved is one every reader sees,
// so where the walk with no test passes no reserved node every reader's walk is that walk and
// answers alike. It reads the nodes sourceEvidence reads the visibility of. A document version,
// whose scope is its own id, and a kind whose sources belong to no document answer false.
func sourceReaderBound(kind string) string {
	switch kind {
	case "ask":
		return `coalesce((select ` + reservedNode("ask", `k.id::text`) + ` or ` + reservedNode("artifact", `s.ref_key`) + `
			` + askScopeFrom(`scope_source.id`, nil) + `), false)`
	case "comment":
		return `coalesce((with recursive ` + commentScopeWalk(`scope_source.id`, nil) + `
			select bool_or(` + reservedNode("comment", `w.id::text`) + `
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
