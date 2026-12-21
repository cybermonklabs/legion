package citarget

// GroupMember identifies the pull request and exact head tested in a staging commit.
type GroupMember struct {
	Number int    `json:"number"`
	Head   string `json:"head"`
}

// TargetReportInput is one bounded invocation batch. The server verifies the run identity
// independently of the body. Members, when present, are validated staging observations.
type TargetReportInput struct {
	Commit        string        `json:"commit" required:"true"`
	Unit          string        `json:"unit" required:"true"`
	Configuration string        `json:"configuration" required:"true"`
	Invocation    string        `json:"invocation" required:"true"`
	Members       []GroupMember `json:"members,omitempty"`
	Records       []Record      `json:"records"`
	Summaries     []Summary     `json:"summaries"`
}

// SelectionTargetInput supplies tested-graph membership and tags. Selection is
// derived from Reached; callers cannot provide a competing selected flag.
type SelectionTargetInput struct {
	Label string   `json:"label"`
	Tags  []string `json:"tags"`
}

// SelectionReportInput carries the selector's own reached set and its explicit
// complement, never a list inferred from jobs that happened to start, and the job that
// wrote the snapshot.
type SelectionReportInput struct {
	Commit         string                 `json:"commit" required:"true"`
	TestedTree     string                 `json:"tested_tree" required:"true"`
	Base           string                 `json:"base" required:"true"`
	ComparisonHead string                 `json:"comparison_head,omitempty"`
	Configuration  string                 `json:"configuration" required:"true"`
	Universe       []SelectionTargetInput `json:"universe" required:"true" nullable:"false"`
	Reached        []string               `json:"reached" required:"true" nullable:"false"`
	NotSelected    []string               `json:"not_selected" required:"true" nullable:"false"`
	Producer       *SelectionProducer     `json:"producer,omitempty" required:"true"`
	Members        []GroupMember          `json:"members,omitempty"`
}

// SelectionProducer is the job that wrote a selection snapshot, in that job's own words: its job
// id, its own check run, and the run and the attempt it ran in. ci.yaml's targets job writes it.
// The selection-report job sends the snapshot and can attach the staging member list.
// Dispatch asks GitHub for CheckRunID's job, run and attempt. The other fields let people
// identify the producer when they read the artifact.
type SelectionProducer struct {
	Job        string `json:"job"`
	CheckRunID int64  `json:"check_run_id" required:"true"`
	RunID      int64  `json:"run_id"`
	RunAttempt int64  `json:"run_attempt"`
}
