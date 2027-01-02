package store

import "github.com/sjawhar/envoy/internal/dispatch/platform/ownerrule"

// OwnerReadsNewIssueSettings reads only the deployment's stored label and session for new issues, so that settings that
// row security withholds do not silently give way to the environment's. The route withholds a session its caller may
// not see.
const OwnerReadsNewIssueSettings ownerrule.Rule = "read the deployment's new-issue defaults"

// OwnerWritesNewIssueSettings replaces or deletes only the deployment's label and session for new issues, after the
// route's scope and actor checks. A replacement keeps a session that its caller may not see, and the caller is not told.
const OwnerWritesNewIssueSettings ownerrule.Rule = "write the deployment's new-issue defaults"

// OwnerJudgesCheckMap answers whether the stored map of a repository's checks stands at one commit, for a save of an
// architecture source that may then keep what it imported from that commit. It answers yes or no.
const OwnerJudgesCheckMap ownerrule.Rule = "judge whether a repository's check map stands at a commit"

// OwnerImportsArchitecture is the import of a project's architecture sources for a caller who may write to that project. The
// importer runs for the server too, on the tables' owner's pool, and answers the rows of the project's own sources.
const OwnerImportsArchitecture ownerrule.Rule = "import a project's architecture sources"
