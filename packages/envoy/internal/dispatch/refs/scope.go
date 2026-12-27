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
	commentOwnScope     = commentOwnScopeOf(askScope)
	commentOwnScopeJoin = `left join asks k on k.id = c.ask_id ` + askScopeJoin
)

func commentOwnScopeOf(askDocument string) string {
	return `coalesce(` + store.CastableUUID(`c.anchor->>'artifact_id'`) + `, c.artifact_id, ` + askDocument + `)`
}

var commentScopeSelect = `select ` + commentOwnScope + `::text, c.reply_to::text, cs.id::text`

var commentSpecJoin = issueSpecJoin("left join", "cs", "c")

var messageScopeJoin = issueSpecJoin("join", "s", "m")

func ScopeOf(ctx context.Context, q store.Queryer, who model.Actor, kind, id string, beside ...ScopeBeside) (ScopeMeta, error) {
	return scopeOf(ctx, q, &who, kind, id, beside...)
}

// ScopeBeside is a select of one row that ScopeOf reads in its own statement, whether or not that
// statement finds the source. Select writes it for the source's canonical id and binds each value
// with param; Into takes its columns. A source ScopeOf answers without a statement leaves Into as
// it was.
type ScopeBeside struct {
	Select func(id string, param func(value any) string) string
	Into   []any
}

func (args *queryArgs) scopeBeside(id string, beside []ScopeBeside) (before, after string, into []any) {
	if len(beside) == 0 {
		return "", "", nil
	}
	return `with beside as materialized (` + beside[0].Select(id, args.param) + `)
		select scope.*, beside.* from beside left join (`, `) scope on true`, beside[0].Into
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

func askSelectsOnlyItsSpec(ask string) string {
	return `coalesce(` + askDocuments(ask) + `) is null`
}

func AskScopeColumn(ask, spec string) string {
	return `coalesce(` + askDocuments(ask) + `, ` + spec + `.id)`
}

func AskScopeJoin(ask, spec string) string {
	return issueSpecJoin("left join", spec, ask)
}

func issueSpecJoin(join, spec, holder string) string {
	return join + ` artifacts ` + spec + ` on ` + spec + `.id = ` + issueSpecID(holder+`.issue_key`)
}

func issueSpecID(issueKey string) string {
	return `(select issue_spec.id from artifacts issue_spec where issue_spec.issue_key = ` + issueKey + ` and issue_spec.is_primary)`
}

func IssueSpec(issueKey string) string {
	return issueSpecID(issueKey) + `::text`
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

func scopeOf(ctx context.Context, q store.Queryer, who *model.Actor, kind, id string, beside ...ScopeBeside) (ScopeMeta, error) {
	id, ok := canonicalUUID(id)
	if !ok {
		return ScopeMeta{}, nil
	}
	if kind == "artifact" {
		return ScopeMeta{Document: id}, nil
	}
	if kind == "comment" {
		return commentScope(ctx, q, who, id, beside...)
	}
	if kind != "ask" && kind != "message" {
		return ScopeMeta{}, nil
	}
	var args queryArgs
	key := args.param(id)
	scope := loaderScopeAccess{}
	with := ""
	if who != nil {
		argument, err := ScopeReaderArg(*who, nil)
		if err != nil {
			return ScopeMeta{}, err
		}
		var reader string
		reader, scope = scopeReaderSQL(args.param(argument))
		with = `with ` + reader
	}
	askDocument, messageDocument := scope.document(askScope), scope.document(`s.id`)
	before, after, into := args.scopeBeside(id, beside)
	var row pgx.Row
	if kind == "ask" {
		row = q.QueryRow(ctx, before+with+`
			select `+askDocument+`::text, k.issue_key, k.artifact_id::text,
			       `+ownerRevisionSQL(`k.issue_key`, `k.artifact_id`)+`
			from asks k `+askScopeJoin+`
			left join artifacts s on s.id = `+askScope+`
			where k.id = `+key+` and `+scope.visible("ask", `k.id::text`)+` and `+scope.itemReadable("k")+`
			  and `+scope.visible("artifact", `s.ref_key`)+after, args.values...)
	} else {
		row = q.QueryRow(ctx, before+with+`
			select `+messageDocument+`::text, m.issue_key, null::text,
			       `+ownerRevisionSQL(`m.issue_key`, `null::uuid`)+`
			from messages m `+messageScopeJoin+`
			where m.id = `+key+` and `+scope.visible("message", `m.id::text`)+` and `+scope.messageReadable("m")+`
			  and `+scope.visible("artifact", `s.ref_key`)+after, args.values...)
	}
	var (
		doc, ownerIssue, ownerArtifact *string
		ownerRev                       *int64
	)
	err := row.Scan(append([]any{&doc, &ownerIssue, &ownerArtifact, &ownerRev}, into...)...)
	if errors.Is(err, pgx.ErrNoRows) {
		return ScopeMeta{}, nil
	}
	if err != nil {
		return ScopeMeta{}, fmt.Errorf("read a reference source's scope: %w", err)
	}
	return scopeMetaOf(doc, ownerIssue, ownerArtifact, ownerRev), nil
}

func scopeMetaOf(doc, ownerIssue, ownerArtifact *string, ownerRev *int64) ScopeMeta {
	var meta ScopeMeta
	if ownerRev != nil {
		meta.OwnerRev = *ownerRev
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
	return meta
}

func commentScope(ctx context.Context, q store.Queryer, who *model.Actor, id string, beside ...ScopeBeside) (ScopeMeta, error) {
	var args queryArgs
	key := args.param(id)
	scope := loaderScopeAccess{}
	reader := ""
	if who != nil {
		argument, err := ScopeReaderArg(*who, nil)
		if err != nil {
			return ScopeMeta{}, err
		}
		reader, scope = scopeReaderSQL(args.param(argument))
		reader += `, `
	}
	walk := scope.commentWalk(key)
	var (
		doc, ownerIssue, ownerArtifact *string
		ownerRev                       *int64
		crossedOwner                   *bool
	)
	before, after, into := args.scopeBeside(id, beside)
	err := q.QueryRow(ctx, before+`
		with recursive `+reader+walk+`,
		start_row as (
			select issue_key, artifact_id from walk where depth = 1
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
		cross join resolved r`+after, args.values...).Scan(append([]any{&doc, &ownerIssue, &ownerArtifact, &ownerRev, &crossedOwner}, into...)...)
	if errors.Is(err, pgx.ErrNoRows) {
		return ScopeMeta{}, nil
	}
	if err != nil {
		return ScopeMeta{}, fmt.Errorf("read the scope of comment %s: %w", id, err)
	}
	meta := scopeMetaOf(doc, ownerIssue, ownerArtifact, ownerRev)
	meta.CrossedOwner = crossedOwner != nil && *crossedOwner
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

var pendingMessageScopeQuery = `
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
