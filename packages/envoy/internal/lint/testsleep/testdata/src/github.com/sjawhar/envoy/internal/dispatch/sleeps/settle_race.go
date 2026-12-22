//go:build race

package sleeps

import "time"

// settleRaced is the server's own code in a file the build leaves out, which the rule does not read.
func settleRaced() {
	time.Sleep(time.Millisecond)
}
