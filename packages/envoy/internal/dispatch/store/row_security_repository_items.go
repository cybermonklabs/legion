package store

import (
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
)

var pullRequestClaimRoots = []string{"pull_request_heads", "delivery_pull_requests"}

var claimingIssues = rowOf("issues", `p.key = any(coalesce(t.item_claim_issue_keys, '{}'::text[]))`)

var itemClaimTables = []string{"pull_request_item_heads", "pull_request_items"}

// ItemRepositorySQL is the name under which pull_request_items and pull_request_item_heads hold repository, the SQL of a
// stored spelling of it: in lower case, with one trailing .git off.
func ItemRepositorySQL(repository string) string {
	return `regexp_replace(lower(` + repository + `), '\.git$', '')`
}

func itemSpellings(items ...string) string {
	spellings := make([]string, 0, 2*len(items))
	for _, item := range items {
		spellings = append(spellings, "case when right("+item+", 4) <> '.git' then "+item+" end", item+" || '.git'")
	}
	return "array[" + strings.Join(spellings, ", ") + "]"
}

var itemHeadsOf = RowSecurityParent{Table: "pull_request_item_heads", Second: true, Late: true, Value: "t.head_sha",
	On: "p.head_sha = t.head_sha and (p.repo = " + ItemRepositorySQL("t.repo") + " or p.read_via <> '' and p.read_via = " + ItemRepositorySQL("t.repo") + ")"}

func init() {
	leaveToIssueListStage(RowSecurityClasses)
	configureRepositoryItems(RowSecurityClasses)
	configureRepositoryRows(RowSecurityClasses)
	repositoryRowRegistry = cloneRowSecurityClasses(RowSecurityClasses)
	configureRepositoryEvents(RowSecurityClasses)
	repositoryEventRegistry = cloneRowSecurityClasses(RowSecurityClasses)
	configureMainTables(RowSecurityClasses)
}

func configureRepositoryItems(classes RowSecurityList) {
	for name, table := range classes {
		if !table.TargetOnly {
			continue
		}
		table.Targets = slices.Clone(table.Targets)
		for index, edge := range table.Targets {
			table.Targets[index] = itemOf(edge)
		}
		classes[name] = table
	}
	for name, targets := range map[string]from{
		"pull_request_items":      nil,
		"pull_request_item_heads": {secondProjectOf(rowOf("pull_request_items", "p.repo = t.repo and p.number = t.number"))},
	} {
		table := classes[name]
		table.Source, table.TargetOnly, table.Unkeyed, table.EachTarget = true, true, true, true
		table.Activated, table.LeavesUnfilled = true, true
		table.Surface = "relationships"
		table.giveTargets(name, targets)
		classes[name] = table
	}
	for _, name := range append(slices.Clone(pullRequestClaimRoots), "pull_request_items") {
		table := classes[name]
		table.Targets = append(table.Targets, claimingIssues)
		table.EveryProjectWhen = "t.item_claims_unread is not false"
		classes[name] = table
	}
}

func itemOf(edge RowSecurityParent) RowSecurityParent {
	if edge == headPullRequestsOf {
		edge = itemHeadsOf
		edge.Lookup = "lower(t.repo) = any(" + itemSpellings("p.repo", "p.read_via") + ")"
		return edge
	}
	if !slices.Contains(pullRequestClaimRoots, edge.Table) {
		return edge
	}
	edge.On = strings.Replace(edge.On, "lower(p.repo) = lower(t.repo)", "p.repo = "+ItemRepositorySQL("t.repo"), 1)
	edge.Table, edge.Lookup, edge.Late = "pull_request_items", "lower(t.repo) = any("+itemSpellings("p.repo")+")", true
	return edge
}

var itemClaimColumns = tableStage{
	Step: "item_claim_columns", First: "20261229080120", Other: "20261229080121", Wait: "3s",
	About:      "A row of %s stores which items claim its pull request, and whether claims or words of it are still to be read.",
	AboutOther: "A row of this table stores which items claim its pull request, and whether claims or words of it are still to be read.",
}

const (
	repositoryItemClaims         = "20261229080704_pull_request_item_claims"
	repositoryItemTriggers       = "20261229080705_pull_request_item_claim_triggers"
	repositoryItemTriggersHeader = "-- A change of a pull request, of its links or of its item settles which items claim it.\nset local lock_timeout = '500ms';\n"
)

func itemTableKeysSQL() (up, down string) {
	for _, name := range itemClaimTables {
		var adds, drops []string
		for _, column := range rowSecurityStoredColumns(repositoryRowRegistry, name) {
			quoted := pgx.Identifier{column.Name}.Sanitize()
			adds = append(adds, "add column "+quoted+" "+column.Type)
			drops = append(drops, "drop column "+quoted)
		}
		relation := pgx.Identifier{"public", name}.Sanitize()
		up += fmt.Sprintf("alter table %s %s;\n", relation, strings.Join(adds, ", "))
		down += fmt.Sprintf("alter table %s %s;\n", relation, strings.Join(drops, ", "))
	}
	return up, down
}

// RowSecurityRepositoryItemMigrations renders the stage of the item claims. The caller gives the SQL of the claims with
// its reverse, and that of the columns that each table takes for them.
func RowSecurityRepositoryItemMigrations(columns, columnsDown map[string]string, claims, claimsDown string) ([]RowSecurityMigration, error) {
	added, err := RowSecurityClasses.reversedTableMigrations(itemClaimColumns, columns, columnsDown)
	if err != nil {
		return nil, err
	}
	keys, keysDown := itemTableKeysSQL()
	return append(added, stampMigrations(repositoryItemClaims, repositoryItemTriggers, repositoryItemTriggersHeader, claims+keys, keysDown+claimsDown)...), nil
}

// itemClaimFills settle the pull requests that were stored before the tables of the items. Each takes the locks of
// every value that its pull requests name before it settles the first of them, as any other writer of several does.
func itemClaimFills() []keyFill {
	fills := make([]keyFill, len(pullRequestClaimRoots))
	for index, root := range pullRequestClaimRoots {
		fills[index] = keyFill{table: root, progress: root + "_item_claims", settles: true, statement: `
	with items as materialized (
		select min(t.repo) as repo, t.number from public.` + root + ` t
		where t.ctid >= $1::tid and t.ctid < $2::tid and t.repo <> '' and t.number > 0
			and (t.item_claim_issue_keys is null or t.item_claims_unread is null or t.item_own_claimed is null or t.item_words_unread is null)
		group by ` + ItemRepositorySQL("t.repo") + `, t.number
		order by ` + ItemRepositorySQL("t.repo") + `, t.number
	), named as materialized (
		select public.lock_unfound_item_sources(array_agg(items.repo), array_agg(items.number::bigint)) from items
	), settled as materialized (
		select public.fill_pull_request_item_claims(items.repo, items.number) from named cross join items
	)
	select count(*), 0, 0 from settled
`}
	}
	return fills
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
