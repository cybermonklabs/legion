// Package answertest fails a test run in which the listener answered a refusal that a client cannot
// tell from another.
package answertest

import (
	"fmt"
	"os"

	"github.com/sjawhar/envoy/internal/listener/answer"
)

// Run is run for a TestMain, and turns its exit code to a failure where any of its tests drove a
// route to a 503 that names no listenerwire code, whether or not that test read the answer.
func Run(run func() int) int {
	kept := answer.KeepCodelessRefusals()
	code := run()
	seen := kept()
	if len(seen) == 0 {
		return code
	}
	for _, refusal := range seen[:min(len(seen), 10)] {
		fmt.Fprintf(os.Stderr, "a 503 refusal named no listenerwire code:\n%s\n", refusal)
	}
	fmt.Fprintf(os.Stderr, "FAIL: %d 503 refusals named no listenerwire code\n", len(seen))
	return max(code, 1)
}
