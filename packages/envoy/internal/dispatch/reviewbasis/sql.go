package reviewbasis

const ParentOwner = "parent_owner"

// RecordedParentApprovalSQL is a parent architect's approval, as the parent approval route records
// it or as Dispatch carries it over an edit of how the child's work runs or over the state of a question
// (docs.executionCarryCases).
const RecordedParentApprovalSQL = `(kind = '` + ParentOwner + `' and actor->>'kind' = 'session' and actor->>'id' <> ''
	and actor->>'proven' = 'true' and state = 'approved' and parent_issue_key is not null)`

const CurrentParentSQL = `parent_issue_key = (select i.parent_key from artifacts a join issues i on i.key = a.issue_key
	where a.id = artifact_reviews.artifact_id)`

// CurrentReviewAuthoritySQL excludes historical parent approvals once the parent changes.
const CurrentReviewAuthoritySQL = `(kind <> '` + ParentOwner + `' or (` + RecordedParentApprovalSQL + ` and ` + CurrentParentSQL + `))`

const ReviewOrder = `event_seq desc nulls last, created_at desc, artifact_reviews.id desc`
