//go:build odatrace

package skiponly

import (
	"testing"
	"time"
)

func TestSleepControl(tt *testing.T) { time.Sleep(time.Nanosecond) }
