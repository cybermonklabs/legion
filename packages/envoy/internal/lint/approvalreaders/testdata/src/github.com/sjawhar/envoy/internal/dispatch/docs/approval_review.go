package docs

// ReviewColumns are the columns a read of a review reads.
const ReviewColumns = "id, state" // allowed: an anchor stands in the file

// ReviewsTable is the review table's name.
const ReviewsTable = "artifact_reviews" // allowed: an anchor stands in the file

// InventoryReviewSQL reads a document's reviews, in capitals across lines.
var InventoryReviewSQL = "SELECT " + ReviewColumns + "\n\t  FROM Artifact_Reviews\n\t WHERE artifact_id = $1" // allowed: an anchor stands in the file
