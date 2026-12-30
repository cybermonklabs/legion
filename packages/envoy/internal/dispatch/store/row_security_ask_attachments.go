package store

import "fmt"

// askAttachmentsSurface owns ask_attachments, the reference and pictures that an ask attaches apart from the words of
// its question. The table came after the content stages, so its stamp, and the propagation of asks that reaches it, are
// a migration of their own (20261230082337_ask_attachments) and stay out of the files of those stages.
const askAttachmentsSurface = "ask_attachments"

// RowSecurityAskAttachmentsSQL renders the stamp of ask_attachments and asks_row_security_propagate with the table
// among the rows that an ask passes its keys to. The trigger of that function on asks stands as
// 20261229080211_content_row_security made it, so only the function is replaced.
func RowSecurityAskAttachmentsSQL() (string, error) {
	classes := contentSQLRegistry()
	for _, name := range contentStampedLater {
		table := classes[name]
		table.stampedLater = true
		classes[name] = table
	}
	classes = withAskAttachments(classes)
	stamp, err := classes.stampSQL("ask_attachments")
	if err != nil {
		return "", fmt.Errorf("ask attachments: %w", err)
	}
	propagate, err := classes.propagateSQL("asks", activePropagationTables(classes))
	if err != nil {
		return "", fmt.Errorf("ask attachments: %w", err)
	}
	return triggersAtOnce(stamp + installedTrigger.ReplaceAllString(propagate, "")), nil
}

// withAskAttachments is classes, a registry of the content stages, with ask_attachments keyed as
// 20261230082337_ask_attachments installs it, so that asks pass their keys to it.
func withAskAttachments(classes RowSecurityList) RowSecurityList {
	classes["ask_attachments"] = RowSecurityClasses["ask_attachments"]
	return classes
}
