package store

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
)

var repositoryItemBaseRegistry RowSecurityList

var pullRequestClaimRoots = []string{"pull_request_heads", "delivery_pull_requests"}

var claimingIssues = rowOf("issues", `p.key = any(coalesce(t.item_claim_issue_keys, '{}'::text[]))`)

// itemClaimTables are the tables that the item stage creates.
var itemClaimTables = []string{"pull_request_item_heads", "pull_request_items"}

var itemHeadsOf = RowSecurityParent{Table: "pull_request_item_heads", Second: true, Late: true, Value: "t.head_sha",
	On: `p.head_sha = t.head_sha and (p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo))`}

func init() {
	leaveToIssueListStage(RowSecurityClasses)
	repositoryItemBaseRegistry = cloneRowSecurityClasses(RowSecurityClasses)
	configureRepositoryItems(RowSecurityClasses)
	joinedMigrationRegistry = cloneRowSecurityClasses(RowSecurityClasses)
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

// RowSecurityStatement is one generated change of a row-security stage. Down restores what Up replaced.
type RowSecurityStatement struct {
	// Object names the function, the trigger or the table's columns that the statement changes.
	Object string
	Up     string
	Down   string
}

// RowSecurityRepositoryItemStatements renders, in installation order, each change that the item claims make to the
// stamps and the propagation of the shared stages, and nothing that they leave as it was. It needs the columns and
// tables of delivery.ItemClaimSQL. Its Down statements run in reverse, before those columns and tables are dropped.
func RowSecurityRepositoryItemStatements() ([]RowSecurityStatement, error) {
	classes := cloneRowSecurityClasses(repositoryItemBaseRegistry)
	configureRepositoryItems(classes)
	before, err := rowSecuritySQL(repositoryItemBaseRegistry, stampedRelations(repositoryItemBaseRegistry))
	if err != nil {
		return nil, err
	}
	after, err := rowSecuritySQL(classes, stampedRelations(classes))
	if err != nil {
		return nil, err
	}
	var statements []RowSecurityStatement
	relations := stampedRelations(classes)
	slices.Sort(relations)
	for _, name := range relations {
		if _, ok := after.Columns[name]; !ok {
			continue
		}
		held, found := before.Columns[name]
		if held == after.Columns[name] {
			continue
		}
		if found {
			return nil, fmt.Errorf("row security: the item stage changes the stored columns of %s", name)
		}
		var adds, drops []string
		for _, column := range rowSecurityStoredColumns(repositoryRowRegistry, name) {
			quoted := pgx.Identifier{column.Name}.Sanitize()
			adds = append(adds, "add column "+quoted+" "+column.Type)
			drops = append(drops, "drop column "+quoted)
		}
		relation := pgx.Identifier{"public", name}.Sanitize()
		statements = append(statements, RowSecurityStatement{Object: "columns of public." + name,
			Up:   fmt.Sprintf("alter table %s %s;\n", relation, strings.Join(adds, ", ")),
			Down: fmt.Sprintf("alter table %s %s;\n", relation, strings.Join(drops, ", "))})
	}
	_, installed := rowSecurityObjects(before.Stamps)
	objects, rendered := rowSecurityObjects(after.Stamps)
	// A trigger sorts after its function, so in this order it goes first.
	for _, object := range slices.Backward(slices.Sorted(maps.Keys(installed))) {
		if _, kept := rendered[object]; !kept {
			statements = append(statements, RowSecurityStatement{Object: object, Up: "drop " + object + ";\n", Down: installed[object]})
		}
	}
	for _, object := range objects {
		held, found := installed[object]
		if held == rendered[object] {
			continue
		}
		if !found {
			held = "drop " + object + ";\n"
		}
		statements = append(statements, RowSecurityStatement{Object: object, Up: rendered[object], Down: held})
	}
	return statements, nil
}

var (
	itemClaimColumns = tableStage{
		Step: "item_claim_columns", First: "20261226234501", Other: "20261226234510", Wait: "3s",
		About:      "A row of %s stores which items claim its pull request, and whether claims or words of it are still to be read.",
		AboutOther: "A row of this table stores which items claim its pull request, and whether claims or words of it are still to be read.",
	}
	itemClaimRelease = tableStage{
		Step: "item_claim_release", First: "20261226234602", Other: "20261226234610", Wait: "3s",
		About:      "The rows about a pull request take their targets from its item, so a change of %s no longer reaches them.",
		AboutOther: "The rows about a pull request take their targets from its item, so a change of this table no longer reaches them.",
	}
)

const (
	repositoryItemClaims         = "20261226234600_pull_request_item_claims"
	repositoryItemTriggers       = "20261226234601_pull_request_item_claim_triggers"
	repositoryItemTriggersHeader = "-- A change of a pull request, of its links or of its item settles which items claim it.\nset local lock_timeout = '500ms';\n"
)

// RowSecurityRepositoryItemMigrations renders the stage of the item claims. The caller gives the SQL of the claims with
// its reverse, and that of the columns that each table takes for them.
func RowSecurityRepositoryItemMigrations(columns, columnsDown map[string]string, claims, claimsDown string) ([]RowSecurityMigration, error) {
	statements, err := RowSecurityRepositoryItemStatements()
	if err != nil {
		return nil, err
	}
	var up, down strings.Builder
	releases, holds := map[string]string{}, map[string]string{}
	for _, statement := range statements {
		if table := releasedTable(statement); table != "" {
			releases[table] += statement.Up
			holds[table] = statement.Down + holds[table]
			continue
		}
		up.WriteString(statement.Up)
	}
	for _, statement := range slices.Backward(statements) {
		if releasedTable(statement) == "" {
			down.WriteString(statement.Down)
		}
	}
	added, err := RowSecurityClasses.reversedTableMigrations(itemClaimColumns, columns, columnsDown)
	if err != nil {
		return nil, err
	}
	released, err := RowSecurityClasses.reversedTableMigrations(itemClaimRelease, releases, holds)
	if err != nil {
		return nil, err
	}
	stage := stampMigrations(repositoryItemClaims, repositoryItemTriggers, repositoryItemTriggersHeader, claims+up.String(), down.String()+claimsDown)
	return slices.Concat(added, stage, released), nil
}

// releasedTable is the table whose propagation statement removes, which stops the reads of that table.
func releasedTable(statement RowSecurityStatement) string {
	if !strings.HasPrefix(statement.Up, "drop ") {
		return ""
	}
	if _, table, found := strings.Cut(statement.Object, " on public."); found {
		return table
	}
	return strings.TrimSuffix(strings.TrimPrefix(statement.Object, "function public."), "_row_security_propagate()")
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

func rowSecurityObjects(stamps string) (objects []string, rendered map[string]string) {
	const define = "create or replace "
	rendered = map[string]string{}
	for _, statement := range strings.Split(stamps, define)[1:] {
		object, _, _ := strings.Cut(statement, " returns ")
		if strings.HasPrefix(statement, "trigger ") {
			_, table, _ := strings.Cut(statement, " on public.")
			object = "trigger " + strings.Fields(statement)[1] + " on public." + strings.Fields(table)[0]
		}
		objects = append(objects, object)
		rendered[object] = define + statement
	}
	return objects, rendered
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
