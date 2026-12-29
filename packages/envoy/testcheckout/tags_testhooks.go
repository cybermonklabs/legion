//go:build testhooks

package testcheckout

// Tags is the -tags value of a go command that builds this module's packages as the running test
// binary was built: testhooks, which this binary was built with, so a nested build of a test
// binary compiles the same files as its parent. Its twin in tags_nohooks.go is empty.
const Tags = "testhooks"
