package benchtime

import "testing"

// RunOnce runs body once, as one test of its own named name, and fails b when the body failed or
// when it skipped and so measured nothing: failed is what b says for the first and skipped what
// it says for the second, each naming what the tool measures ("the census failed; its readings
// and the line of each failure are above"). A benchmark whose run has an input of its own keeps
// that gate - the variable it needs and the skip that names it - above the call, so this one is
// reached only where the measurement is meant to run; a body that skips once it has started is
// the second failure above, since it measured nothing.
//
// Why RunTests: a measurement's body uses its package's own test helpers (process pairs, session
// rigs, seeded pools and the rest), which take a *testing.T, as every test of the package that
// shares them does, and a benchmark's *testing.B is none. So the body runs as one test of its own
// through testing.RunTests, the function `go test` runs a package's tests with, given a matcher
// that takes it whatever -test.run says (the run's `^$`). The body keeps no Test name, so go
// test, .github/scripts/go-tagged-tests.sh and .github/scripts/check-test-reach.sh see only the
// benchmark that called this.
func RunOnce(b *testing.B, name, failed, skipped string, body func(t *testing.T)) {
	b.Helper()
	measured := false
	every := func(string, string) (bool, error) { return true, nil }
	once := func(t *testing.T) {
		body(t)
		measured = true
	}
	if !testing.RunTests(every, []testing.InternalTest{{Name: name, F: once}}) {
		b.Fatal(failed)
	}
	if !measured {
		b.Fatal(skipped)
	}
}
