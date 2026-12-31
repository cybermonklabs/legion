// Package testmachine words the skip of a test that cannot run because the machine lacks a
// program, an account or a right, so that a program can tell that skip from every other one
// (docs/testing/a-test-that-skips-for-what-the-machine-lacks-says-so-first.md).
package testmachine

import "testing"

// Lacks starts the reason of every such skip: "the machine lacks <what>: <why>".
const Lacks = "the machine lacks "

// Skip skips t because the machine lacks what, which names what is missing and holds no colon; why says
// what the test needs it for.
func Skip(t testing.TB, what, why string) {
	t.Helper()
	t.Skip(Lacks + what + ": " + why)
}
