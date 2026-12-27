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

// The first array reads nothing of row p, so an index finds its numbers. The second keeps those of p's own repository.
var readThroughHeadsOf = secondProjectOf(rowOf("pull_request_heads", `p.read_via is not null and lower(p.read_via) = lower(t.repo) and (p.head_sha = t.head_sha
	or p.number = any(array(select former.number from public.pull_request_former_heads former where former.head_sha = t.head_sha))
		and p.number = any(array(select former.number from public.pull_request_former_heads former where lower(former.repo) = lower(p.repo) and former.head_sha = t.head_sha)))`))

var retainedHeadsOf = secondProjectOf(lateRowOf("pull_request_item_heads",
	`p.head_sha = t.head_sha and (p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo))`))

func init() {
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
		var targets from
		for _, edge := range table.Targets {
			targets = append(targets, pullRequestTargetsOf(edge)...)
		}
		table.Targets = targets
		classes[name] = table
	}
	for name, targets := range map[string]from{
		"pull_request_items":      nil,
		"pull_request_item_heads": {secondProjectOf(rowOf("pull_request_items", "p.repo = t.repo and p.number = t.number"))},
	} {
		table := classes[name]
		table.Source, table.TargetOnly, table.Unkeyed, table.EachTarget = true, true, true, true
		table.Activated = true
		table.Surface, table.Targets = "relationships", targets
		classes[name] = table
	}
	for _, name := range append(slices.Clone(pullRequestClaimRoots), "pull_request_items") {
		table := classes[name]
		table.Targets = append(table.Targets, claimingIssues)
		table.EveryProjectWhen = "t.item_claims_unread"
		classes[name] = table
	}
}

func pullRequestTargetsOf(edge RowSecurityParent) from {
	if edge == headPullRequestsOf {
		return from{edge, readThroughHeadsOf, retainedHeadsOf}
	}
	if !slices.Contains(pullRequestClaimRoots, edge.Table) {
		return from{edge}
	}
	head, delivered, retained := edge, edge, edge
	head.Table, delivered.Table, retained.Table = "pull_request_heads", "delivery_pull_requests", "pull_request_items"
	// An item holds its repository in lower case, so that its primary key serves the read. The settlement of claims can
	// leave a new item as its insert wrote it, and it always changes the keys of a new head or delivery row.
	retained.On, retained.Late = strings.Replace(edge.On, "lower(p.repo)", "p.repo", 1), true
	return from{head, delivered, retained}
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
		var drops []string
		for _, column := range rowSecurityStoredColumns(classes, name) {
			drops = append(drops, "drop column "+pgx.Identifier{column.Name}.Sanitize())
		}
		statements = append(statements, RowSecurityStatement{Object: "columns of public." + name, Up: after.Columns[name],
			Down: fmt.Sprintf("alter table %s %s;\n", pgx.Identifier{"public", name}.Sanitize(), strings.Join(drops, ", "))})
	}
	_, installed := rowSecurityObjects(before.Stamps)
	objects, rendered := rowSecurityObjects(after.Stamps)
	for _, object := range slices.Sorted(maps.Keys(installed)) {
		if _, kept := rendered[object]; !kept {
			return nil, fmt.Errorf("row security: the item stage no longer renders the %s", object)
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

// RowSecurityRepositoryItemsSQL joins RowSecurityRepositoryItemStatements into one installation and its reverse.
func RowSecurityRepositoryItemsSQL() (up, down string, err error) {
	statements, err := RowSecurityRepositoryItemStatements()
	if err != nil {
		return "", "", err
	}
	var forward, reverse strings.Builder
	for _, statement := range statements {
		forward.WriteString(statement.Up)
	}
	for index := len(statements) - 1; index >= 0; index-- {
		reverse.WriteString(statements[index].Down)
	}
	return forward.String(), reverse.String(), nil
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
