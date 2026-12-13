package api

import "time"

// xidFixtureSettlesNothing is the settle delay of a fixture that settles nothing during its test,
// newXidFixture's default: a delay past every -timeout this package runs under, so no settlement
// of the seeding runs during a test. An hour is not past them: the race-api legs run the package
// under -timeout 70m, where a settlement armed an hour out in the binary's first 9.5 minutes fires
// before the binary's deadline, and docs.Service.IdleForTest, which counts a settlement armed to
// fire before that deadline as work, would hold the quiet wait until it fired. It is in a file
// both builds compile, since the untagged expert press rig (expert_press_trace_test.go) uses it.
const xidFixtureSettlesNothing = 24 * time.Hour
