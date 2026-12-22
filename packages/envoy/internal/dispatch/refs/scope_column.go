package refs

import (
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// This file states the scope of a stored reference source as SQL, for the reads that answer it
// and for the evidence a cached answer is keyed by: ScopeOf, which sends a statement of its own
// for one source; ScopeColumn, which another read's statement carries as a column, so that a list
// names the document of each text it returns and sends no statement more; CommentScopes
// (comment_scopes.go), which a comment list's statement carries for all its comments at once; and
// ScopeEvidence (scope_evidence.go), every input those read to answer any reader. What they share
// is here: the tests a reader's scope makes (scopeVisibility), an ask's and a message's read
// (askScopeFrom, messageScopeFrom), what one step of a comment's walk reads (commentStepJoins,
// commentStepTests), the walk itself (commentScopeWalk), a value read for whichever kind a row's
// source is (sourceByKind) and the item a reply's block names (replyBlockHolder).

// scopeVisibility renders the registry's predicate of one node kind over address (VisibleKind)
// for the reader a scope read answers. It is nil for a read that answers no reader - the
// index-time resolver's (scopeOf for no person) - which tests nothing and binds no credential.
type scopeVisibility func(kind, address string) string

// scopeVisibleTo is the predicates of who, whose credential is bound among args when the first of
// them renders (queryArgs.visible), and nil for no person.
func scopeVisibleTo(args *queryArgs, who *model.Actor) scopeVisibility {
	if who == nil {
		return nil
	}
	return func(kind, address string) string { return args.visible(who, kind, address) }
}

// scopeVisibleAt is the predicates of the reader whose credential the caller of the statement
// binds at param (VisibilityArg).
func scopeVisibleAt(param string) scopeVisibility {
	return func(kind, address string) string { return VisibleKind(kind, address, param) }
}

// of is the predicate as a value a select list reads: `true` for no reader.
func (visible scopeVisibility) of(kind, address string) string {
	if visible == nil {
		return "true"
	}
	return visible(kind, address)
}

// and is the predicate as one more term of a where clause: nothing for no reader.
func (visible scopeVisibility) and(kind, address string) string {
	if visible == nil {
		return ""
	}
	return ` and ` + visible(kind, address)
}

// askScopeFrom is the from and the where of the read of a stored ask's scope, the ask whose id
// is the SQL expression id: the ask with its issue's spec (askScopeJoin) and, as s, the document
// its scope names (askScope), kept where the reader may see the ask and that document. Its
// caller writes the select list, askScope: null for an ask on no document. An ask no row holds,
// one the reader may not see and one whose document the reader may not see answer no row.
func askScopeFrom(id string, visible scopeVisibility) string {
	return `from asks k ` + askScopeJoin + `
			left join artifacts s on s.id = ` + askScope + `
			where k.id = ` + id + visible.and("ask", `k.id::text`) + visible.and("artifact", `s.ref_key`)
}

// messageScopeFrom is the from and the where of the read of a stored message's scope, the
// message whose id is the SQL expression id: the message with, as s, the spec of its issue
// (messageScopeJoin), kept where the reader may see the message and that spec. Its caller writes
// the select list, s.id. A message no row holds, one on no issue or on an issue that holds no
// spec, one the reader may not see and one whose spec the reader may not see answer no row.
func messageScopeFrom(id string, visible scopeVisibility) string {
	return `from messages m ` + messageScopeJoin + `
			where m.id = ` + id + visible.and("message", `m.id::text`) + visible.and("artifact", `s.ref_key`)
}

// commentStepJoins are the sides one step of a stored comment's walk reads beside the comment
// aliased c: the ask it replies to with that ask's scope (commentOwnScopeJoin), the spec of its
// issue as cs (commentSpecJoin) and, as own, the document it names itself (commentOwnScope),
// joined for the test of whether the reader may see it (commentStepTests). Each is a left join
// on a unique key, so a step reads one row of its comment.
var commentStepJoins = commentOwnScopeJoin + ` ` + commentSpecJoin + `
		left join artifacts own on own.id = ` + commentOwnScope

// commentStepTests are the three tests one step of that walk makes for its reader, over
// commentStepJoins: whether the reader may see the document the comment names itself (own) and
// the spec of its issue (spec), each a value of the step's select list, and whether the reader
// may see the comment, a term of the step's where clause (comment). Both walks render their
// reader's tests here: the one ScopeOf sends (commentScope) and the one a list's column nests
// (commentScopeWalk).
func commentStepTests(visible scopeVisibility) (own, spec, comment string) {
	return visible.of("artifact", `own.ref_key`), visible.of("artifact", `cs.ref_key`), visible.and("comment", `c.id::text`)
}

// commentScopeWalk is the walk of a stored comment's scope as three relations of one statement,
// written after `with recursive`, for the comment whose id is the SQL expression start:
//
//   - walk holds one row per comment the walk reads, the first at depth 1: what that comment
//     says about its scope (commentScope's walk reads the same of each comment). A row is
//     followed by its parent's while it names no document, replies to a comment, and that
//     comment is not on the path already (a loop) and is one the reader may see;
//   - ending is the deepest row, selected by its unique depth so a list plans no per-row sort;
//   - resolved is the scope that row decides, as doc_id, by scopeStep's rule: the document the
//     comment names itself; else none where it replies to a comment, which the walk could not
//     follow - a loop, or a parent no row holds or the reader may not see; else the spec of its
//     issue. A document the reader may not see is none, and ends the walk as one the reader may
//     see does, so the walk never passes it for a document of an ancestor.
//
// resolved holds no row where walk holds none: a comment no row holds, or one the reader may not
// see. It is commentScope's walk without the owner columns that statement reads beside it
// (ScopeMeta), and the two must agree on every shape and for every reader
// (TestScopesOfAgreesWithScopeOf).
//
// Only a row that can end the walk at its issue's spec - a thread's root that names no document
// (own joins none) - makes the test of that spec, which resolved reads of no other row: a list
// evaluates the walk for each of its rows, and every other row of a chain would read the store
// for a test nothing reads.
func commentScopeWalk(start string, visible scopeVisibility) string {
	ownVisible, specVisible, commentVisible := commentStepTests(visible)
	step := commentOwnScope + `, ` + ownVisible + `, c.reply_to, cs.id, case when c.reply_to is null and own.id is null then ` + specVisible + ` end`
	return `walk (depth, id, own_doc, own_visible, reply_to, spec_doc, spec_visible, path) as (
			select 1, c.id, ` + step + `, array[c.id]
			from comments c ` + commentStepJoins + `
			where c.id = ` + start + commentVisible + `
			union all
			select w.depth + 1, c.id, ` + step + `, w.path || c.id
			from walk w
			join comments c on c.id = w.reply_to ` + commentStepJoins + `
			where w.own_doc is null
			  and w.reply_to is not null
			  and not (w.reply_to = any(w.path))` + commentVisible + `
		),
		ending as (
			select own_doc, own_visible, reply_to, spec_doc, spec_visible
			from walk
			where depth = (select max(depth) from walk)
		),
		resolved as (
			select case
			         when e.own_doc is not null then case when e.own_visible then e.own_doc end
			         when e.reply_to is not null then null::uuid
			         when e.spec_doc is not null then case when e.spec_visible then e.spec_doc end
			       end as doc_id
			from ending e
		)`
}

// scopedKinds are the kinds of reference source whose text belongs to a document: the kinds
// ScopeOf answers one for, and the arms of sourceByKind.
var scopedKinds = []string{"artifact", "ask", "comment", "message"}

// sourceByKind is a select of one value for a source whose kind is that of the row it is read
// beside: arm(kind) for the kind the SQL expression kind, of type text, names, over the source as
// scope_source, whose id is the SQL expression id, and null for a kind that is none of
// scopedKinds. Only the arm of the row's own kind is evaluated for it. name follows the value in
// the select list: ` as <column>`, or "" for none. ScopeColumnByKind and ScopeEvidenceByKind read
// through it.
func sourceByKind(kind, id, name string, arm func(scoped string) string) string {
	var arms strings.Builder
	for _, scoped := range scopedKinds {
		arms.WriteString(` when '` + scoped + `' then ` + arm(scoped))
	}
	return `(select case scope_source.kind` + arms.String() + ` end` + name + ` from (select ` + kind + ` as kind, ` + id + ` as id) scope_source)`
}

// sourceScope is the scope of the source of kind kind whose id is scope_source.id, the row
// ScopeColumn and ScopeColumnByKind name their source by: an SQL expression of type text, by
// ScopeOf's rule for that kind, and null for a kind whose sources belong to no document. The
// reads it nests are the ones ScopeOf sends (askScopeFrom, messageScopeFrom) and the walk of a
// comment's chain as one relation (commentScopeWalk), each keyed by the source's id.
func sourceScope(kind string, visible scopeVisibility) string {
	switch kind {
	case "artifact":
		return `scope_source.id::text`
	case "ask":
		return `(select ` + askScope + `::text ` + askScopeFrom(`scope_source.id`, visible) + `)`
	case "comment":
		return `(with recursive ` + commentScopeWalk(`scope_source.id`, visible) + `
		select doc_id::text from resolved)`
	case "message":
		return `(select s.id::text ` + messageScopeFrom(`scope_source.id`, visible) + `)`
	}
	return `null::text`
}

// ScopeColumn is ScopeOf as a column of a read's own statement: an SQL expression of type text
// whose value is the id of the document the text of one reference source of kind kind belongs
// to, the document a `#id` in that text resolves against, and null where ScopeOf answers "". A
// read that returns the texts of comments, asks or messages selects it beside each row, so the
// list names each text's document inside the statement it already sends: the expression is
// evaluated for each row of that statement, and no read sends a statement for each text.
//
// id is the SQL expression of the source's id, of type uuid: a column of the row the read
// already selects (`c.id`), whatever alias that row has, since the expression reads id once,
// under a name of its own (scope_source), and names no alias of the read's. A read that holds
// the id as text passes store.CastableUUID of it, which is null, and so names no document, for
// a text ::uuid does not read; ScopeOf reads one spelling more, `urn:uuid:`, which no id this
// server stores or answers is written in (canonicalUUID).
//
// param is the placeholder the read binds VisibilityArg of its reader at. The scope of a
// document version, and of a kind that has none, tests nothing of the reader and so reads no
// param: a statement that binds the credential for this column alone binds none for those
// kinds, since Postgres refuses a parameter that no part of a statement reads.
//
// The value is ScopeOf's for that reader, by the same rules, read through the same expressions
// (askScope, commentOwnScope and their joins) and the same predicates (VisibleKind):
//
//   - a document version (kind "artifact"): that document, read or not, as ScopeOf answers it;
//   - an ask: the document its block is on, else the one it is anchored to, else the one that
//     owns it, else its issue's spec (askScope);
//   - a comment: the document it names itself (commentOwnScope), else the scope of the first
//     comment up its chain of replies that names one, else the spec of the issue of the thread's
//     root, the chain walked in one recursive relation (commentScopeWalk). A chain that loops
//     before a comment of it names a document has none;
//   - an issue message: its issue's spec, and none for a message on no issue;
//   - any other kind: null.
//
// An ask, a comment or a message the reader may not see has none, as one no row holds has none,
// and so has one whose walk passes through a comment the reader may not see or ends at a
// document the reader may not see. An anchor whose artifact_id is no uuid names no document
// (store.CastableUUID), so one such row does not fail the statement of the whole list.
//
// The two must agree on every shape and for every reader (TestScopesOfAgreesWithScopeOf).
//
// The column is named text_scope in the read's select list: unnamed, it would take the name of
// the column its inner select reads (a message's is s.id, so `id`), and a read that orders by a
// column of its own named id would find two.
func ScopeColumn(kind, id, param string) string {
	return `(select ` + sourceScope(kind, scopeVisibleAt(param)) + ` as text_scope from (select ` + id + ` as id) scope_source)`
}

// ScopeColumnByKind is ScopeColumn for a read whose rows are sources of more than one kind: kind
// is the SQL expression of the source's kind, of type text, a column of the row as id is, and
// the value is what ScopeColumn answers for the kind that row holds, null for a kind that is
// none of scopedKinds. Only the arm of the row's own kind is evaluated for it (sourceByKind).
func ScopeColumnByKind(kind, id, param string) string {
	visible := scopeVisibleAt(param)
	return sourceByKind(kind, id, ` as text_scope`, func(scoped string) string { return sourceScope(scoped, visible) })
}

// ReplyBlockScopeColumn is the document the text of the block a reply answers resolves against,
// for the reader whose credential param binds: the scope of the item that holds the block
// (ScopeColumnByKind), as replyBlockHolder reads it from column, the reply's replies_to_block. A
// block's text is its holder's, so it resolves where its holder's does. It is null for a reply
// that names no block.
func ReplyBlockScopeColumn(column, param string) string {
	kind, id := replyBlockHolder(column)
	return ScopeColumnByKind(kind, id, param)
}

// replyBlockHolder is the kind and the id of the item that holds the block a reply answers, as SQL
// expressions over column, the reply's replies_to_block, which names the block's node as
// `<item kind>/<item uuid>#<block id>` (text.TargetID): the kind is the part before the slash, and
// the id the part between the slash and the `#`, read through store.CastableUUID, so a stored
// value that names no uuid names no item, as an id ScopeOf cannot read names none.
func replyBlockHolder(column string) (kind, id string) {
	return `split_part(` + column + `, '/', 1)`, store.CastableUUID(`split_part(split_part(` + column + `, '/', 2), '#', 1)`)
}
