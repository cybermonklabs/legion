package refs

import (
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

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
//   - a comment: one entry per comment of its chain, as far as the walk with no test goes: its
//     depth, the comment, the document it names itself, the comment it replies to and its
//     visibility evidence; the document it names with that document's address and evidence; and,
//     for a thread's root that names no document, the one comment whose answer its issue's spec
//     decides, that spec with its address and evidence. Everything else a comment's scope is
//     read from - its anchor, the document that owns it, the ask it replies to and that ask's
//     block, anchor, owner and issue spec - reaches its answer only through the document it names
//     itself (commentOwnScope), which is here. The entries are aggregated with no sort, in the
//     order the scan of walk reads them, which is the order the recursion appended them; each
//     carries its depth, so the entries describe one chain in whatever order they stand, and no
//     two chains give one evidence;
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
			select array_agg(row(w.depth, w.id, w.own_doc, w.reply_to, ` + visibilityEvidence("comment", `w.id::text`) + `,
			       (select row(scope_own.id, scope_own.ref_key, ` + visibilityEvidence("artifact", `scope_own.ref_key`) + `)::text
			        from artifacts scope_own where scope_own.id = w.own_doc),
			       case when w.own_doc is null and w.reply_to is null then
			         (select row(scope_spec.id, scope_spec.ref_key, ` + visibilityEvidence("artifact", `scope_spec.ref_key`) + `)::text
			          from artifacts scope_spec where scope_spec.id = w.spec_doc)
			       end)::text)::text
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
// none of scopedKinds. Only the arm of the row's own kind is evaluated for it.
func ScopeEvidenceByKind(kind, id string) string {
	var arms strings.Builder
	for _, scoped := range scopedKinds {
		arms.WriteString(` when '` + scoped + `' then ` + sourceEvidence(scoped))
	}
	return `(select case scope_source.kind` + arms.String() + ` end from (select ` + kind + ` as kind, ` + id + ` as id) scope_source)`
}

// CommentListScopeEvidence is the evidence of a list of comments, as one SQL expression of type
// text: the md5 of each comment's own evidence (ScopeEvidence) and that of the item whose block it
// replies to (replies_to_block), in the order of the comments' ids, and null where no comment is
// listed. A reply's quote of a block names that block's item's document, read for the reader
// apart from the reply's own (ScopeOf of the item: an ask's, which tests the ask's own node, or a
// comment's), so a list that answers both depends on both. where is the caller's own SQL
// predicate over comments aliased c, which the expression reads as given.
//
// A block's node is spelled `<kind>/<uuid>#<block>` (text.TargetID): the item's kind is the part
// before the slash and its id the part between the slash and the `#`, read through
// store.CastableUUID, so a stored value that names no uuid names no item, as an id ScopeOf cannot
// read names none. Each comment is walked on its own, its whole chain, wherever its parents and
// the documents it names belong.
func CommentListScopeEvidence(where string) string {
	holder := `c.replies_to_block`
	quoted := ScopeEvidenceByKind(`split_part(`+holder+`, '/', 1)`,
		store.CastableUUID(`split_part(split_part(`+holder+`, '/', 2), '#', 1)`))
	return `(select md5(string_agg(row(c.id, ` + ScopeEvidence("comment", `c.id`) + `, ` + quoted + `)::text, ',' order by c.id))
		from comments c where (` + where + `))`
}
