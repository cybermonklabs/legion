package refs

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var (
	askScope     = AskScopeColumn("k", "ks")
	askScopeJoin = AskScopeJoin("k", "ks")
)

var (
	commentOwnScope     = `coalesce(` + store.CastableUUID(`c.anchor->>'artifact_id'`) + `, c.artifact_id, ` + askScope + `)`
	commentOwnScopeJoin = `left join asks k on k.id = c.ask_id ` + askScopeJoin
)

var commentScopeSelect = `select ` + commentOwnScope + `::text, c.reply_to::text, cs.id::text`

const commentSpecJoin = `left join artifacts cs on cs.issue_key = c.issue_key and cs.is_primary`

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
	Document        string
	OwnerIssueKey   string
	OwnerArtifactID string
	OwnerRev        int64
	CrossedOwner    bool
}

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

func scopeOf(ctx context.Context, q store.Queryer, who *model.Actor, kind, id string) (ScopeMeta, error) {
	id, ok := canonicalUUID(id)
	if !ok {
		return ScopeMeta{}, nil
	}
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

func commentScope(ctx context.Context, q store.Queryer, who *model.Actor, id string) (ScopeMeta, error) {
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
	IssueKey         *string
	ArtifactID       *string
	AnchorArtifactID *string
	BlockArtifactID  *string
	AskID            *string
	ReplyTo          *string
}

var pendingAskScopeQuery = `
	with k (block_artifact_id, anchor, artifact_id, issue_key) as (
		select $1::uuid, jsonb_build_object('artifact_id', $2::text), $3::uuid, $4::text
	)
	select ` + askScope + `::text from k ` + askScopeJoin

var pendingCommentScopeQuery = `
	with c (anchor, artifact_id, ask_id, reply_to, issue_key) as (
		select jsonb_build_object('artifact_id', $1::text), $2::uuid, $3::uuid, $4::uuid, $5::text
	)
	` + commentScopeSelect + ` from c ` + commentOwnScopeJoin + ` ` + commentSpecJoin

const pendingMessageScopeQuery = `
	with m (issue_key) as (select $1::text)
	select s.id::text from m ` + messageScopeJoin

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

var commentSeedJoins = commentOwnScopeJoin + `
		` + commentSpecJoin

var commentSeedScope = `(` + commentOwnScope + ` = $1
		       or (` + commentOwnScope + ` is null and c.reply_to is null and cs.id = $1))`

var scopeSourcesQuery = `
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

func ScopeSources(ctx context.Context, q store.Queryer, doc string) ([]Target, error) {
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

func canonicalUUID(id string) (string, bool) {
	parsed, err := uuid.Parse(id)
	if err != nil {
		return "", false
	}
	return parsed.String(), true
}
