//go:build testhooks

package mentions

import "sync/atomic"

var headBytes atomic.Uint64

func afterHeadRead(bytes int) { headBytes.Add(uint64(bytes)) }
