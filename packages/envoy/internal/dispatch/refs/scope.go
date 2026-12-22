package refs

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// askScope is the document an ask (aliased k) belongs to, its issue's spec joined as ks
// (askScopeJoin): AskScopeColumn, the one statement of an ask's scope that every read of a
// stored ask and of a queued one shares.
var (
	askScope     = AskScopeColumn("k", "ks")
	askScopeJoin = AskScopeJoin("k", "ks")
)

// commentOwnScope is the document a comment (aliased c) names itself: the one its anchor names,
// read through store.CastableUUID as an ask's anchor is (askDocuments), the one that owns it, or,
// for a reply to an ask, that ask's scope (commentOwnScopeJoin). A comment naming none is in its
// parent's scope when it is a reply in a thread, else in its issue's spec.
var (
	commentOwnScope     = `coalesce(` + store.CastableUUID(`c.anchor->>'artifact_id'`) + `, c.artifact_id, ` + askScope + `)`
	commentOwnScopeJoin = `left join asks k on k.id = c.ask_id ` + askScopeJoin
)

// commentScopeSelect reads, of one comment (aliased c), the three things its scope is decided
// from (scopeStep): the document it names itself, the comment it replies to, and its issue's
// spec (cs, commentSpecJoin). A pending comment's fields are read through it
// (pendingCommentScopeQuery); a stored comment's walk states the same rules in one recursive
// statement (commentScope).
var commentScopeSelect = `select ` + commentOwnScope + `::text, c.reply_to::text, cs.id::text`

const commentSpecJoin = `left join artifacts cs on cs.issue_key = c.issue_key and cs.is_primary`

// messageScopeJoin is the document an issue message (aliased m) belongs to: its issue's spec.
const messageScopeJoin = `join artifacts s on s.issue_key = m.issue_key and s.is_primary`

// ScopeOf is the document the text of one reference source belongs to, the document a `#id` in
// that text resolves against (QuestionMap), with the owner and walk metadata the question map's
// validator (api's question_map_etag.go) reads in the same statement. Its Document is "" when the
// source belongs to none:
//
//   - a document version (kind "artifact"): that document;
//   - an ask: the document its block is on, else the one it is anchored to, else the one that owns
//     it, else its issue's spec;
//   - a comment: the document it is anchored to, else the one that owns it, else for a reply to an
//     ask that ask's scope, else for a reply in a thread its parent's scope (so its thread root's),
//     else its issue's spec;
//   - an issue message: its issue's spec;
//   - a direct message (no issue), any other kind, and an id that is not a uuid: none.
//
// An id written in one of uuid.Parse's other spellings is read, and answered, as the canonical
// one (canonicalUUID).
//
// A reply whose chain of parents loops before any of them names a document has none. ScopeSources
// is its inverse, and the two must agree on every shape above (TestScopeOfAndScopeSourcesAgree);
// pendingScope answers the same scope before the source's row is written, and must agree with it
// on every shape too (TestPendingScopeAgreesWithScopeOf).
//
// It answers for who. An ask, a comment or a message who may not see belongs to no document, as
// one no row holds does, and so does one whose walk passes through a comment who may not see or
// ends at a document who may not see: a document's id is answered only to who may see it. A
// document's own id is answered as it is given, read or not, as an id no row holds is, and
// QuestionMap answers it nothing where who may not see it.
func ScopeOf(ctx context.Context, q store.Queryer, who model.Actor, kind, id string) (ScopeMeta, error) {
	return scopeOf(ctx, q, &who, kind, id)
}

// ScopeMeta is the document a reference source's text belongs to together with the owner and
// walk metadata the question map's validator (api's question_map_etag.go) reads in the same
// statement.
type ScopeMeta struct {
	// Document is the canonical uuid of the resolved document, or "" when the source belongs to
	// none or is not visible to the reader.
	Document string
	// OwnerIssueKey and OwnerArtifactID name the source's own owner (exactly one is non-empty for
	// a stored ask or comment; OwnerIssueKey alone for an issue message; both empty for kind
	// "artifact", whose owner comes from QuestionMapMeta, or when no source row was found).
	OwnerIssueKey   string
	OwnerArtifactID string
	// OwnerRev is the source's owner revision from question_owner_revisions.
	OwnerRev int64
	// CrossedOwner is true when a comment's scope walk read any comment or ask whose owner
	// (issue_key, artifact_id) differs from the starting comment's own owner, a shape no route
	// writes: the map route answers 200 with no ETag.
	CrossedOwner bool
}

// askDocuments are the documents an ask aliased ask stands on, in the order its scope reads them:
// the one its block is on, the one its anchor names (read through store.CastableUUID, so an
// anchor whose artifact_id is no uuid names none and the read goes on), the one that owns it.
// AskScopeColumn reads them with its issue's spec last, and a copy's source (copySourceDocument)
// without it.
func askDocuments(ask string) string {
	return ask + `.block_artifact_id, ` + store.CastableUUID(ask+`.anchor->>'artifact_id'`) + `, ` + ask + `.artifact_id`
}

// AskScopeColumn is the scope of the ask aliased ask, its issue's spec joined as spec
// (AskScopeJoin): the documents it stands on (askDocuments), else that spec. It is the document a
// stored ask belongs to as the index reads it for no reader, a uuid, null for an ask on no
// document. A stored anchor whose artifact_id is no uuid names no document, and the read goes on.
// Every ask.* event a write of a stored ask appends names it as scope_artifact_id, read with the
// row the write holds (model.AskEventPayload), and so does every /api/v2 ask row (api's
// askV2Columns), so neither states the order the scope coalesces in for itself.
func AskScopeColumn(ask, spec string) string {
	return `coalesce(` + askDocuments(ask) + `, ` + spec + `.id)`
}

// AskScopeJoin joins, as spec, the primary document of the issue of the ask aliased ask, the last
// document AskScopeColumn reads: a left join on artifacts_one_primary, the one primary document an
// issue has (store/migrations/0001_init.up.sql:24), so it answers no ask twice.
func AskScopeJoin(ask, spec string) string {
	return `left join artifacts ` + spec + ` on ` + spec + `.issue_key = ` + ask + `.issue_key and ` + spec + `.is_primary`
}

// IssueSpec is the id, as text, of the primary document of the issue issueKey names (an SQL
// expression of type text), the document AskScopeJoin joins, as a scalar a write can read beside
// a value its statement already reads; null for no issue and for an issue that holds none.
func IssueSpec(issueKey string) string {
	return `(select s.id::text from artifacts s where s.issue_key = ` + issueKey + ` and s.is_primary)`
}

// AskScopeOf is AskScopeColumn's rule over the fields of an ask in hand, for a write whose ask
// row is only queued or whose read of the row selected no scope: the document its block is on,
// else the one its anchor names where that names a uuid, else the one that owns it, else spec, the
// primary document of its issue as the caller read it (IssueSpec), "" for none.
func AskScopeOf(ask model.Ask, spec string) string {
	if ask.BlockArtifactID != nil {
		return *ask.BlockArtifactID
	}
	if ask.Anchor != nil {
		if anchored, ok := canonicalUUID(ask.Anchor.ArtifactID); ok {
			return anchored
		}
	}
	if ask.ArtifactID != nil {
		return *ask.ArtifactID
	}
	return spec
}

// scopeOf is ScopeOf for who, or for no person at all where who is nil: the index-time resolver's
// read (Reader.scope), which answers no reader.
func scopeOf(ctx context.Context, q store.Queryer, who *model.Actor, kind, id string) (ScopeMeta, error) {
	id, ok := canonicalUUID(id)
	if !ok {
		return ScopeMeta{}, nil
	}
	// The placeholder and the predicates are rendered before the call that sends the statement:
	// the predicates append the acting credential to args as they render, and Go does not order
	// the read of args.values among the arguments of one call against a call inside another of
	// them. The statement is written at the call, so the static guards read it there.
	var args queryArgs
	key := args.param(id)
	var row pgx.Row
	switch kind {
	case "artifact":
		return ScopeMeta{Document: id}, nil
	case "ask":
		askVisible := args.andVisible(who, "ask", `k.id::text`)
		docVisible := args.andVisible(who, "artifact", `s.ref_key`)
		row = q.QueryRow(ctx, `
			select (`+askScope+`)::text,
			       k.issue_key,
			       k.artifact_id::text,
			       `+ownerRevisionSQL(`k.issue_key`, `k.artifact_id`)+`
			from asks k `+askScopeJoin+`
			left join artifacts s on s.id = `+askScope+`
			where k.id = `+key+askVisible+docVisible, args.values...)
	case "comment":
		return commentScope(ctx, q, who, id)
	case "message":
		messageVisible := args.andVisible(who, "message", `m.id::text`)
		docVisible := args.andVisible(who, "artifact", `s.ref_key`)
		row = q.QueryRow(ctx, `
			select s.id::text,
			       m.issue_key,
			       null::text,
			       `+ownerRevisionSQL(`m.issue_key`, `null::uuid`)+`
			from messages m `+messageScopeJoin+`
			where m.id = `+key+messageVisible+docVisible, args.values...)
	default:
		return ScopeMeta{}, nil
	}
	var (
		doc, ownerIssue, ownerArtifact *string
		ownerRev                       int64
	)
	err := row.Scan(&doc, &ownerIssue, &ownerArtifact, &ownerRev)
	if errors.Is(err, pgx.ErrNoRows) {
		return ScopeMeta{}, nil
	}
	if err != nil {
		return ScopeMeta{}, fmt.Errorf("read a reference source's scope: %w", err)
	}
	return scopeMetaOf(doc, ownerIssue, ownerArtifact, ownerRev), nil
}

// scopeMetaOf is the ScopeMeta of a scope statement's row, each null column read as "".
func scopeMetaOf(doc, ownerIssue, ownerArtifact *string, ownerRev int64) ScopeMeta {
	meta := ScopeMeta{OwnerRev: ownerRev}
	if doc != nil {
		meta.Document = *doc
	}
	if ownerIssue != nil {
		meta.OwnerIssueKey = *ownerIssue
	}
	if ownerArtifact != nil {
		meta.OwnerArtifactID = *ownerArtifact
	}
	return meta
}

// commentScope walks a comment's chain of parents up to the first comment that names a document
// (commentOwnScope), or to the thread's root, whose issue's spec it then is, in one recursive SQL
// statement. A comment who may not see ends the walk as a comment no row holds does, and a
// document who may not see ends the walk as none rather than falling through to a visible ancestor.
// The same statement reads the starting comment's owner with its revision, and whether the walk
// read a comment or an ask of another owner (ScopeMeta.CrossedOwner).
func commentScope(ctx context.Context, q store.Queryer, who *model.Actor, id string) (ScopeMeta, error) {
	// The placeholder and the predicates are rendered before the call that sends the statement, as
	// scopeOf's are.
	var args queryArgs
	key := args.param(id)
	ownVisible := args.visible(who, "artifact", `own.ref_key`)
	specVisible := args.visible(who, "artifact", `cs.ref_key`)
	commentVisible := args.andVisible(who, "comment", `c.id::text`)
	var (
		doc, ownerIssue, ownerArtifact *string
		ownerRev                       int64
		crossedOwner                   bool
	)
	err := q.QueryRow(ctx, `
		with recursive walk (
			depth, id, own_doc, own_visible, reply_to, spec_doc, spec_visible,
			issue_key, artifact_id, ask_present, ask_issue_key, ask_artifact_id, path
		) as (
			select 1, c.id, `+commentOwnScope+`, `+ownVisible+`, c.reply_to, cs.id, `+specVisible+`,
			       c.issue_key, c.artifact_id, k.id is not null, k.issue_key, k.artifact_id, array[c.id]
			from comments c `+commentOwnScopeJoin+` `+commentSpecJoin+`
			left join artifacts own on own.id = `+commentOwnScope+`
			where c.id = `+key+commentVisible+`
			union all
			select w.depth + 1, c.id, `+commentOwnScope+`, `+ownVisible+`, c.reply_to, cs.id, `+specVisible+`,
			       c.issue_key, c.artifact_id, k.id is not null, k.issue_key, k.artifact_id, w.path || c.id
			from walk w
			join comments c on c.id = w.reply_to `+commentOwnScopeJoin+` `+commentSpecJoin+`
			left join artifacts own on own.id = `+commentOwnScope+`
			where w.own_doc is null
			  and w.reply_to is not null
			  and not (w.reply_to = any(w.path))`+commentVisible+`
		),
		start_row as (
			select issue_key, artifact_id from walk where depth = 1
		),
		ending as (
			select own_doc, own_visible, reply_to, spec_doc, spec_visible
			from walk
			order by depth desc
			limit 1
		),
		resolved as (
			select case
			         when e.own_doc is not null then case when e.own_visible then e.own_doc end
			         when e.reply_to is not null then null::uuid
			         when e.spec_doc is not null then case when e.spec_visible then e.spec_doc end
			       end as doc_id
			from ending e
		)
		select r.doc_id::text,
		       s.issue_key,
		       s.artifact_id::text,
		       `+ownerRevisionSQL(`s.issue_key`, `s.artifact_id`)+`,
		       exists (
		           select 1 from walk w
		           where w.issue_key is distinct from s.issue_key
		              or w.artifact_id is distinct from s.artifact_id
		              or (w.ask_present and (w.ask_issue_key is distinct from s.issue_key or w.ask_artifact_id is distinct from s.artifact_id))
		       )
		from start_row s
		cross join resolved r`, args.values...).Scan(&doc, &ownerIssue, &ownerArtifact, &ownerRev, &crossedOwner)
	if errors.Is(err, pgx.ErrNoRows) {
		return ScopeMeta{}, nil
	}
	if err != nil {
		return ScopeMeta{}, fmt.Errorf("read the scope of comment %s: %w", id, err)
	}
	meta := scopeMetaOf(doc, ownerIssue, ownerArtifact, ownerRev)
	meta.CrossedOwner = crossedOwner
	return meta, nil
}

func scopeStep(own, parent, spec *string) (scope, next string, resolved bool) {
	switch {
	case own != nil:
		return *own, "", true
	case parent != nil:
		return "", *parent, false
	case spec != nil:
		return *spec, "", true
	}
	return "", "", true
}

func scopeRow(row pgx.Row) (string, error) {
	var scope *string
	if err := row.Scan(&scope); errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	} else if err != nil {
		return "", fmt.Errorf("read a reference source's scope: %w", err)
	}
	if scope == nil {
		return "", nil
	}
	return *scope, nil
}

// PendingSource is one reference source whose row the transaction writing it has queued and not
// run yet (INFRA-636: a route's write phase sends every statement at once), named by the fields
// of that row ScopeOf reads. A row nothing has written answers no read, so the writer hands
// these over and pendingScope answers the document its text's `#id`s resolve against. Each
// field is what the queued insert binds to the column of that name, nil for a column it leaves
// null.
type PendingSource struct {
	// IssueKey is the issue the row is written on (issue_key), whose spec is the scope of a
	// source naming no document of its own. Nil for a source on no issue: an ask or a comment
	// of a project document, a direct message.
	IssueKey *string
	// ArtifactID is the document that owns the row (artifact_id).
	ArtifactID *string
	// AnchorArtifactID is the document the row is anchored to (anchor->>'artifact_id').
	AnchorArtifactID *string
	// BlockArtifactID is the document an ask's block is on (block_artifact_id).
	BlockArtifactID *string
	// AskID is the ask a comment replies to (ask_id), whose own scope a reply to an ask takes.
	AskID *string
	// ReplyTo is the comment a comment replies to (reply_to), whose scope a reply in a thread
	// takes.
	ReplyTo *string
}

// pendingAskScopeQuery is askScope over the fields a queued ask row will hold rather than over
// the row, with the same join of its issue's spec: the expression a stored ask's scope is read
// through (AskScopeColumn), so a queued anchor that names no uuid names no document, as a stored
// one does.
var pendingAskScopeQuery = `
	with k (block_artifact_id, anchor, artifact_id, issue_key) as (
		select $1::uuid, jsonb_build_object('artifact_id', $2::text), $3::uuid, $4::text
	)
	select ` + askScope + `::text from k ` + askScopeJoin

// pendingCommentScopeQuery is commentScopeSelect over the fields a queued comment row will hold:
// the document it names itself, the comment it replies to and its issue's spec, in the order a
// stored comment's walk reads them (commentScope), with the ask of a reply to an ask joined from
// the asks table, which holds it.
var pendingCommentScopeQuery = `
	with c (anchor, artifact_id, ask_id, reply_to, issue_key) as (
		select jsonb_build_object('artifact_id', $1::text), $2::uuid, $3::uuid, $4::uuid, $5::text
	)
	` + commentScopeSelect + ` from c ` + commentOwnScopeJoin + ` ` + commentSpecJoin

// pendingMessageScopeQuery is the scope of a queued issue message: its issue's spec, joined as a
// stored message's is (messageScopeJoin). A message on no issue joins nothing and has none.
const pendingMessageScopeQuery = `
	with m (issue_key) as (select $1::text)
	select s.id::text from m ` + messageScopeJoin

// pendingScope is ScopeOf for a source of kind kind whose row is queued and not written yet: the
// document its text belongs to, answered from the fields that row will hold (PendingSource), or
// "" when it belongs to none. The kinds are ScopeOf's own, "ask", "comment" and "message"; a
// document version, which every writer of one has, and any other kind have none here.
//
// It is the same answer ScopeOf gives once the row is durable, on every shape
// (TestPendingScopeAgreesWithScopeOf): the two read one set of SQL expressions, and what a
// pending source does not carry - its issue's spec, the scope of the ask or of the parent
// comment a reply takes - is read from the stored rows that hold it.
//
// It is read through PendingDocument, which reads it only for a text that needs it: every
// writer of a queued source goes through that, so a body naming no question block costs this
// read nothing.
func pendingScope(ctx context.Context, q store.Queryer, kind string, source PendingSource) (string, error) {
	switch kind {
	case "ask":
		return scopeRow(q.QueryRow(ctx, pendingAskScopeQuery,
			source.BlockArtifactID, source.AnchorArtifactID, source.ArtifactID, source.IssueKey))
	case "comment":
		var own, parent, spec *string
		if err := q.QueryRow(ctx, pendingCommentScopeQuery,
			source.AnchorArtifactID, source.ArtifactID, source.AskID, source.ReplyTo, source.IssueKey,
		).Scan(&own, &parent, &spec); err != nil {
			return "", fmt.Errorf("read the scope of a pending comment: %w", err)
		}
		scope, next, resolved := scopeStep(own, parent, spec)
		if resolved {
			return scope, nil
		}
		meta, err := commentScope(ctx, q, nil, next)
		return meta.Document, err
	case "message":
		return scopeRow(q.QueryRow(ctx, pendingMessageScopeQuery, source.IssueKey))
	}
	return "", nil
}

// PendingDocument is the document a source whose row the writing transaction has queued belongs
// to, read when a text of that source first asks for it and not before (Reader.Questions, which
// asks only for a body holding a `#` candidate). A create whose body names no question block -
// most comments, replies, messages, asks and approval requests - costs the read nothing, and a
// direct message, whose scope is always none, never sends the query that says so.
//
// One of these is the document of one queued row, however many texts that row's writer indexes:
// an ask's question and its parts are read through readers of their own (NewReaderInScope), and
// sharing this between them reads the scope once for the write. It is one write's object, as a
// Reader is, and is used from one goroutine.
type PendingDocument struct {
	kind     string
	source   PendingSource
	document string
	err      error
	read     bool
}

func NewPendingDocument(kind string, source PendingSource) *PendingDocument {
	return &PendingDocument{kind: kind, source: source}
}

// PendingAskDocument is NewPendingDocument for an ask whose insert a transaction has queued,
// over the ask as that row will stand: every route that opens one - an issue's or a document's
// ask, an approval request, the ask settlement opens for a new question block - names its scope
// through this one call, so none of them states the fields of that row for itself.
func PendingAskDocument(ask model.Ask) *PendingDocument {
	source := PendingSource{
		IssueKey:        ask.IssueKey,
		ArtifactID:      ask.ArtifactID,
		BlockArtifactID: ask.BlockArtifactID,
	}
	if ask.Anchor != nil {
		source.AnchorArtifactID = &ask.Anchor.ArtifactID
	}
	return NewPendingDocument("ask", source)
}

// Scope is the document, read over q on the first call and answered from that read after, its
// failure included: a reader that swallowed one (Reader.failed) has already left the text
// indexed as it was written, and a second reader of the same source must not pay the read again
// to be told the same thing.
func (d *PendingDocument) Scope(ctx context.Context, q store.Queryer) (string, error) {
	if !d.read {
		d.read = true
		d.document, d.err = pendingScope(ctx, q, d.kind, d.source)
	}
	return d.document, d.err
}

// commentSeedJoins are the sides every arm of the seed below reads to answer commentSeedScope:
// the ask a comment replies to and that ask's scope (commentOwnScopeJoin), and the primary
// document - the spec - of the comment's own issue (commentSpecJoin, the join a stored
// comment's own scope is read through). Each is a left join on a unique key, asks' primary key
// and artifacts_one_primary, the one primary document an issue has
// (store/migrations/0001_init.up.sql:24), so none of them answers a comment twice.
var commentSeedJoins = commentOwnScopeJoin + `
		` + commentSpecJoin

// commentSeedScope is what every arm of the seed tests, and the whole of what makes a comment one
// of the walk's roots: it names the document itself (commentOwnScope), or it names none and is a
// thread root of the issue whose spec the document is. It is scopeStep's rule written as one
// predicate, over the same three things that rule reads. An arm narrows which comments are read,
// never which of the read ones are answered.
var commentSeedScope = `(` + commentOwnScope + ` = $1
		       or (` + commentOwnScope + ` is null and c.reply_to is null and cs.id = $1))`

// scopeSourcesQuery lists, by kind and id, every reference source whose ScopeOf is the document $1.
// The comments are found from the thread roots and the comments that name the document
// (commentOwnScope) down through the replies that name none, which is ScopeOf's walk run the
// other way; a loop of replies naming no document is reached from neither.
//
// The seed is one arm per way a comment reaches the document, each arm an equality one index of
// comments serves: comments_anchor_artifact and comments_artifact_id
// (store/migrations/0032_refs_provenance.up.sql:48-49), comments_ask_id
// (store/migrations/0006_ask_threads.up.sql:3) and comments_issue_created
// (store/migrations/0040_comment_query_indexes.up.sql:2). Written as one select the four are
// `or`-ed, and the whole of them `and`-ed with commentSeedScope's coalesce over further columns,
// so no arm is an index condition and the planner reads the whole table: on the deployment
// measured for INFRA-988 that seed scanned 494,000 comments, 253,611 shared buffers, to answer
// 69 rows, and this statement, run once per document the block index re-indexes
// (docs/block_index.go:858), was 28.1% of the database's time. One arm per index answers the same
// rows there in 1.3 ms where the one select took 1,074 ms.
//
// The anchored arm, and the anchored term of scoped_asks, write their equality as the expression
// of the index they are read through (comments_anchor_artifact, asks_anchor_artifact,
// store/migrations/0032_refs_provenance.up.sql:45-48), which casts anchor->>'artifact_id'
// unguarded: a guarded spelling is no index's expression, and would read the whole table again.
// That expression raises on no stored row, since the index evaluates it on every write of its
// table. The scope each term then tests is the guarded one every read of a scope shares (askScope,
// commentOwnScope).
//
// The arms answer exactly what the one select answered, because each carries the whole of
// commentSeedScope: their union is `(anchored or owned or replying to a scoped ask or in the
// spec's issue) and commentSeedScope`, which is what the one select tested
// (TestScopeSourcesSeedArmsAnswerTheOneSeed). The narrowing is redundant either way - a comment
// commentSeedScope holds names the document through one of those four columns, or through the
// scope of the ask it replies to, which is a scoped_asks row - and is written out so that each
// read is keyed.
//
// scoped_asks is likewise one arm per way an ask names the document, each an equality one index of
// asks serves: asks_anchor_artifact (its anchored term), asks_artifact_id
// (store/migrations/0032_refs_provenance.up.sql:45) and asks_issue_key
// (store/migrations/20261101182426_asks_issue_key.up.sql:16) for the asks of the spec's issue, each
// carrying the whole of the scope test, so their union is the one select's set. Written as one
// select, the spec's issue is a sublink inside the `or`, which keeps every term from being an
// index condition, and the planner reads asks whole for every document.
//
// Nothing is answered twice. The arms and the recursive term are joined by `union`, not
// `union all`, so a comment two arms match - anchored to the document and in its issue - enters
// the working table once, and a recursive union drops a row already in the result rather than
// recursing on it again. That is why the walk down the replies cannot loop or repeat either: a
// comment has one parent (comments.reply_to), and a cycle of replies naming no document reaches a
// comment already answered, where the iteration stops with an empty working table.
var scopeSourcesQuery = `
	with recursive
	spec as (
		select issue_key from artifacts where id = $1 and is_primary
	),
	scoped_asks as (
		select k.id from asks k ` + askScopeJoin + `
		where coalesce(k.block_artifact_id, (k.anchor->>'artifact_id')::uuid) = $1 and ` + askScope + ` = $1
		union
		select k.id from asks k ` + askScopeJoin + `
		where k.artifact_id = $1 and ` + askScope + ` = $1
		union
		select k.id from spec
		join asks k on k.issue_key = spec.issue_key ` + askScopeJoin + `
		where ` + askScope + ` = $1
	),
	scoped_comments(id) as (
		select c.id from comments c ` + commentSeedJoins + `
		where (c.anchor->>'artifact_id')::uuid = $1 and ` + commentSeedScope + `
		union
		select c.id from comments c ` + commentSeedJoins + `
		where c.artifact_id = $1 and ` + commentSeedScope + `
		union
		select c.id from scoped_asks ka
		join comments c on c.ask_id = ka.id ` + commentSeedJoins + `
		where ` + commentSeedScope + `
		union
		select c.id from spec
		join comments c on c.issue_key = spec.issue_key ` + commentSeedJoins + `
		where ` + commentSeedScope + `
		union
		select c.id from scoped_comments p
		join comments c on c.reply_to = p.id ` + commentOwnScopeJoin + `
		where ` + commentOwnScope + ` is null
	)
	select kind, id::text from (
		select 'artifact' as kind, id from artifacts where id = $1
		union all
		select 'ask', id from scoped_asks
		union all
		select 'comment', id from scoped_comments
		union all
		select 'message', m.id from messages m where m.issue_key in (select issue_key from spec)
	) sources
	order by kind, id`

// The bound of the scope read (ScopeSources), a read-only transaction of its own under the 5 s
// every transaction of the server keeps: scopeSourcesBound is its statement_timeout, which PostgreSQL
// ends it at (SQLSTATE 57014), and scopeSourcesDeadline the client's deadline, past it, so
// PostgreSQL's answer comes first. Read through its indexes, a document's scope reads only the rows
// that name it: on the recipe's fixture with the shared buffers emptied, 1,923 pages (1.35 s at
// 0.687 ms a page) for a document of 2,230 sources. One of thousands more can read past the bound
// on a cold cache (6,889 sources read 14,466 pages, 10 s, and 88 ms warm). The bound ends such a
// read, the source stays owed for the block index's next tick, and that tick's read finds in memory
// the pages this one read.
const (
	scopeSourcesBound    = 3500 * time.Millisecond
	scopeSourcesDeadline = 5 * time.Second
)

// scopeSourcesBegin begins the scope read's transaction (pgx.TxOptions.BeginQuery) with its bound,
// in the one message pgx sends for a statement with no argument, so the bound is in force before
// PostgreSQL parses the read: on a connection that has not prepared it, pgx sends that parse,
// which waits for the lock of each table the read names, in a round trip before the one that runs
// it, outside the implicit transaction of a batch that would carry the bound with the read.
var scopeSourcesBegin = "begin isolation level read committed read only; " + store.StatementTimeoutSetting(scopeSourcesBound)

// batchSender is what a read of this package that runs in its caller's transaction sends its batch
// on (DocumentIsCited, ProjectRepositories).
type batchSender interface {
	SendBatch(ctx context.Context, batch *pgx.Batch) pgx.BatchResults
}

// ScopeSources lists every reference source whose ScopeOf is the document doc
// (scopeSourcesQuery), in a transaction of its own on pool under its bound (scopeSourcesBegin).
func ScopeSources(ctx context.Context, pool *store.Pool, doc string) ([]Target, error) {
	doc, ok := canonicalUUID(doc)
	if !ok {
		return []Target{}, nil
	}
	ctx, cancel := context.WithTimeout(ctx, scopeSourcesDeadline)
	defer cancel()
	var sources []Target
	err := pool.RunReadOnly(ctx, pgx.TxOptions{BeginQuery: scopeSourcesBegin}, func(tx pgx.Tx) error {
		var err error
		sources, err = scanTargets(tx.Query(ctx, scopeSourcesQuery, doc))
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("list the sources in the scope of document %s: %w", doc, err)
	}
	return sources, nil
}

// canonicalUUID is id in the one spelling the graph and Postgres read it by, and false for a
// value that is no uuid at all. uuid.Parse reads `urn:uuid:<uuid>`, the braced spelling and 32
// hex digits beside the canonical one, and every id this package stores, binds and answers with
// is the canonical one: Postgres refuses `urn:uuid:` on a uuid column, so a value bound as
// written would fail the read where the id it names answers it, and a document answered back in
// another spelling would name a node nothing else writes.
func canonicalUUID(id string) (string, bool) {
	parsed, err := uuid.Parse(id)
	if err != nil {
		return "", false
	}
	return parsed.String(), true
}
