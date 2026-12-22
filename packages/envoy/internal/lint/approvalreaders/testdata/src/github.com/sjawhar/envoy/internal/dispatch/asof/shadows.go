// Package asof reads tables as they stood at a cut.
package asof

// createdByTheCut is a statement over table, whose name it splices in.
func createdByTheCut(table string) string { return "select * from public." + table }

// shadowList hands the review table's name to createdByTheCut.
func shadowList() []string {
	return []string{createdByTheCut("artifact_reviews")} // want `^approvalreaders: envoy/internal/dispatch/asof/shadows\.go names artifact_reviews where the rule cannot place it after a from or a join, in shadowList: "artifact_reviews", and no anchor`
}
