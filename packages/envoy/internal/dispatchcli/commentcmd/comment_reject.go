package commentcmd

import (
	"github.com/sjawhar/envoy/internal/dispatchcli"
)

func addCommentReject(r dispatchcli.Registrar) {
	addStateLeaf(r, stateLeaf{
		verb: "reject", tool: "dispatch_reject_suggestion", short: "Reject a suggestion.",
		description: "Reject a suggestion: it leaves the document, and its thread is resolved. For an address, the command looks the start of the id up on its owner and reads the comment once first.",
		output:      "The suggestion and its document, then the Recipients line.",
		example:     "dispatch comment reject 01234567-0000-4000-8000-000000000001",
		fields:      commentFields,
		run:         runCommentReject,
	})
}
