// Package reusego holds the source of the hook that a rewritten Go package calls, for a program that
// compiles it into a build of its own.
package reusego

import "embed"

// Hook holds the Go files of the hook under rechook, and those that a test file calls under
// rechook/rectest.
//
//go:embed rechook/label.go rechook/marks.go rechook/reads.go rechook/rechook.go rechook/stack.go rechook/write.go
//go:embed rechook/rectest/rectest.go
var Hook embed.FS
