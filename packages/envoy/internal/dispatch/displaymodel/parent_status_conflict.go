package displaymodel

// ParentStatusConflictBody is the 409 PARENT_STATUS_CONFLICT body: the issues whose status refuses the
// change.
type ParentStatusConflictBody struct {
	Code   string                      `json:"code"`
	Error  string                      `json:"error"`
	Issues []ParentStatusConflictIssue `json:"issues"`
}

// ParentStatusConflictIssue is one of those issues, with what the refusal's text and its reader's sight
// are made from beside it.
type ParentStatusConflictIssue struct {
	Key      string `json:"key"`
	Title    string `json:"title"`
	Status   string `json:"status" closedset:"issue_status"`
	Relation string `json:"relation"`
	Of       string `json:"-" dispatch:"private"`
	Reason   string `json:"-" dispatch:"private"`
	Project  string `json:"-" dispatch:"private"`
	Private  bool   `json:"-" dispatch:"private"`
}
