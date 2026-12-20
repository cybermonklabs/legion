// Package delivery declares the kinds of change the live hub classifies.
package delivery

// Change is one row of the change log.
type Change struct {
	Kind string
}

// The kinds of change.
const (
	ChangeKindPullRequest  = "pull_request"
	ChangeKindIssueFilings = "issue_filings"
)
