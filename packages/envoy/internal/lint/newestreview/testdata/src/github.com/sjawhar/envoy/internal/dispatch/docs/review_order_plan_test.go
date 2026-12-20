package docs

// newestReviewQueries names the planned reads, by position and by key.
var newestReviewQueries = []struct {
	name     string
	constant string
	sql      string
}{
	{"the latest approval", "latestApprovedReviewQuery", latestApprovedReviewQuery},
	{name: "the newest review", constant: "newestReviewQuery", sql: newestReviewQuery},
	{"a row named by a variable", plannedName, newestReviewQuery}, // want `^newestreview: a row of newestReviewQueries whose constant field the rule cannot read as a string constant$`
}

// plannedName is no constant.
var plannedName = "newestReviewQuery"

// testReviewQuery is a test file's one-row read, which is not approval_review.go's.
const testReviewQuery = "select id from artifact_reviews limit 1" // allowed: a constant of a test file
