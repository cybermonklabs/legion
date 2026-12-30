package markcheck

import (
	"os"
	"testing"

	"github.com/sjawhar/envoy/internal/testwait"
)

var around = func(run func() int) int { return run() }

func TestMain(m *testing.M) { os.Exit(around(func() int { return testwait.Run(m) })) }
