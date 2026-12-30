package asof

import "slices"

func AskFollowerTypes() []string { return slices.Clone(askFollowerTypes) }

func ArtifactDeletedTypes() []string { return slices.Clone(artifactDeletedTypes) }

func IssueStateTypes() []string { return slices.Clone(issueStateTypes) }

func IssueClaimTypes() []string { return slices.Clone(issueClaimTypes) }

// CommentStateTypes are the event types the comments shadow reads a comment from, in the order
// of the predicate of events_comment_state.
func CommentStateTypes() []string { return slices.Clone(commentStateTypes) }

// MessageStateTypes are the event types the messages shadow reads a message from, in the order of
// the predicate of events_message_state.
func MessageStateTypes() []string { return slices.Clone(messageStateTypes) }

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
	return shadowList(cut, &named)
}
