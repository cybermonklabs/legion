//go:build !race

package docs

import (
	"time"
)

// xidOwnPsSpin is how long the transaction's goroutine gives up its turn in the gap, and
// xidOwnPsPerP how many of the operation's own goroutines spin for each P meanwhile. Each yield
// puts the goroutine at the back of the runtime's global queue, behind those that wait for a P,
// and costs its thread CPU of its own - a P handed off and taken back - which the rig reads as the
// code's. At 2 per P, the goroutine came back after a fraction of a millisecond and yielded 79 to
// 2,434 times in 50 ms, and the thread ran 0.7 to 6.7 ms of CPU (10 runs); in another 10 runs, one
// broke D6 on that alone, the gap 4.151 ms made against statements of 3.179 ms. At 8 per P, it
// waited 73 to 254 ms behind the queue, so it yielded once, and the thread ran 0.22 to 0.45 ms
// (10 runs, 72 Ps, 2026-11-21), under the window's first statement alone, 1.75 ms or more in those
// runs.
const (
	xidOwnPsSpin = 50 * time.Millisecond
	xidOwnPsPerP = 8
)
