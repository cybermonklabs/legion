// Package delivery holds a snapshot reader that no longer runs one of the statements
// snapshotReaders lets it run.
package delivery

// HeadAnswers is one request's answers: an answer shape.
type HeadAnswers struct{ heads map[string]string }

// BranchCarry is another answer shape.
type BranchCarry struct{}

// CommitPulls is one read-through's answer.
type CommitPulls struct{}

const (
	headsAttributedQuery = "select head from pull_request_heads where issue = $1"
	mergeOfIssueQuery    = "select merged from pull_request_heads where issue = $1"
)

// Attributor runs the attributed reads.
type Attributor struct{}

// HeadsAttributedTo runs the attributed read.
func (a *Attributor) HeadsAttributedTo(answers HeadAnswers) string {
	return headsAttributedQuery + answers.heads["head"]
}

// MergeOfIssue runs the read of the issue's merges.
func (a *Attributor) MergeOfIssue(answers HeadAnswers) string {
	return mergeOfIssueQuery + answers.heads["merged"]
}

// ReadCloseFacts runs the attributed read inside one statement of its own, and no longer the
// issue's merges.
func ReadCloseFacts() string { // want `^headsreads: ReadCloseFacts does not run mergeOfIssueQuery, which snapshotReaders lets it run inside a statement of its own: drop the entry$`
	return "with heads as (" + headsAttributedQuery + ") select 1"
}
