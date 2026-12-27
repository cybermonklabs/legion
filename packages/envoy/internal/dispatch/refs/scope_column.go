package refs

import (
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type scopeVisibility func(kind, address string) string

func scopeVisibleTo(args *queryArgs, who *model.Actor) scopeVisibility {
	if who == nil {
		return nil
	}
	return func(kind, address string) string { return args.visible(who, kind, address) }
}

func scopeVisibleAt(param string) scopeVisibility {
	return func(kind, address string) string { return VisibleKind(kind, address, param) }
}

func (visible scopeVisibility) of(kind, address string) string {
	if visible == nil {
		return "true"
	}
	return visible(kind, address)
}

func (visible scopeVisibility) and(kind, address string) string {
	if visible == nil {
		return ""
	}
	return ` and ` + visible(kind, address)
}

func askScopeFrom(id string, visible scopeVisibility) string {
	return askScopeFromUsing(id, visible, scopeRelations{})
}

func askScopeFromUsing(id string, visible scopeVisibility, relations scopeRelations) string {
	return `from asks k ` + relations.specJoin("left join", "ks", "k") + `
			` + relations.documentJoin("left join", "s", askScope, "") + `
			where k.id = ` + id + visible.and("ask", `k.id::text`) + visible.and("artifact", `s.ref_key`)
}

func messageScopeFrom(id string, visible scopeVisibility) string {
	return messageScopeFromUsing(id, visible, scopeRelations{})
}

func messageScopeFromUsing(id string, visible scopeVisibility, relations scopeRelations) string {
	return `from messages m ` + relations.specJoin("join", "s", "m") + `
			where m.id = ` + id + visible.and("message", `m.id::text`) + visible.and("artifact", `s.ref_key`)
}

func commentStepJoins(relations scopeRelations) string {
	return relations.commentOwnJoin() + ` ` + relations.specJoin("left join", "cs", "c") + `
		` + relations.documentJoin("left join", "own", commentOwnScope, "")
}

func commentStepTests(visible scopeVisibility) (own, spec, comment string) {
	return visible.of("artifact", `own.ref_key`), visible.of("artifact", `cs.ref_key`), visible.and("comment", `c.id::text`)
}

func commentScopeWalk(start string, visible scopeVisibility, relations scopeRelations) string {
	ownVisible, specVisible, commentVisible := commentStepTests(visible)
	joins := commentStepJoins(relations)
	step := commentOwnScope + `, ` + ownVisible + `, c.reply_to, cs.id, case when c.reply_to is null and own.id is null then ` + specVisible + ` end`
	return `walk (root_id, depth, id, own_doc, own_visible, reply_to, spec_doc, spec_visible, path) as (
			select c.id, 1, c.id, ` + step + `, array[c.id]
			from comments c ` + joins + `
			where c.id = ` + start + commentVisible + `
			union all
			select w.root_id, w.depth + 1, c.id, ` + step + `, w.path || c.id
			from walk w
			join comments c on c.id = w.reply_to ` + joins + `
			where w.own_doc is null
			  and w.reply_to is not null
			  and not (w.reply_to = any(w.path))` + commentVisible + `
		),
		ending as (
			select distinct on (root_id) root_id, own_doc, own_visible, reply_to, spec_doc, spec_visible
			from walk
			order by root_id, depth desc
		),
		resolved as (
			select e.root_id as source_id, case
			         when e.own_doc is not null then case when e.own_visible then e.own_doc end
			         when e.reply_to is not null then null::uuid
			         when e.spec_doc is not null then case when e.spec_visible then e.spec_doc end
			       end as doc_id
			from ending e
		)`
}

var scopedKinds = []string{"artifact", "ask", "comment", "message"}

func sourceByKind(kind, id, name string, arm func(scoped string) string) string {
	var arms strings.Builder
	for _, scoped := range scopedKinds {
		arms.WriteString(` when '` + scoped + `' then ` + arm(scoped))
	}
	return `(select case scope_source.kind` + arms.String() + ` end` + name + ` from (select ` + kind + ` as kind, ` + id + ` as id) scope_source)`
}

func sourceScope(kind string, visible scopeVisibility) string {
	if kind == "artifact" {
		return `scope_source.id::text`
	}
	rows := sourceScopeRows(kind, `scope_source.id`, visible, scopeRelations{})
	if rows == "" {
		return `null::text`
	}
	return `(select scope_result.doc_id::text from (` + rows + `) scope_result)`
}

func sourceScopeRows(kind, start string, visible scopeVisibility, relations scopeRelations) string {
	switch kind {
	case "ask":
		return `select k.id as source_id, s.id as doc_id ` + askScopeFromUsing(start, visible, relations)
	case "comment":
		return `with recursive ` + commentScopeWalk(start, visible, relations) + `
			select source_id, doc_id from resolved`
	case "message":
		return `select m.id as source_id, s.id as doc_id ` + messageScopeFromUsing(start, visible, relations)
	}
	return ""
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

func replyBlockHolder(column string) (kind, id string) {
	return `split_part(` + column + `, '/', 1)`, store.CastableUUID(`split_part(split_part(` + column + `, '/', 2), '#', 1)`)
}
