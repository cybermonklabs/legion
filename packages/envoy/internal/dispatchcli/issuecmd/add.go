// Package issuecmd holds the issue writes of the Go dispatch: issue create, issue update KEY,
// issue claim KEY and issue release KEY. Each sends only the steps of its tool's declaration, and
// prints the server's answer with the text of today's dispatch in the forms of the Go tree.
package issuecmd

import "github.com/sjawhar/envoy/internal/dispatchcli"

// Add registers the commands of this group with the frame.
func Add(r dispatchcli.Registrar) {
	issue := r.Group("issue", "Create, update and claim issues")
	addIssueCreate(r, issue)
	addIssueUpdate(r, issue)
	addIssueClaim(r, issue)
	addIssueRelease(r, issue)
	addMilestone(r)
}
