package storetest

import (
	"fmt"
	"sync/atomic"
	"testing"
)

var filledRuns atomic.Int64

func filledKey(t *testing.T) string {
	return fmt.Sprintf("%s #%d", t.Name(), filledRuns.Add(1))
}
