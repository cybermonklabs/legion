//go:build !race

package pmdoc

//ci:reads packages/envoy/internal/dispatch/pmdoc/race_enabled_test.go go vet's build-constraint check reads the package's race-tagged file this non-race run leaves out (race_enabled_test.go, the pair of this file)

// raceEnabled reports whether the package was built with the race detector. What reads it is the
// CPU-time checks of the heavy-bodies rows (cpuGrowsLinearly, heavy_bodies_test.go), which run only
// without it: the detector multiplies the CPU time every call spends, some five times, and by an
// amount its instrumentation decides, so a CPU time measured under it says nothing of the parse,
// and those checks check no concurrency the detector could catch.
const raceEnabled = false
