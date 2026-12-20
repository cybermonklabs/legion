//go:build unix

package tools

import (
	"os"
	"slices"
	"time"
)

// INFRA-7852 control kit for found row 1618. A copy of this test binary that starts as the fake
// `docker rm` (QUALITY_DOCKER_HELPER=1, first argument after `--` is rm) sleeps 65 s before any
// test or TestMain runs: a start of the Go test binary that takes longer than the 60 s
// removalWait TestDockerCancellationWaitsForRemovalAcknowledgement gives its cooperating rm, the
// load the row describes. It only delays that start. It changes no assertion and no product code,
// and an rm that does not start this binary is not delayed.
func init() {
	if os.Getenv("QUALITY_DOCKER_HELPER") != "1" {
		return
	}
	if i := slices.Index(os.Args, "--"); i >= 0 && i+1 < len(os.Args) && os.Args[i+1] == "rm" {
		time.Sleep(65 * time.Second)
	}
}
