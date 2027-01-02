package commentcmd

import (
	"github.com/sjawhar/envoy/internal/dispatchcli"
)

func addCommentReopen(r dispatchcli.Registrar) {
	addStateLeaf(r, stateLeaf{
		verb: "reopen", tool: "dispatch_reopen_comment", short: "Reopen a comment's thread.",
		description: "Reopen the resolved thread of a comment on an issue or a project document. For an address, the command looks the start of the id up on its owner and reads the comment once first.",
		output:      "The comment and its owner, then the Recipients line.",
		example:     "dispatch comment reopen 01234567-0000-4000-8000-000000000001",
		fields:      commentFields,
		run:         runCommentReopen,
	})
}
