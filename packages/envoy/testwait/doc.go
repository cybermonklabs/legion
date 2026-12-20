// Package testwait holds the state and diagnostics that the Envoy and daemon modules'
// internal/testwait packages share, and Run, through which every TestMain of the repository's Go
// modules runs its tests so that go test's alarm rings before bazel/sh/deadline.sh's TERM (the
// tools module's TestMains call it here; Envoy's and the daemon's through their own testwait.Run).
// It imports only the standard library: a program that links a testwait package, such as
// internal/testnats's natsd, links no test-support package through it.
// It is public, rather than under internal/, so the daemon and the tools module import one body
// through their replace of the Envoy module, as clitest does. Its state is therefore one test
// binary's state even where a daemon test also links Envoy's testwait through testnatsinprocess.
package testwait
