//go:build odatrace

package docs

// taggedTestCommit is a test file's commit behind a tag.
func taggedTestCommit() {
	rewriteLive() // allowed: a test file the build leaves out, which the rule does not read
}
