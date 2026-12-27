// Package deliverytest is a test helper that imports the fixture by design.
package deliverytest

import "github.com/sjawhar/envoy/internal/dispatch/issuelist/issuestore" // allowed: a test package imports the fixture by design

func Seed() { issuestore.SeedIssues() }
