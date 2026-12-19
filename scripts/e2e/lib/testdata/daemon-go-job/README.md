# Fixtures of the daemon Go Job runner's tests

`step.jsonl` is the standard output of one real `go test -json` run, which the runner tests of `scripts/e2e/lib/daemon-go-job.test.ts` hand to `scripts/e2e/lib/daemon-go-job-run.sh` as a step's stream through a stand-in `go`.
It is copied as Go wrote it, and holds no path of the machine that recorded it.

It was recorded at 2026-12-19T20:36:20Z (its first event's `Time`) with go1.27.3, the release the worker image ships (`GO_VERSION` of `packages/daemon/docker/worker.Dockerfile`), by this command in a module `example.test/daemon`:

```sh
go test -json -count=1 -trimpath -p 1 -timeout 3s ./internal/alpha ./internal/beta ./internal/gamma
```

The module's three test files:

```go
// internal/alpha/alpha_test.go
package alpha

import (
	"fmt"
	"testing"
)

func TestNarrows(t *testing.T) {
	for range 300 {
		fmt.Println("INFO api: narrowed the state to the caller's plugin contract")
	}
}

func TestRejectsAStaleClaim(t *testing.T) {
	fmt.Println("claim 7 read at revision 3")
	t.Errorf("claim 7: got revision 3, want 4")
}

func TestSkipsWithoutDocker(t *testing.T) { t.Skip("no docker") }

func TestPhases(t *testing.T) {
	t.Run("planner", func(t *testing.T) { t.Log("planner ran") })
	t.Run("merger", func(t *testing.T) { t.Error("merger: no merge commit") })
}

// internal/beta/beta_test.go
package beta

import (
	"fmt"
	"testing"
	"time"
)

func TestWaitsForTheConsumer(t *testing.T) {
	fmt.Println("INFO api: narrowed the state to the caller's plugin contract")
	fmt.Println("waiting for the consumer")
	time.Sleep(time.Minute)
}

// internal/gamma/gamma_test.go
package gamma

import "testing"

func TestCompiles(t *testing.T) {
	var revision int = "four"
	_ = revision
}
```

What the stream holds, which the tests rest on:

- `TestNarrows` passes after 300 output lines, and `TestPhases/planner` passes; `TestSkipsWithoutDocker` skips.
- `TestRejectsAStaleClaim`, `TestPhases/merger` and `TestPhases` fail, each with a `fail` event after its output.
- `TestWaitsForTheConsumer` reaches the 3 s timeout: its output holds Go's `panic: test timed out after 3s` and the goroutine dump, and it gets no `pass`, `skip` or `fail` event of its own, only its package's `fail`.
- `internal/gamma` does not compile: its errors are `build-output` events, then `build-fail`, then the package's `fail` with `FailedBuild`.
- The stream has 379 lines, so its last 200 lines start at line 180.

The lines whose `Output` the tests expect, counted from 1:

| Lines | Output of |
|---|---|
| 307-310 | `TestRejectsAStaleClaim`, then its `fail` at 311 |
| 318 and 329 | `TestPhases` (its subtests' lines lie between), then its `fail` at 330 |
| 325-327 | `TestPhases/merger`, then its `fail` at 328 |
| 331-332 | the package `internal/alpha`, then its `fail` at 333 |
| 336-371 | `TestWaitsForTheConsumer`, which has no result |
| 372 | the package `internal/beta`, then its `fail` at 373 |
| 374-375 | the build of `internal/gamma`, then its `build-fail` at 376 |
| 378 | the package `internal/gamma`, then its `fail` at 379 |
