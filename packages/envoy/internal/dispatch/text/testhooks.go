//go:build testhooks

package text

import (
	"sync/atomic"
)

var trimmedBytes atomic.Uint64

func afterTrimRead(bytes int) { trimmedBytes.Add(uint64(bytes)) }
