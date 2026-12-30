package store

// OwnerAllocatesArtifactAddress reads occupied slugs, including hidden files' slugs, so an
// upload creates its own file at a free address instead of disclosing or replacing a hidden file.
const OwnerAllocatesArtifactAddress OwnerRule = "allocate an artifact's unused address"

// OwnerNumbersArtifactVersion reads only the largest version number of a file the caller may
// replace. Hidden historical versions must not cause a collision or be returned to that caller.
const OwnerNumbersArtifactVersion OwnerRule = "number a file's next version across hidden history"

// OwnerStoresWaitingFile stores a file in a conversation that the caller sees and whose session can still have a use
// that is not on record. The file holds the mark of that session, so its uploader reads it only in the answer to the
// upload until the session is judged.
const OwnerStoresWaitingFile OwnerRule = "store a file in a conversation that waits for the uses of its session"

// OwnerReadsVersionAddress resolves a version's immutable conversation-file address without
// reading its content. No routing metadata is returned before that exact version passes row security.
const OwnerReadsVersionAddress OwnerRule = "resolve the address of a visible file version"

// OwnerMaintainsDocumentAnchors searches a document's asks and comments by the document of their anchor, for the write
// that moves an anchor with its text or removes its table row. Row security gives a request no index for that search,
// and an anchor is always on a document of its row's own project.
const OwnerMaintainsDocumentAnchors OwnerRule = "maintain the anchors of a document's asks and comments"

// OwnerMaintainsDocumentWork reads and changes only a permitted document write's compaction
// and settlement markers and the search words it owes. Those server-owned rows must stay hidden
// from ordinary request SQL.
const OwnerMaintainsDocumentWork OwnerRule = "maintain an authorized document's owed work"

// OwnerChecksResultsRepository checks the default repository of the project already admitted
// for a results token. Its raw viewer may not read that project's metadata.
const OwnerChecksResultsRepository OwnerRule = "check an admitted results token's default repository"
