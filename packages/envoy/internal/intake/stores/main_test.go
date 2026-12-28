//go:build unix

package stores_test

import (
	"os"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
)

func TestMain(m *testing.M) { os.Exit(testnats.Main(m)) }
