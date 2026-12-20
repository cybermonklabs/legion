package api

// readSplit reads the reviews through a constant of its own that holds half the table's name, in
// capitals across lines, which the fold does not read.
func readSplit() string {
	const head = "SELECT id\n\t  FROM Artifact_"
	return head + "Reviews" // want `^approvalreaders: envoy/internal/dispatch/api/split\.go selects from artifact_reviews, in readSplit: "select id from artifact_reviews", and no anchor`
}
