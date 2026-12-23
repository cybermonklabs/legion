// Package testwait holds the state and diagnostics that the Envoy and daemon modules'
// internal/testwait packages share, and Run, through which every TestMain of the repository's Go
// modules runs its tests so that go test's alarm rings before bazel/sh/deadline.sh's TERM (the
// tools module's TestMains call it here; Envoy's and the daemon's through their own testwait.Run).
// In a test binary that deadline.sh runs, it also prints every goroutine's stack 2 s past the end
// of deadline.sh's budget, for a TestMain's setup or teardown that hangs outside go test's alarm.
// It also holds the waits whose bound or pace is the caller's own, Bounded, WithinPolling and
// Holds, with the pace Poll, which tests of both modules call directly.
// It imports only the standard library: a program that links a testwait package, such as
// internal/testnats's natsd, links no test-support package through it.
// It is public, rather than under internal/, so the daemon and the tools module import one body
// through their replace of the Envoy module, as clitest does. Its state is therefore one test
// binary's state even where a daemon test also links Envoy's testwait through testnatsinprocess.
package testwait
