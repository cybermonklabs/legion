package api

import (
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/xidwindowtest"
)

// xidProject is the project key the load harness's large spec is written for (xidSpec).
const xidProject = "XID"

// xidFixtureSettlesNothing is the settle delay of a server that settles nothing during its test:
// a delay past every -timeout this package runs under, so no settlement of the seeding runs during
// a test. An hour is not past them: the race targets run the package under a 70-minute deadline
// (deadline = 4200 in BUILD.bazel, which sets Go's timeout), where a settlement armed an hour out
// in the binary's first 9.5 minutes fires before the binary's deadline, and
// docs.Service.IdleForTest, which counts a settlement armed to fire before that deadline as work,
// would hold the quiet wait until it fired.
const xidFixtureSettlesNothing = 24 * time.Hour

// xidSpec is the harness spec, xidwindowtest.XidSpec on xidProject: about 40 KB of tables and
// prose as the harness's large specs, and its requirement cells.
func xidSpec(seed uint64) (string, []string) { return xidwindowtest.XidSpec(xidProject, seed) }
