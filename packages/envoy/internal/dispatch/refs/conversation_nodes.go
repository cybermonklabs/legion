package refs

import "github.com/sjawhar/envoy/internal/dispatch/graphstore"

// ConversationNodeKinds is every kind of the spec nodes a conversation writes (POST
// /api/v2/issues/{key}/node-operations) that the plain issue tree lists where it stands. Each is
// registered with the predicate most kinds take and no loader (unresolvedKind): a reader sees a
// node of one as the conversation read shows it, and no read of the graph resolves its address
// into a node.
var ConversationNodeKinds = []string{
	graphstore.KindCheck,
	graphstore.KindRequirement,
}

var _ = declareConversationNodeKinds()

func declareConversationNodeKinds() bool {
	for _, kind := range ConversationNodeKinds {
		declareNodeKind(kind, unresolvedKind())
	}
	return true
}
