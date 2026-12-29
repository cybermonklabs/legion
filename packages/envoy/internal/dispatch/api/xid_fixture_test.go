//go:build testhooks

package api

import (
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/xidwindowtest"
)

const xidProject = "XID"

const xidFixtureSettlesNothing = 24 * time.Hour

func xidSpec(seed uint64) (string, []string) { return xidwindowtest.XidSpec(xidProject, seed) }
