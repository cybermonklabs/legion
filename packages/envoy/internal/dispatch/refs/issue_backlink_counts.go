package refs

// issueItemBlocksArm counts the links to an issue that the current blocks of the items of one kind hold. It reads each
// table once for all of them: thousands of blocks of one comment or message can cite an issue.
func issueItemBlocksArm(kind ItemKind, target backlinkTarget, exclude string) string {
	tables, _ := kind.tables()
	item := tables.item
	return `select r.to_id from (
		with links as materialized (
			select r.to_id, r.` + item + `, r.block_id, r.from_node from ` + tables.refs + ` r
			where r.to_kind = 'issue' and r.to_id` + target.addressed() + exclude + `
		), current_blocks as materialized (
			select b.` + item + `, b.block_id from ` + tables.blocks + ` b
			where b.position is not null and b.` + item + ` = any(array(select ` + item + ` from links))
			and b.block_id = any(array(select distinct block_id from links))
			and ((b.` + item + `, b.block_id) in (select ` + item + `, block_id from links)) is true
		)
		select r.to_id from links r join current_blocks b
			on b.` + item + ` = r.` + item + ` and b.block_id = r.block_id
		where ` + issueItemBlocksVisibility(kind) + `
	) r`
}

// issueItemBlocksVisibility is unreservedKind of each link's block, asked once for all the links.
func issueItemBlocksVisibility(kind ItemKind) string {
	blockKind := kind.BlockKind()
	return `r.from_node not in (select hidden.id from graph_nodes hidden
			where hidden.kind = '` + blockKind + `' and ` + MayBeRefusedRow(blockKind, "hidden") + `
			and not (` + unreservedKindRow(blockKind, "hidden", backlinkSeen) + `)
			and hidden.id = any(array(select from_node from links)))`
}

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
		where r.to_kind = 'issue' and r.to_id` + addressed + ` and r.from_kind = any($2)` + exclude + `
	), held as materialized (` + held + `)
	select r.to_id, r.from_kind, r.from_id from candidates r where r.kind <> 'mentions'
	union all
	select r.to_id, r.from_kind, r.from_id from candidates r
	where r.kind = 'mentions' and not exists (
		select 1 from held h where h.from_kind = r.from_kind and h.from_id = r.from_id and h.to_id = r.to_id
	)
	offset 0`
	return `select r.to_id from (` + rows + `) r where ` +
		refsSourceSeen()
}
