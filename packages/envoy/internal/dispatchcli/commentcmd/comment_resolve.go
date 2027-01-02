package commentcmd

import (
	"github.com/sjawhar/envoy/internal/dispatchcli"
)

func addCommentResolve(r dispatchcli.Registrar) {
	addStateLeaf(r, stateLeaf{
		verb: "resolve", tool: "dispatch_resolve_comment", short: "Resolve a comment's thread.",
		description: "Resolve the thread of a comment on an issue or a project document. For an address, the command looks the start of the id up on its owner and reads the comment once first.",
		output:      "The comment and its owner, then the Recipients line.",
		example:     "dispatch comment resolve 01234567-0000-4000-8000-000000000001",
		fields:      commentFields,
		run:         runCommentResolve,
	})
}
