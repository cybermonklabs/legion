package api

// readQuotedSchema reads the reviews by the table's name, qualified by its schema quoted.
func readQuotedSchema() string {
	return `select id from "public".artifact_reviews where artifact_id = $1` // want `^approvalreaders: envoy/internal/dispatch/api/schema_quoted\.go selects from artifact_reviews, in readQuotedSchema: "select id from \\"public\\"\.artifact_reviews where artifact_id = \$1", and no anchor`
}
