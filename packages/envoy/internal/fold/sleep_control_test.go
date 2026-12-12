package fold_test

import (
	"testing"
	"time"
	"testing/synctest"
)

func TestSleepControl(tt *testing.T) { synctest.Test(tt, func(tt *testing.T) { time.Sleep(time.Nanosecond) }) }
