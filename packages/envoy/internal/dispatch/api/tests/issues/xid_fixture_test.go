//go:build testhooks

package issues_test

import (
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/xidwindowtest"
)

const xidProject = "XID"

func xidSpec(seed uint64) (string, []string) { return xidwindowtest.XidSpec(xidProject, seed) }
