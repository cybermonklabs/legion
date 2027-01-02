package commentcmd

import (
	"slices"

	"github.com/sjawhar/envoy/internal/dispatchcli"
)

func addCommentAccept(r dispatchcli.Registrar) {
	addStateLeaf(r, stateLeaf{
		verb: "accept", tool: "dispatch_accept_suggestion", short: "Accept a suggestion into its document.",
		description: "Accept a suggestion: its replacement goes into the document as a new version, and its thread is resolved. For an address, the command looks the start of the id up on its owner and reads the comment once first.",
		output:      "The suggestion and its document, whether the live document may have lost the accepted text, then the Recipients line.",
		example:     "dispatch comment accept 01234567-0000-4000-8000-000000000001",
		fields:      append(slices.Clone(commentFields), "lost"),
		run:         runCommentAccept,
	})
}
