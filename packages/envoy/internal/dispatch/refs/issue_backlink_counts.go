package refs

import "github.com/sjawhar/envoy/internal/dispatch/store"

// issueCommentBlockArm leaves the links of a post of no issue and no document out after the join
// and its visibility test, over the rows they keep, behind an `offset 0` that keeps the planner
// from pulling that test into the join: the join's plan, and the order in which it reads the links
// and tests their visibility, is the one it has without the test.
func issueCommentBlockArm(target backlinkTarget, exclude string) string {
	return `select r.to_id from (
		with links as materialized (
			select r.to_id, r.comment_id, r.block_id, r.from_node from comment_block_refs r
			where r.to_kind = 'issue' and r.to_id` + target.addressed() + exclude + `
		), current_blocks as materialized (
			select b.comment_id, b.block_id from comment_blocks b
			where b.position is not null and b.comment_id = any(array(select comment_id from links))
			and b.block_id = any(array(select distinct block_id from links))
			and ((b.comment_id, b.block_id) in (select comment_id, block_id from links)) is true
		), direct_posts as materialized (` + directPostsAmong(`select distinct comment_id from links`) + `
		)
		select r.to_id from (
			select r.to_id, r.comment_id from links r join current_blocks b
				on b.comment_id = r.comment_id and b.block_id = r.block_id
			where ` + issueCommentBlockVisibility() + `
			offset 0
		) r
		where r.comment_id <> all(array(select direct.id from direct_posts direct))
	) r`
}

func issueCommentBlockVisibility() string {
	return `r.from_node not in (select hidden.id from graph_nodes hidden
		where hidden.kind = 'comment_block' and ` + MayBeRefusedRow("comment_block", "hidden") + `
		and not (` + VisibleKindRow("comment_block", "hidden", backlinkSeen) + `)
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
	notDirect := `not (r.from_kind = '` + string(ItemComment) + `' and r.from_id in (select direct.id::text from direct_posts direct))`
	rows := `with candidates as materialized (
		select r.to_id, r.from_kind, r.from_id, r.kind from refs r
		where r.to_kind = 'issue' and r.to_id` + addressed + ` and r.from_kind = any($2) and ` + releaseOneEdge("r") + exclude + `
	), held as materialized (` + held + `
	), direct_posts as materialized (` +
		directPostsAmong(`select `+store.CanonicalUUID(`r.from_id`)+` from candidates r where r.from_kind = '`+string(ItemComment)+`'`) + `
	)
	select r.to_id, r.from_kind, r.from_id from candidates r where r.kind <> 'mentions' and ` + notDirect + `
	union all
	select r.to_id, r.from_kind, r.from_id from candidates r
	where r.kind = 'mentions' and ` + notDirect + ` and not exists (
		select 1 from held h where h.from_kind = r.from_kind and h.from_id = r.from_id and h.to_id = r.to_id
	)
	offset 0`
	return `select r.to_id from (` + rows + `) r where ` +
		VisibleEnd(refsSources, `r.from_kind`, `r.from_id`, false, backlinkSeen)
}
