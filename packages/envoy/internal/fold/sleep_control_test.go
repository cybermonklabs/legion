//go:build sleepcontrol

package fold_test

import (
	"testing"
	"time"
)

func TestSleepControl(tt *testing.T) { time.Sleep(time.Nanosecond) }
