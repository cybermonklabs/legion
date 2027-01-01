//go:build testhooks

package pgmigrate

import "github.com/cybermonklabs/legion/packages/envoy/internal/testwait"

func guardZeroDeadlineCuts() { PanicOnZeroDeadlineCutsForTest(testwait.MainGiveUpAt()) }
