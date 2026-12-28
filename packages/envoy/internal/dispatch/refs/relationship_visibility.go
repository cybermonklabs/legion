package refs

import (
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func rowSecurity(table, alias string) string {
	predicate, err := store.RowSecurityPredicate(store.RowSecurityClasses, table, alias, store.RowSecurityViewer{
		Projects: `(select public.dispatch_viewer_projects())`,
		Open:     `(select public.dispatch_viewer_open())`,
		Parties:  `(select public.dispatch_viewer_parties())`,
	})
	if err != nil {
		panic(err)
	}
	return `(current_user <> 'dispatch_app' or (` + predicate + `))`
}

// viewerSeesEveryProject is true of a reader from whom no project is hidden, so a missing source row hides nothing.
const viewerSeesEveryProject = `(select public.dispatch_viewer_sees_every_project())`

// noProjectHidden is true of a statement that the row policies hide no project from: that of a reader who sees every
// project, or one that runs as no request.
const noProjectHidden = `(current_user <> 'dispatch_app' or ` + viewerSeesEveryProject + `)`

// sourceVisibility admits such a reader without the source row: a mention of something that does not exist is listed.
// Where kind is one of these kinds as a literal, the condition names that kind's tables alone: whoever compares the
// tables that a statement reads with those that a trigger watches then finds no other kind's.
func sourceVisibility(kind, address string) string {
	read := func(table, column, key string) string {
		return `exists (select 1 from (select ` + key + ` as key offset 0) source_key
			join ` + table + ` source_row on source_row.` + column + ` = source_key.key
			where ` + rowSecurity(table, "source_row") + ` offset 0)`
	}
	uuidRead := func(table string) string {
		return `exists (select 1 from (
			select ` + store.CanonicalUUID("raw.address") + ` as key
			from (select (` + address + `)::text as address offset 0) raw offset 0
		) source_key
			join ` + table + ` source_row on source_row.id = source_key.key
			where ` + rowSecurity(table, "source_row") + ` offset 0)`
	}
	blockRead := func(table, parent, column string) string {
		return `exists (select 1 from (select (` + address + `)::text as key offset 0) source_key
			join ` + table + ` source_row on source_row.node_id = source_key.key
			join ` + parent + ` source_parent on source_parent.id = source_row.` + column + `
			where ` + rowSecurity(table, "source_row") + ` and ` + rowSecurity(parent, "source_parent") + ` offset 0)`
	}
	sources := []struct{ kind, readable string }{
		{"issue", read("issues", "key", `(`+address+`)::text`)},
		{"artifact", read("artifacts", "ref_key", `(`+address+`)::text`)},
		{"ask", uuidRead("asks")},
		{"comment", uuidRead("comments")},
		{"message", uuidRead("messages")},
		{"component", `exists (select 1 from (
			select split_part(raw.address, '/', 1) as project_key,
				case when strpos(raw.address, '/') > 0 then substr(raw.address, strpos(raw.address, '/') + 1) end as id
			from (select (` + address + `)::text as address offset 0) raw offset 0
		) source_key
			join components source_row on source_row.project_key = source_key.project_key and source_row.id = source_key.id
			where ` + rowSecurity("components", "source_row") + ` offset 0)`},
		{"result", uuidRead("check_results")},
		{"project", read("projects", "key", `(`+address+`)::text`)},
		{"handoff", uuidRead("handoffs")},
		{"block", `case when ` + address + ` like 'lens/%' then true else ` +
			`exists (select 1 from (select split_part((` + address + `)::text, '#', 1) as key offset 0) source_key
				join artifacts source_parent on source_parent.ref_key = source_key.key
				where ` + rowSecurity("artifacts", "source_parent") + ` offset 0) end`},
		{"ask_block", blockRead("ask_blocks", "asks", "ask_id")},
		{"comment_block", blockRead("comment_blocks", "comments", "comment_id")},
		{"message_block", blockRead("message_blocks", "messages", "message_id")},
	}
	readable := `case ` + kind
	for _, source := range sources {
		if kind == `'`+source.kind+`'` {
			return `(current_user <> 'dispatch_app' or ` + viewerSeesEveryProject + ` or ` + source.readable + `)`
		}
		readable += `
		when '` + source.kind + `' then ` + source.readable
	}
	return `(current_user <> 'dispatch_app' or ` + viewerSeesEveryProject + ` or ` + readable + `
		else true end)`
}

func projectionKind(kind string) string {
	return `(` + kind + ` in ('issue', 'artifact', 'ask', 'comment', 'message', 'component', 'result',
		'ask_block', 'comment_block', 'message_block', 'project', 'handoff') or (` + kind + ` = 'block'))`
}

func sessionSourceVisibility(address string) string {
	viewer := `(select jsonb_build_object('open', public.dispatch_viewer_open(),
		'person', public.dispatch_viewer_person(), 'sees', to_jsonb(public.dispatch_viewer_projects()),
		'private', public.dispatch_privacy_active()))`
	return `(current_user <> 'dispatch_app' or (` + access.SessionClause(address, viewer) + `
		and ((select public.dispatch_viewer_open()) or exists (
			select 1 from (select (` + address + `)::text as key offset 0) source_key
			join public.agent_sessions source_row on source_row.id = source_key.key
			where ` + rowSecurity("agent_sessions", "source_row") + ` offset 0))))`
}

func visibleSessionParent(address, param string) string {
	return `(` + sessionSourceVisibility(address) + ` and (` + VisibleKind("session", address, param) + `
		or (current_user = 'dispatch_app' and not public.dispatch_graph_node_recorded('session', ` + address + `))))`
}
