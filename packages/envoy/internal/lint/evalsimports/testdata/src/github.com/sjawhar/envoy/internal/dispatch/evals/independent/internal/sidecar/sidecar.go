// Package sidecar is below the reading and is neither it nor its command, so the rule does not
// read it.
package sidecar

import "github.com/sjawhar/envoy/internal/dispatch/legion/metrics" // allowed: a package the rule does not judge

// Name is the computation's name.
var Name = metrics.Name
