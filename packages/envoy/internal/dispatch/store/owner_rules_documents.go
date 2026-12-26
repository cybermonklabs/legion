package store

// OwnerAllocatesArtifactAddress reads occupied slugs, including hidden files' slugs, so an
// upload creates its own file at a free address instead of disclosing or replacing a hidden file.
const OwnerAllocatesArtifactAddress OwnerRule = "allocate an artifact's unused address"

// OwnerNumbersArtifactVersion reads only the largest version number of a file the caller may
// replace. Hidden historical versions must not cause a collision or be returned to that caller.
const OwnerNumbersArtifactVersion OwnerRule = "number a file's next version across hidden history"

// OwnerReadsVersionAddress resolves a version's immutable conversation-file address without
// reading its content. No routing metadata is returned before that exact version passes row security.
const OwnerReadsVersionAddress OwnerRule = "resolve the address of a visible file version"

// OwnerCopiesDocumentKeys updates only protection metadata derived from a document version.
// Previous ownership must not hide stale current projections from the writer that replaces it.
const OwnerCopiesDocumentKeys OwnerRule = "copy a document version's protection to its current projections"

// OwnerMaintainsDocumentAnchors moves the anchors of a document's asks and comments with the text
// of a permitted write, and finds the rows whose marks a table edit would remove. An anchor that the
// writer cannot see must follow the text too. The writer is told only of rows its own read returns.
const OwnerMaintainsDocumentAnchors OwnerRule = "maintain the anchors of a document's asks and comments"

// OwnerMaintainsDocumentWork reads and changes only a permitted document write's compaction
// and settlement markers. Those server-owned rows must stay hidden from ordinary request SQL.
const OwnerMaintainsDocumentWork OwnerRule = "maintain an authorized document's owed work"

// OwnerChecksResultsRepository checks the default repository of the project already admitted
// for a results token. Its raw viewer may not read that project's metadata.
const OwnerChecksResultsRepository OwnerRule = "check an admitted results token's default repository"
