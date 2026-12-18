package docs

// ReviewColumns are the columns a read of a review reads.
const ReviewColumns = "id, state" // allowed: an anchor stands in the file

// ReviewsTable is the review table's name.
const ReviewsTable = "artifact_reviews" // allowed: an anchor stands in the file

// InventoryReviewSQL reads a document's reviews.
var InventoryReviewSQL = "select " + ReviewColumns + " from artifact_reviews where artifact_id = $1" // allowed: an anchor stands in the file
