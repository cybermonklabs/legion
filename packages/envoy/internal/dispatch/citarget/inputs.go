package citarget

// TargetReportInput is one bounded invocation batch. Identity is deliberately
// absent: the server obtains it from the reporting credential and check run.
type TargetReportInput struct {
	Commit        string    `json:"commit" required:"true"`
	Unit          string    `json:"unit" required:"true"`
	Configuration string    `json:"configuration" required:"true"`
	Invocation    string    `json:"invocation" required:"true"`
	Records       []Record  `json:"records"`
	Summaries     []Summary `json:"summaries"`
}

// SelectionTargetInput supplies tested-graph membership and tags. Selection is
// derived from Reached; callers cannot provide a competing selected flag.
type SelectionTargetInput struct {
	Label string   `json:"label"`
	Tags  []string `json:"tags"`
}

// SelectionReportInput carries the selector's own reached set and its explicit
// complement, never a list inferred from jobs that happened to start.
type SelectionReportInput struct {
	Commit         string                 `json:"commit" required:"true"`
	TestedTree     string                 `json:"tested_tree" required:"true"`
	Base           string                 `json:"base" required:"true"`
	ComparisonHead string                 `json:"comparison_head,omitempty"`
	Configuration  string                 `json:"configuration" required:"true"`
	Universe       []SelectionTargetInput `json:"universe" required:"true" nullable:"false"`
	Reached        []string               `json:"reached" required:"true" nullable:"false"`
	NotSelected    []string               `json:"not_selected" required:"true" nullable:"false"`
}
