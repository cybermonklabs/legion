package api

import (
	"fmt"
)

func blockIndexOwedDescription(what, naming string) string {
	return fmt.Sprintf("%s of a document whose block index is owed - its newest version is not indexed - is 409 BLOCK_INDEX_OWED with Retry-After: %d, naming %s",
		what, blockIndexOwedRetryAfter, naming)
}

const blockIndexOwedResolved = "the document and that version, but for a decision or a reading whose node the store holds, not gone, and the caller may see, which answers that node: a write of more than 2,000 blocks states one for each decision and reading its version holds. A block the caller may not see, of a document the caller may see, is that 409, as a block the document does not hold is, and once the document is indexed both answer as a block nobody holds"

func referenceBlockIndexOwedDescription() string {
	return blockIndexOwedDescription("An unpinned reference to a block", blockIndexOwedResolved) +
		". A decision or a reading the owed version does not hold is that 409 as well, though its node stands: a write that runs no typed-node pass, an older build's among them, leaves the nodes an earlier version stated. A decision or a reading that answers carries its text as the owed version holds it and the last change the index records for it when it indexes that version, but for one whose text only another renderer version's respelling moved, whose last change answers the owed version while the index is owed. " +
		"Such a decision or reading that a moved_to reaches answers the same."
}
