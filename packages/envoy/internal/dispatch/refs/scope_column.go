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

func commentOwnScopeFor(visible scopeVisibility, relations scopeRelations) string {
	if visible == nil {
		return commentOwnScope
	}
	return commentOwnScopeOf(`case when ` + askReservedFromUsing(visible, relations) + ` then null::uuid else ` + askScope + ` end`)
}

func askReservedFrom(visible scopeVisibility) string {
	return askReservedFromUsing(visible, scopeRelations{})
}

func askReservedFromUsing(visible scopeVisibility, relations scopeRelations) string {
	return `(k.id is not null and k.block_artifact_id is null and not ` + visible("ask", `k.id::text`) + `
		and exists (select 1 from ` + relations.documentFrom("scope_anchor", store.CastableUUID(`k.anchor->>'artifact_id'`)) + `
			and ` + visible("artifact", `scope_anchor.ref_key`) + `))`
}

func commentStepJoins(visible scopeVisibility, relations scopeRelations) string {
	return relations.commentOwnJoin() + ` ` + relations.specJoin("left join", "cs", "c") + `
		` + relations.documentJoin("left join", "own", commentOwnScopeFor(visible, relations), "")
}

func commentStepTests(visible scopeVisibility) (own, spec, comment string) {
	return `own.id is not null and ` + visible.of("artifact", `own.ref_key`), visible.of("artifact", `cs.ref_key`), visible.and("comment", `c.id::text`)
}

func commentScopeWalk(start string, visible scopeVisibility, relations scopeRelations) string {
	return commentScopeWalkUsing(start, visible, commentStepJoins(visible, relations), commentOwnScopeFor(visible, relations), `c.reply_to`, `cs.id`, "", "")
}

func commentScopeWalkUsing(start string, visible scopeVisibility, joins, own, reply, spec, blocked, readable string) string {
	ownVisible, specVisible, commentVisible := commentStepTests(visible)
	blockColumn, blockValue, blockFollow, blockResult := "", "", "", ""
	if blocked != "" {
		blockColumn, blockValue = ", blocked", ", "+blocked
		blockFollow = ` and not w.blocked`
		blockResult = `
			         when e.blocked then null::uuid`
	}
	step := own + `, ` + ownVisible + `, ` + reply + `, ` + spec + `, case when ` + reply + ` is null and own.id is null then ` + specVisible + ` end` + blockValue
	return `walk (root_id, depth, id, own_doc, own_visible, reply_to, spec_doc, spec_visible` + blockColumn + `, path) as (
			select c.id, 1, c.id, ` + step + `, array[c.id]
			from comments c ` + joins + `
			where c.id = ` + start + commentVisible + readable + `
			union all
			select w.root_id, w.depth + 1, c.id, ` + step + `, w.path || c.id
			from walk w
			join comments c on c.id = w.reply_to ` + joins + `
			where w.own_doc is null
			  and w.reply_to is not null
			  and not (w.reply_to = any(w.path))` + blockFollow + commentVisible + readable + `
		),
		ending as (
			select distinct on (root_id) root_id, own_doc, own_visible, reply_to, spec_doc, spec_visible` + blockColumn + `
			from walk
			order by root_id, depth desc
		),
		resolved as (
			select e.root_id as source_id, case` + blockResult + `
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

type loaderScopeAccess struct {
	seen      string
	viewer    func() string
	visible   scopeVisibility
	relations scopeRelations
}

func (scope loaderScopeAccess) visibility() scopeVisibility {
	if scope.visible != nil {
		return scope.visible
	}
	return scopeVisibleAt(scope.seen)
}

func (scope loaderScopeAccess) readable(kind, id string) string {
	return nodeRegistry[kind].access(`(`+id+`)::text`, scope.seen, scope.viewer)
}

func (scope loaderScopeAccess) document(id string) string {
	return `(select case when scope_document.id is null
			or not ` + scope.visibility().of("artifact", `scope_document.ref_key`) + `
			or ` + scope.readable("artifact", `scope_document.id`) + `
			then scope_operand.id end
		from (select ` + id + ` as id) scope_operand
		` + scope.relations.documentJoin("left join", "scope_document", `scope_operand.id`, "") + `)`
}

func (scope loaderScopeAccess) commentWalk(start string, visible scopeVisibility) string {
	askReadable := scope.readable("ask", `k.id`)
	askVisible := visible.of("ask", `k.id::text`)
	askDocumentVisible := visible.of("artifact", `(select scope_ask_document.ref_key from `+scope.relations.documentFrom("scope_ask_document", askScope)+`)`)
	anchorReadable := `exists (select 1 from ` + scope.relations.documentFrom("scope_anchor", store.CastableUUID(`k.anchor->>'artifact_id'`)) + `
		and ` + visible.of("artifact", `scope_anchor.ref_key`) + ` and ` + scope.readable("artifact", `scope_anchor.id`) + `)`
	askOnlySpec := `k.issue_key = c.issue_key and ks.id is not null and coalesce(` + askDocuments("k") + `) is null`
	replyDocument := `coalesce(` + commentOwnScope + `, case when c.reply_to is null then cs.id end)`
	replyDocumentVisible := visible.of("artifact", `(select scope_reply_document.ref_key from `+scope.relations.documentFrom("scope_reply_document", replyDocument)+`)`)
	replyAuthorVisible := `coalesce((select ` + replyDocumentVisible + ` from comments c ` + scope.relations.commentOwnJoin() + ` ` + scope.relations.specJoin("left join", "cs", "c") + `
		where c.id = scope_reply.id), true)`
	reply := `case when not ` + visible.of("comment", `c.reply_to::text`) + `
		or not coalesce((select ` + replyAuthorVisible + ` from comments scope_reply where scope_reply.id = c.reply_to), true)
		or ` + scope.readable("comment", `c.reply_to`) + `
		or not exists (select 1 from comments scope_reply where scope_reply.id = c.reply_to)
		then c.reply_to end`
	joins := scope.relations.commentOwnJoin() + ` ` + scope.relations.specJoin("left join", "cs", "c") + `
		cross join lateral (select ` + commentOwnScopeOf(`null::uuid`) + ` as doc offset 0) scope_direct
		cross join lateral (
			select coalesce(scope_direct.doc, case when (` + askVisible + ` and ` + askReadable + `) or (` + askOnlySpec + `) then ` + askScope + ` end) as own_doc,
			       ` + reply + ` as reply_to, ` + scope.document(`cs.id`) + ` as spec_doc,
			       scope_direct.doc is null and k.id is not null
			         and (not ` + askVisible + ` or not ` + askReadable + ` and not ` + askDocumentVisible + `)
			         and not (k.block_artifact_id is null and not ` + askVisible + ` and ` + anchorReadable + `)
			         and not (` + askOnlySpec + `) as blocked
			offset 0
		) scope_step
		` + scope.relations.documentJoin("left join", "own", `scope_step.own_doc`, scope.readable("artifact", `own.id`))
	return commentScopeWalkUsing(start, visible, joins, `scope_step.own_doc`, `scope_step.reply_to`, `scope_step.spec_doc`,
		`scope_step.blocked`, ` and `+scope.readable("comment", `c.id`))
}

func (scope loaderScopeAccess) source(kind string) string {
	if kind == "artifact" {
		return `scope_source.id::text`
	}
	rows := scope.sourceRows(kind, `scope_source.id`)
	if rows == "" {
		return `null::text`
	}
	return `(select scope_result.doc_id::text from (` + rows + `) scope_result)`
}

func (scope loaderScopeAccess) sourceRows(kind, start string) string {
	visible := scope.visibility()
	switch kind {
	case "ask":
		return `select k.id as source_id, s.id as doc_id ` + askScopeFromUsing(start, visible, scope.relations) +
			` and ` + scope.readable("ask", `k.id`) + ` and ` + scope.readable("artifact", `s.id`)
	case "comment":
		return `with recursive ` + scope.commentWalk(start, visible) + `
			select source_id, doc_id from resolved`
	case "message":
		return `select m.id as source_id, ` + scope.document(`s.id`) + ` as doc_id ` + messageScopeFromUsing(start, visible, scope.relations) +
			` and ` + scope.readable("message", `m.id`)
	}
	return ""
}

func loaderScopeColumn(kind, id, seen string, viewer func() string) string {
	scope := loaderScopeAccess{seen: seen, viewer: viewer}
	return `(select ` + scope.source(kind) + ` as text_scope from (select ` + id + ` as id) scope_source)`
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
// document the reader may not see. A comment's ask reserved for its author that holds no block and
// is anchored to a document the reader may see adds nothing for a reader it is reserved from: the
// comment resolves from its own remaining inputs. A selected document that no row of artifacts
// holds gives none too, and the choice never falls to a lower-precedence document. An anchor whose
// artifact_id is no uuid names no document (store.CastableUUID), so one such row does not fail the
// statement of the whole list.
//
// The two must agree on every shape and for every reader (TestScopesOfAgreesWithScopeOf).
//
// Project and conversation access belong to the caller's read contract, not ScopeOf's. A paged
// Referenced by read supplies its existing viewer through nodeScopes and loaderScopeAccess: an
// intermediate comment or ask that access hides adds nothing, and the source resolves from its
// own remaining inputs, while a selected document that access refuses gives no document and never
// a lower-precedence one. A comment's ask the reader may not read, on the comment's own issue and
// holding no block, valid anchor or owner, gives that issue's spec in the ask's place, and the
// walk never passes it. An author-visibility refusal of a selected document, or a selected
// document no row holds, also ends the resolution with no document.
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
