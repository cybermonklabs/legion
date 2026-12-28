// Package markcheck runs the marks of suspended sessions on three NATS servers: this module's part of
// fan-out, and a stand-in for each other part, with a slice of fan-out, the read service and its agents,
// the role service, and an owner. A stand-in follows marks and marks/markstore and holds no rule of its
// own. Its tests carry the build tag natslive. Each patch in faults breaks one rule, and the test that
// BUILD.bazel names for it must fail.
package markcheck
