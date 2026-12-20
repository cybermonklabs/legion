package api

// reviewIndex names an index after the table, and reviewQualified a table of another schema of
// the same name; neither is the table as SQL names it.
const (
	reviewIndex     = "artifact_reviews_by_artifact" // allowed: an index named after the table
	reviewQualified = "x.artifact_reviews"           // allowed: a table another schema qualifies
)
