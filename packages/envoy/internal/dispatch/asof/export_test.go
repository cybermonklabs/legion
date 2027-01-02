package asof

import (
	"maps"
	"slices"
)

func BindForRequest(sql string, cut Cut) (string, error) { return bind(sql, cut, true) }

func RequestRules() map[string]string { return maps.Clone(requestRules) }

// TablesUntilTheirPolicy are the tables that a request reads past any rule at a past time until a policy holds them.
func TablesUntilTheirPolicy() (tables []string) {
	for table, why := range readWithoutARule {
		if why == untilItsPolicy {
			tables = append(tables, table)
		}
	}
	return tables
}

func IsListedFunction(name string) bool { return schemaFunctions[name] }

// ShadowDefinitions are the definitions of the shadows at cut, those of the workflow's own records included, by their table.
func ShadowDefinitions(cut Cut) map[string][]string {
	definitions := map[string][]string{}
	for _, row := range slices.Concat(shadows[:], workflowRecordShadows[:]) {
		definitions[row.Table] = append(definitions[row.Table], row.Definition(cut.Literal()))
	}
	return definitions
}

func AskFollowerTypes() []string { return slices.Clone(askFollowerTypes) }

func ArtifactDeletedTypes() []string { return slices.Clone(artifactDeletedTypes) }

// CommentReceiptTypes are the event types the comment_deliveries shadow reads an attempt's
// receipts from, in the order of the predicate of events_comment_receipts.
func CommentReceiptTypes() []string { return slices.Clone(commentReceiptTypes) }

func ProjectSettingTypes() []string { return slices.Concat(projectTypes, defaultAssigneeTypes) }

// ShadowedTables are the names of the shadowed tables, in the order Shadows writes them.
func ShadowedTables() []string {
	tables := make([]string, len(shadows))
	for index := range shadows {
		tables[index] = shadows[index].Table
	}
	return tables
}

func Shadows(cut Cut, tables ...string) string {
	var named [len(shadows)]bool
	for _, table := range tables {
		if index := shadowNamed(table, true); index >= 0 {
			named[index] = true
		}
	}
	return shadowList(cut, &named, false)
}
