package api

// readSchema reads the reviews by the table's schema-qualified name.
func readSchema() string {
	return "select id from public.artifact_reviews where artifact_id = $1" // want `^approvalreaders: envoy/internal/dispatch/api/schema\.go selects from artifact_reviews, in readSchema: "select id from public\.artifact_reviews where artifact_id = \$1", and no anchor`
}
