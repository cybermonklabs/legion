package testwait

import (
	"testing"

	shared "github.com/cybermonklabs/legion/packages/envoy/testwait"
)

func Run(m *testing.M) int { return shared.Run(m) }
