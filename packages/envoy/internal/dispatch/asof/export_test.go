package asof

import "slices"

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
	return shadowList(cut.Literal(), &named)
}
