//go:build race

package natscred_test

import (
	"testing"
	"time"
)

func TestSleepControl(tt *testing.T) { time.Sleep(time.Nanosecond) }
