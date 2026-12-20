package api

// readQuoted reads the reviews by the table's quoted name.
func readQuoted() string {
	return `select id from "artifact_reviews" where artifact_id = $1` // want `^approvalreaders: envoy/internal/dispatch/api/quoted\.go selects from artifact_reviews, in readQuoted: "select id from \\"artifact_reviews\\" where artifact_id = \$1", and no anchor`
}
