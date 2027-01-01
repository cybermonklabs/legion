//go:build testhooks

package pgmigrate

import "github.com/sjawhar/envoy/internal/testwait"

func guardZeroDeadlineCuts() { PanicOnZeroDeadlineCutsForTest(testwait.MainGiveUpAt()) }
