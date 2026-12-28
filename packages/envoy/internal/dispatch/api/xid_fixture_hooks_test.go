//go:build testhooks

package api

import (
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/xidwindowtest"
)

func xidSpec(seed uint64) (string, []string) { return xidwindowtest.XidSpec(xidProject, seed) }
