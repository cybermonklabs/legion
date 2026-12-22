// Package other is a package Excluded does not name.
package other

// Doc says what a rule reports.
const Doc = "reports a write of artifact_reviews outside its writer" // want `^approvalreaders: envoy/internal/other/other\.go names artifact_reviews where the rule cannot place it after a from or a join, in Doc: "reports a write of artifact_reviews outside its writer", and no anchor`
