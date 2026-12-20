package docs

// restoresApprovedText stays.
func restoresApprovedText(markdown string) bool { return markdown != "" } // allowed: a kept function

// setAskServerAttributes is a deleted writer declared again.
func setAskServerAttributes(markdown string) string { return markdown } // want `^deletedwriters: docs declares setAskServerAttributes, a writer of a second copy`
