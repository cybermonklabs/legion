package store

import (
	"slices"
	"strings"
)

var claimingIssues = rowOf("issues", `p.key = any(coalesce(t.item_claim_issue_keys, '{}'::text[]))`)

// ItemRepositorySQL is the name under which pull_request_items holds repository, the SQL of a stored spelling of it: in
// lower case, with one trailing .git off.
func ItemRepositorySQL(repository string) string {
	return `regexp_replace(lower(` + repository + `), '\.git$', '')`
}

func itemNumbered(column string) RowSecurityParent {
	edge := secondProjectOf(lateRowOf("pull_request_items", "p.number = t."+column+" and p.repo = "+ItemRepositorySQL("t.repo")))
	edge.Lookup = "lower(t.repo) = any(array[case when right(p.repo, 4) <> '.git' then p.repo end, p.repo || '.git'])"
	return edge
}

func init() {
	activateGraphRowSecurity(RowSecurityClasses)
	activateRepositoryItems(RowSecurityClasses)
	configureRepositoryEvents(RowSecurityClasses)
}

func activateRepositoryItems(classes RowSecurityList) {
	items := classes["pull_request_items"]
	items.Source, items.Unkeyed, items.EachTarget, items.LeavesUnfilled, items.Surface = true, true, true, true, "relationships"
	classes["pull_request_items"] = items
	for _, name := range []string{"pull_request_heads", "pull_request_items"} {
		table := classes[name]
		table.Targets = append(slices.Clone(table.Targets), claimingIssues)
		table.EveryProjectWhen = "t.item_claims_unread is not false"
		table.SourceRuleWhen, table.WordsUnreadWhen = "not (t.item_own_claimed and not t.item_words_unread)", "t.item_words_unread"
		classes[name] = table
	}
	lending := classes["merge_window_stack_lending"]
	lending.Targets = append(slices.Clone(lending.Targets), itemNumbered("lower_pr"), itemNumbered("lender_pr"))
	lending.PullRequests = "jsonb_build_array(t.lower_pr, t.lender_pr)"
	classes["merge_window_stack_lending"] = lending
	for _, name := range []string{"merge_window_stack_lending", "pull_request_heads", "pull_request_items"} {
		table := classes[name]
		table.TargetOnly, table.SourceRule, table.Activated = true, true, true
		if table.Class != RowSecurityServer {
			table.ClosedLater = policyLater
		}
		classes[name] = table
	}
}

func itemClaimFill() keyFill {
	return keyFill{table: "pull_request_heads", progress: "pull_request_heads_item_claims", settles: true, statement: `
	with items as materialized (
		select min(t.repo) as repo, t.number from public.pull_request_heads t
		where t.ctid >= $1::tid and t.ctid < $2::tid and t.repo <> '' and t.number > 0
			and (t.item_claim_issue_keys is null or t.item_claims_unread is null or t.item_own_claimed is null or t.item_words_unread is null)
		group by ` + ItemRepositorySQL("t.repo") + `, t.number
		order by ` + ItemRepositorySQL("t.repo") + `, t.number
	), named as materialized (
		select public.lock_unfound_item_sources(array_agg(items.repo), array_agg(items.number::bigint), '{}', '{}') from items
	), settled as materialized (
		select public.fill_pull_request_item_claims(items.repo, items.number) from named cross join items
	)
	select count(*), 0, 0 from settled
`}
}

func stampedRelations(classes RowSecurityList) []string {
	var names []string
	for name, table := range classes {
		if table.installed() && len(table.CustomKeyColumns) == 0 {
			names = append(names, name)
		}
	}
	return names
}
