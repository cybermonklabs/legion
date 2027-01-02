//go:build testhooks

package textparts

import "sync/atomic"

var bytesRead atomic.Int64

func countRead(bytes int) { bytesRead.Add(int64(bytes)) }

// BytesReadForTest is how many bytes of texts this process has read so far to find white space and
// the borders of lines. A byte counts once for each pass that reads it, and a block once for each
// look at it. A comparison of two texts is outside the count.
func BytesReadForTest() int64 { return bytesRead.Load() }
