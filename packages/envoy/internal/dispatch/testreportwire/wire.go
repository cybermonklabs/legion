// Package testreportwire holds the JSON contract between the CI publisher and Dispatch.
package testreportwire

// TestReportInput describes one verified run attempt's test outcomes and declarations.
type TestReportInput struct {
	Repository string           `json:"repository" required:"true"`
	Commit     string           `json:"commit" required:"true"`
	RunID      int64            `json:"run_id" required:"true"`
	RunAttempt int              `json:"run_attempt" required:"true"`
	RunKind    string           `json:"run_kind" required:"true" enum:"pull_request,group,main"`
	Tests      []TestReportTest `json:"tests" required:"true" nullable:"false"`
}

type TestReportTest struct {
	TestID  string            `json:"test_id" required:"true"`
	Checks  []TestReportCheck `json:"checks" required:"true" nullable:"false"`
	Outcome string            `json:"outcome" required:"true" enum:"pass,fail,not_run"`
}

type TestReportCheck struct {
	Issue    string `json:"issue" required:"true"`
	Block    string `json:"block" required:"true"`
	Revision int    `json:"revision" required:"true"`
}

// TestReportReceipt identifies the stored attempt and its rejected or stale bindings.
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

// ManualEventFields is the event-fields.json file from an exact workflow-dispatch attempt.
// Commit is the requested commit, distinct from the workflow run's SHA.
type ManualEventFields struct {
	RunID      int64  `json:"run_id"`
	RunAttempt int64  `json:"run_attempt"`
	Name       string `json:"event"`
	Ref        string `json:"ref"`
	SHA        string `json:"sha"`
	Commit     string `json:"commit"`
	Mode       string `json:"mode"`
}
