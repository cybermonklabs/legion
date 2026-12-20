package docs // want `^newestreview: no test file of package docs declares newestReviewQueries, so no newest-review read of approval_review\.go is held to artifact_reviews_by_artifact_event_seq$`

const newestReviewQuery = "select id from artifact_reviews where artifact_id = $1 limit 1"
