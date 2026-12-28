package store

import (
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
)

var pullRequestClaimRoots = []string{"pull_request_heads", "delivery_pull_requests"}

var claimingIssues = rowOf("issues", `p.key = any(coalesce(t.item_claim_issue_keys, '{}'::text[]))`)

// itemClaimTables are the tables that the item stage creates.
var itemClaimTables = []string{"pull_request_item_heads", "pull_request_items"}

var itemHeadsOf = RowSecurityParent{Table: "pull_request_item_heads", Second: true, Late: true, Value: "t.head_sha",
	On: `p.head_sha = t.head_sha and (p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo))`}

func init() {
	leaveToIssueListStage(RowSecurityClasses)
	configureRepositoryItems(RowSecurityClasses)
	configureRepositoryRows(RowSecurityClasses)
	joinedGains = joinedSourceGains(RowSecurityClasses)
	repositoryRowRegistry = cloneRowSecurityClasses(RowSecurityClasses)
	configureRepositoryEvents(RowSecurityClasses)
	repositoryEventRegistry = cloneRowSecurityClasses(RowSecurityClasses)
	configureMainTables(RowSecurityClasses)
}

func configureRepositoryItems(classes RowSecurityList) {
	checks := classes["merge_bot_tree_checks"]
	checks.Targets = from{headPullRequestsOf, treeCheckMembersOf, pullRequestOf("number")}
	classes["merge_bot_tree_checks"] = checks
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
		table.Surface, table.Targets = "relationships", targets
		classes[name] = table
	}
	for _, name := range append(slices.Clone(pullRequestClaimRoots), "pull_request_items") {
		table := classes[name]
		table.Targets = append(table.Targets, claimingIssues)
		// Until the claims are settled they are null, and the title of the row can name an issue of any project.
		table.EveryProjectWhen = "t.item_claims_unread is not false"
		classes[name] = table
	}
}

// itemOf turns an edge to a head or a delivery row into the edge to the item of the same pull request. The item holds the
// settled claims of both, so a row that reads it alone is stamped once by a write that changes all three.
func itemOf(edge RowSecurityParent) RowSecurityParent {
	if edge == headPullRequestsOf {
		return itemHeadsOf
	}
	if !slices.Contains(pullRequestClaimRoots, edge.Table) {
		return edge
	}
	// An item holds its repository in lower case, so that its primary key serves the read.
	edge.Table, edge.On, edge.Late = "pull_request_items", strings.Replace(edge.On, "lower(p.repo)", "p.repo", 1), true
	return edge
}

var itemClaimColumns = tableStage{
	Step: "item_claim_columns", First: "20261226234501", Other: "20261226234510", Wait: "3s",
	About:      "A row of %s stores which items claim its pull request, and whether claims or words of it are still to be read.",
	AboutOther: "A row of this table stores which items claim its pull request, and whether claims or words of it are still to be read.",
}

const (
	repositoryItemClaims         = "20261226234600_pull_request_item_claims"
	repositoryItemTriggers       = "20261226234601_pull_request_item_claim_triggers"
	repositoryItemTriggersHeader = "-- A change of a pull request, of its links or of its item settles which items claim it.\nset local lock_timeout = '500ms';\n"
)

// itemTableKeysSQL adds to the tables that the item stage creates every key that the joined stage stamps.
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

func stampedRelations(classes RowSecurityList) []string {
	var names []string
	for name, table := range classes {
		if table.installed() && len(table.CustomKeyColumns) == 0 {
			names = append(names, name)
		}
	}
	return names
}

func repositoryItemKeyFills() []keyFill {
	fills := make([]keyFill, len(pullRequestClaimRoots))
	for index, root := range pullRequestClaimRoots {
		fills[index] = keyFill{table: root, progress: root + "_item_claims", statement: `
			with items as materialized (
				select distinct regexp_replace(lower(t.repo), '\.git$', '') as repo, t.number from public.` + root + ` t
				where t.ctid >= $1::tid and t.ctid < $2::tid and (t.item_claim_issue_keys is null or t.item_claims_unread is null
						or t.item_own_claimed is null or t.item_words_unread is null)
					and t.repo <> '' and t.number > 0
			), filled as materialized (
				select public.fill_pull_request_item_claims(items.repo, items.number) from items
			)
			select count(*) from filled`}
	}
	return fills
}
