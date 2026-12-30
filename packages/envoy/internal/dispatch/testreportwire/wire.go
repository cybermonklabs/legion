// Package testreportwire defines the payload a CI publisher sends to Dispatch.
package testreportwire

type TestReportInput struct {
	Repository string                `json:"repository" required:"true"`
	Commit     string                `json:"commit" required:"true"`
	Parents    []string              `json:"parents,omitempty"`
	RunID      int64                 `json:"run_id" required:"true"`
	RunAttempt int                   `json:"run_attempt" required:"true"`
	RunKind    string                `json:"run_kind" required:"true" enum:"pull_request,group,main"`
	Event      string                `json:"event" required:"true"`
	Inventory  *DeclarationInventory `json:"inventory" required:"true" nullable:"false"`
	Outcomes   []TestOutcome         `json:"outcomes" required:"true" nullable:"false"`
}

type DeclarationInventory struct {
	Tree             string            `json:"tree" required:"true"`
	FileCount        *int              `json:"file_count" required:"true" nullable:"false"`
	DeclarationCount *int              `json:"declaration_count" required:"true" nullable:"false"`
	Files            []DeclarationFile `json:"files" required:"true" nullable:"false"`
	Declarations     []TestDeclaration `json:"declarations" required:"true" nullable:"false"`
}

type DeclarationFile struct {
	Path string `json:"path" required:"true"`
	Blob string `json:"blob" required:"true"`
}

type TestDeclaration struct {
	TestID string            `json:"test_id" required:"true"`
	File   string            `json:"file" required:"true"`
	Checks []TestReportCheck `json:"checks" required:"true" nullable:"false"`
}

type TestOutcome struct {
	TestID  string `json:"test_id" required:"true"`
	Outcome string `json:"outcome" required:"true" enum:"pass,fail,not_run"`
}

type TestReportCheck struct {
	Issue    string `json:"issue" required:"true"`
	Block    string `json:"block" required:"true"`
	Revision int    `json:"revision" required:"true"`
}

// TestReportReceipt names the immutable report and any refused or stale bindings.
type TestReportReceipt struct {
	ReportID int64               `json:"report_id"`
	Refused  []TestReportRefusal `json:"refused" nullable:"false"`
	Stale    []TestReportStale   `json:"stale,omitempty"`
}

type TestReportRefusal struct {
	Issue  string `json:"issue"`
	Block  string `json:"block"`
	TestID string `json:"test_id"`
}

type TestReportStale struct {
	Issue           string `json:"issue"`
	Block           string `json:"block"`
	TestID          string `json:"test_id"`
	Revision        int    `json:"revision"`
	CurrentRevision int    `json:"current_revision"`
}
