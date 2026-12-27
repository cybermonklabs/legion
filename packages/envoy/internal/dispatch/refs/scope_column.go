package refs

import (
	"encoding/json"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type scopeReaderArgument struct {
	Author     json.RawMessage `json:"author"`
	Viewer     json.RawMessage `json:"viewer"`
	Credential json.RawMessage `json:"credential"`
}

// ScopeReaderArg binds the author credential separately from project and conversation access.
// A supplied Actor.Viewer is authoritative. Otherwise credential is the authenticated access
// credential encoded by access.CredentialArgument, resolved in the scope statement's snapshot.
// A nil credential uses who's authenticated credential. VisibilityArg remains author-only.
func ScopeReaderArg(who model.Actor, credential []byte) ([]byte, error) {
	author, _ := graphstore.ActingCredentialBytes(who)
	argument := scopeReaderArgument{Author: author}
	if who.Viewer != nil {
		argument.Viewer = access.VisibilityArgument(*who.Viewer)
	} else {
		if credential == nil {
			var err error
			credential, err = access.CredentialArgument(who)
			if err != nil {
				return nil, err
			}
		}
		argument.Credential = credential
	}
	return json.Marshal(argument)
}

// ScopeReaderSQL forms ScopeReaderArg's SQL value from an author-only VisibilityArg expression
// and an access.VisibilityArgument expression already resolved in the statement's snapshot.
func ScopeReaderSQL(author, viewer string) string {
	return `jsonb_build_object('author', ` + author + `::jsonb, 'viewer', ` + viewer + `::jsonb)`
}

func askScopeFrom(id string) string {
	return `from asks k ` + askScopeJoin + `
			left join artifacts s on s.id = ` + askScope + `
			where k.id = ` + id
}

func messageScopeFrom(id string) string {
	return `from messages m ` + messageScopeJoin + ` where m.id = ` + id
}

func storedCommentScopeWalk(start string) string {
	step := commentOwnScope + `, c.reply_to, cs.id, c.issue_key, c.artifact_id, k.id is not null, k.issue_key, k.artifact_id`
	return `walk (depth, id, own_doc, reply_to, spec_doc, issue_key, artifact_id,
			ask_present, ask_issue_key, ask_artifact_id, path) as (
			select 1, c.id, ` + step + `, array[c.id]
			from comments c ` + commentOwnScopeJoin + ` ` + commentSpecJoin + `
			where c.id = ` + start + `
			union all
			select w.depth + 1, c.id, ` + step + `, w.path || c.id
			from walk w join comments c on c.id = w.reply_to ` + commentOwnScopeJoin + ` ` + commentSpecJoin + `
			where w.own_doc is null and w.reply_to is not null and not (w.reply_to = any(w.path))
		),
		ending as (select * from walk order by depth desc limit 1),
		resolved as (
			select case when own_doc is not null then own_doc
			            when reply_to is null then spec_doc end as doc_id
			from ending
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

type loaderScopeAccess struct {
	seen     string
	viewer   func() string
	every    string
	reserved string
}

func (scope loaderScopeAccess) visible(kind, address string) string {
	if scope.seen == "" {
		return `true`
	}
	visible := VisibleKind(kind, address, scope.seen)
	if scope.reserved != "" {
		return `(case when ` + scope.reserved + ` then ` + visible + ` else true end)`
	}
	return visible
}

func (scope loaderScopeAccess) accessRule(rule func(string) string) string {
	if scope.viewer == nil {
		return `true`
	}
	readable := rule(scope.viewer())
	if scope.every != "" {
		return `(case when ` + scope.every + ` then true else ` + readable + ` end)`
	}
	return readable
}

func (scope loaderScopeAccess) itemReadable(alias string) string {
	return scope.accessRule(func(viewer string) string {
		return access.ItemOwnerClause(alias+`.issue_key`, alias+`.artifact_id`, viewer)
	})
}

func (scope loaderScopeAccess) messageReadable(alias string) string {
	return scope.accessRule(func(viewer string) string { return access.MessageClause(alias, viewer) })
}

func (scope loaderScopeAccess) documentAvailable(alias string) string {
	return alias + `.id is not null and ` + scope.visible("artifact", alias+`.ref_key`) + ` and ` +
		scope.accessRule(func(viewer string) string { return access.DocumentClause(alias, viewer) })
}

func (scope loaderScopeAccess) document(id string) string {
	return `(select scope_document.id from artifacts scope_document
		where scope_document.id = ` + id + ` and ` + scope.documentAvailable("scope_document") + `)`
}

func (scope loaderScopeAccess) accessTested(test string) string {
	if scope.viewer == nil {
		return `false`
	}
	if scope.every != "" {
		return `(case when ` + scope.every + ` then false else ` + test + ` end)`
	}
	return test
}

func (scope loaderScopeAccess) askHidden() string {
	return scope.accessTested(`(k.id is not null and not (` + scope.itemReadable("k") + `)
		and ` + scope.visible("ask", `k.id::text`) + ` and ` + scope.visible("artifact", documentAddressOf(askScope)) + `)`)
}

func (scope loaderScopeAccess) replyHidden() string {
	return scope.accessTested(`exists (select 1 from comments scope_reply where scope_reply.id = c.reply_to
		and not (` + scope.itemReadable("scope_reply") + `) and ` + scope.visible("comment", `scope_reply.id::text`) + `
		and ` + scope.visible("artifact", documentAddressOf(replySelection(`scope_reply.id`))) + `)`)
}

func replySelection(id string) string {
	return `(select coalesce(` + commentOwnScope + `, case when c.reply_to is null then cs.id end)
		from comments c ` + commentOwnScopeJoin + ` ` + commentSpecJoin + ` where c.id = ` + id + `)`
}

func documentAddressOf(id string) string {
	return `(select scope_selected.ref_key from artifacts scope_selected where scope_selected.id = ` + id + `)`
}

func (scope loaderScopeAccess) commentStepJoins() string {
	return commentOwnScopeJoin + `
		cross join lateral (select ` + scope.askHidden() + ` as ask_hidden offset 0) scope_ask
		cross join lateral (select ` + commentOwnScopeOf(`case when scope_ask.ask_hidden then null::uuid else `+askScope+` end`) + ` as own_doc,
			case when ` + scope.replyHidden() + ` then null::uuid else c.reply_to end as reply_to offset 0) scope_step`
}

func (scope loaderScopeAccess) commentBlocked() string {
	direct := commentOwnScopeOf(`null::uuid`)
	readable := scope.visible("ask", `k.id::text`) + ` and ` + scope.itemReadable("k")
	return `(case when ` + direct + ` is null and k.id is not null and not scope_ask.ask_hidden
		then ` + askBlocks(readable, `k.issue_key`, `c.issue_key`, askSelectsOnlyItsSpec("k", "ks")) + ` else false end)`
}

func askBlocks(readable, askIssue, issue, onlySpec string) string {
	return `not ((` + readable + `) or ` + askIssue + ` = ` + issue + ` and ` + onlySpec + `)`
}

func (scope loaderScopeAccess) commentWalk(start string) string {
	joins := scope.commentStepJoins() + ` ` + commentSpecJoin + `
		left join artifacts own on own.id = scope_step.own_doc`
	step := `scope_step.own_doc, ` + scope.documentAvailable("own") + `,
			scope_step.reply_to, cs.id, case when scope_step.reply_to is null and scope_step.own_doc is null then ` + scope.documentAvailable("cs") + ` end,
			` + scope.commentBlocked() + `, c.issue_key, c.artifact_id, k.id is not null, k.issue_key, k.artifact_id`
	readable := ` and ` + scope.visible("comment", `c.id::text`) + ` and ` + scope.itemReadable("c")
	return `walk (depth, id, own_doc, own_visible, reply_to, spec_doc, spec_visible, blocked,
			issue_key, artifact_id, ask_present, ask_issue_key, ask_artifact_id, path) as (
			select 1, c.id, ` + step + `, array[c.id]
			from comments c ` + joins + `
			where c.id = ` + start + readable + `
			union all
			select w.depth + 1, c.id, ` + step + `, w.path || c.id
			from walk w
			join comments c on c.id = w.reply_to ` + joins + `
			where w.own_doc is null and not w.blocked and w.reply_to is not null
			  and not (w.reply_to = any(w.path))` + readable + `
		),
		ending as (select * from walk order by depth desc limit 1),
		resolved as (
			select case
			         when e.blocked then null::uuid
			         when e.own_doc is not null then case when e.own_visible then e.own_doc end
			         when e.reply_to is not null then null::uuid
			         when e.spec_doc is not null then case when e.spec_visible then e.spec_doc end
			       end as doc_id
			from ending e
		)`
}

func (scope loaderScopeAccess) source(kind string) string {
	switch kind {
	case "artifact":
		return `scope_source.id::text`
	case "ask":
		return `(select ` + scope.document(askScope) + `::text from asks k ` + askScopeJoin + `
			where k.id = scope_source.id and ` + scope.visible("ask", `k.id::text`) + ` and ` + scope.itemReadable("k") + `)`
	case "comment":
		return `(with recursive ` + scope.commentWalk(`scope_source.id`) + ` select doc_id::text from resolved)`
	case "message":
		return `(select ` + scope.document(`s.id`) + `::text from messages m ` + messageScopeJoin + `
			where m.id = scope_source.id and ` + scope.visible("message", `m.id::text`) + ` and ` + scope.messageReadable("m") + `)`
	}
	return `null::text`
}

func loaderScopeColumn(kind, id, seen string, viewer func() string) string {
	scope := loaderScopeAccess{seen: seen, viewer: viewer}
	return `(select ` + scope.source(kind) + ` as text_scope from (select ` + id + ` as id) scope_source)`
}

func loaderReplyBlockScopeColumn(column, seen string, viewer func() string) string {
	kind, id := replyBlockHolder(column)
	scope := loaderScopeAccess{seen: seen, viewer: viewer}
	return sourceByKind(kind, id, ` as text_scope`, scope.source)
}

func scopeReaderSQL(param string) (string, loaderScopeAccess) {
	argument := `(` + param + `::jsonb)`
	credential := `(` + argument + `->'credential')`
	viewer := `(select viewer from scope_reader)`
	with := `scope_reader as materialized (
		select nullif(` + argument + `->'author', 'null'::jsonb) as author,
		       case when ` + credential + ` is null or ` + credential + ` = 'null'::jsonb
		            then nullif(` + argument + `->'viewer', 'null'::jsonb)
		            else ` + access.ResolveArgumentSQL(credential) + ` end as viewer
	)`
	scope := loaderScopeAccess{
		seen: `(select author from scope_reader)`, viewer: func() string { return viewer },
		every: `(` + access.ViewerFlag(viewer, "all") + ` or (` + access.ViewerFlag(viewer, "open") + ` and not ` + access.ViewerFlag(viewer, "private") + `))`,
	}
	return with, scope
}

// ScopeColumn is the selected document of a source, as a text column in the read's statement.
// id is a uuid SQL expression; param binds ScopeReaderArg, not VisibilityArg. An ask selects
// block, valid anchor, owner, then issue spec. A comment selects local anchor, owner, its ask's
// choice (including the ask's issue spec), then its reply chain and root spec. Selection happens
// before target existence, author visibility and reader access are tested. An unavailable target
// or required intermediary returns SQL null without substitution. An ask the reader may not read,
// on the comment's own issue and holding no block, valid anchor or owner, still selects that
// issue's spec in its place, and the walk never passes it. A replied-to comment or an ask that
// the reader may not read only through project or conversation access, while it and the document
// it selects pass author reservation, adds nothing: the comment resolves from its own remaining
// inputs, never from that intermediary's selection or past it. A stored deleted or retired
// document remains a target. Artifact sources identify themselves; other unsupported kinds name
// no document. Source-row admission and omission of unrequested scope stay with the caller.
func ScopeColumn(kind, id, param string) string {
	if kind == "artifact" {
		return `(select ` + id + `::text as text_scope)`
	}
	if kind != "ask" && kind != "comment" && kind != "message" {
		return `(select null::text as text_scope)`
	}
	with, scope := scopeReaderSQL(param)
	return `(with ` + with + ` select ` + scope.source(kind) + ` as text_scope from (select ` + id + ` as id) scope_source)`
}

// ScopeColumnByKind is ScopeColumn for a text kind expression and uuid id expression.
// param binds ScopeReaderArg; only the source's own arm is evaluated.
func ScopeColumnByKind(kind, id, param string) string {
	with, scope := scopeReaderSQL(param)
	return `(with ` + with + ` select ` + sourceByKind(kind, id, ``, scope.source) + ` as text_scope)`
}

// ReplyBlockScopeColumn is ScopeColumnByKind for the holder in replies_to_block.
// param binds ScopeReaderArg. A block resolves against its holder's document.
func ReplyBlockScopeColumn(column, param string) string {
	kind, id := replyBlockHolder(column)
	return ScopeColumnByKind(kind, id, param)
}

func replyBlockHolder(column string) (kind, id string) {
	return `split_part(` + column + `, '/', 1)`, store.CastableUUID(`split_part(split_part(` + column + `, '/', 2), '#', 1)`)
}
