package store

import "github.com/sjawhar/envoy/internal/dispatch/platform/ownerrule"

// OwnerAllocatesArtifactAddress reads occupied slugs, including hidden files' slugs, so an
// upload creates its own file at a free address instead of disclosing or replacing a hidden file.
const OwnerAllocatesArtifactAddress ownerrule.Rule = "allocate an artifact's unused address"

// OwnerNumbersArtifactVersion reads only the largest version number of a file the caller may
// replace. Hidden historical versions must not cause a collision or be returned to that caller.
const OwnerNumbersArtifactVersion ownerrule.Rule = "number a file's next version across hidden history"

// OwnerReadsVersionAddress resolves a version's immutable conversation-file address without
// reading its content. No routing metadata is returned before that exact version passes row security.
const OwnerReadsVersionAddress ownerrule.Rule = "resolve the address of a visible file version"

// OwnerFindsOutsidersFiles finds the files that a session's conversation leaves out of its list, by their first version.
// A reader of the session may read a later version of such a file and not the first, and would then find it in the list.
// Their ids serve that condition alone and are not answered.
const OwnerFindsOutsidersFiles ownerrule.Rule = "find the files that a conversation leaves out"

// OwnerMaintainsDocumentAnchors searches a document's asks and comments by the document of their anchor, for the write
// that moves an anchor with its text or removes its table row. Row security gives a request no index for that search,
// and an anchor is always on a document of its row's own project.
const OwnerMaintainsDocumentAnchors ownerrule.Rule = "maintain the anchors of a document's asks and comments"

// OwnerMaintainsDocumentWork reads and changes only a permitted document write's compaction
// and settlement markers and the search words it owes. Those server-owned rows must stay hidden
// from ordinary request SQL.
const OwnerMaintainsDocumentWork ownerrule.Rule = "maintain an authorized document's owed work"

// OwnerChecksResultsRepository checks the default repository of the project already admitted
// for a results token. Its raw viewer may not read that project's metadata.
const OwnerChecksResultsRepository ownerrule.Rule = "check an admitted results token's default repository"

// OwnerJudgesChecks reads every result of a visible issue's checks, those that hidden issues recorded included, so
// that the state of a check is one for all. Whether a result recorded without a CI run counts depends on the step that
// recorded it, so the rule also reads the plan, the steps and the role holders of the issue that holds the result. No
// result, issue, writer or role that the caller may not see is returned.
const OwnerJudgesChecks ownerrule.Rule = "judge a check by every result recorded for it"

// OwnerRecordsResults stores what a caller writes about a result that they see, once the server has taken it. The row policies
// compare no words: they give a carried pass, and what is written about it, the projects of every pass at the commit that it was
// carried from, and refuse the row to a caller who sees its words in one of those passes (core.SeenResults) and not every pass.
const OwnerRecordsResults ownerrule.Rule = "record what a caller writes about a result that they see"
