package refs

import "github.com/sjawhar/envoy/internal/dispatch/store"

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

func sourceVisibility(kind, address string) string {
	read := func(table, match string) string {
		return `exists (select 1 from ` + table + ` source_row where ` + match + ` and ` + rowSecurity(table, "source_row") + ` offset 0)`
	}
	return `(current_user <> 'dispatch_app' or case ` + kind + `
		when 'issue' then ` + read("issues", `source_row.key = `+address) + `
		when 'artifact' then ` + read("artifacts", `source_row.ref_key = `+address) + `
		when 'ask' then ` + read("asks", `source_row.id = `+store.CanonicalUUID(address)) + `
		when 'comment' then ` + read("comments", `source_row.id = `+store.CanonicalUUID(address)) + `
		when 'message' then ` + read("messages", `source_row.id = `+store.CanonicalUUID(address)) + `
		when 'component' then ` + read("components", `source_row.project_key || '/' || source_row.id = `+address) + `
		when 'result' then ` + read("check_results", `source_row.id = `+store.CanonicalUUID(address)) + `
		when 'project' then ` + read("projects", `source_row.key = `+address) + `
		when 'handoff' then ` + read("handoffs", `source_row.id = `+store.CanonicalUUID(address)) + `
		when 'block' then case when ` + address + ` like 'lens/%' then true else ` +
		`exists (select 1 from artifacts source_parent
				where source_parent.ref_key = split_part(` + address + `, '#', 1)
					and ` + rowSecurity("artifacts", "source_parent") + ` offset 0) end
		when 'ask_block' then exists (
			select 1 from ask_blocks source_row join asks source_parent on source_parent.id = source_row.ask_id
			where source_row.node_id = ` + address + ` and ` + rowSecurity("ask_blocks", "source_row") + ` and ` + rowSecurity("asks", "source_parent") + ` offset 0)
		when 'comment_block' then exists (
			select 1 from comment_blocks source_row join comments source_parent on source_parent.id = source_row.comment_id
			where source_row.node_id = ` + address + ` and ` + rowSecurity("comment_blocks", "source_row") + ` and ` + rowSecurity("comments", "source_parent") + ` offset 0)
		when 'message_block' then exists (
			select 1 from message_blocks source_row join messages source_parent on source_parent.id = source_row.message_id
			where source_row.node_id = ` + address + ` and ` + rowSecurity("message_blocks", "source_row") + ` and ` + rowSecurity("messages", "source_parent") + ` offset 0)
		else true end)`
}

func projectionKind(kind string) string {
	return `(` + kind + ` in ('issue', 'artifact', 'ask', 'comment', 'message', 'component', 'result',
		'ask_block', 'comment_block', 'message_block', 'project', 'handoff') or (` + kind + ` = 'block'))`
}
