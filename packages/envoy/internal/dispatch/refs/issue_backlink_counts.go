package refs

// Reading the matching markers as one set avoids one index probe per legacy link.
// The comment and block bounds constrain both leading columns of the marker primary key.
// IS TRUE keeps the generic plan from turning membership into repeated scans of either link set.
func issueCommentBlockArm(target backlinkTarget, exclude string) string {
	addressed := target.addressed()
	return `select r.to_id from (
		with addressed_links as materialized (
			select r.comment_id, r.block_id, r.to_kind, r.to_id, r.kind, r.from_node from comment_block_refs r
			where r.to_kind = 'issue' and r.to_id` + addressed + exclude + `
		), link_nodes as materialized (
			select rn.comment_id, rn.block_id, rn.to_kind, rn.to_id, rn.kind from comment_block_ref_nodes rn
			where rn.to_kind = 'issue' and rn.to_id` + addressed + `
			and rn.comment_id = any(array(select comment_id from addressed_links))
			and rn.block_id = any(array(select distinct block_id from addressed_links))
			and ((rn.comment_id, rn.block_id, rn.to_kind, rn.to_id, rn.kind) in (select comment_id, block_id, to_kind, to_id, kind from addressed_links)) is true
		), links as materialized (
			select a.to_id, a.comment_id, a.block_id, a.from_node from addressed_links a
			where (a.comment_id, a.block_id, a.to_kind, a.to_id, a.kind) not in (select comment_id, block_id, to_kind, to_id, kind from link_nodes)
		), current_blocks as materialized (
			select b.comment_id, b.block_id from comment_blocks b
			where b.position is not null and b.comment_id = any(array(select comment_id from links))
			and b.block_id = any(array(select distinct block_id from links))
			and ((b.comment_id, b.block_id) in (select comment_id, block_id from links)) is true
		)
		select r.to_id from links r join current_blocks b
			on b.comment_id = r.comment_id and b.block_id = r.block_id
		where ` + issueCommentBlockVisibility() + `
	) r`
}

// issueCommentBlockVisibility takes the non-project nodes that can hide one of links.
// A missing or project-visible node is visible to every reader.
func issueCommentBlockVisibility() string {
	return `r.from_node not in (select hidden.id from graph_nodes hidden
		where hidden.kind = 'comment_block' and ` + MayBeRefusedRow("comment_block", "hidden") + `
		and not (` + VisibleKindRow("comment_block", "hidden", backlinkSeen) + `)
		and hidden.id = any(array(select from_node from links)))`
}

// The offset fence keeps visibility checks after held mentions have been removed;
// otherwise the planner can repeat those checks for rows the count discards.
func heldIssueMentionsArm(target backlinkTarget, exclude string) string {
	addressed := target.addressed()
	held := `select 'artifact'::text as from_kind, artifact_id::text as from_id, to_id
		from block_refs where to_kind = 'issue' and to_id` + addressed
	for _, item := range itemKinds {
		tables, _ := item.tables()
		held += "\nunion all\n" + `select '` + string(item) + `', ` + tables.item + `::text, to_id from ` +
			tables.refs + ` where to_kind = 'issue' and to_id` + addressed
	}
	rows := `with candidates as materialized (
		select r.to_id, r.from_kind, r.from_id, r.kind from refs r
		where r.to_kind = 'issue' and r.to_id` + addressed + ` and r.from_kind = any($2) and ` + RefNotStored("r") + exclude + `
	), held as materialized (` + held + `)
	select r.to_id, r.from_kind, r.from_id from candidates r where r.kind <> 'mentions'
	union all
	select r.to_id, r.from_kind, r.from_id from candidates r
	where r.kind = 'mentions' and not exists (
		select 1 from held h where h.from_kind = r.from_kind and h.from_id = r.from_id and h.to_id = r.to_id
	)
	offset 0`
	return `select r.to_id from (` + rows + `) r where ` +
		VisibleEnd(refsSources, `r.from_kind`, `r.from_id`, false, backlinkSeen)
}
