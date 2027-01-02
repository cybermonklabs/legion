// Package reviewcmd holds the leaves of the Go dispatch that check a document's form, record an
// approval or a review, ask a person for an approval, record a handoff, and write the statements
// and checks of an issue's spec: artifact check, artifact approve, artifact review,
// approval-request create, handoff record, statement create|update|delete and
// check create|update|delete.
package reviewcmd

import (
	"github.com/sjawhar/envoy/internal/dispatchcli"
)

// Add registers the group's leaves on the program that r builds.
func Add(r dispatchcli.Registrar) {
	artifact := r.Group("artifact", "Read, write and approve Dispatch documents.")
	addArtifactCheck(r, artifact)
	addArtifactApprove(r, artifact)
	addArtifactReview(r, artifact)
	addApprovalRequestCreate(r)
	addHandoffRecord(r)
	addStatementCreate(r)
	addStatementUpdate(r)
	addStatementDelete(r)
	addCheckCreate(r)
	addCheckUpdate(r)
	addCheckDelete(r)
}
