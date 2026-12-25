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

func ScopeOf(ctx context.Context, q store.Queryer, who model.Actor, kind, id string) (ScopeMeta, error) {
	return scopeOf(ctx, q, &who, kind, id)
}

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

func AskScopeColumn(ask, spec string) string {
	return `coalesce(` + askDocuments(ask) + `, ` + spec + `.id)`
}

func AskScopeJoin(ask, spec string) string {
	return `left join artifacts ` + spec + ` on ` + spec + `.issue_key = ` + ask + `.issue_key and ` + spec + `.is_primary`
}

func IssueSpec(issueKey string) string {
	return `(select s.id::text from artifacts s where s.issue_key = ` + issueKey + ` and s.is_primary)`
}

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
	statement, scope, read := scopeStatementOf(ctx, q, who, kind, id)
	if !read {
		return scope, nil
	}
	return statement.scan(statement.row)
}

func QueueScopeOf(b *pgx.Batch, who model.Actor, kind, id string, scope *ScopeMeta) bool {
	statement, known, read := scopeStatementOf(nil, nil, &who, kind, id)
	if !read {
		*scope = known
		return false
	}
	b.Queue(statement.sql, statement.args...).QueryRow(func(row pgx.Row) error {
		var err error
		*scope, err = statement.scan(row)
		return err
	})
	return true
}

type scopeStatement struct {
	sql  string
	args []any
	scan func(pgx.Row) (ScopeMeta, error)
	row  pgx.Row
}

func (s *scopeStatement) query(ctx context.Context, q store.Queryer, sql string, args []any) {
	s.sql, s.args = sql, args
	if q != nil {
		s.row = q.QueryRow(ctx, sql, args...)
	}
}

func scopeStatementOf(ctx context.Context, q store.Queryer, who *model.Actor, kind, id string) (scopeStatement, ScopeMeta, bool) {
	id, ok := canonicalUUID(id)
	if !ok {
		return scopeStatement{}, ScopeMeta{}, false
	}
	var args queryArgs
	key := args.param(id)
	statement := scopeStatement{scan: scanSourceScope}
	switch kind {
	case "artifact":
		return scopeStatement{}, ScopeMeta{Document: id}, false
	case "ask":
		askVisible := args.andVisible(who, "ask", `k.id::text`)
		docVisible := args.andVisible(who, "artifact", `s.ref_key`)
		statement.query(ctx, q, `
			select (`+askScope+`)::text,
			       k.issue_key,
			       k.artifact_id::text,
			       `+ownerRevisionSQL(`k.issue_key`, `k.artifact_id`)+`
			from asks k `+askScopeJoin+`
			left join artifacts s on s.id = `+askScope+`
			where k.id = `+key+askVisible+docVisible, args.values)
	case "comment":
		return commentScopeStatement(ctx, q, who, id), ScopeMeta{}, true
	case "message":
		messageVisible := args.andVisible(who, "message", `m.id::text`)
		docVisible := args.andVisible(who, "artifact", `s.ref_key`)
		statement.query(ctx, q, `
			select s.id::text,
			       m.issue_key,
			       null::text,
			       `+ownerRevisionSQL(`m.issue_key`, `null::uuid`)+`
			from messages m `+messageScopeJoin+`
			where m.id = `+key+messageVisible+docVisible, args.values)
	default:
		return scopeStatement{}, ScopeMeta{}, false
	}
	return statement, ScopeMeta{}, true
}

func scanSourceScope(row pgx.Row) (ScopeMeta, error) {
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
	statement := commentScopeStatement(ctx, q, who, id)
	return statement.scan(statement.row)
}

func commentScopeStatement(ctx context.Context, q store.Queryer, who *model.Actor, id string) scopeStatement {
	var args queryArgs
	key := args.param(id)
	ownVisible := args.visible(who, "artifact", `own.ref_key`)
	specVisible := args.visible(who, "artifact", `cs.ref_key`)
	commentVisible := args.andVisible(who, "comment", `c.id::text`)
	var statement scopeStatement
	statement.query(ctx, q, `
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
		cross join resolved r`, args.values)
	statement.scan = func(row pgx.Row) (ScopeMeta, error) {
		var (
			doc, ownerIssue, ownerArtifact *string
			ownerRev                       int64
			crossedOwner                   bool
		)
		err := row.Scan(&doc, &ownerIssue, &ownerArtifact, &ownerRev, &crossedOwner)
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
	return statement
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
