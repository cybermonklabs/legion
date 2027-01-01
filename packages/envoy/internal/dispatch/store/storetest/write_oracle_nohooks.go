//go:build !testhooks

package storetest

import "testing"

func UnderWriteOracle(run func() int) int { return run() }

func WithoutWriteOracle(testing.TB) {}
