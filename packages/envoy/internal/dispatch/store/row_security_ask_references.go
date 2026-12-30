package store

import "fmt"

// askReferencesSurface owns ask_question_refs, the reference that an ask's question names apart from its text. The
// table came after the content stages, so its stamp, and the propagation of asks that reaches it, are a migration of
// their own (20261230082337_ask_question_refs) and stay out of the files of those stages.
const askReferencesSurface = "ask_references"

// RowSecurityAskQuestionRefsSQL renders the stamp of ask_question_refs and asks_row_security_propagate with the table
// among the rows that an ask passes its keys to. The trigger of that function on asks stands as
// 20261229080211_content_row_security made it, so only the function is replaced.
func RowSecurityAskQuestionRefsSQL() (string, error) {
	classes := contentSQLRegistry()
	for _, name := range contentStampedLater {
		table := classes[name]
		table.stampedLater = true
		classes[name] = table
	}
	classes["ask_question_refs"] = RowSecurityClasses["ask_question_refs"]
	stamp, err := classes.stampSQL("ask_question_refs")
	if err != nil {
		return "", fmt.Errorf("ask question references: %w", err)
	}
	propagate, err := classes.propagateSQL("asks", activePropagationTables(classes))
	if err != nil {
		return "", fmt.Errorf("ask question references: %w", err)
	}
	return triggersAtOnce(stamp + installedTrigger.ReplaceAllString(propagate, "")), nil
}
