// Package contract records which two-build transition cases a run went through.
//
// A transition case runs beside an older build, either as its own Bazel target at a release pair
// or as a shipped test binary in the release pairs test bundle. Neither reader can tell a case
// that ran from a case that was never selected, because both read a log. Each case calls Ran,
// which writes one line of its name, and the reader takes the set of those lines as the cases of
// the run. A case whose line is absent did not run.
package contract

import "testing"

// Prefix begins the line Ran writes, and is what a reader looks for.
const Prefix = "two-build transition case: "

// Line is the line Ran writes for the case of this name.
func Line(name string) string {
	return Prefix + name
}

// Ran writes the running case's name, so that a reader of the log knows the case ran.
func Ran(t *testing.T) {
	t.Helper()
	t.Log(Line(t.Name()))
}
