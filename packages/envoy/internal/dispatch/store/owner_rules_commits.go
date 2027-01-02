package store

import "github.com/sjawhar/envoy/internal/dispatch/platform/ownerrule"

// OwnerReadsCommitRecords reads what Dispatch keeps about the commits of repositories: their checks, the map that names
// those checks, the branches and the merges that hold them, and their deploys. Such a row names no project, so no request
// may read the tables. The caller has read the issue or the repository that it asks for. A judgement over these rows counts
// each of them, those of pull requests that the caller may not see included, so that it is one for all. The same rule asks
// which pull requests and commits an answer then leaves out.
const OwnerReadsCommitRecords ownerrule.Rule = "judge by the checks, branches and deploys of commits"

// OwnerKeepsCommitAnswers keeps what GitHub answered about a commit while a request asked: which branch and which merge hold
// it, and until when its pull requests are known. The request is told none of the rows.
const OwnerKeepsCommitAnswers ownerrule.Rule = "keep what GitHub answered about a commit"

// OwnerKeepsCheckMaps reads and replaces the map that names a repository's checks, for a caller who may change the
// architecture source that the map is read from.
const OwnerKeepsCheckMaps ownerrule.Rule = "keep the map that names a repository's checks"

// OwnerListsDeploys reads the deploys of a repository, and hands on none where the repository is closed to the caller.
const OwnerListsDeploys ownerrule.Rule = "list the deploys that the caller may see"

// OwnerRecordsDeploys compares a deploy with the stored ones, stores it and tells each project that names the repository.
const OwnerRecordsDeploys ownerrule.Rule = "compare and record a deploy"
