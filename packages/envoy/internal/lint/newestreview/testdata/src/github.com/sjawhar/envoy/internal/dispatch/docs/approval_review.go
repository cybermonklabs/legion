// Package docs declares the newest-review queries, each planned or not.
package docs

// ReviewColumns selects one review row.
const ReviewColumns = "id, state"

// ReviewOrder is the order the reviews' events committed.
const ReviewOrder = "event_seq desc nulls last, created_at desc, artifact_reviews.id desc"

// latestApprovedReviewQuery reads the latest approval, which the census names.
const latestApprovedReviewQuery = `select ` + ReviewColumns + `
	from artifact_reviews
	where artifact_id = $1 and state = 'approved'
	order by ` + ReviewOrder + `
	limit 1` // allowed: the census names it

// newestReviewQuery reads the newest review, which a keyed row of the census names.
const newestReviewQuery = `SELECT id FROM artifact_reviews WHERE artifact_id = $1 ORDER BY ` + ReviewOrder + ` LIMIT 1` // allowed: the census names it, and the rule reads it in any case

// oldestReviewQuery is the plant: a one-row read of the reviews the census does not name.
const oldestReviewQuery = "select id from artifact_reviews where artifact_id = $1 order by created_at limit 1" // want `^newestreview: oldestReviewQuery reads one row of artifact_reviews and no test explains it; add it to newestReviewQueries so its plan is held to artifact_reviews_by_artifact_event_seq$`

// reviewsQuery reads every review of the document.
const reviewsQuery = `select id from artifact_reviews where artifact_id = $1 order by ` + ReviewOrder // allowed: no one-row read

// versionQuery reads one row of another table.
const versionQuery = `select version from artifact_versions where artifact_id = $1 limit 1` // allowed: another table

// reviewTable names the table for a statement its own literals do not say it reads.
const reviewTable = "artifact_reviews"

// splicedQuery names its table through another constant, which its own literals do not hold.
const splicedQuery = "select id from " + reviewTable + " limit 1" // allowed: only the constant's own literals say which table it reads

const (
	pairedQuery, pairedName = "select id from artifact_reviews where artifact_id = $1 limit 1", "paired" // want `^newestreview: pairedQuery reads one row`
)

const (
	first = iota // allowed: no string
	second
)

// latestVar is a variable, which the rule does not read.
var latestVar = "select id from artifact_reviews where artifact_id = $1 limit 1" // allowed: a variable, not a constant

// inlineNewest declares its one-row read inside its body.
func inlineNewest() string {
	const inlineQuery = "select id from artifact_reviews where artifact_id = $1 limit 1" // allowed: a constant declared in a function is no package-level constant
	return inlineQuery
}
