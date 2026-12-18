package docs // want `^indexwriters: indexwriters\.IndexPasses names docs/approval_carry\.go#answerApprovalAsk, which writes no projected table and no store table: remove it$` `^indexwriters: indexwriters\.IndexPasses names docs/ask_blocks\.go#claimCopies, which writes no projected table and no store table: remove it$` `^indexwriters: indexwriters\.IndexPasses names docs/new_document\.go#QueueNewArtifact, which writes`

import "github.com/sjawhar/envoy/internal/dispatch/graphstore"

// createAskBlock is a listed pass that writes through the store's writer.
func createAskBlock() {
	graphstore.Write() // allowed: a listed pass
}

// planRemovalRetractions is a listed pass that writes through the store's writer.
func planRemovalRetractions() {
	graphstore.QueueCaused() // allowed: a listed pass
}
