// Package delivery declares the kinds of change the live hub classifies.
package delivery

// Change is one row of the change log.
type Change struct {
	Kind    string
	RunKind string
}

// The kinds of change.
const (
	ChangeKindPullRequest  = "pull_request"
	ChangeKindRun          = "run"
	ChangeKindSessionGroup = "session_group"
	ChangeKindSettings     = "settings"
	ChangeKindIssueFacts   = "issue_facts"
	ChangeKindIssueFilings = "issue_filings"
	ChangeKindNested       = "nested"
	ChangeKindRunKindArm   = "run_kind_arm"
	ChangeKindOtherFile    = "other_file"
	ChangeKindLiteral      = "literal"
)

// RunKindDeploy is the kind of a run, no kind of change, so no arm need name it.
const RunKindDeploy = "deploy"
