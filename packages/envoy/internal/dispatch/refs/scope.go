package refs

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// askScope is the document an ask (aliased k) belongs to: the one its block is on, the one it is
// anchored to, or the one that owns it, else its issue's spec (ks, askScopeJoin).
const askScope = `coalesce(k.block_artifact_id, (k.anchor->>'artifact_id')::uuid, k.artifact_id, ks.id)`

const askScopeJoin = `left join artifacts ks on ks.issue_key = k.issue_key and ks.is_primary`

// commentOwnScope is the document a comment (aliased c) names itself: the one it is anchored to,
// the one that owns it, or, for a reply to an ask, that ask's scope (commentOwnScopeJoin). A
// comment naming none is in its parent's scope when it is a reply in a thread, else in its issue's
// spec.
const commentOwnScope = `coalesce((c.anchor->>'artifact_id')::uuid, c.artifact_id, ` + askScope + `)`

const commentOwnScopeJoin = `left join asks k on k.id = c.ask_id ` + askScopeJoin

// commentScopeSelect reads, of one comment (aliased c), the three things its scope is decided
// from (scopeStep): the document it names itself, the comment it replies to, and its issue's
// spec (cs, commentSpecJoin). A comment's row and a pending comment's fields are read through
// this one select, so the rules are stated once (pendingScope).
const commentScopeSelect = `select ` + commentOwnScope + `::text, c.reply_to::text, cs.id::text`

const commentSpecJoin = `left join artifacts cs on cs.issue_key = c.issue_key and cs.is_primary`

// messageScopeJoin is the document an issue message (aliased m) belongs to: its issue's spec.
const messageScopeJoin = `join artifacts s on s.issue_key = m.issue_key and s.is_primary`

// ScopeOf is the id of the document the text of one reference source belongs to, the document a
// `#id` in that text resolves against (QuestionMap), or "" when it belongs to none:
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
func ScopeOf(ctx context.Context, q Queryer, who model.Actor, kind, id string) (string, error) {
	meta, err := scopeOfWithMeta(ctx, q, &who, kind, id)
	return meta.Document, err
}

// ScopeMeta is the document a reference source's text belongs to together with the owner, project
// and walk metadata K2's validator reads in the same statement (Part D3).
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
	// ProjectKey is the resolved document's project_key, or "" when none.
	ProjectKey string
	// ProjectRev is the resolved document's project revision from question_project_revisions.
	ProjectRev int64
	// CrossedOwner is true when a comment's scope walk read any comment or ask whose owner
	// (issue_key, artifact_id) differs from the starting comment's own owner (K2 shape 2: the
	// map route answers 200 with no ETag).
	CrossedOwner bool
}

// ScopeOfWithMeta is ScopeOf together with K2's owner and project revisions and cross-owner flag,
// read in the same single statement as the scope.
func ScopeOfWithMeta(ctx context.Context, q Queryer, who model.Actor, kind, id string) (ScopeMeta, error) {
	return scopeOfWithMeta(ctx, q, &who, kind, id)
}

// scopeOf is ScopeOf for who, or for no person at all where who is nil: the index-time
// resolver's read (Reader.Questions), which answers no reader.
func scopeOf(ctx context.Context, q Queryer, who *model.Actor, kind, id string) (string, error) {
	meta, err := scopeOfWithMeta(ctx, q, who, kind, id)
	return meta.Document, err
}

// safeAskScope is askScope with k.anchor->>'artifact_id' guarded by store.CastableUUID so an ask
// row carrying a non-uuid anchor artifact_id never raises SQLSTATE 22P02.
func safeAskScope() string {
	return AskScopeColumn("k", "ks")
}

// AskScopeColumn is askScope for the ask aliased ask, its issue's spec joined as spec
// (AskScopeJoin), with the anchor's artifact_id read through store.CastableUUID: the document a
// stored ask belongs to as the index reads it for no reader, a uuid, null for an ask on no
// document. A stored anchor whose artifact_id is no uuid names no document, and the read goes on.
// Every ask.* event a write of a stored ask appends names it as scope_artifact_id, read with the
// row the write holds (model.AskEventPayload), and so does every /api/v2 ask row (api's
// askV2Columns), so neither states the order the scope coalesces in for itself.
func AskScopeColumn(ask, spec string) string {
	return `coalesce(` + ask + `.block_artifact_id, ` + store.CastableUUID(ask+`.anchor->>'artifact_id'`) + `, ` +
		ask + `.artifact_id, ` + spec + `.id)`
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

// safeCommentOwnScope is commentOwnScope with both anchor artifact_id reads guarded by
// store.CastableUUID.
func safeCommentOwnScope() string {
	return `coalesce(` + store.CastableUUID(`c.anchor->>'artifact_id'`) + `, c.artifact_id, ` + safeAskScope() + `)`
}

func documentRevisionSQL(artifactExpr string) string {
	return `case when ` + artifactExpr + ` is not null then (select coalesce(sum(r.weight), 0)::bigint from question_document_revisions r where r.artifact_id = ` + artifactExpr + `) else 0::bigint end`
}

func ownerRevisionSQL(issueExpr, artifactExpr string) string {
	return `case when ` + issueExpr + ` is not null then (select coalesce(sum(r.weight), 0)::bigint from question_owner_revisions r where r.issue_key = ` + issueExpr + ` and r.issue_key is not null)
		when ` + artifactExpr + ` is not null then (select coalesce(sum(r.weight), 0)::bigint from question_owner_revisions r where r.artifact_id = ` + artifactExpr + ` and r.artifact_id is not null)
		else 0::bigint end`
}

func projectRevisionSQL(projectExpr string) string {
	return `case when ` + projectExpr + ` is not null then (select coalesce(sum(r.weight), 0)::bigint from question_project_revisions r where r.project_key = ` + projectExpr + `) else 0::bigint end`
}

func scopeOfWithMeta(ctx context.Context, q Queryer, who *model.Actor, kind, id string) (ScopeMeta, error) {
	id, ok := canonicalUUID(id)
	if !ok {
		return ScopeMeta{}, nil
	}
	// Each statement is built before the call that sends it: the predicates append the acting
	// credential to args as they render, and Go does not order the read of args.values among
	// the arguments of one call against a call inside another of them.
	var args queryArgs
	key := args.param(id)
	var query string
	switch kind {
	case "artifact":
		return ScopeMeta{Document: id}, nil
	case "ask":
		askDoc := safeAskScope()
		query = `
			select (` + askDoc + `)::text,
			       k.issue_key,
			       k.artifact_id::text,
			       ` + ownerRevisionSQL(`k.issue_key`, `k.artifact_id`) + `,
			       s.project_key,
			       ` + projectRevisionSQL(`s.project_key`) + `
			from asks k ` + askScopeJoin + `
			left join artifacts s on s.id = ` + askDoc + `
			where k.id = ` + key + args.andVisible(who, "ask", `k.id::text`) + args.andVisible(who, "artifact", `s.ref_key`)
	case "comment":
		return commentScopeWithMeta(ctx, q, who, id)
	case "message":
		query = `
			select s.id::text,
			       m.issue_key,
			       null::text,
			       ` + ownerRevisionSQL(`m.issue_key`, `null::uuid`) + `,
			       s.project_key,
			       ` + projectRevisionSQL(`s.project_key`) + `
			from messages m ` + messageScopeJoin + `
			where m.id = ` + key + args.andVisible(who, "message", `m.id::text`) + args.andVisible(who, "artifact", `s.ref_key`)
	default:
		return ScopeMeta{}, nil
	}
	var (
		doc, ownerIssue, ownerArtifact, project *string
		ownerRev, projectRev                    int64
	)
	err := q.QueryRow(ctx, query, args.values...).Scan(&doc, &ownerIssue, &ownerArtifact, &ownerRev, &project, &projectRev)
	if errors.Is(err, pgx.ErrNoRows) {
		return ScopeMeta{}, nil
	}
	if err != nil {
		return ScopeMeta{}, fmt.Errorf("read a reference source's scope: %w", err)
	}
	meta := ScopeMeta{OwnerRev: ownerRev, ProjectRev: projectRev}
	if doc != nil {
		meta.Document = *doc
	}
	if ownerIssue != nil {
		meta.OwnerIssueKey = *ownerIssue
	}
	if ownerArtifact != nil {
		meta.OwnerArtifactID = *ownerArtifact
	}
	if project != nil {
		meta.ProjectKey = *project
	}
	return meta, nil
}

// commentScope walks a comment's chain of parents up to the first comment that names a document
// (commentOwnScope), or to the thread's root, whose issue's spec it then is, in one recursive SQL
// statement. A comment who may not see ends the walk as a comment no row holds does, and a
// document who may not see ends the walk as none rather than falling through to a visible ancestor.
func commentScope(ctx context.Context, q Queryer, who *model.Actor, id string) (string, error) {
	meta, err := commentScopeWithMeta(ctx, q, who, id)
	return meta.Document, err
}

func commentScopeWithMeta(ctx context.Context, q Queryer, who *model.Actor, id string) (ScopeMeta, error) {
	var args queryArgs
	key := args.param(id)
	ownDoc := safeCommentOwnScope()
	ownVisible := args.visible(who, "artifact", `own.ref_key`)
	specVisible := args.visible(who, "artifact", `cs.ref_key`)
	commentVisible := args.andVisible(who, "comment", `c.id::text`)
	query := `
		with recursive walk (
			depth, id, own_doc, own_visible, reply_to, spec_doc, spec_visible,
			issue_key, artifact_id, ask_present, ask_issue_key, ask_artifact_id, path
		) as (
			select 1, c.id, ` + ownDoc + `, ` + ownVisible + `, c.reply_to, cs.id, ` + specVisible + `,
			       c.issue_key, c.artifact_id, k.id is not null, k.issue_key, k.artifact_id, array[c.id]
			from comments c ` + commentOwnScopeJoin + ` ` + commentSpecJoin + `
			left join artifacts own on own.id = ` + ownDoc + `
			where c.id = ` + key + commentVisible + `
			union all
			select w.depth + 1, c.id, ` + ownDoc + `, ` + ownVisible + `, c.reply_to, cs.id, ` + specVisible + `,
			       c.issue_key, c.artifact_id, k.id is not null, k.issue_key, k.artifact_id, w.path || c.id
			from walk w
			join comments c on c.id = w.reply_to ` + commentOwnScopeJoin + ` ` + commentSpecJoin + `
			left join artifacts own on own.id = ` + ownDoc + `
			where w.own_doc is null
			  and w.reply_to is not null
			  and not (w.reply_to = any(w.path))` + commentVisible + `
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
		       ` + ownerRevisionSQL(`s.issue_key`, `s.artifact_id`) + `,
		       a.project_key,
		       ` + projectRevisionSQL(`a.project_key`) + `,
		       exists (
		           select 1 from walk w
		           where w.issue_key is distinct from s.issue_key
		              or w.artifact_id is distinct from s.artifact_id
		              or (w.ask_present and (w.ask_issue_key is distinct from s.issue_key or w.ask_artifact_id is distinct from s.artifact_id))
		       )
		from start_row s
		cross join resolved r
		left join artifacts a on a.id = r.doc_id`
	var (
		doc, ownerIssue, ownerArtifact, project *string
		ownerRev, projectRev                    int64
		crossedOwner                            bool
	)
	err := q.QueryRow(ctx, query, args.values...).Scan(&doc, &ownerIssue, &ownerArtifact, &ownerRev, &project, &projectRev, &crossedOwner)
	if errors.Is(err, pgx.ErrNoRows) {
		return ScopeMeta{}, nil
	}
	if err != nil {
		return ScopeMeta{}, fmt.Errorf("read the scope of comment %s: %w", id, err)
	}
	meta := ScopeMeta{
		OwnerRev:     ownerRev,
		ProjectRev:   projectRev,
		CrossedOwner: crossedOwner,
	}
	if doc != nil {
		meta.Document = *doc
	}
	if ownerIssue != nil {
		meta.OwnerIssueKey = *ownerIssue
	}
	if ownerArtifact != nil {
		meta.OwnerArtifactID = *ownerArtifact
	}
	if project != nil {
		meta.ProjectKey = *project
	}
	return meta, nil
}

// scopeStep is the one rule a comment's scope follows, over what its row says (commentScopeRow):
// the document it names itself, else its parent's scope, else its issue's spec, else none. A
// comment that names no document and replies to one is not resolved here: next is the parent
// whose scope it then is, which commentScope walks to and pendingScope reads from the stored
// parent.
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
// the row: the same expression and the same join of its issue's spec, so the order an ask's
// scope coalesces in is stated once (askScope).
const pendingAskScopeQuery = `
	with k (block_artifact_id, anchor, artifact_id, issue_key) as (
		select $1::uuid, jsonb_build_object('artifact_id', $2::text), $3::uuid, $4::text
	)
	select ` + askScope + `::text from k ` + askScopeJoin

// pendingCommentScopeQuery is commentScopeSelect over the fields a queued comment row will hold:
// the document it names itself, the comment it replies to and its issue's spec, read as a stored
// comment's are (commentScopeRow), with the ask of a reply to an ask joined from the asks table,
// which holds it.
const pendingCommentScopeQuery = `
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
func pendingScope(ctx context.Context, q Queryer, kind string, source PendingSource) (string, error) {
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
		return commentScope(ctx, q, nil, next)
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

// NewPendingDocument is the document of a source of kind kind - "ask", "comment" or "message",
// the kinds pendingScope answers for - whose row source says this transaction has queued.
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
func (d *PendingDocument) Scope(ctx context.Context, q Queryer) (string, error) {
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
const commentSeedJoins = commentOwnScopeJoin + `
		` + commentSpecJoin

// commentSeedScope is what every arm of the seed tests, and the whole of what makes a comment one
// of the walk's roots: it names the document itself (commentOwnScope), or it names none and is a
// thread root of the issue whose spec the document is. It is scopeStep's rule written as one
// predicate, over the same three things that rule reads. An arm narrows which comments are read,
// never which of the read ones are answered.
const commentSeedScope = `(` + commentOwnScope + ` = $1
		       or (` + commentOwnScope + ` is null and c.reply_to is null and cs.id = $1))`

// scopeSourcesQuery lists, by kind and id, every reference source whose ScopeOf is the document $1.
// The comments are found from the thread roots and the comments that name the document
// (commentOwnScope) down through the replies that name none, which is ScopeOf's walk run the
// other way; a loop of replies naming no document is reached from neither.
//
// The seed is one arm per way a comment reaches the document, each arm an equality one index of
// comments serves: comments_anchor_artifact and comments_artifact_id
// (store/migrations/0032_refs_provenance.up.sql:47-48), comments_ask_id
// (store/migrations/0006_ask_threads.up.sql:3) and comments_issue_created
// (store/migrations/0040_comment_query_indexes.up.sql:2). Written as one select the four are
// `or`-ed, and the whole of them `and`-ed with commentSeedScope's coalesce over further columns,
// so no arm is an index condition and the planner reads the whole table: on the deployment
// measured for INFRA-988 that seed scanned 494,000 comments, 253,611 shared buffers, to answer
// 69 rows, and this statement, run once per document the block index re-indexes
// (docs/block_index.go:858), was 28.1% of the database's time. One arm per index answers the same
// rows there in 1.3 ms where the one select took 1,074 ms.
//
// The arms answer exactly what the one select answered, because each carries the whole of
// commentSeedScope: their union is `(anchored or owned or replying to a scoped ask or in the
// spec's issue) and commentSeedScope`, which is what the one select tested
// (TestScopeSourcesSeedArmsAnswerTheOneSeed). The narrowing is redundant either way - a comment
// commentSeedScope holds names the document through one of those four columns, or through the
// scope of the ask it replies to, which is a scoped_asks row - and is written out so that each
// read is keyed.
//
// Nothing is answered twice. The arms and the recursive term are joined by `union`, not
// `union all`, so a comment two arms match - anchored to the document and in its issue - enters
// the working table once, and a recursive union drops a row already in the result rather than
// recursing on it again. That is why the walk down the replies cannot loop or repeat either: a
// comment has one parent (comments.reply_to), and a cycle of replies naming no document reaches a
// comment already answered, where the iteration stops with an empty working table.
const scopeSourcesQuery = `
	with recursive
	spec as (
		select issue_key from artifacts where id = $1 and is_primary
	),
	scoped_asks as (
		select k.id from asks k ` + askScopeJoin + `
		where (coalesce(k.block_artifact_id, (k.anchor->>'artifact_id')::uuid) = $1
		       or k.artifact_id = $1
		       or k.issue_key in (select issue_key from spec))
		  and ` + askScope + ` = $1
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

// ScopeSources is the inverse of ScopeOf: every reference source, by kind and id, whose text
// belongs to the document doc, in kind then id order. A document that does not exist, or an id
// that is not a uuid, has none; one written in another of uuid.Parse's spellings is read as the
// canonical one (canonicalUUID).
func ScopeSources(ctx context.Context, q Queryer, doc string) ([]Target, error) {
	doc, ok := canonicalUUID(doc)
	if !ok {
		return []Target{}, nil
	}
	sources, err := scanTargets(q.Query(ctx, scopeSourcesQuery, doc))
	if err != nil {
		return nil, fmt.Errorf("list the sources in the scope of document %s: %w", doc, err)
	}
	return sources, nil
}

// QuestionMap is the question map of the document doc: each question block id its latest version
// declares (a `:::ask{#id …}` block outside fenced and indented code, pmdoc.QuestionBlocks) to the
// reference a `dispatch://` address of its ask makes, as text.Extract reads that address, so a
// `#id` edge is stored as that address's edge is. The ask is the row settlement made for the block
// on doc, or, for a copied block, the ask its block node's copied_from tuple names, which
// settlement states (docs' claimCopies), or, for a block whose node holds none - a copy no
// settlement of this build has claimed yet, in a version the release before wrote - the ask its
// opening line names as copied_from. A block with neither (not settled yet) is absent. It reads
// the latest version's text line by line for its blocks (pmdoc.QuestionBlocks), never parsing the
// document into a tree, and takes no lock.
//
// The map is the document's as the reading transaction leaves it: the version and the block asks
// it has queued and not written yet are read from what those statements write (Pending), since
// no read of the tables answers for them. A `#id` naming a block of the very version being
// written, or one whose ask the same transaction opens - settlement makes the ask of every new
// question block of an edit in one transaction - resolves to the ask it will name once the write
// phase has run.
//
// It costs one statement: whether who may see the document, its latest version and the asks of
// its blocks are read together. A second statement reads the asks copied blocks name, and is sent
// only when a copied block has no ask of its own. A read whose transaction has queued a text that
// declares no question block answers no question and sends no statement.
//
// It answers for who. A document who may not see has no question, as one no row holds has none,
// so not even its block ids are answered, and an ask who may not see is no question of it, nor is
// a copied ask whose own document who may not see. The asks this transaction has queued are the
// writer's own, read by the index for no person.
func QuestionMap(ctx context.Context, q Queryer, who model.Actor, doc string) (map[string]text.Ref, error) {
	meta, err := questionMapWithMeta(ctx, q, &who, doc, nil)
	return meta.Questions, err
}

// CopySourceDoc is one document a copy block of a question map is read from, with its kept
// revision at the map's snapshot.
type CopySourceDoc struct {
	ArtifactID string
	Rev        int64
}

// QuestionMapMeta is a document's question map together with the revision and copy-source metadata
// K2's validator needs (Part C), read in the same statements as the map.
type QuestionMapMeta struct {
	// Questions is the map of declared block id -> ask reference visible to the reader.
	Questions map[string]text.Ref
	// Stored is whether the artifacts row for the document existed in the snapshot.
	Stored bool
	// Visible is whether the document was stored and visible to the reader.
	Visible bool
	// DocumentRev is the document's revision from question_document_revisions.
	DocumentRev int64
	// OwnerIssueKey and OwnerArtifactID name the document's owner: its issue_key when an issue
	// owns it, else the document's own canonical id when stored.
	OwnerIssueKey   string
	OwnerArtifactID string
	// OwnerRev is the document's owner revision from question_owner_revisions.
	OwnerRev int64
	// ProjectKey is the document's project_key, or "" when none.
	ProjectKey string
	// ProjectRev is the document's project revision from question_project_revisions.
	ProjectRev int64
	// CopySourceDocs holds the deduplicated, sorted documents copy blocks of the map are read
	// from (whether or not the reader may see the source ask or its document), each with its
	// revision at the snapshot.
	CopySourceDocs []CopySourceDoc
	// HasCopyStatement is true when the read sent the second statement for copied asks.
	HasCopyStatement bool
	// NoTagOpeningLineOnly is true when any copied block with no ask of its own took its source
	// from its opening line instead of a standing copied_from tuple (K2: answers 200 with no ETag).
	NoTagOpeningLineOnly bool
	// NoTagUnbackedCopy is true when any copied block's source ask was not found in asks or was
	// found on no document (K2 shape 1: answers 200 with no ETag).
	NoTagUnbackedCopy bool
}

// QuestionMapWithMeta is QuestionMap together with K2's metadata, reading cached version blocks
// from cache (or DefaultQuestionBlocksCache when cache is nil).
func QuestionMapWithMeta(ctx context.Context, q Queryer, who model.Actor, doc string, cache *QuestionBlocksCache) (QuestionMapMeta, error) {
	return questionMapWithMeta(ctx, q, &who, doc, cache)
}

// questionMap is QuestionMap for who, or for no person at all where who is nil: the index-time
// resolver's read (Reader.Questions), which answers no reader.
func questionMap(ctx context.Context, q Queryer, who *model.Actor, doc string) (map[string]text.Ref, error) {
	meta, err := questionMapWithMeta(ctx, q, who, doc, nil)
	return meta.Questions, err
}

// questionMapWithMeta is questionMap returning K2's revision and copy-source metadata. Its order:
//
//  1. A text this transaction queued is parsed first (and never kept in cache), and one that
//     declares no question block is answered empty with no statement, so a write that indexes such
//     a text with a `#` candidate sends nothing for this read.
//  2. One statement, from a one-row values list left joined to artifacts, so a document whose
//     row this write has only queued still gives a row: whether who may see the document, the
//     owner columns its asks' addresses read, its kept document/owner/project revisions, the
//     newest non-null-markdown version's number and stamp (with its markdown returned only when
//     (number, stamp) is not among cache's bound pairs, or was bumped by this transaction), as
//     three arrays the block id, id and issue of every ask on a block of it that who may see, and,
//     as two arrays, the block id and source ask of every block node of it holding a standing
//     copied_from tuple.
//  3. The rules each of those parts answered by, in their order, in Go: a document with no stored
//     row drops its entries from cache; a reader is answered nothing for a document no row holds or
//     one it may not see; a stored text is needed where none is queued (using cache's snapshot on a
//     hit, or parsing and offering to cache on a miss); a queued block ask wins over the stored ask
//     of its block; a block ask counts only for a block the latest version declares, and only where
//     the artifacts row exists.
//  4. The asks of the copied blocks with no ask of their own, read in a second statement with the
//     visibility predicates in the select list so every source ask's document and revision are
//     collected even when hidden from who, while only visible asks and documents enter Questions.
func questionMapWithMeta(ctx context.Context, q Queryer, who *model.Actor, doc string, cache *QuestionBlocksCache) (QuestionMapMeta, error) {
	cache = effectiveQuestionBlocksCache(cache)
	cacheKey := doc
	if canonical, ok := canonicalUUID(doc); ok {
		cacheKey = canonical
	}
	pending := pendingOf(ctx)
	markdown, queued := "", false
	if pending != nil {
		markdown, queued = pending.PendingMarkdown(doc)
	}
	var blocks []pmdoc.QuestionBlock
	if queued {
		cache.recordParse()
		if blocks = pmdoc.QuestionBlocks(markdown); len(blocks) == 0 {
			return QuestionMapMeta{}, nil
		}
	}
	// Each statement is built before the call that sends it, as scopeOfWithMeta's are. The three
	// arrays of block asks are ordered alike, by block id, which is unique on a document, so their
	// entries line up; the two arrays of copied_from tuples are ordered alike too, by block id and
	// ask id.
	var args queryArgs
	key := args.param(doc)
	var (
		cachedNumbers []int32
		cachedStamps  []int64
		cachedByNum   map[int32]cachedVersionBlocks
		latestSelect  string
		latestJoin    string
	)
	if queued {
		latestSelect = `null::integer, 0::bigint, false, null::text`
	} else {
		cachedNumbers, cachedStamps, cachedByNum = cache.snapshot(cacheKey)
		numParam := args.param(cachedNumbers)
		stampParam := args.param(cachedStamps)
		latestSelect = `v.number, coalesce(vs.stamp, 0)::bigint, coalesce(vs.own, false),
			case when v.number is null or not dv.visible then null::text
			     when not coalesce(vs.own, false) and exists (
			         select 1 from unnest(` + numParam + `::int[], ` + stampParam + `::bigint[]) as cached(number, stamp)
			         where cached.number = v.number and cached.stamp = coalesce(vs.stamp, 0)
			     ) then null::text
			     else v.markdown end`
		latestJoin = `
		left join lateral (
			select av.number, av.markdown
			from artifact_versions av
			where av.artifact_id = d.id and av.markdown is not null
			order by av.number desc
			limit 1
		) v on true
		left join lateral (
			select coalesce(sum(vr.weight), 0)::bigint as stamp,
			       coalesce(bool_or(vr.xid = pg_current_xact_id_if_assigned()), false) as own
			from question_version_revisions vr
			where v.number is not null and vr.artifact_id = d.id and vr.number = v.number
		) vs on true`
	}
	docVisible := args.visible(who, "artifact", `a.ref_key`)
	askVisible := args.andVisible(who, "ask", `k.id::text`)
	query := `
		select dv.visible, a.id is not null, a.project_key, coalesce(a.slug, ''),
		       a.issue_key,
		       ` + documentRevisionSQL(`d.id`) + `,
		       ` + ownerRevisionSQL(`a.issue_key`, `case when a.issue_key is null then a.id end`) + `,
		       ` + projectRevisionSQL(`a.project_key`) + `,
		       ` + latestSelect + `,
		       coalesce(b.block_ids, '{}'), coalesce(b.ids, '{}'), coalesce(b.issue_keys, '{}'),
		       coalesce(cp.block_ids, '{}'), coalesce(cp.ask_ids, '{}')
		from (values (` + key + `::uuid)) d (id)
		left join artifacts a on a.id = d.id
		cross join lateral (select ` + docVisible + ` as visible) dv` + latestJoin + `
		cross join lateral (
			select array_agg(k.block_id order by k.block_id) as block_ids,
			       array_agg(k.id::text order by k.block_id) as ids,
			       array_agg(k.issue_key order by k.block_id) as issue_keys
			from asks k
			where k.block_artifact_id = d.id and k.block_id is not null` + askVisible + `
		) b
		cross join lateral (
			select array_agg(db.block_id order by db.block_id, c.to_id) as block_ids,
			       array_agg(c.to_id order by db.block_id, c.to_id) as ask_ids
			from document_blocks db
			` + copiedFromTupleJoin("db") + `
			where db.artifact_id = d.id and db.node_address is not null and c.asserted
		) cp`
	var (
		visible, stored              bool
		project, docIssueKey         *string
		slug                         string
		docRev, ownerRev, projectRev int64
		versionNumber                *int32
		versionStamp                 int64
		versionOwn                   bool
		storedMarkdown               *string
		blockIDs, askIDs             []string
		issueKeys                    []*string
		copiedBlockIDs, copiedAskIDs []string
	)
	if err := q.QueryRow(ctx, query, args.values...).Scan(
		&visible, &stored, &project, &slug, &docIssueKey,
		&docRev, &ownerRev, &projectRev,
		&versionNumber, &versionStamp, &versionOwn, &storedMarkdown,
		&blockIDs, &askIDs, &issueKeys, &copiedBlockIDs, &copiedAskIDs,
	); err != nil {
		return QuestionMapMeta{}, fmt.Errorf("read the question map of document %s: %w", doc, err)
	}
	meta := QuestionMapMeta{
		Stored:      stored,
		Visible:     stored && visible,
		DocumentRev: docRev,
		OwnerRev:    ownerRev,
		ProjectRev:  projectRev,
	}
	if docIssueKey != nil {
		meta.OwnerIssueKey = *docIssueKey
	} else if stored {
		meta.OwnerArtifactID = cacheKey
	}
	if project != nil {
		meta.ProjectKey = *project
	}
	if !stored {
		cache.dropDocument(cacheKey)
	}
	if who != nil && (!stored || !visible) {
		return meta, nil
	}
	if !queued {
		if versionNumber == nil {
			return meta, nil
		}
		if storedMarkdown != nil {
			cache.recordMarkdownRead()
			cache.recordParse()
			blocks = pmdoc.QuestionBlocks(*storedMarkdown)
			if !versionOwn && stored {
				cache.keep(cacheKey, *versionNumber, versionStamp, blocks)
			}
		} else {
			entry, ok := cachedByNum[*versionNumber]
			if !ok || entry.stamp != versionStamp {
				return QuestionMapMeta{}, fmt.Errorf("question map cache missed bound version (%d, %d) for document %s", *versionNumber, versionStamp, doc)
			}
			blocks = entry.blocks
		}
		if len(blocks) == 0 {
			return meta, nil
		}
	}
	questions := map[string]text.Ref{}
	if stored {
		declared := make(map[string]struct{}, len(blocks))
		for _, block := range blocks {
			declared[block.ID] = struct{}{}
		}
		for index, blockID := range blockIDs {
			if _, isDeclared := declared[blockID]; isDeclared {
				questions[blockID] = questionRef(askIDs[index], issueKeys[index], project, slug)
			}
		}
		// A block the transaction has queued a write of is read from that write alone, which is
		// the row as it will stand: its ask is set after the stored ones, over the stored ask of
		// its block.
		if pending != nil {
			for _, ask := range pending.PendingBlockAsks(doc) {
				if _, isDeclared := declared[ask.BlockID]; isDeclared {
					questions[ask.BlockID] = questionRef(ask.ID, ask.IssueKey, project, slug)
				}
			}
		}
	}
	stated := make(map[string]string, len(copiedBlockIDs))
	for index, blockID := range copiedBlockIDs {
		if ask, ok := canonicalUUID(copiedAskIDs[index]); ok {
			stated[blockID] = ask
		}
	}
	copiedBy := map[string][]string{}
	sources := []string{}
	for _, block := range blocks {
		if _, own := questions[block.ID]; own {
			continue
		}
		source, held := stated[block.ID]
		if !held {
			source = block.CopiedFrom
			if source != "" {
				meta.NoTagOpeningLineOnly = true
				if canonical, ok := canonicalUUID(source); ok {
					source = canonical
				} else {
					meta.NoTagUnbackedCopy = true
					continue
				}
			}
		}
		if source == "" {
			continue
		}
		if _, listed := copiedBy[source]; !listed {
			sources = append(sources, source)
		}
		copiedBy[source] = append(copiedBy[source], block.ID)
	}
	if len(sources) == 0 {
		meta.Questions = questions
		return meta, nil
	}
	meta.HasCopyStatement = true
	var copiedArgs queryArgs
	copySourceDoc := `coalesce(k.block_artifact_id, ` + store.CastableUUID(`k.anchor->>'artifact_id'`) + `, k.artifact_id)`
	query = `
		select k.id::text,
		       k.issue_key,
		       a.id::text,
		       a.project_key,
		       coalesce(a.slug, ''),
		       ` + documentRevisionSQL(`a.id`) + `,
		       ` + copiedArgs.visible(who, "ask", `k.id::text`) + `,
		       ` + copiedArgs.visible(who, "artifact", `a.ref_key`) + `
		from asks k
		left join artifacts a on a.id = ` + copySourceDoc + `
		where k.id = any(` + copiedArgs.param(sources) + `::uuid[])`
	copied, copyDocs, foundCount, unbacked, err := scanCopiedQuestions(q.Query(ctx, query, copiedArgs.values...))
	if err != nil {
		return QuestionMapMeta{}, fmt.Errorf("read the copied questions of document %s: %w", doc, err)
	}
	if unbacked || foundCount < len(sources) {
		meta.NoTagUnbackedCopy = true
	}
	if len(copyDocs) > 0 {
		meta.CopySourceDocs = make([]CopySourceDoc, 0, len(copyDocs))
		for artifactID, rev := range copyDocs {
			meta.CopySourceDocs = append(meta.CopySourceDocs, CopySourceDoc{ArtifactID: artifactID, Rev: rev})
		}
		slices.SortFunc(meta.CopySourceDocs, func(left, right CopySourceDoc) int {
			return cmp.Compare(left.ArtifactID, right.ArtifactID)
		})
	}
	for source, ref := range copied {
		for _, blockID := range copiedBy[source] {
			questions[blockID] = ref
		}
	}
	meta.Questions = questions
	return meta, nil
}

// copiedFromTupleJoin is the lateral join c over graph_tuples that answers, for each block row
// aliased by alias (document_blocks), the newest copied_from tuple from its block node to each ask
// node, as c.to_id, with that tuple's asserted column, c.asserted: whether it asserts or retracts
// (graphstore.CurrentTupleRead). So it answers retracted copies too, and each of its two callers,
// questionMap and DocumentCopiedFrom, keeps only the rows where c.asserted. The cut is not in
// CurrentTupleRead's narrow predicate, which filters before distinct on picks the newest tuple:
// there a retraction would bring back an older assertion.
func copiedFromTupleJoin(alias string) string {
	return `cross join lateral (` + graphstore.CurrentTupleRead(`t.to_kind, t.to_id`, `t.to_id, t.asserted`,
		`t.from_kind = `+alias+`.node_kind and t.from_id = `+alias+`.node_address and t.kind = '`+graphstore.TupleCopiedFrom+`'
			  and t.to_kind = '`+graphstore.KindAsk+`'`) + `
		) c`
}

// DocumentCopiedFrom is, for every block of document doc whose block node the document's block
// index holds, whatever the block's type now, the ask that node's copied_from tuple names as it
// stands now (graphstore.TupleCopiedFrom, graphstore.CurrentTupleRead), keyed by block id.
// Settlement reads it once, to retract the copied_from of each block that is no longer an ask
// block copying an ask (docs' claimCopies): one a person retyped, or one the settlement's version
// drops.
func DocumentCopiedFrom(ctx context.Context, q Queryer, doc string) (map[string]string, error) {
	rows, err := q.Query(ctx, `
		select d.block_id, c.to_id
		from document_blocks d
		`+copiedFromTupleJoin("d")+`
		where d.artifact_id = $1::uuid and d.node_address is not null and c.asserted
	`, doc)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	stated := map[string]string{}
	for rows.Next() {
		var block, ask string
		if err := rows.Scan(&block, &ask); err != nil {
			return nil, err
		}
		if id, ok := canonicalUUID(ask); ok {
			stated[block] = id
		}
	}
	return stated, rows.Err()
}

// AskRef is the `dispatch://` address of one ask a question map holds, as every writer of an
// ask's address writes it (itemRef): under its issue, or under the project document that owns
// it. It is "" for an ask no address names - one on an agent conversation's document - which is
// still the ask the `#id` names, stored as the edge its id makes.
func AskRef(ref text.Ref) string {
	if ref.IssueKey != "" {
		return itemRef("ask", &ref.IssueKey, "", "", ref.ID)
	}
	return itemRef("ask", nil, ref.Project, ref.Document, ref.ID)
}

// scanCopiedQuestions reads rows of (ask id, issue key, source doc id, source doc project, source
// doc slug, source doc revision, ask visible, source doc visible). Every source ask's backing
// document and its revision are collected into copyDocs even when hidden from the reader (K2),
// while only rows visible on both sides enter visible. unbacked is true if any returned ask has no
// backing document row.
func scanCopiedQuestions(rows pgx.Rows, err error) (visible map[string]text.Ref, copyDocs map[string]int64, found int, unbacked bool, scanErr error) {
	if err != nil {
		return nil, nil, 0, false, err
	}
	defer rows.Close()
	visible = map[string]text.Ref{}
	copyDocs = map[string]int64{}
	for rows.Next() {
		var askID, slug string
		var issueKey, docID, project *string
		var docRev int64
		var askVisible, docVisible bool
		if err := rows.Scan(&askID, &issueKey, &docID, &project, &slug, &docRev, &askVisible, &docVisible); err != nil {
			return nil, nil, 0, false, err
		}
		found++
		if docID == nil {
			unbacked = true
		} else {
			copyDocs[*docID] = docRev
		}
		if askVisible && docVisible {
			visible[askID] = questionRef(askID, issueKey, project, slug)
		}
	}
	return visible, copyDocs, found, unbacked, rows.Err()
}

// questionRef is the reference of ask id on issue issueKey, or, where it is on none, on the
// document of project and slug: an ask on an issue as `dispatch://<KEY>/ask/<id>` reads, one on a
// project document as `dispatch://<PROJECT>/artifact/<slug>/ask/<id>` does (itemRef writes
// both, and the document of the second is the owner its reference names). An ask whose document
// is an agent conversation's has no address (itemRef answers none); it is still the ask the
// `#id` names, and the edge stored for it is the one its id makes.
func questionRef(id string, issueKey, project *string, slug string) text.Ref {
	ref := text.Ref{Kind: "ask", ID: id}
	if issueKey != nil {
		ref.IssueKey = *issueKey
	} else if project != nil {
		ref.Project, ref.Document = *project, slug
	}
	return ref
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
