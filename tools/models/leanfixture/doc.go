// Package leanfixture is the Go copy of the lean-fixture formal model, a Lean function linked into
// its tests through cgo. Only the leanlink build tag, with cgo on, compiles the link (answer.go),
// whose headers and archives come from the lake_library in the cgo library's cdeps under Bazel and
// from the runner's CGO_CFLAGS and CGO_LDFLAGS outside it.
package leanfixture
