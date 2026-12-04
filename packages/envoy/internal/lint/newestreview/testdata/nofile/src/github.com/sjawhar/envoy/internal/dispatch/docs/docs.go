package docs // want `^newestreview: approval_review\.go is gone from package docs, so newestReviewQueries names reads of a file the rule cannot read$`

const newestReviewQuery = "select id from artifact_reviews where artifact_id = $1 limit 1"
