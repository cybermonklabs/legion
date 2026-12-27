package refs

import (
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type loaderScopeRules bool

const (
	ordinaryLoaderScopes   loaderScopeRules = false
	accessibleLoaderScopes loaderScopeRules = true
)

func loaderScopeRulesFor(viewer *model.Viewer) loaderScopeRules {
	if viewer == nil {
		return ordinaryLoaderScopes
	}
	return accessibleLoaderScopes
}

func (rules loaderScopeRules) rows(kind, start, seen string, viewer func() string, visible scopeVisibility, relations scopeRelations) string {
	if rules == accessibleLoaderScopes {
		return (loaderScopeAccess{seen: seen, viewer: viewer, visible: visible, relations: relations}).sourceRows(kind, start)
	}
	return sourceScopeRows(kind, start, visible, relations)
}

type loaderScopeList struct {
	with      string
	relations scopeRelations
}

func newLoaderScopeList(scopes nodeScopes, kind, ids, seen string, viewer func() string) loaderScopeList {
	if !scopes.include {
		return loaderScopeList{}
	}
	relations := scopeRelations{
		documents: `(select documents from loader_scope_documents)`,
		specs:     `(select specs from loader_scope_documents)`,
	}
	visible := scopeVisibility(func(kind, address string) string {
		return `not coalesce((select nodes from loader_scope_hidden) ? ('` + StoredKindOf(kind) + ` ' || ` + address + `), false)`
	})
	rules := loaderScopeRulesFor(scopes.viewer)
	var values []string
	for _, scoped := range []string{"ask", "comment", "message"} {
		rows := rules.rows(scoped, `any(array(select id from loader_scope_sources where kind = '`+scoped+`'))`, seen, viewer, visible, relations)
		values = append(values, `select '`+scoped+`' as kind, jsonb_object_agg(scope_result.source_id::text, scope_result.doc_id::text) as documents
				from (`+rows+`) scope_result`)
	}
	return loaderScopeList{relations: relations, with: `loader_scope_listed as materialized (` + loaderScopeListed(kind, ids) + `),
		loader_scope_sources as materialized (` + loaderScopeSources(kind) + `),
		loader_scope_comments as materialized (
			with recursive collected as (
				select c.id, c.issue_key, c.artifact_id, c.anchor, c.ask_id, c.reply_to
				from comments c
				where c.id = any(array(select id from loader_scope_sources where kind = 'comment'))
				union
				select c.id, c.issue_key, c.artifact_id, c.anchor, c.ask_id, c.reply_to
				from collected reached
				join comments c on c.id = reached.reply_to
				where ` + store.CastableUUID(`reached.anchor->>'artifact_id'`) + ` is null and reached.artifact_id is null
			)
			select * from collected
		),
		loader_scope_asks as materialized (
			select k.id, k.issue_key, k.artifact_id, k.anchor, k.block_artifact_id, k.kind, k.approval
			from asks k
			where k.id = any(array(
				select id from loader_scope_sources where kind = 'ask'
				union select ask_id from loader_scope_comments where ask_id is not null))
		),
		loader_scope_messages as materialized (
			select m.id, m.issue_key from messages m
			where m.id = any(array(select id from loader_scope_sources where kind = 'message'))
		),
		loader_scope_documents as materialized (
			select jsonb_object_agg(a.id::text, to_jsonb(a)) as documents,
			       jsonb_object_agg(a.issue_key, a.id::text) filter (where a.is_primary) as specs
			from artifacts a
			where a.id = any(array(
				select document.id from loader_scope_comments c
				cross join lateral (values (c.artifact_id), (` + store.CastableUUID(`c.anchor->>'artifact_id'`) + `)) document (id)
				union
				select document.id from loader_scope_asks k
				cross join lateral (values (k.artifact_id), (k.block_artifact_id), (` + store.CastableUUID(`k.anchor->>'artifact_id'`) + `),
					(case when k.kind = 'approval' then ` + store.CastableUUID(`k.approval->>'artifact_id'`) + ` end)) document (id)))
			   or (a.is_primary and a.issue_key = any(array(
				select issue_key from loader_scope_comments
				union select issue_key from loader_scope_asks
				union select issue_key from loader_scope_messages)))
		),
		loader_scope_hidden as materialized (
			select jsonb_object_agg(hidden.kind || ' ' || hidden.id, true) filter (where not hidden.seen) as nodes
			from (` + loaderScopeHidden(seen) + `) hidden
		),
		loader_scope_values as materialized (
			select jsonb_object_agg(scoped.kind, scoped.documents) as scopes
			from (` + strings.Join(values, `
			union all
			`) + `) scoped
		)`}
}

func loaderScopeListed(kind, ids string) string {
	switch kind {
	case "ask":
		return `select k.id from asks k where k.id = any(` + ids + `)`
	case "message":
		return `select m.id, m.in_reply_to from messages m where m.id = any(` + ids + `)`
	}
	return `select c.id, c.reply_to, c.ask_id, c.replies_to_block from comments c where c.id = any(` + ids + `)`
}

func loaderScopeSources(kind string) string {
	switch kind {
	case "ask":
		return `select 'ask'::text as kind, id from loader_scope_listed`
	case "message":
		return `select 'message'::text as kind, id from loader_scope_listed
			union select 'message', in_reply_to from loader_scope_listed where in_reply_to is not null`
	}
	quotedKind, quotedID := replyBlockHolder(`c.replies_to_block`)
	return `select distinct source.kind, source.id from loader_scope_listed c
			cross join lateral (values ('comment'::text, c.id), ('comment', c.reply_to), ('ask', c.ask_id), (` + quotedKind + `, ` + quotedID + `)) source (kind, id)
			where source.id is not null and source.kind in ('ask', 'comment', 'message')`
}

func loaderScopeHidden(seen string) string {
	ids := map[string]string{
		"artifact": `select document.value->>'ref_key' from loader_scope_documents held cross join lateral jsonb_each(held.documents) document`,
		"ask":      `select id::text from loader_scope_asks`,
		"comment":  `select id::text from loader_scope_comments`,
		"message":  `select id::text from loader_scope_messages`,
	}
	const alias = "scope_node"
	arms := make([]string, 0, len(scopedKinds))
	for _, kind := range scopedKinds {
		arms = append(arms, `select `+alias+`.kind, `+alias+`.id, `+VisibleKindRow(kind, alias, seen)+` as seen from graph_nodes `+alias+`
				where `+alias+`.kind = '`+StoredKindOf(kind)+`' and `+alias+`.id = any(array(`+ids[kind]+`))
				  and `+unlikeAbsentRow(kind, alias))
	}
	return strings.Join(arms, `
				union all
				`)
}

func (list loaderScopeList) withScopes(with string) string {
	switch {
	case list.with == "":
		return with
	case with == "":
		return `with ` + list.with + `
		`
	}
	return strings.TrimRight(with, " \t\n") + `,
		` + list.with + `
		`
}

func (list loaderScopeList) column(kind, id string) string {
	if list.with == "" {
		return `null::text`
	}
	return `((select scopes from loader_scope_values) -> '` + kind + `' ->> (` + id + `)::text)`
}

func (list loaderScopeList) quoted(column string) string {
	kind, id := replyBlockHolder(column)
	var arms strings.Builder
	for _, scoped := range scopedKinds {
		value := list.column(scoped, id)
		if scoped == "artifact" {
			value = `(` + id + `)::text`
		}
		arms.WriteString(` when '` + scoped + `' then ` + value)
	}
	return `case ` + kind + arms.String() + ` end`
}

func (list loaderScopeList) commentParent(alias string) string {
	if list.with == "" {
		return `null::text`
	}
	return `case
			when ` + alias + `.replies_to_block is not null then ` + list.quoted(alias+`.replies_to_block`) + `
			when ` + alias + `.reply_to is not null then ` + list.column("comment", alias+`.reply_to`) + `
			when ` + alias + `.ask_id is not null then ` + list.column("ask", alias+`.ask_id`) + `
		end`
}

func (list loaderScopeList) messageParent(alias string) string {
	if list.with == "" {
		return `null::text`
	}
	return `case when ` + alias + `.in_reply_to is not null then ` + list.column("message", alias+`.in_reply_to`) + ` end`
}
