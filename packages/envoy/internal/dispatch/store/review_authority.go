package store

const ReviewKindParentOwner = "parent_owner"

const RecordedParentApprovalSQL = `(kind = '` + ReviewKindParentOwner + `' and actor->>'kind' = 'session' and actor->>'id' <> ''
	and actor->>'proven' = 'true' and state = 'approved' and carries_version is null and parent_issue_key is not null)`

const CurrentParentSQL = `parent_issue_key = (select i.parent_key from artifacts a join issues i on i.key = a.issue_key
	where a.id = artifact_reviews.artifact_id)`

// CurrentReviewAuthoritySQL leaves historical parent reviews in the review list but excludes them
// from reads of standing approvals after the issue moves to another parent.
const CurrentReviewAuthoritySQL = `(kind <> '` + ReviewKindParentOwner + `' or (` + RecordedParentApprovalSQL + ` and ` + CurrentParentSQL + `))`

const ReviewOrder = `event_seq desc nulls last, created_at desc, artifact_reviews.id desc`
